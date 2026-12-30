<template>
  <n-card title="活动开关" class="switches">
    <n-alert v-if="!canRead && !canWrite" type="warning">当前账号没有活动开关权限。</n-alert>
    <n-space v-else vertical :size="16">
      <n-alert type="info">只支持已登记的开关键。有效状态按游戏时间计算，截止时间不包含在有效期内。保存只更新数据库。</n-alert>
      <n-alert v-if="error" type="error">{{ error }}</n-alert>
      <n-alert v-if="success" type="success">{{ success }}</n-alert>
      <n-card v-if="canWrite && order" size="small" :title="order.title">
        <n-space vertical>
          <b>{{ order.body.enabled ? '开启' : '关闭' }} · {{ period(order.body) }}</b>
          <div>预期版本 {{ order.body.expectedVersion }} → {{ order.body.expectedVersion + 1 }}</div>
          <div>原因 {{ order.body.reason }}</div>
          <div>操作人 {{ order.ctx.userId }} · {{ order.ctx.route }} · 目标库 {{ order.ctx.targetId }}</div>
          <div>操作号 {{ order.body.requestId }}</div>
          <n-space>
            <n-button type="error" :loading="busy" @click="send">{{ order.pending ? '原单重试' : '确认保存' }}</n-button>
            <n-button v-if="!order.pending" :disabled="busy" @click="cancel">返回修改</n-button>
          </n-space>
        </n-space>
      </n-card>
      <template v-else>
        <n-space>
          <n-input v-model:value="keyText" placeholder="已登记的开关键" :disabled="busy" @keyup.enter="canRead && readOne()" />
          <n-button v-if="canRead" type="primary" :loading="busy" @click="readOne()">读取单项</n-button>
          <n-button v-if="canRead" :loading="busy" @click="readList">查询全部</n-button>
          <n-button v-if="canWrite" :disabled="busy" @click="newSwitch">{{ canRead ? '新建' : '填写开关' }}</n-button>
        </n-space>
        <n-card v-if="selected && canRead" :title="selected.key" size="small">
          <n-space vertical>
            <n-space>
              <n-tag>版本 {{ selected.version }}</n-tag>
              <n-tag>{{ selected.enabled ? '配置开启' : '配置关闭' }}</n-tag>
              <n-tag :type="selected.effective ? 'success' : 'default'">{{ selected.effective ? '当前有效' : '当前未生效' }}</n-tag>
            </n-space>
            <div>{{ period(selected) }}</div>
            <div>上次修改 {{ selected.updatedBy || '—' }} · {{ formatUnix(selected.updatedAt) || '—' }}</div>
            <div>上次原因 {{ selected.reason || '—' }}</div>
          </n-space>
        </n-card>
        <n-card v-if="canWrite && editor" :title="'编辑 ' + editor.key" size="small">
          <n-space vertical>
            <n-form :disabled="busy" :show-feedback="false" class="fields">
              <n-form-item v-if="!canRead" label="预期版本（新建填 0）">
                <n-input v-model:value="editor.version" placeholder="输入已核实的版本" />
              </n-form-item>
              <n-form-item v-else label="写入条件">
                {{ editor.version === 0 ? '仅新建，已存在时拒绝' : '仅更新版本 ' + editor.version }}
              </n-form-item>
              <n-form-item label="配置状态">
                <n-switch v-model:value="editor.enabled">
                  <template #checked>开启</template><template #unchecked>关闭</template>
                </n-switch>
              </n-form-item>
              <n-form-item label="开始时间（本地）"><n-date-picker v-model:value="editor.start" type="datetime" placeholder="不限" clearable /></n-form-item>
              <n-form-item label="结束时间（本地）"><n-date-picker v-model:value="editor.end" type="datetime" placeholder="不限" clearable /></n-form-item>
            </n-form>
            <n-input v-model:value="editor.reason" :disabled="busy" type="textarea" :rows="2" placeholder="本次变更原因，1 至 256 字" />
            <n-button type="primary" :loading="busy" @click="review">核对变更</n-button>
          </n-space>
        </n-card>
        <template v-if="canRead && rows">
          <b>已查询 {{ rows.length }} 个开关</b>
          <n-empty v-if="!rows.length" description="暂无活动开关" />
          <div v-for="row in rows" :key="row.key" class="row">
            <div>
              <b>{{ row.key }}</b> · 版本 {{ row.version }} · {{ row.enabled ? '配置开启' : '配置关闭' }}
              <div>{{ period(row) }}</div>
            </div>
            <n-space align="center">
              <n-tag :type="row.effective ? 'success' : 'default'">{{ row.effective ? '当前有效' : '当前未生效' }}</n-tag>
              <n-button size="small" :disabled="busy" @click="readOne(row.key, listCtx)">查看详情</n-button>
            </n-space>
          </div>
        </template>
      </template>
    </n-space>
  </n-card>
