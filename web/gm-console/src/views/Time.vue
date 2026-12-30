<template>
  <n-card title="游戏时间">
    <p>偏置为绝对值秒数（≥0）。写入 Redis 后热更新 game 与 login。</p>
    <n-space vertical>
      <n-button v-if="can('gm.time.read')" :loading="reading" :disabled="busy" @click="load">刷新当前时间</n-button>
      <n-descriptions v-if="can('gm.time.read') && info" bordered :column="1" size="small">
        <n-descriptions-item label="偏置秒">{{ info.biasSeconds }}</n-descriptions-item>
        <n-descriptions-item label="游戏时刻">{{ formatUnix(info.unixNow) }}</n-descriptions-item>
        <n-descriptions-item label="真实时刻">{{ formatUnix(info.realUnixNow) }}</n-descriptions-item>
      </n-descriptions>
      <n-input v-if="can('gm.time.write')" v-model:value="addSeconds" :placeholder="can('gm.time.read') ? '快进秒数，如 3600' : '设置绝对偏置秒数'" />
      <n-space v-if="can('gm.time.write')">
        <n-button type="primary" :loading="busy" @click="fastForward" :disabled="reading || (can('gm.time.read') && !info)">{{ can('gm.time.read') ? '快进' : '设置偏置' }}</n-button>
        <n-button :loading="busy" @click="setBias(0)" :disabled="reading">偏置归零</n-button>
      </n-space>
      <n-alert v-if="error" type="error">{{ error }}</n-alert>
      <n-alert v-if="ok" type="success">{{ ok }}</n-alert>
    </n-space>
  </n-card>
</template>

<script setup>
import { ref, onMounted } from 'vue'
import { can } from '../auth.js'
import { useConfirmedWrite } from '../ops/confirmWrite.js'
import { apiGet, formatUnix } from '../api.js'
import { intField } from '../ops/writeModel.js'

const { busy, error, ok, confirmWrite } = useConfirmedWrite()
const info = ref(null)
const reading = ref(false)

// 查询和写入独立授权，只有写权限时不自动查询。
async function load() {
  if (!can('gm.time.read') || reading.value || busy.value) return
  reading.value = true
  error.value = ok.value = ''
  info.value = null
  try {
    const data = await apiGet('/gm/time')
    if (data._http !== 200 || data.code !== 0) throw new Error()
    info.value = data
  } catch { error.value = '当前状态读取失败，请刷新重试' }
  finally { reading.value = false }
}
onMounted(load)

const addSeconds = ref('3600')

// 无读取权限时明确设置绝对值，禁止把未知的当前偏置当成零。
function fastForward() {
  try {
    const delta = intField(addSeconds.value, '秒数', 1, Number.MAX_SAFE_INTEGER)
    const base = can('gm.time.read') ? Number(info.value?.biasSeconds) : 0
    if (!Number.isSafeInteger(base) || !Number.isSafeInteger(base + delta)) throw new Error('偏置无效，请刷新重试')
    setBias(base + delta)
  } catch (e) { error.value = e.message }
}

// 目标偏置在确认前确定，重置和快进共用同一写入入口。
function setBias(sec) {
  confirmWrite({
    title: sec ? '调整时间' : '归零', detail: `将登录服和游戏服时间偏置设为 ${sec} 秒。`,
    permission: 'gm.time.write', path: '/gm/time', body: { biasSeconds: sec },
    success: data => {
      info.value = data
      ok.value = '偏置已保存' + (data.gameUpdated && data.loginUpdated ? '，节点已更新' : '，请核对节点同步状态')
    },
  })
}
</script>
