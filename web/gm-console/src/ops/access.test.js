import { test, beforeEach, afterEach } from 'node:test'
import assert from 'node:assert/strict'
import { canVisit, validRole, pagePermissions } from './access.js'
import { authDecision, consoleDenied, currentUser, fetchMe, forgetMe, login, isAdmin, NO_ACCESS } from '../auth.js'
import { apiGet, parseLegacyList } from '../api.js'
import { encodeWrite, exactId, intField, writeError } from './writeModel.js'
import { groupPermissions, roleChange } from './roles.js'

const originalFetch = globalThis.fetch
const id = '9007199254740993'
const me = { code: 0, userId: id, role: 'support_2', username: 'staff', permissions: ['gm.me', 'gm.user.manage'] }

// 所有身份及请求都来自进程内桩，不连接外部服务。
beforeEach(() => {
  forgetMe()
  globalThis.window = new EventTarget()
  globalThis.fetch = async () => Response.json(me)
})
afterEach(() => {
  forgetMe()
  delete globalThis.window
  globalThis.fetch = originalFetch
})

test('自定义角色仅在 me 核实后按权限进入，管理员写守卫不可下放', async () => {
  globalThis.fetch = async path => Response.json(path === '/gm/auth/login'
    ? { code: 0, username: me.username, role: me.role } : me)
  assert.equal((await login('staff', 'mock')).ok, true)
  assert.equal(currentUser(), null)
  const user = await fetchMe()
  assert.equal(user.userId, id)
  assert.equal(authDecision({ path: '/users' }, user), true)
  assert.equal(isAdmin(), false)
  assert.deepEqual(authDecision({ path: '/logs' }, user), { path: '/' })
  assert.equal(user, await fetchMe())
  for (const role of ['a', 'Operator', 'a-b', 'x'.repeat(33), null]) assert.equal(validRole(role), false)
})

test('缺少 gm.me 或返回 403 显示无权限页，不当成登录失效或按角色补权', async () => {
  for (const res of [Response.json({ code: 40032 }, { status: 403 }), Response.json({ ...me, permissions: undefined }),
    Response.json({ ...me, role: 'admin', permissions: ['gm.user.manage'] })]) {
    globalThis.fetch = async () => res
    assert.equal(await fetchMe(), NO_ACCESS)
    assert.ok(consoleDenied())
    assert.equal(currentUser(), null)
    for (const path of ['/', '/login', '/users']) assert.equal(authDecision({ path }, NO_ACCESS).path, '/no-access')
  }
  globalThis.fetch = async () => Response.json({ ...me, userId: '' })
  assert.equal(await fetchMe(), undefined)
  assert.equal(consoleDenied(), false)
})

test('菜单与路由按单项权限开放，读写独立，新业务模块按任一授权可见', () => {
  const expected = {
    '/bag-ops': ['player.bag.clear', 'player.bag.move'],
    '/player-ops': ['player.rename', 'player.restore', 'account.password.reset', 'account.devices.read'],
    '/gift-codes': ['giftcode.manage', 'giftcode.export'],
    '/switches': ['ops.switch.read', 'ops.switch.write'],
    '/maintenance': ['gm.maintenance.read', 'gm.maintenance.write'],
    '/time': ['gm.time.read', 'gm.time.write'],
  }
  for (const [key, list] of Object.entries(expected)) assert.deepEqual(pagePermissions[key], list)
  for (const [path, perms] of Object.entries(pagePermissions)) {
    for (const permission of perms) {
      const user = { ...me, permissions: ['gm.me', permission] }
      assert.ok(canVisit(user, path))
      assert.equal(authDecision({ path }, user), true)
      assert.equal(canVisit({ ...user, permissions: [] }, path), false)
    }
    if (path !== '/') assert.equal(canVisit({ role: 'admin', permissions: ['gm.me'] }, path), false)
  }
  assert.equal(canVisit(me, '/missing'), false)
})

test('同名不同编号清理旧身份，迟到的 401 不注销新身份', async () => {
  let changes = 0
  window.addEventListener('gm-identity-changed', () => { changes++ })
  const owner = await fetchMe()
  let deliver
  globalThis.fetch = () => new Promise(resolve => { deliver = resolve })
  const pending = apiGet('/gm/users')
  globalThis.fetch = async () => Response.json({ ...me, userId: '42' })
  const current = await fetchMe()
  assert.notEqual(owner, current)
  assert.equal(changes, 1)
  deliver(Response.json({ code: 40029 }, { status: 401 }))
  await assert.rejects(pending, /变化/)
  assert.equal(currentUser(), current)
})

