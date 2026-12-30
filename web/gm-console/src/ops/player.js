import { isId } from '../mail/model.js'
import { newOpsRequestId } from './client.js'

// 仅使用入口对应的权限，按 ID 写入不依赖查账号、查角色或审计权限。
export const playerActions = [
  { key: 'rename', label: '角色改名', permission: 'player.rename', path: '/gm/player/rename',
    hint: '改名后，在线角色所属账号的所有连接会被断开。重新登录后显示新名字。' },
  { key: 'restore', label: '恢复角色', permission: 'player.restore', path: '/gm/player/restore',
    hint: '仅恢复已删除的角色，保留角色 ID 和关联数据。恢复会占用角色名额，不会解除账号封禁。' },
  { key: 'reset', label: '重置密码', permission: 'account.password.reset', path: '/gm/account/password/reset',
    hint: '仅修改玩家账号密码。核对账号后需输入两次新密码，提交后旧密码和旧令牌立即失效，所有连接会被断开。' },
  { key: 'revoke', label: '重试吊销', permission: 'account.password.reset', path: '/gm/account/password/revoke',
    hint: '适用于密码已更新、会话吊销待重试的账号。仅清理会话并断开连接，不会再次修改密码。' },
  { key: 'devices', label: '设备记录', permission: 'account.devices.read' },
]

// 同一身份刷新无需清空页面。账号、角色或权限变化时，旧表单和在途回调必须一起失效。
export function playerIdentity(user) {
  if (!isId(user?.userId) || !user.username || !user.role || !Array.isArray(user.permissions)) return ''
  return JSON.stringify([user.userId, user.username, user.role, [...user.permissions].sort()])
}

// 禁止 Number 转换，超出 int64 上限、负数、科学计数法和前导零都不能进入接口。
export function playerId(text, label) {
  const value = typeof text === 'string' ? text.trim() : ''
  if (!isId(value)) throw new Error('请输入有效的' + label + '，仅限正整数')
  return value
}

