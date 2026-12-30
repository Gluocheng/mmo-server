package gmapp

import (
	"context"
	"crypto/subtle"
	"errors"
	"net/http"
	"strings"

	"github.com/example/mmo-server/internal/code"
	"github.com/example/mmo-server/internal/gmauth"
	"github.com/example/mmo-server/internal/persistence"
)

const (
	gmSessionCookie = "gm_session"
	identCtxKey     = ctxKey("gm-ident")
)

type ctxKey string

// Identity 当前请求的运营身份。Token 表示共享令牌来源，权限按旧令牌兼容集合计算；
// 具名会话的权限为本次请求按库内角色实时读取的结果。
type Identity struct {
	UserID         int64
	Username       string
	Role           string
	DisplayName    string
	SessionVersion int64 `json:"-"`
	Token          bool
	Permissions    map[string]struct{}
}

// isAdmin 仅库内当前角色为内置 admin 的具名会话为真，共享令牌永远不是管理员。
func (id Identity) isAdmin() bool {
	return !id.Token && id.UserID > 0 && gmauth.IsAdminRole(id.Role) && id.has(PermUserManage)
}

// has 只使用本次鉴权载入的有效权限。
func (id Identity) has(perm string) bool {
	return hasPermission(id.Permissions, perm)
}

// session 返回可供持久化层复核的会话快照；共享令牌或匿名身份返回 false。
func (id Identity) session() (persistence.GMSession, bool) {
	if id.Token || id.UserID <= 0 {
		return persistence.GMSession{}, false
	}
	return persistence.GMSession{UserID: id.UserID, Username: id.Username, Role: id.Role, DisplayName: id.DisplayName, SessionVersion: id.SessionVersion}, true
}

func withIdentity(r *http.Request, id Identity) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), identCtxKey, id))
}

func identityFrom(r *http.Request) (Identity, bool) {
	v, ok := r.Context().Value(identCtxKey).(Identity)
	return v, ok
}

func sessionTokenFrom(r *http.Request) string {
	if c, err := r.Cookie(gmSessionCookie); err == nil {
		return strings.TrimSpace(c.Value)
	}
	return ""
}

// authorizeRequest 严格区分具名会话与共享令牌：
//   - 会话 Cookie 恰好一个且不得混带令牌；会话有效后按库内 gm_users 再复核账号与角色，
//     权限按库内角色实时读取 gm_role_permissions（admin 为目录全量），不缓存。
//   - 无 Cookie 时才允许共享令牌，且只按旧接口兼容权限集合授权，永不查 gm_roles。
//   - 会话存储故障、账号库故障或角色权限读取故障均返回基础设施错误，不回退令牌、不清 Cookie。
func (a *App) authorizeRequest(r *http.Request) (Identity, error) {
	cookies := r.CookiesNamed(gmSessionCookie)
	tokenHeaders := len(r.Header.Values("X-GM-Token")) + len(r.Header.Values("Authorization"))
	if len(cookies) > 1 || len(cookies) == 0 && tokenHeaders > 1 {
		return Identity{}, errGMForbidden
	}
	if len(cookies) == 1 {
		tok := strings.TrimSpace(cookies[0].Value)
		sess, err := persistence.GetGMSession(tok)
		if err != nil {
			if !errors.Is(err, persistence.ErrGMSessionGone) {
				return Identity{}, err
			}
			if tokenHeaders > 0 {
				return Identity{}, errGMForbidden
			}
			return Identity{}, persistence.ErrGMSessionGone
		}
		// 会话可用时仍禁止混带令牌；会话故障必须先返回基础设施错误，避免把故障伪装成凭据问题。
		if tokenHeaders > 0 {
			return Identity{}, errGMForbidden
		}
		user, err := persistence.VerifyGMSessionUser(sess)
		if err != nil {
			if errors.Is(err, persistence.ErrGMSessionGone) {
				// 旧会话仅向邮件拒绝审计提供库内身份，不能继续作为认证结果使用。
				var stale Identity
				if user != nil {
					stale.UserID, stale.Username = user.ID, user.Username
				}
				return stale, errGMStaleAccount
			}
			return Identity{}, err
		}
		id := Identity{
			UserID:         user.ID,
			Username:       user.Username,
			Role:           user.Role,
			DisplayName:    user.DisplayName,
			SessionVersion: sess.SessionVersion,
		}
		perms, err := permissionsFor(r.Context(), id)
		if err != nil {
			return Identity{}, err
		}
		id.Permissions = perms
		return id, nil
	}
	if tokenHeaders == 1 && a.token != "" && a.tokenOK(r) {
		id := Identity{
			Username:    persistence.GMSystemOperator,
			Role:        persistence.GMRoleOperator,
			DisplayName: persistence.GMSystemOperator,
			Token:       true,
		}
		perms, err := permissionsFor(r.Context(), id)
		if err != nil {
			return Identity{}, err
		}
		id.Permissions = perms
		return id, nil
	}
	return Identity{}, persistence.ErrGMSessionGone
}

