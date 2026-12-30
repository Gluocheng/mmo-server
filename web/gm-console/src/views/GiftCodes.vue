<template>
  <n-card title="礼包码" class="gifts">
    <n-alert v-if="!manage && !exportable" type="warning">当前账号没有批次管理或导出权限。</n-alert>
    <n-space v-else vertical :size="16">
      <n-alert v-if="error" type="error">{{ error }}</n-alert>
      <n-alert v-if="success" type="success">{{ success }}</n-alert>
      <n-card v-if="order && manage" :title="order.title" size="small">
        <n-space vertical>
          <n-alert type="warning">{{ order.pending ? '请核对原单，不要重新创建或停用。' : '请核对以下内容，确认后立即生效。' }}</n-alert>
          <template v-if="order.body.items">
            <b>{{ order.body.name }} · {{ order.body.count }} 个码 · 每码可兑 {{ order.body.maxRedemptions }} 次</b>
            <div>{{ period(order.body) }}</div>
            <div v-if="form.purpose">创建原因（仅本次核对）{{ form.purpose }}</div>
            <n-space><n-tag v-for="it in order.body.items" :key="it.itemId">道具 {{ it.itemId }} × {{ it.count }}</n-tag></n-space>
          </template>
          <div v-if="order.body.reason">停用原因 {{ order.body.reason }}</div>
          <div>操作人 {{ order.ctx.userId }} · 路由 {{ order.ctx.route }} · 目标库 {{ order.ctx.targetId }}</div>
          <div>操作号 {{ order.body.requestId }}</div>
          <n-space>
            <n-button type="error" :loading="busy" @click="send">{{ order.pending ? '原单重试' : '确认' + (order.body.items ? '创建' : '停用') }}</n-button>
            <n-button v-if="!order.pending" :disabled="busy" @click="cancel">返回修改</n-button>
          </n-space>
        </n-space>
      </n-card>
      <template v-else>
        <n-radio-group v-model:value="tab" :disabled="busy" @update:value="clearAction">
          <n-space>
            <n-radio v-if="manage" value="list">批次管理</n-radio>
            <n-radio v-if="manage" value="create">新建批次</n-radio>
            <n-radio v-if="exportable" value="export">导出完整码</n-radio>
          </n-space>
        </n-radio-group>

        <template v-if="manage && tab === 'create'">
          <n-alert type="info">同种道具自动合并，最多 10 种。奖励由玩家兑换后通过系统邮件发放。</n-alert>
          <n-form :disabled="busy" :show-feedback="false" class="fields">
            <n-form-item label="批次名称"><n-input v-model:value="form.name" placeholder="1 至 64 字" /></n-form-item>
            <n-form-item label="生成数量"><n-input v-model:value="form.count" placeholder="1 至 10000" /></n-form-item>
            <n-form-item label="每码可兑次数"><n-input v-model:value="form.maxRedemptions" placeholder="正整数" /></n-form-item>
            <n-form-item label="创建原因（仅本次核对）"><n-input v-model:value="form.purpose" placeholder="1 至 256 字" /></n-form-item>
            <n-form-item label="开始时间（本地）"><n-date-picker v-model:value="form.start" type="datetime" clearable placeholder="不限" /></n-form-item>
            <n-form-item label="结束时间（本地）"><n-date-picker v-model:value="form.end" type="datetime" clearable placeholder="不限" /></n-form-item>
          </n-form>
          <div v-for="(item, i) in form.items" :key="i" class="reward">
            <n-input v-model:value="item.itemId" :disabled="busy" placeholder="道具 ID" />
            <n-input v-model:value="item.count" :disabled="busy" placeholder="数量" />
            <n-button :disabled="busy || form.items.length === 1" @click="form.items.splice(i, 1)">移除</n-button>
          </div>
          <n-space>
            <n-button :disabled="busy || form.items.length >= 10" @click="form.items.push(emptyItem())">添加道具</n-button>
            <n-button :loading="busy" type="primary" @click="prepareCreate">核对批次</n-button>
          </n-space>
        </template>

        <template v-if="manage && tab === 'list'">
          <n-space>
            <n-button :loading="busy" @click="query(1)">查询批次</n-button>
            <n-input v-model:value="batch" :disabled="busy" placeholder="批次 ID" />
            <n-button type="primary" :loading="busy" @click="query(1, batch.trim(), true)">查看脱敏礼包码</n-button>
          </n-space>
          <n-alert v-if="disabling" type="warning" :title="'停用批次 ' + disabling.batchId">
            <n-space vertical>
              <span>停用「{{ disabling.name }}」后，本批次所有未用完的码将停止兑换。</span>
              <n-input v-model:value="reason" :disabled="busy" placeholder="请输入停用原因，1 至 256 字" />
              <n-space>
                <n-button type="error" :loading="busy" @click="prepareDisable">核对停用</n-button>
                <n-button :disabled="busy" @click="clearAction">取消</n-button>
              </n-space>
            </n-space>
          </n-alert>
          <template v-if="page">
            <b>{{ page.batchId ? '批次 ' + page.batchId + ' 的脱敏礼包码' : '批次列表' }} · 共 {{ page.total }} 条</b>
            <n-empty v-if="!page.list.length" description="没有匹配的记录" />
            <div v-for="row in page.list" :key="row.batchId || row.codeId" class="row">
              <div v-if="page.batchId">
                <b>{{ row.codeMasked }}</b> · {{ status(row.status) }} · 剩余 {{ row.remaining }} / {{ row.max }} 次
                <div class="meta">码 ID {{ row.codeId }} · 已兑换 {{ row.redeemed }} 次</div>
              </div>
              <template v-else>
                <div>
                  <b>{{ row.name }}</b> · {{ status(row.status) }} · {{ row.count }} 个码
                  <div class="meta">批次 {{ row.batchId }} · {{ period(row) }}</div>
                </div>
                <n-space>
                  <n-button size="small" :disabled="busy" @click="query(1, row.batchId, true, page.ctx)">查码</n-button>
                  <n-button v-if="exportable" size="small" :disabled="busy" @click="chooseExport(row.batchId)">导出</n-button>
                  <n-button type="error" size="small" :disabled="busy || row.status !== 'active'" @click="selectDisable(row)">停用</n-button>
                </n-space>
              </template>
            </div>
            <n-space align="center">
              <n-button :disabled="busy || page.page <= 1" @click="turn(-1)">上一页</n-button>
              第 {{ page.page }} 页
              <n-button :disabled="busy || !page.hasNext" @click="turn(1)">下一页</n-button>
            </n-space>
          </template>
        </template>

        <template v-if="tab === 'export' && exportable">
          <n-alert type="warning">下载文件含完整礼包码，请妥善保管。页面不会展示或保存明码。</n-alert>
          <n-input v-model:value="batch" :disabled="busy || !!ticket" placeholder="输入要导出的批次 ID" />
          <n-button v-if="!ticket" :loading="busy" @click="prepareExport">核对导出目标</n-button>
          <template v-else>
            <div>批次 {{ ticket.batchId }} · 操作人 {{ ticket.username }}（{{ ticket.userId }}）</div>
            <div v-if="ticket.ctx">目标库 {{ ticket.ctx.targetId }}</div>
            <n-space>
              <n-button type="error" :loading="busy" @click="download">确认下载明码 JSON</n-button>
              <n-button :disabled="busy" @click="clearAction">取消</n-button>
            </n-space>
          </template>
        </template>
      </template>
    </n-space>
  </n-card>
