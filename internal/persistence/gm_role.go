package persistence

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/example/mmo-server/internal/gmauth"
	"github.com/example/mmo-server/internal/persistence/model"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

var (
	ErrGMRoleNotFound     = errors.New("gm role not found")
	ErrGMRoleExists       = errors.New("gm role exists")
	ErrGMRoleBuiltin      = errors.New("builtin gm role cannot be changed")
	ErrGMRoleInUse        = errors.New("gm role in use")
	ErrGMRoleInvalid      = errors.New("invalid gm role")
	ErrGMRolePermInvalid  = errors.New("invalid gm permission")
	ErrGMRoleForbidden    = errors.New("gm role operation forbidden")
	ErrGMRoleNameInvalid  = errors.New("invalid gm role name")
	ErrGMRoleReasonNeeded = errors.New("reason required")
)

// GMRoleView 是角色列表视图；admin 的 permissions 为目录全量，其他角色为已勾选权限点。
type GMRoleView struct {
	Code            string   `json:"code"`
	Name            string   `json:"name"`
	IsBuiltin       bool     `json:"isBuiltin"`
	Permissions     []string `json:"permissions"`
	PermissionCount int      `json:"permissionCount"`
	UpdatedBy       string   `json:"updatedBy,omitempty"`
	UpdatedAtUnix   int64    `json:"updatedAtUnix,omitempty"`
	CreatedAtUnix   int64    `json:"createdAtUnix,omitempty"`
}

// normalizeRolePerms 仅接受目录项并排序去重，便于回显及审计。
func normalizeRolePerms(perms []string) ([]string, error) {
	seen := make(map[string]struct{}, len(perms))
	out := make([]string, 0, len(perms))
	for _, p := range perms {
		if !gmauth.IsValid(p) {
			return nil, ErrGMRolePermInvalid
		}
		if _, ok := seen[p]; ok {
			continue
		}
		seen[p] = struct{}{}
		out = append(out, p)
	}
	sort.Strings(out)
	return out, nil
}

// normalizeRoleName 以数据库字符数限制检查显示名。
func normalizeRoleName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" || len([]rune(name)) > 64 {
		return "", ErrGMRoleNameInvalid
	}
	return name, nil
}

// lockGMAdmin 用不可删除的内置角色行串行化所有账号管理与改绑操作。
// 即使是两个不同的 admin 并发禁用或降级，也在取得同一把锁后复核当前账号。
func lockGMAdmin(tx *gorm.DB) error {
	row, err := findGMRole(tx, gmauth.AdminRole, "UPDATE")
	if err != nil {
		return err
	}
	if row == nil {
		return ErrGMRoleForbidden
	}
	return nil
}

// gmUserForUpdate 锁定目标用户，避免离开事务之后再根据旧角色作决策。
func gmUserForUpdate(tx *gorm.DB, id int64) (*model.GMUser, error) {
	if id < 1 {
		return nil, ErrGMUserNotFound
	}
	var u model.GMUser
	err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&u, id).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, ErrGMUserNotFound
	}
	if err != nil {
		return nil, err
	}
	return &u, nil
}

// protectLastGMAdmin 在持有内置 admin 行锁时检查其他有效管理员；必须用当前读，不能数旧快照。
func protectLastGMAdmin(tx *gorm.DB, u *model.GMUser) error {
	if u.Disabled || u.Role != gmauth.AdminRole {
		return nil
	}
	var other model.GMUser
	err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Select("id").
		Where("role = ? AND HEX(role) = HEX(?) AND disabled = ? AND id <> ?", gmauth.AdminRole, gmauth.AdminRole, false, u.ID).Take(&other).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return ErrGMLastAdmin
	}
	return err
}

