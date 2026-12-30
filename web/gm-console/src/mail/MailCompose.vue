<template>
  <n-space vertical size="large">
    <n-radio-group v-if="canMail(context, 'send-all') && canMail(context, 'send')" :value="form.all" @update:value="switchScope">
      <n-radio-button :value="false">单角色</n-radio-button>
      <n-radio-button :value="true">全服</n-radio-button>
    </n-radio-group>
    <n-alert v-if="form.all" type="warning">
      建单时所有未删除角色都会收到，包含离线角色。建单后可查看人数，不可撤回或手动暂停。
    </n-alert>
    <div v-else>
      <n-space align="center">
        <n-input v-model:value="form.playerId" placeholder="角色 ID" clearable @keyup.enter="verify" />
        <n-button :loading="checking" @click="verify">核对角色</n-button>
        <n-tag v-if="player" type="success">{{ player.name }} · {{ player.playerId }}</n-tag>
      </n-space>
    </div>
    <div class="fields">
      <label>发件人<n-input v-model:value="form.sender" placeholder="系统" /></label>
      <label>有效天数<n-input v-model:value="form.days" placeholder="有效天数" /></label>
    </div>
    <label>标题 · {{ [...form.title].length }}/64<n-input v-model:value="form.title" placeholder="邮件标题" /></label>
    <label>正文 · {{ [...form.content].length }}/2000
      <n-input v-model:value="form.content" type="textarea" placeholder="邮件正文" :autosize="{ minRows: 4, maxRows: 12 }" />
    </label>
    <n-space vertical>
      <n-space align="center">
        <strong>附件（可选）</strong>
        <n-button size="small" :disabled="!options.length" @click="addItem">添加附件</n-button>
        <n-text depth="3">同类合并，最多 {{ context.maxItems }} 种。领取时须整封放入背包。</n-text>
      </n-space>
      <div v-for="(row, i) in form.items" :key="row.key" class="attachment">
        <n-select v-model:value="row.itemId" filterable :options="options" placeholder="搜索道具名称或 ID" />
        <n-input v-model:value="row.count" placeholder="每人数量" />
        <n-button @click="form.items.splice(i, 1)">删除</n-button>
      </div>
    </n-space>
    <n-alert v-if="error" type="error">{{ error }}</n-alert>
    <n-button :type="form.all ? 'warning' : 'primary'" :disabled="locked || checking" @click="preview">
      预览邮件
    </n-button>
  </n-space>
</template>

<script setup>
import { computed, reactive, ref, watch } from 'vue'
import { bagTypeName } from '../catalog.js'
import { canMail, check, sendBody } from './model.js'
import { fetchPlayer } from './service.js'

const props = defineProps({ context: Object, catalog: Array, locked: Boolean })
const emit = defineEmits(['preview'])
const form = reactive({ all: !canMail(props.context, 'send'), playerId: '', sender: '系统', days: '30', title: '', content: '', items: [] })
const error = ref('')
const checking = ref(false)
const player = ref(null)
const options = computed(() => props.catalog.map(item => ({
  value: item.id, label: item.name + ' · ' + item.id + ' · ' + bagTypeName(item.bagType),
})))
let rowKey = 0
let sequence = 0

// 附件可添加同一物品，预览时统一归并。
function addItem() {
  form.items.push({ key: ++rowKey, itemId: null, count: '1' })
}

// 主动切换范围时清空角色，不允许沿用单发的核对结果。
function switchScope(all) {
  if (!canMail(props.context, all ? 'send-all' : 'send')) return
  form.playerId = ''
  form.all = all
  error.value = ''
}

// 即使输入从 A 改 B 后又改回 A，也不能使用先前请求返回的角色。
watch(() => form.playerId, () => {
  sequence++
  player.value = null
  checking.value = false
  error.value = ''
}, { flush: 'sync' })

// 核对角色归属和未删除状态，过期响应不能覆盖当前输入。
async function verify() {
  if (checking.value || form.all || props.locked || !canMail(props.context, 'send')) return
  form.playerId = form.playerId.trim()
  const seq = ++sequence
  checking.value = true
  error.value = ''
  player.value = null
  try {
    const verified = await fetchPlayer(form.playerId, props.context)
    if (seq === sequence) player.value = verified
  } catch (e) {
    if (seq === sequence) error.value = e.message
  } finally {
    if (seq === sequence) checking.value = false
  }
}

// 把已验证的静态副本交给确认框，之后不再从输入框拼装请求。
function preview() {
  if (props.locked || checking.value) return
  error.value = ''
  try {
    check(form.all || player.value?.playerId === form.playerId, '请先核对收件角色')
    const body = sendBody(form, props.context, props.catalog)
    emit('preview', { op: form.all ? 'send-all' : 'send', body, playerName: player.value?.name })
  } catch (e) {
    error.value = e.message
  }
}
</script>

<style scoped>
label { display: grid; gap: 5px; }
.fields, .attachment { display: grid; gap: 10px; grid-template-columns: 2fr 1fr; }
.attachment { grid-template-columns: minmax(0, 1fr) 120px auto; }
@media (max-width: 760px) {
  .fields, .attachment { grid-template-columns: 1fr; }
}
</style>
