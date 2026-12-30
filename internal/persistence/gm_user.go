package persistence

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"sync"
	"time"

	clog "github.com/cherry-game/cherry/logger"
	"github.com/example/mmo-server/internal/code"
	"github.com/example/mmo-server/internal/gmauth"
	"github.com/example/mmo-server/internal/persistence/model"
	"github.com/redis/go-redis/v9"
	"gorm.io/gorm"
)

const (
	// GMRoleAdmin 可开号、禁用、改密。
	GMRoleAdmin = gmauth.AdminRole
	// GMRoleOperator 的初始权限由 gmauth 提供，后续按库内权限行判定。
	GMRoleOperator = gmauth.OperatorRole
	// GMSystemOperator 共享 token 机器调用写入审计的操作者名。
	GMSystemOperator = "system"
	// GMSessionTTL 控制台 Cookie 会话有效期。
	GMSessionTTL     = 12 * time.Hour
	gmMinPasswordLen = 6
)

var (
	ErrGMUserNotFound       = errors.New("gm user not found")
	ErrGMUserDisabled       = errors.New("gm user disabled")
	ErrGMUserExists         = errors.New("gm user exists")
	ErrGMLastAdmin          = errors.New("cannot remove last active admin")
	ErrGMInvalidRole        = errors.New("invalid gm role")
	ErrGMWeakPassword       = errors.New("invalid password length")
	ErrGMInvalidUser        = errors.New("invalid username or display name")
	ErrGMInvalidReason      = errors.New("invalid reason")
	ErrGMSessionGone        = errors.New("gm session not found")
	ErrGMSessionUnavailable = errors.New("gm session unavailable")
)

// GMUserView 对外用户视图，不含密码。
type GMUserView struct {
	ID            int64  `json:"id"`
	Username      string `json:"username"`
	DisplayName   string `json:"displayName"`
	Role          string `json:"role"`
	Disabled      bool   `json:"disabled"`
	CreatedAtUnix int64  `json:"createdAtUnix"`
	// 仅供登录签发使用，与校验通过的密码哈希来自同一行快照，禁止在查询用户时对外输出。
	SessionVersion int64 `json:"-"`
}

// GMSession 存在 Redis 或测试内存中的登录态。
type GMSession struct {
	UserID         int64  `json:"userId"`
	Username       string `json:"username"`
	Role           string `json:"role"`
	DisplayName    string `json:"displayName"`
	SessionVersion int64  `json:"sessionVersion"`
}

// matchesUser 同时核对签发时的会话版本，账号状态变回原值也不能让旧 Cookie 重新生效。
func (s GMSession) matchesUser(u *model.GMUser) bool {
	return !u.Disabled && u.ID == s.UserID && u.Username == s.Username && u.Role == s.Role &&
		s.SessionVersion >= 0 && u.SessionVersion == s.SessionVersion
}

type memSess struct {
	raw string
	exp time.Time
}

var (
	gmSessMu  sync.Mutex
	gmSessMem = map[string]memSess{}
)

func gmKeyPrefix() string {
	p := KeyPrefix()
	if p == "" {
		return "mmo"
	}
	return p
}

func gmUserView(u model.GMUser) GMUserView {
	return GMUserView{
		ID:             u.ID,
		Username:       u.Username,
		DisplayName:    u.DisplayName,
		Role:           u.Role,
		Disabled:       u.Disabled,
		CreatedAtUnix:  u.CreatedAt.Unix(),
		SessionVersion: u.SessionVersion,
	}
}

// validGMRole 只校验角色编码格式；角色是否已登记由 gm_roles 决定。
func validGMRole(role string) bool {
	return gmauth.IsValidRoleCode(role)
}

