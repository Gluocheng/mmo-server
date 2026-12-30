<template>
  <n-card title="踢下线">
    <p>只断开当前连接，不封号、不吊销 token。uid 与 playerId 二选一。</p>
    <n-space vertical>
      <n-radio-group v-model:value="mode">
        <n-radio value="uid">uid</n-radio>
        <n-radio value="playerId">playerId</n-radio>
      </n-radio-group>
      <n-input v-model:value="value" :placeholder="mode" />
      <n-button type="error" :loading="busy" @click="submit">踢下线</n-button>
      <n-alert v-if="error" type="error">{{ error }}</n-alert>
      <n-alert v-if="ok" type="success">{{ ok }}</n-alert>
    </n-space>
  </n-card>
</template>

<script setup>
import { ref } from 'vue'
import { useConfirmedWrite } from '../ops/confirmWrite.js'
import { exactId } from '../ops/writeModel.js'

const { busy, error, ok, confirmWrite } = useConfirmedWrite()
const mode = ref('uid')
const value = ref('')

// 确认时固定编号类型，不能因等待期间切换单选项而改变目标。
function submit() {
  try {
    const id = exactId(value.value)
    const field = mode.value
    confirmWrite({
      title: '踢下线', detail: `断开 ${field}=${id} 的在线连接，不吊销令牌。`,
      permission: 'gm.player.kick', path: '/gm/player/kick', body: { [field]: id },
      success: data => { ok.value = data.kicked ? `已踢下线，uid=${data.uid || id}` : '目标当前不在线' },
    })
  } catch (e) { error.value = e.message }
}
</script>
