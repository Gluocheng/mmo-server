<template>
  <n-config-provider :locale="zhCN" :date-locale="dateZhCN">
    <n-spin v-if="checking" description="正在核实登录身份…" style="display: block; margin: 15vh auto" />
    <n-dialog-provider :key="identityKey" v-else-if="route.meta.public || canVisit(currentUser(), route.path)">
      <n-message-provider>
        <router-view />
      </n-message-provider>
    </n-dialog-provider>
    <AuthRetry v-else-if="sessionUnavailable()" />
    <NoAccess v-else-if="consoleDenied()" />
    <n-result v-else status="warning" title="登录身份或目标已变化" style="padding: 15vh 20px">
      <template #footer><n-button @click="reload">刷新页面</n-button></template>
    </n-result>
  </n-config-provider>
</template>

<script setup>
import { computed } from 'vue'
import { canVisit } from './ops/access.js'
import { NConfigProvider, NDialogProvider, NMessageProvider, zhCN, dateZhCN } from 'naive-ui'
import { useRoute } from 'vue-router'
import { consoleDenied, currentUser, sessionUnavailable } from './auth.js'
import NoAccess from './views/NoAccess.vue'
import AuthRetry from './views/AuthRetry.vue'
import { checking } from './router.js'

const route = useRoute()
// 换人或权限变化时同时销毁路由、消息和对话框，旧回调无法恢复敏感表单。
const identityKey = computed(() => JSON.stringify(currentUser()))

// 跨标签退出或切换账号后，重走当前地址的鉴权流程。
function reload() {
  window.location.reload()
}
</script>
