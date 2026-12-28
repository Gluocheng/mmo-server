import { shallowRef } from 'vue'

const me = shallowRef(null)
let lastUsername = ''
let revision = 0

// 仅返回最近一次核实的身份。暂时不可用时不能沿用旧权限。
export function currentUser() {
  return me.value
}

export function isAdmin() {
  return me.value?.role === 'admin'
}

// 本地权限失效时作废在途响应，不向其他标签重复广播。
export function forgetMe() {
  revision++
  me.value = null
  lastUsername = ''
}

// 已明确退出、会话过期或切换身份，才通知各标签清理敏感数据。
export function clearMe() {
  forgetMe()
  window.dispatchEvent(new Event('gm-identity-changed'))
}

// HTTP 成功且业务响应完整才能建立身份，未知角色不能进入控制台。
function identity(data) {
  if (data?.code !== 0 || typeof data.username !== 'string' || !data.username.trim() ||
      !['operator', 'admin'].includes(data.role)) return null
  return {
    username: data.username,
    role: data.role,
    displayName: typeof data.displayName === 'string' && data.displayName || data.username,
  }
}

// null 仅表示已确认未登录。undefined 表示无法核实，保留原单和原截止时间。
export async function fetchMe() {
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
    if (res.status === 200) user = identity(await res.json())
  } catch {
    // 网络中断、超时和格式错误都不能推断 Cookie 已失效。
  }
  if (seq !== revision) return undefined
  if (!user) {
    me.value = null
    return undefined
  }
  if (lastUsername && lastUsername !== user.username) clearMe()
  lastUsername = user.username
  me.value = user
  return user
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
  const user = res.status === 200 && identity(data)
  if (seq !== revision || !user) {
    return { ok: false, http: res.status, message: res.status === 403 ? '账号不可用' : '暂时无法确认登录结果，请重试' }
  }
  clearMe()
  me.value = user
  lastUsername = user.username
  return { ok: true, me: user }
}

// 本地退出立即清理，不等待注销请求完成。
export async function logout() {
  clearMe()
  await fetch('/gm/auth/logout', { method: 'POST', credentials: 'include' })
}

// 登录和身份复查均只接受站内路径，避免外部地址和错误页自循环。
export function localDestination(path) {
  if (typeof path !== 'string' || !path.startsWith('/') || path.startsWith('//') ||
      path.includes('\\') || path.split(/[?#]/)[0] === '/auth-retry') return '/'
  return path
}

// 未核实身份时连登录表单也不开放，只有真正的 401 才走匿名分支。
export function authDecision(to, user) {
  if (user === undefined) return { path: '/auth-retry', query: { redirect: to.fullPath }, replace: true }
  if (to.path === '/login') return user ? { path: '/' } : true
  if (!user) return { path: '/login', query: { redirect: to.fullPath } }
  if (to.meta.admin && user.role !== 'admin') return { path: '/' }
  return true
}
