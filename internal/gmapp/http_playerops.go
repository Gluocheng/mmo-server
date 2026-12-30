package gmapp

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"

	cproto "github.com/cherry-game/cherry/net/proto"
	"github.com/example/mmo-server/internal/code"
	"github.com/example/mmo-server/internal/gmauth"
	"github.com/example/mmo-server/internal/persistence"
	pb "github.com/example/mmo-server/internal/protocolpb/gen"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
)

const (
	playerRenameOp  = gmauth.PermPlayerRename
	playerRestoreOp = gmauth.PermPlayerRestore
)

// playerOpsRPC 生产只使用 callRemote，测试以本地协议回环替代网络。
type playerOpsRPC func(string, string, proto.Message) (*cproto.Response, error)

// playerOpsHandler 与目标查询共用具名鉴权，未通过前不读取正文。
func (a *App) playerOpsHandler(action string, rpc playerOpsRPC) http.HandlerFunc {
	return a.requireNamedOps(func(w http.ResponseWriter, r *http.Request, id Identity) {
		a.handlePlayerOps(w, r, id, action, rpc)
	})
}

// handlePlayerOps 核对三个单值请求头和当前库权限后再向游戏节点发送真实身份。
func (a *App) handlePlayerOps(w http.ResponseWriter, r *http.Request, id Identity, action string, rpc playerOpsRPC) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		writeJSON(w, http.StatusMethodNotAllowed, errorRsp{Code: code.GmBadRequest, Message: "method not allowed"})
		return
	}
	perm := action
	if action == passwordRevokeOp {
		perm = gmauth.PermAccountPassword
	}
	access := a.opsAccess(id, r.Header.Get("X-GM-Target"))
	call := newPlayerOpsCall(action)
	reject := func(c int32) {
		persistence.RecordPlayerOpsRejection(r.Context(), access, action, call.uid, call.playerID, c)
		writePlayerOpsFailure(w, c)
	}
	matches := func(key, value string) bool {
		return value != "" && len(r.Header.Values(key)) == 1 && r.Header.Get(key) == value
	}
	if !id.has(perm) || !matches("X-GM-User-Id", strconv.FormatInt(id.UserID, 10)) {
		reject(code.GmForbidden)
		return
	}
	if !matches("X-GM-Route", a.remoteSubject) || !matches("X-GM-Target", access.TargetID) {
		reject(code.GmOperationConflict)
		return
	}
	var c int32
	access.TargetID, c = persistence.CheckGMOpsAccess(r.Context(), perm, access)
	if c != code.OK {
		reject(c)
		return
	}
	metadata := opsMetadata(access)
	if !call.decode(w, r, metadata) {
		reject(code.GmBadRequest)
		return
	}
	reply, err := rpc(call.domain, call.method, call.in)
	if errors.Is(err, errNATSDisconnected) {
		writePlayerOpsFailure(w, code.GmSessionUnavailable)
		return
	}
	if err != nil || reply == nil {
		writePlayerOpsFailure(w, code.GmOperationPending)
		return
	}
	// 转发后只有游戏服可以确定是否已提交。HTTP 侧不重复审计，也不把原始 NATS 错误返回客户端。
	if reply.Code != code.OK {
		if reply.Code == code.GmTokenRevokePending && action == passwordResetOp {
			writePasswordPending(w, call.uid, call.requestID)
			return
		}
		writePlayerOpsFailure(w, reply.Code)
		return
	}
	if proto.Unmarshal(reply.Data, call.out) != nil || !call.validResponse() {
		writePlayerOpsFailure(w, code.GmOperationPending)
		return
	}
	writeMergedProtoJSON(w, http.StatusOK, code.OK, call.out)
}

// playerOpsCall 业务载荷和操作号仅从校验后的请求取得，不使用客户端提供的身份字段。
type playerOpsCall struct {
	domain, method, requestID string
	uid, playerID             int64
	in, out                   proto.Message
}

// newPlayerOpsCall 固定 NATS 子 Actor 和方法名，客户端不能覆盖。
func newPlayerOpsCall(action string) playerOpsCall {
	switch action {
	case playerRenameOp:
		return playerOpsCall{domain: "player", method: "rename", in: new(pb.GmPlayerRenameRequest), out: new(pb.GmPlayerRenameResponse)}
	case playerRestoreOp:
		return playerOpsCall{domain: "player", method: "restore", in: new(pb.GmPlayerRestoreRequest), out: new(pb.GmPlayerRestoreResponse)}
	case passwordResetOp:
		return playerOpsCall{domain: "account", method: "passwordReset", in: new(pb.GmAccountPasswordResetRequest), out: new(pb.GmAccountPasswordResetResponse)}
	case passwordRevokeOp:
		return playerOpsCall{domain: "account", method: "passwordRevoke", in: new(pb.GmAccountPasswordRevokeRequest), out: new(pb.GmAccountPasswordRevokeResponse)}
	}
	return playerOpsCall{}
}

