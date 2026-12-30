<template>
  <n-card title="强制维护">
    <p>开启后拒绝签发/鉴权/刷新 token，并踢光所有网关连接。关闭后旧 token 仍可用。</p>
    <n-space vertical>
      <n-button v-if="can('gm.maintenance.read')" :loading="reading" :disabled="busy" @click="load">刷新状态</n-button>
      <n-descriptions v-if="can('gm.maintenance.read') && info" bordered :column="1" size="small">
        <n-descriptions-item label="维护中">{{ info.enabled ? '是' : '否' }}</n-descriptions-item>
        <n-descriptions-item label="原因">{{ info.reason || '—' }}</n-descriptions-item>
      </n-descriptions>
      <n-space v-if="can('gm.maintenance.write')">
        <n-button type="error" :loading="busy" @click="setEnabled(true)" :disabled="reading">开启维护</n-button>
        <n-button :loading="busy" @click="setEnabled(false)" :disabled="reading">关闭维护</n-button>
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
import { apiGet } from '../api.js'

const { busy, error, ok, confirmWrite } = useConfirmedWrite()
const info = ref(null)
const reading = ref(false)

// 查询和写入独立授权，只有写权限时不自动查询。
async function load() {
  if (!can('gm.maintenance.read') || reading.value || busy.value) return
  reading.value = true
  error.value = ok.value = ''
  info.value = null
  try {
    const data = await apiGet('/gm/maintenance')
    if (data._http !== 200 || data.code !== 0) throw new Error()
    info.value = data
  } catch { error.value = '当前状态读取失败，请刷新重试' }
  finally { reading.value = false }
}
onMounted(load)

// 开启维护时确认框内的原因同时作为原协议的维护原因。
function setEnabled(enabled) {
  confirmWrite({
    title: enabled ? '开启维护' : '关闭维护',
    detail: enabled ? '将拒绝登录并断开全部在线连接。填写的原因将作为维护说明。' : '关闭后玩家可用未过期令牌重新进入。',
    permission: 'gm.maintenance.write', path: '/gm/maintenance', body: { enabled },
    success: data => {
      info.value = data
      ok.value = enabled ? `已开启维护，已踢下 ${data.kicked ?? 0} 人` : '已关闭维护'
    },
  })
}
</script>
