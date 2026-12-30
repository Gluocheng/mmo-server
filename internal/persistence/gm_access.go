package persistence

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/example/mmo-server/internal/code"
	"github.com/example/mmo-server/internal/gmauth"
	"github.com/example/mmo-server/internal/persistence/model"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// GMOpsAccess 是 GM 运营内部调用与事务内复核共用的鉴权元数据。
// 操作人字段一律由 HTTP 鉴权层按库内有效账号注入，不信任客户端提交的请求头或正文。
type GMOpsAccess struct {
	UserID         int64
	SessionVersion int64
	Username       string
	Role           string
	Token          bool
	Route          string
	TargetID       string
}

var (
	errGMOpsAccess     = errors.New("gm ops access denied")
	errGMOpsTarget     = errors.New("gm ops target mismatch")
	errGMOpsUnverified = errors.New("gm ops access unverified")
)

// IsGMOpsAccessDenied 判断是否为账号无效、角色未知或权限点不足。
func IsGMOpsAccessDenied(err error) bool { return errors.Is(err, errGMOpsAccess) }

// IsGMOpsTargetMismatch 判断是否为路由或玩家库目标不匹配。
func IsGMOpsTargetMismatch(err error) bool { return errors.Is(err, errGMOpsTarget) }

// IsGMOpsUnverified 判断是否因缺少事务上下文或存储故障未能完成复核。
func IsGMOpsUnverified(err error) bool { return errors.Is(err, errGMOpsUnverified) }

// GMOpsAccessCode 将复核错误映射为对外业务码：确定拒绝 403，目标不符 409，其余 503。
func GMOpsAccessCode(err error) int32 {
	switch {
	case err == nil:
		return code.OK
	case IsGMOpsAccessDenied(err):
		return code.GmForbidden
	case IsGMOpsTargetMismatch(err):
		return code.GmOperationConflict
	default:
		return code.GmSessionUnavailable
	}
}

// VerifyGMSessionUser 按库内账号复核缓存会话。
// 会话不存在、账号被删除、禁用、用户名、角色或会话版本与签发时不一致都返回 ErrGMSessionGone；
// 失效账号若仍存在则同时返回库内身份，仅供拒绝审计使用。数据库不可用返回其他错误，由调用方按基础设施故障（503 40090）处理。
func VerifyGMSessionUser(sess *GMSession) (*model.GMUser, error) {
	if sess == nil || sess.UserID <= 0 || strings.TrimSpace(sess.Username) == "" || !gmauth.IsValidRoleCode(sess.Role) {
		return nil, ErrGMSessionGone
	}
	if err := ensureDB(); err != nil {
		return nil, err
	}
	var u model.GMUser
	err := db.Select("id", "username", "display_name", "role", "disabled", "session_version").First(&u, sess.UserID).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, ErrGMSessionGone
	}
	if err != nil {
		return nil, err
	}
	if !sess.matchesUser(&u) {
		return &u, ErrGMSessionGone
	}
	return &u, nil
}

// findGMRole 核对角色及内置标记。写事务使用当前读锁住角色，避免角色被删或并发替换权限。
// 即使 MySQL 使用大小写不敏感排序规则，也只接受完全一致的编码。
func findGMRole(tx *gorm.DB, role, strength string) (*model.GMRole, error) {
	if !gmauth.IsValidRoleCode(role) {
		return nil, nil
	}
	if strength != "" {
		tx = tx.Clauses(clause.Locking{Strength: strength})
	}
	var row model.GMRole
	err := tx.Where("code = ?", role).Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if row.Code != role || row.IsBuiltin != (role == gmauth.AdminRole || role == gmauth.OperatorRole) {
		return nil, nil
	}
	return &row, nil
}

// GMRoleExists 判断角色是否已登记，绑定时必须在写事务内持有角色共享锁。
func GMRoleExists(ctx context.Context, role string) (bool, error) {
	if db == nil {
		return false, errGMOpsUnverified
	}
	strength := ""
	if _, ok := txDBFromContext(ctx); ok {
		strength = gmauth.ShareLockStrength()
	}
	row, err := findGMRole(DBFromContext(ctx).WithContext(ctx), role, strength)
	return row != nil, err
}

// LoadGMRolePermissions 每次读取当前角色，失效角色返回空集，admin 取代码全量。
// 只从已登记角色的权限行中选取目录项，不信任遗留或拼写异常的权限。
func LoadGMRolePermissions(ctx context.Context, role string) (map[string]struct{}, error) {
	ok, err := GMRoleExists(ctx, role)
	if err != nil {
		return nil, err
	}
	if !ok {
		return map[string]struct{}{}, nil
	}
	if role == gmauth.AdminRole {
		return gmauth.PermissionSet(gmauth.All()), nil
	}
	tx := DBFromContext(ctx).WithContext(ctx)
	if _, ok := txDBFromContext(ctx); ok {
		tx = tx.Clauses(clause.Locking{Strength: gmauth.ShareLockStrength()})
	}
	var rows []model.GMRolePermission
	if err := tx.Where("role_code = ?", role).Find(&rows).Error; err != nil {
		return nil, err
	}
	perms := make(map[string]struct{}, len(rows))
	for _, r := range rows {
		if r.RoleCode == role && gmauth.IsValid(r.Perm) {
			perms[r.Perm] = struct{}{}
		}
	}
	return perms, nil
}

