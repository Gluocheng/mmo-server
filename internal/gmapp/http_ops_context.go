package gmapp

import (
	"net/http"
	"strconv"
	"strings"

	"github.com/example/mmo-server/internal/code"
	"github.com/example/mmo-server/internal/persistence"
	pb "github.com/example/mmo-server/internal/protocolpb/gen"
	"google.golang.org/protobuf/proto"
)

// opsAccess 只从已认证身份取签发版本，禁止从请求正文、头部或当前库补取。
func (a *App) opsAccess(id Identity, target string) persistence.GMOpsAccess {
	return persistence.GMOpsAccess{
		UserID: id.UserID, Username: id.Username, Role: id.Role, Token: id.Token,
		Route: a.remoteSubject, TargetID: target, SessionVersion: id.SessionVersion,
	}
}

// opsMetadata 将前置复核的同一份快照送往 game，初始版本 0 也显式传递。
func opsMetadata(a persistence.GMOpsAccess) *pb.GmOpsAccess {
	return &pb.GmOpsAccess{
		UserId: a.UserID, Username: a.Username, Role: a.Role, Route: a.Route,
		TargetId: a.TargetID, SessionVersion: proto.Int64(a.SessionVersion),
	}
}

// requireNamedOps 统一处理运营目标查询和写入。通用鉴权负责区分旧账号、混带凭据和存储故障，
// 此处仅接受具名会话，保证失败响应也不缓存。
func (a *App) requireNamedOps(next func(http.ResponseWriter, *http.Request, Identity)) http.HandlerFunc {
	auth := a.requireAuth(func(w http.ResponseWriter, r *http.Request) {
		id, ok := identityFrom(r)
		if !ok || id.Token || id.UserID <= 0 {
			writeAuthError(w, errGMForbidden)
			return
		}
		if strings.TrimSpace(a.remoteSubject) == "" {
			writePlayerOpsFailure(w, code.GmSessionUnavailable)
			return
		}
		next(w, r, id)
	})
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		auth(w, r)
	}
}

// handleOpsContext 仅从会话、本机路由和事务连接确定三项写入头，不取请求参数或邮件权限。
func (a *App) handleOpsContext(w http.ResponseWriter, r *http.Request, id Identity) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		writeJSON(w, http.StatusMethodNotAllowed, errorRsp{Code: code.GmBadRequest, Message: "method not allowed"})
		return
	}
	sess, _ := id.session()
	target, c := persistence.ResolveGMOpsTarget(r.Context(), sess)
	if c != code.OK {
		writePlayerOpsFailure(w, c)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"code": code.OK, "message": "ok", "userId": strconv.FormatInt(id.UserID, 10),
		"route": a.remoteSubject, "targetId": target,
	})
}
