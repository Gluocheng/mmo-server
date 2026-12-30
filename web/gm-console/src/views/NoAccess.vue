<template>
  <n-result status="403" title="没有控制台访问权限"
    description="请联系管理员为账号角色授予 gm.me，再重新核实权限。" style="padding: 15vh 16px">
    <template #footer>
      <n-space justify="center">
        <n-button :disabled="busy" @click="router.replace('/')">重新核实</n-button>
        <n-button type="primary" :loading="busy" @click="leave">退出登录</n-button>
      </n-space>
      <p v-if="error">{{ error }}</p>
    </template>
  </n-result>
</template>

<script setup>
import { ref } from 'vue'
import { useRouter } from 'vue-router'
import { logout } from '../auth.js'

const router = useRouter()
const busy = ref(false)
const error = ref('')

// 没有 gm.me 时依然能主动清理会话，不自动跳回登录页。
async function leave() {
  if (busy.value) return
  busy.value = true
  try {
    await logout()
    await router.replace('/login')
  } catch {
    error.value = '退出未确认，请稍后重试'
  } finally {
    busy.value = false
  }
}
</script>