</template>

<script setup>
import { computed, ref, shallowRef, watch } from 'vue'
import { currentUser } from '../auth.js'
import { formatUnix } from '../api.js'
import { check } from '../ops/bagGiftSwitch.js'
import { readOps, useBoundOps } from '../ops/bagGiftSwitchFlow.js'
import { switchBody, switchKey, switchReceipt, switchRoot, switchRow } from '../ops/switch.js'

const READ = 'ops.switch.read'
const WRITE = 'ops.switch.write'
const canRead = computed(() => currentUser()?.permissions?.includes(READ))
const canWrite = computed(() => currentUser()?.permissions?.includes(WRITE))
const keyText = ref('')
const rows = shallowRef(null)
const listCtx = shallowRef(null)
const selected = shallowRef(null)
const editor = ref(null)
const { busy, order, error, success, run, stage, cancel, submit } = useBoundOps('switch', reset)

// 更改查询键时，旧键的版本、时间窗和原因不得带入下一次操作。
function clearItem() {
  selected.value = editor.value = null
}
watch(keyText, clearItem, { flush: 'sync' })

// 切换身份或目标库后清空所有权威读取结果。
function reset() {
  clearItem()
  rows.value = listCtx.value = null
  keyText.value = ''
}

// 只格式化本地时间，不用控制台时钟自行推断 effective。
function period(row) {
  return (formatUnix(row.startsAt) || '不限开始') + ' 至 ' + (formatUnix(row.endsAt) || '不限结束')
}

// 列表用于浏览，更新前再读取单项最新版本。
function readList() {
  return run(READ, async (ctx, live, signal) => {
    clearItem()
    rows.value = null
    const data = await readOps(switchRoot, signal)
    if (!live()) return
    check(Array.isArray(data.list))
    rows.value = data.list.map(row => switchRow(row))
    listCtx.value = ctx
  })
}

// 基于单项权威结果编辑。新建始终从关闭、版本 0 开始，不复用上一次修改原因。
function edit(key, ctx, row) {
  editor.value = { key, ctx, version: row?.version ?? 0, enabled: row?.enabled ?? false,
    start: row?.startsAt ? row.startsAt * 1000 : null, end: row?.endsAt ? row.endsAt * 1000 : null, reason: '' }
}

// 新建也先绑定目标库，只具备写权限的账号可手填已核实的版本。
function newSwitch() {
  return run(WRITE, ctx => {
    clearItem()
    edit(switchKey(keyText.value), ctx)
  })
}

// 单项返回必须与所查键一致，冲突后的读取不会自动重发写入。
function readOne(input = keyText.value, expected = null) {
  return run(READ, async (ctx, live, signal) => {
    clearItem()
    const key = switchKey(input)
    keyText.value = key
    const data = await readOps(switchRoot + '/' + encodeURIComponent(key), signal)
    if (!live() || keyText.value !== key) return
    const row = switchRow(data, key)
    selected.value = row
    // 独立只读账号没有玩家库目标，查询结果不能直接成为写入草稿。
    if (canWrite.value && ctx) edit(key, ctx, row)
  }, expected)
}

// 确认单绑定原始读到的目标和版本，操作号只生成一次。
function review() {
  const draft = editor.value
  if (!draft) return
  return run(WRITE, ctx => {
    check(draft.ctx && draft === editor.value && draft.key === switchKey(keyText.value), '开关键或目标已改变，请重新读取')
    const body = switchBody(draft)
    const title = (body.expectedVersion ? '更新开关 ' : '新建开关 ') + draft.key
    stage(WRITE, switchRoot + '/' + encodeURIComponent(draft.key), ctx, body, title)
  }, draft.ctx)
}

// 版本冲突立即丢弃旧版本。具备读权限时重新读取，须由用户重新填写原因并确认。
async function send() {
  let conflict
  await submit((data, sent) => {
    const message = switchReceipt(data, sent)
    reset()
    keyText.value = data.key
    return message + ' · 操作号 ' + sent.body.requestId
  }, (code, sent) => {
    if (code === 40088) {
      conflict = sent.ctx
      clearItem()
      rows.value = null
    }
  })
  if (conflict && canRead.value) {
    await readOne(keyText.value, conflict)
    if (selected.value) error.value = '版本冲突，已重新读取。请按最新内容修改后再次确认。'
  }
}
</script>

<style scoped>
.switches { overflow-wrap: anywhere; }
.fields { display: grid; gap: 12px; grid-template-columns: repeat(auto-fit, minmax(min(100%, 215px), 1fr)); }
.row { display: flex; flex-wrap: wrap; justify-content: space-between; gap: 12px; padding-bottom: 12px; border-bottom: 1px solid #e5e7eb; }
</style>
