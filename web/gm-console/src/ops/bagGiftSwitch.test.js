import { test } from 'node:test'
import assert from 'node:assert/strict'
import { id, needsOpsTarget, OpsError, response, retainOrder, sameTarget, timeRange } from './bagGiftSwitch.js'
import { bagConfirmation, bagParams, bagPreview, bagReceipt } from './bag.js'
import { giftBatch, giftFile, giftPage, giftReceipt, giftRoot } from './gift.js'
import { switchBody, switchKey, switchReceipt, switchRoot, switchRow } from './switch.js'

const playerId = '9007199254740993'
const ctx = { userId: playerId, route: 'game.1', targetId: 'a'.repeat(64) }
const params = { playerId, bagType: 2 }
const preview = { ...params, operatorId: ctx.userId, targetId: ctx.targetId, nodeId: '10001',
  previewId: ctx.targetId + ':d955b135-169b-46a5-8ed0-c7d18fa291e4', summary: { removedSlots: 0 },
  confirmName: '小猫', confirmPhrase: '确认清空', expiresAt: 200, snapshotHash: 'b'.repeat(64) }
const batch = { name: '开服', count: '10000', maxRedemptions: '2', items: [{ itemId: '55', count: '1' }] }
const fakeCode = 'GC-' + 'A'.repeat(16)
const page = { total: 21, page: 1, pageSize: 20 }
const sw = { key: 'spring', version: 2, enabled: true, effective: false, startsAt: 200, endsAt: 300, reason: '开服' }

test('大编号只接受十进制正整数字符串，不允许丢失精度后继续提交', () => {
  assert.equal(id(playerId), playerId)
  assert.equal(id('9223372036854775807'), '9223372036854775807')
  for (const invalid of [Number(playerId), '0', '012', '9223372036854775808', '1e6']) {
    assert.throws(() => id(invalid), OpsError)
  }
})

test('用户、路由和数据库任一改变均不再是原目标', () => {
  assert.ok(sameTarget(ctx, { ...ctx }))
  for (const key of Object.keys(ctx)) assert.equal(sameTarget(ctx, { ...ctx, [key]: 'x' }), false)
})

test('单独的开关读和礼包导出无需目标权限，其他模块写权限不影响判断', () => {
  for (const [read, write] of [['ops.switch.read', 'ops.switch.write'], ['giftcode.export', 'giftcode.manage']]) {
    assert.equal(needsOpsTarget(read, [read]), false)
    assert.equal(needsOpsTarget(read, [read, 'gm.me', 'player.rename']), false)
    assert.equal(needsOpsTarget(read, [read, write]), true)
    assert.equal(needsOpsTarget(write, [write]), true)
  }
  assert.equal(needsOpsTarget('player.bag.clear', ['player.bag.clear']), true)
  assert.equal(needsOpsTarget('player.bag.move', ['player.bag.move']), true)
  assert.equal(needsOpsTarget('unknown', []), true)
})

test('未决、冲突和非预期服务异常保留原单，首次明确拒绝才释放', () => {
  for (const code of [40082, 40083, 40084, 40090, -1]) {
    assert.throws(() => response({ _http: 409, code, message: fakeCode }),
      e => retainOrder(e, false) && !e.message.includes(fakeCode))
  }
  for (const code of [40030, 40032, 40080, 40081, 40088]) {
    assert.throws(() => response({ _http: 409, code }), e => !retainOrder(e, false) && retainOrder(e, true))
  }
  assert.throws(() => response({ code: 0, _http: 503 }), OpsError)
  assert.equal(response({ code: 0, _http: 200 }).code, 0)
})

test('背包仅限单种，槽号从零起，拒绝相同槽位', () => {
  const form = { ...params, mode: 'move-slot', fromSlot: '0', toSlot: '4' }
  assert.deepEqual(bagParams(form), { ...params, fromSlot: 0, toSlot: 4 })
  assert.deepEqual(bagParams({ ...form, mode: 'clear' }), params)
  for (const change of [{ bagType: 0 }, { fromSlot: '' }, { toSlot: 0 }, { toSlot: '-1' }]) {
    assert.throws(() => bagParams({ ...form, ...change }), OpsError)
  }
})

test('预览绑定操作者、目标、角色和参数，异常短语和失效时间拒绝', () => {
  for (const change of [{ playerId: '1' }, { operatorId: '2' }, { targetId: '3' }, { bagType: 3 },
    { previewId: 'x' }, { confirmPhrase: '确认移动' }, { expiresAt: 100 }, { summary: null }]) {
    assert.throws(() => bagPreview({ ...preview, ...change }, params, ctx, 100), OpsError)
  }
})

test('清包名字与短语逐字一致，空背包也可成功，过期不放行', () => {
  const p = bagPreview(preview, params, ctx, 100)
  assert.throws(() => bagConfirmation(p, '小猫 ', '确认清空', 100))
  assert.throws(() => bagConfirmation(p, '小猫', ' 确认清空', 100))
  assert.throws(() => bagConfirmation(p, '小猫', '确认清空', 200))
  const body = bagConfirmation(p, '小猫', '确认清空', 199)
  assert.deepEqual(body, { ...params, previewId: p.previewId, confirmName: '小猫', confirmText: '确认清空' })
  assert.match(bagReceipt({ ...body, removedSlots: 0, removedItemCount: 0 }, { body }), /清空 0/)
})