// 在请求上下文前复制允许的字段，界面输入、口令和服务端内部身份不能混进原单。
export function playerDraft(key, fields) {
  const account = key === 'reset' || key === 'revoke'
  const body = account ? { uid: playerId(fields.uid, '账号 UID') } :
    { playerId: playerId(fields.playerId, '角色 ID') }
  if (key === 'revoke') {
    const requestId = fields.requestId?.trim()
    if (!/^[0-9a-f]{64}:[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/.test(requestId) ||
      requestId.endsWith(':00000000-0000-0000-0000-000000000000')) {
      throw new Error('请粘贴密码重置时的完整操作号')
    }
    return { ...body, requestId }
  }
  body.reason = fields.reason?.trim()
  if (!body.reason || [...body.reason].length > 256) throw new Error('操作原因须为 1 至 256 个字符')
  if (!account) {
    const name = fields.newName?.trim()
    if (name && [...name].length > 32) throw new Error('角色名最多 32 个字符')
    if (!name && (key === 'rename' || fields.newName)) throw new Error('请输入有效的新角色名')
    if (name) body.newName = name
  }
  return body
}

// 按服务端规则去除首尾空白，按 UTF-8 字节数校验 bcrypt 上限。仅在最终提交的局部变量中使用。
export function playerPassword(first, second, reason) {
  const value = first.trim()
  if (value !== second.trim()) throw new Error('两次输入的新密码不一致，请重新输入')
  const size = new TextEncoder().encode(value).length
  if (size < 6 || size > 72) throw new Error('新密码去除首尾空白后须为 6 至 72 字节')
  if (reason.includes(value)) throw new Error('请返回修改操作原因，勿在其中填写密码')
  return value
}

// 新单与手动补偿都必须绑定当前账号和目标，补偿绝不生成新号。
export function bindPlayerOrder(action, draft, user, ctx) {
  if (draft.requestId && !draft.requestId.startsWith(ctx.targetId + ':')) {
    throw new Error('原操作号与当前玩家库不符，请回到原目标核对')
  }
  return Object.freeze({
    key: action.key, path: action.path, label: action.label, hint: action.hint,
    username: user.username, role: user.role,
    ctx: Object.freeze({ userId: ctx.userId, route: ctx.route, targetId: ctx.targetId }),
    body: Object.freeze({ ...draft, requestId: draft.requestId || newOpsRequestId(ctx) }),
  })
}

// 40089 后只保留原账号和原操作号，后续按钮只能走吊销接口。
export function revokeOrder(order) {
  const { uid, requestId } = order.body
  const action = playerActions.find(item => item.key === 'revoke')
  return bindPlayerOrder(action, { uid, requestId }, order, order.ctx)
}

const rejected = {
  40030: [400, '请核对输入、角色状态、角色名或账号限制'],
  40031: [404, '未找到目标或原操作号，请核对输入'],
  40032: [403, '当前账号没有此操作权限，请重新核实身份'],
  40081: [409, '操作目标已变化，请回到原目标核对'],
  40082: [409, '操作号、参数或目标冲突，请核对原单'],
}

// 只信任与原单一致的完整回执。服务端异常原文可能含敏感信息，界面一律使用本地提示。
export function playerOutcome(order, data) {
  const { key, body } = order
  const code = data?.code
  if (data?._http === 401 || code === 40029) return { state: 'expired' }
  if (data?._http === 503 && code === 40089 && (key === 'reset' || key === 'revoke') &&
    (data.uid === undefined || data.uid === body.uid) &&
    (data.requestId === undefined || data.requestId === body.requestId)) {
    return { state: 'revoke' }
  }
  const rejection = Number.isInteger(code) && rejected[code]
  if (rejection && rejection[0] === data._http) {
    return { state: 'rejected', message: rejection[1] + '（' + code + '）' }
  }
  if (data?._http === 200 && code === 0) {
    if (key === 'revoke' && data.uid === body.uid && data.revoked === true) {
      return { state: 'done', message: '账号 ' + body.uid + ' 的会话已吊销' }
    }
    if (data.requestId === body.requestId) {
      if (key === 'reset' && data.uid === body.uid) {
        if (data.tokenRevoke === 'pending') return { state: 'revoke' }
        if (data.tokenRevoke === 'revoked') return { state: 'done', message: '账号 ' + body.uid + ' 的密码已更新，会话已吊销' }
      }
      if (data.playerId === body.playerId && typeof data.name === 'string' && data.name.trim() &&
        (!body.newName || body.newName === data.name)) {
        if (key === 'rename') return { state: 'done', message: '角色 ' + body.playerId + ' 已改名为「' + data.name + '」' }
        if (key === 'restore' && isId(data.uid)) {
          return { state: 'done', message: '已恢复角色「' + data.name + '」 · 角色 ID ' + body.playerId + ' · 账号 UID ' + data.uid }
        }
      }
    }
  }
  if (code === 40090 && data._http === 503) return { state: 'unavailable', message: '服务暂时不可用（40090）' }
  return { state: 'unknown', message: code === 40083 ? '操作结果待核对（40083）' :
    code === 40084 ? '原操作仍在处理中（40084）' : '未收到可核实的操作回执' }
}

export const devicePageSize = 20

// 掩码只接受后端约定的两种样式。未主动查看完整 IP 时连原值都不放入页面状态。
function deviceAddress(row, full) {
  if (full && typeof row.clientIp === 'string' && row.clientIp) return row.clientIp
  const masked = row.ipMasked
  return typeof masked === 'string' && /^(?:\d{1,3}\.\d{1,3}\.\*\.\*|[a-f\d]{1,4}:[a-f\d]{1,4}:\*)$/i.test(masked)
    ? masked : '—'
}

// 分页响应必须对应当前 UID 和页码。只挑选可展示字段，故障、残缺数据不能伪装成空列表。
export function playerDevicePage(data, uid, page, full) {
  if (data?._http === 401 || data?.code === 40029) throw new Error('登录已失效，请重新登录')
  if (data?._http === 403 || data?.code === 40032) throw new Error('当前账号无权查看设备记录')
  if (data?._http !== 200 || data.code !== 0) throw new Error('设备记录暂时无法查询，请稍后重试')
  const invalid = '设备记录与查询条件不一致，请重新查询'
  const { total, list, pageSize } = data
  if (data.uid !== uid || data.page !== page || pageSize !== devicePageSize ||
    !Number.isSafeInteger(total) || total < 0 || !Array.isArray(list) ||
    list.length !== Math.max(0, Math.min(pageSize, total - (page - 1) * pageSize))) throw new Error(invalid)
  const rows = list.map(row => {
    if (typeof row?.deviceId !== 'string' || !row.deviceId || typeof row.active !== 'boolean' ||
      typeof row.gateNodeId !== 'string' ||
      ![row.loginAt, row.lastSeenAt, row.expireAt].every(Number.isSafeInteger)) throw new Error(invalid)
    const { deviceId, gateNodeId, active, loginAt, lastSeenAt, expireAt } = row
    return { deviceId, gateNodeId, active, loginAt, lastSeenAt, expireAt, address: deviceAddress(row, full) }
  })
  return { uid, rows, page, total, hasNext: page * pageSize < total }
}
