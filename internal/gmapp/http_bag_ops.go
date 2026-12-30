package gmapp

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/example/mmo-server/internal/code"
	"github.com/example/mmo-server/internal/gmauth"
	"github.com/example/mmo-server/internal/persistence"
	pb "github.com/example/mmo-server/internal/protocolpb/gen"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
)

// registerBagOpsRoutes 四个入口均需具名会话和实时权限，权限由路由决定。
func (a *App) registerBagOpsRoutes(mux *http.ServeMux) {
	mux.HandleFunc("/gm/player/bag/clear/preview", a.bagOpsHandler(gmauth.PermBagClear, false, a.callRemote))
	mux.HandleFunc("/gm/player/bag/clear/confirm", a.bagOpsHandler(gmauth.PermBagClear, true, a.callRemote))
	mux.HandleFunc("/gm/player/bag/move-slot/preview", a.bagOpsHandler(gmauth.PermBagMove, false, a.callRemote))
	mux.HandleFunc("/gm/player/bag/move-slot/confirm", a.bagOpsHandler(gmauth.PermBagMove, true, a.callRemote))
}

// bagOpsHandler 与角色写操作共用具名鉴权、HTTP 错误映射和 RPC。三项单值头核验通过后才读正文。
func (a *App) bagOpsHandler(perm string, confirm bool, rpc playerOpsRPC) http.HandlerFunc {
	return a.requireNamedOps(func(w http.ResponseWriter, r *http.Request, id Identity) {
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", http.MethodPost)
			writeJSON(w, http.StatusMethodNotAllowed, errorRsp{Code: code.GmBadRequest, Message: "method not allowed"})
			return
		}
		access := a.opsAccess(id, r.Header.Get("X-GM-Target"))
		meta := opsMetadata(access)
		req := &pb.GmBagOpsRequest{Access: meta}
		reject := func(c int32) {
			if confirm && c == code.GmOperationConflict {
				c = code.GmPreviewMismatch
			}
			op := persistence.GMBagOperation{Perm: perm, Confirm: confirm, Req: req}
			op.Reject(r.Context(), c)
			writePlayerOpsFailure(w, c)
		}
		matches := func(k, v string) bool { return v != "" && len(r.Header.Values(k)) == 1 && r.Header.Get(k) == v }
		if !id.has(perm) || !matches("X-GM-User-Id", strconv.FormatInt(id.UserID, 10)) {
			reject(code.GmForbidden)
			return
		}
		if !matches("X-GM-Route", a.remoteSubject) || !matches("X-GM-Target", access.TargetID) {
			reject(code.GmOperationConflict)
			return
		}
		target, c := persistence.CheckGMOpsAccess(r.Context(), perm, access)
		if c != code.OK {
			reject(c)
			return
		}
		meta.TargetId = target
		if !decodeBagOps(w, r, req, perm, confirm) {
			reject(code.GmBadRequest)
			return
		}
		method := "clear"
		if perm == gmauth.PermBagMove {
			method = "move"
		}
		if confirm {
			method += "Confirm"
		} else {
			method += "Preview"
		}
		reply, err := rpc("bag", method, req)
		if errors.Is(err, errNATSDisconnected) {
			writePlayerOpsFailure(w, code.GmSessionUnavailable)
			return
		}
		// 转发后的不确定错误不写拒绝审计。确认结果只能用相同操作号核对。
		if err != nil || reply == nil {
			writeBagUnconfirmed(w, confirm)
			return
		}
		if reply.Code != code.OK {
			writePlayerOpsFailure(w, reply.Code)
			return
		}
		var out pb.GmBagOpsResponse
		if proto.Unmarshal(reply.Data, &out) != nil || !validBagReply(req, &out, confirm) {
			writeBagUnconfirmed(w, confirm)
			return
		}
		// 仅输出本次操作的字段。ProtoJSON 保留 int64 精度和显式 0 槽、空包数量。
		raw, err := protojson.Marshal(&out)
		var fields map[string]json.RawMessage
		if err != nil || json.Unmarshal(raw, &fields) != nil {
			writeBagUnconfirmed(w, confirm)
			return
		}
		fields["code"], fields["message"] = json.RawMessage(strconv.Itoa(int(code.OK))), json.RawMessage(`"ok"`)
		writeJSON(w, http.StatusOK, fields)
	})
}

