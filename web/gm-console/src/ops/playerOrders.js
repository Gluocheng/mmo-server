import { computed, ref, shallowRef } from 'vue'
import { currentUser, fetchMe } from '../auth.js'
import { watchOrderSession } from './orderSession.js'
import { getOpsContext, postOps } from './client.js'
import {
  bindPlayerOrder, playerActions, playerDraft, playerIdentity, playerOutcome, playerPassword, revokeOrder,
} from './player.js'

// 只在内存中校验重试时重新输入的原密码。安全上下文使用加盐摘要，内网 HTTP 无 Web Crypto 时
// 暂留可清零的私有字节，绝不放入响应式对象、预览、回执、浏览器存储或日志。
async function passwordCheck(requestId, password) {
  const bytes = new TextEncoder().encode(requestId + '\0' + password)
  if (!globalThis.crypto?.subtle) return bytes
  try {
    return new Uint8Array(await crypto.subtle.digest('SHA-256', bytes))
  } finally {
    bytes.fill(0)
  }
}

// 同一时间只允许一份待确认的写操作。原单超时后即使后续请求被拒绝也不可释放原单。
export function createPlayerOrders(readUser, context = getOpsContext, post = postOps, verify = fetchMe) {
  const preview = shallowRef(null)
  const pending = shallowRef(null)
  const receipt = shallowRef(null)
  const busy = ref(false)
  const error = ref('')
  const invalid = ref(false)
  let controller
  let proof

  // 核对结束、注销或切换身份后立即释放待处理参数。
  function resolve() {
    pending.value = null
    proof?.fill(0)
    proof = null
  }

  // 页面离开时取消等待，已经发出的单仍留在本标签内存里，返回后只能按原参数重试。
  function detach() {
    controller?.abort()
    controller = null
    preview.value = receipt.value = null
    busy.value = false
    error.value = ''
  }

  // 失效后的旧权限不能继续使用，直到取得新的已核实身份。
  function reset(blocked = false) {
    detach()
    resolve()
    invalid.value = blocked
  }
  watchOrderSession(readUser, discard => {
    detach()
    if (discard) resolve()
    invalid.value = !readUser()
  })

  // 首次预览和实际提交都要复核身份，目标漂移时禁止用新上下文覆盖原值。
  async function recheck(token, action, original) {
    let ctx
    try {
      // 复核原单和最终写入前重新读取实时权限，不能仅凭上下文里的账号编号放行。
      const owner = readUser()
      if (original && (await verify(owner) !== owner || token !== controller)) return
      ctx = await context(token.signal)
    } catch (failure) {
      if (token !== controller) return
      if (failure?._http === 401 || failure?.code === 40029) {
        reset(true)
        return
      }
      throw new Error(failure?._http === 403 ? '无权获取操作上下文' : '无法核实操作上下文，请稍后重试')
    }
    if (token !== controller) return
    const user = readUser()
    if (ctx.userId !== user?.userId || !user?.permissions?.includes(action.permission) ||
      (original && (original.ctx.userId !== user.userId || original.username !== user.username ||
        original.role !== user.role))) {
      reset(true)
      return
    }
    if (original && (original.ctx.route !== ctx.route || original.ctx.targetId !== ctx.targetId)) {
      throw new Error('游戏节点或玩家库已变化，操作已停止，请回到原目标核对')
    }
    return ctx
  }

  // 初次预览冻结非机密字段。复核只能取内存里的原单，调用方无法提交替代参数。
  async function review(key, form) {
    const original = pending.value?.order
    if (!readUser() || busy.value || preview.value || invalid.value || (original ? key : !key)) return
    const action = playerActions.find(item => item.key === (original?.key || key))
    const user = readUser()
    if (!action?.path || !playerIdentity(user) || !user.permissions.includes(action.permission)) {
      error.value = '请重新核实登录身份和操作权限'
      return
    }
    const token = controller = new AbortController()
    busy.value = true
    error.value = ''
    receipt.value = null
    try {
      const draft = original ? null : playerDraft(key, form)
      const ctx = await recheck(token, action, original)
      if (token !== controller || !ctx) return
      preview.value = original || bindPlayerOrder(action, draft, user, ctx)
    } catch (failure) {
      if (token !== controller) return
      error.value = failure.message
    } finally {
      if (token === controller) busy.value = false
    }
  }

  // 只允许按确认页上的原始快照执行一次，密码由确认页单独传入，校验后不保留表单。
  async function submit(first = '', second = '') {
    const order = preview.value
    if (!order || busy.value || invalid.value) return
    const action = playerActions.find(item => item.key === order.key)
    if (!readUser()?.permissions?.includes(action.permission)) {
      reset(true)
      return
    }
    const token = controller = new AbortController()
    const retry = pending.value
    busy.value = true
    error.value = ''
    let attempted = false
    let check
    const body = { ...order.body }
    try {
      if (order.key === 'reset') {
        body.newPassword = playerPassword(first, second, body.reason)
        first = second = ''
        check = await passwordCheck(body.requestId, body.newPassword)
        if (token !== controller) return
        if (proof && (check.length !== proof.length || !check.every((byte, index) => byte === proof[index]))) {
          throw new Error('与原单密码不一致，请重新输入原密码')
        }
      }
      const ctx = await recheck(token, action, order)
      if (token !== controller || !ctx) return
      if (!proof && check) {
        proof = check
        check = null
      }
      attempted = true
      pending.value = retry || { order, message: '请求已发出，尚未核实回执' }
      const result = await post(order.path, body, order.ctx, token.signal)
      if (token !== controller) return
      const outcome = playerOutcome(order, result)
      preview.value = null
      if (outcome.state === 'expired') {
        reset(true)
      } else if (outcome.state === 'done') {
        resolve()
        receipt.value = { requestId: order.body.requestId, message: outcome.message }
      } else if (outcome.state === 'revoke') {
        resolve()
        pending.value = { order: revokeOrder(order), revoke: true, message: '请按原操作号重试吊销，无需再次修改密码（40089）' }
      } else if (outcome.state === 'rejected' && !retry) {
        resolve()
        error.value = outcome.message
      } else {
        pending.value = { ...pending.value, message: outcome.message }
      }
    } catch (failure) {
      if (token !== controller) return
      if (attempted) {
        preview.value = null
        pending.value = { ...pending.value, message: '网络中断或超时，未收到可核实的回执' }
      } else {
        error.value = failure.message
      }
    } finally {
      delete body.newPassword
      check?.fill(0)
      if (token === controller) busy.value = false
    }
  }

  // 取消确认不等于取消已经发出的原单。
  function cancel() {
    if (busy.value) return
    preview.value = null
    error.value = ''
  }

  // 原单及重试证明只保留在本标签内存。身份未核实时，组件无法读取原单。
  const visible = computed(() => readUser() ? pending.value : null)
  return { preview, pending: visible, receipt, busy, error, invalid, review, submit, cancel, reset, detach }
}

// 控制台切换路由时会卸载页面，保留本标签待核对操作直到完成或身份改变。
export const playerOrders = createPlayerOrders(currentUser)
