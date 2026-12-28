<template>
  <n-space vertical size="large">
    <n-space align="center">
      <n-input v-model:value="input" clearable :placeholder="claims ? '角色 ID（必填）' : '角色 ID（可空）'" @keyup.enter="load(1)" />
      <n-button type="primary" :loading="busy" @click="load(1)">查询</n-button>
      <n-text depth="3">{{ claims ? '按领取流水倒序，快照为实际领取内容。' : '留空查共享邮件。按角色查投递历史，含软删和过期记录。' }}</n-text>
    </n-space>
    <n-alert v-if="focus" type="info">
      核对邮件 {{ focus.mailId }}{{ focus.playerMailId ? ' · 收件编号 ' + focus.playerMailId : '' }}。
      <span v-if="!input">请先输入投诉角色 ID。</span>
      <span v-else-if="result && !result.list.some(matches)">本页未匹配，请继续翻页核对，不能据此判断未领。</span>
    </n-alert>
    <n-alert v-if="error" type="error">{{ error }}</n-alert>
    <n-spin :show="busy">
      <template v-if="result">
        <n-empty v-if="!result.list.length" description="本页没有记录" />
        <div v-else class="table-wrap">
          <n-table size="small" :single-line="false">
            <thead>
              <tr v-if="claims"><th>流水 / 领取时间</th><th>角色 / 邮件 / 收件编号</th><th>领取快照</th></tr>
              <tr v-else><th>邮件 / 来源</th><th>收件信息</th><th>创建 / 公共截止</th><th>操作</th></tr>
            </thead>
            <tbody>
              <tr v-for="row in result.list" :key="claims ? row.id : row.mailId" :class="{ matched: matches(row) }">
                <template v-if="claims">
                  <td>{{ row.id }}<br>{{ timestamp(row.createdAt) }}</td>
                  <td>角色 {{ row.playerId }}<br>邮件 {{ row.mailId }}<br>收件 {{ row.playerMailId }}</td>
                  <td>
                    <n-tag v-if="matches(row)" type="success" size="small">已匹配</n-tag>
                    <div v-if="!row.snapshot">快照不可用</div>
                    <div v-for="item in row.snapshot" :key="item.itemId">{{ itemName(item.itemId) }} ({{ item.itemId }}) × {{ item.count }}</div>
                  </td>
                </template>
                <template v-else>
                  <td>
                    <strong>{{ row.title }}</strong><br>{{ row.source }} / {{ row.mailType }} · {{ row.mailId }}
                    <details>
                      <summary>展开原文</summary>
                      <p>发件人　{{ row.sender }}<br>业务号　{{ row.requestId }}</p>
                      <p class="body">{{ row.content }}</p>
                      <div v-if="!row.items.length">无附件</div>
                      <div v-for="item in row.items" :key="item.itemId">{{ itemName(item.itemId) }} ({{ item.itemId }}) × {{ item.count }}</div>
                    </details>
                  </td>
                  <td>
                    <template v-if="isId(row.playerId)">角色 {{ row.playerId }}<br>收件 {{ row.playerMailId }}</template>
                    <template v-else>共享邮件</template>
                    <div v-if="isId(row.jobId)">任务 {{ row.jobId }}</div>
                  </td>
                  <td>{{ timestamp(row.createdAt) }}<br>{{ timestamp(row.expireAt, '无公共期限') }}</td>
                  <td>
                    <n-space vertical align="start">
                      <n-button v-if="isId(row.jobId)" text type="primary" @click="emit('job', row.jobId)">跟踪任务</n-button>
                      <n-button text type="primary" @click="emit('claims', row)">查领取</n-button>
                    </n-space>
                  </td>
                </template>
              </tr>
            </tbody>
          </n-table>
        </div>
        <n-space align="center" style="margin-top: 12px">
          <n-button :disabled="busy || page <= 1" @click="load(page - 1)">上一页</n-button>
          第 {{ page }} 页 · 共 {{ result.total }} 条
          <n-button :disabled="busy || !result.hasNext || page >= 2147483647" @click="load(page + 1)">下一页</n-button>
        </n-space>
      </template>
    </n-spin>
  </n-space>
</template>

<script setup>
import { onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { itemName } from '../catalog.js'
import { claimItems, isId, timestamp } from './model.js'
import { fetchPage } from './service.js'

const props = defineProps({ claims: Boolean })
const emit = defineEmits(['job', 'claims'])
const input = ref('')
const focus = ref(null)
const page = ref(1)
const result = ref(null)
const busy = ref(false)
const error = ref('')
let seq = 0

// 改条件即失效，不保留容易误认成新角色的数据。
watch(input, () => {
  seq++
  result.value = null
  busy.value = false
  error.value = ''
  if (focus.value?.playerMailId) focus.value = null
}, { flush: 'sync' })

// 角色收件号可直接比对。共享邮件须同时匹配输入的角色及公共邮件号。
function matches(row) {
  return focus.value && row.mailId === focus.value.mailId &&
    (!focus.value.playerMailId || focus.value.playerMailId === row.playerMailId)
}

// 切换页码与查询条件时，只允许最后发起的请求更新结果。
async function load(p) {
  input.value = input.value.trim()
  const n = ++seq
  error.value = ''
  busy.value = true
  try {
    const data = await fetchPage(props.claims, input.value, p)
    if (n !== seq) return
    if (props.claims) data.list = data.list.map(({ items, ...row }) => ({ ...row, snapshot: claimItems(items) }))
    page.value = p
    result.value = data
  } catch (e) {
    if (n !== seq) return
    result.value = null
    error.value = e.message
  } finally {
    if (n === seq) busy.value = false
  }
}

// 从邮件详情跳转，只有确切角色才能自动发起查询。
function open(row) {
  input.value = isId(row.playerId) ? row.playerId : ''
  focus.value = { mailId: row.mailId, playerMailId: isId(row.playerMailId) ? row.playerMailId : '' }
  if (input.value) load(1)
}

defineExpose({ open })
onMounted(() => { if (!props.claims) load(1) })
onBeforeUnmount(() => { seq++ })
</script>

<style scoped>
.table-wrap { overflow-x: auto; }
table { min-width: 640px; }
td { vertical-align: top; max-width: 360px; overflow-wrap: anywhere; }
.matched td { background-color: #e8f7ed; }
summary { cursor: pointer; color: #168456; margin-top: 4px; }
.body { white-space: pre-wrap; }
</style>
