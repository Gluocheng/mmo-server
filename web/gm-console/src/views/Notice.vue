<template>
  <n-card title="全服 / 场景公告">
    <p>sceneId 为 0 或留空表示全服。在线玩家收到 onNotice，不跳过任何人。</p>
    <n-space vertical>
      <n-input v-model:value="sceneId" placeholder="sceneId，空=全服" />
      <n-input
        v-model:value="text"
        type="textarea"
        placeholder="公告内容"
        :autosize="{ minRows: 3, maxRows: 8 }"
      />
      <n-button type="primary" :loading="busy" @click="submit">发送</n-button>
      <n-alert v-if="error" type="error">{{ error }}</n-alert>
      <n-alert v-if="ok" type="success">{{ ok }}</n-alert>
    </n-space>
  </n-card>
</template>

<script setup>
import { ref } from 'vue'
import { useConfirmedWrite } from '../ops/confirmWrite.js'
import { intField } from '../ops/writeModel.js'

const { busy, error, ok, confirmWrite } = useConfirmedWrite()
const sceneId = ref('')
const text = ref('')

// 空值才按全服处理，非法数字不能降级成全服公告。
function submit() {
  const content = text.value.trim()
  if (!content) { error.value = '公告内容不能为空'; return }
  try {
    const id = intField(sceneId.value.trim() || '0', '场景编号', 0)
    confirmWrite({
      title: '发送公告', detail: `范围 ${id ? '场景 ' + id : '全服'}\n${content}`,
      permission: 'gm.world.notice', path: '/gm/notice', body: { sceneId: id, text: content },
      success: data => { ok.value = `已发送，推送给 ${data.pushed ?? 0} 名在线玩家` },
    })
  } catch (e) { error.value = e.message }
}
</script>
