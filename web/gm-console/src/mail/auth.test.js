import { test, beforeEach, afterEach } from 'node:test'
import assert from 'node:assert/strict'
import { authDecision, currentUser, fetchMe, forgetMe, isAdmin, localDestination, login, logout } from '../auth.js'
import { installMailSession, loadOrder, MAIL_RESET, MAX_AGE, storeOrder } from './session.js'
import { newOrder } from './service.js'

const session = {
  permissions: ['gm.me', 'gm.user.manage', 'gm.player.read', 'mail.context', 'mail.read', 'mail.send', 'mail.send_all', 'mail.resume'],
  code: 0, username: 'mock-a', displayName: '模拟甲', role: 'admin', userId: '9007199254740993',
  environment: 'fixture', remoteSubject: 'fixture.route', targetId: 'f'.repeat(64), maxItems: 10,
}
const mail = { path: '/mail', fullPath: '/mail', meta: {} }
const loginRoute = { path: '/login', fullPath: '/login', meta: { public: true } }
const originalFetch = globalThis.fetch
let pending, signals, respond

// 每个用例都使用隔离的浏览器存储和请求桩，不存在网络回退。
beforeEach(() => {
  forgetMe()
  signals = []
  const cache = new Map()
  globalThis.document = new EventTarget()
  globalThis.window = Object.assign(new EventTarget(), {
    localStorage: { setItem: key => signals.push(key) },
    sessionStorage: {
      getItem: key => cache.get(key), setItem: (key, value) => cache.set(key, value),
      removeItem: key => cache.delete(key),
    },
  })
  installMailSession()
  window.addEventListener(MAIL_RESET, forgetMe)
  globalThis.fetch = (path, options) => {
    assert.ok(path.startsWith('/gm/auth/'))
    assert.equal(options.credentials, 'include')
    return respond(path, options)
  }
  respond = () => Response.json(session)
  pending = newOrder(session, { op: 'send', body: { playerId: '12', title: '模拟', content: '待核对', items: [] } })
  pending.deadline = Date.now() + MAX_AGE
  storeOrder(pending)
})

afterEach(() => {
  window.dispatchEvent(new Event('gm-identity-changed'))
  globalThis.fetch = originalFetch
  delete globalThis.window
  delete globalThis.document
})

test('身份复查遇 503、断网或非法角色，隐藏旧权限、不跳登录、不清其他标签及原单', async () => {
  for (const failure of [
    () => Response.json(session, { status: 503 }),
    () => { throw new TypeError('模拟断网') },
    () => new Response('bad json'),
    () => Response.json({ ...session, role: 'bad-role' }),
    () => Response.json({ ...session, code: 40076 }),
  ]) {
    respond = () => Response.json(session)
    assert.equal(authDecision(mail, await fetchMe()), true)
    assert.ok(isAdmin())
    respond = failure
    const unknown = await fetchMe()
    assert.equal(unknown, undefined)
    assert.equal(currentUser(), null)
    assert.equal(isAdmin(), false)
    for (const route of [mail, loginRoute]) {
      const decision = authDecision(route, unknown)
      assert.equal(decision.path, '/auth-retry')
      assert.equal(decision.query.redirect, route.fullPath)
    }
    assert.deepEqual(signals, [])
    assert.deepEqual(loadOrder(session), pending)
  }
  respond = () => Response.json({ ...session, role: 'operator', permissions: ['gm.me', 'mail.context'] })
  const user = await fetchMe()
  assert.equal(authDecision(mail, user), true)
  assert.deepEqual(authDecision({ path: '/users', meta: {} }, user), { path: '/' })
  assert.equal(isAdmin(), false)
})

test('真正 401 才清除原单并转登录，显式退出也清除', async () => {
  respond = () => Response.json({ code: 40029 }, { status: 401 })
  const user = await fetchMe()
  assert.equal(user, null)
  assert.equal(authDecision(mail, user).path, '/login')
  assert.equal(authDecision(loginRoute, user), true)
  assert.equal(loadOrder(session), null)
  assert.equal(signals.length, 1)
  storeOrder(pending)
  respond = () => Response.json({ code: 0 })
  await logout()
  assert.equal(loadOrder(session), null)
  assert.equal(signals.length, 2)
})

test('登录暂时失败不发清理信号，恢复后识别切人并清理', async () => {
  await fetchMe()
  respond = () => Response.json({ code: 40076 }, { status: 503 })
  assert.equal((await login('mock-a', 'mock-input')).ok, false)
  assert.equal(await fetchMe(), undefined)
  assert.deepEqual(signals, [])
  assert.deepEqual(loadOrder(session), pending)
  respond = () => Response.json({ ...session, username: 'mock-b' })
  assert.equal((await fetchMe()).username, 'mock-b')
  assert.equal(loadOrder(session), null)
  assert.equal(signals.length, 1)
})

test('旧 401 不能抹掉新身份，退出后迟到的成功响应不能恢复权限', async () => {
  let deliver
  respond = () => new Promise(resolve => { deliver = resolve })
  const old = fetchMe()
  respond = () => Response.json(session)
  await fetchMe()
  deliver(Response.json({}, { status: 401 }))
  await old
  assert.equal(isAdmin(), true)
  assert.deepEqual(signals, [])
  respond = () => new Promise(resolve => { deliver = resolve })
  const late = fetchMe()
  respond = () => Response.json({ code: 0 })
  await logout()
  deliver(Response.json(session))
  await late
  assert.equal(currentUser(), null)
})

test('重试仅保留站内目的页，不能循环或跳到外部地址', () => {
  assert.equal(localDestination('/mail?tab=job'), '/mail?tab=job')
  for (const path of ['//invalid.example', 'https://invalid.example', '/auth-retry?redirect=/mail', null]) {
    assert.equal(localDestination(path), '/')
  }
})
