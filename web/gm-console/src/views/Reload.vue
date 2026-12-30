<template>
  <n-card title="配表热更">
    <p>空表名表示全量重载。需 profile 开启 gameconfig.allow_reload。</p>
    <n-space vertical>
      <n-input v-model:value="tableName" placeholder="空 = 全部，或 item / bag_type" />
      <n-button type="error" :loading="busy" @click="submit">重载</n-button>
      <n-alert v-if="error" type="error">{{ error }}</n-alert>
      <n-alert v-if="ok" type="success">{{ ok }}</n-alert>
    </n-space>
  </n-card>
</template>

<script setup>
import { ref } from 'vue'
import { useConfirmedWrite } from '../ops/confirmWrite.js'

const { busy, error, ok, confirmWrite } = useConfirmedWrite()
const tableName = ref('')

// 空表名会重载全部配表，必须明确展示影响范围。
function submit() {
  const name = tableName.value.trim()
  confirmWrite({
    title: '热更', detail: name ? `重载配表 ${name}` : '全量重载全部配表',
    permission: 'gm.config.reload', path: '/gm/config/reload', body: { tableName: name },
    success: data => { ok.value = `重载成功，版本 ${data.version || '—'}，表数量 ${data.tables ?? '—'}` },
  })
}
</script>