// EnsureGMBootstrap 仅在 gm_users 为空且用户名密码非空时插入管理员。
func EnsureGMBootstrap(username, password string) error {
	username = strings.TrimSpace(username)
	password = strings.TrimSpace(password)
	if username == "" || password == "" {
		return nil
	}
	if err := ensureDB(); err != nil {
		return err
	}
	var n int64
	if err := db.Model(&model.GMUser{}).Count(&n).Error; err != nil {
		return err
	}
	if n > 0 {
		return nil
	}
	_, err := CreateGMUser(username, password, username, GMRoleAdmin)
	if err != nil {
		return err
	}
	clog.Infof("gm: bootstrapped admin user %s", username)
	return nil
}

// CreateGMUser 用于可信的引导或测试初始化。HTTP 管理请求必须通过 CreateGMUserAs。
func CreateGMUser(username, password, displayName, role string) (*GMUserView, error) {
	var view *GMUserView
	err := WithinTx(context.Background(), func(tc context.Context) error {
		var err error
		view, err = createGMUserTx(DBFromContext(tc), username, password, displayName, role)
		return err
	})
	if err != nil {
		return nil, err
	}
	return view, nil
}

// gmReasonContainsPassword 在写入前检查原始原因，同时防止去掉密码两端空白后仍被写入审计。
func gmReasonContainsPassword(reason, password string) bool {
	trimmed := strings.TrimSpace(password)
	return password != "" && strings.Contains(reason, password) || trimmed != "" && strings.Contains(reason, trimmed)
}

// CreateGMUserAs 在管理员复核与同事务审计下创建用户，不记录密码。
func CreateGMUserAs(ctx context.Context, actor GMSession, username, password, displayName, role, reason string) (*GMUserView, error) {
	var view *GMUserView
	err := gmAdminWrite(ctx, actor, "gm.user.create", reason, func(tx *gorm.DB) (string, error) {
		if gmReasonContainsPassword(reason, password) {
			return "", ErrGMInvalidReason
		}
		var err error
		view, err = createGMUserTx(tx, username, password, displayName, role)
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("userId=%d role=%s", view.ID, view.Role), nil
	})
	if err != nil {
		return nil, err
	}
	return view, nil
}

// createGMUserTx 创建账号时锁住目标角色直到提交，避免与角色删除并发导致悬空引用。
func createGMUserTx(tx *gorm.DB, username, password, displayName, role string) (*GMUserView, error) {
	username = strings.TrimSpace(username)
	displayName = strings.TrimSpace(displayName)
	if username == "" || len([]rune(username)) > 64 || len([]rune(displayName)) > 64 {
		return nil, ErrGMInvalidUser
	}
	if len(password) < gmMinPasswordLen || len(password) > 72 {
		return nil, ErrGMWeakPassword
	}
	if err := requireGMRole(tx, role); err != nil {
		return nil, err
	}
	if displayName == "" {
		displayName = username
	}
	hash, err := hashPassword(password)
	if err != nil {
		return nil, err
	}
	u := model.GMUser{
		Username:     username,
		PasswordHash: hash,
		DisplayName:  displayName,
		Role:         role,
	}
	if err := tx.Create(&u).Error; err != nil {
		if isUniqueViolation(err) {
			return nil, ErrGMUserExists
		}
		return nil, err
	}
	v := gmUserView(u)
	return &v, nil
}

func isUniqueViolation(err error) bool {
	if err == nil {
		return false
	}
	s := strings.ToLower(err.Error())
	return strings.Contains(s, "unique") || strings.Contains(s, "duplicate")
}

// ListGMUsers 列出全部运营账号（不含密码）。
func ListGMUsers() ([]GMUserView, error) {
	if err := ensureDB(); err != nil {
		return nil, err
	}
	var rows []model.GMUser
	if err := db.Order("id asc").Find(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]GMUserView, 0, len(rows))
	for i := range rows {
		out = append(out, gmUserView(rows[i]))
	}
	return out, nil
}

// AuthenticateGMUser 校验密码；禁用账号视为失败。
func AuthenticateGMUser(username, password string) (*GMUserView, error) {
	if err := ensureDB(); err != nil {
		return nil, err
	}
	username = strings.TrimSpace(username)
	if username == "" || password == "" {
		return nil, ErrInvalidPassword
	}
	var u model.GMUser
	err := db.Where("username = ?", username).First(&u).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, ErrInvalidPassword
	}
	if err != nil {
		return nil, err
	}
	if u.Disabled {
		return nil, ErrGMUserDisabled
	}
	if !verifyPassword(u.PasswordHash, password) {
		return nil, ErrInvalidPassword
	}
	v := gmUserView(u)
	return &v, nil
}

