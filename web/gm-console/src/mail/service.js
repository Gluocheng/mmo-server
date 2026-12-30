import { apiFetch } from '../api.js'
import { currentUser, fetchMe } from '../auth.js'
import { sameIdentity } from '../ops/access.js'
import { canMail, check, isId, mailContext, PAGE_SIZE, readJob, readPage, sameScope } from './model.js'
import { validOrder } from './session.js'

const errors = {
  40008: '请核对角色是否存在',
  40031: '角色不存在，请核对角色 ID',
  40070: '请核对参数、道具配表和空包容量',
  40071: '请核对任务编号',
  40072: '任务已过期，不能恢复',
  40075: '请求号、状态或暂停版本冲突，请核对原单并刷新任务',
  40076: '服务暂时无法确认结果',
}

// 同时校验 HTTP 与业务码，默认按不明结果处理，不展示任意服务端错误原文。
async function request(path, options = {}) {
  const controller = new AbortController()
  const timeout = setTimeout(() => controller.abort(), 15000)
  let data
  try {
    data = await apiFetch(path, { ...options, cache: 'no-store', signal: controller.signal })
  } catch {
    throw new Error('请求超时、网络中断或响应无法解析')
  } finally {
    clearTimeout(timeout)
  }
  const { code, _http: status } = data
  if (status === 200 && code === 0) return data
  const hint = status === 401 ? '登录已失效' : status === 403 ? '无操作权限' :
    errors[code] || '请求异常，请核对身份、目标与参数'
  const error = new Error(hint + '（HTTP ' + status + '，业务码 ' + (Number.isInteger(code) ? code : '未知') + '）')
  error.rejected = [200, 400, 401, 403, 409].includes(status) &&
    [40008, 40029, 40030, 40031, 40032, 40070, 40071, 40072, 40075].includes(code)
  throw error
}

// 始终通过实际业务链路确认具名账号和库。
export async function fetchContext(binding = null) {
  // 提交或恢复可见时刷新权限。目标上下文不提供权限，不能采信缓存或上下文字段授权。
  const me = binding ? await fetchMe(binding) : currentUser()
  check(me?.permissions?.includes('mail.context'), '无法核实邮件访问权限，请刷新页面')
  const context = mailContext(await request('/gm/mail/context'))
  check(me === currentUser() && sameIdentity(me, context), '账号或权限已变更，请刷新页面')
  return { ...context, permissions: me.permissions }
}

// 发信前要求返回唯一有效角色和实际目标，不接受缺失目标的普通查角结果。
export async function fetchPlayer(id, context) {
  check(isId(id), '请输入有效的角色 ID')
  const data = await request('/gm/player?playerId=' + id)
  check(data.targetId === context.targetId, '角色所属目标不一致，请重新进入邮件管理')
  const row = data.list?.[0]
  check(Array.isArray(data.list) && data.list.length === 1 && row?.playerId === id &&
    row.deleted === false && typeof row.name === 'string' && row.name, '未找到唯一有效角色，请核对角色 ID')
  return { playerId: id, name: row.name }
}

// 任务状态必须来自预览绑定的目标。
export async function fetchJob(id, context) {
  check(isId(id), '请输入有效的任务 ID')
  const data = await request('/gm/mail/job?jobId=' + id)
  check(data.targetId === context.targetId, '任务目标不一致，请重新核对环境')
  return readJob(data, id)
}

// 查询条件只使用服务端支持的字段。
export async function fetchPage(claims, playerId, page) {
  check((!claims && !playerId) || isId(playerId), '请输入有效的角色 ID')
  const query = new URLSearchParams({ page, pageSize: PAGE_SIZE })
  if (playerId) query.set('playerId', playerId)
  const data = await request('/gm/mail/' + (claims ? 'claims' : 'list') + '?' + query)
  return readPage(data, claims, playerId, page)
}

// 创建新单前生成标准 UUID。内网 HTTP 上 randomUUID 可能不可用。
function uuid() {
  if (crypto.randomUUID) return crypto.randomUUID()
  const bytes = crypto.getRandomValues(new Uint8Array(16))
  bytes[6] = (bytes[6] & 15) | 64
  bytes[8] = (bytes[8] & 63) | 128
  const hex = Array.from(bytes, byte => byte.toString(16).padStart(2, '0')).join('')
  return [hex.slice(0, 8), hex.slice(8, 12), hex.slice(12, 16), hex.slice(16, 20), hex.slice(20)].join('-')
}

// 预览与可编辑表单分离，避免确认时读取已被修改的数据。
export function newOrder(context, draft) {
  check(canMail(context, draft.op), '缺少邮件操作权限')
  const order = JSON.parse(JSON.stringify({ ...draft, context: mailContext(context), created: Date.now() }))
  order.body.requestId = context.targetId + ':' + uuid()
  check(validOrder(order), '无操作权限或请求参数不完整')
  return order
}

// 所有写请求都只使用冻结时的绑定和参数。恢复成功回执代表当时的进度。
export async function postOrder(order, context) {
  check(validOrder(order) && canMail(context, order.op) && sameScope(order.context, context), '账号或目标变更，请重新核对')
  const { userId, remoteSubject, targetId } = order.context
  const { op, body } = order
  const result = await request('/gm/mail/' + op, {
    method: 'POST',
    headers: {
      'X-GM-Mail-User-Id': userId,
      'X-GM-Mail-Route': remoteSubject,
      'X-GM-Mail-Target': targetId,
    },
    body: JSON.stringify(body),
  })
  if (op === 'resume') {
    readJob(result, body.jobId)
    check(result.status === 'pending' && result.pauseVersion === body.pauseVersion && result.mailId === order.job.mailId)
  } else {
    const other = op === 'send' ? result.jobId : result.playerMailId
    check(isId(result.mailId) && isId(op === 'send' ? result.playerMailId : result.jobId) &&
      (other === undefined || other === '0'))
  }
  return result
}

// 首次写入不明后，即使后续重试被明确拒绝也必须继续保留原单。
export function needsReview(retrying, error) {
  return retrying || !error.rejected
}