test('改槽不发送角色名，拒绝错位回执，只接受移动、合并、交换', () => {
  const args = { ...params, fromSlot: 0, toSlot: 1 }
  const p = bagPreview({ ...preview, ...args, confirmPhrase: '确认移动' }, args, ctx, 100)
  const body = bagConfirmation(p, '', '确认移动', 100)
  assert.ok(!Object.hasOwn(body, 'confirmName'))
  for (const action of ['move', 'merge', 'swap']) assert.match(bagReceipt({ ...body, action }, { body }), /槽 0/)
  assert.throws(() => bagReceipt({ ...body, action: 'swap', toSlot: 5 }, { body }))
  assert.throws(() => bagReceipt({ ...body, action: 'delete' }, { body }))
})

test('时间窗按秒比较，允许单边或不限，拒绝同一秒和倒置区间', () => {
  assert.deepEqual(timeRange(null, null), { startsAt: 0, endsAt: 0 })
  assert.deepEqual(timeRange(5100, null), { startsAt: 5, endsAt: 0 })
  assert.deepEqual(timeRange(null, 6000), { startsAt: 0, endsAt: 6 })
  assert.throws(() => timeRange(5000, 5999))
  assert.throws(() => timeRange(5000, 4000))
})

test('礼包单批上限及每码次数，道具合并后检查种数和溢出', () => {
  assert.equal(giftBatch(batch).count, 10000)
  const items = [...batch.items, { itemId: '55', count: 2 }]
  assert.deepEqual(giftBatch({ ...batch, items }).items, [{ itemId: 55, count: 3 }])
  const tooMany = Array.from({ length: 11 }, (_, i) => ({ itemId: i + 1, count: 1 }))
  for (const change of [{ count: 10001 }, { count: 0 }, { name: ' ' }, { maxRedemptions: 0 },
    { items: [] }, { items: tooMany }, { items: [{ itemId: 3, count: -1 }] },
    { items: [...items, { itemId: 55, count: 2147483647 }] }]) {
    assert.throws(() => giftBatch({ ...batch, ...change }))
  }
})

test('列表和创建反馈仅保留掩码，恶意明码和额外字段不出现在展示数据', () => {
  const row = { codeId: playerId, code: fakeCode, codeMasked: 'GC-****AAA', redeemedCount: 1, maxRedemptions: 3, status: 'active' }
  const result = giftPage({ ...page, list: [row, { ...row, codeMasked: fakeCode, status: fakeCode }] }, 1, '1')
  assert.equal(result.list[0].codeMasked, row.codeMasked)
  assert.equal(result.list[0].remaining, 2)
  assert.equal(result.list[1].codeMasked, '****')
  assert.ok(result.hasNext && !JSON.stringify(result).includes(fakeCode))
  const data = { batchId: playerId, count: 2, codes: [row] }
  assert.ok(!giftReceipt(data, { path: giftRoot, body: { count: 2 } }).includes(fakeCode))
  assert.throws(() => giftPage({ ...page, list: [row], batchId: '2' }, 1, '1'))
  assert.throws(() => giftReceipt({ ...data, status: 'disabled' }, { path: giftRoot + '/2/disable' }))
})

test('批次列表接受协议 id 和十进制时间字段，编号冲突时拒绝', () => {
  const row = { id: playerId, name: '开服', count: 20, status: 'active', startsAt: '0', endsAt: '2000000000' }
  const result = giftPage({ ...page, total: '1', list: [row] }, 1)
  assert.equal(result.list[0].batchId, playerId)
  assert.equal(result.list[0].endsAt, 2000000000)
  assert.throws(() => giftPage({ ...page, list: [{ ...row, batchId: '2' }] }, 1))
  assert.throws(() => giftPage({ ...page, list: [{ ...row, id: Number(playerId) }] }, 1))
})

test('明码导出固定批次，仅输出白名单字段，拒绝非法字符和错误编号', () => {
  const data = { batchId: playerId, codes: [{ codeId: '1', code: fakeCode, status: 'active', extra: 'secret' }] }
  const file = giftFile(data, playerId)
  assert.ok(file.includes(fakeCode) && !file.includes('secret'))
  assert.throws(() => giftFile(data, '2'))
  assert.throws(() => giftFile({ ...data, codes: [{ codeId: '1', code: 'GC-' + 'I'.repeat(16) }] }, playerId))
})

test('开关键拒绝路径穿越，单项读取核对键，配置开启不等于生效', () => {
  for (const key of ['', '.', '..', '/a', 'a/b', '%2f', 'a?b']) assert.throws(() => switchKey(key))
  assert.equal(switchRow(sw, sw.key).effective, false)
  assert.throws(() => switchRow(sw, 'summer'))
  assert.throws(() => switchRow({ ...sw, version: Number.MAX_SAFE_INTEGER + 1 }))
})

test('开关新建预期版本 0，变更需要原因，核对提交的版本和结果', () => {
  assert.equal(switchBody({ ...sw, version: '0' }).expectedVersion, 0)
  assert.throws(() => switchBody({ ...sw, reason: ' ' }))
  assert.throws(() => switchBody({ ...sw, reason: '字'.repeat(257) }))
  const sent = { path: switchRoot + '/spring', body: { ...switchBody(sw), requestId: 'gm:test' } }
  const updated = { ...sw, version: 3, requestId: 'gm:test' }
  assert.match(switchReceipt(updated, sent), /版本 3/)
  assert.throws(() => switchReceipt({ ...updated, version: 4 }, sent))
  assert.throws(() => switchReceipt({ ...updated, key: 'summer' }, sent))
})
