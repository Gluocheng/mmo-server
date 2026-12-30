import { test, beforeEach, afterEach } from 'node:test'
import assert from 'node:assert/strict'
import { shallowRef } from 'vue'
import {
  canMail, claimItems, CONFIRM_ALL, isId, mailContext, mergeItems, readJob, readPage, sendBody, shouldPoll,
} from './model.js'
import { fetchJob, fetchPage, fetchPlayer, postOrder, newOrder } from './service.js'
import { clearOrder, installMailSession, loadOrder, MAIL_RESET, MAX_AGE, resetMailSession, storeOrder } from './session.js'
import { useOrders } from './orders.js'

const id = '9007199254740993'
const targetId = 'a'.repeat(64)
const account = {
  permissions: ['gm.me', 'gm.user.manage', 'gm.player.read', 'mail.context', 'mail.read', 'mail.send', 'mail.send_all', 'mail.resume'],
  userId: id, username: 'mock-admin', role: 'admin', environment: 'fixture',
  remoteSubject: 'fixture.remote.game.1', targetId, maxItems: 10,
}
const form = { all: false, playerId: id, title: '补偿', sender: '', content: '请查收', days: '30', items: [] }
const job = {
  jobId: id, mailId: '42', status: 'paused', pauseVersion: id, total: '100', success: '30',
  failed: '20', retries: 6, consecutiveFailures: 5, lastError: '模拟异常',
  createdAt: '1000000000', updatedAt: '1000000010', targetId,
}
const resume = { op: 'resume', body: { reason: '已排障', jobId: id, pauseVersion: id }, job }
const single = { op: 'send', body: sendBody(form, account, []), playerName: '测试角色' }
const all = { op: 'send-all', body: sendBody({ ...form, playerId: '', all: true }, account, []) }

let calls, routes, manager, refreshed, storage
const originalFetch = globalThis.fetch

// 仅用内存桩，任何未声明的路径都直接失败，绝不调用真实 fetch。
beforeEach(() => {
  storage = new Map()
  globalThis.document = new EventTarget()
  globalThis.window = Object.assign(new EventTarget(), {
    sessionStorage: {
      getItem: key => storage.get(key),
      setItem: (key, value) => storage.set(key, value),
      removeItem: key => storage.delete(key),
    },
  })
  calls = []
  routes = { '/gm/mail/context': () => account, '/gm/auth/me': () => account }
  globalThis.fetch = async (url, options) => {
    calls.push({ url, ...options })
    assert.ok(routes[url], '未配置请求桩 ' + url)
    const response = await routes[url](options)
    return new Response(JSON.stringify({ code: 0, ...response }), { status: response.statusCode || 200 })
  }
  refreshed = []
  manager = useOrders(shallowRef(account), () => manager.reset(), value => refreshed.push(value))
})

// 清掉测试定时器，归还进程级桩。
afterEach(() => {
  manager.reset()
  clearOrder()
  delete globalThis.window
  delete globalThis.document
  globalThis.fetch = originalFetch
})

test('拒绝被舍入、非十进制和越界的编号，禁止用路由替代实际目标', () => {
  assert.ok(isId(id))
  assert.ok(isId('9223372036854775807'))
  for (const bad of [9007199254740992, '01', '-1', '0', '1e3', '9223372036854775808']) assert.ok(!isId(bad))
  assert.throws(() => mailContext({ ...account, targetId: '' }))
  assert.throws(() => mailContext({ ...account, userId: 1 }))
  assert.throws(() => mailContext({ ...account, maxItems: 0 }))
  assert.throws(() => mailContext({ ...account, role: 'bad-role' }))
})

test('附件合并排序、目录降级、配置上限和正 int32 边界', () => {
  const a = { itemId: 7, count: '2' }
  const b = { itemId: 3, count: '1' }
  assert.deepEqual(mergeItems([a, b, { ...a, count: '3' }], 2),
    [{ itemId: 3, count: 1 }, { itemId: 7, count: 5 }])
  assert.throws(() => mergeItems([a, b], 1))
  assert.throws(() => mergeItems([a, { ...a, count: '2147483647' }], 10))
  for (const count of ['-1', '', '0', '1.3', '1e2']) assert.throws(() => mergeItems([{ ...a, count }], 10))
  assert.throws(() => sendBody({ ...form, items: [a] }, account, []))
  assert.equal(single.body.sender, '系统')
  assert.throws(() => sendBody({ ...form, playerId: '' }, account, []))
  assert.throws(() => sendBody({ ...form, all: true }, account, []))
  assert.equal(sendBody({ ...form, title: '🎁'.repeat(64) }, account, []).title.length, 128)
  assert.throws(() => sendBody({ ...form, content: ' '.repeat(4) }, account, []))
  assert.throws(() => newOrder({ ...account, role: 'operator', permissions: ['gm.me', 'mail.context', 'mail.send'] }, all))
})

