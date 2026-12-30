import { validRole } from './access.js'

// 目录按接口顺序分组，未知或重复的权限点不能产生可勾选项。
export function groupPermissions(catalog) {
  const groups = new Map()
  const ids = new Set()
  for (const item of catalog) {
    if (!item?.id || !item.group || !item.name || ids.has(item.id)) throw new Error('权限目录不完整')
    ids.add(item.id)
    if (!groups.has(item.group)) groups.set(item.group, [])
    groups.get(item.group).push(item)
  }
  if (!ids.has('gm.me')) throw new Error('权限目录缺少 gm.me')
  return Array.from(groups, ([name, entries]) => ({ name, entries }))
}

// 编辑时绝不修改编码或内置名称。缺失权限集合不当作主动清空。
export function roleChange(original, draft, catalog) {
  if (original?.code === 'admin' || (original && draft.code !== original.code)) throw new Error('不能修改此角色')
  if (!original && ['admin', 'operator'].includes(draft.code)) throw new Error('不能使用内置角色编码')
  if (!validRole(draft.code)) throw new Error('编码须以小写字母开头，限小写字母、数字和下划线，共 2 至 32 位')
  const name = draft.name.trim()
  if (!name || [...name].length > 64) throw new Error('名称须为 1 至 64 字')
  if (original?.isBuiltin && name !== original.name) throw new Error('不可修改内置角色名称')
  const allowed = new Set(catalog.map(p => p.id))
  if (!Array.isArray(draft.permissions) || draft.permissions.some(p => !allowed.has(p))) throw new Error('请重新核对权限目录')
  const permissions = [...new Set(draft.permissions)].sort()
  const before = original?.permissions ?? []
  const added = permissions.filter(p => !before.includes(p))
  const removed = before.filter(p => !permissions.includes(p))
  const body = { permissions }
  if (!original) body.code = draft.code
  if (!original?.isBuiltin) body.name = name
  return {
    title: original ? '更新角色' : '创建角色',
    path: original ? '/gm/roles/' + original.code : '/gm/roles',
    method: original ? 'PUT' : 'POST',
    body,
    detail: `${name}（${draft.code}） · ${permissions.length} 项权限。保存后所有绑定账号的下一次请求即生效。` +
      (added.length ? '\n授予 ' + added.join('、') : '') +
      (removed.length ? '\n撤销 ' + removed.join('、') : '') +
      (permissions.includes('gm.me') ? '' : '\n警告：' + (permissions.length ? '' : '全部权限将被撤销。') + '绑定账号将无法进入控制台。'),
  }
}
