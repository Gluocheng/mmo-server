import { h, onBeforeUnmount, ref } from 'vue'
import { NInput, useDialog } from 'naive-ui'
import { apiFetch } from '../api.js'
import { can, currentUser, fetchMe, isAdmin } from '../auth.js'
import { encodeWrite, writeError } from './writeModel.js'

// 老接口与管理接口没有业务回执。冻结确认参数、禁止连点，未知结果不自动重试。
export function useConfirmedWrite() {
  const dialog = useDialog()
  const error = ref('')
  const ok = ref('')
  const busy = ref(false)
  let active = true
  let unconfirmed = false
  let modal
  onBeforeUnmount(() => {
    active = false
    modal?.destroy()
  })

  // 二次确认只展示非敏感摘要，密码和原始请求体均不写入浏览器存储。
  function confirmWrite({ title, detail, permission, path, body, method = 'POST', admin = false, success }) {
    if (busy.value || !active) return
    if (unconfirmed) {
      error.value = '上次操作结果不明，请先核对账号、目标或操作记录后刷新页面。'
      return
    }
    error.value = ok.value = ''
    const owner = currentUser()
    const allowed = () => owner && currentUser() === owner && can(permission) && (!admin || isAdmin())
    if (!allowed()) {
      error.value = '当前账号没有操作权限'
      return
    }
    // 先校验并复制，避免在二次确认期间读取变化中的表单。
    const frozen = JSON.parse(JSON.stringify(body))
    encodeWrite(frozen)
    const reason = ref('')
    const hint = ref('')
    let submitting = false
    busy.value = true
    modal = dialog.warning({
      title: '确认' + title,
      content: () => h('div', { style: 'overflow-wrap:anywhere;white-space:pre-wrap' }, [
        h('p', '操作者 ' + owner.username + ' · ' + owner.userId),
        h('p', detail),
        h(NInput, {
          type: 'textarea', placeholder: '操作原因（必填，最多 256 字，请勿填写密码或凭证）',
          value: reason.value, disabled: submitting, autosize: { minRows: 2, maxRows: 5 },
          'onUpdate:value': v => { reason.value = v; hint.value = '' },
        }),
        h('p', { role: 'alert', style: 'color:#b42318' }, hint.value),
      ]),
      positiveText: '确认' + title, negativeText: '取消',
      maskClosable: false, closeOnEsc: false, closable: false,
      onNegativeClick: () => !submitting,
      onAfterLeave: () => { busy.value = false; modal = null },
      onPositiveClick: async () => {
        if (submitting || !active || !allowed()) return false
        const text = reason.value.trim()
        if (!text || [...text].length > 256 || (frozen.password && text.includes(frozen.password))) {
          hint.value = '请填写 1 至 256 字的原因，不可包含密码'
          return false
        }
        submitting = true
        modal.loading = true
        modal.negativeButtonProps = { disabled: true }
        const payload = encodeWrite({ ...frozen, reason: text })
        try {
          const actual = await fetchMe(owner)
          if (!active || owner !== actual || !allowed()) {
            error.value = '身份或权限已变化，未提交，请刷新后核对。'
            return
          }
          const result = await apiFetch(path, { method, body: payload })
          if (!active || !allowed()) return
          if (result._http >= 500 || result.code < 0) throw new Error()
          if (result._http !== 200 || result.code !== 0) {
            error.value = writeError(result)
            return
          }
          ok.value = title + '成功'
          success?.(result)
        } catch {
          if (!active || !allowed()) return
          unconfirmed = true
          error.value = '结果无法确认。请先核对目标状态与操作记录，不要重复提交。'
        }
      },
    })
  }

  return { busy, error, ok, confirmWrite }
}
