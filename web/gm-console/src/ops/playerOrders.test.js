import { test } from 'node:test'
import assert from 'node:assert/strict'
import { shallowRef } from 'vue'
import { createPlayerOrders } from './playerOrders.js'

const userId = '9007199254740993'
const targetId = 'd'.repeat(64)
const requestId = targetId + ':aabbccdd-1111-2222-3333-444444444444'
const uid = '9223372036854775807'
const reason = '测试申请'
const ctx = { userId, route: 'test.remote.10001', targetId }

// 每个用例只授予一个独立权限，不使用其他查询接口、管理员身份或真实网络。
function fixture(perm, send, context = async () => ctx) {
  const user = shallowRef({ userId, username: 'alice', role: 'support', permissions: [perm] })
  const orders = createPlayerOrders(() => user.value, context, send, async () => user.value)
  return { ...orders, user }
}

test('拒绝无权限的入口，校验账号、路由和玩家库两次，禁止漂移时提交', async () => {
  let calls = 0
  let actual = ctx
  const ops = fixture('player.restore', () => calls++, async () => actual)
  const draft = { playerId: uid, reason }
  await ops.review('rename', draft)
  assert.match(ops.error.value, /权限/)
  await ops.review('restore', draft)
  const preview = ops.preview.value
  assert.equal(preview.body.playerId, uid)
  assert.equal(preview.body.newName, undefined)
  for (const change of [{ route: 'other' }, { targetId: 'a'.repeat(64) }]) {
    actual = { ...ctx, ...change }
    await ops.submit()
    assert.match(ops.error.value, /已变化/)
    assert.equal(ops.preview.value, preview)
  }
  actual = { ...ctx, userId: '2' }
  await ops.submit()
  assert.equal(ops.invalid.value, true)
  assert.equal(ops.preview.value, null)
  assert.equal(calls, 0)
})

test('防连点，原参数只读，40083 后按原操作号重试且后续拒绝不会丢单', async () => {
  const attempts = []
  const ops = fixture('player.rename', async (path, body, actual) => {
    attempts.push({ path, body, actual })
    if (attempts.length === 1) return { _http: 409, code: 40083 }
    if (attempts.length === 2) return { _http: 409, code: 40082 }
    return { _http: 200, code: 0, playerId: uid, name: '新名', requestId: body.requestId }
  })
  const form = { playerId: uid, reason, newName: ' 新名 ' }
  const load = ops.review('rename', form)
  form.playerId = '9'
  await load
  assert.equal(ops.preview.value.body.playerId, uid)
  assert.throws(() => { ops.preview.value.body.playerId = '2' })
  const original = ops.preview.value
  await Promise.all([ops.submit(), ops.submit()])
  assert.equal(attempts.length, 1)
  assert.equal(ops.pending.value.order, original)
  await ops.review('rename', form)
  assert.equal(ops.preview.value, null)
  ops.detach()
  await ops.review()
  ops.cancel()
  assert.equal(ops.pending.value.order, original)
  await ops.review()
  await ops.submit()
  assert.equal(ops.pending.value.order, original)
  assert.match(ops.pending.value.message, /40082/)
  await ops.review()
  await ops.submit()
  assert.equal(ops.pending.value, null)
  assert.equal(ops.receipt.value.requestId, original.body.requestId)
  assert.equal(attempts.length, 3)
  for (const attempt of attempts) {
    assert.equal(attempt.path, '/gm/player/rename')
    assert.deepEqual(attempt.body, original.body)
    assert.deepEqual(attempt.actual, ctx)
  }
})

