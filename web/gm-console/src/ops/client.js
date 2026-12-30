import { apiFetch } from '../api.js'

const targetPattern = /^[0-9a-f]{64}$/
const uuidPattern = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/

// 写入只认具名账号、实际节点和玩家库。禁止把已经丢失精度的 JSON 数字转回字符串。
function checkContext(ctx) {
  if (typeof ctx?.userId !== 'string' || !/^[1-9]\d{0,18}$/.test(ctx.userId) ||
    BigInt(ctx.userId) > 9223372036854775807n ||
    (ctx._http !== undefined && ctx._http !== 200) || (ctx.code !== undefined && ctx.code !== 0) ||
    typeof ctx.route !== 'string' || !/^[!-~]+$/.test(ctx.route) ||
    typeof ctx.targetId !== 'string' || !targetPattern.test(ctx.targetId)) {
    throw new Error('无法确认操作者、游戏节点或玩家库，请重新核对')
  }
}

// 网络错误只带本地文案，避免代理、序列化或底层异常回显请求内容。调用方可在身份变化时取消等待。
async function request(path, options, signal) {
  const controller = new AbortController()
  const abort = () => controller.abort()
  if (signal?.aborted) throw new Error('本次请求已取消')
  signal?.addEventListener('abort', abort, { once: true })
  const timer = setTimeout(abort, 15000)
  try {
    return await apiFetch(path, { ...options, cache: 'no-store', signal: controller.signal })
  } catch {
    throw new Error('请求超时、网络中断或响应无法解析')
  } finally {
    clearTimeout(timer)
    signal?.removeEventListener('abort', abort)
  }
}

// 每次预览和提交前均可重新获取上下文。只保留协议字段，避免后续确认意外改写绑定。
export async function getOpsContext(signal) {
  const data = await request('/gm/ops/context', { method: 'GET' }, signal)
  if (data?._http !== 200 || data.code !== 0) {
    const error = new Error(data?._http === 401 ? '登录已失效' :
      data?._http === 403 ? '无权获取操作上下文' : '无法核实操作上下文，请稍后重试')
    error._http = data?._http
    error.code = Number.isInteger(data?.code) ? data.code : -1
    throw error
  }
  checkContext(data)
  const { userId, route, targetId } = data
  return Object.freeze({ code: 0, message: 'ok', userId, route, targetId, _http: 200 })
}

// 内网 HTTP 可能不支持 randomUUID，此时用浏览器安全随机源按 UUID v4 规则生成。
function uuid() {
  const source = globalThis.crypto
  if (source?.randomUUID) return source.randomUUID().toLowerCase()
  if (!source?.getRandomValues) throw new Error('当前浏览器无法安全生成操作号')
  const bytes = source.getRandomValues(new Uint8Array(16))
  bytes[6] = (bytes[6] & 15) | 64
  bytes[8] = (bytes[8] & 63) | 128
  const hex = Array.from(bytes, n => n.toString(16).padStart(2, '0')).join('')
  return [hex.slice(0, 8), hex.slice(8, 12), hex.slice(12, 16), hex.slice(16, 20), hex.slice(20)].join('-')
}

// 仅新建操作时调用一次。全局操作使用 gm 前缀，重试必须继续使用原操作号。
export function newOpsRequestId(ctx, global = false) {
  checkContext(ctx)
  return (global ? 'gm' : ctx.targetId) + ':' + uuid()
}

// 按原单的上下文构造单值请求头，不自动换目标、换号或重试。预览类请求允许没有 requestId。
export async function postOps(path, body, ctx, signal) {
  checkContext(ctx)
  if (typeof path !== 'string' || !path.startsWith('/gm/')) throw new Error('操作路径无效')
  if (body && Object.hasOwn(body, 'requestId')) {
    const [prefix, id, ...extra] = typeof body.requestId === 'string' ? body.requestId.split(':') : []
    if ((prefix !== ctx.targetId && prefix !== 'gm') || extra.length || !uuidPattern.test(id) ||
      id === '00000000-0000-0000-0000-000000000000') throw new Error('操作号无效或与目标不符')
  }
  let payload
  try {
    payload = JSON.stringify(body)
  } catch {
    throw new Error('操作参数无法编码，未发送请求')
  }
  return request(path, {
    method: 'POST',
    headers: {
      'X-GM-User-Id': ctx.userId,
      'X-GM-Route': ctx.route,
      'X-GM-Target': ctx.targetId,
    },
    body: payload,
  }, signal)
}
