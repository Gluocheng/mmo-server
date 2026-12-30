import assert from 'node:assert/strict'
import { job, mail, operatorPermissions, player, receipt, target, unsafeText, version } from './stub.mjs'

// 控制台实际加载、浏览器断网、隔离存储和协议桩有独立自检。此处不声明验证了邮件页面。
export async function preflight({ page, context, origin, gm }) {
  await page.goto(origin)
  await page.getByText('已连接', { exact: true }).waitFor()
  // navigator.onLine 受 Chromium 版本影响。直接以本轮虚拟地址验证浏览器中断路径。
  await context.route(origin + '/intercept-probe', route => route.abort('internetdisconnected'), { times: 1 })
  assert(await page.evaluate(() => fetch('/intercept-probe').then(() => false, () => true)))
  const model = await page.evaluate(async () => {
    const read = path => fetch('/gm/mail/' + path).then(r => r.json())
    const a = await read('list')
    const b = await read('list?page=2')
    const c = await read('claims?playerId=' + a.list[0].playerId + '&page=2')
    return [a.list.length, b.list.length, a.list[0].playerId, c.list[0].playerMailId]
  })
  assert.deepEqual(model, [20, 1, player, receipt])
  await page.evaluate(() => sessionStorage.setItem('isolation-check', 'only-first-tab'))
  const other = await context.newPage()
  await other.goto(origin)
  assert.equal(await other.evaluate(() => sessionStorage.getItem('isolation-check')), null)
  assert.equal(gm.writes.length, 0)
}


// 仅经可见界面与浏览器存储取证，不注入 Vue 状态，也不调用待测模块。
const text = (page, label) => page.getByText(label, { exact: true }).filter({ visible: true }).first()
const button = (page, name) => page.getByRole('button', { name, exact: true }).filter({ visible: true }).last()
const field = (page, pattern) => page.getByPlaceholder(pattern).filter({ visible: true }).last()
const seen = (page, pattern) => page.getByText(pattern).filter({ visible: true }).first().waitFor()
const storage = page => page.evaluate(() => JSON.stringify(sessionStorage))
const jobs = gm => gm.reads.filter(r => r.key === 'mail/job')
const confirmAll = '确认全服发送'
const secret = '仅限隔离测试的草稿'
const privateBody = '自定义角色的未提交正文'
const repair = '隔离环境已修复'
const blocked = async control => !(await control.isVisible()) || await control.isDisabled()

// 以渲染帧作为输入后的同步点，异步步骤还须等待相应的界面或请求事件。
async function render(page) {
  await page.evaluate(() => new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(() => resolve()))))
}

// 从菜单进入默认历史页，确保路径、账号以及普通历史加载真实可用。
async function open({ page, origin }) {
  await page.goto(origin)
  await text(page, '邮件管理').click()
  await page.waitForURL(origin + '/mail')
  await seen(page, '历史21号')
}

async function lookupJob(page) {
  await text(page, '投递任务').click()
  await field(page, /任务/).fill(job)
  await button(page, /查询/).click()
  await seen(page, /已暂停|投递中|已过期|无目标|投递进度不一致/)
}

// 创建表单仍为可编辑状态，以便逐项覆盖核对和附件边界。
async function draft(page, all = false) {
  await text(page, '新建邮件').click()
  if (all) await text(page, '全服').click()
  else {
    await field(page, /角色/).fill(player)
    await button(page, /核对/).click()
    await seen(page, '隔离玩家')
  }
  await field(page, /标题/).fill(secret)
  await field(page, /邮件正文/).fill(unsafeText)
}

async function preview(page) {
  await button(page, /预览/).click()
  await submit(page).waitFor()
  await text(page, unsafeText).waitFor()
  assert.equal(await page.locator('[data-gm-probe]').count(), 0, '正文不能解释为 HTML')
}

const submit = page => button(page, /^(确认单发|创建全服任务|按原单重试|确认恢复)$/)
const retry = page => button(page, '复核原单')
const confirmation = page => field(page, /确认全服发送|手输/)

// 在按钮尚未重绘前派发两次实际 click 事件，验证提交代码自身的同步互斥。
async function doubleSubmit(page) {
  const control = submit(page)
  assert(await control.isEnabled())
  await control.evaluate(el => { el.click(); el.click() })
}

