<template>
  <n-config-provider :locale="zhCN" :date-locale="dateZhCN">
    <n-spin v-if="checking" description="正在核实登录身份…" style="display: block; margin: 15vh auto" />
    <n-dialog-provider v-else-if="route.meta.public || currentUser()">
      <n-message-provider>
        <router-view />
      </n-message-provider>
    </n-dialog-provider>
    <n-result v-else status="warning" title="登录身份或目标已变化" style="padding: 15vh 20px">
      <template #footer><n-button @click="reload">刷新页面</n-button></template>
    </n-result>
  </n-config-provider>
</template>

<script setup>
import { NConfigProvider, NDialogProvider, NMessageProvider, zhCN, dateZhCN } from 'naive-ui'
import { useRoute } from 'vue-router'
import { currentUser } from './auth.js'
import { checking } from './router.js'

const route = useRoute()

// 跨标签退出或切换账号后，重走当前地址的鉴权流程。
function reload() {
  window.location.reload()
}
</script>
