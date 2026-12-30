import assert from 'node:assert/strict'
import { absent, batchId, button, field, playerId, reason, seen, targetId, uid, userId } from './fixture.mjs'

const read = 'account.devices.read'
const ip = 'account.devices.ip'
const v4 = '192.0.2.123'
const v6 = '2001:db8::87'
const deviceInput = page => page.getByLabel('设备账号 UID', { exact: true })
const menu = page => page.locator('.n-menu')
const menuItem = (page, name) => menu(page).getByText(name, { exact: true })

// 20+1 条记录。IP 使用文档保留地址，时间与有效标志固定，页面不能据此声称网关在线。
function rows(gm, page, full) {
  gm.expect('GET', '/gm/account/devices?uid=' + uid + '&page=' + page + '&pageSize=20', () => {
    const list = Array.from({ length: page === 1 ? 20 : 1 }, (_, index) => {
      const seq = (page - 1) * 20 + index + 1
      const active = seq % 2 !== 0
      const row = {
        deviceId: 'device-' + String(seq).padStart(2, '0'), gateNodeId: 'gate-test',
        loginAt: 1700000000, lastSeenAt: 1700100000 - seq,
        expireAt: active ? 2100000000 : 1700200000, active, ipMasked: active ? '192.0.*.*' : '2001:db8:*',
      }
      if (full) row.clientIp = active ? v4 : v6
      return row
    })
    return { uid, total: 21, pageSize: 20, page, list }
  })
}

async function devicesPage(gm, full = false) {
  const { page } = gm
  await gm.open('/player-ops', read, ...(full ? [ip] : []))
  await deviceInput(page).fill(uid)
  await absent(page, /角色改名|恢复角色|重置密码|重试吊销/)
  rows(gm, 1, full)
  await button(page, '查询设备').click()
  for (const text of [uid, '无法据此判断当前是否在线', '192.0.*.*', '2001:db8:*', '设备 device-20']) await seen(page, text)
  assert.equal(await page.locator('.records li').count(), 20)
  await seen(page.locator('.records li').first(), '记录有效')
  await seen(page.locator('.records li').nth(1), '记录无效')
  await absent(page, /192\.0\.2\.123|2001:db8::87/)
  assert.equal(gm.contexts, 0)
}

export const devices = {
  // 只有读取权限仍能分页，且不能按角色补充完整地址权限。
  async masked(gm) {
    gm.user.role = 'operator'
    const { page } = gm
    await devicesPage(gm)
    await absent(page, '显示完整 IP')
    rows(gm, 2, false)
    await button(page, '下一页').click()
    await seen(page, '设备 device-21')
    assert.equal(await page.locator('.records li').count(), 1)
    assert(await button(page, '下一页').isDisabled())
    rows(gm, 1, false)
    await button(page, '上一页').click()
    await seen(page, '设备 device-01')
    assert.equal(gm.requests, 3)
  },

  // 即使服务端有权返回明文，也只在用户主动勾选后显示。撤权重入后清掉旧账号。
  async full(gm) {
    const { page } = gm
    await devicesPage(gm, true)
    const toggle = page.getByText('显示完整 IP', { exact: true })
    rows(gm, 1, true)
    await toggle.click()
    await seen(page, v4)
    await seen(page, v6)
    rows(gm, 1, true)
    await toggle.click()
    await seen(page, '192.0.*.*')
    await absent(page, v6)
    rows(gm, 1, true)
    await toggle.click()
    await seen(page, v4)
    gm.grant(read)
    await menuItem(page, '概览').click()
    await seen(page, '节点健康')
    await menuItem(page, '玩家运营').click()
    assert.equal(await deviceInput(page).inputValue(), '')
    await absent(page, /显示完整 IP|192\.0\.2\.123|2001:db8::87|设备 device-/)
    const storage = await page.evaluate(() => JSON.stringify([sessionStorage, localStorage]))
    assert(!storage.includes(v4) && !storage.includes(v6))
  },

  // 依赖故障和拒绝必须清掉前次成功记录，不能把故障伪装成空数据。
  async outage(gm) {
    const { page } = gm
    await devicesPage(gm)
    const path = '/gm/account/devices?uid=' + uid + '&page=1&pageSize=20'
    for (const [status, code, message] of [[503, 40090, '设备记录暂时无法查询'], [403, 40032, '无权查看设备记录']]) {
      gm.expect('GET', path, () => ({ status, code, message: gm.secret }))
      await button(page, '查询设备').click()
      await seen(page, message)
      await absent(page, /暂无设备记录|设备 device-|共 0 条/)
      await gm.private()
    }
    gm.expect('GET', path, () => ({ uid, list: [], total: 0, page: 1, pageSize: 20 }))
    await button(page, '查询设备').click()
    await seen(page, '该账号暂无设备记录')
    await absent(page, /无法查询|无权查看/)
  },

  async denied(gm) {
    await gm.open('/player-ops', ip)
    await seen(gm.page, '节点健康')
    await absent(gm.page, /玩家运营|查询设备|显示完整 IP/)
    assert.equal(gm.requests, 0)
  },
}