// SetGMUserDisabled 用于可信内部调用，与管理员改绑操作使用同一把锁。
func SetGMUserDisabled(id int64, disabled bool) error {
	return WithinTx(context.Background(), func(tc context.Context) error {
		tx := DBFromContext(tc)
		if err := lockGMAdmin(tx); err != nil {
			return err
		}
		return setGMUserDisabledTx(tx, id, disabled)
	})
}

// SetGMUserDisabledAs 由当前有效的内置管理员启用或禁用账号。
func SetGMUserDisabledAs(ctx context.Context, actor GMSession, id int64, disabled bool, reason string) error {
	return gmAdminWrite(ctx, actor, "gm.user.disable", reason, func(tx *gorm.DB) (string, error) {
		return fmt.Sprintf("userId=%d disabled=%t", id, disabled), setGMUserDisabledTx(tx, id, disabled)
	})
}

// changeGMUserAndExpireTx 仅在 gmUserForUpdate 已锁定账号后调用。版本和账号变更同一条语句写入，
// 审计失败一并回滚，禁止溢出后复用旧版本。
func changeGMUserAndExpireTx(tx *gorm.DB, u *model.GMUser, column string, value any) error {
	if u.SessionVersion < 0 || u.SessionVersion == math.MaxInt64 {
		return ErrGMSessionUnavailable
	}
	res := tx.Model(u).Updates(map[string]any{column: value, "session_version": u.SessionVersion + 1})
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected != 1 {
		return ErrGMSessionUnavailable
	}
	return nil
}

// setGMUserDisabledTx 在串行管理事务内保护最后一个启用的管理员。
func setGMUserDisabledTx(tx *gorm.DB, id int64, disabled bool) error {
	u, err := gmUserForUpdate(tx, id)
	if err != nil {
		return err
	}
	if u.Disabled == disabled {
		return nil
	}
	if disabled {
		if err := protectLastGMAdmin(tx, u); err != nil {
			return err
		}
		return changeGMUserAndExpireTx(tx, u, "disabled", true)
	}
	return tx.Model(u).Update("disabled", false).Error
}

// SetGMUserPassword 用于可信内部调用。HTTP 重置密码必须复核管理员身份。
func SetGMUserPassword(id int64, password string) error {
	return WithinTx(context.Background(), func(tc context.Context) error {
		return setGMUserPasswordTx(DBFromContext(tc), id, password)
	})
}

// SetGMUserPasswordAs 即使目标是普通账号也只允许有效管理员重置，避免通过接管账号提权。
func SetGMUserPasswordAs(ctx context.Context, actor GMSession, id int64, password, reason string) error {
	return gmAdminWrite(ctx, actor, "gm.user.password", reason, func(tx *gorm.DB) (string, error) {
		if gmReasonContainsPassword(reason, password) {
			return "", ErrGMInvalidReason
		}
		return fmt.Sprintf("userId=%d", id), setGMUserPasswordTx(tx, id, password)
	})
}

// setGMUserPasswordTx 先校验 bcrypt 输入上限，审计不能包含明文或散列。
func setGMUserPasswordTx(tx *gorm.DB, id int64, password string) error {
	if len(password) < gmMinPasswordLen || len(password) > 72 {
		return ErrGMWeakPassword
	}
	u, err := gmUserForUpdate(tx, id)
	if err != nil {
		return err
	}
	hash, err := hashPassword(password)
	if err != nil {
		return err
	}
	return changeGMUserAndExpireTx(tx, u, "password_hash", hash)
}

func gmSessKey(token string) string {
	return fmt.Sprintf("%s:gm:sess:%s", gmKeyPrefix(), token)
}

