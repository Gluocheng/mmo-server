<template>
  <n-card class="player-ops" title="玩家运营">
    <n-alert v-if="invalid || !identity" type="warning">
      登录身份已变化，请刷新后重新核对。已提交的操作请先按原操作号对账。
    </n-alert>
    <n-empty v-else-if="!action" description="当前账号没有玩家运营权限" />
    <div v-else class="body">
      <n-tabs :value="action.key" type="line" @update:value="select">
        <n-tab v-for="item in actions" :key="item.key" :name="item.key" :disabled="busy">
          {{ item.label }}
        </n-tab>
      </n-tabs>
      <PlayerDevices v-if="action.key === 'devices'" :key="identity" />
      <template v-else>
        <n-alert v-if="error && !preview" type="error">{{ error }}</n-alert>
        <n-alert v-if="receipt" type="success" :title="receipt.message">
          <div class="identifier">操作号 {{ receipt.requestId }}</div>
        </n-alert>
        <n-alert v-if="pending && !preview" type="warning"
          :title="pending.revoke ? '密码已更新，等待吊销会话' : '请核对原操作结果'">
          <div class="stack">
            <div>{{ pending.message }}</div>
            <div>
              {{ pending.order.label }} ·
              {{ pending.order.body.uid ? '账号 UID ' + pending.order.body.uid : '角色 ID ' + pending.order.body.playerId }}
            </div>
            <div class="identifier">原节点 {{ pending.order.ctx.route }}</div>
            <div class="identifier">原操作号 {{ pending.order.body.requestId }}</div>
            <div>仅可使用原账号、原目标和原操作号。请先留存编号，刷新或关闭页面会清除本页记录。</div>
            <div class="buttons">
              <n-button type="warning" :loading="busy" @click="review()">
                {{ pending.revoke ? '核对并重试吊销' : '复核原单' }}
              </n-button>
              <n-button :disabled="busy" @click="copyId(pending.order.body.requestId)">复制操作号</n-button>
            </div>
            <n-text v-if="copyHint" depth="3">{{ copyHint }}</n-text>
          </div>
        </n-alert>
        <template v-else-if="!pending">
          <n-text depth="3">{{ action.hint }}</n-text>
          <div class="editor">
            <div class="fields">
              <label v-if="isPlayer">
                角色 ID
                <n-input v-model:value="form.playerId" placeholder="输入角色 ID" :disabled="busy" clearable
                  :input-props="{ inputmode: 'numeric', autocomplete: 'off', 'aria-label': '角色 ID' }" />
              </label>
              <label v-else>
                账号 UID
                <n-input v-model:value="form.uid" placeholder="输入玩家账号 UID" :disabled="busy" clearable
                  :input-props="{ inputmode: 'numeric', autocomplete: 'off', 'aria-label': '账号 UID' }" />
              </label>
              <label v-if="isPlayer">
                {{ action.key === 'restore' ? '新角色名（可选）' : '新角色名' }}
                <n-input v-model:value="form.newName" :disabled="busy" clearable
                  :placeholder="action.key === 'restore' ? '留空沿用原名，重名时请改名' : '输入 1 至 32 个字符'"
                  :input-props="{ autocomplete: 'off', 'aria-label': '新角色名' }" />
              </label>
            </div>
            <label v-if="action.key === 'revoke'">
              原操作号
              <n-input v-model:value="form.requestId" type="textarea" :disabled="busy"
                placeholder="粘贴密码重置时的完整操作号" :autosize="{ minRows: 2, maxRows: 5 }"
                :input-props="{ autocomplete: 'off', spellcheck: false, 'aria-label': '原操作号' }" />
            </label>
            <label v-else>
              操作原因
              <n-input v-model:value="form.reason" type="textarea" :disabled="busy" :autosize="{ minRows: 3, maxRows: 6 }"
                placeholder="填写 1 至 256 个字符，请勿包含密码或令牌" :input-props="{ 'aria-label': '操作原因' }" />
            </label>
            <div class="buttons">
              <n-button type="primary" :loading="busy" @click="review(action.key, form)">下一步，核对信息</n-button>
              <n-text depth="3">操作者 {{ user.username }}（{{ user.role }}）</n-text>
            </div>
          </div>
        </template>
      </template>
    </div>
  </n-card>

  <n-modal v-if="preview && !invalid && identity" :show="true" preset="card" class="player-check"
    :title="'确认' + preview.label" :mask-closable="false" :closable="false" :close-on-esc="false"
    style="width: min(660px, 95vw); max-height: 92vh; overflow: auto">
    <div class="body">
      <n-alert :type="preview.key === 'reset' ? 'error' : 'warning'">{{ preview.hint }}</n-alert>
      <n-alert v-if="pending" type="warning">
        {{ pending.revoke ? '密码已更新，本次仅重试吊销。' : '按原单重试。若上次未提交，本次会实际执行操作。' }}
      </n-alert>
      <dl>
        <dt>操作者</dt>
        <dd>{{ preview.username }}（{{ preview.role }}） · ID {{ preview.ctx.userId }}</dd>
        <dt>{{ preview.body.uid ? '账号 UID' : '角色 ID' }}</dt>
        <dd><strong>{{ preview.body.uid || preview.body.playerId }}</strong></dd>
        <template v-if="preview.body.playerId">
          <dt>角色名</dt><dd>{{ preview.body.newName || '沿用原名' }}</dd>
        </template>
        <dt>操作原因</dt><dd class="reason">{{ preview.body.reason || '补偿原密码重置操作的会话吊销' }}</dd>
        <dt>游戏节点</dt><dd class="identifier">{{ preview.ctx.route }}</dd>
        <dt>目标玩家库</dt><dd class="identifier">{{ preview.ctx.targetId }}</dd>
        <dt>操作号</dt><dd class="identifier">{{ preview.body.requestId }}</dd>
      </dl>
      <template v-if="preview.key === 'reset'">
        <n-text depth="3">{{ pending ? '请再次输入上次提交的新密码。' : '请设置玩家新密码。' }}去除首尾空白后须为 6 至 72 字节，不能与账号昵称相同。</n-text>
        <div class="fields">
          <label>
            新密码
            <n-input v-model:value="first" type="password" placeholder="输入新密码" :disabled="busy"
              :input-props="{ autocomplete: 'new-password', spellcheck: false, 'aria-label': '新密码' }" />
          </label>
          <label>
            确认新密码
            <n-input v-model:value="second" type="password" placeholder="再次输入相同密码" :disabled="busy"
              :input-props="{ autocomplete: 'new-password', spellcheck: false, 'aria-label': '确认新密码' }" />
          </label>
        </div>
      </template>
      <n-alert v-if="error" type="error">{{ error }}</n-alert>
      <div class="buttons end">
        <n-button :disabled="busy" @click="cancel">{{ pending ? '取消' : '返回修改' }}</n-button>
        <n-button type="error" :loading="busy" :disabled="busy" @keydown.enter.prevent @click="submit">
          {{ pending ? '按原单确认' : '确认' + preview.label }}
        </n-button>
      </div>
    </div>
  </n-modal>
