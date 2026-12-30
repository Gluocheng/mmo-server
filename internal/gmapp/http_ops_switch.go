package gmapp

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/example/mmo-server/internal/code"
	"github.com/example/mmo-server/internal/gmauth"
	"github.com/example/mmo-server/internal/persistence"
	pb "github.com/example/mmo-server/internal/protocolpb/gen"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
)

// registerOpsSwitchRoutes 只接受具名会话，查询与修改分别授权。单项路径没有删除操作。
func (a *App) registerOpsSwitchRoutes(mux *http.ServeMux, rpc playerOpsRPC) {
	handler := a.requireNamedOps(func(w http.ResponseWriter, r *http.Request, id Identity) {
		key := r.PathValue("key")
		switch {
		case r.Method == http.MethodGet:
			a.readOpsSwitch(w, r, id, key, rpc)
		case r.Method == http.MethodPost && key != "":
			a.setOpsSwitch(w, r, id, key, rpc)
		default:
			allow := "GET"
			if key != "" {
				allow += ", POST"
			}
			w.Header().Set("Allow", allow)
			writeJSON(w, http.StatusMethodNotAllowed, errorRsp{Code: code.GmBadRequest, Message: "method not allowed"})
		}
	})
	mux.HandleFunc("/gm/ops/switches", handler)
	mux.HandleFunc("/gm/ops/switches/{key}", handler)
}

// readOpsSwitch 只读账号无需取得写入上下文。只允许列表使用单个非空 key 参数。
func (a *App) readOpsSwitch(w http.ResponseWriter, r *http.Request, id Identity, key string, rpc playerOpsRPC) {
	if !id.has(gmauth.PermSwitchRead) {
		writePlayerOpsFailure(w, code.GmForbidden)
		return
	}
	single := key != ""
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil || len(q) > 0 && (single || len(q) != 1 || len(q["key"]) != 1 || q.Get("key") == "") {
		writePlayerOpsFailure(w, code.GmBadRequest)
		return
	}
	if !single {
		key = q.Get("key")
	}
	if key != "" && !persistence.IsOpsSwitchKey(key) {
		writePlayerOpsFailure(w, code.GmBadRequest)
		return
	}
	sess, _ := id.session()
	target, c := persistence.GMSwitchReadTarget(r.Context(), sess)
	if c != code.OK {
		writePlayerOpsFailure(w, c)
		return
	}
	access := opsMetadata(a.opsAccess(id, target))
	var in, out proto.Message
	method := "switchList"
	if single {
		method = "switchGet"
		in = &pb.GmOpsSwitchGetRequest{Key: key, Access: access}
		out = new(pb.GmOpsSwitchView)
	} else {
		in = &pb.GmOpsSwitchListRequest{Key: key, Access: access}
		out = new(pb.GmOpsSwitchListResponse)
	}
	reply, err := rpc("ops", method, in)
	if err != nil || reply == nil {
		writePlayerOpsFailure(w, code.GmSessionUnavailable)
		return
	}
	if reply.Code != code.OK {
		switch reply.Code {
		case code.GmBadRequest, code.GmForbidden, code.GmTargetNotFound, code.GmOperationConflict:
			writePlayerOpsFailure(w, reply.Code)
		default:
			writePlayerOpsFailure(w, code.GmSessionUnavailable)
		}
		return
	}
	if proto.Unmarshal(reply.Data, out) != nil || !validOpsSwitchRead(key, out) {
		writePlayerOpsFailure(w, code.GmSessionUnavailable)
		return
	}
	writeMergedProtoJSON(w, http.StatusOK, code.OK, out)
}

// validOpsSwitchRead 拒绝串项或空单项响应；空列表在 Protobuf 中允许零字节。
func validOpsSwitchRead(key string, out proto.Message) bool {
	switch v := out.(type) {
	case *pb.GmOpsSwitchView:
		return v.Key == key && v.Version > 0
	case *pb.GmOpsSwitchListResponse:
		if key != "" && len(v.List) > 1 {
			return false
		}
		for _, row := range v.List {
			if row.GetKey() == "" || row.Version < 1 || key != "" && row.Key != key {
				return false
			}
		}
		return true
	}
	return false
}

