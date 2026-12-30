package gmapp

import (
	"errors"
	"net/http"
	"strconv"

	"github.com/example/mmo-server/internal/code"
	"github.com/example/mmo-server/internal/persistence"
)

type loginReq struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

type meRsp struct {
	Code        int32    `json:"code"`
	Message     string   `json:"message,omitempty"`
	UserID      string   `json:"userId"`
	Username    string   `json:"username,omitempty"`
	Role        string   `json:"role,omitempty"`
	DisplayName string   `json:"displayName,omitempty"`
	Permissions []string `json:"permissions,omitempty"`
}

func (a *App) handleLogin(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, errorRsp{Code: -1, Message: "method not allowed, use POST"})
		return
	}
	var req loginReq
	if err := decodeJSONBody(r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, errorRsp{Code: code.GmBadRequest, Message: err.Error()})
		return
	}
	if persistence.IsGMLoginBlocked(req.Username) {
		writeJSON(w, http.StatusTooManyRequests, errorRsp{Code: code.LoginRateLimited, Message: "too many login failures"})
		return
	}
	u, err := persistence.AuthenticateGMUser(req.Username, req.Password)
	if err != nil {
		if !errors.Is(err, persistence.ErrInvalidPassword) && !errors.Is(err, persistence.ErrGMUserDisabled) {
			writeAuthError(w, err)
			return
		}
		if errors.Is(err, persistence.ErrInvalidPassword) {
			persistence.RecordGMLoginFailure(req.Username)
		}
		httpStatus := http.StatusUnauthorized
		c := persistence.GMAuthFailCode(err)
		if c == code.GmForbidden {
			httpStatus = http.StatusForbidden
		}
		writeJSON(w, httpStatus, errorRsp{Code: c, Message: "unauthorized"})
		return
	}
	persistence.ClearGMLoginFailure(req.Username)
	tok, err := persistence.NewGMSessionToken()
	if err != nil {
		writeAuthError(w, err)
		return
	}
	if err := persistence.PutGMSession(tok, persistence.GMSession{
		// 使用密码校验时的版本。并发改密后，这次签发的旧快照会被下一请求拒绝。
		SessionVersion: u.SessionVersion,
		UserID:         u.ID,
		Username:       u.Username,
		Role:           u.Role,
		DisplayName:    u.DisplayName,
	}, persistence.GMSessionTTL); err != nil {
		writeAuthError(w, err)
		return
	}
	setSessionCookie(w, tok)
	writeJSON(w, http.StatusOK, meRsp{
		Code:        0,
		Message:     "ok",
		UserID:      strconv.FormatInt(u.ID, 10),
		Username:    u.Username,
		Role:        u.Role,
		DisplayName: u.DisplayName,
	})
}

func (a *App) handleLogout(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, errorRsp{Code: -1, Message: "method not allowed, use POST"})
		return
	}
	persistence.DeleteGMSession(sessionTokenFrom(r))
	clearSessionCookie(w)
	writeJSON(w, http.StatusOK, errorRsp{Code: 0, Message: "ok"})
}

func (a *App) handleMe(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, errorRsp{Code: -1, Message: "method not allowed, use GET"})
		return
	}
	id, _ := identityFrom(r)
	userID := ""
	if !id.Token {
		userID = strconv.FormatInt(id.UserID, 10)
	}
	writeJSON(w, http.StatusOK, meRsp{
		Code:        0,
		Message:     "ok",
		UserID:      userID,
		Username:    id.Username,
		Role:        id.Role,
		DisplayName: id.DisplayName,
		Permissions: sortedPermissions(id.Permissions),
	})
}

func (a *App) handleUsersList(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, errorRsp{Code: -1, Message: "method not allowed, use GET"})
		return
	}
	list, err := persistence.ListGMUsers()
	if err != nil {
		writeAuthError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"code": 0, "message": "ok", "list": list})
}

func (a *App) handleOpsLogs(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, errorRsp{Code: -1, Message: "method not allowed, use GET"})
		return
	}
	from, _ := parseInt64Query(r, "from")
	to, _ := parseInt64Query(r, "to")
	page, _ := parseInt64Query(r, "page")
	pageSize, _ := parseInt64Query(r, "pageSize")
	// 认证中间件已排除重复、混带或失效凭据，令牌身份不可查看邮件日志。
	id, _ := identityFrom(r)
	var viewer *persistence.GMSession
	if sess, ok := id.session(); ok {
		viewer = &sess
	}
	list, total, p, ps, err := persistence.ListGMOpLogs(persistence.GMOpLogFilter{
		MailViewer: viewer,
		Operator:   r.URL.Query().Get("operator"),
		Action:     r.URL.Query().Get("action"),
		FromUnix:   from,
		ToUnix:     to,
		Page:       int(page),
		PageSize:   int(pageSize),
	})
	if err != nil {
		writeAuthError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"code": 0, "message": "ok",
		"list": list, "total": total, "page": p, "pageSize": ps,
	})
}
