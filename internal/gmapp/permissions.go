package gmapp

import (
	"context"
	"maps"
	"slices"

	"github.com/example/mmo-server/internal/gmauth"
	"github.com/example/mmo-server/internal/persistence"
)

// 权限点常量统一引用 internal/gmauth，HTTP 层不再维护副本。
const (
	PermAuthMe           = gmauth.PermAuthMe
	PermConfigRead       = gmauth.PermConfigRead
	PermConfigReload     = gmauth.PermConfigReload
	PermAccountRead      = gmauth.PermAccountRead
	PermPlayerRead       = gmauth.PermPlayerRead
	PermBagRead          = gmauth.PermBagRead
	PermWorldOnline      = gmauth.PermWorldOnline
	PermTimeRead         = gmauth.PermTimeRead
	PermTimeWrite        = gmauth.PermTimeWrite
	PermMaintenanceRead  = gmauth.PermMaintenanceRead
	PermMaintenanceWrite = gmauth.PermMaintenanceWrite
	PermBagGrant         = gmauth.PermBagGrant
	PermBagDeduct        = gmauth.PermBagDeduct
	PermPlayerKick       = gmauth.PermPlayerKick
	PermAccountBan       = gmauth.PermAccountBan
	PermAccountUnban     = gmauth.PermAccountUnban
	PermAccountMute      = gmauth.PermAccountMute
	PermAccountUnmute    = gmauth.PermAccountUnmute
	PermWorldNotice      = gmauth.PermWorldNotice
	PermUserManage       = gmauth.PermUserManage
	PermAuditRead        = gmauth.PermAuditRead
	PermMailContext      = gmauth.PermMailContext
	PermMailRead         = gmauth.PermMailRead
	PermMailSend         = gmauth.PermMailSend
	PermMailSendAll      = gmauth.PermMailSendAll
	PermMailResume       = gmauth.PermMailResume
	PermPlayerRename     = gmauth.PermPlayerRename
	PermPlayerRestore    = gmauth.PermPlayerRestore
	PermAccountPassword  = gmauth.PermAccountPassword
	PermAccountDevices   = gmauth.PermAccountDevices
	PermAccountDevicesIP = gmauth.PermAccountDevicesIP
	PermBagClear         = gmauth.PermBagClear
	PermBagMove          = gmauth.PermBagMove
	PermGiftCodeManage   = gmauth.PermGiftCodeManage
	PermGiftCodeExport   = gmauth.PermGiftCodeExport
	PermSwitchRead       = gmauth.PermSwitchRead
	PermSwitchWrite      = gmauth.PermSwitchWrite
)

// permissionsFor 令牌永远使用静态兼容集合，具名账号每次按库内角色取权。
func permissionsFor(ctx context.Context, id Identity) (map[string]struct{}, error) {
	if id.Token {
		return gmauth.PermissionSet(gmauth.TokenPermissions()), nil
	}
	return persistence.LoadGMRolePermissions(ctx, id.Role)
}

// hasPermission 只接受目录内的权限点，拒绝空权限。
func hasPermission(perms map[string]struct{}, perm string) bool {
	_, ok := perms[perm]
	return ok && gmauth.IsValid(perm)
}

// sortedPermissions 使控制台返回的权限顺序稳定。
func sortedPermissions(perms map[string]struct{}) []string { return slices.Sorted(maps.Keys(perms)) }