// 仅比较本例模拟 API 收到的实际请求，明确检查三种绑定的精度和原样重放。
function verifyPost(gm, key, prior = 0) {
  assert.equal(gm.writes.length, prior + 1)
  const sent = gm.writes[prior]
  assert.equal(sent.rejected, false)
  assert.equal(sent.key, 'mail/' + key)
  assert.deepEqual([sent.userId, sent.remoteSubject, sent.targetId], [gm.me.userId, gm.binding.remoteSubject, target])
  assert.match(sent.body.requestId, /^[a-f0-9]{64}:[a-f0-9-]{36}$/)
  return sent.body
}

// 未知结果在刷新前后都应保留，禁止自动重发。
async function unknown(t, fault = 504, all = false) {
  const { gm, page } = t
  const prior = gm.writes.length
  gm.results.push(fault)
  await open(t)
  await draft(page, all)
  await preview(page)
  if (all) await confirmation(page).fill(confirmAll)
  await doubleSubmit(page)
  await page.getByText(/原单结果待核对|单人邮件已投递|已建任务/).filter({ visible: true }).first().waitFor()
  assert(!await text(page, '单人邮件已投递').isVisible(), '异常回执被当作已投递')
  await retry(page).waitFor()
  const original = verifyPost(gm, all ? 'send-all' : 'send', prior)
  assert((await storage(page)).includes(original.requestId))
  assert(!await page.evaluate(() => JSON.stringify(localStorage).includes('仅限隔离测试的草稿')))
  return original
}

async function resumePreview(page) {
  await lookupJob(page)
  await seen(page, version)
  await field(page, /修复原因/).fill(repair)
  await button(page, '核查恢复').click()
  await submit(page).waitFor()
}

// 下拉选项在独立浮层，限制点击区域，避免误选表单里已有的相同文本。
async function addItems(page, quantities) {
  for (const qty of quantities) {
    await button(page, '添加附件').click()
    await page.locator('.n-base-selection-input:visible').last().click()
    await page.locator('.n-base-select-option:visible').filter({ hasText: '隔离药水' }).click()
    await field(page, /每人数量/).fill(qty)
  }
}

// 等待守卫实际收到指定 HTTP 状态，避免将旧页面或邮件接口的故障误作身份复核。
async function checkSession(page, status, action) {
  const [response] = await Promise.all([
    page.waitForResponse(r => new URL(r.url()).pathname === '/gm/auth/me'),
    action(),
  ])
  assert.equal(response.status(), status)
  const body = await response.json()
  assert.equal(body.code, { 200: 0, 401: 40029, 403: 40032, 503: 40090 }[status])
  if (status === 503) {
    await seen(page, '暂时无法核实登录身份')
    const url = new URL(page.url())
    assert.equal(url.pathname, '/auth-retry')
    assert.equal(url.searchParams.get('redirect'), '/mail')
    assert(!await field(page, /用户名/).isVisible())
    assert(!await retry(page).isVisible())
    assert(!(await page.locator('body').innerText()).includes(secret))
  }
  return body
}

