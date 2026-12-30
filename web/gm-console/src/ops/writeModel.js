// 旧版 Go 写接口的 ID 仍是 JSON 整数。先校验十进制文本，再直接输出整数，禁止经 Number 中转。
export function exactId(input) {
  const id = typeof input === 'string' ? input.trim() : ''
  if (!/^[1-9]\d{0,18}$/.test(id) || BigInt(id) > 9223372036854775807n) throw new Error('请填写有效的正整数 ID')
  return id
}

// 仅对旧协议的顶层 ID 字段输出数字。新改绑接口 userId 及所有普通字符串保持引号。
export function encodeWrite(body) {
  const parts = Object.entries(body).map(([key, value]) => {
    const raw = ['uid', 'playerId', 'id'].includes(key) ? exactId(value) : JSON.stringify(value)
    if (raw === undefined) throw new Error('请求字段缺失')
    return JSON.stringify(key) + ':' + raw
  })
  return '{' + parts.join(',') + '}'
}

// 数量、槽位与场景编号使用非负 int32，格式错误时不能隐式转为全服或永久。
export function intField(value, label, minimum = 1, maximum = 2147483647) {
  const raw = String(value ?? '').trim()
  if (!/^\d+$/.test(raw) || Number(raw) < minimum || Number(raw) > maximum) {
    throw new Error(`${label}须为 ${minimum} 至 ${maximum} 的整数`)
  }
  return Number(raw)
}

// 对外只给出本地错误说明，避免泄露底层异常、密码或请求正文。
export function writeError(data) {
  const known = {
    'gm role exists': '角色编码已存在',
    'gm user exists': '用户名已存在',
    'gm role in use': '仍有账号绑定该角色，含已禁用账号',
    'builtin gm role cannot be changed': '内置角色不允许此修改',
    'cannot remove last active admin': '请至少保留一个启用的管理员账号',
    'invalid gm role': '请检查角色编码或刷新角色列表',
    'invalid gm permission': '权限目录已变化，请刷新后重试',
    'invalid management request': '请求格式不正确，请刷新后核对',
    'invalid username or display name': '请核对用户名与显示名，最多 64 字',
    'invalid gm role name': '角色名称须为 1 至 64 字',
    'reason required': '操作原因须为 1 至 256 字',
    'invalid password length': '密码须为 6 至 72 字节',
  }
  if (data._http === 403) return '权限不足，请刷新页面核对授权'
  if (data._http === 401) return '会话已失效，请重新登录'
  if (data.code === 40031) return '找不到目标，请刷新后核对'
  if (Object.hasOwn(known, data.message)) return known[data.message]
  return `操作未完成（HTTP ${data._http}，业务码 ${data.code}）`
}
