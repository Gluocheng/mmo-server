import assert from 'node:assert/strict'

// 各种 ID 刻意不相同，且超过 JS 安全整数，避免字段串用或取整仍通过。
export const player = '9007199254740993'
export const mail = '9007199254741013'
export const receipt = '9007199254741033'
export const job = '9007199254741053'
export const version = '9007199254741073'
export const target = 'ac'.repeat(32)
export const unsafeText = '<b data-gm-probe>隔离正文</b>'
const createdAt = '1711000000'
const plus = (id, n) => String(BigInt(id) + BigInt(n))

// 仅列出邮件验收会用到的权限样本。每个用例可单独改变授权，角色名不参与放行。
export const operatorPermissions = Object.freeze([
  'gm.me', 'gm.audit.read', 'gm.config.read', 'gm.player.read', 'mail.context', 'mail.read', 'mail.send',
])

// 对照 GM 路由和 MailOpPermission。按 playerId 核对收件人还会经过外层查角守卫。
const readPermissions = new Map([
  ['auth/me', ['gm.me']],
  ['config/catalog', ['gm.config.read']],
  ['player', ['gm.player.read', 'mail.read']],
  ['mail/context', ['mail.context']],
  ['mail/job', ['mail.read']],
  ['mail/list', ['mail.read']],
  ['mail/claims', ['mail.read']],
])
const writePermissions = new Map([
  ['mail/send', ['mail.send']],
  ['mail/send-all', ['mail.send_all']],
  ['mail/resume', ['mail.resume']],
])

// 第 1 页以同一封邮件的其他收件号作为干扰，第 2 页才出现准确收件号。
function rows(kind, q) {
  const page = Number(q.page ?? 1)
  const size = Number(q.pageSize ?? 20)
  assert(Number.isInteger(page) && page >= 1 && Number.isInteger(size) && size >= 1 && size <= 100)
  const list = Array.from({ length: 21 }, (_, i) => {
    if (kind === 'claims') return {
      id: String(21 - i), playerId: q.playerId, createdAt,
      playerMailId: plus(receipt, 20 - i), mailId: i === 0 || i === 20 ? mail : plus(mail, -i),
      items: i === 1 ? '' : JSON.stringify([{ ItemID: 1002, Count: 5 }]),
    }
    return {
      playerId: q.playerId || player, playerMailId: plus(receipt, -i), mailId: plus(mail, -i),
      title: (q.playerId === '37' ? '另一角色' : '历史') + (21 - i) + '号',
      source: 'gm', mailType: 'gm', requestId: 'history-' + i, sender: '隔离运营',
      content: unsafeText, createdAt, expireAt: '0', jobId: '0', items: [{ itemId: 1002, count: 5 }],
    }
  })
  return { total: String(list.length), list: list.slice((page - 1) * size, page * size) }
}

