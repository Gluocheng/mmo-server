import { shallowRef, ref } from 'vue'
import { canMail, check, CONFIRM_ALL, sameScope } from './model.js'
import { fetchContext, fetchJob, newOrder, needsReview, postOrder } from './service.js'
import { clearOrder, loadOrder, MAX_AGE, storeOrder } from './session.js'

// 三种写入共用同一状态机。未决单只允许复核原请求，不能编辑或换号。
export function useOrders(context, invalidate, showJob) {
  const preview = shallowRef(null)
  const pending = shallowRef(null)
  const receipt = shallowRef(null)
  const confirmation = ref('')
  const busy = ref(false)
  const error = ref('')
  const retrying = ref(false)
  const blocked = ref(false)
  let generation = 0
  let expiry

  // 清空视图并废弃在途回调。离开路由保留未决单，退出登录另由会话层清除。
  function reset() {
    generation++
    clearTimeout(expiry)
    preview.value = pending.value = receipt.value = null
    error.value = confirmation.value = ''
    busy.value = blocked.value = retrying.value = false
  }

  // 到期只移除业务载荷，提示人工核对，不能把超时当成明确失败。
  function remember(order) {
    pending.value = order
    clearTimeout(expiry)
    if (!order) return
    expiry = setTimeout(() => {
      preview.value = pending.value = null
      clearOrder()
      error.value = '暂存已到期，请人工核对原请求号 ' + order.body.requestId
    }, Math.max(0, order.deadline - Date.now()))
  }

  // 只有在具名账号和目标均核实后才可解析、展示原单。
  function restore() {
    try {
      remember(loadOrder(context.value))
    } catch (e) {
      blocked.value = true
      error.value = e.message
    }
  }

  // 前后两次核对只能验证同一绑定，不能用最新结果替换旧预览。
  async function recheck(binding) {
    const n = generation
    const actual = await fetchContext(binding)
    check(n === generation && context.value === binding, '预览已失效')
    if (!sameScope(binding, actual) || actual.maxItems !== binding.maxItems) {
      invalidate(actual)
      throw new Error('当前账号、权限或目标已变化，请重新核对')
    }
    return actual
  }

  // 先复制表单再发起异步校验，防止等待期间修改影响送审内容。
  async function review(draft) {
    if (busy.value || blocked.value || preview.value || !context.value) return
    const retry = !draft
    if (retry !== !!pending.value) return
    const n = generation
    busy.value = true
    error.value = confirmation.value = ''
    receipt.value = null
    try {
      const order = retry ? pending.value : newOrder(context.value, draft)
      const verified = await recheck(context.value)
      check(canMail(verified, order.op), '权限已变化，请先核对原单')
      check(!retry || order.deadline > Date.now(), '原单已过期，请人工核对')
      retrying.value = retry
      preview.value = order
    } catch (e) {
      if (n === generation) error.value = e.message
    } finally {
      if (n === generation) busy.value = false
    }
  }

  // 只有主动点击确认才进入本函数。首轮恢复必须仍处于同一暂停轮次。
  async function submit() {
    const order = preview.value
    if (!order || busy.value || !context.value || blocked.value) return
    if (order.op === 'send-all' && confirmation.value !== CONFIRM_ALL) return
    const n = generation
    const retry = retrying.value
    const resume = order.op === 'resume'
    let attempted = false
    busy.value = true
    error.value = ''
    try {
      const actual = await recheck(context.value)
      check(canMail(actual, order.op), '权限已变化，已取消提交')
      if (resume) {
        const live = await fetchJob(order.body.jobId, actual)
        // 重试仅重放旧凭证，原版本绝不自动改成新一轮暂停版本。
        const samePause = live.status === 'paused' && live.pauseVersion === order.body.pauseVersion
        check(live.mailId === order.job.mailId && (retry || samePause),
          '任务状态或暂停版本变化，已取消提交，请重新核查')
      }
      if (n !== generation) return
      if (retry) {
        const cached = loadOrder(actual)
        check(cached?.body.requestId === order.body.requestId && order.deadline > Date.now(),
          '原单暂存失效，请人工核对')
      } else {
        order.deadline = Date.now() + MAX_AGE
        storeOrder(order)
        remember(order)
      }
      attempted = true
      const result = await postOrder(order, actual)
      if (n !== generation) return
      clearOrder()
      remember(null)
      receipt.value = {
        op: order.op, requestId: order.body.requestId, mailId: result.mailId,
        playerMailId: result.playerMailId, playerId: order.body.playerId, jobId: result.jobId,
      }
      if (order.op === 'send-all' && canMail(actual, 'read')) showJob(result.jobId)
    } catch (e) {
      if (n !== generation) return
      if (attempted && !needsReview(retry, e)) {
        clearOrder()
        remember(null)
      }
      error.value = e.message
    } finally {
      if (n === generation) {
        preview.value = null
        confirmation.value = ''
        busy.value = false
        // 成功、冲突和旧回执都不得覆盖最新进度。
        if (resume) showJob(order.body.jobId)
      }
    }
  }

  return { preview, pending, receipt, confirmation, busy, error, retrying, blocked,
    review, submit, recheck, restore, reset }
}
