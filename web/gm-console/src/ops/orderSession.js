import { watch } from 'vue'
import { sessionUnavailable } from '../auth.js'

// 暂不可核实时只撤下展示并取消交互。保留最后核实的身份与授权范围用于比较，绝不用于放行。
// 退出、身份或权限集合有变化时销毁原单，包含先暂停再退出、跨标签清理和连续故障。
export function watchOrderSession(readUser, onChange) {
  const scope = () => {
    const user = readUser()
    if (!user) return sessionUnavailable() ? undefined : null
    return JSON.stringify([user.userId, user.username, user.role, [...user.permissions].sort()])
  }
  let verified = scope()
  return watch(scope, next => {
    const discard = next !== undefined && (next === null || next !== verified)
    if (next !== undefined) verified = next
    onChange(discard)
  }, { flush: 'sync' })
}
