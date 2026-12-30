import { shallowRef } from 'vue'
import { canVisit, sameIdentity, validRole } from './ops/access.js'

// 临时故障与已退出必须是两个独立状态。即使已隐藏身份，后续 401 或跨标签退出仍须触发清理。
const UNVERIFIED = Symbol('unverified session')
const me = shallowRef(null)
const denied = shallowRef(false)
let previous = null
export const NO_ACCESS = Symbol('no console permission')
let revision = 0

// 仅返回最近一次核实的身份。暂时不可用时不能沿用旧权限。
export function currentUser() {
  return sessionUnavailable() ? null : me.value
}

// 仅用于暂停交互和保留待核实原单，此状态绝不提供可用权限。
export function sessionUnavailable() {
  return me.value === UNVERIFIED
}

// 业务确认弹窗中的复核也可能发现 gm.me 已被收回，此时仍须允许主动退出。
export function consoleDenied() {
  return denied.value
}

// 只有后台账号与角色写入使用不可下放的管理员判定。
export function isAdmin() {
  const user = currentUser()
  return !!user?.userId && user.role === 'admin' && can('gm.user.manage')
}

// 读取当前响应的权限点，任何角色均不补充默认权限。
export function can(permission) {
  return currentUser()?.permissions?.includes(permission) === true
}

// 本地权限失效时作废在途响应，不向其他标签重复广播。
export function forgetMe() {
  revision++
  me.value = null
  previous = null
  denied.value = false
}

// 已明确退出、会话过期或切换身份，才通知各标签清理敏感数据。
export function clearMe() {
  forgetMe()
  window.dispatchEvent(new Event('gm-identity-changed'))
}

// 登录只确认 Cookie 已签发，后续 /me 返回的编号和权限才可用于授权。
function validLogin(data) {
  return data?.code === 0 && typeof data.username === 'string' && !!data.username.trim() && validRole(data.role)
}

// 大编号必须是规范十进制字符串，共享令牌的空 userId 不作为控制台身份。
function identity(data) {
  if (!validLogin(data) || typeof data.userId !== 'string' || !/^[1-9]\d{0,18}$/.test(data.userId) ||
      BigInt(data.userId) > 9223372036854775807n) return null
  const permissions = Array.isArray(data.permissions) && data.permissions.every(p => typeof p === 'string')
    ? [...new Set(data.permissions)].sort() : []
  return Object.freeze({
    userId: data.userId, username: data.username, role: data.role,
    displayName: typeof data.displayName === 'string' && data.displayName || data.username,
    permissions: Object.freeze(permissions),
  })
}

// null 仅表示已确认未登录。undefined 表示无法核实，保留原单和原截止时间。
export async function fetchMe(expected = null) {
  const seq = ++revision
  let user
  try {
    const res = await fetch('/gm/auth/me', {
      credentials: 'include', cache: 'no-store', signal: AbortSignal.timeout(10000),
    })
    if (seq !== revision) return undefined
    if (res.status === 401) {
      clearMe()
      return null
    }
    if (res.status === 403) {
      me.value = null
      denied.value = true
      return NO_ACCESS
    }
    if (res.status === 200) user = identity(await res.json())
  } catch {
    // 网络中断、超时和格式错误都不能推断 Cookie 已失效。
  }
  if (seq !== revision) return undefined
  denied.value = false
  if (!user) {
    me.value = UNVERIFIED
    return undefined
  }
  // 确认或复核期间换人时停在提示页，禁止直接用新身份重新挂载旧操作页面。
  if (expected && !sameIdentity(expected, user)) {
    clearMe()
    return undefined
  }
  if (previous && !sameIdentity(previous, user)) clearMe()
  previous = user
  if (!canVisit(user, '/')) {
    me.value = null
    denied.value = true
    return NO_ACCESS
  }
  // 身份未变时沿用对象，变更时使旧请求、表单和确认框的快照失效。
  if (JSON.stringify(me.value) !== JSON.stringify(user)) me.value = user
  return me.value
}

// 登录失败不改变其他标签的会话。登录成功后仍由路由守卫重新核实 Cookie。
export async function login(username, password) {
  const seq = ++revision
  const res = await fetch('/gm/auth/login', {
    method: 'POST',
    credentials: 'include',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ username, password }),
    signal: AbortSignal.timeout(10000),
  })
  const data = await res.json().catch(() => null)
  const user = res.status === 200 && validLogin(data)
  if (seq !== revision || !user) {
    return { ok: false, http: res.status, message: res.status === 403 ? '账号不可用' : '暂时无法确认登录结果，请重试' }
  }
  clearMe()
  return { ok: true }
}

// 本地退出立即清理，不等待注销请求完成。
export async function logout() {
  clearMe()
  await fetch('/gm/auth/logout', { method: 'POST', credentials: 'include', signal: AbortSignal.timeout(10000) })
}

// 登录和身份复查均只接受站内路径，避免外部地址和错误页自循环。
export function localDestination(path) {
  if (typeof path !== 'string' || !path.startsWith('/') || path.startsWith('//') ||
      path.includes('\\') || ['/auth-retry', '/no-access'].includes(path.split(/[?#]/)[0])) return '/'
  return path
}

// 未核实身份时连登录表单也不开放，只有真正的 401 才走匿名分支。
export function authDecision(to, user) {
  if (user === undefined) return { path: '/auth-retry', query: { redirect: to.fullPath }, replace: true }
  if (user === NO_ACCESS) return { path: '/no-access', replace: true }
  if (to.path === '/login') return user ? { path: '/' } : true
  if (!user) return { path: '/login', query: { redirect: to.fullPath } }
  if (!canVisit(user, to.path)) return { path: '/' }
  return true
}