// 模拟契约和故障，只记录浏览器的实际请求，不替代服务端权限或事务验收。
export function makeGM() {
  const gm = {
    me: {
      userId: '9007199254741093', username: 'gm-test-a', role: 'admin', displayName: '隔离甲',
      permissions: [...operatorPermissions, 'gm.user.manage', 'mail.send_all', 'mail.resume'],
    },
    binding: { environment: 'mmo-dev', remoteSubject: 'cherry-ui.remote.game.10001', targetId: target, maxItems: 10 },
    job: {
      jobId: job, mailId: mail, status: 'paused', pauseVersion: version, total: '9007199254740995',
      success: '9007199254740992', failed: '2', consecutiveFailures: 5, retries: 7,
      lastError: '投递异常，请核查', createdAt, updatedAt: createdAt,
    },
    reads: [], writes: [], results: [], overrides: {}, signedIn: true,
  }
  gm.reply = async (route, url) => {
    const req = route.request()
    const key = url.pathname.slice('/gm/'.length)
    const q = Object.fromEntries(url.searchParams)
    const h = await req.allHeaders()
    assert(h.cookie?.startsWith('gm_session='), '浏览器缺少本次合成会话')
    const reply = (body, status = 200) => route.fulfill({ status, json: { code: 0, message: 'ok', ...body } })
    const forbidden = () => reply({ code: 40032, message: 'forbidden' }, 403)
    const { userId: accountId, username, role, displayName, permissions } = gm.me
    const identity = { userId: accountId, username, role, displayName }
    if (key === 'auth/logout' && req.method() === 'POST') {
      gm.signedIn = false
      return reply({})
    }
    if (key === 'auth/login' && req.method() === 'POST') {
      gm.signedIn = true
      return reply(identity)
    }
    if (key === 'health') return reply({ natsConnected: !gm.offline, remoteSubject: gm.binding.remoteSubject })
    const get = req.method() === 'GET'
    if (!get) assert.equal(req.method(), 'POST')
    const required = (get ? readPermissions : writePermissions).get(key)
    assert(required, '未登记请求 ' + req.method() + ' ' + key)
    // 拒绝也记录调用，防止错误发出的请求被桩拦下后被误判为浏览器未提交。
    let write
    if (get) {
      if (key !== 'auth/me') gm.reads.push({ key, q })
    } else {
      const [userId, remoteSubject, targetId] = ['user-id', 'route', 'target'].map(k => h['x-gm-mail-' + k])
      write = { key, body: req.postDataJSON(), userId, remoteSubject, targetId, rejected: true }
      gm.writes.push(write)
    }
    // 存储故障保留会话。所有受保护的请求都禁止混带凭据，故障注入也不能绕过权限检查。
    if (gm.authUnavailable) return reply({ code: 40090, message: 'session unavailable' }, 503)
    if (Object.hasOwn(h, 'authorization') || Object.hasOwn(h, 'x-gm-token')) return forbidden()
    if (!gm.signedIn) return reply({ code: 40029, message: 'unauthorized' }, 401)
    if (!Array.isArray(permissions) || !required.every(p => permissions.includes(p))) return forbidden()
    if (get) {
      if (key === 'auth/me') return reply({ ...identity, permissions: [...new Set(permissions)].sort() })
      if (gm.offline && key.startsWith('mail/')) return reply({ code: 40076, message: 'mail service unavailable' }, 503)
      if (gm.overrides[key]) return gm.overrides[key]({ route, reply, q })
      switch (key) {
        case 'mail/context': return reply({ userId: accountId, username, role, ...gm.binding })
        case 'config/catalog': return reply({
          bagTypes: [{ id: 2, name: '消耗品' }], items: [{ id: 1002, name: '隔离药水', bagType: 2 }],
        })
        case 'player': return reply({
          targetId: gm.binding.targetId,
          list: [{ playerId: q.playerId, uid: '13', name: '隔离玩家', deleted: false, createdAtUnix: createdAt }],
        })
        case 'mail/job':
          assert.equal(q.jobId, job, '任务号错误')
          return reply({ ...gm.job, targetId: gm.binding.targetId })
        case 'mail/claims':
          assert(q.playerId)
          return reply(rows('claims', q))
        case 'mail/list': return reply(rows('list', q))
        default: throw new Error('未登记 GET ' + key)
      }
    }
    const { body, userId, remoteSubject, targetId } = write
    if (userId !== accountId) return forbidden()
    if (targetId !== gm.binding.targetId || remoteSubject !== gm.binding.remoteSubject) {
      return reply({ code: 40075 }, 400)
    }
    if (gm.offline) return reply({ code: 40076, message: 'mail service unavailable' }, 503)
    assert.match(body.requestId, /^[a-f0-9]{64}:[a-f0-9]{8}-(?:[a-f0-9]{4}-){3}[a-f0-9]{12}$/i)
    assert(body.requestId.startsWith(targetId + ':'))
    assert(!body.operator, '不应由浏览器传入操作人')
    write.rejected = false
    const fault = gm.results.shift()
    if (fault === 'drop') return route.abort('connectionreset')
    if (fault === 'contradictory') return reply({ mailId: mail, playerMailId: receipt, jobId: job })
    if (fault === 'incomplete') return reply({ mailId: mail })
    if (fault === 403) return forbidden()
    if (fault === 504) return reply({ code: -1 }, 504)
    if (fault) return reply({ code: fault })
    if (key === 'mail/resume') {
      // 原单成功快照和后续查询可能不同，例如后台立即再次暂停。
      const snapshot = { ...gm.job, status: 'pending', consecutiveFailures: 0 }
      gm.job = { ...gm.job, pauseVersion: plus(version, 1) }
      return reply(snapshot)
    }
    const all = key === 'mail/send-all'
    return reply({ mailId: mail, jobId: all ? job : '0', playerMailId: all ? '0' : receipt })
  }
  return gm
}
