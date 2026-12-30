<template>
  <n-card title="邮件管理" class="mail">
    <template #header-extra><router-link v-if="can('gm.audit.read')" to="/logs">操作记录</router-link></template>
    <n-spin v-if="loading" description="正在核对账号和目标…" />
    <n-alert v-else-if="!context" type="error">
      {{ failure }}
      <n-button size="small" @click="reload">刷新页面</n-button>
    </n-alert>
    <n-space v-else vertical size="large">
      <n-space align="center">
        <n-tag type="info">{{ context.environment }}</n-tag>
        <strong>{{ context.username }}（{{ context.role }}）</strong>
        <n-text depth="3">{{ context.remoteSubject }}</n-text>
        <n-tooltip>
          <template #trigger><n-tag>目标 {{ context.targetId.slice(0, 12) }}…</n-tag></template>
          {{ context.targetId }}
        </n-tooltip>
      </n-space>
      <n-alert v-if="!catalog.length && !loadingCatalog" type="warning">
        道具目录不可用，历史道具按 ID 显示。<span v-if="composable">可发送纯通知。</span>
        <n-button v-if="can('gm.config.read')" size="small" @click="refreshCatalog">重新加载</n-button>
      </n-alert>
      <n-alert v-if="pending && !busy" type="warning" title="原单结果待核对">
        <div>{{ labels[pending.op] }} · {{ localTime(pending.created) }} · 截至 {{ localTime(pending.deadline) }}</div>
        <div>请求号 {{ pending.body.requestId }}</div>
        <p>请先查历史和操作记录。仅可同账号、同目标按原单重试，不能换号补发。退出或到期前请留存编号。</p>
        <n-space>
          <n-button v-if="canMail(context, pending.op)" type="warning" @click="review()">复核原单</n-button>
          <n-button @click="copy(pending.body.requestId)">复制请求号</n-button>
        </n-space>
      </n-alert>
      <n-alert v-if="error" type="error">{{ error }}</n-alert>
      <n-alert v-if="receipt" type="success" :title="resultLabels[receipt.op]">
        <div>请求号 {{ receipt.requestId }}</div>
        <div>邮件 {{ receipt.mailId }}
          <template v-if="receipt.op === 'send'"> · 角色 {{ receipt.playerId }} · 收件编号 {{ receipt.playerMailId }}</template>
          <template v-else> · 任务 {{ receipt.jobId }}，请以最新查询为准</template>
        </div>
        <n-space style="margin-top: 8px">
          <n-button size="small" @click="copy(receipt.requestId)">复制请求号</n-button>
          <n-button v-if="receipt.op === 'send'" size="small" @click="copy(receipt.playerMailId)">复制收件编号</n-button>
          <n-button v-if="readable && receipt.op === 'send'" size="small" @click="showClaims(receipt)">查领取</n-button>
          <n-button v-else-if="readable" size="small" @click="showJob(receipt.jobId)">跟踪任务</n-button>
        </n-space>
      </n-alert>
      <n-alert v-if="!readable && !composable" type="info">当前仅可核对邮件环境。查询需要 mail.read，单发还需 gm.player.read 和 mail.send。</n-alert>
      <n-tabs v-else v-model:value="tab" type="line" animated>
        <n-tab v-if="readable" name="list">邮件查询</n-tab>
        <n-tab v-if="composable" name="compose">新建邮件</n-tab>
        <n-tab v-if="readable" name="job">投递任务</n-tab>
        <n-tab v-if="readable" name="claims">领取记录</n-tab>
      </n-tabs>
      <MailHistory v-if="readable" v-show="tab === 'list'" @job="showJob" @claims="showClaims" />
      <div v-if="composable" v-show="tab === 'compose'" :inert="locked ? '' : null">
        <MailCompose :key="editorKey" :context="context" :catalog="catalog" :locked="locked" @preview="review" />
      </div>
      <MailJob v-if="readable" v-show="tab === 'job'" ref="tasks" :context="context" :active="tab === 'job'"
        :locked="locked" @preview="review" />
      <MailHistory v-if="readable" v-show="tab === 'claims'" ref="claims" claims />
    </n-space>
  </n-card>

  <n-modal :show="!!preview" preset="card" class="mail-preview" :title="modalTitle"
    :closable="false" :mask-closable="false" :close-on-esc="false"
    style="width: min(660px, 95vw); max-height: 92vh; overflow: auto">
    <n-space v-if="preview" vertical size="large">
      <n-alert :type="preview.op === 'send' ? 'info' : 'warning'">
        <strong>{{ preview.context.environment }} · {{ preview.context.username }}（{{ preview.context.role }}） · 账号 {{ preview.context.userId }}</strong>
        <div>路由 {{ preview.context.remoteSubject }}</div>
        <div>目标 {{ preview.context.targetId }}</div>
        <div>请求号 {{ preview.body.requestId }}
          <n-button text type="primary" @click="copy(preview.body.requestId)">复制请求号</n-button>
        </div>
        <div>预览时间 {{ localTime(preview.created) }}</div>
      </n-alert>
      <n-alert v-if="retrying" type="warning">
        正在复核原单。已提交时返回原回执，未提交时会实际执行本次操作。
      </n-alert>
      <template v-if="preview.op === 'resume'">
        <strong>恢复任务 {{ preview.body.jobId }} · 邮件 {{ preview.job.mailId }}</strong>
        <div>暂停版本 {{ preview.body.pauseVersion }} · 原进度 {{ preview.job.success }} / {{ preview.job.total }}</div>
        <div>最近错误　{{ preview.job.lastError || '—' }}</div>
        <div class="plain">修复原因　{{ preview.body.reason }}</div>
      </template>
      <template v-else>
        <n-alert v-if="preview.op === 'send-all'" type="error" title="全服发信，无法撤回或手动暂停">
          建单时所有未删除角色，含离线。若首次未提交，将按重试建单时的名单发放。
        </n-alert>
        <strong v-else>收件角色　{{ preview.playerName }} · {{ preview.body.playerId }}</strong>
        <n-card size="small" :title="preview.body.title">
          <n-text depth="3">{{ preview.body.sender }} · 自创建起 {{ preview.body.days }} 天有效</n-text>
          <p class="plain">{{ preview.body.content }}</p>
          <strong>每人附件 · {{ preview.body.items.length }} 种</strong>
          <div v-for="item in preview.body.items" :key="item.itemId">
            {{ itemName(item.itemId) }}（{{ item.itemId }}） · {{ bag(item.itemId) }} × {{ item.count }}
          </div>
        </n-card>
      </template>
      <div v-if="preview.op === 'send-all'">
        请手输「{{ CONFIRM_ALL }}」
        <n-input v-model:value="confirmation" :disabled="busy" :placeholder="CONFIRM_ALL" @paste.prevent @drop.prevent />
      </div>
      <n-space justify="end">
        <n-button :disabled="busy" @click="preview = null">{{ retrying ? '取消' : '返回修改' }}</n-button>
        <n-button :disabled="busy || (preview.op === 'send-all' && confirmation !== CONFIRM_ALL)"
          :loading="busy" :type="preview.op === 'send' ? 'primary' : 'error'"
          @keydown.enter.prevent @click="submit">
          {{ retrying ? '按原单重试' : labels[preview.op] }}
        </n-button>
      </n-space>
    </n-space>
  </n-modal>