test('查角需目标、未删除和唯一匹配，查任务禁止同路由换库', async () => {
  const row = { playerId: id, name: '演练角色', deleted: false }
  const path = '/gm/player?playerId=' + id
  routes[path] = () => ({ targetId, list: [row] })
  assert.equal((await fetchPlayer(id, account)).playerId, id)
  for (const bad of [{ list: [row] }, { targetId, list: [row, row] }, { targetId, list: [{ ...row, deleted: true }] }]) {
    routes[path] = () => bad
    await assert.rejects(fetchPlayer(id, account))
  }
  routes['/gm/mail/job?jobId=' + id] = () => ({ ...job, targetId: 'b'.repeat(64) })
  await assert.rejects(fetchJob(id, account))
})

test('历史查询不用空角色参数，领取可翻第二页，异常响应不当作空表', async () => {
  routes['/gm/mail/list?page=1&pageSize=20'] = () => ({ total: '0', list: [] })
  assert.equal((await fetchPage(false, '', 1)).hasNext, false)
  const claim = { id: '21', mailId: '42', playerId: id, playerMailId: '71', createdAt: '123', items: '' }
  routes['/gm/mail/claims?page=2&pageSize=20&playerId=' + id] = () => ({ total: '21', list: [claim] })
  assert.deepEqual((await fetchPage(true, id, 2)).list, [claim])
  assert.equal(readPage({ total: id, list: [claim] }, true, id, 1).hasNext, true)
  await assert.rejects(fetchPage(true, '', 1))
  for (const data of [{}, { total: '1', list: [] }, { total: 0, list: [] }, { total: '1', list: [claim] }]) {
    assert.throws(() => readPage(data, true, '999', 1))
  }
  assert.equal(claimItems(''), null)
  assert.equal(claimItems('内部异常'), null)
  assert.equal(claimItems('[{"ItemID":1,"Count":-1}]'), null)
  assert.deepEqual(claimItems('[{"ItemID":7,"Count":3,"Secret":"忽略"}]'), [{ itemId: 7, count: 3 }])
})

test('失败批人数不重复扣除，大整数进度和完成条件准确', () => {
  assert.equal(readJob(job, id).remaining, '70')
  assert.equal(readJob({ ...job, total: id, success: '1' }, id).remaining, '9007199254740992')
  assert.throws(() => readJob({ ...job, status: 'completed' }, id))
  assert.throws(() => readJob({ ...job, pauseVersion: '0' }, id))
  assert.equal(readJob({ ...job, status: 'completed', success: '0', total: '0', failed: '0' }, id).remaining, '0')
  for (const status of ['running', 'pending', 'retrying']) assert.equal(shouldPoll({ status }), true)
  for (const status of ['paused', 'expired', 'completed']) assert.equal(shouldPoll({ status }), false)
})

test('全服须手输确认，双击只发一次，使用冻结参数、身份头及完整回执', async () => {
  const draft = structuredClone(all)
  routes['/gm/mail/send-all'] = () => ({ mailId: '42', jobId: id })
  await manager.review(draft)
  draft.body.title = '已修改'
  manager.confirmation.value = '确认'
  await manager.submit()
  assert.deepEqual(calls.map(c => c.url), ['/gm/auth/me', '/gm/mail/context'])
  manager.confirmation.value = CONFIRM_ALL
  await Promise.all([manager.submit(), manager.submit()])
  const writes = calls.filter(c => c.method === 'POST')
  assert.equal(writes.length, 1)
  const [post] = writes
  assert.equal(post.url, '/gm/mail/send-all')
  assert.equal(post.credentials, 'include')
  assert.equal(post.headers['X-GM-Mail-User-Id'], id)
  assert.equal(post.headers['X-GM-Mail-Target'], targetId)
  assert.equal(post.headers['X-GM-Mail-Route'], account.remoteSubject)
  const body = JSON.parse(post.body)
  assert.equal(body.title, form.title)
  assert.ok(!('playerId' in body) && !('operator' in body))
  assert.ok(body.requestId.startsWith(targetId + ':'))
  assert.equal(manager.receipt.value.jobId, id)
  assert.deepEqual(refreshed, [id])
  assert.equal(storage.size, 0)
})