</template>

<script setup>
import { computed, ref, shallowRef, watch } from 'vue'
import { useRoute } from 'vue-router'
import { createDiscreteApi } from 'naive-ui'
import { currentUser, fetchMe } from '../auth.js'
import { formatUnix } from '../api.js'
import { sameIdentity } from '../ops/access.js'
import { getOpsContext } from '../ops/client.js'
import { giftBatch, giftFile, giftPage, giftReceipt, giftRoot, pageSize } from '../ops/gift.js'
import { check, id, required, sameTarget } from '../ops/bagGiftSwitch.js'
import { readOps, useBoundOps } from '../ops/bagGiftSwitchFlow.js'

const MANAGE = 'giftcode.manage'
const EXPORT = 'giftcode.export'
const manage = computed(() => currentUser()?.permissions?.includes(MANAGE))
const exportable = computed(() => currentUser()?.permissions?.includes(EXPORT))
const tab = ref(manage.value ? 'list' : 'export')
const form = ref(emptyForm())
const batch = ref('')
const reason = ref('')
const page = shallowRef(null)
const disabling = shallowRef(null)
const ticket = shallowRef(null)
const route = useRoute()

// 必须先于 useBoundOps 的同步清理识别在途导出。退出、换人和暂时无法核实身份时不提示。
watch(currentUser, (next, prev) => {
  if (tab.value !== 'export' || (!ticket.value && !busy.value) || !sameIdentity(prev, next)) return
  if (prev.permissions.some(p => !next.permissions.includes(p))) showExportCancellation()
}, { flush: 'sync' })
const { busy, order, error, success, run, stage, cancel, submit } = useBoundOps('gift', reset)