// writeBagUnconfirmed 预览失败可重新生成，确认失败则需保留原单。
func writeBagUnconfirmed(w http.ResponseWriter, confirm bool) {
	if confirm {
		writePlayerOpsFailure(w, code.GmOperationPending)
		return
	}
	writePlayerOpsFailure(w, code.GmSessionUnavailable)
}

// decodeBagOps 只接受本方法列出的 JSON 字段。用 ProtoJSON 拒绝重复字段，按原始字面量拒绝浮点、指数及 null。
func decodeBagOps(w http.ResponseWriter, r *http.Request, req *pb.GmBagOpsRequest, perm string, confirm bool) bool {
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 64<<10))
	var fields map[string]json.RawMessage
	if err != nil || json.Unmarshal(raw, &fields) != nil {
		return false
	}
	keys := []string{"playerId", "bagType"}
	if perm == gmauth.PermBagMove {
		keys = append(keys, "fromSlot", "toSlot")
	}
	if confirm {
		keys = append(keys, "previewId", "confirmText", "requestId")
		if perm == gmauth.PermBagClear {
			keys = append(keys, "confirmName")
		}
	}
	if len(fields) != len(keys) {
		return false
	}
	for _, k := range keys {
		value := string(fields[k])
		if value == "" || value == "null" {
			return false
		}
		switch k {
		case "playerId", "bagType", "fromSlot", "toSlot":
			if k == "playerId" && strings.HasPrefix(value, "\"") {
				if json.Unmarshal(fields[k], &value) != nil {
					return false
				}
			}
			n, err := strconv.ParseInt(value, 10, 64)
			if err != nil || strconv.FormatInt(n, 10) != value {
				return false
			}
		}
	}
	var in pb.GmBagOpsRequest
	if protojson.Unmarshal(raw, &in) != nil {
		return false
	}
	in.Access = req.Access
	if !persistence.ValidGMBagRequest(&in, perm, confirm) {
		return false
	}
	proto.Reset(req)
	proto.Merge(req, &in)
	return true
}

// validBagReply 校验回包与原目标、参数和操作号一致，不能把空包、错单当成执行成功。
func validBagReply(req *pb.GmBagOpsRequest, out *pb.GmBagOpsResponse, confirm bool) bool {
	if req.PlayerId != out.PlayerId || req.BagType != out.BagType || len(out.SnapshotHash) != 64 {
		return false
	}
	if _, err := hex.DecodeString(out.SnapshotHash); err != nil {
		return false
	}
	clear := req.FromSlot == nil
	if clear {
		if out.FromSlot != nil || out.ToSlot != nil {
			return false
		}
	} else if out.FromSlot == nil || out.ToSlot == nil || *req.FromSlot != *out.FromSlot || *req.ToSlot != *out.ToSlot {
		return false
	}
	if confirm {
		if req.RequestId != out.RequestId || req.PreviewId != out.PreviewId {
			return false
		}
		if clear {
			return out.RemovedSlots != nil && out.RemovedItemCount != nil && *out.RemovedSlots >= 0 && *out.RemovedItemCount >= 0
		}
		return out.Action == "move" || out.Action == "merge" || out.Action == "swap"
	}
	if out.TargetId != req.Access.TargetId || out.NodeId == "" || out.Summary == "" || out.ExpiresAt <= 0 ||
		!persistence.ValidGMTargetRequestID(out.PreviewId, out.TargetId) {
		return false
	}
	if clear {
		return out.OperatorId == req.Access.UserId && out.ConfirmName != "" && out.ConfirmPhrase == persistence.GMBagClearPhrase
	}
	return out.ConfirmPhrase == persistence.GMBagMovePhrase
}