export const checks = {
  async '会话复核 · 503 不跨标签抹单，重试恢复原页且不续期' (t) {
    const { page, context, gm } = t
    await page.clock.install()
    const first = await unknown(t)
    const other = await context.newPage()
    const second = await unknown({ ...t, page: other })
    assert.notEqual(first.requestId, second.requestId)
    const before = await storage(page)
    const there = await storage(other)
    await page.clock.fastForward(13 * 60 * 1000)
    gm.authUnavailable = true
    const reads = gm.reads.length
    await checkSession(page, 503, () => page.reload())
    await checkSession(page, 503, () => button(page, '重试').click())
    assert.equal(gm.reads.length, reads, '未核实身份时读取了业务数据')
    assert.equal(await storage(page), before)
    assert.equal(await storage(other), there)
    assert(await retry(other).isVisible())
    gm.authUnavailable = false
    await checkSession(page, 200, () => button(page, '重试').click())
    await retry(page).waitFor()
    assert.equal(new URL(page.url()).pathname, '/mail')
    assert.equal(await storage(page), before)
    assert.equal(await storage(other), there)
    await page.clock.fastForward(121000)
    await seen(page, /暂存已到期/)
    assert(!(await storage(page)).includes(first.requestId))
    assert.equal(gm.writes.length, 2)
  },

  async '会话复核 · 在 503 提示页到期，恢复后不可找回或自动重发' (t) {
    const { page, gm } = t
    await page.clock.install()
    const first = await unknown(t)
    await page.clock.fastForward(13 * 60 * 1000)
    gm.authUnavailable = true
    await checkSession(page, 503, () => page.reload())
    assert((await storage(page)).includes(first.requestId))
    await page.clock.fastForward(121000)
    const after = await storage(page)
    assert(!after.includes(first.requestId) && !after.includes(secret))
    gm.authUnavailable = false
    await checkSession(page, 200, () => button(page, '重试').click())
    await seen(page, '历史21号')
    assert(!await retry(page).isVisible())
    assert.equal(gm.writes.length, 1)
  },

  async '会话复核 · 503 后确实返回 401，跳转登录并跨标签清理' (t) {
    const { page, gm, context } = t
    const first = await unknown(t)
    const other = await context.newPage()
    const second = await unknown({ ...t, page: other })
    gm.authUnavailable = true
    await checkSession(page, 503, () => page.reload())
    assert((await storage(page)).includes(first.requestId))
    assert((await storage(other)).includes(second.requestId))
    gm.authUnavailable = false
    gm.signedIn = false
    await checkSession(page, 401, () => button(page, '重试').click())
    await field(page, /用户名/).waitFor()
    assert.equal(new URL(page.url()).pathname, '/login')
    await seen(other, /登录身份或目标已变化/)
    for (const [tab, order] of [[page, first], [other, second]]) {
      const after = await storage(tab)
      assert(!after.includes(order.requestId) && !after.includes(secret))
      assert(!await retry(tab).isVisible())
    }
    assert.equal(gm.writes.length, 2)
  },

  async '过期缓存 · 未决后在概览硬刷新仍按原始期限清除正文' (t) {
    const { page, gm, origin } = t
    await page.clock.install()
    const original = await unknown(t)
    // 整页刷新会销毁先前文档中的定时器，sessionStorage 在同一标签内仍然保留。
    await page.goto(origin)
    await seen(page, '已连接')
    await page.clock.fastForward(16 * 60 * 1000)
    const after = await storage(page)
    assert(!after.includes(original.requestId) && !after.includes(secret), '离开邮件页后原单号或正文超过 15 分钟仍在 sessionStorage')
    assert.equal(gm.writes.length, 1)
  },

  async '附件合并溢出 · 禁止进入确认框' (t) {
    const { page, gm } = t
    await open(t)
    await draft(page)
    await addItems(page, ['2147483647', '1'])
    await button(page, '预览邮件').click()
    await seen(page, /合并后不能超过/)
    assert(!await submit(page).isVisible())
    assert.equal(gm.writes.length, 0)
  },

  async '桌面小窗 · 长正文仍可滚动复核和取消' (t) {
    const { page, gm } = t
    await page.setViewportSize({ width: 1024, height: 720 })
    await open(t)
    await draft(page, true)
    await field(page, /邮件正文/).fill('长'.repeat(2000))
    await button(page, '预览邮件').click()
    await confirmation(page).fill(confirmAll)
    await submit(page).scrollIntoViewIfNeeded()
    // 只做可操作性检查，取消不应产生业务请求。
    await submit(page).click({ trial: true })
    const bounds = await submit(page).boundingBox()
    assert(bounds.x >= 0 && bounds.x + bounds.width <= 1024 && bounds.y >= 0 && bounds.y + bounds.height <= 720)
    await button(page, '返回修改').click()
    await submit(page).waitFor({ state: 'hidden' })
    assert.equal(gm.writes.length, 0)
  },

  async '异常回执 · 单发同时带任务号和收件号应保留原单' (t) {
    await unknown(t, 'contradictory')
  },

  async '任务矛盾与空目标 · 不虚报投递成功' (t) {
    const { page, gm } = t
    gm.job.status = 'completed'
    await open(t)
    await lookupJob(page)
    await seen(page, /投递进度不一致/)
    assert(!await text(page, '投递完成').isVisible())
    Object.assign(gm.job, { total: '0', success: '0', failed: '0' })
    await button(page, '查询').click()
    await seen(page, '无目标')
    assert.equal(gm.writes.length, 0)
  },

  async '查询与领取 · 分页、同信错收件、快照、纯文本' (t) {
    const { page, gm } = t
    await open(t)
    const rows = page.locator('tbody:visible tr')
    assert.equal(await rows.count(), 20)
    await text(page, '展开原文').click()
    await text(page, unsafeText).waitFor()
    assert.equal(await page.locator('[data-gm-probe]').count(), 0)
    await button(page, '下一页').click()
    await text(page, '历史1号').waitFor()
    assert.equal(await rows.count(), 1)
    await field(page, /角色/).fill(player)
    await button(page, '查询').click()
    await seen(page, '历史21号')
    assert.deepEqual(gm.reads.at(-1).q, { playerId: player, page: '1', pageSize: '20' })
    await rows.first().getByRole('button', { name: '查领取' }).click()
    await seen(page, /本页未匹配/)
    await seen(page, '快照不可用')
    assert.equal(await text(page, '已匹配').count(), 0)
    assert.equal(gm.reads.at(-1).q.playerId, player)
    await button(page, '下一页').click()
    await seen(page, '已匹配')
    const row = await rows.first().innerText()
    assert(row.includes(mail) && row.includes(receipt) && row.includes('× 5'))
    assert.equal(gm.reads.at(-1).q.page, '2')
    assert.equal(gm.writes.length, 0)
  },

  async '不同角色的乱序响应、损坏载荷和正常空页' (t) {
    const { page, gm } = t
    await open(t)
    const input = field(page, /角色/)
    const query = button(page, '查询')
    // 先挂起旧角色请求，只有新角色已渲染后才放行。
    const held = Promise.withResolvers()
    const arrived = Promise.withResolvers()
    gm.overrides['mail/list'] = async ({ reply }) => {
      arrived.resolve()
      await held.promise
      return reply({ list: [], total: '0' })
    }
    await input.fill(player)
    const first = page.waitForResponse(r => r.url().includes('playerId=' + player))
    await query.click()
    try {
      await Promise.race([arrived.promise, first])
      delete gm.overrides['mail/list']
      await input.fill('37')
      await query.click()
      await seen(page, '另一角色21号')
    } finally {
      held.resolve()
    }
    await first
    await render(page)
    assert(await text(page, '另一角色21号').isVisible())
    gm.overrides['mail/list'] = ({ reply }) => reply({ list: [], total: '1' })
    await query.click()
    await seen(page, /响应异常/)
    assert(!await text(page, '本页没有记录').isVisible())
    gm.overrides['mail/list'] = ({ reply }) => reply({ list: [], total: '0' })
    await query.click()
    await seen(page, '本页没有记录')
  },

  async 'operator 单发 · 大编号、道具合并、双击、无管理权限' (t) {
    const { page, gm } = t
    gm.me = { ...gm.me, role: 'operator', permissions: [...operatorPermissions] }
    await open(t)
    assert(!await text(page, '账号与角色').isVisible())
    await lookupJob(page)
    assert(await blocked(button(page, '核查恢复')))
    await draft(page)
    assert(!await text(page, '全服').isVisible())
    await addItems(page, ['2', '3'])
    await preview(page)
    await seen(page, /隔离药水.*× 5/)
    await doubleSubmit(page)
    await seen(page, '单人邮件已投递')
    const body = verifyPost(gm, 'send')
    assert.equal(body.playerId, player)
    assert.equal(body.days, 30)
    assert.equal(body.content, unsafeText)
    assert.deepEqual(body.items, [{ itemId: 1002, count: 5 }])
    await seen(page, '收件编号 ' + receipt)
    assert(!(await storage(page)).includes(body.requestId))
  },

  async '核对角色 · 改号失效、同路由异库、目录失败仍可纯通知' (t) {
    const { page, gm } = t
    gm.overrides['config/catalog'] = ({ reply }) => reply({ code: -1 }, 503)
    await open(t)
    await draft(page)
    assert(await blocked(button(page, '添加附件')))
    await field(page, /角色/).fill('37')
    await button(page, '预览邮件').click()
    await seen(page, '请先核对收件角色')
    gm.overrides.player = ({ reply }) => reply({ targetId: '0'.repeat(64), list: [{ name: '错库', playerId: '37', deleted: false }] })
    await button(page, '核对角色').click()
    await seen(page, /角色所属目标不一致/)
    assert.equal(gm.writes.length, 0)
    delete gm.overrides.player
    await button(page, '核对角色').click()
    await seen(page, '隔离玩家')
    await preview(page)
    await submit(page).click()
    await seen(page, '单人邮件已投递')
    assert.deepEqual(verifyPost(gm, 'send').items, [])
  },

  async '全服 · 不能回车、复核重置、首次断网、刷新手动原号重试' (t) {
    const { page, gm } = t
    gm.results.push('drop')
    await open(t)
    await draft(page, true)
    await preview(page)
    await seen(page, /无法撤回或手动暂停/)
    assert(await submit(page).isDisabled())
    await confirmation(page).fill(confirmAll)
    await confirmation(page).press('Enter')
    await submit(page).focus()
    await page.keyboard.press('Enter')
    await render(page)
    assert.equal(gm.writes.length, 0)
    await button(page, '返回修改').click()
    await submit(page).waitFor({ state: 'hidden' })
    await preview(page)
    assert(await submit(page).isDisabled())
    await confirmation(page).fill(confirmAll)
    await doubleSubmit(page)
    await retry(page).waitFor()
    const first = verifyPost(gm, 'send-all')
    assert(!Object.hasOwn(first, 'playerId'))
    await page.reload()
    await retry(page).click()
    assert(await submit(page).isDisabled())
    assert.equal(gm.writes.length, 1)
    await confirmation(page).fill(confirmAll)
    await submit(page).click()
    await seen(page, '已建任务')
    await seen(page, '已暂停')
    assert.deepEqual(gm.writes, [gm.writes[0], gm.writes[0]])
    assert(!(await storage(page)).includes(first.requestId))
    assert(!await text(page, '投递完成').isVisible())
  },

  async '跨标签退出 · 清空旧页与待核对数据，切换账号不可见' (t) {
    const { page, context, gm, origin } = t
    const original = await unknown(t, 'incomplete')
    const other = await context.newPage()
    await other.goto(origin)
    await button(other, '退出').click()
    await other.waitForURL(origin + '/login')
    await seen(page, /登录身份或目标已变化/)
    assert(!(await storage(page)).includes(original.requestId))
    assert(!(await page.locator('body').innerText()).includes(secret))
    gm.me = { ...gm.me, userId: '92', username: 'gm-test-b', displayName: '隔离乙' }
    // 仅由桩接收临时登录输入，不记录输入值。
    await field(other, /用户名/).fill(gm.me.username)
    await field(other, /密码/).fill('dummy-input')
    const [login] = await Promise.all([other.waitForResponse(origin + '/gm/auth/login'), button(other, '登录').click()])
    const identity = await login.json()
    assert.equal(identity.userId, gm.me.userId)
    assert(!Object.hasOwn(identity, 'permissions'), '登录响应不能替代 /gm/auth/me 授权')
    await other.waitForURL(origin + '/')
    await page.reload()
    await seen(page, 'gm-test-b')
    await seen(page, '历史21号')
    assert(!await retry(page).isVisible())
    assert.equal(gm.writes.length, 1)
  },

  async '过期缓存 · 重新加载与拒绝重试均不能续期' (t) {
    const { page, gm } = t
    await page.clock.install()
    const original = await unknown(t, 40076)
    await page.clock.fastForward(13 * 60 * 1000)
    await page.reload()
    await retry(page).click()
    gm.results.push(40070)
    await submit(page).click()
    await seen(page, /业务码 40070/)
    assert((await storage(page)).includes(original.requestId))
    await page.clock.fastForward(121000)
    await seen(page, /暂存已到期/)
    assert(!(await storage(page)).includes(original.requestId))
    assert(!await retry(page).isVisible())
    assert.equal(gm.writes.length, 2)
  },

  async '同路由换库 · 旧单不带入新目标，切回后仅手动复核' (t) {
    const { page, gm } = t
    const original = await unknown(t)
    gm.binding.targetId = 'b'.repeat(64)
    await page.reload()
    await seen(page, /其他目标/)
    assert(!(await page.locator('body').innerText()).includes(original.requestId))
    assert(!await retry(page).isVisible())
    gm.binding.targetId = target
    await page.reload()
    await retry(page).click()
    await seen(page, original.requestId)
    assert.equal(gm.writes.length, 1)
  },

  async '混带令牌 · 具名上下文拒绝时禁用写入口' (t) {
    const { page, origin, gm } = t
    // 仅给上下文请求混入令牌，避免更早的 /auth/me 拒绝掩盖本例的邮件守卫。
    await page.route(origin + '/gm/mail/context', route => route.fallback({
      headers: { ...route.request().headers(), 'X-GM-Token': 'synthetic-only' },
    }))
    const [response] = await Promise.all([page.waitForResponse(origin + '/gm/mail/context'), page.goto(origin + '/mail')])
    assert.equal(response.status(), 403)
    assert.equal((await response.json()).code, 40032)
    await seen(page, /无操作权限/)
    assert(!await text(page, '新建邮件').isVisible())
    assert.equal(gm.writes.length, 0)
    assert(gm.reads.some(r => r.key === 'mail/context'))
  },

  async '混带令牌 · 会话入口拒绝时不进入任何邮件接口' ({ page, origin, gm }) {
    await page.setExtraHTTPHeaders({ 'X-GM-Token': 'synthetic-only' })
    await checkSession(page, 403, () => page.goto(origin + '/mail'))
    await seen(page, '没有控制台访问权限')
    await button(page, '退出登录').waitFor()
    assert.equal(new URL(page.url()).pathname, '/no-access')
    assert(!await text(page, '新建邮件').isVisible())
    assert.deepEqual(gm.reads, [])
    assert.deepEqual(gm.writes, [])
  },

  async '暂停恢复 · 大版本、进度差、成功后显示再次暂停' (t) {
    const { page, gm } = t
    await open(t)
    await resumePreview(page)
    await seen(page, /剩余 3/)
    await doubleSubmit(page)
    await seen(page, '已取得恢复回执')
    await seen(page, String(BigInt(version) + 1n))
    const body = verifyPost(gm, 'resume')
    assert.equal(body.pauseVersion, version)
    assert.equal(body.jobId, job)
    assert.equal(body.reason, repair)
    assert(jobs(gm).length >= 3)
    assert(await text(page, '已暂停').isVisible())
  },

  async '暂停版本变化 · 确认前作废并重查' (t) {
    const { page, gm } = t
    await open(t)
    await resumePreview(page)
    gm.job.pauseVersion = String(BigInt(version) + 1n)
    await submit(page).click()
    await seen(page, /暂停版本变化/)
    await seen(page, gm.job.pauseVersion)
    assert.equal(gm.writes.length, 0)
  },

  async '任务轮询 · 进行时刷新，切页停止，过期不可恢复' (t) {
    const { page, gm } = t
    await page.clock.install()
    gm.job.status = 'running'
    await open(t)
    await lookupJob(page)
    const poll = page.waitForResponse(r => r.url().includes('/gm/mail/job?'))
    await page.clock.fastForward(5100)
    await poll
    await render(page)
    await text(page, '邮件查询').click()
    await page.clock.fastForward(11000)
    assert.equal(jobs(gm).length, 2)
    gm.job.status = 'expired'
    await text(page, '投递任务').click()
    await button(page, '刷新').click()
    await seen(page, /任务已过期/)
    await page.clock.fastForward(11000)
    assert.equal(jobs(gm).length, 3)
    assert(!await button(page, '核查恢复').isVisible())
    assert.equal(gm.writes.length, 0)
  },
}