// 撤权会卸载整页和原消息容器。独立提示只保留固定文案，身份或路由再次变化时立即销毁。
function showExportCancellation() {
  const { message, unmount } = createDiscreteApi(['message'])
  const close = () => {
    stop()
    unmount()
  }
  const stop = watch([currentUser, () => route.fullPath], close, { flush: 'sync' })
  message.warning('账号或权限已变化，已取消下载', { duration: 5000, onAfterLeave: close })
}

// 数量默认 1，配表编号必须手动填写，不依赖额外的读取配置权限。
function emptyItem() {
  return { itemId: '', count: '1' }
}

// 批次和单码默认均为一次，起止留空表示不限制。
function emptyForm() {
  return { name: '', purpose: '', count: '1', maxRedemptions: '1', start: null, end: null, items: [emptyItem()] }
}

// 切换操作后不保留之前的停用或导出授权。
function clearAction() {
  ticket.value = disabling.value = null
  reason.value = error.value = success.value = ''
}

// 账号或目标变化后也要清空批次、查询条件和道具草稿。
function reset() {
  clearAction()
  form.value = emptyForm()
  page.value = null
  batch.value = ''
  tab.value = manage.value ? 'list' : 'export'
}

// 将服务端时段按本地时区展示。
function period(row) {
  return (formatUnix(row.startsAt) || '不限开始') + ' 至 ' + (formatUnix(row.endsAt) || '不限结束')
}

// 未知批次状态禁止停用。
function status(value) {
  return value === 'active' ? '可用' : value === 'disabled' ? '已停用' : value || '未知'
}

// 按批次查码时必须显式提供 ID，空输入不能退化成全批次查询。
function query(number, batchId = '', codes = false, expected = null) {
  return run(MANAGE, async (ctx, live, signal) => {
    clearAction()
    page.value = null
    const params = new URLSearchParams({ page: number, pageSize })
    if (codes) params.set('batchId', id(batchId, '批次 ID'))
    const path = codes ? '/gm/giftcode/codes' : giftRoot
    const data = await readOps(path + '?' + params, signal)
    if (!live()) return
    page.value = { ...giftPage(data, number, batchId), ctx }
    batch.value = batchId
  }, expected)
}

// 翻页沿用实际查到的批次和目标，不读取已编辑的搜索框。
function turn(delta) {
  const p = page.value
  return query(p.page + delta, p.batchId, !!p.batchId, p.ctx)
}

// 批次创建协议没有原因字段，原因只在本次页面复核，不擅自向接口增加参数。
function prepareCreate() {
  return run(MANAGE, ctx => {
    const body = giftBatch(form.value)
    required(form.value.purpose, '创建原因')
    stage(MANAGE, giftRoot, ctx, body, '核对新批次')
  })
}

