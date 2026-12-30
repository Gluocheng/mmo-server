import assert from 'node:assert/strict'
import { randomUUID } from 'node:crypto'
import { absent, button, field, label, orderID, playerId, reason, route, seen, targetId, uid, userId } from './fixture.mjs'

// 旧接口仍使用 JSON 整数。所有操作均只授予一个写权限，不能偷偷依赖查账号、配表等额外权限。
function legacy(path, perm, api, action, title, detail, fields, expected, success) {
  return async gm => {
    const { page } = gm
    await gm.open('/' + path, 'gm.' + perm)
    for (const [name, value] of Object.entries(fields)) await field(page, name).fill(value)
    await button(page, action).click()
    const dialog = page.locator('.n-dialog')
    await seen(dialog, gm.user.username)
    await seen(dialog, userId)
    await seen(dialog, detail)
    const submit = button(dialog, '确认' + title)
    await submit.click()
    await seen(dialog, '请填写 1 至 256 字的原因')
    if (path === 'kick') {
      await field(dialog, /操作原因/).fill('撤销这一单')
      await button(dialog, '取消').click()
      await dialog.waitFor({ state: 'detached' })
      await button(page, action).click()
      assert.equal(await field(dialog, /操作原因/).inputValue(), '')
    }
    await field(dialog, /操作原因/).fill('  ' + reason + '  ')
    const previous = gm.me
    assert.equal(gm.requests, 0)
    gm.expect('POST', '/gm/' + api, body => {
      assert(gm.me > previous)
      assert.deepEqual(body, { ...expected, reason })
      return { kicked: 1, uid, pushed: 1, bagType: 2 }
    })
    await submit.click()
    await seen(page, success)
    assert.equal(gm.requests, 1)
  }
}

// 旧接口矩阵逐项验证，不因共享同一个确认组件而只跑其中一个页面。
function account(key, title, timed) {
  const fields = { '目标账号 UID': uid }
  const body = { uid }
  if (timed) {
    fields['时长秒，空或 0 表示永久'] = '3600'
    body.durationSeconds = 3600
  }
  return legacy('account', 'account.' + key, 'account/' + key, title, title, uid, fields, body, title + '成功')
}

function item(key, title) {
  return legacy(key, 'bag.' + key, 'bag/' + key, title, title, playerId,
    { '角色 ID': playerId, '道具 ID': '12', '数量': '2' }, { playerId, itemId: 12, count: 2 }, title + '成功')
}

// 角色操作与改密共用真实确认页，确认身份、目标、原因和操作号，取消或缺原因不能发写请求。
async function review(gm, key) {
  const { page } = gm
  const reset = key === 'reset'
  const id = reset ? uid : playerId
  await gm.open('/player-ops', reset ? 'account.password.reset' : 'player.' + key)
  await field(page, reset ? '输入玩家账号 UID' : '输入角色 ID').fill(id)
  if (key === 'rename') await page.getByLabel('新角色名', { exact: true }).fill(label)
  const next = button(page, '下一步，核对信息')
  await next.click()
  await seen(page, '操作原因须为')
  assert.equal(gm.contexts, 0)
  await page.getByLabel('操作原因', { exact: true }).fill(reason)
  await next.click()
  const dialog = page.locator('.player-check')
  if (key === 'rename') {
    await button(dialog, '返回修改').click()
    await dialog.waitFor({ state: 'detached' })
    await next.click()
  }
  for (const text of [gm.user.username, userId, id, reason, route, targetId]) await seen(dialog, text)
  const requestId = orderID(await dialog.locator('dd').last().innerText())
  assert.equal(gm.requests, 0)
  return { dialog, requestId }
}

function player(key) {
  return async gm => {
    const { page } = gm
    const { dialog, requestId } = await review(gm, key)
    const rename = key === 'rename'
    await seen(dialog, rename ? label : '沿用原名')
    const expected = { playerId, reason, requestId }
    if (rename) expected.newName = label
    const before = gm.contexts
    gm.expect('POST', '/gm/player/' + key, body => {
      assert(gm.contexts > before)
      assert.deepEqual(body, expected)
      return { playerId, requestId, name: label, uid }
    }, true)
    // 同一个渲染周期双击依然只有一次提交。
    await button(dialog, rename ? '确认角色改名' : '确认恢复角色').dblclick()
    await seen(page, rename ? '已改名为' : '已恢复角色')
    await seen(page, requestId)
    assert.equal(gm.requests, 1)
  }
}

