import { onScopeDispose, ref, shallowRef, watch } from 'vue'
import { currentUser, fetchMe } from '../auth.js'
import { watchOrderSession } from './orderSession.js'
import { apiFetch } from '../api.js'
import { getOpsContext, newOpsRequestId, postOps } from './client.js'
import { check, id, needsOpsTarget, OpsError, response, retainOrder, sameTarget } from './bagGiftSwitch.js'

// 只在本标签内存保留未决请求，切换路由仍能核对。禁止在这里保存响应或导出明码。
const pending = new Map()

// 即使页面已经卸载，也要区分暂时挂起和明确退出，后者一并销毁所有区域的原单。
watchOrderSession(currentUser, discard => {
  if (discard) pending.clear()
})

// 写入快照只包含原始参数、目标和编号，嵌套的奖励数组也不能在重试前被改写。
function freezeOrder(value) {
  if (value && typeof value === 'object') {
    for (const child of Object.values(value)) freezeOrder(child)
    Object.freeze(value)
  }
  return value
}

// 管理查询及明码下载不使用浏览器缓存，网络超时后允许主动重查。
export async function readOps(path, signal) {
  return response(await apiFetch(path, {
    method: 'GET', cache: 'no-store', signal: AbortSignal.any([signal, AbortSignal.timeout(15000)]),
  }))
}

// 三个页面共用一次只能处理一单的提交逻辑，所有展示内容和写参数均来自同一份快照。
export function useBoundOps(area, clearPage) {
  const busy = ref(false)
  const error = ref('')
  const success = ref('')
  const originalOrder = () => currentUser() ? pending.get(area) || null : null
  const order = shallowRef(originalOrder())
  let disposed = false
  let generation = 0
  let controller

  // 不允许旧账号的在途响应更新新账号的页面，也不沿用原账号的编辑内容。
  watch(currentUser, () => {
    generation++
    controller?.abort()
    busy.value = false
    error.value = success.value = ''
    order.value = originalOrder()
    clearPage()
  }, { flush: 'sync' })
  onScopeDispose(() => {
    disposed = true
    generation++
    controller?.abort()
    order.value = null
  })

  // 请求前、取回上下文后及业务回包后分别校验权限。目标变更作废未提交的预览。
  async function run(permission, work, expected = null, submitting = false) {
    if (disposed || !currentUser() || busy.value || (order.value && !submitting)) return
    const seq = generation
    const live = () => seq === generation && !!currentUser()?.permissions?.includes(permission)
    error.value = success.value = ''
    busy.value = true
    controller = new AbortController()
    const { signal } = controller
    try {
      check(live(), '无此操作权限')
      const user = currentUser()
      // 原单重试和首次确认都要核对 /me，再校验旧操作上下文，期间撤权或切人立即停止。
      if (submitting && (await fetchMe(user) !== user || !live())) return
      const userId = id(user.userId, '操作人 ID')
      // 先按权限决定是否需要写入目标，拒绝或取不到目标时绝不改走无目标分支。
      const bound = submitting || needsOpsTarget(permission, user.permissions)
      const ctx = bound ? await getOpsContext(signal) : null
      if (!live()) return
      if ((bound && ctx?.userId !== userId) || (expected && !sameTarget(expected, ctx))) {
        if (!order.value?.pending) order.value = null
        clearPage()
        throw new OpsError('操作人、路由或目标已变化，请回到原目标核对或重新预览')
      }
      await work(ctx, live, signal)
    } catch (e) {
      if (seq === generation) {
        // 无权限后撤下旧列表和确认草稿。已发送的未决单不能靠再次授权自动重发。
        if (e?._http === 403 || e?.code === 40032) {
          if (!order.value?.pending) order.value = null
          clearPage()
        }
        error.value = e instanceof OpsError ? e.message : e?._http === 403 ? '无操作权限' : '请求失败，请检查连接、权限和当前操作目标'
      }
    } finally {
      if (seq === generation) busy.value = false
    }
  }

  // 凭证只生成一次。复制表单中的道具数组等可变值，禁止后续修改影响重放。
  function stage(perm, path, ctx, body, title, global = true) {
    check(!disposed && !order.value && !pending.has(area) && currentUser()?.permissions?.includes(perm), '无权限或存在待核对的原单')
    check(ctx && ctx.userId === currentUser().userId, '缺少当前账号的操作目标，请重试')
    const requestId = newOpsRequestId(ctx, global)
    order.value = freezeOrder({ perm, path, ctx: { ...ctx }, body: structuredClone({ ...body, requestId }), title })
  }

  // 取消只适用于尚未发出的确认单。
  function cancel() {
    if (busy.value || order.value?.pending) return
    order.value = null
    error.value = success.value = ''
  }

  // 提交前重新读取目标。写入后只有可信回执或首次明确拒绝才释放原单。
  async function submit(accept, reject, beforeSend) {
    const original = order.value
    if (!original || busy.value) return
    await run(original.perm, async (_, live, signal) => {
      if (!original.pending) beforeSend?.(original)
      const sent = Object.freeze({ ...original, pending: true })
      pending.set(area, sent)
      order.value = sent
      try {
        const result = await postOps(sent.path, sent.body, sent.ctx, signal)
        if (!live()) return
        response(result)
        if (result.requestId != null) check(result.requestId === sent.body.requestId)
        const message = accept(result, sent)
        pending.delete(area)
        order.value = null
        success.value = message
      } catch (e) {
        if (!live()) return
        if (retainOrder(e, original.pending)) {
          const hint = e instanceof OpsError ? e.message + '。' : ''
          throw new OpsError(hint + '结果未核实，仅可使用下方原操作号重试')
        }
        pending.delete(area)
        order.value = null
        reject?.(e.code, sent)
        throw e
      }
    }, original.ctx, true)
  }

  return { busy, error, success, order, run, stage, cancel, submit }
}