// gmAdminWrite 统一复核具名管理员、执行管理写并同事务留痕。失败回滚后由 HTTP 层独立记录脱敏拒绝。
// 调用方只返回结构化目标摘要，不向日志传入请求正文、密码或客户端指定的操作人。
func gmAdminWrite(ctx context.Context, actor GMSession, action, reason string, apply func(*gorm.DB) (string, error)) error {
	if actor.UserID <= 0 || actor.Username == "" || actor.Role != gmauth.AdminRole {
		return ErrGMRoleForbidden
	}
	reason = strings.TrimSpace(reason)
	if reason == "" || len([]rune(reason)) > 256 {
		return ErrGMRoleReasonNeeded
	}
	return WithinTx(ctx, func(tc context.Context) error {
		tx := DBFromContext(tc)
		if err := lockGMAdmin(tx); err != nil {
			return err
		}
		u, err := gmUserForUpdate(tx, actor.UserID)
		if errors.Is(err, ErrGMUserNotFound) {
			return ErrGMRoleForbidden
		}
		if err != nil {
			return err
		}
		if !actor.matchesUser(u) {
			return ErrGMRoleForbidden
		}
		detail, err := apply(tx)
		if err != nil {
			return err
		}
		detail = fmt.Sprintf("actorId=%d reason=%q %s", u.ID, reason, detail)
		if len([]rune(detail)) > 1024 {
			detail = string([]rune(detail)[:1024])
		}
		return tx.Create(&model.GMOpLog{Operator: u.Username, Action: action, Detail: detail}).Error
	})
}

// gmRoleView 统一角色列表与写入响应，空权限始终输出空数组。
func gmRoleView(row model.GMRole, perms []string) GMRoleView {
	if perms == nil {
		perms = []string{}
	}
	return GMRoleView{Code: row.Code, Name: row.Name, IsBuiltin: row.IsBuiltin,
		Permissions: perms, PermissionCount: len(perms), UpdatedBy: row.UpdatedBy,
		UpdatedAtUnix: row.UpdatedAt.Unix(), CreatedAtUnix: row.CreatedAt.Unix()}
}

// ListGMRoles 批量读取角色和权限行，按内置优先、编码排序。
func ListGMRoles() ([]GMRoleView, error) {
	if err := ensureDB(); err != nil {
		return nil, err
	}
	var rows []model.GMRole
	if err := db.Order("is_builtin desc, code asc").Find(&rows).Error; err != nil {
		return nil, err
	}
	var grants []model.GMRolePermission
	if err := db.Order("perm").Find(&grants).Error; err != nil {
		return nil, err
	}
	byRole := make(map[string][]string)
	for _, g := range grants {
		if gmauth.IsValid(g.Perm) {
			byRole[g.RoleCode] = append(byRole[g.RoleCode], g.Perm)
		}
	}
	byRole[gmauth.AdminRole] = gmauth.All()
	out := make([]GMRoleView, 0, len(rows))
	for _, row := range rows {
		out = append(out, gmRoleView(row, byRole[row.Code]))
	}
	return out, nil
}

// replaceRolePermissionsTx 仅在已持有角色行写锁时调用。空集合表示明确撤销全部权限。
func replaceRolePermissionsTx(tx *gorm.DB, role string, perms []string) error {
	if err := tx.Where("role_code = ?", role).Delete(&model.GMRolePermission{}).Error; err != nil {
		return err
	}
	if len(perms) == 0 {
		return nil
	}
	rows := make([]model.GMRolePermission, 0, len(perms))
	for _, p := range perms {
		rows = append(rows, model.GMRolePermission{RoleCode: role, Perm: p})
	}
	return tx.Create(&rows).Error
}

// CreateGMRole 创建自定义角色，保留内置编码，权限必须是目录的子集。
func CreateGMRole(ctx context.Context, actor GMSession, code, name string, perms []string, reason string) (*GMRoleView, error) {
	return saveGMRole(ctx, actor, code, name, perms, reason, true)
}

// UpdateGMRole 按编码替换权限。admin 不可改，operator 不可改名，自定义角色可选改名。
func UpdateGMRole(ctx context.Context, actor GMSession, code, name string, perms []string, reason string) (*GMRoleView, error) {
	return saveGMRole(ctx, actor, code, name, perms, reason, false)
}