</template>

<script setup>
import { computed, onBeforeUnmount, onMounted, ref, shallowRef, watch } from 'vue'
import { useMessage } from 'naive-ui'
import { can, currentUser } from '../auth.js'
import { bagTypeName, itemName, loadCatalog } from '../catalog.js'
import MailCompose from '../mail/MailCompose.vue'
import MailJob from '../mail/MailJob.vue'
import MailHistory from '../mail/MailHistory.vue'
import { canMail, check, CONFIRM_ALL } from '../mail/model.js'
import { fetchContext } from '../mail/service.js'
import { MAIL_RESET, resetMailSession } from '../mail/session.js'
import { useOrders } from '../mail/orders.js'

const labels = { send: '确认单发', 'send-all': '创建全服任务', resume: '确认恢复' }
const resultLabels = { send: '单人邮件已投递', 'send-all': '已建任务', resume: '已取得恢复回执' }
const message = useMessage()
const tab = ref('list')
const context = shallowRef(null)
const readable = computed(() => canMail(context.value, 'read'))
const composable = computed(() => canMail(context.value, 'send') || canMail(context.value, 'send-all'))
const catalog = shallowRef([])
const loadingCatalog = ref(false)
const tasks = ref(null)
const claims = ref(null)
const editorKey = ref(0)
const loading = ref(true)
const failure = ref('')
let epoch = 0
const { preview, pending, receipt, confirmation, busy, error, retrying, blocked,
  review, submit, recheck, reset, restore } = useOrders(context, invalidate, showJob)
