import { afterEach, beforeEach, test } from 'node:test'
import assert from 'node:assert/strict'
import { effectScope } from 'vue'
import { currentUser, fetchMe, forgetMe, logout } from '../auth.js'
import { playerOrders as player } from './playerOrders.js'
import { useBoundOps } from './bagGiftSwitchFlow.js'

const userId = '9007199254740993'
const uid = '9223372036854775807'
const target = { userId, route: 'fixture.remote.game.1', targetId: 'a'.repeat(64) }
const owner = {
  userId, username: 'tester', role: 'duty_ops',
  permissions: ['gm.me', 'account.password.reset', 'player.rename', 'player.bag.clear', 'giftcode.manage', 'ops.switch.write'],
}
const reset = '/gm/account/password/reset'
const revoke = '/gm/account/password/revoke'
const reason = '隔离验证'
const password = 'fixture-input'
const originalFetch = globalThis.fetch
let me, ctx, reply, calls, writes, scopes

// 使用实际 fetchMe、上下文和写入客户端。每条请求只到进程内桩，不允许未登记的路径。
beforeEach(async () => {
  forgetMe()
  globalThis.window = new EventTarget()
  me = () => Response.json({ code: 0, ...owner })
  ctx = target
  reply = () => Response.json({ code: 40083 }, { status: 409 })
  scopes = []
  calls = []
  writes = []
  globalThis.fetch = async (path, options) => {
    calls.push(path)
    if (path === '/gm/auth/me') return me()
    if (path === '/gm/auth/logout') return Response.json({ code: 0 })
    if (path === '/gm/ops/context') return Response.json({ code: 0, ...ctx })
    assert.equal(options.method, 'POST')
    assert.ok(path === reset || path === revoke || areas.some(([, , endpoint]) => endpoint === path))
    const body = JSON.parse(options.body)
    // 仅记录口令是否匹配，避免将明文保留在历史请求或断言输出里。
    const hasPassword = Object.hasOwn(body, 'newPassword')
    const matched = body.newPassword === password
    delete body.newPassword
    writes.push({ path, body, headers: options.headers, hasPassword, matched })
    return reply(body, options.signal)
  }
  await fetchMe()
})

afterEach(() => {
  for (const scope of scopes) scope.stop()
  forgetMe()
  delete globalThis.window
  globalThis.fetch = originalFetch
})

// 已发出的重置不能释放操作号，处于 40089 时只保留吊销参数。
async function pendingReset() {
  await player.review('reset', { uid, reason })
  await player.submit(password, password)
  const original = player.pending.value
  assert.ok(original)
  assert.equal(writes.length, 1)
  assert.equal(writes[0].matched, true)
  return original
}

// 暂时不可核实不等于会话过期，恢复后必须由用户主动继续确认。
async function pause() {
  me = () => Response.json({ code: 40090 }, { status: 503 })
  assert.equal(await fetchMe(), undefined)
  assert.equal(currentUser(), null)
  assert.equal(player.preview.value, null)
  assert.equal(player.pending.value, null)
  assert.equal(player.receipt.value, null)
}

// 权限顺序变化不能作废同一身份的未决操作。
async function resume() {
  me = () => Response.json({ code: 0, ...owner, permissions: [...owner.permissions].reverse() })
  await fetchMe()
  assert.equal(currentUser()?.userId, userId)
}

test('真实 503 后挂起密码重置，恢复 40083 原单仍验证密码、操作号、权限和目标', async () => {
  const original = await pendingReset()
  await pause()
  const count = calls.length
  await player.review('rename', { playerId: uid, reason, newName: '新名' })
  await player.review()
  await player.submit(password, password)
  assert.equal(calls.length, count)
  await resume()
  assert.equal(player.pending.value, original)
  assert.equal(writes.length, 1)
  await player.review('reset', { uid: '1', reason })
  assert.equal(player.preview.value, null)
  await player.review()
  await player.submit('incorrect', 'incorrect')
  assert.match(player.error.value, /原单密码/)
  ctx = { ...target, targetId: 'b'.repeat(64) }
  await player.submit(password, password)
  assert.equal(writes.length, 1)
  ctx = target
  reply = body => Response.json({ code: 0, uid, requestId: body.requestId, tokenRevoke: 'revoked' })
  await player.submit(password, password)
  assert.deepEqual(calls.slice(-3), ['/gm/auth/me', '/gm/ops/context', reset])
  assert.deepEqual(writes, [writes[0], writes[0]])
  assert.equal(player.pending.value, null)
  assert.equal(player.receipt.value.requestId, original.order.body.requestId)
})

