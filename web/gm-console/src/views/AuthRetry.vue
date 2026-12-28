<template>
  <n-result status="warning" title="暂时无法核实登录身份"
    description="请检查网络或稍后重试。未确认的邮件请求不会自动重发。" style="padding: 15vh 20px">
    <template #footer>
      <n-button type="primary" :loading="busy" @click="retry">重试</n-button>
    </template>
  </n-result>
</template>

<script setup>
import { ref } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { localDestination } from '../auth.js'

const route = useRoute()
const router = useRouter()
const busy = ref(false)

// 只重新进入原站点路由，让守卫重查身份和权限，不重放业务请求或登录密码。
async function retry() {
  if (busy.value) return
  busy.value = true
  try {
    await router.replace(localDestination(route.query.redirect))
  } finally {
    busy.value = false
  }
}
</script>
