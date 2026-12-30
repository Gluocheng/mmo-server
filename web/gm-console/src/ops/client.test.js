import { afterEach, test } from 'node:test'
import assert from 'node:assert/strict'
import { getOpsContext, newOpsRequestId, postOps } from './client.js'

const originalFetch = globalThis.fetch
const originalCrypto = Object.getOwnPropertyDescriptor(globalThis, 'crypto')
const ctx = {
  userId: '9223372036854775807',
  route: 'cherry-node.remote.game.10001',
  targetId: 'ab'.repeat(32),
}

afterEach(() => {
  globalThis.fetch = originalFetch
  Object.defineProperty(globalThis, 'crypto', originalCrypto)
})

// 保留真实 apiFetch 的 Cookie、HTTP 状态和错误解析，仅替换最底层网络。
function response(status, body) {
  return new Response(JSON.stringify(body), { status })
}

test('上下文保留 int64 原串，冻结真实目标且不传播额外数据', async () => {
  globalThis.fetch = async (path, options) => {
    assert.equal(path, '/gm/ops/context')
    assert.equal(options.credentials, 'include')
    assert.equal(options.method, 'GET')
    assert.equal(options.cache, 'no-store')
    return response(200, { code: 0, message: 'ok', ...ctx, extra: 'private' })
  }
  const data = await getOpsContext()
  assert.deepEqual(data, { ...ctx, code: 0, message: 'ok', _http: 200 })
  assert.ok(Object.isFrozen(data))
})

test('操作上下文拒绝缺失、失真、越界、恶意请求头和错误 HTTP / 业务码', async () => {
  for (const patch of [
    { userId: 1 }, { userId: '0' }, { userId: '1e3' }, { userId: '9223372036854775808' },
    { route: '' }, { route: 'node\r\nX-GM-Token: forged' }, { route: 'other node' },
    { targetId: ctx.targetId.toUpperCase() }, { targetId: 'a'.repeat(63) }, { targetId: null },
  ]) {
    globalThis.fetch = async () => response(200, { ...ctx, code: 0, ...patch })
    await assert.rejects(getOpsContext())
    assert.throws(() => newOpsRequestId({ ...ctx, ...patch }))
    await assert.rejects(postOps('/gm/player/rename', {}, { ...ctx, ...patch }))
  }
  for (const [status, code] of [[403, 40032], [503, 40090], [200, 40029], [500, 0]]) {
    globalThis.fetch = async () => response(status, { ...ctx, code, message: 'private' })
    await assert.rejects(getOpsContext(), error =>
      error._http === status && error.code === code && !error.message.includes('private'))
  }
})

test('新操作号默认绑定玩家库，全局请求使用 gm，非安全上下文也使用安全随机源', () => {
  const uuid = /^[a-f0-9]{8}-[a-f0-9]{4}-4[a-f0-9]{3}-[89ab][a-f0-9]{3}-[a-f0-9]{12}$/
  const first = newOpsRequestId(ctx)
  assert.notEqual(newOpsRequestId(ctx), first)
  assert.equal(first.split(':')[0], ctx.targetId)
  assert.match(first.split(':')[1], uuid)
  Object.defineProperty(globalThis, 'crypto', { configurable: true, value: { getRandomValues: b => b.fill(255) } })
  assert.equal(newOpsRequestId(ctx, true), 'gm:ffffffff-ffff-4fff-bfff-ffffffffffff')
  Object.defineProperty(globalThis, 'crypto', { configurable: true, value: {} })
  assert.throws(() => newOpsRequestId(ctx))
})

test('写请求只用原上下文及 Cookie，未决、拒绝和吊销待处理均原样返回且仅发一次', async () => {
  const path = '/gm/player/rename'
  const body = { playerId: '9007199254740993', requestId: newOpsRequestId(ctx) }
  for (const [status, code] of [[200, 0], [400, 40030], [409, 40083], [503, 40089]]) {
    let calls = 0
    globalThis.fetch = async (url, options) => {
      calls++
      assert.equal(url, path)
      assert.equal(options.method, 'POST')
      assert.equal(options.credentials, 'include')
      assert.deepEqual(options.headers, {
        'X-GM-User-Id': ctx.userId, 'X-GM-Route': ctx.route, 'X-GM-Target': ctx.targetId,
        'Content-Type': 'application/json',
      })
      assert.deepEqual(JSON.parse(options.body), body)
      return response(status, { code, requestId: body.requestId })
    }
    assert.deepEqual(await postOps(path, body, ctx), { code, requestId: body.requestId, _http: status })
    assert.equal(calls, 1)
  }
})

test('预览可无单号，全局操作可用 gm，拒绝跨目标、零 UUID、异常路径与取消的请求', async () => {
  let calls = 0
  globalThis.fetch = async () => {
    calls++
    return response(200, { code: 0 })
  }
  await postOps('/gm/player/bag/clear/preview', { playerId: '1' }, ctx)
  await postOps('/gm/ops/switches/test', { requestId: newOpsRequestId(ctx, true) }, ctx)
  for (const id of [newOpsRequestId({ ...ctx, targetId: 'f'.repeat(64) }),
    ctx.targetId + ':00000000-0000-0000-0000-000000000000', '', null]) {
    await assert.rejects(postOps('/gm/player/rename', { requestId: id }, ctx))
  }
  await assert.rejects(postOps('https://example.com/', {}, ctx))
  await assert.rejects(postOps('/gm/player/rename', {}, { ...ctx, code: 40090, _http: 503 }))
  await assert.rejects(postOps('/gm/player/rename', { toJSON() { throw new Error('private') } }, ctx),
    error => !error.message.includes('private'))
  await assert.rejects(postOps('/gm/player/rename', {}, ctx, AbortSignal.abort()))
  assert.equal(calls, 2)
})

test('网络异常不泄露凭据，主动中止在途请求不会重复发送', async () => {
  globalThis.fetch = async () => { throw new Error('private') }
  await assert.rejects(getOpsContext(), error => !error.message.includes('private'))
  await assert.rejects(postOps('/gm/account/password/reset', { newPassword: 'private' }, ctx),
    error => !error.message.includes('private'))
  const controller = new AbortController()
  globalThis.fetch = (path, { signal }) => new Promise((_, reject) => {
    signal.addEventListener('abort', () => reject(new Error('private')), { once: true })
  })
  const inFlight = getOpsContext(controller.signal)
  controller.abort()
  await assert.rejects(inFlight, error => !error.message.includes('private'))
})
