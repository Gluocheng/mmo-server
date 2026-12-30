import { test } from 'node:test'
import assert from 'node:assert/strict'
import { playerDevicePage, playerDraft, playerId, playerIdentity, playerOutcome, playerPassword } from './player.js'

const uid = '9223372036854775807'
const requestId = 'b'.repeat(64) + ':11223344-1111-2222-3333-444444444444'

test('角色和账号编号只按 int64 十进制原串处理，姓名与原因按字符数校验', () => {
  assert.equal(playerId(' ' + uid, 'UID'), uid)
  for (const value of [1, Number(uid), '0', '01', '-1', '1.0', '1e6', '9223372036854775808']) {
    assert.throws(() => playerId(value, 'UID'))
  }
  const form = { playerId: uid, newName: '🐱'.repeat(32), reason: '字'.repeat(256), uid: '99', newPassword: 'secret' }
  assert.deepEqual(playerDraft('rename', form), { playerId: uid, newName: form.newName, reason: form.reason })
  assert.deepEqual(playerDraft('restore', { ...form, newName: '' }), { playerId: uid, reason: form.reason })
  assert.deepEqual(playerDraft('reset', form), { uid: '99', reason: form.reason })
  assert.deepEqual(playerDraft('revoke', { ...form, requestId }), { uid: '99', requestId })
  for (const patch of [{ newName: ' ' }, { newName: '名'.repeat(33) }, { reason: '' }, { reason: '字'.repeat(257) }]) {
    assert.throws(() => playerDraft('rename', { ...form, ...patch }))
  }
  for (const value of ['', 'gm:' + requestId.slice(65), requestId.toUpperCase(),
    'b'.repeat(64) + ':00000000-0000-0000-0000-000000000000']) {
    assert.throws(() => playerDraft('revoke', { uid, requestId: value }))
  }
})

test('密码输入两次，按 UTF-8 字节限制并阻止原因中携带密码', () => {
  for (const value of ['密码', '字'.repeat(24), 'a'.repeat(72)]) {
    assert.equal(playerPassword(' ' + value, value, '账号找回'), value)
  }
  for (const first of ['12345', '字'.repeat(25), ' ']) {
    assert.throws(() => playerPassword(first, first, '账号找回'))
  }
  assert.throws(() => playerPassword('private', 'Private', '账号找回'), /不一致/)
  assert.throws(() => playerPassword('private', 'private', 'new private'), /操作原因/)
})

test('身份快照按实际权限而非权限数组顺序核对，切号、切角色和失权使旧单失效', () => {
  const user = { userId: uid, username: 'alice', role: 'ops', permissions: ['b', 'a'] }
  const key = playerIdentity(user)
  assert.equal(playerIdentity({ ...user, permissions: ['a', 'b'] }), key)
  for (const patch of [{ userId: '9' }, { role: 'role' }, { permissions: ['b'] }, { username: 'bob' }]) {
    assert.notEqual(playerIdentity({ ...user, ...patch }), key)
  }
  assert.equal(playerIdentity(null), '')
})

test('仅匹配当前账号和操作号的完整回执可视为成功，未知错误不得回显下游原文', () => {
  const order = { key: 'reset', body: { uid, requestId } }
  const valid = { _http: 200, code: 0, uid, requestId, tokenRevoke: 'revoked' }
  assert.equal(playerOutcome(order, valid).state, 'done')
  assert.equal(playerOutcome(order, { _http: 503, code: 40089, uid: '9', requestId }).state, 'unknown')
  for (const patch of [{ uid: 99 }, { uid: '9' }, { requestId: 'other' }, { tokenRevoke: '' }, { _http: 409 }]) {
    assert.equal(playerOutcome(order, { ...valid, ...patch }).state, 'unknown')
  }
  for (const [_http, code, state] of [[503, 40089, 'revoke'], [409, 40083, 'unknown'], [409, 40084, 'unknown'],
    [503, 40090, 'unavailable'], [401, 40029, 'expired'], [403, 40032, 'rejected'], [400, 40030, 'rejected'],
    [404, 40031, 'rejected'], [409, 40082, 'rejected'], [500, -1, 'unknown']]) {
    const outcome = playerOutcome(order, { _http, code, message: 'secret' })
    assert.equal(outcome.state, state)
    assert.doesNotMatch(JSON.stringify(outcome), /secret/)
  }
})

// 模拟设备接口，即使后端多返回完整 IP、令牌等字段也必须依权限筛选后再展示。
function devicePage() {
  return {
    _http: 200, code: 0, uid, page: 2, pageSize: 20, total: 21,
    list: [{ deviceId: 'device', loginAt: 100, lastSeenAt: 120, expireAt: 200, gateNodeId: 'gate-1',
      ipMasked: '10.2.*.*', clientIp: '10.2.3.4', active: true, token: 'secret' }],
  }
}

test('设备分页默认只留掩码，失效记录与格式异常区分，故障不展示空列表', () => {
  const data = devicePage()
  const hidden = playerDevicePage(data, uid, 2, false)
  assert.equal(hidden.rows[0].address, '10.2.*.*')
  assert.equal(hidden.hasNext, false)
  assert.equal(hidden.rows[0].active, true)
  assert.doesNotMatch(JSON.stringify(hidden), /10\.2\.3\.4|secret/)
  assert.equal(playerDevicePage(data, uid, 2, true).rows[0].address, '10.2.3.4')
  data.list[0].ipMasked = '10.2.3.4'
  assert.equal(playerDevicePage(data, uid, 2, false).rows[0].address, '—')
  data.list[0].ipMasked = '2001:db8:*'
  data.list[0].active = false
  assert.equal(playerDevicePage(data, uid, 2, false).rows[0].address, '2001:db8:*')
  assert.equal(playerDevicePage(data, uid, 2, false).rows[0].active, false)
  for (const patch of [{ uid: '3' }, { page: 1 }, { list: [] }, { total: 20 }, { list: [{}] }, { pageSize: 1 },
    { _http: 503, code: 40090, message: 'secret' }]) {
    assert.throws(() => playerDevicePage({ ...data, ...patch }, uid, 2, false), e => !e.message.includes('secret'))
  }
})