test('切换账号、路由或目标后拒绝提交，不接受不完整的预览上下文', async () => {
  for (const patch of [{ userId: '99' }, { role: 'operator' }, { remoteSubject: 'other' }, { targetId: 'f'.repeat(64) }]) {
    routes['/gm/mail/context'] = () => account
    await manager.review(single)
    assert.ok(manager.preview.value)
    routes['/gm/mail/context'] = () => ({ ...account, ...patch })
    await manager.submit()
    assert.equal(manager.preview.value, null)
    await assert.rejects(postOrder(newOrder(account, single), { ...account, ...patch }))
  }
  assert.equal(calls.some(c => c.method === 'POST'), false)
})

test('首次超时，刷新后 40070、40075、403 仍保留原号，不续期，成功后清除', async () => {
  const path = '/gm/mail/send'
  routes[path] = () => { throw new Error('模拟断网') }
  await manager.review(single)
  await manager.submit()
  const first = manager.pending.value
  assert.ok(first)
  manager.reset()
  manager.restore()
  for (const code of [40070, 40075, 40032]) {
    routes[path] = () => ({ code, statusCode: code === 40032 ? 403 : 200 })
    await manager.review()
    await manager.submit()
    assert.deepEqual(manager.pending.value, first)
    assert.deepEqual(loadOrder(account), first)
  }
  routes[path] = () => ({ mailId: '2', playerMailId: id })
  await manager.review()
  await manager.submit()
  assert.equal(manager.receipt.value.playerMailId, id)
  assert.equal(storage.size, 0)
  const posts = calls.filter(c => c.method === 'POST')
  assert.equal(posts.length, 5)
  assert.equal(new Set(posts.map(c => c.body)).size, 1)
  assert.equal(JSON.parse(posts[0].body).playerId, id)
})

test('首次明确拒绝释放原单，空回执、40076、503 和 504 均进入待核对', async () => {
  for (const [response, unknown] of [[{ code: 40070 }, false], [{}, true], [{ code: 40076 }, true],
    [{ statusCode: 503 }, true], [{ statusCode: 504 }, true]]) {
    manager.reset()
    clearOrder()
    routes['/gm/mail/send'] = () => response
    await manager.review(single)
    await manager.submit()
    assert.equal(!!manager.pending.value, unknown)
    assert.equal(manager.receipt.value, null)
  }
})

test('同账号换库不可见、不改绑，过期和切人清除', () => {
  const order = { ...newOrder(account, single), deadline: Date.now() + MAX_AGE }
  storeOrder(order)
  assert.throws(() => loadOrder({ ...account, targetId: 'f'.repeat(64) }))
  assert.deepEqual(loadOrder(account), order)
  assert.equal(loadOrder({ ...account, userId: '34' }), null)
  assert.equal(storage.size, 0)
  storeOrder({ ...order, deadline: Date.now() - 1 })
  assert.equal(loadOrder(account), null)
  assert.equal(storage.size, 0)
})

test('概览硬刷新无接口请求，暂存按原单剩余时间清除，页面恢复不续期', t => {
  t.mock.timers.enable({ apis: ['Date', 'setTimeout'], now: 1000000 })
  // 模拟整页导航后只剩 sessionStorage，旧定时器已销毁。
  const deadline = Date.now() + 12000
  storage.set('gm.mail.pending.v1', JSON.stringify({ ...newOrder(account, single), deadline }))
  installMailSession()
  t.mock.timers.tick(6000)
  window.dispatchEvent(new Event('pageshow'))
  t.mock.timers.tick(5999)
  assert.equal(storage.size, 1)
  t.mock.timers.tick(1)
  assert.equal(storage.size, 0)
  assert.equal(calls.length, 0)
})

test('后台计时器挂起后恢复即清理，启动时丢弃损坏、过期或超期缓存', t => {
  t.mock.timers.enable({ apis: ['Date', 'setTimeout'], now: 1000000 })
  const key = 'gm.mail.pending.v1'
  const order = newOrder(account, single)
  const raw = deadline => JSON.stringify({ ...order, deadline })
  storage.set(key, raw(Date.now() + 5000))
  installMailSession()
  t.mock.timers.setTime(Date.now() + 5100)
  document.dispatchEvent(new Event('visibilitychange'))
  assert.equal(storage.size, 0)
  for (const bad of ['', '{', 'null', '{}', raw(0), raw('123'), raw(Date.now() + MAX_AGE + 1)]) {
    storage.set(key, bad)
    window.dispatchEvent(new Event('pageshow'))
    assert.equal(storage.size, 0)
  }
  assert.equal(calls.length, 0)
})

