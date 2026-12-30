// Package gmauth 是 GM 权限点与内置角色初始权限的唯一定义，HTTP、持久化与游戏服共用。
package gmauth

import (
	"regexp"
	"sort"
)

// GM 权限点常量；新增权限点加入 permissionCatalog 后自动归属内置 admin。
const (
	PermAuthMe           = "gm.me"
	PermConfigRead       = "gm.config.read"
	PermConfigReload     = "gm.config.reload"
	PermAccountRead      = "gm.account.read"
	PermPlayerRead       = "gm.player.read"
	PermBagRead          = "gm.bag.read"
	PermWorldOnline      = "gm.world.online"
	PermTimeRead         = "gm.time.read"
	PermTimeWrite        = "gm.time.write"
	PermMaintenanceRead  = "gm.maintenance.read"
	PermMaintenanceWrite = "gm.maintenance.write"
	PermBagGrant         = "gm.bag.grant"
	PermBagDeduct        = "gm.bag.deduct"
	PermPlayerKick       = "gm.player.kick"
	PermAccountBan       = "gm.account.ban"
	PermAccountUnban     = "gm.account.unban"
	PermAccountMute      = "gm.account.mute"
	PermAccountUnmute    = "gm.account.unmute"
	PermWorldNotice      = "gm.world.notice"
	PermUserManage       = "gm.user.manage"
	PermAuditRead        = "gm.audit.read"
	PermMailContext      = "mail.context"
	PermMailRead         = "mail.read"
	PermMailSend         = "mail.send"
	PermMailSendAll      = "mail.send_all"
	PermMailResume       = "mail.resume"
	PermPlayerRename     = "player.rename"
	PermPlayerRestore    = "player.restore"
	PermAccountPassword  = "account.password.reset"
	PermAccountDevices   = "account.devices.read"
	PermAccountDevicesIP = "account.devices.ip"
	PermBagClear         = "player.bag.clear"
	PermBagMove          = "player.bag.move"
	PermGiftCodeManage   = "giftcode.manage"
	PermGiftCodeExport   = "giftcode.export"
	PermSwitchRead       = "ops.switch.read"
	PermSwitchWrite      = "ops.switch.write"
)

// 角色 code：小写字母开头，由小写字母、数字和下划线组成，长度 2-32。
var roleCodePattern = regexp.MustCompile(`^[a-z][a-z0-9_]{1,31}$`)

// 目录同时驱动 API 展示和鉴权，避免两个权限清单逐渐漂移。
var permissionIndex = func() map[string]struct{} {
	m := make(map[string]struct{}, len(permissionCatalog))
	for _, item := range permissionCatalog {
		m[item.ID] = struct{}{}
	}
	return m
}()

var operatorDefaults = []string{
	PermAuthMe, PermConfigRead, PermConfigReload, PermAccountRead, PermPlayerRead, PermBagRead,
	PermWorldOnline, PermTimeRead, PermTimeWrite, PermMaintenanceRead, PermMaintenanceWrite,
	PermBagGrant, PermBagDeduct, PermPlayerKick, PermAccountBan, PermAccountUnban,
	PermAccountMute, PermAccountUnmute, PermWorldNotice, PermAuditRead,
	PermMailContext, PermMailRead, PermMailSend, PermAccountDevices, PermSwitchRead,
}

// 共享令牌只保留旧脚本依赖的接口能力，不包含 V1.0 新增写权限。
var tokenPermissions = []string{
	PermAuthMe, PermConfigRead, PermConfigReload, PermAccountRead, PermPlayerRead, PermBagRead,
	PermWorldOnline, PermTimeRead, PermTimeWrite, PermMaintenanceRead, PermMaintenanceWrite,
	PermBagGrant, PermBagDeduct, PermPlayerKick, PermAccountBan, PermAccountUnban,
	PermAccountMute, PermAccountUnmute, PermWorldNotice, PermAuditRead, PermMailRead,
}

func copyStrings(in []string) []string {
	out := make([]string, len(in))
	copy(out, in)
	return out
}

// All 返回按字典序排列的全部有效权限点副本。
func All() []string {
	out := make([]string, 0, len(permissionCatalog))
	for _, item := range permissionCatalog {
		out = append(out, item.ID)
	}
	sort.Strings(out)
	return out
}

// IsValid 判断权限点是否在目录中；目录外权限点一律拒绝。
func IsValid(perm string) bool {
	_, ok := permissionIndex[perm]
	return ok
}

// OpsTargetPermissions 列出需要玩家库目标头的操作。任一项即可查询目标，写入时仍需对应的具体权限。
func OpsTargetPermissions() []string {
	return []string{
		PermPlayerRename, PermPlayerRestore, PermAccountPassword, PermBagClear,
		PermBagMove, PermGiftCodeManage, PermSwitchWrite,
	}
}

// AdminRole 是内置超级管理员角色 code，拥有全部权限且不可修改删除。
const AdminRole = "admin"

// OperatorRole 是内置运营角色 code，默认权限行随迁移种子写入并可由管理员调整。
const OperatorRole = "operator"

// IsAdminRole 判断角色是否为拥有全量权限的内置 admin。
func IsAdminRole(role string) bool { return role == AdminRole }

// IsValidRoleCode 校验自定义或内置角色 code 格式。
func IsValidRoleCode(code string) bool { return roleCodePattern.MatchString(code) }

// AdminPermissions 返回 admin 角色的全量目录副本（新增权限点自动包含）。
func AdminPermissions() []string { return All() }

