package gmapp

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"

	"github.com/example/mmo-server/internal/code"
	"github.com/example/mmo-server/internal/gmauth"
	"github.com/example/mmo-server/internal/persistence"
)

// registerAdminRoutes 目录查询可下放，角色和账号写操作全部经过不可下放的管理员守卫。
func (a *App) registerAdminRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /gm/users", a.requirePermission(PermUserManage, a.handleUsersList))
	mux.HandleFunc("GET /gm/roles", a.requirePermission(PermUserManage, func(w http.ResponseWriter, r *http.Request) {
		list, err := persistence.ListGMRoles()
		if err != nil {
			writeAuthError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"code": 0, "message": "ok", "list": list})
	}))
	mux.HandleFunc("GET /gm/permissions", a.requirePermission(PermUserManage, func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"code": 0, "message": "ok", "list": gmauth.Catalog()})
	}))
	mux.HandleFunc("POST /gm/roles", a.adminWrite("gm.role.create", saveRole))
	mux.HandleFunc("PUT /gm/roles/{code}", a.adminWrite("gm.role.update", saveRole))
	mux.HandleFunc("DELETE /gm/roles/{code}", a.adminWrite("gm.role.delete", deleteRole))
	mux.HandleFunc("POST /gm/users/role", a.adminWrite("gm.user.role", bindRole))
	mux.HandleFunc("POST /gm/users", a.adminWrite("gm.user.create", createUser))
	mux.HandleFunc("POST /gm/users/disable", a.adminWrite("gm.user.disable", disableUser))
	mux.HandleFunc("POST /gm/users/password", a.adminWrite("gm.user.password", resetUserPassword))
}

type adminHandler func(*http.Request, persistence.GMSession) (map[string]any, error)

var errAdminBody = errors.New("invalid management request")

// adminWrite 在读取正文前先核对具名管理员。拒绝审计在业务事务回滚之后写入，不抄录任何客户端字段。
func (a *App) adminWrite(action string, handle adminHandler) http.HandlerFunc {
	return a.requireAuth(func(w http.ResponseWriter, r *http.Request) {
		id, _ := identityFrom(r)
		actor, named := id.session()
		var data map[string]any
		err := persistence.ErrGMRoleForbidden
		if named && id.isAdmin() {
			r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
			data, err = handle(r, actor)
		}
		if err != nil {
			status, c, msg := adminError(err)
			if c != code.GmSessionUnavailable {
				persistence.RecordGMAdminRejection(id.UserID, id.Username, action, c)
			}
			writeJSON(w, status, errorRsp{Code: c, Message: msg})
			return
		}
		if data == nil {
			data = make(map[string]any)
		}
		data["code"], data["message"] = code.OK, "ok"
		writeJSON(w, http.StatusOK, data)
	})
}

// adminError 只向外返回已知的校验错误。驱动错误或事务提交不确定时不推断成业务拒绝。
func adminError(err error) (int, int32, string) {
	switch err {
	case persistence.ErrGMRoleForbidden:
		return http.StatusForbidden, code.GmForbidden, "forbidden"
	case persistence.ErrGMRoleNotFound, persistence.ErrGMUserNotFound:
		return http.StatusNotFound, code.GmTargetNotFound, err.Error()
	case errAdminBody, persistence.ErrGMRoleInvalid, persistence.ErrGMRolePermInvalid, persistence.ErrGMRoleNameInvalid,
		persistence.ErrGMRoleReasonNeeded, persistence.ErrGMRoleBuiltin, persistence.ErrGMRoleInUse, persistence.ErrGMRoleExists,
		persistence.ErrGMInvalidRole, persistence.ErrGMInvalidUser, persistence.ErrGMInvalidReason, persistence.ErrGMWeakPassword, persistence.ErrGMUserExists, persistence.ErrGMLastAdmin:
		return http.StatusBadRequest, code.GmBadRequest, err.Error()
	default:
		return http.StatusServiceUnavailable, code.GmSessionUnavailable, "session unavailable"
	}
}

// decodeAdminBody 拒绝未识别字段和拼接的多段 JSON，避免无意间把权限重置为空。
func decodeAdminBody(r *http.Request, v any) error {
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if dec.Decode(v) != nil || dec.Decode(new(any)) != io.EOF {
		return errAdminBody
	}
	return nil
}