// 拒绝仅代表本次失败，不得由此解除原单锁定。
for (const code of [40070, 40075, 403]) {
  checks['未知结果后原号重试被拒 ' + code] = async t => {
    const { gm, page } = t
    const first = await unknown(t)
    gm.results.push(code)
    await retry(page).click()
    await submit(page).click()
    await seen(page, new RegExp('业务码 ' + (code === 403 ? 40032 : code)))
    await retry(page).waitFor()
    assert.deepEqual(gm.writes, [gm.writes[0], gm.writes[0]])
    assert((await storage(page)).includes(first.requestId))
    assert(await blocked(button(page, '预览邮件')))
    await page.reload()
    await retry(page).waitFor()
    await seen(page, first.requestId)
    assert.equal(gm.writes.length, 2)
  }
}

// 三路均应复核最初冻结的身份和目标，不允许在确认时直接换成新值。
for (const op of ['send', 'send-all', 'resume']) {
  for (const change of ['换账号', '换路由', '同路由换库', '断连']) {
    checks[op + ' 确认时' + change] = async t => {
      const { gm, page } = t
      await open(t)
      if (op === 'resume') await resumePreview(page)
      else {
        await draft(page, op === 'send-all')
        await preview(page)
        if (op === 'send-all') await confirmation(page).fill(confirmAll)
      }
      if (change === '换账号') gm.me = { ...gm.me, userId: '42', username: 'gm-test-b' }
      if (change === '换路由') gm.binding.remoteSubject += '-other'
      if (change === '同路由换库') gm.binding.targetId = 'b'.repeat(64)
      if (change === '断连') gm.offline = true
      await submit(page).click()
      await seen(page, /登录身份或目标已变化|HTTP 503/)
      assert.equal(gm.writes.length, 0)
    }
  }
}