// 仅可选择当前列表中仍为 active 的批次。
function selectDisable(row) {
  if (!manage.value || busy.value || row.status !== 'active' || !page.value?.list.includes(row)) return
  clearAction()
  disabling.value = row
}

// 停用时复核列表原目标，原因与操作号一起绑定。
function prepareDisable() {
  const row = disabling.value
  if (!row) return
  return run(MANAGE, ctx => {
    const path = giftRoot + '/' + id(row.batchId) + '/disable'
    stage(MANAGE, path, ctx, { reason: required(reason.value) }, '停用批次 ' + row.batchId + ' · ' + row.name)
  }, page.value.ctx)
}

// 成功后清除可能过时的列表，留下可再次查询的批次号。
function send() {
  return submit((data, sent) => {
    const message = giftReceipt(data, sent)
    reset()
    batch.value = data.batchId
    return message + ' · 操作号 ' + sent.body.requestId
  })
}

// 从批次列表进入导出时固定原库，只有导出权限也可单独输入批次号。
function chooseExport(batchId) {
  if (!exportable.value || busy.value) return
  clearAction()
  tab.value = 'export'
  batch.value = batchId
  return prepareExport()
}

// 仅导出权限也可用具名账号和批次确认。此时没有玩家库目标，不构造替代目标。
function prepareExport() {
  const batchId = batch.value.trim()
  const expected = page.value?.list.some(row => row.batchId === batchId) ? page.value.ctx : null
  return run(EXPORT, ctx => {
    const { userId, username } = currentUser()
    ticket.value = { batchId: id(batchId, '批次 ID'), userId, username, ctx }
  }, expected)
}

// 下载前后核对确认时的账号、权限和批次。独立导出不请求写入上下文。
async function verifyExport(original, signal) {
  const user = currentUser()
  check(original.batchId === batch.value.trim() && user?.userId === original.userId &&
    user.username === original.username && user.permissions.includes(EXPORT), '账号、权限或批次已变化，请重新核对')
  // 使用统一的身份复核入口。故障时立即撤下导出确认，不能让其他区域沿用旧权限。
  const actual = await fetchMe(user)
  check(!signal.aborted && actual === user, '账号或权限已变化，已取消下载')
}

// 从管理列表发起的导出还需核对原库。明码仅在本次调用内组成文件，立即释放临时 URL。
function download() {
  const original = ticket.value
  if (!original) return
  return run(EXPORT, async (ctx, live, signal) => {
    ticket.value = null
    await verifyExport(original, signal)
    if (!live()) return
    const data = await readOps(giftRoot + '/' + original.batchId + '/export', signal)
    if (!live()) return
    if (original.ctx) check(sameTarget(ctx, await getOpsContext(signal)), '目标发生变化，已取消下载')
    if (!live()) return
    await verifyExport(original, signal)
    if (!live()) return
    const file = new Blob([giftFile(data, original.batchId)], { type: 'application/json' })
    const link = document.createElement('a')
    link.href = URL.createObjectURL(file)
    try {
      link.download = 'giftcodes-' + original.batchId + '.json'
      link.click()
      success.value = '已发起批次 ' + original.batchId + ' 的下载，请检查下载目录'
    } finally {
      URL.revokeObjectURL(link.href)
    }
  }, original.ctx)
}
</script>

<style scoped>
.gifts { overflow-wrap: anywhere; }
.fields { display: grid; gap: 12px; grid-template-columns: repeat(auto-fit, minmax(min(100%, 215px), 1fr)); }
.reward, .row { display: flex; flex-wrap: wrap; align-items: center; gap: 10px; }
.reward > :deep(.n-input) { flex: 1 1 124px; }
.row { justify-content: space-between; border-bottom: 1px solid #e5e7eb; padding-bottom: 12px; }
.meta { font-size: 13px; color: #596678; margin-top: 4px; }
</style>