test('40089 在 503 后只允许原号吊销，禁止重新提交密码', async () => {
  reply = () => Response.json({ code: 40089 }, { status: 503 })
  const original = await pendingReset()
  await pause()
  await resume()
  assert.equal(player.pending.value, original)
  assert.equal(original.order.key, 'revoke')
  await player.review('reset', { uid, reason })
  assert.equal(player.preview.value, null)
  await player.review()
  reply = () => Response.json({ code: 0, uid, revoked: true })
  await player.submit()
  assert.deepEqual(writes.map(r => r.path), [reset, revoke])
  assert.deepEqual(writes[1].body, { uid, requestId: writes[0].body.requestId })
  assert.equal(writes[1].hasPassword, false)
  assert.equal(player.pending.value, null)
})

// 用真实的组合函数模拟页面挂载、卸载和恢复；各区域的业务载荷彼此独立。
function mount(area) {
  const scope = effectScope()
  scopes.push(scope)
  const flow = scope.run(() => useBoundOps(area, () => {}))
  return { ...flow, leave: () => scope.stop() }
}

const areas = [
  ['bag', 'player.bag.clear', '/gm/player/bag/clear/confirm',
    { playerId: uid, bagType: 2, confirmName: '角色', confirmText: '确认清空', previewId: target.targetId + ':preview' }],
  ['gift', 'giftcode.manage', '/gm/giftcode/batches',
    { name: '批次', count: 2, maxRedemptions: 1, items: [{ itemId: 1, count: 2 }], startsAt: 0, endsAt: 0 }],
  ['switch', 'ops.switch.write', '/gm/ops/switches/spring',
    { expectedVersion: 1, enabled: false, startsAt: 0, endsAt: 0, reason }],
]
for (const [area, perm, path, params] of areas) {
  test(area + ' 未决单在暂时故障及卸载中隐藏，复核成功才恢复，不能换号换目标', async () => {
    const flow = mount(area)
    const stage = view => view.stage(perm, path, target, params, '测试操作', area !== 'bag')
    stage(flow)
    await flow.submit()
    const sent = flow.order.value
    assert.ok(sent.pending)
    assert.ok(Object.isFrozen(sent.body))
    if (area === 'gift') assert.ok(Object.isFrozen(sent.body.items[0]))
    assert.equal(writes.length, 1)
    await pause()
    assert.equal(flow.order.value, null)
    assert.throws(() => stage(flow))
    const count = calls.length
    let invoked = false
    await flow.submit()
    await flow.run(perm, () => { invoked = true })
    assert.equal(invoked, false)
    assert.equal(calls.length, count)
    flow.leave()
    const hidden = mount(area)
    assert.equal(hidden.order.value, null)
    assert.throws(() => stage(hidden))
    await resume()
    assert.equal(hidden.order.value, sent)
    hidden.leave()
    const live = mount(area)
    assert.equal(live.order.value, sent)
    live.cancel()
    assert.throws(() => stage(live))
    for (const drift of [{ route: 'other' }, { targetId: 'b'.repeat(64) }]) {
      ctx = { ...target, ...drift }
      await live.submit()
      assert.equal(live.order.value, sent)
      assert.equal(writes.length, 1)
    }
    ctx = target
    me = () => Response.json({ code: 40090 }, { status: 503 })
    await live.submit()
    assert.equal(currentUser(), null)
    assert.equal(live.order.value, null)
    await resume()
    assert.equal(live.order.value, sent)
    assert.equal(writes.length, 1)
    reply = body => Response.json({ code: 0, requestId: body.requestId })
    await live.submit(() => '已核实')
    assert.deepEqual(calls.slice(-3), ['/gm/auth/me', '/gm/ops/context', path])
    assert.deepEqual(writes, [writes[0], writes[0]])
    assert.equal(live.order.value, null)
    assert.equal(live.success.value, '已核实')
  })
}

test('超时、断网、畸形响应及连续 503 只挂起原单，恢复时不重放旧预览', async () => {
  const original = await pendingReset()
  for (const failure of [
    () => { throw new DOMException('超时', 'TimeoutError') },
    () => { throw new TypeError('模拟断网') },
    () => new Response('{'),
    () => Response.json({ ...owner, code: 0, userId: null }),
    () => Response.json({ code: 40090 }, { status: 503 }),
  ]) {
    await player.review()
    assert.equal(player.preview.value, original.order)
    me = failure
    await player.submit(password, password)
    assert.equal(currentUser(), null)
    assert.equal(player.pending.value, null)
    assert.equal(player.preview.value, null)
    await pause()
    await resume()
    assert.equal(player.pending.value, original)
    assert.equal(player.preview.value, null)
    assert.equal(writes.length, 1)
  }
})

