import { validRole } from '../ops/access.js'
import { formatUnix } from '../api.js'

export const PAGE_SIZE = 20
export const CONFIRM_ALL = '确认全服发送'
export const jobLabels = {
  pending: '待投递', running: '投递中', retrying: '自动重试',
  paused: '已暂停', completed: '投递完成', expired: '已过期',
}

// ProtoJSON 的 int64 必须保留原串，拒绝已被 JS 舍入的数字和非规范输入。
export function isId(value, zero = false) {
  return typeof value === 'string' && ((zero && value === '0') ||
    (/^[1-9]\d{0,18}$/.test(value) && BigInt(value) <= 9223372036854775807n))
}

// 表单和响应统一抛出可直接展示的本地错误，不透传底层异常。
export function check(ok, message = '接口响应异常，请重新查询') {
  if (!ok) throw new Error(message)
}

// 只允许可显示范围内的 Unix 秒进入日期组件，零值由业务分别解释。
export function timestamp(value, empty = '—') {
  return isId(value) && BigInt(value) <= 253402300799n ? formatUnix(value) : empty
}

// 按 Unicode 码点计数，保留正文空格，和服务端的字符限制一致。
export function requiredText(value, max, label) {
  check(typeof value === 'string' && value.trim() && [...value].length <= max,
    label + '不能为空且最多 ' + max + ' 字')
  return value
}

// 只有道具、数量、天数等 int32 表单值允许转为 JS 数字。
function positiveInt(value, max, label) {
  const text = String(value).trim()
  check(/^[1-9]\d{0,9}$/.test(text) && parseInt(text, 10) <= max,
    label + '须为 1 至 ' + max + ' 的整数')
  return parseInt(text, 10)
}

// 同种道具先合并再检查种数，确保预览和实际发放清单顺序相同。
export function mergeItems(rows, maxItems) {
  const totals = new Map()
  for (const row of rows) {
    const id = positiveInt(row.itemId, 2147483647, '道具 ID')
    const count = positiveInt(row.count, 2147483647, '道具数量') + (totals.get(id) || 0)
    check(count <= 2147483647, '同种道具合并后不能超过 2147483647')
    totals.set(id, count)
  }
  const limit = Math.min(10, maxItems)
  check(totals.size <= limit, '每封邮件最多 ' + limit + ' 种道具')
  return Array.from(totals, ([itemId, count]) => ({ itemId, count })).sort((a, b) => a.itemId - b.itemId)
}

// 单发必须先核对角色，恢复必须先读取任务。全服发送单独授权，不能从空角色推断。
export function canMail(context, op) {
  const has = p => context?.permissions?.includes(p) === true
  if (!has('gm.me') || !has('mail.context')) return false
  switch (op) {
    case 'send': return has('mail.send') && has('gm.player.read') && has('mail.read')
    case 'send-all': return has('mail.send_all')
    case 'resume': return has('mail.resume') && has('mail.read')
    case 'read': return has('mail.read')
    default: return false
  }
}

// 发信范围由显式选项确定，角色输入为空绝不能扩大范围。
export function sendBody(form, context, catalog) {
  const sender = form.sender.trim() || '系统'
  const items = mergeItems(form.items, context.maxItems)
  check(items.every(it => catalog.some(row => row.id === it.itemId)), '请重新加载目录并核对道具')
  const body = {
    sender: requiredText(sender, 64, '发件人'),
    title: requiredText(form.title, 64, '标题'),
    content: requiredText(form.content, 2000, '正文'),
    days: positiveInt(form.days, 106751, '有效天数'),
    items,
  }
  check(canMail(context, form.all ? 'send-all' : 'send'), '缺少发信或核对权限')
  if (form.all) check(!form.playerId, '请重新核对全服权限和范围')
  else {
    check(isId(form.playerId), '请输入有效的角色 ID')
    body.playerId = form.playerId
  }
  return body
}

