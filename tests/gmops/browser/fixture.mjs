import assert from 'node:assert/strict'
import { randomBytes, randomUUID } from 'node:crypto'

// 所有编号均为合成样本，刻意超过 JS 安全整数并且彼此不同。
export const userId = '9223372036854775801'
export const uid = '9223372036854775803'
export const playerId = '9223372036854775805'
export const batchId = '9223372036854775807'
export const targetId = 'ab91'.repeat(16)
export const route = 'test.game.isolated'
export const reason = '隔离验收工单'
export const label = '离线角色'
export const button = (page, name) => page.getByRole('button', { name, exact: true })
export const field = (page, placeholder) => page.getByPlaceholder(placeholder, { exact: true })
export const seen = (page, text) => page.getByText(text).filter({ visible: true }).first().waitFor()

// 负向断言前先等待本次输入产生的渲染，异步请求还需在测试中等待对应页面结果。
export async function absent(page, text) {
  await page.evaluate(() => new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(() => resolve()))))
  assert(!await page.getByText(text).filter({ visible: true }).count())
}

// Playwright 异常可能含输入值和 DOM 快照，仅取固定类别与测试文件行号。
export function diagnostic(error, kind) {
  const line = error.stack?.match(/[\\/](writes|access)\.mjs:(\d+):\d+/) ||
    error.stack?.match(/[\\/](fixture|run)\.mjs:(\d+):\d+/)
  const type = kind || (error.name === 'TimeoutError' ? 'timeout' : error.code === 'ERR_ASSERTION' ? 'assert' : 'error')
  return type + (line ? '@' + line[1] + '.mjs:' + line[2] : '')
}

// 输入、确认页和回执均按字面值比对操作号，不能用拼接出的新号替代。
export function orderID(value, prefix = targetId) {
  assert.equal(typeof value, 'string')
  assert(value.startsWith(prefix + ':'))
  assert.match(value.slice(prefix.length + 1), /^[a-f0-9]{8}-[a-f0-9]{4}-4[a-f0-9]{3}-[89ab][a-f0-9]{3}-[a-f0-9]{12}$/)
  return value
}

// 旧协议大整数使用解析器保留的原文字面量。新协议必须直接发送字符串。
function payload(request, bound) {
  if (request.method() === 'GET') {
    assert.equal(request.postData(), null)
    return
  }
  assert.match(request.headers()['content-type'], /^application\/json/)
  return JSON.parse(request.postData(), (key, value, ctx) => {
    if (!bound && ['playerId', 'uid'].includes(key)) {
      assert.equal(typeof value, 'number')
      return ctx.source
    }
    return value
  })
}

// 每个业务请求须在触发动作之前单独登记，且只消费一次。身份、上下文和概览允许按需重读。
export async function fixture(context, origin, assets) {
  const cookie = randomUUID()
  const queue = []
  const page = await context.newPage()
  const gm = {
    page, me: 0, contexts: 0, requests: 0, downloads: 0, expectedDownloads: 0,
    user: { userId, role: 'reviewer', username: 'ops_fixture', permissions: ['gm.me'] },
    target: { route, targetId, userId }, status: 200,
    password: randomUUID(), other: randomUUID(), secret: randomUUID(),
    gift: 'GC-' + randomBytes(8).toString('hex').toUpperCase(),
    grant(...rights) { gm.user.permissions = ['gm.me', ...rights] },
    async open(path, ...rights) {
      gm.grant(...rights)
      await page.goto(origin + path)
    },
    // 只登记即将发生的一次调用，未预期的业务请求（含连点或自动重试）会使本例失败。
    expect(method, path, respond, bound = false) {
      queue.push({ method, path, respond, bound })
    },
    async verify() {
      assert(gm.me > 0)
      assert.equal(queue.length, 0)
      assert.equal(gm.downloads, gm.expectedDownloads)
      await gm.private()
    },
    // 测试明码只允许进入指定下载。检查可见文本、存储、地址栏和可读 Cookie。
    async private() {
      const state = await page.evaluate(() => [
        document.body.innerText, location.href, document.cookie, JSON.stringify(localStorage), JSON.stringify(sessionStorage),
      ])
      const { origins } = await context.storageState({ indexedDB: true })
      if (sensitive(JSON.stringify([state, origins]))) gm.failure = 'privacy'
    },
  }
  const sensitive = content => [cookie, gm.password, gm.other, gm.gift, gm.secret].some(v => content.includes(v))
  await context.addCookies([{ name: 'gm_session', value: cookie, url: origin, httpOnly: true }])
  context.on('console', msg => { if (sensitive(msg.text())) gm.failure = 'privacy' })
  context.on('weberror', () => { gm.failure ||= 'page' })
  context.on('page', () => { gm.failure ||= 'page' })
  page.on('download', () => { gm.downloads++ })
  page.on('crash', () => { gm.failure ||= 'page' })
  await context.routeWebSocket('**/*', ws => {
    gm.failure ||= 'request'
    return ws.close()
  })

  // 同源接口只接受本轮虚拟 Cookie。绑定写入检查三头，禁止自带令牌或改用其他身份。
  async function api(request, url) {
    assert.equal(await request.headerValue('cookie'), 'gm_session=' + cookie)
    const headers = request.headers()
    assert(!('authorization' in headers || 'x-gm-token' in headers))
    const path = url.pathname + url.search
    if (request.method() === 'GET') {
      if (path === '/gm/auth/me') {
        gm.me++
        if (gm.status !== 200) return { status: gm.status, code: { 401: 40029, 403: 40032, 503: 40090 }[gm.status] }
        return gm.user
      }
      if (path === '/gm/ops/context') {
        gm.contexts++
        // 与 OpsTargetPermissions 保持一致。独立查看开关、设备或导出礼包码均无权取得写入目标。
        const writes = ['player.rename', 'player.restore', 'account.password.reset', 'player.bag.clear',
          'player.bag.move', 'giftcode.manage', 'ops.switch.write']
        if (!writes.some(p => gm.user.permissions.includes(p))) return { status: 403, code: 40032 }
        return gm.target
      }
      if (path === '/gm/health') return { natsConnected: true }
    }
    // 账号、角色、权限目录可并行加载，按方法和完整路径逐次消费，不能依赖浏览器调度顺序。
    const index = queue.findIndex(next => request.method() === next.method && path === next.path)
    assert(index >= 0)
    const [next] = queue.splice(index, 1)
    if (next.bound) {
      assert.equal(headers['x-gm-user-id'], userId)
      assert.equal(headers['x-gm-route'], route)
      assert.equal(headers['x-gm-target'], targetId)
    }
    gm.requests++
    return next.respond(payload(request, next.bound))
  }

  await context.route('**/*', async handler => {
    try {
      const request = handler.request()
      const url = new URL(request.url())
      assert.equal(url.origin, origin)
      assert(!sensitive(request.url()))
      if (url.pathname.startsWith('/gm/')) {
        const { status = 200, ...response } = await api(request, url)
        return await handler.fulfill({ status, json: { code: 0, message: 'ok', ...response },
          headers: { 'Cache-Control': 'no-store' } })
      }
      assert.equal(request.method(), 'GET')
      if (url.pathname === '/favicon.ico') return await handler.fulfill({ status: 204 })
      const asset = assets.get(request.isNavigationRequest() ? '/index.html' : url.pathname)
      assert(asset)
      await handler.fulfill(asset)
    } catch (error) {
      gm.failure ||= diagnostic(error, 'request')
      await handler.abort().catch(() => {})
    }
  })
  return gm
}