var errGMStaleAccount = errors.New("gm session account changed")
var errGMForbidden = errors.New("gm forbidden credentials")

func (a *App) tokenOK(r *http.Request) bool {
	var got string
	values := r.Header.Values("X-GM-Token")
	if len(values) == 1 && strings.TrimSpace(values[0]) != "" {
		got = strings.TrimSpace(values[0])
	} else if len(values) == 0 {
		auth := strings.TrimSpace(r.Header.Get("Authorization"))
		const prefix = "bearer "
		if len(auth) >= len(prefix) && strings.EqualFold(auth[:len(prefix)], prefix) {
			got = strings.TrimSpace(auth[len(prefix):])
		}
	}
	if a.token == "" || len(got) != len(a.token) {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(got), []byte(a.token)) == 1
}

// writeAuthError 统一映射鉴权层错误：混带/重复凭据 403，会话过期或账号无效 401，
// 会话存储或账号库故障 503 + 40090（脱敏，不清 Cookie、不回退令牌）。
func writeAuthError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, errGMForbidden):
		writeJSON(w, http.StatusForbidden, errorRsp{Code: code.GmForbidden, Message: "forbidden"})
	case errors.Is(err, persistence.ErrGMSessionGone), errors.Is(err, errGMStaleAccount):
		writeJSON(w, http.StatusUnauthorized, errorRsp{Code: code.GmUnauthorized, Message: "unauthorized"})
	default:
		writeJSON(w, http.StatusServiceUnavailable, errorRsp{Code: code.GmSessionUnavailable, Message: "session unavailable"})
	}
}

func (a *App) requireAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, err := a.authorizeRequest(r)
		if err != nil {
			writeAuthError(w, err)
			return
		}
		next(w, withIdentity(r, id))
	}
}

// requirePermission 同时要求有效身份与指定权限点；共享令牌按旧兼容集合判定。
func (a *App) requirePermission(perm string, next http.HandlerFunc) http.HandlerFunc {
	return a.requireAuth(func(w http.ResponseWriter, r *http.Request) {
		id, ok := identityFrom(r)
		if !ok || !id.has(perm) {
			writeJSON(w, http.StatusForbidden, errorRsp{Code: code.GmForbidden, Message: "forbidden"})
			return
		}
		next(w, r)
	})
}

func operatorFrom(r *http.Request) string {
	if id, ok := identityFrom(r); ok && id.Username != "" {
		return id.Username
	}
	return persistence.GMSystemOperator
}

func setSessionCookie(w http.ResponseWriter, token string) {
	http.SetCookie(w, &http.Cookie{
		Name:     gmSessionCookie,
		Value:    token,
		Path:     "/",
		MaxAge:   int(persistence.GMSessionTTL.Seconds()),
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	})
}

func clearSessionCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name:     gmSessionCookie,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	})
}