// decodeOpsSwitchSet 路径和身份不能从正文覆盖。先检查必填字段与原始整数字面量，
// 再用 ProtoJSON 拒绝重复字段，区分显式 false、版本 0 与缺省或 null。
func decodeOpsSwitchSet(w http.ResponseWriter, r *http.Request, req *pb.GmOpsSwitchSetRequest) bool {
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 64<<10))
	var fields map[string]json.RawMessage
	if err != nil || json.Unmarshal(raw, &fields) != nil || fields["enabled"] == nil || fields["expectedVersion"] == nil {
		return false
	}
	for k, v := range fields {
		if string(v) == "null" {
			return false
		}
		switch k {
		case "enabled", "requestId", "reason":
		case "expectedVersion", "startsAt", "endsAt":
			number := string(v)
			if strings.HasPrefix(number, "\"") && json.Unmarshal(v, &number) != nil {
				return false
			}
			n, err := strconv.ParseInt(number, 10, 64)
			if err != nil || n < 0 || strconv.FormatInt(n, 10) != number {
				return false
			}
		default:
			return false
		}
	}
	return protojson.Unmarshal(raw, req) == nil
}

// setOpsSwitch 核对三个单值头和实测目标后才允许读取正文，避免未授权请求进入 game。
func (a *App) setOpsSwitch(w http.ResponseWriter, r *http.Request, id Identity, key string, rpc playerOpsRPC) {
	access := a.opsAccess(id, r.Header.Get("X-GM-Target"))
	reject := func(c int32) {
		persistence.RecordOpsSwitchRejection(r.Context(), access, c)
		writePlayerOpsFailure(w, c)
	}
	matches := func(k, v string) bool { return v != "" && len(r.Header.Values(k)) == 1 && r.Header.Get(k) == v }
	if !id.has(gmauth.PermSwitchWrite) || !matches("X-GM-User-Id", strconv.FormatInt(id.UserID, 10)) {
		reject(code.GmForbidden)
		return
	}
	if !matches("X-GM-Route", a.remoteSubject) || !matches("X-GM-Target", access.TargetID) {
		reject(code.GmOperationConflict)
		return
	}
	var c int32
	access.TargetID, c = persistence.CheckGMOpsAccess(r.Context(), gmauth.PermSwitchWrite, access)
	if c != code.OK {
		reject(c)
		return
	}
	req := new(pb.GmOpsSwitchSetRequest)
	if r.URL.RawQuery != "" || !decodeOpsSwitchSet(w, r, req) {
		reject(code.GmBadRequest)
		return
	}
	req.Key = key
	req.Access = opsMetadata(access)
	if !persistence.ValidOpsSwitchSet(req) {
		reject(code.GmBadRequest)
		return
	}
	reply, err := rpc("ops", "switchSet", req)
	if errors.Is(err, errNATSDisconnected) {
		writePlayerOpsFailure(w, code.GmSessionUnavailable)
		return
	}
	// 一旦发出，超时或回包不符只能使用原操作号重试，HTTP 不重复写拒绝审计。
	if err != nil || reply == nil {
		writePlayerOpsFailure(w, code.GmOperationPending)
		return
	}
	if reply.Code == code.GmSwitchVersionConflict {
		writeJSON(w, http.StatusConflict, errorRsp{Code: reply.Code, Message: "switch version conflict"})
		return
	}
	if reply.Code != code.OK {
		writePlayerOpsFailure(w, reply.Code)
		return
	}
	out := new(pb.GmOpsSwitchSetResponse)
	if proto.Unmarshal(reply.Data, out) != nil || out.Key != key || out.RequestId != req.RequestId ||
		out.Version != req.ExpectedVersion+1 || out.Enabled != req.Enabled || out.UpdatedAt <= 0 {
		writePlayerOpsFailure(w, code.GmOperationPending)
		return
	}
	writeMergedProtoJSON(w, http.StatusOK, code.OK, out)
}