// 领取快照只读取道具 ID 和数量。旧数据可能包含其他字段，绝不展示原文。
export function claimItems(raw) {
  if (typeof raw !== 'string' || !raw) return null
  try {
    const rows = JSON.parse(raw)
    if (!Array.isArray(rows) || !rows.length) return null
    return rows.map(row => {
      const itemId = row.ItemID ?? row.itemId
      const count = row.Count ?? row.count
      check(validItem({ itemId, count }))
      return { itemId, count }
    })
  } catch {
    return null
  }
}

// 仅接受配表和领取协议中的正 int32。
function validItem(row) {
  return [row?.itemId, row?.count].every(n => Number.isInteger(n) && n > 0 && n <= 2147483647)
}

// 分页不能把缺失、损坏或其他角色的记录降级成空页。
export function readPage(data, claims, playerId, page) {
  check(isId(data.total, true) && Array.isArray(data.list) && data.list.length <= PAGE_SIZE)
  const offset = BigInt(page - 1) * BigInt(PAGE_SIZE)
  const total = BigInt(data.total)
  check(data.list.length ? offset + BigInt(data.list.length) <= total : offset >= total)
  for (const row of data.list) {
    check(isId(row?.mailId) && isId(row.createdAt) &&
      isId(row.playerId, !playerId) && isId(row.playerMailId, !playerId))
    if (playerId) check(row.playerId === playerId, '返回的角色与查询条件不一致')
    if (claims) check(isId(row.id) && typeof row.items === 'string')
    else {
      check(isId(row.jobId, true) && isId(row.expireAt, true) &&
        Array.isArray(row.items) && row.items.every(validItem))
      check(['source', 'mailType', 'requestId', 'title', 'sender', 'content'].every(k => typeof row[k] === 'string'))
    }
  }
  return { list: data.list, total: data.total, hasNext: offset + BigInt(PAGE_SIZE) < total }
}

// 已完成只表示投递成功。失败批人数包含在剩余中，不能重复扣除。
export function readJob(data, jobId) {
  check(isId(jobId) && data.jobId === jobId && isId(data.mailId) &&
    Object.hasOwn(jobLabels, data.status) && typeof data.lastError === 'string')
  check(isId(data.createdAt) && isId(data.updatedAt))
  check(['success', 'total', 'failed', 'pauseVersion'].every(k => isId(data[k], true)))
  check([data.retries, data.consecutiveFailures].every(n => Number.isInteger(n) && n >= 0))
  if (data.status === 'paused') check(isId(data.pauseVersion), '暂停版本无效，无法恢复')
  const left = BigInt(data.total) - BigInt(data.success)
  check(left >= BigInt(data.failed) && (data.status !== 'completed' || (left === 0n && data.failed === '0')),
    '投递进度不一致，请人工核对')
  return { ...data, remaining: String(left) }
}

// 轮询只推进非终态，暂停后须人工排障。
export function shouldPoll(job) {
  return ['pending', 'running', 'retrying'].includes(job?.status)
}

// 校验完整具名身份和实际目标，不能用 health 或路由代替玩家库身份。
export function mailContext(data) {
  const { userId, username, role, environment, remoteSubject, targetId, maxItems } = data
  check(isId(userId) && validRole(role) &&
    [username, environment, remoteSubject].every(s => typeof s === 'string' && s.trim()) &&
    typeof targetId === 'string' && /^[a-f0-9]{64}$/.test(targetId) &&
    Number.isInteger(maxItems) && maxItems > 0, '无法确认具名账号或实际目标，操作已停止')
  return { userId, username, role, environment, remoteSubject, targetId, maxItems: Math.min(10, maxItems) }
}

// 身份、路由、玩家库或权限发生变化时不可沿用先前预览。
export function sameScope(a, b) {
  return !!a && !!b && ['userId', 'username', 'role', 'environment', 'remoteSubject', 'targetId']
    .every(k => a[k] === b[k])
}
