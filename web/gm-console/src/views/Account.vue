<template>
  <n-card title="查账号">
    <n-space vertical>
      <template v-if="can('gm.account.read')">
        <n-radio-group v-model:value="mode" :disabled="reading || busy">
          <n-radio value="nickname">昵称</n-radio>
          <n-radio value="uid">UID</n-radio>
        </n-radio-group>
        <n-input v-model:value="condition" :disabled="reading || busy" :placeholder="mode" @keyup.enter="query" />
        <n-button type="primary" :loading="reading" :disabled="busy" @click="query">查询</n-button>
      </template>
      <n-input v-else v-model:value="condition" placeholder="目标账号 UID" />
      <n-input v-if="can('gm.account.ban') || can('gm.account.mute')" v-model:value="duration" placeholder="时长秒，空或 0 表示永久" />
      <n-space>
        <n-button v-for="op in actions" :key="op.key" :type="op.type" :disabled="!target || reading"
          :loading="busy" @click="update(op)">{{ op.title }}</n-button>
      </n-space>
      <n-alert v-if="ok" type="success">{{ ok }}</n-alert>
      <n-alert v-if="error" type="error">{{ error }}</n-alert>
      <n-descriptions v-if="last" bordered :column="2" size="small" label-placement="left">
        <n-descriptions-item label="UID">{{ last.uid }}</n-descriptions-item>
        <n-descriptions-item label="昵称">{{ last.nickname || '—' }}</n-descriptions-item>
        <n-descriptions-item label="创建时间">{{ formatUnix(last.createdAtUnix) || '—' }}</n-descriptions-item>
        <n-descriptions-item label="封号状态">
          <n-tag :type="last.banned ? 'error' : 'success'" size="small">
            {{ last.banned ? '已封禁' : '正常' }}
          </n-tag>
        </n-descriptions-item>
        <n-descriptions-item label="封号截止">{{ formatLimit(last.banned, last.bannedUntil) }}</n-descriptions-item>
        <n-descriptions-item label="封号原因">{{ last.banReason || '—' }}</n-descriptions-item>
        <n-descriptions-item label="禁言状态">
          <n-tag :type="last.muted ? 'warning' : 'success'" size="small">
            {{ last.muted ? '已禁言' : '正常' }}
          </n-tag>
        </n-descriptions-item>
        <n-descriptions-item label="禁言截止">{{ formatLimit(last.muted, last.mutedUntil) }}</n-descriptions-item>
        <n-descriptions-item label="禁言原因">{{ last.muteReason || '—' }}</n-descriptions-item>
      </n-descriptions>
    </n-space>
  </n-card>
</template>

<script setup>
import { computed, ref, watch } from 'vue'
import { apiGet, formatUnix } from '../api.js'
import { can } from '../auth.js'
import { useConfirmedWrite } from '../ops/confirmWrite.js'
import { exactId, intField } from '../ops/writeModel.js'

const { busy, error, ok, confirmWrite } = useConfirmedWrite()
const mode = ref('nickname')
const condition = ref('')
const duration = ref('')
const reading = ref(false)
const last = ref(null)
const target = computed(() => can('gm.account.read') ? last.value?.uid : condition.value.trim())
const actions = computed(() => [
  { key: 'ban', title: '封号', type: 'error', timed: true, effect: '将踢下在线连接并吊销令牌。' },
  { key: 'unban', title: '解封' },
  { key: 'mute', title: '禁言', type: 'warning', timed: true, effect: '目标玩家将不能发言。' },
  { key: 'unmute', title: '解禁' },
].filter(op => can('gm.account.' + op.key)))

// 查询条件变化后不能继续对上一次查询到的账号执行操作。
watch([mode, condition], () => { last.value = null }, { flush: 'sync' })

function formatLimit(active, until) {
  if (!active) return '—'
  return Number(until) > 0 ? formatUnix(until) : '永久'
}

// 校验查询结果的精确编号，防止对舍入后的目标发起写入。
async function query() {
  if (reading.value || busy.value || !can('gm.account.read')) return
  error.value = ok.value = ''
  last.value = null
  reading.value = true
  try {
    const value = condition.value.trim()
    if (!value) throw new Error('请填写查询条件')
    if (mode.value === 'uid') exactId(value)
    const data = await apiGet(`/gm/account?${mode.value}=${encodeURIComponent(value)}`)
    if (data._http !== 200 || data.code !== 0) throw new Error('账号查询失败，请核对条件或权限')
    if (exactId(data.uid) !== data.uid || (mode.value === 'uid' && data.uid !== value)) throw new Error('账号不匹配')
    last.value = data
  } catch (e) { error.value = e.message }
  finally { reading.value = false }
}

// 只写入已核对的 UID，解除操作无需时长。成功后使旧状态失效。
function update(op) {
  try {
    const body = { uid: exactId(target.value) }
    let detail = `账号 UID ${body.uid} ${last.value?.nickname || ''}`
    if (op.timed) {
      body.durationSeconds = intField(duration.value.trim() || '0', '时长', 0, Number.MAX_SAFE_INTEGER)
      detail += `\n${body.durationSeconds ? body.durationSeconds + ' 秒' : '永久'}。${op.effect}`
    }
    confirmWrite({
      title: op.title, permission: 'gm.account.' + op.key, path: '/gm/account/' + op.key, body, detail,
      success: () => { last.value = null },
    })
  } catch (e) { error.value = e.message }
}
</script>