for (const [event, change] of [
  ['401', () => Response.json({ code: 40029 }, { status: 401 })],
  ['403', () => Response.json({ code: 40032 }, { status: 403 })],
  ['退出', null],
  ['跨标签清理', null],
  ['切换账号', () => Response.json({ ...owner, userId: '7', code: 0 })],
  ['变更角色', () => Response.json({ ...owner, role: 'other', code: 0 })],
  ['撤销权限', () => Response.json({ ...owner, permissions: ['gm.me'], code: 0 })],
]) {
  test('挂起后' + event + '销毁所有区域的原单及密码证明，旧授权恢复也不复活', async () => {
    await pendingReset()
    for (const [area, perm, path, params] of areas) {
      const flow = mount(area)
      flow.stage(perm, path, target, params, '测试操作', area !== 'bag')
      await flow.submit()
      assert.ok(flow.order.value.pending)
      flow.leave()
    }
    await pause()
    if (event === '退出') await logout()
    else if (event === '跨标签清理') forgetMe()
    else {
      me = change
      await fetchMe()
    }
    await resume()
    assert.equal(player.pending.value, null)
    for (const [area] of areas) assert.equal(mount(area).order.value, null)
    assert.equal(writes.length, 4)
    await player.review('reset', { uid, reason })
    await player.submit('different', 'different')
    assert.equal(writes.length, 5)
    assert.notEqual(writes[4].body.requestId, writes[0].body.requestId)
  })
}

test('提交前仅修改授权即停止，旧的确认和证明不进入新权限范围', async () => {
  await pendingReset()
  await player.review()
  me = () => Response.json({ ...owner, code: 0, permissions: ['gm.me', 'player.rename'] })
  await player.submit(password, password)
  assert.equal(writes.length, 1)
  assert.equal(player.pending.value, null)
  assert.equal(player.preview.value, null)
  await resume()
  assert.equal(player.pending.value, null)
})

test('挂起会取消在途写入，迟到成功回执不覆盖恢复后的原单', async () => {
  const arrived = Promise.withResolvers()
  const held = Promise.withResolvers()
  reply = (_, signal) => {
    arrived.resolve(signal)
    return held.promise
  }
  await player.review('reset', { uid, reason })
  const attempt = player.submit(password, password)
  const signal = await arrived.promise
  const sent = player.pending.value
  await pause()
  assert.equal(signal.aborted, true)
  await resume()
  held.resolve(Response.json({ code: 0, requestId: sent.order.body.requestId, uid, tokenRevoke: 'revoked' }))
  await attempt
  assert.equal(player.pending.value, sent)
  assert.equal(player.receipt.value, null)
  assert.equal(writes.length, 1)
})

test('重试前撤销礼包权限，同一账号已挂载的所有原单立即失效', async () => {
  const flows = []
  for (const [area, perm, path, params] of areas) {
    const flow = mount(area)
    flow.stage(perm, path, target, params, '测试操作', area !== 'bag')
    await flow.submit()
    assert.ok(flow.order.value.pending)
    flows.push(flow)
  }
  const count = calls.length
  me = () => Response.json({ ...owner, code: 0, permissions: owner.permissions.filter(p => p !== 'giftcode.manage') })
  await flows[1].submit()
  assert.deepEqual(calls.slice(count), ['/gm/auth/me'])
  for (const flow of flows) assert.equal(flow.order.value, null)
  await resume()
  for (const [area] of areas) assert.equal(mount(area).order.value, null)
})

test('礼包创建回执晚于身份挂起，原单恢复后不得自动确认或重发', async () => {
  const [area, perm, path, params] = areas[1]
  const flow = mount(area)
  const arrived = Promise.withResolvers()
  const held = Promise.withResolvers()
  reply = (_, signal) => {
    arrived.resolve(signal)
    return held.promise
  }
  flow.stage(perm, path, target, params, '测试操作')
  const attempt = flow.submit(() => '不应回填')
  const signal = await arrived.promise
  const sent = flow.order.value
  await pause()
  assert.equal(signal.aborted, true)
  assert.equal(flow.order.value, null)
  await resume()
  held.resolve(Response.json({ code: 0, requestId: sent.body.requestId }))
  await attempt
  assert.equal(flow.order.value, sent)
  assert.equal(flow.success.value, '')
  assert.equal(writes.length, 1)
})