func gmLoginFailKey(username string) string {
	return fmt.Sprintf("%s:gm:login:fail:%s", gmKeyPrefix(), strings.ToLower(strings.TrimSpace(username)))
}

func gmLoginBlockKey(username string) string {
	return fmt.Sprintf("%s:gm:login:block:%s", gmKeyPrefix(), strings.ToLower(strings.TrimSpace(username)))
}

// NewGMSessionToken 生成随机会话 ID。
func NewGMSessionToken() (string, error) {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

// PutGMSession 写入会话；无 Redis 时用进程内存（单测）。
func PutGMSession(token string, sess GMSession, ttl time.Duration) error {
	if token == "" {
		return fmt.Errorf("empty session token")
	}
	if ttl <= 0 {
		ttl = GMSessionTTL
	}
	raw, err := json.Marshal(sess)
	if err != nil {
		return err
	}
	if rdb != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		return rdb.Set(ctx, gmSessKey(token), raw, ttl).Err()
	}
	gmSessMu.Lock()
	gmSessMem[token] = memSess{raw: string(raw), exp: time.Now().Add(ttl)}
	gmSessMu.Unlock()
	return nil
}

// GetGMSession 仅在确认会话不存在或已过期时返回 ErrGMSessionGone。
// 读取失败或会话内容无法验证时不透传底层错误，调用方不得清除 Cookie 或改用令牌。
func GetGMSession(token string) (*GMSession, error) {
	if token == "" {
		return nil, ErrGMSessionGone
	}
	var raw string
	if rdb != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		s, err := rdb.Get(ctx, gmSessKey(token)).Result()
		if errors.Is(err, redis.Nil) {
			return nil, ErrGMSessionGone
		}
		if err != nil {
			return nil, ErrGMSessionUnavailable
		}
		raw = s
	} else {
		gmSessMu.Lock()
		ent, ok := gmSessMem[token]
		if !ok || time.Now().After(ent.exp) {
			if ok {
				delete(gmSessMem, token)
			}
			gmSessMu.Unlock()
			return nil, ErrGMSessionGone
		}
		raw = ent.raw
		gmSessMu.Unlock()
	}
	var sess GMSession
	// 历史会话缺少版本字段时按 0 处理，绝不查询账号后替旧会话补成当前版本。
	if err := json.Unmarshal([]byte(raw), &sess); err != nil || sess.UserID <= 0 || sess.Username == "" || !validGMRole(sess.Role) || sess.SessionVersion < 0 {
		return nil, ErrGMSessionUnavailable
	}
	return &sess, nil
}

// DeleteGMSession 注销会话。
func DeleteGMSession(token string) {
	if token == "" {
		return
	}
	if rdb != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = rdb.Del(ctx, gmSessKey(token)).Err()
		return
	}
	gmSessMu.Lock()
	delete(gmSessMem, token)
	gmSessMu.Unlock()
}