// saveRole 创建或覆盖角色权限。PUT 只认路径编码，空数组与漏传权限集合有不同语义。
func saveRole(r *http.Request, actor persistence.GMSession) (map[string]any, error) {
	var req struct {
		Code        string   `json:"code"`
		Name        string   `json:"name"`
		Permissions []string `json:"permissions"`
		Reason      string   `json:"reason"`
	}
	if decodeAdminBody(r, &req) != nil || req.Permissions == nil {
		return nil, errAdminBody
	}
	save := persistence.CreateGMRole
	if r.Method == http.MethodPut {
		if req.Code != "" && req.Code != r.PathValue("code") {
			return nil, errAdminBody
		}
		req.Code = r.PathValue("code")
		save = persistence.UpdateGMRole
	}
	role, err := save(r.Context(), actor, req.Code, req.Name, req.Permissions, req.Reason)
	return map[string]any{"role": role}, err
}

// deleteRole 删除单个角色，删除原因由请求体传入。
func deleteRole(r *http.Request, actor persistence.GMSession) (map[string]any, error) {
	var req struct {
		Reason string `json:"reason"`
	}
	if err := decodeAdminBody(r, &req); err != nil {
		return nil, err
	}
	return nil, persistence.DeleteGMRole(r.Context(), actor, r.PathValue("code"), req.Reason)
}

// bindRole 新接口支持十进制字符串及整数，禁止同时提交两种字段造成目标歧义。
func bindRole(r *http.Request, actor persistence.GMSession) (map[string]any, error) {
	var req struct {
		UserID json.Number `json:"userId"`
		ID     json.Number `json:"id"`
		Role   string      `json:"role"`
		Reason string      `json:"reason"`
	}
	if decodeAdminBody(r, &req) != nil || (req.UserID == "") == (req.ID == "") {
		return nil, errAdminBody
	}
	if req.UserID == "" {
		req.UserID = req.ID
	}
	id, err := req.UserID.Int64()
	if err != nil || id <= 0 {
		return nil, errAdminBody
	}
	u, err := persistence.SetGMUserRole(r.Context(), actor, id, req.Role, req.Reason)
	if err != nil {
		return nil, err
	}
	return map[string]any{"userId": strconv.FormatInt(u.ID, 10), "role": u.Role}, nil
}

// createUser 保留原有账号返回字段；避免通过可授予的目录查询权限创建高权限用户。
func createUser(r *http.Request, actor persistence.GMSession) (map[string]any, error) {
	var req struct{ Username, Password, DisplayName, Role, Reason string }
	if err := decodeAdminBody(r, &req); err != nil {
		return nil, err
	}
	u, err := persistence.CreateGMUserAs(r.Context(), actor, req.Username, req.Password, req.DisplayName, req.Role, req.Reason)
	if err != nil {
		return nil, err
	}
	return map[string]any{"id": u.ID, "username": u.Username, "displayName": u.DisplayName, "role": u.Role, "disabled": u.Disabled, "createdAtUnix": u.CreatedAtUnix}, nil
}

// disableUser 要求显式传入 disabled，避免漏传导致误启用。
func disableUser(r *http.Request, actor persistence.GMSession) (map[string]any, error) {
	var req struct {
		ID       int64
		Disabled *bool
		Reason   string
	}
	if decodeAdminBody(r, &req) != nil || req.ID <= 0 || req.Disabled == nil {
		return nil, errAdminBody
	}
	return nil, persistence.SetGMUserDisabledAs(r.Context(), actor, req.ID, *req.Disabled, req.Reason)
}

// resetUserPassword 只能由具名管理员调用，响应与审计中均不含新密码。
func resetUserPassword(r *http.Request, actor persistence.GMSession) (map[string]any, error) {
	var req struct {
		ID               int64
		Password, Reason string
	}
	if decodeAdminBody(r, &req) != nil || req.ID <= 0 {
		return nil, errAdminBody
	}
	return nil, persistence.SetGMUserPasswordAs(r.Context(), actor, req.ID, req.Password, req.Reason)
}