// PermissionSet 将权限点列表转换为集合，供角色权限实时计算与判定使用。
func PermissionSet(items []string) map[string]struct{} {
	out := make(map[string]struct{}, len(items))
	for _, p := range items {
		out[p] = struct{}{}
	}
	return out
}

// ShareLockStrength 返回事务内复核账号行使用的共享锁强度（MySQL 为 FOR SHARE）。
func ShareLockStrength() string { return "SHARE" }

// OperatorDefaultPermissions 返回内置 operator 的初始模板副本。
func OperatorDefaultPermissions() []string {
	out := copyStrings(operatorDefaults)
	sort.Strings(out)
	return out
}

// TokenPermissions 返回共享令牌兼容权限集合副本。
func TokenPermissions() []string {
	out := copyStrings(tokenPermissions)
	sort.Strings(out)
	return out
}

// HasTokenPermission 检查共享令牌静态兼容集合是否包含权限点。
func HasTokenPermission(perm string) bool {
	for _, p := range tokenPermissions {
		if p == perm {
			return true
		}
	}
	return false
}

// MailOpPermission 将 GM 邮件操作名映射到所需权限点，HTTP 与游戏服共用。
func MailOpPermission(op string) string {
	switch op {
	case "context":
		return PermMailContext
	case "send":
		return PermMailSend
	case "send-all":
		return PermMailSendAll
	case "resume":
		return PermMailResume
	case "job", "list", "claims", "player":
		return PermMailRead
	}
	return ""
}

// PermissionInfo 是控制台权限目录项，供角色勾选界面展示。
type PermissionInfo struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Group       string `json:"group"`
	Description string `json:"description"`
}

// permissionCatalog 为所有可授权权限点定义中文名、分组和说明。
var permissionCatalog = []PermissionInfo{
	{PermAuthMe, "查看自身身份", "基础", "访问当前登录账号信息与权限列表"},
	{PermConfigRead, "查看配置目录", "配置", "查询配表背包类型与道具名称"},
	{PermConfigReload, "热更新配置", "配置", "触发游戏节点重新加载配表"},
	{PermAccountRead, "查询账号", "账号", "按账号编号或昵称查询玩家账号"},
	{PermPlayerRead, "查询角色", "角色", "按角色编号、名称或账号查询角色"},
	{PermBagRead, "查看背包", "背包", "查询角色指定背包的物品列表"},
	{PermWorldOnline, "查看在线人数", "世界", "查询场景在线玩家数量"},
	{PermTimeRead, "查看游戏时间", "世界", "查看当前时间偏置"},
	{PermTimeWrite, "调整游戏时间", "世界", "设置游戏时间偏置"},
	{PermMaintenanceRead, "查看维护状态", "世界", "查看服务器维护开关与原因"},
	{PermMaintenanceWrite, "设置维护状态", "世界", "开启或关闭服务器维护"},
	{PermBagGrant, "发放道具", "背包", "向角色背包发放道具"},
	{PermBagDeduct, "扣除道具", "背包", "从角色背包扣除指定道具或槽位"},
	{PermPlayerKick, "踢出角色", "角色", "强制角色下线"},
	{PermAccountBan, "封禁账号", "账号", "封禁玩家账号"},
	{PermAccountUnban, "解封账号", "账号", "解除玩家账号封禁"},
	{PermAccountMute, "禁言账号", "账号", "禁言玩家账号"},
	{PermAccountUnmute, "解除禁言", "账号", "解除玩家账号禁言"},
	{PermWorldNotice, "发布公告", "世界", "向场景发布世界公告"},
	{PermUserManage, "管理后台账号", "管理", "查看 GM 后台账号与角色，写操作仅限内置管理员"},
	{PermAuditRead, "查看操作审计", "审计", "查询 GM 操作审计日志"},
	{PermMailContext, "查看邮件上下文", "邮件", "获取当前玩家库邮件操作上下文"},
	{PermMailRead, "查看邮件记录", "邮件", "查询邮件、任务进度与领取记录"},
	{PermMailSend, "发放单封邮件", "邮件", "向单个角色发送 GM 邮件"},
	{PermMailSendAll, "发放全服邮件", "邮件", "创建全服邮件投递任务"},
	{PermMailResume, "恢复邮件任务", "邮件", "恢复已暂停的全服邮件任务"},
	{PermPlayerRename, "角色改名", "角色", "修改角色名称"},
	{PermPlayerRestore, "恢复角色", "角色", "恢复已软删除的角色"},
	{PermAccountPassword, "重置玩家密码", "账号", "重置玩家账号登录密码并吊销令牌"},
	{PermAccountDevices, "查看设备会话", "设备", "查询玩家账号的登录设备记录"},
	{PermAccountDevicesIP, "查看完整设备 IP", "设备", "在设备会话列表中查看完整客户端 IP"},
	{PermBagClear, "清空背包", "背包", "二次确认后清空角色指定背包"},
	{PermBagMove, "调整背包槽位", "背包", "二次确认后移动或交换背包槽位"},
	{PermGiftCodeManage, "管理礼包码", "礼包码", "创建、查看、停用礼包码批次与兑换码"},
	{PermGiftCodeExport, "导出礼包码", "礼包码", "导出礼包码明文"},
	{PermSwitchRead, "查看活动开关", "活动开关", "查询活动开关配置与生效状态"},
	{PermSwitchWrite, "修改活动开关", "活动开关", "创建或更新活动开关"},
}

// Catalog 返回权限目录副本，顺序与常量定义一致。
func Catalog() []PermissionInfo {
	out := make([]PermissionInfo, len(permissionCatalog))
	copy(out, permissionCatalog)
	return out
}
