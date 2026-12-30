import { clearMe, currentUser } from './auth.js'

// 旧账号与审计接口仍把 int64 编号写成 JSON 整数。取原始十进制字面量，不使用已舍入的值。
export function parseLegacyList(raw) {
  return JSON.parse(raw, (key, value, context) => {
    if (!['id', 'targetUid', 'targetPlayerId'].includes(key) || typeof value !== 'number') return value
    const exact = context?.source ?? (Number.isSafeInteger(value) ? String(value) : '')
    if (!/^(0|[1-9]\d{0,18})$/.test(exact) || BigInt(exact) > 9223372036854775807n) throw new Error('无效编号')
    return exact
  })
}

// 旧请求晚到时禁止更新新账号页面，也不能因旧 401 清掉新会话。
export async function apiFetch(path, options = {}) {
  const owner = currentUser()
  const headers = { ...(options.headers || {}) }
  if (options.body && !headers['Content-Type']) {
    headers['Content-Type'] = 'application/json'
  }
  const res = await fetch(path, { credentials: 'include', cache: 'no-store', signal: AbortSignal.timeout(20000), ...options, headers })
  let data
  try {
    data = ['/gm/users', '/gm/ops/logs'].includes(path.split('?')[0]) ? parseLegacyList(await res.text()) : await res.json()
  } catch {
    data = null
  }
  if (currentUser() !== owner) throw new Error('登录身份或权限已变化')
  if (!data || typeof data !== 'object' || Array.isArray(data) || !Number.isInteger(data.code)) {
    data = { code: -1, message: `HTTP ${res.status}，响应不完整` }
  }
  if (res.status === 401) {
    clearMe()
    if (window.location.pathname !== '/login') {
      window.location.assign('/login')
    }
  }
  data._http = res.status
  return data
}

export function apiGet(path) {
  return apiFetch(path, { method: 'GET' })
}

export function apiPost(path, body) {
  return apiFetch(path, { method: 'POST', body: JSON.stringify(body) })
}

export function formatUnix(sec) {
  if (!sec) {
    return ''
  }
  const d = new Date(sec * 1000)
  const pad = (n) => String(n).padStart(2, '0')
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}:${pad(d.getSeconds())}`
}