const locked = computed(() => busy.value || !!pending.value || !!preview.value || blocked.value)
const modalTitle = computed(() => preview.value?.op === 'resume' ? '核查恢复' : '邮件预览')

// 仅在发信成功后重置编辑器。关闭新预览或恢复任务不能抹掉正在编辑的邮件。
watch(receipt, result => {
  if (result && result.op !== 'resume') editorKey.value++
})

// 切换和联查均保留历史页的筛选与分页。
function showJob(id) {
  if (!readable.value) return
  tab.value = 'job'
  tasks.value?.open(id)
}

// 领取页按角色查，额外的邮件号只在本地高亮。
function showClaims(row) {
  tab.value = 'claims'
  claims.value?.open(row)
}

// 使用浏览器本地时间展示预览及暂存截止时刻。
function localTime(ms) {
  return new Date(ms).toLocaleString()
}

// 目录失效时展示原始编号，不能臆测背包归属。
function bag(id) {
  const item = catalog.value.find(row => row.id === id)
  return item ? bagTypeName(item.bagType) : '背包待核对'
}

// 非安全上下文可能禁用剪贴板，保留可手工选中的编号。
async function copy(text) {
  try {
    await navigator.clipboard.writeText(text)
    message.success('已复制')
  } catch {
    message.warning('无法访问剪贴板，请手动复制编号')
  }
}

// 目录只影响新建附件，不阻断历史查询、纯通知和原单核对。
async function refreshCatalog() {
  loadingCatalog.value = true
  try {
    catalog.value = (await loadCatalog()).items
  } catch {
    catalog.value = []
  } finally {
    loadingCatalog.value = false
  }
}

// 会话变化立即卸载子页并撤销在途回调，防止旧响应恢复旧账号数据。
function closePage() {
  epoch++
  reset()
  context.value = null
  loading.value = false
  failure.value = '登录身份或目标已变化，请刷新后重新核对。未确认的写入请先对账。'
}

// 换库不清除旧目标的未决记录，换人则需要跨标签清除。
function invalidate(actual) {
  if (actual.userId !== context.value?.userId || actual.username !== context.value?.username) resetMailSession()
  else closePage()
}

// 重新进入时让路由守卫和控制台页头也同步最新账号。
function reload() {
  window.location.reload()
}

// 初始化必须以具名身份为准，不能只信任导航时缓存的角色。
async function initialize() {
  const n = ++epoch
  try {
    const actual = await fetchContext()
    if (n !== epoch) return
    const me = currentUser()
    check(me?.userId === actual.userId && me.username === actual.username && me.role === actual.role, '登录身份不一致，请刷新页面')
    context.value = actual
    tab.value = readable.value ? 'list' : 'compose'
    restore()
    if (can('gm.config.read')) refreshCatalog()
  } catch (e) {
    if (n === epoch) failure.value = e.message
  } finally {
    if (n === epoch) loading.value = false
  }
}

// 从其他标签返回后重新校验上下文，提交时仍会独立复查。
async function onVisible() {
  if (document.hidden || !context.value) return
  const n = epoch
  try {
    await recheck(context.value)
  } catch {
    if (n === epoch) closePage()
  }
}

onMounted(() => {
  window.addEventListener(MAIL_RESET, closePage)
  document.addEventListener('visibilitychange', onVisible)
  initialize()
})
onBeforeUnmount(() => {
  epoch++
  reset()
  window.removeEventListener(MAIL_RESET, closePage)
  document.removeEventListener('visibilitychange', onVisible)
})
</script>

<style scoped>
.mail, .mail-preview { overflow-wrap: anywhere; }
.mail a { color: #168456; text-decoration: none; }
.plain { white-space: pre-wrap; }
</style>