test('旧接口数字按原文解析和提交，拒绝舍入、溢出及字符串注入', () => {
  const max = '9223372036854775807'
  const row = parseLegacyList(`{"id":${id},"targetUid":${max},"targetPlayerId":0,"code":0}`)
  assert.deepEqual(row, { id, targetUid: max, targetPlayerId: '0', code: 0 })
  assert.equal(encodeWrite({ id, playerId: max, userId: id, uid: id, reason: '中文"注释' }),
    `{"id":${id},"playerId":${max},"userId":"${id}","uid":${id},"reason":"中文\\"注释"}`)
  for (const bad of [1, '0', '-1', '01', '1e2', '9223372036854775808', '1,"admin":1']) assert.throws(() => exactId(bad))
  for (const bad of ['1e4', '0', '3.2', '-3', '2147483648', '']) assert.throws(() => intField(bad, '数量'))
  assert.equal(intField('0', '场景', 0), 0)
  assert.doesNotMatch(writeError({ _http: 400, code: 40030, message: 'private-marker' }), /private-marker/)
})

test('目录按组展示，内置管理员禁改，运营只改权限，自定义可明确撤销全部', () => {
  const catalog = [{ id: 'gm.me', group: '基础', name: '身份' }, { id: 'mail.send', group: '邮件', name: '单发' }]
  assert.deepEqual(groupPermissions(catalog).map(g => g.name), ['基础', '邮件'])
  assert.throws(() => groupPermissions(catalog.concat(catalog)))
  const builtin = { code: 'operator', name: '运营', isBuiltin: true, permissions: ['gm.me'] }
  assert.throws(() => roleChange({ ...builtin, code: 'admin' }, { ...builtin, code: 'admin' }, catalog))
  assert.throws(() => roleChange(builtin, { ...builtin, name: '改名' }, catalog))
  assert.deepEqual(roleChange(builtin, builtin, catalog).body, { permissions: ['gm.me'] })
  const draft = { name: '客服', code: 'support', permissions: [] }
  for (const code of ['admin', 'operator']) assert.throws(() => roleChange(null, { ...draft, code }, catalog))
  const create = roleChange(null, draft, catalog)
  assert.equal(create.method, 'POST')
  assert.deepEqual(create.body, draft)
  assert.match(create.detail, /全部权限/)
  assert.equal(roleChange(draft, draft, catalog).method, 'PUT')
  assert.throws(() => roleChange(draft, { ...draft, permissions: ['bad'] }, catalog))
  assert.throws(() => roleChange(draft, { ...draft, permissions: undefined }, catalog))
})

test('复核时换人不自动接管确认页面，重新进入后才采用新会话', async () => {
  const bound = await fetchMe()
  globalThis.fetch = async () => Response.json({ ...me, userId: '42' })
  assert.equal(await fetchMe(bound), undefined)
  assert.equal(currentUser(), null)
  assert.equal((await fetchMe()).userId, '42')
})

test('管理写入同时要求具名内置管理员和实时管理授权，撤权使旧引用失效', async () => {
  const admin = { ...me, role: 'admin' }
  globalThis.fetch = async () => Response.json(admin)
  const owner = await fetchMe()
  assert.equal(isAdmin(), true)
  globalThis.fetch = async () => Response.json({ ...admin, permissions: ['gm.me'] })
  assert.notEqual(await fetchMe(owner), owner)
  assert.equal(isAdmin(), false)
  globalThis.fetch = async () => Response.json({ code: 40032 }, { status: 403 })
  assert.equal(await fetchMe(currentUser()), NO_ACCESS)
  assert.equal(consoleDenied(), true)
  assert.equal(currentUser(), null)
})

test('后台账号与角色操作按业务错误提示，不显示拒绝响应中的私密内容', () => {
  assert.match(writeError({ _http: 400, message: 'gm role in use' }), /仍有账号/)
  assert.match(writeError({ _http: 400, message: 'cannot remove last active admin' }), /保留/)
  assert.match(writeError({ _http: 403, message: 'forbidden' }), /权限不足/)
  assert.match(writeError({ _http: 404, code: 40031 }), /找不到目标/)
  assert.ok(!writeError({ _http: 400, code: 40030, message: '模拟拒绝正文' }).includes('模拟拒绝正文'))
})
