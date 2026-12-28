import { check, isId, sameScope } from './model.js'

const CACHE = 'gm.mail.pending.v1'
const RESET = 'gm.mail.session-reset'
export const MAIL_RESET = 'gm-mail-reset'
export const MAX_AGE = 15 * 60 * 1000
let timer

// 只保留一个未决操作，原单号、账号和目标都必须一致才允许使用。
export function validOrder(order) {
  const { body, context, op } = order
  if (!body || !context || typeof body.requestId !== 'string' ||
    !body.requestId.startsWith(context.targetId + ':') ||
    !/^[a-f0-9]{64}:[a-f0-9]{8}-[a-f0-9]{4}-4[a-f0-9]{3}-[89ab][a-f0-9]{3}-[a-f0-9]{12}$/.test(body.requestId)) return false
  if (op === 'resume') return context.role === 'admin' && isId(body.jobId) && isId(body.pauseVersion) &&
    order.job?.jobId === body.jobId && order.job.pauseVersion === body.pauseVersion && isId(order.job.mailId) &&
    typeof body.reason === 'string' && !!body.reason.trim()
  if (!Array.isArray(body.items) || typeof body.title !== 'string' || typeof body.content !== 'string') return false
  return op === 'send' ? isId(body.playerId) : op === 'send-all' && context.role === 'admin' && !('playerId' in body)
}

// 清理仅影响邮件缓存，不碰其他模块的数据。
export function clearOrder() {
  clearTimeout(timer)
  try { window.sessionStorage.removeItem(CACHE) } catch { /* 禁用存储时无法暂存 */ }
}

// 首次写入固定截止时间，刷新、重试或跳转其他页面都不延长。
function scheduleExpiry(deadline) {
  clearTimeout(timer)
  timer = setTimeout(clearOrder, Math.max(0, deadline - Date.now()))
}

// 暂存失败时禁止提交，防止超时后丢失唯一请求号。
export function storeOrder(order) {
  check(validOrder(order), '请求号或操作参数无效')
  try {
    window.sessionStorage.setItem(CACHE, JSON.stringify(order))
    scheduleExpiry(order.deadline)
  } catch {
    throw new Error('无法暂存原单，请检查浏览器存储设置，本次未提交')
  }
}

// 只检查存储和原始截止时间，不依赖路由、登录或后端请求。坏缓存不能无限留存。
function readOrder() {
  let order
  try {
    const raw = window.sessionStorage.getItem(CACHE)
    if (raw == null) return null
    order = JSON.parse(raw)
    check(validOrder(order) && Number.isSafeInteger(order.deadline) && order.deadline <= Date.now() + MAX_AGE)
  } catch {
    clearOrder()
    throw new Error('无法读取待核对记录，请先人工对账')
  }
  if (Date.now() >= order.deadline) {
    clearOrder()
    return null
  }
  scheduleExpiry(order.deadline)
  return order
}

// 不向其他账号展示旧单。不同目标保留原始绑定，绝不改写为当前目标。
export function loadOrder(context) {
  const order = readOrder()
  if (!order) return null
  if (order.context.userId !== context.userId || order.context.username !== context.username) {
    clearOrder()
    return null
  }
  check(sameScope(order.context, context), '存在其他目标或权限下的待核对记录，请返回原目标核实')
  return order
}

// Cookie 跨标签共享，sessionStorage 不共享。通知只携带失效信号，不传业务参数。
function resetHere() {
  clearOrder()
  window.dispatchEvent(new Event(MAIL_RESET))
}

// 登录、退出和会话失效都清理当前标签及其他标签的预览、表单和待核对缓存。
export function resetMailSession() {
  if (typeof window === 'undefined') return
  resetHere()
  try {
    window.localStorage.setItem(RESET, String(Date.now()))
  } catch { /* 隐私模式仍由 context 校验拦截旧身份 */ }
}

// 整页导航会销毁旧定时器。后台冻结、往返缓存恢复时也要立即重查，不能重新计满 15 分钟。
function resumeExpiry() {
  try { readOrder() } catch { /* 存储不可用不能阻止其他控制台页面启动 */ }
}

// 在路由守卫执行前安装，概览、登录等页面也负责回收本标签的暂存。
export function installMailSession() {
  resumeExpiry()
  window.addEventListener('pageshow', resumeExpiry)
  document.addEventListener('visibilitychange', resumeExpiry)
  window.addEventListener('gm-identity-changed', resetMailSession)
  window.addEventListener('storage', event => {
    if (event.key === RESET) resetHere()
  })
}