test('暂存不可用时绝不发送，回执范围矛盾时不能显示成功', async () => {
  const save = window.sessionStorage.setItem
  window.sessionStorage.setItem = () => { throw new Error('模拟存储限制') }
  await manager.review(single)
  await manager.submit()
  assert.match(manager.error.value, /未提交/)
  assert.ok(!calls.some(c => c.method === 'POST'))
  window.sessionStorage.setItem = save
  routes['/gm/mail/send'] = () => ({ mailId: '1', jobId: '2', playerMailId: '3' })
  await manager.review(single)
  await manager.submit()
  assert.ok(manager.pending.value)
  assert.equal(manager.receipt.value, null)
})

test('确认中途退出时作废在途回调，跨标签通知不含账号和邮件载荷', async () => {
  const signals = []
  window.localStorage = { setItem: (key, value) => signals.push([key, value]) }
  window.addEventListener(MAIL_RESET, manager.reset)
  await manager.review(single)
  const writing = manager.submit()
  resetMailSession()
  await writing
  assert.equal(manager.preview.value, null)
  assert.equal(calls.some(c => c.method === 'POST'), false)
  assert.equal(signals.length, 1)
  assert.match(signals[0][1], /^\d+$/)
  storeOrder({ ...newOrder(account, single), deadline: Date.now() + MAX_AGE })
  resetMailSession()
  assert.equal(storage.size, 0)
})

test('恢复前版本变化取消，超时重试沿用原号、原版本和原因，旧回执只触发重新查询', async () => {
  const path = '/gm/mail/job?jobId=' + id
  const newer = { ...job, pauseVersion: '9007199254740994' }
  routes[path] = () => newer
  await manager.review(resume)
  await manager.submit()
  assert.equal(calls.some(c => c.method === 'POST'), false)
  assert.match(manager.error.value, /暂停版本/)
  routes[path] = () => job
  routes['/gm/mail/resume'] = () => ({ code: 40076 })
  await manager.review(resume)
  await manager.submit()
  routes[path] = () => newer
  routes['/gm/mail/resume'] = () => ({ ...job, status: 'pending' })
  await manager.review()
  await manager.submit()
  const writes = calls.filter(c => c.method === 'POST')
  assert.equal(writes.length, 2)
  assert.equal(writes[0].body, writes[1].body)
  assert.equal(JSON.parse(writes[0].body).pauseVersion, id)
  assert.equal(JSON.parse(writes[0].body).reason, resume.body.reason)
  assert.equal(manager.receipt.value.jobId, id)
  assert.deepEqual(refreshed, [id, id, id])
})

test('邮件自定义角色逐项授权，旧缓存权限不能复用，确认前撤权不发送', async () => {
  const limited = { ...account, role: 'support', permissions: ['gm.me', 'mail.context', 'mail.send_all'] }
  assert.doesNotThrow(() => mailContext(limited))
  const order = newOrder(limited, all)
  assert.equal(order.context.permissions, undefined)
  assert.throws(() => newOrder(limited, single))
  assert.throws(() => newOrder(limited, resume))
  await assert.rejects(postOrder(order, { ...limited, permissions: ['gm.me', 'mail.context'] }))
  routes['/gm/mail/context'] = () => limited
  routes['/gm/auth/me'] = () => limited
  manager = useOrders(shallowRef(limited), () => manager.reset(), () => {})
  await manager.review(all)
  assert.ok(manager.preview.value)
  manager.confirmation.value = CONFIRM_ALL
  routes['/gm/auth/me'] = () => ({ ...limited, permissions: ['gm.me', 'mail.context'] })
  await manager.submit()
  assert.equal(manager.preview.value, null)
  assert.equal(calls.some(c => c.method === 'POST'), false)
})

test('邮件各操作按核对链逐项放行，不能从角色名推断授权', () => {
  const required = {
    read: ['mail.read'],
    send: ['gm.player.read', 'mail.read', 'mail.send'],
    'send-all': ['mail.send_all'],
    resume: ['mail.read', 'mail.resume'],
  }
  for (const [op, grants] of Object.entries(required)) {
    const permissions = ['gm.me', 'mail.context', ...grants]
    for (const role of ['operator', 'support', 'admin']) {
      assert.ok(canMail({ ...account, role, permissions }, op))
      for (const drop of permissions) {
        assert.equal(canMail({ ...account, role, permissions: permissions.filter(p => p !== drop) }, op), false)
      }
    }
  }
  assert.equal(canMail(account, 'unknown'), false)
})
