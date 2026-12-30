<template>
  <n-result status="warning" title="暂时无法核实登录身份"
    description="请稍后重试。未决操作不会自动重发，请勿刷新或关闭标签页，以免丢失原操作号。" style="padding: 15vh 20px">
    <template #footer>
      <n-button type="primary" :loading="busy" @click="retry">重试</n-button>
    </template>
  </n-result>
</template>

<script setup>
import { ref } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { authDecision, fetchMe, localDestination } from '../auth.js'

const route = useRoute()
const router = useRouter()
const busy = ref(false)

// 只重新进入原站点路由，让守卫重查身份和权限，不重放业务请求或登录密码。
async function retry() {
  if (busy.value) return
  busy.value = true
  try {
    if (route.path === '/auth-retry') {
      await router.replace(localDestination(route.query.redirect))
      return
    }
    // 写入前的身份复查也可能失败，此时地址没有变化，直接复核身份，保留本标签内存。
    const decision = authDecision(route, await fetchMe())
    if (decision !== true) await router.replace(decision)
  } finally {
    busy.value = false
  }
}
</script>
