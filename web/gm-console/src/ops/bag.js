import { check, id, integer, unix } from './bagGiftSwitch.js'

// 槽号从 0 开始，清空只能指向单种背包，不允许“全部”或空值。
export function bagParams(form) {
  const base = { playerId: id(form.playerId.trim(), '角色 ID'), bagType: integer(form.bagType, '背包类型') }
  if (form.mode === 'clear') return base
  check(form.mode === 'move-slot', '请选择背包操作')
  const fromSlot = integer(form.fromSlot, '原槽位', 0)
  const toSlot = integer(form.toSlot, '目标槽位', 0)
  check(fromSlot !== toSlot, '原槽位和目标槽位不能相同')
  return { ...base, fromSlot, toSlot }
}

// 预览只能用于原目标、原参数，确认短语不能由异常回包随意指定。
export function bagPreview(data, params, ctx, now) {
  const clear = params.fromSlot == null
  const phrase = clear ? '确认清空' : '确认移动'
  check(data.targetId === ctx.targetId && typeof data.nodeId === 'string' && data.nodeId &&
    (data.operatorId == null || data.operatorId === ctx.userId) &&
    Object.entries(params).every(([key, value]) => data[key] === value),
    '预览返回的操作者、目标或参数不匹配，请重新预览')
  check(typeof data.previewId === 'string' && data.previewId.startsWith(ctx.targetId + ':') &&
    typeof data.snapshotHash === 'string' && data.snapshotHash && data.confirmPhrase === phrase &&
    (!clear || (typeof data.confirmName === 'string' && data.confirmName)) && data.summary != null,
    '预览缺少目标、快照或确认信息，请重新预览')
  const expiresAt = unix(data.expiresAt)
  check(expiresAt > now, '预览已过期，请重新预览')
  return { ctx, params, phrase, expiresAt, previewId: data.previewId, name: clear ? data.confirmName : '',
    nodeId: data.nodeId, summary: data.summary, hash: data.snapshotHash }
}

// 逐字校验，不去掉首尾空格。原因只用于本地复核，确认接口按约定发送固定字段。
export function bagConfirmation(preview, name, text, now) {
  check(preview && now < preview.expiresAt, '预览已过期，请重新预览')
  check(text === preview.phrase && (!preview.name || name === preview.name), '请逐字输入角色名和确认短语')
  const body = { ...preview.params, previewId: preview.previewId, confirmText: text }
  if (preview.name) body.confirmName = name
  return body
}

// 回执必须与当前单据一致，移动、合并和交换均由背包服务判定。
export function bagReceipt(data, { body }) {
  check(data.requestId === body.requestId && data.previewId === body.previewId &&
    data.playerId === body.playerId && data.bagType === body.bagType)
  const prefix = '角色 ' + body.playerId + ' · 背包 ' + body.bagType + ' · '
  if (body.fromSlot == null) {
    return prefix + '已清空 ' + integer(data.removedSlots, '清空槽数', 0) + ' 个槽，移除 ' +
      integer(data.removedItemCount, '道具数', 0, Number.MAX_SAFE_INTEGER) + ' 件道具'
  }
  const labels = { move: '移动', merge: '合并', swap: '交换' }
  check(data.fromSlot === body.fromSlot && data.toSlot === body.toSlot && Object.hasOwn(labels, data.action))
  return prefix + '槽 ' + body.fromSlot + ' → ' + body.toSlot + '，已' + labels[data.action]
}