// verifyGMAccountPermission 严格验证一个权限点。仅旧邮件 RPC 不携带 Cookie 版本，组合权限需逐项复核。
func verifyGMAccountPermission(tx *gorm.DB, userID int64, username, role, perm string) error {
	return verifyGMAccountGrants(tx, userID, username, role, nil, []string{perm})
}

// verifyGMAccountGrants 按当前读锁定角色、账号和权限直到提交。只有目标查询允许多个权限任选其一，
// 并按具名会话复核签发版本。空集合或目录外权限连管理员也不能使用。
func verifyGMAccountGrants(tx *gorm.DB, userID int64, username, role string, version *int64, perms []string) error {
	if userID <= 0 || strings.TrimSpace(username) == "" || !gmauth.IsValidRoleCode(role) || len(perms) == 0 {
		return errGMOpsAccess
	}
	for _, perm := range perms {
		if !gmauth.IsValid(perm) {
			return errGMOpsAccess
		}
	}
	lock := clause.Locking{Strength: gmauth.ShareLockStrength()}
	row, err := findGMRole(tx, role, lock.Strength)
	if err != nil {
		return errGMOpsUnverified
	}
	if row == nil {
		return errGMOpsAccess
	}
	var u model.GMUser
	err = tx.Clauses(lock).Select("id", "username", "role", "disabled", "session_version").First(&u, userID).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return errGMOpsAccess
	}
	if err != nil {
		return errGMOpsUnverified
	}
	if u.Disabled || u.Username != username || u.Role != role || version != nil && (*version < 0 || u.SessionVersion != *version) {
		return errGMOpsAccess
	}
	if role == gmauth.AdminRole {
		return nil
	}
	var rows []model.GMRolePermission
	err = tx.Clauses(lock).Where("role_code = ? AND perm IN ?", role, perms).Find(&rows).Error
	if err != nil {
		return errGMOpsUnverified
	}
	// MySQL 排序规则可能忽略大小写或尾空格，必须按原始编码精确比较。
	for _, p := range rows {
		if p.RoleCode == role && slices.Contains(perms, p.Perm) {
			return nil
		}
	}
	return errGMOpsAccess
}

// ResolveGMOpsTarget 用同一事务连接复核具名账号和目标操作权限，再实测玩家库。
// 查询不接收客户端目标，失败时不返回标识，也不能代替写入时的两端复核。
func ResolveGMOpsTarget(ctx context.Context, sess GMSession) (string, int32) {
	return resolveOpsTarget(ctx, sess, gmauth.OpsTargetPermissions())
}

// GMSwitchReadTarget 只为开关读 RPC 解析本机目标，不授予写入上下文。
func GMSwitchReadTarget(ctx context.Context, sess GMSession) (string, int32) {
	return resolveOpsTarget(ctx, sess, []string{gmauth.PermSwitchRead})
}

// resolveOpsTarget 在同一事务内复核签发版本和指定权限，再从实际连接取得玩家库标识。
func resolveOpsTarget(ctx context.Context, sess GMSession, perms []string) (string, int32) {
	if db == nil {
		return "", code.GmSessionUnavailable
	}
	var id string
	err := WithinTx(ctx, func(tc context.Context) error {
		if err := verifyGMAccountGrants(DBFromContext(tc), sess.UserID, sess.Username, sess.Role, &sess.SessionVersion, perms); err != nil {
			return err
		}
		target, err := transactionTarget(tc)
		if err != nil || len(target.ID) != 64 {
			return errGMOpsUnverified
		}
		id = target.ID
		return nil
	})
	if err != nil {
		return "", GMOpsAccessCode(err)
	}
	return id, code.OK
}

// VerifyGMOpsAccess 在 WithinTx 的业务事务中验证路由、玩家库目标和具名账号权限。
func VerifyGMOpsAccess(ctx context.Context, a GMOpsAccess, requiredPerm, expectedRoute, expectedTarget string) error {
	tx, ok := txDBFromContext(ctx)
	if !ok {
		return errGMOpsUnverified
	}
	if a.Route == "" || a.TargetID == "" || a.Route != expectedRoute || a.TargetID != expectedTarget {
		return errGMOpsTarget
	}
	if a.Token {
		return errGMOpsAccess
	}
	return verifyGMAccountGrants(tx.WithContext(ctx), a.UserID, a.Username, a.Role, &a.SessionVersion, []string{requiredPerm})
}

// CheckGMOpsAccess 由 HTTP 在转发前按本机事务连接实测玩家库，验证目标头与具名权限。
// 返回实测目标和业务码，路由由 HTTP 与 game 各自按本机配置校验。
func CheckGMOpsAccess(ctx context.Context, perm string, a GMOpsAccess) (string, int32) {
	if db == nil {
		return "", code.GmSessionUnavailable
	}
	var targetID string
	err := WithinTx(ctx, func(tc context.Context) error {
		target, err := transactionTarget(tc)
		if err != nil {
			return errGMOpsUnverified
		}
		targetID = target.ID
		return VerifyGMOpsAccess(tc, a, perm, a.Route, targetID)
	})
	return targetID, GMOpsAccessCode(err)
}