// 同一个自定义角色使用三组最小授权。单发需要核对收件人，恢复需要查询任务，全服发送不依赖查询。
const single = { op: 'send', grant: 'mail.send', needs: ['gm.player.read', 'mail.read'], success: '单人邮件已投递' }
const scopes = [
  single,
  { op: 'send-all', grant: 'mail.send_all', needs: [], success: '已建任务' },
  { op: 'resume', grant: 'mail.resume', needs: ['mail.read'], success: '已取得恢复回执' },
]

// 除操作范围外，确认步骤与原有用例一致。使用独有正文，区分未提交表单和历史记录。
async function customPreview({ page, origin, gm }, { op, grant, needs }) {
  const permissions = ['gm.me', 'mail.context', ...needs, grant]
  gm.me = { ...gm.me, role: 'mail_shift', permissions }
  const [me, context] = await Promise.all([
    checkSession(page, 200, () => page.goto(origin + '/mail')),
    page.waitForResponse(origin + '/gm/mail/context'),
  ])
  assert.deepEqual(me.permissions, [...permissions].sort())
  assert.equal(me.role, 'mail_shift')
  assert.equal(me.userId, gm.me.userId)
  const binding = await context.json()
  assert.equal(binding.userId, me.userId)
  assert.equal(binding.role, me.role)
  assert(!Object.hasOwn(binding, 'permissions'), '邮件上下文不能授予权限')
  if (op === 'send-all') {
    await seen(page, '建单时所有未删除角色都会收到')
    for (const label of ['邮件查询', '投递任务', '领取记录', '核对角色']) assert(!await text(page, label).isVisible())
    await field(page, /标题/).fill(secret)
  } else {
    await seen(page, '历史21号')
    if (op === 'resume') {
      assert(!await text(page, '新建邮件').isVisible())
      await resumePreview(page)
      await seen(page, repair)
      return
    }
    await draft(page)
    assert(!await text(page, '全服').isVisible())
  }
  assert(await blocked(button(page, '添加附件')))
  await field(page, /邮件正文/).fill(privateBody)
  await button(page, '预览邮件').click()
  await submit(page).waitFor()
  await text(page, privateBody).waitFor()
  if (op === 'send-all') {
    assert(await submit(page).isDisabled())
    await confirmation(page).fill(confirmAll)
  }
}