</template>

<script setup>
import { computed, onBeforeUnmount, onMounted, reactive, ref, watch } from 'vue'
import { currentUser } from '../auth.js'
import { playerActions, playerIdentity } from '../ops/player.js'
import { playerOrders } from '../ops/playerOrders.js'
import PlayerDevices from '../ops/playerDevices.vue'

const { preview, pending, receipt, error, busy, invalid, review, cancel } = playerOrders
const user = computed(() => currentUser())
const identity = computed(() => playerIdentity(user.value))
const actions = computed(() => playerActions.filter(item =>
  currentUser()?.permissions?.includes(item.permission) &&
  (!pending.value || item.key === pending.value.order.key || item.key === 'devices')))
const selection = ref(pending.value?.order.key || '')
const action = computed(() => actions.value.find(item => item.key === selection.value) || actions.value[0])
const isPlayer = computed(() => ['rename', 'restore'].includes(action.value?.key))
const form = reactive({ playerId: '', uid: '', newName: '', reason: '', requestId: '' })
const first = ref('')
const second = ref('')
const copyHint = ref('')

// 密码只在最终确认页输入，进入异步等待前清空两个输入框。
function wipePasswords() {
  first.value = second.value = ''
}

// 清空旧目标，防止操作切换后复用上一次的 ID 或原因。
function clearForm() {
  Object.assign(form, { playerId: '', uid: '', newName: '', reason: '', requestId: '' })
  copyHint.value = ''
  wipePasswords()
}

