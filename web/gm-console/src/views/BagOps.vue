<template>
  <n-card title="背包操作" class="bag">
    <n-alert v-if="!canMove && !canClear" type="warning">当前账号没有清空或移动背包的权限。</n-alert>
    <!-- 保留各条件分支自身的键，避免间距组件的同键包装层在切换到未决单时重复挂载告警。 -->
    <n-space v-else vertical :size="16" :wrap-item="false">
      <n-radio-group v-model:value="form.mode" :disabled="locked">
        <n-radio v-if="canMove" value="move-slot">改槽位</n-radio>
        <n-radio v-if="canClear" value="clear">清空指定背包</n-radio>
      </n-radio-group>
      <n-alert :type="clearing ? 'warning' : 'info'">
        {{ clearing ? '清空指定背包的全部槽位，无法撤销。已穿戴装备和邮件附件不受影响。' :
          '同一背包内移动，目标已有道具时可能合并或交换。同种道具即使强化等级不同也可能合并。' }}
      </n-alert>
      <n-form v-if="!order" :disabled="busy" :show-feedback="false" class="fields">
        <n-form-item label="角色 ID"><n-input v-model:value="form.playerId" placeholder="完整十进制角色 ID" /></n-form-item>
        <n-form-item label="背包类型"><n-input v-model:value="form.bagType" placeholder="配表中的类型编号" /></n-form-item>
        <template v-if="!clearing">
          <n-form-item label="原槽位"><n-input v-model:value="form.fromSlot" placeholder="从 0 开始" /></n-form-item>
          <n-form-item label="目标槽位"><n-input v-model:value="form.toSlot" placeholder="从 0 开始" /></n-form-item>
        </template>
      </n-form>
      <n-button v-if="!order" type="primary" style="align-self: flex-start" :loading="busy" @click="previewBag">预览影响</n-button>
      <n-alert v-if="error" type="error">{{ error }}</n-alert>
      <n-alert v-if="success" type="success">{{ success }}</n-alert>
      <n-card v-if="preview && !order" title="核对目标和影响" size="small">
        <n-space vertical>
          <b>角色 {{ preview.params.playerId }} {{ preview.name }} · 背包 {{ preview.params.bagType }}
            <template v-if="!clearing"> · 槽 {{ preview.params.fromSlot }} → {{ preview.params.toSlot }}</template>
          </b>
          <div>节点 {{ preview.nodeId }} · 操作人 {{ preview.ctx.userId }}</div>
          <div>目标库 {{ preview.ctx.targetId }}</div>
          <pre>{{ typeof preview.summary === 'string' ? preview.summary : JSON.stringify(preview.summary, null, 2) }}</pre>
          <div>预览到期 {{ formatUnix(preview.expiresAt) }}（剩余 {{ remaining }} 秒）</div>
          <n-form :disabled="busy" :show-feedback="false" class="fields">
            <n-form-item v-if="clearing" :label="'逐字输入角色名「' + preview.name + '」'">
              <n-input v-model:value="name" placeholder="当前角色名" />
            </n-form-item>
            <n-form-item :label="'逐字输入「' + preview.phrase + '」'">
              <n-input v-model:value="phrase" placeholder="确认短语" />
            </n-form-item>
            <n-form-item label="操作原因（仅本次核对）">
              <n-input v-model:value="reason" placeholder="1 至 256 字" />
            </n-form-item>
          </n-form>
          <n-button type="error" :loading="busy" :disabled="!matches" @click="confirmBag">{{ preview.phrase }}</n-button>
        </n-space>
      </n-card>
      <n-alert v-if="order" type="warning" :title="order.title">
        <div>操作人 {{ order.ctx.userId }} · {{ order.ctx.route }} · 目标 {{ order.ctx.targetId }}</div>
        <div>操作号 {{ order.body.requestId }}</div>
        <n-space>
          <n-button type="error" :loading="busy" @click="send">{{ order.pending ? '原单重试' : '继续确认' }}</n-button>
          <n-button v-if="!order.pending" :disabled="busy" @click="cancel">取消</n-button>
        </n-space>
      </n-alert>
    </n-space>
  </n-card>
</template>