// 检查隐藏表单和浮层，防止只遮住了旧预览，重新切页后仍可读到原文。
async function noPreviousContent(page) {
  await page.locator('.mail-preview').waitFor({ state: 'detached' })
  const leaked = await page.evaluate(markers => {
    const values = Array.from(document.querySelectorAll('input,textarea'), el => el.value)
    const sources = [document.body.textContent, ...values, JSON.stringify(localStorage)]
    return markers.some(marker => sources.some(value => value.includes(marker)))
  }, [secret, privateBody, repair])
  assert(!leaked, '撤权后仍可看到旧标题、正文或修复原因')
  assert(!await submit(page).isVisible())
  assert(!await retry(page).isVisible())
}

// 只撤销指定权限，不改账号、角色、Cookie、路由或目标。必须在当前确认操作中读到新授权。
async function revokeAndSubmit({ page, gm }, grant) {
  const { userId, username, role, permissions } = gm.me
  assert(permissions.includes(grant))
  gm.me.permissions = permissions.filter(p => p !== grant)
  const me = await checkSession(page, grant === 'gm.me' ? 403 : 200, () => submit(page).click())
  if (grant === 'gm.me') {
    assert(!Object.hasOwn(me, 'permissions'))
    await button(page, '退出登录').waitFor()
  } else {
    assert.deepEqual([me.userId, me.username, me.role], [userId, username, role])
    assert.deepEqual(me.permissions, [...gm.me.permissions].sort())
  }
  await submit(page).waitFor({ state: 'hidden' })
}