// decode 同时接受十进制整数和字符串 ID。先按原始字面量排除浮点、科学计数与越界，再由 ProtoJSON 拒绝未知或重复字段。
func (call *playerOpsCall) decode(w http.ResponseWriter, r *http.Request, access *pb.GmOpsAccess) bool {
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 64<<10))
	var fields map[string]json.RawMessage
	if err != nil || call.in == nil || json.Unmarshal(raw, &fields) != nil || fields["access"] != nil {
		return false
	}
	key := "playerId"
	if call.domain == "account" {
		key = "uid"
	}
	number := string(fields[key])
	if strings.HasPrefix(number, "\"") {
		if err := json.Unmarshal(fields[key], &number); err != nil {
			return false
		}
	}
	id, err := strconv.ParseInt(number, 10, 64)
	if err != nil || id < 1 || strconv.FormatInt(id, 10) != number || protojson.Unmarshal(raw, call.in) != nil {
		return false
	}
	switch req := call.in.(type) {
	case *pb.GmPlayerRenameRequest:
		call.playerID, call.requestID, req.Access = req.PlayerId, req.RequestId, access
		if !persistence.ValidGMPlayerWrite(req.PlayerId, req.NewName, req.Reason, false) {
			return false
		}
	case *pb.GmPlayerRestoreRequest:
		call.playerID, call.requestID, req.Access = req.PlayerId, req.RequestId, access
		if !persistence.ValidGMPlayerWrite(req.PlayerId, req.NewName, req.Reason, true) {
			return false
		}
	case *pb.GmAccountPasswordResetRequest:
		call.uid, call.requestID, req.Access = req.Uid, req.RequestId, access
		if !persistence.ValidGMPasswordReset(req.Uid, req.NewPassword, req.Reason) {
			return false
		}
	case *pb.GmAccountPasswordRevokeRequest:
		call.uid, call.requestID, req.Access = req.Uid, req.RequestId, access
	default:
		return false
	}
	return persistence.ValidGMTargetRequestID(call.requestID, access.TargetId)
}

// validResponse 空包、响应身份不符或状态不明时必须用原操作号核对。
func (call *playerOpsCall) validResponse() bool {
	switch out := call.out.(type) {
	case *pb.GmPlayerRenameResponse:
		return out.PlayerId == call.playerID && out.RequestId == call.requestID && out.Name == strings.TrimSpace(call.in.(*pb.GmPlayerRenameRequest).NewName)
	case *pb.GmPlayerRestoreResponse:
		return out.PlayerId == call.playerID && out.RequestId == call.requestID && out.Uid > 0 && out.Name != ""
	case *pb.GmAccountPasswordResetResponse:
		return out.Uid == call.uid && out.RequestId == call.requestID && out.TokenRevoke == "revoked"
	case *pb.GmAccountPasswordRevokeResponse:
		return out.Uid == call.uid && out.Revoked
	}
	return false
}

// writePlayerOpsFailure 只返回设计中可公开的错误码和固定文案，框架异常一律视为结果未确认。
func writePlayerOpsFailure(w http.ResponseWriter, c int32) {
	status, message := http.StatusConflict, "operation conflict"
	switch c {
	case code.GmUnauthorized:
		status, message = http.StatusUnauthorized, "unauthorized"
	case code.GmForbidden:
		status, message = http.StatusForbidden, "forbidden"
	case code.GmBadRequest:
		status, message = http.StatusBadRequest, "bad request"
	case code.GmTargetNotFound:
		status, message = http.StatusNotFound, "target not found"
	case code.GmSessionUnavailable:
		status, message = http.StatusServiceUnavailable, "service unavailable"
	case code.GmTokenRevokePending:
		status, message = http.StatusServiceUnavailable, passwordPendingMessage
	case code.GmPreviewExpired:
		status, message = http.StatusGone, "preview expired"
	case code.GmPreviewMismatch, code.GmOperationConflict, code.GmOperationInProgress:
	default:
		c, message = code.GmOperationPending, "operation result unconfirmed"
	}
	writeJSON(w, status, errorRsp{Code: c, Message: message})
}
