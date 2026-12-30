<template>
  <section class="devices">
    <div class="search">
      <label>
        <span>账号 UID</span>
        <n-input :value="uid" :disabled="busy" placeholder="输入玩家账号 UID" clearable
          :input-props="{ inputmode: 'numeric', autocomplete: 'off', 'aria-label': '设备账号 UID' }"
          @update:value="edit" @keyup.enter="query(1)" />
      </label>
      <n-button type="primary" :loading="busy" @click="query(1)">查询设备</n-button>
    </div>
    <n-text depth="3">按最近活动时间排序。「记录有效」仅表示登录记录未过期，无法据此判断当前是否在线。</n-text>
    <n-alert v-if="error" type="error">{{ error }}</n-alert>
    <template v-if="result">
      <div class="bar">
        <strong>账号 {{ result.uid }} · 共 {{ result.total }} 条</strong>
        <n-checkbox v-if="canReadIP" :checked="full" :disabled="busy" @update:checked="changeIP">
          显示完整 IP
        </n-checkbox>
      </div>
      <n-empty v-if="!result.rows.length" :description="result.total ? '本页已无记录，请返回上一页' : '该账号暂无设备记录'" />
      <ul v-else class="records">
        <li v-for="row in result.rows" :key="row.deviceId">
          <div class="bar">
            <strong>设备 {{ row.deviceId }}</strong>
            <n-tag size="small" :type="row.active ? 'success' : 'default'">
              {{ row.active ? '记录有效' : '记录无效' }}
            </n-tag>
          </div>
          <dl>
            <div><dt>最近活动</dt><dd>{{ time(row.lastSeenAt) }}</dd></div>
            <div><dt>登录时间</dt><dd>{{ time(row.loginAt) }}</dd></div>
            <div><dt>失效时间</dt><dd>{{ time(row.expireAt) }}</dd></div>
            <div><dt>网关节点</dt><dd>{{ row.gateNodeId || '—' }}</dd></div>
            <div><dt>客户端 IP</dt><dd>{{ row.address }}</dd></div>
          </dl>
        </li>
      </ul>
      <div v-if="result.hasNext || result.page > 1" class="pages">
        <n-button size="small" :disabled="busy || result.page <= 1" @click="query(result.page - 1)">上一页</n-button>
        <span>第 {{ result.page }} 页</span>
        <n-button size="small" :disabled="busy || !result.hasNext" @click="query(result.page + 1)">下一页</n-button>
      </div>
    </template>
  </section>
</template>

<script setup>
import { computed, onBeforeUnmount, onMounted, ref, shallowRef, watch } from 'vue'
import { currentUser } from '../auth.js'
import { apiFetch, formatUnix } from '../api.js'
import { devicePageSize, playerDevicePage, playerId, playerIdentity } from './player.js'

const uid = ref('')
const busy = ref(false)
const result = shallowRef(null)
const error = ref('')
const full = ref(false)
const canReadIP = computed(() => currentUser()?.permissions?.includes('account.devices.ip'))
let active

// 缺失或异常时间不显示为当前日期。
function time(value) {
  return value > 0 && value <= 253402300799 ? formatUnix(value) : '—'
}

// 切换账号、切页离开或权限失效立即清除旧数据和完整 IP。
function edit(value = '') {
  active?.abort()
  active = null
  uid.value = value
  busy.value = full.value = false
  result.value = null
  error.value = ''
}

watch(() => playerIdentity(currentUser()), () => edit(), { flush: 'sync' })

// 仅主动勾选后才重新请求完整 IP；取消时立刻清除其页面副本。
function changeIP(value) {
  if (busy.value || !result.value || !canReadIP.value) return
  full.value = value
  query(result.value.page)
}

// 设备查询不依赖写入上下文或账号查询权限，分页必须重新校验请求身份与目标 UID。
async function query(page) {
  if (busy.value) return
  const identity = playerIdentity(currentUser())
  if (!identity || !currentUser()?.permissions?.includes('account.devices.read')) {
    edit()
    error.value = '请重新核实设备查询权限'
    return
  }
  const token = active = new AbortController()
  const timer = setTimeout(() => token.abort(), 15000)
  result.value = null
  busy.value = true
  error.value = ''
  try {
    const id = playerId(uid.value, '账号 UID')
    const params = new URLSearchParams({ uid: id, page, pageSize: devicePageSize })
    let data
    try {
      data = await apiFetch('/gm/account/devices?' + params, { method: 'GET', cache: 'no-store', signal: token.signal })
    } catch {
      throw new Error('未收到设备记录，请稍后重试')
    }
    if (active !== token || identity !== playerIdentity(currentUser())) return
    result.value = playerDevicePage(data, id, page, canReadIP.value && full.value)
  } catch (e) {
    if (active === token) {
      full.value = false
      error.value = e.message
    }
  } finally {
    clearTimeout(timer)
    if (active === token) busy.value = false
  }
}

// 标签页进入后台时不保留完整地址。
function hideAddresses() {
  if (document.hidden && full.value) edit(uid.value)
}

onMounted(() => document.addEventListener('visibilitychange', hideAddresses))
onBeforeUnmount(() => {
  document.removeEventListener('visibilitychange', hideAddresses)
  edit()
})
</script>

<style scoped>
.devices { display: grid; gap: 16px; min-width: 0; overflow-wrap: anywhere; }
.search, .bar, .pages { display: flex; flex-wrap: wrap; align-items: center; gap: 12px; }
.search { align-items: end; }
.search label { display: grid; gap: 6px; flex: 1 1 240px; max-width: 420px; min-width: 0; }
.bar { justify-content: space-between; }
.records { margin: 0; padding: 0; list-style: none; }
.records li { padding: 16px 0; border-top: 1px solid #e8ebef; }
dl { display: grid; gap: 12px; grid-template-columns: repeat(auto-fit, minmax(min(144px, 100%), 1fr)); margin: 12px 0 0; }
dt { color: #656c76; font-size: 13px; }
dd { font-variant-numeric: tabular-nums; margin: 3px 0 0; }
.pages { justify-content: flex-end; }
</style>
