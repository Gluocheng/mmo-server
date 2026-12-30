// 与后端角色编码规则一致，角色名不能代替任何可配置权限。
export function validRole(role) {
  return typeof role === 'string' && /^[a-z][a-z0-9_]{1,31}$/.test(role)
}

// 共享菜单与路由规则。多种独立操作可进入同一页面，页面内仍需逐项判断。
export const pagePermissions = {
  '/': ['gm.me'],
  '/account': ['gm.account.read', 'gm.account.ban', 'gm.account.unban', 'gm.account.mute', 'gm.account.unmute'],
  '/player': ['gm.player.read'],
  '/player-ops': ['player.rename', 'player.restore', 'account.password.reset', 'account.devices.read'],
  '/bag': ['gm.bag.read'],
  '/bag-ops': ['player.bag.clear', 'player.bag.move'],
  '/grant': ['gm.bag.grant'],
  '/deduct': ['gm.bag.deduct'],
  '/kick': ['gm.player.kick'],
  '/online': ['gm.world.online'],
  '/notice': ['gm.world.notice'],
  '/mail': ['mail.context'],
  '/time': ['gm.time.read', 'gm.time.write'],
  '/maintenance': ['gm.maintenance.read', 'gm.maintenance.write'],
  '/reload': ['gm.config.reload'],
  '/logs': ['gm.audit.read'],
  '/users': ['gm.user.manage'],
  '/gift-codes': ['giftcode.manage', 'giftcode.export'],
  '/switches': ['ops.switch.read', 'ops.switch.write'],
}

// 未登记页面和缺失权限默认关闭，不能用空数组开启全部菜单。
export function canVisit(user, path) {
  const permissions = user?.permissions
  return Array.isArray(permissions) && permissions.includes('gm.me') &&
    !!pagePermissions[path]?.some(p => permissions.includes(p))
}

// 始终比较十进制编号、用户名和角色，不能只凭显示名判断同一账号。
export function sameIdentity(a, b) {
  return !!a?.userId && a.userId === b?.userId && a.username === b.username && a.role === b.role
}
