import { check, integer, required, timeRange, unix } from './bagGiftSwitch.js'

export const switchRoot = '/gm/ops/switches'

// 白名单由服务端维护。前端只保证键是一个安全的路径段，不拼接任意路径。
export function switchKey(value) {
  const key = required(value, '开关键', 64)
  check(key !== '.' && key !== '..' && !/[\\/\s?#%]/.test(key), '开关键不能包含空白或路径分隔符')
  return key
}

// 单查和列表共用相同的数据约束，配置状态与服务端按游戏时间计算的生效状态分别展示。
export function switchRow(row, expected) {
  const key = switchKey(row.key)
  check((!expected || key === expected) && typeof row.enabled === 'boolean' && typeof row.effective === 'boolean')
  const version = integer(row.version, '版本', 0, Number.MAX_SAFE_INTEGER)
  const startsAt = unix(row.startsAt)
  const endsAt = unix(row.endsAt)
  check(!endsAt || endsAt > startsAt)
  return { key, enabled: row.enabled, effective: row.effective, version, startsAt, endsAt,
    updatedAt: unix(row.updatedAt), updatedBy: String(row.updatedBy ?? ''), reason: String(row.reason ?? '') }
}

// 新建总是使用 0，更新使用原始版本，禁止基于页面最新行静默替换确认单版本。
export function switchBody(form) {
  check(typeof form.enabled === 'boolean')
  return { enabled: form.enabled, expectedVersion: integer(form.version, '预期版本', 0, Number.MAX_SAFE_INTEGER - 1),
    reason: required(form.reason), ...timeRange(form.start, form.end) }
}

// 只把服务端确认的版本视为保存成功；不推断游戏进程已收到推送。
export function switchReceipt(data, sent) {
  const row = switchRow(data)
  check(sent.path === switchRoot + '/' + encodeURIComponent(row.key) && data.requestId === sent.body.requestId &&
    row.version === sent.body.expectedVersion + 1 && row.enabled === sent.body.enabled)
  return row.key + ' 已保存为版本 ' + row.version + '，保存时' + (row.effective ? '有效' : '未生效')
}