// 清包和改槽针对预览中的角色、槽号、逐字短语和同一份快照。预览不能直接提交。
// 按接口约定，清包/改槽的原因在确认页校验，正文只带协议字段。
function bag(clear) {
  return async gm => {
    const { page } = gm
    const path = '/gm/player/bag/' + (clear ? 'clear' : 'move-slot')
    const previewId = targetId + ':' + randomUUID()
    const confirmText = clear ? '确认清空' : '确认移动'
    const params = { playerId, bagType: 2 }
    await gm.open('/bag-ops', clear ? 'player.bag.clear' : 'player.bag.move')
    await field(page, '完整十进制角色 ID').fill(playerId)
    await field(page, '配表中的类型编号').fill('2')
    if (!clear) {
      Object.assign(params, { fromSlot: 0, toSlot: 3 })
      await field(page, '从 0 开始').nth(0).fill('0')
      await field(page, '从 0 开始').nth(1).fill('3')
    }
    gm.expect('POST', path + '/preview', body => {
      assert.deepEqual(body, params)
      return { ...params, operatorId: userId, targetId, nodeId: 'node-test', previewId,
        snapshotHash: '1'.repeat(64), summary: '预计变更两个槽位', confirmPhrase: confirmText,
        confirmName: clear ? label : '', expiresAt: Math.floor(Date.now() / 1000) + 300 }
    }, true)
    await button(page, '预览影响').click()
    for (const text of ['预计变更两个槽位', userId, playerId, targetId]) await seen(page, text)
    const action = button(page, confirmText)
    await field(page, '确认短语').fill(confirmText)
    if (clear) await field(page, '当前角色名').fill(label)
    assert(await action.isDisabled())
    await field(page, '1 至 256 字').fill(reason)
    if (clear) {
      await field(page, '当前角色名').fill(label + ' ')
      assert(await action.isDisabled())
      await field(page, '当前角色名').fill(label)
    }
    await field(page, '确认短语').fill(confirmText + ' ')
    assert(await action.isDisabled())
    await field(page, '确认短语').fill(confirmText)
    const expected = { ...params, previewId, confirmText }
    if (clear) expected.confirmName = label
    let requestId
    gm.expect('POST', path + '/confirm', body => {
      requestId = orderID(body.requestId)
      assert.deepEqual(body, { ...expected, requestId })
      return { status: 409, code: 40083, message: gm.secret }
    }, true)
    await action.click()
    await seen(page, '结果未核实')
    await seen(page, requestId)
    await absent(page, '预览影响')
    assert.equal(gm.requests, 2)
    // 加载图标退场时会短暂影响无障碍名称。先按按钮正文查重，再严格核对可用入口和所属原单。
    gm.retryButtons = await page.locator('button').filter({ hasText: '原单重试' }).count()
    assert.equal(gm.retryButtons, 1)
    const retry = button(page, '原单重试')
    await retry.waitFor({ state: 'visible' })
    assert.equal(await retry.count(), 1)
    assert(await retry.isEnabled())
    const order = page.getByRole('alert').filter({ hasText: requestId })
    assert.equal(await button(order, '原单重试').count(), 1)
    // 只登记一次确认请求，逐字段校验原参数、预览号和操作号，额外请求由夹具拒绝。
    gm.expect('POST', path + '/confirm', body => {
      assert.deepEqual(body, { ...expected, requestId })
      return { ...params, previewId, requestId, removedSlots: 2, removedItemCount: 4, action: 'move' }
    }, true)
    await retry.click()
    await seen(page, clear ? '已清空 2 个槽' : '已移动')
    // 等待告警退场，成功后也不能残留隐藏的重试按钮。
    await page.getByText('原单重试', { exact: true }).waitFor({ state: 'detached' })
    await absent(page, '原单重试')
    assert.equal(gm.requests, 3)
  }
}

export const confirm = {
  ban: account('ban', '封号', true), unban: account('unban', '解封', false),
  mute: account('mute', '禁言', true), unmute: account('unmute', '解禁', false),
  kick: legacy('kick', 'player.kick', 'player/kick', '踢下线', '踢下线', uid, { uid }, { uid }, '已踢下线'),
  grant: item('grant', '发放'), deduct: item('deduct', '扣除'),
  maintenance: legacy('maintenance', 'maintenance.write', 'maintenance', '开启维护', '开启维护',
    '断开全部在线连接', {}, { enabled: true }, '已开启维护'),
  resume: legacy('maintenance', 'maintenance.write', 'maintenance', '关闭维护', '关闭维护',
    '未过期令牌', {}, { enabled: false }, '已关闭维护'),
  notice: legacy('notice', 'world.notice', 'notice', '发送', '发送公告', '离线公告', { '公告内容': '离线公告' },
    { sceneId: 0, text: '离线公告' }, '已发送'),
  time: legacy('time', 'time.write', 'time', '设置偏置', '调整时间', '3600 秒', {}, { biasSeconds: 3600 }, '偏置已保存'),
  zero: legacy('time', 'time.write', 'time', '偏置归零', '归零', '设为 0 秒', {}, { biasSeconds: 0 }, '偏置已保存'),
  reload: legacy('reload', 'config.reload', 'config/reload', '重载', '热更', '全量重载', {}, { tableName: '' }, '重载成功'),
  rename: player('rename'), restore: player('restore'), clear: bag(true), move: bag(false),
}

// 两个口令框必须遮罩，校验失败也要清空，禁止在 DOM 文本、控制台、URL 或存储中回显。
async function passwords(gm, first, second, confirm) {
  const { page } = gm
  const inputs = page.locator('.player-check input')
  assert.equal(await inputs.count(), 2)
  for (const [i, value] of [first, second].entries()) {
    const input = inputs.nth(i)
    assert.equal(await input.getAttribute('type'), 'password')
    assert.equal(await input.inputValue(), '')
    await input.fill(value)
  }
  await gm.private()
  await button(page, confirm).click()
}