// IsGMLoginBlocked 用户名是否因失败过多被封。无 Redis 时不拦截。
func IsGMLoginBlocked(username string) bool {
	if rdb == nil {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	n, err := rdb.Exists(ctx, gmLoginBlockKey(username)).Result()
	return err == nil && n > 0
}

// RecordGMLoginFailure 累计失败；达阈值后封禁。无 Redis 时忽略。
func RecordGMLoginFailure(username string) {
	if rdb == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	key := gmLoginFailKey(username)
	count, err := rdb.Incr(ctx, key).Result()
	if err != nil {
		return
	}
	if count == 1 {
		_ = rdb.Expire(ctx, key, LoginFailWindow()).Err()
	}
	limit := LoginFailLimit()
	if limit < 1 {
		limit = 5
	}
	if int(count) >= limit {
		block := LoginBlockTTL()
		if block <= 0 {
			block = 10 * time.Minute
		}
		_ = rdb.Set(ctx, gmLoginBlockKey(username), "1", block).Err()
	}
}

// ClearGMLoginFailure 登录成功后清失败计数。
func ClearGMLoginFailure(username string) {
	if rdb == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_ = rdb.Del(ctx, gmLoginFailKey(username), gmLoginBlockKey(username)).Err()
}

// GMOpLogView 审计列表项。
type GMOpLogView struct {
	ID             int64  `json:"id"`
	Operator       string `json:"operator"`
	Action         string `json:"action"`
	TargetUID      int64  `json:"targetUid"`
	TargetPlayerID int64  `json:"targetPlayerId"`
	Detail         string `json:"detail"`
	ResultCode     int32  `json:"resultCode"`
	CreatedAtUnix  int64  `json:"createdAtUnix"`
}

// GMOpLogFilter 操作日志筛选。
type GMOpLogFilter struct {
	// MailViewer 仅由鉴权层传入具名 Cookie 身份，查询时还须验证当前账号。
	MailViewer *GMSession
	Operator   string
	Action     string
	FromUnix   int64
	ToUnix     int64
	Page       int
	PageSize   int
}

// ListGMOpLogs 分页查询审计；page 从 1 起，pageSize 默认 20、最大 100。
func ListGMOpLogs(f GMOpLogFilter) (list []GMOpLogView, total int64, page, pageSize int, err error) {
	if err = ensureDB(); err != nil {
		return nil, 0, 0, 0, err
	}
	page = f.Page
	if page < 1 {
		page = 1
	}
	pageSize = f.PageSize
	if pageSize < 1 {
		pageSize = 20
	}
	if pageSize > 100 {
		pageSize = 100
	}
	q := db.Model(&model.GMOpLog{})
	// 计数、分页和明细共用可见范围，显式指定 action 也不能覆盖该限制。
	if v := f.MailViewer; v != nil && v.UserID > 0 && v.Username != "" && validGMRole(v.Role) {
		// 两条查询各自复核账号，避免预查后账号已禁用。HEX 让 MySQL 和 SQLite 都按字节匹配。
		active := db.Model(&model.GMUser{}).Select("1").
			Where("id = ? AND disabled = ? AND HEX(username) = HEX(?) AND HEX(role) = HEX(?)", v.UserID, false, v.Username, v.Role)
		q = q.Where("(action NOT LIKE ? OR EXISTS (?))", "mail.%", active)
	} else {
		q = q.Where("action NOT LIKE ?", "mail.%")
	}
	if op := strings.TrimSpace(f.Operator); op != "" {
		q = q.Where("operator = ?", op)
	}
	if act := strings.TrimSpace(f.Action); act != "" {
		q = q.Where("action = ?", act)
	}
	if f.FromUnix > 0 {
		q = q.Where("created_at >= ?", time.Unix(f.FromUnix, 0))
	}
	if f.ToUnix > 0 {
		q = q.Where("created_at <= ?", time.Unix(f.ToUnix, 0))
	}
	if err = q.Count(&total).Error; err != nil {
		return nil, 0, page, pageSize, err
	}
	var rows []model.GMOpLog
	offset := (page - 1) * pageSize
	if err = q.Order("id desc").Offset(offset).Limit(pageSize).Find(&rows).Error; err != nil {
		return nil, 0, page, pageSize, err
	}
	list = make([]GMOpLogView, 0, len(rows))
	for i := range rows {
		r := rows[i]
		list = append(list, GMOpLogView{
			ID:             r.ID,
			Operator:       r.Operator,
			Action:         r.Action,
			TargetUID:      r.TargetUID,
			TargetPlayerID: r.TargetPlayerID,
			Detail:         r.Detail,
			ResultCode:     r.ResultCode,
			CreatedAtUnix:  r.CreatedAt.Unix(),
		})
	}
	return list, total, page, pageSize, nil
}

// GMAuthFailCode 将账号校验错误映射为业务码。
func GMAuthFailCode(err error) int32 {
	switch {
	case errors.Is(err, ErrGMUserDisabled):
		return code.GmForbidden
	case errors.Is(err, ErrInvalidPassword), errors.Is(err, ErrGMSessionGone):
		return code.GmUnauthorized
	default:
		return code.LoginFail
	}
}