// 账号列表、角色、权限三个请求并行发出，统一用合成数据检查仅可查看的自定义角色。
function directory(gm) {
  const perms = ['gm.me', 'gm.user.manage']
  gm.expect('GET', '/gm/users', () => ({ list: [{ id: userId, username: gm.user.username, role: gm.user.role }] }))
  gm.expect('GET', '/gm/roles', () => ({ list: [{ code: gm.user.role, name: '审核', permissions: perms }] }))
  gm.expect('GET', '/gm/permissions', () => ({ list: perms.map(id => ({ group: '后台', name: id, id })) }))
}

export const permissions = {
  // 同 Cookie、同一标签页，下一次导航应重新拉取权限，菜单与路由守卫同步增删。
  async menu(gm) {
    const { page } = gm
    await gm.open('/', 'player.rename')
    await seen(page, '节点健康')
    await seen(menu(page), '玩家运营')
    await absent(menu(page), /礼包码|活动开关|账号与角色|查角色/)
    const previous = gm.me
    gm.grant('giftcode.export')
    await menuItem(page, '玩家运营').click()
    await seen(menu(page), '礼包码')
    await seen(page, '节点健康')
    await absent(page, /玩家运营|下一步，核对信息/)
    assert(gm.me > previous)
    await menuItem(page, '礼包码').click()
    await seen(page, '核对导出目标')
    gm.grant('ops.switch.read')
    await menuItem(page, '概览').click()
    await seen(menu(page), '活动开关')
    await absent(menu(page), '礼包码')
  },

  // 危险操作确认期间撤权，旧确认框不能发送请求。
  async withdraw(gm) {
    const { page } = gm
    await gm.open('/kick', 'gm.player.kick')
    await field(page, 'uid').fill(uid)
    await button(page, '踢下线').click()
    await field(page, /操作原因/).fill(reason)
    gm.grant()
    const before = gm.me
    await button(page, '确认踢下线').click()
    await seen(page, '登录身份或目标已变化')
    await absent(page, /确认踢下线|踢下线成功/)
    assert(gm.me > before)
    assert.equal(gm.requests, 0)
  },

  // 依赖不可用、会话过期及失去 gm.me 三条分支不能互相代替。
  async session(gm) {
    const { page } = gm
    gm.status = 503
    await gm.open('/player-ops', 'player.rename')
    await seen(page, '暂时无法核实登录身份')
    await absent(page, '角色改名')
    gm.status = 200
    await button(page, '重试').click()
    await seen(page, '角色改名')
    gm.status = 403
    await menuItem(page, '概览').click()
    await seen(page, '没有控制台访问权限')
    await absent(page, /角色改名|玩家运营/)
    gm.status = 401
    await button(page, '重新核实').click()
    await field(page, '用户名').waitFor()
    await button(page, '登录').waitFor()
    assert.equal(new URL(page.url()).pathname, '/login')
    assert.equal(gm.requests, 0)
  },

  async admin(gm) {
    const { page } = gm
    directory(gm)
    await gm.open('/users', 'gm.user.manage')
    await seen(page, userId)
    await seen(page, '管理写操作仅限具名内置管理员')
    await absent(page, /创建账号|改角色|改密/)
    await page.getByText('角色权限', { exact: true }).click()
    await seen(page, '角色编码')
    await absent(page, /新增角色|保存角色|删除角色/)
    assert(await field(page, '例如 support_1').isDisabled())
  },

  // 除 gm.me 外仅有读取权限。分别实测读列表与单项，不允许展示写控件。
  async switch(gm) {
    const { page } = gm
    await gm.open('/', 'ops.switch.read')
    await menuItem(page, '活动开关').click()
    const row = { key: 'ops_fixture', version: 7, enabled: true, effective: false, startsAt: 2100000000, reason }
    gm.expect('GET', '/gm/ops/switches', () => ({ list: [row] }))
    await button(page, '查询全部').click()
    await seen(page, '已查询 1 个开关')
    gm.expect('GET', '/gm/ops/switches/' + row.key, () => row)
    await button(page, '查看详情').click()
    await seen(page, '上次原因 ' + reason)
    await seen(page, '版本 7')
    await seen(page, '配置开启')
    await seen(page, '当前未生效')
    await absent(page, /新建|填写开关|核对变更|确认保存/)
    assert.equal(gm.requests, 2)
    assert.equal(gm.contexts, 0)
  },

  // 实际等待 Chromium 的文件下载事件，读取后立即删除，不保存副本、明码或原始异常。
  async export(gm) {
    const { page } = gm
    await gm.open('/', 'giftcode.export')
    await menuItem(page, '礼包码').click()
    await field(page, '输入要导出的批次 ID').fill(batchId)
    await absent(page, /批次管理|新建批次|查询批次|查看脱敏礼包码/)
    await button(page, '核对导出目标').click()
    for (const text of [batchId, userId, gm.user.username]) await seen(page.locator('.gifts'), text)
    await button(page, '取消').click()
    assert.equal(gm.requests, 0)
    await button(page, '核对导出目标').click()
    const submit = button(page, '确认下载明码 JSON')
    await submit.waitFor()
    const checks = gm.me
    const file = { batchId, codes: [{ codeId: playerId, code: gm.gift, status: 'active' }] }
    const path = '/gm/giftcode/batches/' + batchId + '/export'
    gm.expect('GET', path, () => {
      assert(gm.me > checks)
      return file
    })
    gm.expectedDownloads = 1
    const [download] = await Promise.all([page.waitForEvent('download'), submit.click()])
    try {
      assert.equal(download.suggestedFilename(), 'giftcodes-' + batchId + '.json')
      const stream = await download.createReadStream()
      const chunks = []
      for await (const chunk of stream) chunks.push(chunk)
      const data = Buffer.concat(chunks)
      try {
        assert.deepEqual(JSON.parse(data.toString('utf8')), file)
      } finally {
        data.fill(0)
        for (const chunk of chunks) chunk.fill(0)
      }
    } finally {
      await download.delete()
    }
    await seen(page, '已发起批次 ' + batchId + ' 的下载')
    assert(gm.me >= checks + 2)
    await gm.private()

    // 请求成功后、文件生成前撤权，不能出现第二次下载。
    await button(page, '核对导出目标').click()
    gm.expect('GET', path, () => {
      gm.grant()
      return file
    })
    await submit.click()
    await seen(page, '账号或权限已变化，已取消下载')
    assert.equal(gm.requests, 2)
    assert.equal(gm.contexts, 0)
    assert.equal(gm.downloads, 1)
  },

  // 同时有管理权限时，导出还需校验写入目标，换库不得生成文件。
  async exportTarget(gm) {
    const { page } = gm
    await gm.open('/gift-codes', 'giftcode.export', 'giftcode.manage')
    await page.getByText('导出完整码', { exact: true }).click()
    await field(page, '输入要导出的批次 ID').fill(batchId)
    await button(page, '核对导出目标').click()
    await seen(page, targetId)
    gm.expect('GET', '/gm/giftcode/batches/' + batchId + '/export', () => {
      gm.target.targetId = 'c'.repeat(64)
      return { batchId, codes: [{ codeId: playerId, code: gm.gift, status: 'active' }] }
    })
    await button(page, '确认下载明码 JSON').click()
    await seen(page, '目标发生变化，已取消下载')
    assert.equal(gm.requests, 1)
    assert.equal(gm.downloads, 0)
  },

  // 批次管理权限不授予导出；即使回包混入明码，也必须只显示掩码。
  async manage(gm) {
    const { page } = gm
    await gm.open('/gift-codes', 'giftcode.manage')
    await field(page, '批次 ID').fill(batchId)
    const masked = 'GC-****' + gm.gift.slice(-3)
    gm.expect('GET', '/gm/giftcode/codes?page=1&pageSize=20&batchId=' + batchId, () => ({
      batchId, total: 1, page: 1, pageSize: 20, list: [{ codeId: playerId, codeMasked: masked,
        status: 'active', code: gm.gift, redeemedCount: 0, maxRedemptions: 1 }],
    }))
    await button(page, '查看脱敏礼包码').click()
    await seen(page, masked)
    await absent(page, /导出完整码|核对导出目标|下载明码/)
    assert.equal(gm.requests, 1)
  },
}