<script setup>
import { computed, onScopeDispose, reactive, ref, shallowRef, watch } from 'vue'
import { currentUser } from '../auth.js'
import { formatUnix } from '../api.js'
import { postOps } from '../ops/client.js'
import { bagConfirmation, bagParams, bagPreview, bagReceipt } from '../ops/bag.js'
import { check, required, response } from '../ops/bagGiftSwitch.js'
import { useBoundOps } from '../ops/bagGiftSwitchFlow.js'

const canClear = computed(() => currentUser()?.permissions?.includes('player.bag.clear'))
const canMove = computed(() => currentUser()?.permissions?.includes('player.bag.move'))
const form = reactive(emptyForm())
const clearing = computed(() => form.mode === 'clear')
const permission = computed(() => clearing.value ? 'player.bag.clear' : 'player.bag.move')
const preview = shallowRef(null)
const name = ref('')
const phrase = ref('')
const reason = ref('')
const now = ref(Date.now() / 1000)
const { busy, order, error, success, run, stage, cancel, submit } = useBoundOps('bag', reset)
const locked = computed(() => busy.value || !!order.value)
const remaining = computed(() => Math.max(0, Math.ceil((preview.value?.expiresAt || 0) - now.value)))
const matches = computed(() => preview.value && remaining.value > 0 && phrase.value === preview.value.phrase &&
  name.value === preview.value.name && reason.value.trim() && [...reason.value.trim()].length <= 256)

// 双权限时优先展示影响范围较小的改槽操作。
function emptyForm() {
  return { mode: canMove.value ? 'move-slot' : 'clear', playerId: '', bagType: '', fromSlot: '', toSlot: '' }
}

// 改动任一参数都需重新获取快照，不能把前一次输入的确认信息带到下一单。
function invalidate() {
  preview.value = null
  name.value = phrase.value = reason.value = ''
}

// 切换身份和目标时清除全部业务输入。
function reset() {
  invalidate()
  Object.assign(form, emptyForm())
}

watch(form, () => {
  invalidate()
  error.value = success.value = ''
}, { flush: 'sync' })

// 未决原单可能已经有回执，超过预览时限仍可重试原单。
const timer = setInterval(() => {
  if (!preview.value || order.value) return
  now.value = Date.now() / 1000
  if (!remaining.value) {
    invalidate()
    error.value = '预览已过期，请重新预览'
  }
}, 1000)
onScopeDispose(() => clearInterval(timer))

// 预览和提交各取一次目标，旧预览不可跨操作模式或玩家库使用。
function previewBag() {
  if (locked.value) return
  invalidate()
  const draft = { ...form }
  return run(permission.value, async (ctx, live, signal) => {
    const params = bagParams(draft)
    const data = await postOps('/gm/player/bag/' + draft.mode + '/preview', params, ctx, signal)
    if (!live() || JSON.stringify(draft) !== JSON.stringify(form)) return
    now.value = Date.now() / 1000
    preview.value = bagPreview(response(data), params, ctx, now.value)
  })
}

// 逐字确认后才生成目标绑定的操作号，送出前再次检查时限。
function confirmBag() {
  if (locked.value || !matches.value) return
  try {
    const p = preview.value
    required(reason.value)
    const body = bagConfirmation(p, name.value, phrase.value, Date.now() / 1000)
    const target = '角色 ' + body.playerId + ' · 背包 ' + body.bagType
    const action = clearing.value ? '清空 ' + name.value : '槽 ' + body.fromSlot + ' → ' + body.toSlot
    stage(permission.value, '/gm/player/bag/' + form.mode + '/confirm', p.ctx, body, target + ' · ' + action, false)
    return send()
  } catch {
    invalidate()
    error.value = '确认内容或预览已失效，请重新预览'
  }
}

// 已发送的请求只用原单重放，确认成功或明确拒绝后清空旧快照。
function send() {
  return submit((data, sent) => {
    const result = bagReceipt(data, sent)
    invalidate()
    return result + ' · 操作号 ' + sent.body.requestId
  }, invalidate, () => {
    if (!preview.value || preview.value.expiresAt <= Date.now() / 1000) {
      order.value = null
      invalidate()
      check(false, '预览已过期，请重新预览')
    }
  })
}
</script>

<style scoped>
.bag { overflow-wrap: anywhere; }
.fields { display: grid; grid-template-columns: repeat(auto-fit, minmax(min(100%, 210px), 1fr)); gap: 12px; }
pre { white-space: pre-wrap; overflow-wrap: anywhere; margin: 4px 0; max-height: 260px; overflow-y: auto; }
</style>
