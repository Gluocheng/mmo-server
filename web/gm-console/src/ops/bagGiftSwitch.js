// 页面只显示本地校验提示，禁止把服务端异常、凭据或礼包码原文拼进错误消息。
export class OpsError extends Error {
  constructor(message, code = 0) {
    super(message)
    this.code = code
  }
}

// 对不完整回包同样抛错，写入后不能将这种情况解释成失败并重新发单。
export function check(ok, message = '响应不完整，请重新核对') {
  if (!ok) throw new OpsError(message)
}

// int64 编号一律保留十进制字符串，不能尝试修复已经发生精度丢失的 JSON 数字。
export function id(value, label = '编号') {
  check(typeof value === 'string' && /^[1-9]\d{0,18}$/.test(value) && BigInt(value) <= 9223372036854775807n,
    label + '须为有效的正整数编号')
  return value
}

// 仅配表编号、数量、槽号、版本等非 int64 ID 可在校验安全范围后转为数值。
export function integer(value, label, min = 1, max = 2147483647) {
  const text = String(value ?? '').trim()
  const n = Number(text)
  check(/^(0|[1-9]\d*)$/.test(text) && Number.isSafeInteger(n) && n >= min && n <= max,
    label + '须为 ' + min + ' 到 ' + max + ' 的整数')
  return n
}

// 以 Unicode 码点计数，纯空白原因不允许提交。
export function required(value, label = '操作原因', limit = 256) {
  const text = typeof value === 'string' ? value.trim() : ''
  check(text && [...text].length <= limit, label + '须为 1 到 ' + limit + ' 字')
  return text
}

// 日期组件用本地时间和毫秒，接口用 Unix 秒。只在未填写时解除对应边界。
export function timeRange(start, end) {
  const seconds = ms => ms == null ? 0 : Math.floor(integer(ms, '日期', 1000, 253402300799999) / 1000)
  const startsAt = seconds(start)
  const endsAt = seconds(end)
  check(!endsAt || endsAt > startsAt, '结束时间必须晚于开始时间')
  return { startsAt, endsAt }
}

// 解析服务端 Unix 秒并限制显示范围，不能让损坏的数据意外变为无限期。
export function unix(sec) {
  return integer(sec ?? 0, '时间', 0, 253402300799)
}

// 操作人、游戏路由、玩家库必须同时匹配，禁止沿用跨库的批次和版本。
export function sameTarget(a, b) {
  return !!a && !!b && a.userId === b.userId && a.route === b.route && a.targetId === b.targetId
}

// 只有两个独立只读入口可省略写入目标。可编辑的开关和可停用的批次仍按原目标核对。
export function needsOpsTarget(permission, permissions) {
  if (permission === 'ops.switch.read') return permissions.includes('ops.switch.write')
  if (permission === 'giftcode.export') return permissions.includes('giftcode.manage')
  return true
}

const hints = {
  40029: '登录已失效，请重新登录',
  40030: '参数不合法，请核对输入和配表',
  40031: '目标不存在，请核对编号或名称',
  40032: '无此操作权限，请重新核实账号权限',
  40080: '预览已过期或已使用，请重新预览',
  40081: '目标或状态已改变，请重新预览',
  40082: '操作号或处理状态冲突，请核对原单',
  40083: '操作结果尚未确定',
  40084: '原单正在处理中',
  40087: '批次已过期、停用或库存不足',
  40088: '开关版本已变化，请重新读取后再确认',
  40090: '会话或数据服务暂不可用',
}

// 只接受正常 HTTP 与明确成功业务码，避免代理错误页、未知状态误报成功。
export function response(data) {
  if (data?._http === 200 && data.code === 0) return data
  const code = data?._http === 401 ? 40029 : data?._http === 403 ? 40032 : data?.code
  const known = Number.isInteger(code) && Object.hasOwn(hints, code)
  throw new OpsError(known ? hints[code] : '请求异常，请核对操作状态',
    known && data._http >= 400 && data._http < 500 ? code : 0)
}

// 冲突、超时、服务故障或无法解析的回执不能换号。重试被拒也不能推断第一次未执行。
export function retainOrder(error, retrying) {
  return retrying || ![40029, 40030, 40031, 40032, 40080, 40081, 40087, 40088].includes(error?.code)
}