test('断网重置仅允许原密码同号重试，40089 之后仅可按原号吊销，禁止泄露密码', async () => {
  const paths = []
  const secret = 'private-test-password'
  let original
  const ops = fixture('account.password.reset', async (path, body) => {
    paths.push(path)
    original ||= body.requestId
    assert.equal(body.requestId, original)
    if (paths.length === 1) throw new Error(secret)
    if (paths.length === 2) {
      assert.equal(body.newPassword, secret)
      return { _http: 503, code: 40089, message: secret }
    }
    assert.deepEqual(body, { uid, requestId: original })
    return { _http: 200, code: 0, uid, revoked: true }
  })
  const checkHidden = () => {
    const visible = [ops.preview, ops.receipt, ops.pending, ops.error].map(item => item.value)
    assert.doesNotMatch(JSON.stringify(visible), /private-test-password|newPassword/)
  }
  await ops.review('reset', { uid, reason, newPassword: secret })
  checkHidden()
  await ops.submit(secret, 'mismatch')
  assert.equal(paths.length, 0)
  await ops.submit(secret, secret)
  checkHidden()
  await ops.review()
  await ops.submit('different', 'different')
  assert.equal(paths.length, 1)
  assert.match(ops.error.value, /原单密码/)
  await ops.submit(secret, secret)
  assert.equal(ops.pending.value.order.key, 'revoke')
  assert.match(ops.pending.value.message, /40089/)
  checkHidden()
  await ops.review('reset', { uid, reason })
  assert.equal(ops.preview.value, null)
  await ops.review()
  await ops.submit()
  assert.deepEqual(paths, ['/gm/account/password/reset', '/gm/account/password/reset', '/gm/account/password/revoke'])
  assert.equal(ops.pending.value, null)
  assert.equal(ops.receipt.value.requestId, original)
  checkHidden()
})

test('手动重试吊销不生成新号，跨库操作号不转发，明确拒绝可重新核对参数', async () => {
  const attempts = []
  const ops = fixture('account.password.reset', async (_, body) => {
    attempts.push(body)
    return { _http: 404, code: 40031, message: 'secret' }
  })
  await ops.review('revoke', { uid, requestId: requestId.replace(targetId, 'c'.repeat(64)) })
  assert.equal(ops.preview.value, null)
  await ops.review('revoke', { uid, requestId, reason, newPassword: 'secret' })
  await ops.submit()
  assert.deepEqual(attempts, [{ uid, requestId }])
  assert.match(ops.error.value, /40031/)
  assert.doesNotMatch(ops.error.value, /secret/)
  assert.equal(ops.pending.value, null)
})

test('失效、切号及撤权都会取消等待，已在途的回执不能回填到新会话', async () => {
  for (const replacement of [null, { userId: '9' }, { permissions: [] }]) {
    let finish
    let signal
    const ops = fixture('player.restore', (_, body, _ctx, s) => {
      signal = s
      return new Promise(resolve => {
        finish = () => resolve({ _http: 200, code: 0, playerId: uid, name: '原名', uid: '2', requestId: body.requestId })
      })
    })
    await ops.review('restore', { playerId: uid, reason })
    const inFlight = ops.submit()
    await new Promise(resolve => setImmediate(resolve))
    ops.user.value = replacement && { ...ops.user.value, ...replacement }
    assert.equal(signal.aborted, true)
    finish()
    await inFlight
    assert.equal(ops.receipt.value, null)
    assert.equal(ops.preview.value, null)
    assert.equal(ops.pending.value, null)
    assert.equal(ops.busy.value, false)
  }
})

test('待核对状态拒绝换目标，身份复查故障不泄露异常原文且切号清除旧单', async () => {
  let calls = 0
  let actual = ctx
  const ops = fixture('player.rename', async () => {
    calls++
    return { _http: 409, code: 40083 }
  }, async () => {
    if (!actual) throw new Error('private')
    return actual
  })
  await ops.review('rename', { playerId: uid, newName: '新名', reason })
  await ops.submit()
  const original = ops.pending.value
  for (const change of [null, { ...ctx, route: 'other' }, { ...ctx, targetId: 'a'.repeat(64) }]) {
    actual = change
    await ops.review()
    assert.equal(ops.preview.value, null)
    assert.equal(ops.pending.value, original)
    assert.doesNotMatch(ops.error.value, /private/)
  }
  actual = { ...ctx, userId: '7' }
  await ops.review()
  assert.equal(ops.invalid.value, true)
  assert.equal(ops.pending.value, null)
  assert.equal(calls, 1)
})