export const errors = {
  // 首次请求未知后只能按原目标、原号、原密码重试。密码已改后只允许补偿吊销。
  async password(gm) {
    const { page } = gm
    const { dialog, requestId } = await review(gm, 'reset')
    await passwords(gm, gm.password, gm.other, '确认重置密码')
    await seen(dialog, '两次输入的新密码不一致')
    assert.equal(gm.requests, 0)
    const reset = status => {
      gm.expect('POST', '/gm/account/password/reset', body => {
        assert.deepEqual(body, { uid, reason, requestId, newPassword: gm.password })
        return { status, code: status === 409 ? 40083 : 40089, uid, requestId, message: gm.secret }
      }, true)
    }
    reset(409)
    await passwords(gm, gm.password, gm.password, '确认重置密码')
    await seen(page, '操作结果待核对（40083）')
    await seen(page, '原操作号 ' + requestId)
    await dialog.waitFor({ state: 'detached' })
    await absent(page, '下一步，核对信息')
    await gm.private()
    gm.target.route = 'test.other'
    await button(page, '复核原单').click()
    await seen(page, '操作已停止')
    assert.equal(gm.requests, 1)
    gm.target.route = route
    await button(page, '复核原单').click()
    await seen(dialog, requestId)
    await passwords(gm, gm.other, gm.other, '按原单确认')
    await seen(dialog, '与原单密码不一致')
    assert.equal(gm.requests, 1)
    reset(503)
    await passwords(gm, gm.password, gm.password, '按原单确认')
    await seen(page, '密码已更新，等待吊销会话')
    for (const fail of [true, false]) {
      await seen(page, '无需再次修改密码（40089）')
      await seen(page, '原操作号 ' + requestId)
      await dialog.waitFor({ state: 'detached' })
      await absent(page, '复核原单')
      await gm.private()
      await button(page, '核对并重试吊销').click()
      await seen(dialog, '本次仅重试吊销')
      await seen(dialog, requestId)
      await seen(dialog, uid)
      assert.equal(await page.locator('input[type=password]').count(), 0)
      gm.expect('POST', '/gm/account/password/revoke', body => {
        assert.deepEqual(body, { uid, requestId })
        return fail ? { status: 503, code: 40089 } : { uid, revoked: true }
      }, true)
      await button(dialog, '按原单确认').click()
    }
    await seen(page, '的会话已吊销')
    await seen(page, requestId)
    assert.equal(gm.requests, 4)
  },

  // 确认期间换人或换库，绝不能把旧表单提交到新目标。
  async identity(gm) {
    const { dialog } = await review(gm, 'rename')
    gm.target.userId = '42'
    await button(dialog, '确认角色改名').click()
    await seen(gm.page, '登录身份已变化')
    await absent(gm.page, '下一步，核对信息')
    assert.equal(gm.requests, 0)
  },
  async target(gm) {
    const { dialog } = await review(gm, 'restore')
    gm.target.targetId = 'b'.repeat(64)
    await button(dialog, '确认恢复角色').click()
    await seen(dialog, '游戏节点或玩家库已变化')
    assert.equal(gm.requests, 0)
  },
  async rejected(gm) {
    const { dialog } = await review(gm, 'rename')
    gm.expect('POST', '/gm/player/rename', () => ({ status: 400, code: 40030, message: gm.secret }), true)
    await button(dialog, '确认角色改名').click()
    await seen(gm.page, '请核对输入、角色状态、角色名或账号限制（40030）')
    await absent(gm.page, '复核原单')
    assert.equal(await field(gm.page, '输入角色 ID').inputValue(), playerId)
  },

  // 活动开关版本冲突应重新读取，禁止悄悄覆盖最新版本。
  async conflict(gm) {
    const { page } = gm
    await gm.open('/switches', 'ops.switch.read', 'ops.switch.write')
    const key = 'ops_test'
    const path = '/gm/ops/switches/' + key
    const read = version => gm.expect('GET', path, () => ({ key, enabled: false, effective: false, version }))
    read(2)
    await field(page, '已登记的开关键').fill(key)
    await button(page, '读取单项').click()
    await field(page, '本次变更原因，1 至 256 字').fill(reason)
    await button(page, '核对变更').click()
    await seen(page, '预期版本 2 → 3')
    await seen(page, reason)
    assert.equal(gm.requests, 1)
    gm.expect('POST', path, body => {
      orderID(body.requestId, 'gm')
      assert.equal(body.expectedVersion, 2)
      assert.equal(body.reason, reason)
      return { status: 409, code: 40088, message: gm.secret }
    }, true)
    read(3)
    await button(page, '确认保存').click()
    await seen(page, '版本冲突，已重新读取')
    await seen(page, '仅更新版本 3')
    assert.equal(await field(page, '本次变更原因，1 至 256 字').inputValue(), '')
    assert.equal(gm.requests, 3)
  },
}