watch([identity, invalid], () => {
  selection.value = ''
  clearForm()
}, { flush: 'sync' })
watch(preview, wipePasswords, { flush: 'sync' })
watch(receipt, value => { if (value) clearForm() })
// 明确拒绝时保留可编辑参数，便于核对后修正。只有真正未决的原单才锁定入口。
watch(() => !preview.value && pending.value?.order, order => {
  if (order) {
    selection.value = order.key
    clearForm()
  }
})

// 设备查询与原单复核相互独立，切换展示项不会释放未决操作。
function select(key) {
  if (busy.value || !actions.value.some(item => item.key === key)) return
  clearForm()
  playerOrders.cancel()
  receipt.value = null
  selection.value = key
}

// 显式点击二次确认才允许写入，回执与日志中均不复述密码。
function submit() {
  playerOrders.submit(first.value, second.value)
  wipePasswords()
}

// 剪贴板不可用时仍允许手工选中完整操作号。
async function copyId(id) {
  let hint = '请手动选中并复制完整操作号'
  try {
    await navigator.clipboard.writeText(id)
    hint = '操作号已复制'
  } catch { /* 内网 HTTP 环境可能无剪贴板接口 */ }
  if (pending.value?.order.body.requestId === id) copyHint.value = hint
}

// 未决单只存在于本标签内存，离开页面前提醒留存操作号。
function warnOnUnload(event) {
  if (!pending.value) return
  event.preventDefault()
  event.returnValue = true
}

// 标签页被隐藏时，口令即使尚未提交也立即清空。
function onVisibility() {
  if (document.hidden) wipePasswords()
}

onMounted(() => {
  window.addEventListener('beforeunload', warnOnUnload)
  document.addEventListener('visibilitychange', onVisibility)
})
onBeforeUnmount(() => {
  playerOrders.detach()
  clearForm()
  window.removeEventListener('beforeunload', warnOnUnload)
  document.removeEventListener('visibilitychange', onVisibility)
})
</script>

<style scoped>
.player-ops, .player-check { min-width: 0; overflow-wrap: anywhere; }
.body, .editor, .stack, label { display: grid; min-width: 0; grid-template-columns: minmax(0, 1fr); gap: 18px; }
.editor { width: min(100%, 740px); }
.fields { display: grid; gap: 16px; grid-template-columns: repeat(auto-fit, minmax(min(220px, 100%), 1fr)); }
label { gap: 6px; }
.buttons { display: flex; flex-wrap: wrap; gap: 12px; align-items: center; }
.end { justify-content: flex-end; }
.stack { gap: 10px; }
dl { display: grid; grid-template-columns: auto minmax(0, 1fr); gap: 12px 20px; margin: 0; }
dt { color: #656c76; }
dd { margin: 0; }
.reason { white-space: pre-wrap; }
.identifier { font-family: ui-monospace, Consolas, monospace; font-size: 13px; overflow-wrap: anywhere; }
@media (max-width: 480px) {
  dl { grid-template-columns: minmax(0, 1fr); gap: 4px; }
  dd + dt { margin-top: 6px; }
  .buttons :deep(.n-button) { width: 100%; }
  .player-ops :deep(.n-card__content) { padding-inline: 12px; }
}
</style>
