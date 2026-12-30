import { check, id, integer, required, timeRange, unix } from './bagGiftSwitch.js'

export const giftRoot = '/gm/giftcode/batches'
export const pageSize = 20

// 先合并同种配表道具，再校验种类和 int32 数量，确认页和写请求共用合并结果。
export function giftBatch(form) {
  const name = required(form.name, '批次名称', 64)
  const count = integer(form.count, '生成数量', 1, 10000)
  const maxRedemptions = integer(form.maxRedemptions, '每码可兑次数')
  const totals = new Map()
  for (const row of form.items) {
    const itemId = integer(row.itemId, '道具 ID')
    const quantity = integer(row.count, '道具数量') + (totals.get(itemId) || 0)
    totals.set(itemId, integer(quantity, '合并后的道具数量'))
  }
  check(totals.size >= 1 && totals.size <= 10, '奖励需要 1 至 10 种道具')
  const items = Array.from(totals, ([itemId, amount]) => ({ itemId, count: amount }))
    .sort((a, b) => a.itemId - b.itemId)
  return { name, count, maxRedemptions, items, ...timeRange(form.start, form.end) }
}

// 服务端意外返回完整码或未知文字时也不展示原文。列表只保存允许显示的字段。
function maskText(text) {
  return typeof text === 'string' ? text.replace(/GC-[a-z0-9]{16}/gi, 'GC-****') : ''
}

// 码列表严格检查掩码，忽略明文字段，剩余次数由已兑和上限计算。
function codeRow(row, batchId) {
  if (row.batchId != null) check(row.batchId === batchId)
  const redeemed = integer(row.redeemedCount, '已兑次数', 0)
  const max = integer(row.maxRedemptions, '兑换上限')
  check(redeemed <= max)
  const mask = row.codeMasked
  return {
    codeId: id(row.codeId), status: maskText(row.status),
    codeMasked: typeof mask === 'string' && /^[A-Z0-9-]{3}\*{4,}[A-Z0-9]{3}$/.test(mask) ? mask : '****',
    remaining: max - redeemed, redeemed, max,
  }
}

// 批次列表协议用 id，创建和停用回执用 batchId，统一为字符串后再绑定操作。
function batchRow(row) {
  check(row.id == null || row.batchId == null || row.id === row.batchId, '批次编号不一致')
  return { batchId: id(row.id ?? row.batchId), name: maskText(row.name), status: maskText(row.status),
    count: integer(row.count, '批次数量', 1, 10000), startsAt: unix(row.startsAt), endsAt: unix(row.endsAt) }
}

// 只接受当前查询的页码和批次，防止错误页显示为正常的空结果。
export function giftPage(data, page, batchId = '') {
  const total = integer(data.total, '记录总数', 0, Number.MAX_SAFE_INTEGER)
  check(Array.isArray(data.list) && data.list.length <= pageSize && Number(data.page) === page &&
    Number(data.pageSize) === pageSize && (!batchId || data.batchId == null || data.batchId === batchId))
  const list = data.list.map(row => batchId ? codeRow(row, batchId) : batchRow(row))
  return { list, page, total, batchId, hasNext: page * pageSize < total }
}

// 仅用户明确导出时使用，调用方直接交给下载器。校验批次和码格式，禁止返回任意服务端内容。
export function giftFile(data, batchId) {
  check(data.batchId === id(batchId) && Array.isArray(data.codes) && data.codes.length > 0 && data.codes.length <= 10000,
    '导出返回的批次或数量异常，已取消下载')
  const codes = data.codes.map(({ codeId, code, status }) => {
    check(typeof code === 'string' && /^GC-[0-9A-HJKMNP-TV-Z]{16}$/.test(code), '礼包码格式异常，已取消下载')
    return { codeId: id(codeId), code, status: maskText(status) }
  })
  return JSON.stringify({ batchId, codes })
}

// 创建回执可能携带完整码，只取批次号和计数。停用要确认服务端实际回执的批次。
export function giftReceipt(data, sent) {
  const batchId = id(data.batchId, '批次 ID')
  if (sent.path === giftRoot) {
    check(integer(data.count, '生成数量', 1, 10000) === sent.body.count)
    return '已创建批次 ' + batchId + '，共 ' + sent.body.count + ' 个码。请按需单独导出。'
  }
  check(sent.path === giftRoot + '/' + batchId + '/disable' && data.status === 'disabled')
  return '批次 ' + batchId + ' 已停用'
}