for (const scope of scopes) {
  const { op, grant, success } = scope
  checks['自定义角色 · 最小授权 ' + grant + ' 可执行'] = async t => {
    const { gm, page } = t
    await customPreview(t, scope)
    await doubleSubmit(page)
    await seen(page, success)
    const body = verifyPost(gm, op)
    if (op === 'resume') {
      assert.deepEqual([body.jobId, body.pauseVersion, body.reason], [job, version, repair])
      await seen(page, String(BigInt(version) + 1n))
    } else {
      assert.deepEqual([body.title, body.content], [secret, privateBody])
      if (op === 'send') assert.equal(body.playerId, player)
      else {
        assert(!Object.hasOwn(body, 'playerId'))
        assert(gm.reads.every(r => r.key === 'mail/context'), '无邮件读取权限时发起了额外查询')
      }
    }
    assert(!gm.reads.some(r => r.key === 'config/catalog'))
    assert(!(await storage(page)).includes(body.requestId))
  }
}

// 只保留写权限也不能跳过控制台、邮件上下文、读信或核角任一前置检查。
const revoked = [
  ...scopes.map(scope => [scope, scope.grant, scope.op === 'send-all' ? '当前仅可核对邮件环境' : '历史21号']),
  [single, 'gm.me', '没有控制台访问权限'],
  [single, 'mail.context', '登录身份或目标已变化'],
  [single, 'mail.read', '当前仅可核对邮件环境'],
  [single, 'gm.player.read', '历史21号'],
]
for (const [scope, grant, expected] of revoked) {
  checks['同账号撤权 · 确认前收回 ' + grant + ' 清除预览并禁止提交'] = async t => {
    const { gm, page } = t
    await customPreview(t, scope)
    const reads = gm.reads.length
    await revokeAndSubmit(t, grant)
    await seen(page, expected)
    // 收回全服发送后仍可核对环境。按剩余权限精确比对重新挂载时的查询，不能遗漏或越权。
    const canEnter = gm.me.permissions.includes('gm.me') && gm.me.permissions.includes('mail.context')
    const canRead = canEnter && gm.me.permissions.includes('mail.read')
    const expectedReads = new Set()
    if (canEnter) expectedReads.add('mail/context')
    if (canRead) expectedReads.add('mail/list')
    assert.deepEqual(new Set(gm.reads.slice(reads).map(r => r.key)), expectedReads)
    if (!canRead) assert(!(await page.locator('body').textContent()).includes(unsafeText), '撤权后仍保留旧历史原文')
    if (scope.op === 'resume') {
      await lookupJob(page)
      assert(!await button(page, '核查恢复').isVisible())
    } else assert(!await text(page, '新建邮件').isVisible())
    await noPreviousContent(page)
    const cached = await storage(page)
    for (const marker of [secret, privateBody, repair]) assert(!cached.includes(marker))
    assert.equal(gm.writes.length, 0, '撤权后浏览器仍然尝试写入')
  }
}

// 未知结果要保留原单号供人工核对，但撤权后不允许复核正文或发起重试，原截止时间仍然有效。
checks['同账号撤权 · 原号重试确认中收回权限不回显、不重发、不续期'] = async t => {
  const { gm, page } = t
  await page.clock.install()
  await customPreview(t, single)
  gm.results.push(504)
  await submit(page).click()
  await retry(page).waitFor()
  const original = verifyPost(gm, 'send')
  await page.clock.fastForward(13 * 60 * 1000)
  await retry(page).click()
  await text(page, privateBody).waitFor()
  await revokeAndSubmit(t, 'mail.send')
  await seen(page, original.requestId)
  await noPreviousContent(page)
  await page.clock.fastForward(121000)
  await seen(page, /暂存已到期/)
  const cached = await storage(page)
  for (const marker of [original.requestId, privateBody, secret]) assert(!cached.includes(marker))
  assert.equal(gm.writes.length, 1)
}
