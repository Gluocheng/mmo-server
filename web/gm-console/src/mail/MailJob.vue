<template>
  <n-space vertical size="large">
    <n-space align="center">
      <n-input v-model:value="id" clearable placeholder="任务 ID" @keyup.enter="load()" />
      <n-button type="primary" :loading="busy" @click="load()">查询</n-button>
      <n-button v-if="job" :disabled="busy" @click="load()">刷新</n-button>
      <n-text v-if="shouldPoll(job)" depth="3">每 5 秒刷新一次</n-text>
    </n-space>
    <n-alert v-if="error" type="error">{{ error }}</n-alert>
    <template v-if="job">
      <n-space align="center">
        <n-tag :type="statusType">{{ jobLabels[job.status] }}</n-tag>
        <strong>{{ job.total === '0' ? '无目标' : job.success + ' / ' + job.total }}</strong>
        剩余 {{ job.remaining }} · 失败批次人数 {{ job.failed }}
      </n-space>
      <n-descriptions :column="2" label-placement="top" bordered size="small">
        <n-descriptions-item label="任务 ID">{{ job.jobId }}</n-descriptions-item>
        <n-descriptions-item label="邮件 ID">{{ job.mailId }}</n-descriptions-item>
        <n-descriptions-item label="累计重试 / 连续失败">{{ job.retries }} / {{ job.consecutiveFailures }}</n-descriptions-item>
        <n-descriptions-item label="暂停版本">{{ job.pauseVersion }}</n-descriptions-item>
        <n-descriptions-item label="创建时间">{{ timestamp(job.createdAt) }}</n-descriptions-item>
        <n-descriptions-item label="更新时间">{{ timestamp(job.updatedAt) }}</n-descriptions-item>
        <n-descriptions-item label="最近错误" :span="2">{{ job.lastError || '—' }}</n-descriptions-item>
      </n-descriptions>
      <n-text v-if="job.status === 'completed'">完成表示收件记录已写入，领取情况请查领取记录。</n-text>
      <n-alert v-if="job.status === 'expired'" type="warning">任务已过期，剩余目标停止投递，不可恢复。</n-alert>
      <template v-if="job.status === 'paused'">
        <n-alert type="warning">任务已暂停。请核对最近错误、待投人数和暂停版本，排障后由获授权的账号恢复原任务。</n-alert>
        <template v-if="canMail(context, 'resume')">
          <n-input v-model:value="reason" type="textarea" placeholder="修复原因（必填，最多 256 字）" />
          <n-button type="warning" :disabled="locked || busy" @click="preview">核查恢复</n-button>
        </template>
      </template>
    </template>
  </n-space>
</template>

<script setup>
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { canMail, jobLabels, requiredText, shouldPoll, timestamp } from './model.js'
import { fetchJob } from './service.js'

const props = defineProps({ context: Object, active: Boolean, locked: Boolean })
const emit = defineEmits(['preview'])
const id = ref('')
const job = ref(null)
const error = ref('')
const reason = ref('')
const busy = ref(false)
const visible = ref(!document.hidden)
const statusType = computed(() => ({
  completed: 'success', expired: 'error', paused: 'warning', retrying: 'warning',
})[job.value?.status] || 'info')
let seq = 0
let timer

// 串行拉取，响应结束后再安排下一轮，失败及非活动状态不再请求。
function schedule() {
  clearTimeout(timer)
  if (props.active && visible.value && !busy.value && shouldPoll(job.value)) {
    timer = setTimeout(() => {
      if (props.active && !document.hidden) load()
    }, 5000)
  }
}

// 输入变更立即撤销旧轮询及恢复原因。
watch(id, () => {
  clearTimeout(timer)
  seq++
  job.value = null
  busy.value = false
  reason.value = error.value = ''
}, { flush: 'sync' })

// 同一任务只有最近一轮查询有效，失败时禁用恢复。
async function load() {
  if (busy.value) return
  id.value = id.value.trim()
  clearTimeout(timer)
  const n = ++seq
  busy.value = true
  error.value = ''
  try {
    const result = await fetchJob(id.value, props.context)
    if (seq !== n) return
    if (result.pauseVersion !== job.value?.pauseVersion || result.status !== 'paused') reason.value = ''
    job.value = result
  } catch (e) {
    if (seq !== n) return
    job.value = null
    error.value = e.message
  } finally {
    if (seq === n) {
      busy.value = false
      schedule()
    }
  }
}

// 从发信、历史或恢复回执进入时必须读取最新快照，即使任务编号未变。
function open(jobId) {
  id.value = jobId
  seq++
  busy.value = false
  job.value = null
  reason.value = ''
  load()
}

// 当前版本随预览冻结，提交前由写入流程重新核对。
function preview() {
  if (!canMail(props.context, 'resume') || props.locked || job.value?.status !== 'paused') return
  try {
    const { jobId, pauseVersion } = job.value
    const body = { jobId, pauseVersion, reason: requiredText(reason.value.trim(), 256, '修复原因') }
    error.value = ''
    emit('preview', { op: 'resume', body, job: job.value })
  } catch (e) {
    error.value = e.message
  }
}

// 切换后台或离开任务页时暂停自动请求。
function visibility() {
  visible.value = !document.hidden
}

defineExpose({ open })
watch([() => props.active, visible], schedule)
onMounted(() => document.addEventListener('visibilitychange', visibility))
onBeforeUnmount(() => {
  seq++
  clearTimeout(timer)
  document.removeEventListener('visibilitychange', visibility)
})
</script>