// saveGMRole 保证角色变更和权限行全量替换原子提交。
func saveGMRole(ctx context.Context, actor GMSession, code, name string, perms []string, reason string, create bool) (*GMRoleView, error) {
	action := "gm.role.update"
	if create {
		action = "gm.role.create"
	}
	var view GMRoleView
	err := gmAdminWrite(ctx, actor, action, reason, func(tx *gorm.DB) (string, error) {
		if !gmauth.IsValidRoleCode(code) {
			return "", ErrGMRoleInvalid
		}
		if code == gmauth.AdminRole || create && code == gmauth.OperatorRole {
			return "", ErrGMRoleBuiltin
		}
		clean, err := normalizeRolePerms(perms)
		if err != nil {
			return "", err
		}
		var row model.GMRole
		if create {
			row.Code = code
		} else {
			current, err := findGMRole(tx, code, "UPDATE")
			if err != nil {
				return "", err
			}
			if current == nil {
				return "", ErrGMRoleNotFound
			}
			row = *current
		}
		if create || name != "" {
			name, err = normalizeRoleName(name)
			if err != nil {
				return "", err
			}
			if row.IsBuiltin && row.Name != name {
				return "", ErrGMRoleBuiltin
			}
			row.Name = name
		}
		row.UpdatedBy = actor.Username
		if create {
			err = tx.Create(&row).Error
			if isUniqueViolation(err) {
				return "", ErrGMRoleExists
			}
		} else {
			err = tx.Model(&row).Select("name", "updated_by").Updates(&row).Error
		}
		if err != nil {
			return "", err
		}
		if err := replaceRolePermissionsTx(tx, code, clean); err != nil {
			return "", err
		}
		view = gmRoleView(row, clean)
		return fmt.Sprintf("code=%s perms=%s", code, strings.Join(clean, ",")), nil
	})
	if err != nil {
		return nil, err
	}
	return &view, nil
}

// DeleteGMRole 禁止删除内置角色或被任何账号（含禁用账号）引用的角色。
// 绑定及创建账号均持有该角色共享锁，保证引用检查与删除之间不会新增引用。
func DeleteGMRole(ctx context.Context, actor GMSession, code, reason string) error {
	return gmAdminWrite(ctx, actor, "gm.role.delete", reason, func(tx *gorm.DB) (string, error) {
		if !gmauth.IsValidRoleCode(code) {
			return "", ErrGMRoleInvalid
		}
		if code == gmauth.AdminRole || code == gmauth.OperatorRole {
			return "", ErrGMRoleBuiltin
		}
		row, err := findGMRole(tx, code, "UPDATE")
		if err != nil {
			return "", err
		}
		if row == nil {
			return "", ErrGMRoleNotFound
		}
		var ref model.GMUser
		err = tx.Clauses(clause.Locking{Strength: "UPDATE"}).Select("id").Where("role = ?", code).Take(&ref).Error
		if err == nil {
			return "", ErrGMRoleInUse
		}
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			return "", err
		}
		if err := replaceRolePermissionsTx(tx, code, nil); err != nil {
			return "", err
		}
		return "code=" + code, tx.Delete(row).Error
	})
}

// SetGMUserRole 仅实际改绑才递增版本。改回原角色也必须重新登录。
func SetGMUserRole(ctx context.Context, actor GMSession, userID int64, role, reason string) (*GMUserView, error) {
	var view GMUserView
	err := gmAdminWrite(ctx, actor, "gm.user.role", reason, func(tx *gorm.DB) (string, error) {
		if err := requireGMRole(tx, role); err != nil {
			return "", err
		}
		target, err := gmUserForUpdate(tx, userID)
		if err != nil {
			return "", err
		}
		if role != gmauth.AdminRole {
			if err := protectLastGMAdmin(tx, target); err != nil {
				return "", err
			}
		}
		old := target.Role
		if old != role {
			if err := changeGMUserAndExpireTx(tx, target, "role", role); err != nil {
				return "", err
			}
		}
		view = gmUserView(*target)
		return fmt.Sprintf("userId=%d from=%s to=%s", userID, old, role), nil
	})
	if err != nil {
		return nil, err
	}
	return &view, nil
}

// requireGMRole 在账号创建、改绑时锁定所引用的有效角色。
func requireGMRole(tx *gorm.DB, code string) error {
	row, err := findGMRole(tx, code, gmauth.ShareLockStrength())
	if err != nil {
		return err
	}
	if row == nil {
		return ErrGMInvalidRole
	}
	return nil
}

// RecordGMAdminRejection 在独立语句中记录已认证请求的明确拒绝，令牌不触发延迟建连。
func RecordGMAdminRejection(actorID int64, operator, action string, resultCode int32) {
	if db == nil {
		return
	}
	WriteGMOpLog(operator, action+".reject", 0, 0, fmt.Sprintf("actorId=%d", actorID), resultCode)
}
