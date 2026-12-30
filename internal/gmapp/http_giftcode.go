package gmapp

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"

	"github.com/example/mmo-server/internal/code"
	"github.com/example/mmo-server/internal/gmauth"
	"github.com/example/mmo-server/internal/persistence"
	pb "github.com/example/mmo-server/internal/protocol"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
)

// registerGiftCodeRoutes 五个操作均经具名会话校验。导出是独立只读权限，不要求先查上下文。
func (a *App) registerGiftCodeRoutes(mux *http.ServeMux, rpc playerOpsRPC) {
	const root = "/gm/giftcode/batches"
	mux.HandleFunc(root, a.giftCodeHandler(persistence.GMGiftBatches, rpc))
	mux.HandleFunc("/gm/giftcode/codes", a.giftCodeHandler(persistence.GMGiftCodes, rpc))
	mux.HandleFunc(root+"/{batchId}/export", a.giftCodeHandler(persistence.GMGiftExport, rpc))
	mux.HandleFunc(root+"/{batchId}/disable", a.giftCodeHandler(persistence.GMGiftDisable, rpc))
}

// giftCodeHandler 先核实名字、权限和写入头，再接触正文。客户端无法指定操作人和会话版本。
func (a *App) giftCodeHandler(action string, rpc playerOpsRPC) http.HandlerFunc {
	return a.requireNamedOps(func(w http.ResponseWriter, r *http.Request, id Identity) {
		op := action
		if op == persistence.GMGiftBatches && r.Method == http.MethodPost {
			op = persistence.GMGiftCreate
		}
		write := op == persistence.GMGiftCreate || op == persistence.GMGiftDisable
		want := http.MethodGet
		if write {
			want = http.MethodPost
		}
		if r.Method != want {
			if action == persistence.GMGiftBatches {
				want = "GET, POST"
			}
			w.Header().Set("Allow", want)
			writeJSON(w, http.StatusMethodNotAllowed, errorRsp{Code: code.GmBadRequest, Message: "method not allowed"})
			return
		}
		perm := gmauth.PermGiftCodeManage
		if op == persistence.GMGiftExport {
			perm = gmauth.PermGiftCodeExport
		}
		access := a.opsAccess(id, "")
		reject := func(c int32) {
			persistence.RecordGMGiftRejection(r.Context(), access, op, c)
			writePlayerOpsFailure(w, c)
		}
		if !id.has(perm) {
			reject(code.GmForbidden)
			return
		}
		var c int32
		if write {
			matches := func(key, val string) bool {
				return val != "" && len(r.Header.Values(key)) == 1 && r.Header.Get(key) == val
			}
			if !matches("X-GM-User-Id", strconv.FormatInt(id.UserID, 10)) {
				reject(code.GmForbidden)
				return
			}
			access.TargetID = r.Header.Get("X-GM-Target")
			if !matches("X-GM-Route", a.remoteSubject) || !matches("X-GM-Target", access.TargetID) {
				reject(code.GmOperationConflict)
				return
			}
			access.TargetID, c = persistence.CheckGMOpsAccess(r.Context(), perm, access)
		} else {
			sess, _ := id.session()
			access.TargetID, c = persistence.GMGiftReadTarget(r.Context(), sess, perm)
		}
		if c != code.OK {
			reject(c)
			return
		}
		meta := opsMetadata(access)
		call, ok := decodeGiftCall(w, r, op, meta)
		if !ok {
			reject(code.GmBadRequest)
			return
		}
		reply, err := rpc("giftcode", call.method, call.in)
		// RPC 之后拒绝审计归游戏服。写入已发送而没有可信结果时只能按原操作号重查。
		failure := code.GmSessionUnavailable
		if write && !errors.Is(err, errNATSDisconnected) {
			failure = code.GmOperationPending
		}
		if err != nil || reply == nil {
			writePlayerOpsFailure(w, failure)
			return
		}
		if reply.Code != code.OK {
			writePlayerOpsFailure(w, reply.Code)
			return
		}
		if proto.Unmarshal(reply.Data, call.out) != nil || !call.valid() {
			writePlayerOpsFailure(w, failure)
			return
		}
		writeMergedProtoJSON(w, http.StatusOK, code.OK, call.out)
	})
}

// giftCall 固定请求、响应配对，避免误将明码响应作为列表转发。
type giftCall struct {
	method  string
	in, out proto.Message
}

// giftNumber 只接受规范十进制正整数，保留完整的 64 位精度。
func giftNumber(s string) int64 {
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || n <= 0 || strconv.FormatInt(n, 10) != s {
		return 0
	}
	return n
}

// giftBody 限制首层字段，拒绝注入 access、版本和路径参数。ProtoJSON 另行拒绝重复键和非法整数。
func giftBody(w http.ResponseWriter, r *http.Request, msg proto.Message, allowed ...string) bool {
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 64<<10))
	var fields map[string]json.RawMessage
	if err != nil || json.Unmarshal(raw, &fields) != nil || protojson.Unmarshal(raw, msg) != nil {
		return false
	}
	for _, k := range allowed {
		if string(fields[k]) == "null" {
			return false
		}
		if k == "maxRedemptions" && fields[k] != nil && msg.(*pb.GmGiftCodeCreateRequest).MaxRedemptions <= 0 {
			return false
		}
		delete(fields, k)
	}
	return len(fields) == 0
}

// decodeGiftCall 写操作只认路径和正文；列表的批次和页码只认单值查询参数。
func decodeGiftCall(w http.ResponseWriter, r *http.Request, op string, meta *pb.GmOpsAccess) (giftCall, bool) {
	version := meta.GetSessionVersion()
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return giftCall{}, false
	}
	id := giftNumber(r.PathValue("batchId"))
	switch op {
	case persistence.GMGiftCreate:
		req := new(pb.GmGiftCodeCreateRequest)
		if len(q) != 0 || !giftBody(w, r, req, "requestId", "name", "count", "startsAt", "endsAt", "items", "maxRedemptions") || !persistence.ValidGMGiftCreate(req) {
			return giftCall{}, false
		}
		req.Access, req.SessionVersion = meta, version
		return giftCall{"create", req, new(pb.GmGiftCodeCreateResponse)}, true
	case persistence.GMGiftDisable:
		req := new(pb.GmGiftCodeDisableRequest)
		if len(q) != 0 || !giftBody(w, r, req, "requestId", "reason") {
			return giftCall{}, false
		}
		req.BatchId, req.Access, req.SessionVersion = id, meta, version
		return giftCall{"disable", req, new(pb.GmGiftCodeDisableResponse)}, persistence.ValidGMGiftDisable(req)
	case persistence.GMGiftExport:
		req := &pb.GmGiftCodeExportRequest{BatchId: id, Access: meta, SessionVersion: version}
		return giftCall{"export", req, new(pb.GmGiftCodeExportResponse)}, len(q) == 0 && id > 0
	}
	page, size := int32(1), int32(20)
	for k, v := range q {
		if len(v) != 1 {
			return giftCall{}, false
		}
		n := giftNumber(v[0])
		if n <= 0 || k != "batchId" && n > 1<<31-1 {
			return giftCall{}, false
		}
		switch k {
		case "page":
			page = int32(n)
		case "pageSize":
			size = int32(n)
		case "batchId":
			id = n
		default:
			return giftCall{}, false
		}
	}
	if !persistence.ValidGMGiftPage(page, size) {
		return giftCall{}, false
	}
	if op == persistence.GMGiftBatches {
		req := &pb.GmGiftCodeBatchListRequest{Page: page, PageSize: size, Access: meta, SessionVersion: version}
		return giftCall{"batches", req, new(pb.GmGiftCodeBatchListResponse)}, id == 0
	}
	req := &pb.GmGiftCodeListRequest{BatchId: id, Page: page, PageSize: size, Access: meta, SessionVersion: version}
	return giftCall{"codes", req, new(pb.GmGiftCodeListResponse)}, op == persistence.GMGiftCodes && id > 0
}

var giftMask = regexp.MustCompile("^GC-[*]{4}[0-9A-HJKMNP-TV-Z]{3}$")
var giftPlain = regexp.MustCompile("^GC-[0-9A-HJKMNP-TV-Z]{16}$")

// valid 拒绝错批、错号、截断和未脱敏的列表回包。不会透传原始 RPC 数据和错误。
func (call giftCall) valid() bool {
	switch out := call.out.(type) {
	case *pb.GmGiftCodeCreateResponse:
		req := call.in.(*pb.GmGiftCodeCreateRequest)
		if out.RequestId != req.RequestId || out.BatchId <= 0 || out.Count != req.Count || len(out.Codes) != int(req.Count) {
			return false
		}
		for _, v := range out.Codes {
			if v.GetCodeId() <= 0 || !giftPlain.MatchString(v.Code) {
				return false
			}
		}
	case *pb.GmGiftCodeDisableResponse:
		req := call.in.(*pb.GmGiftCodeDisableRequest)
		return out.RequestId == req.RequestId && out.BatchId == req.BatchId && out.Status == "disabled"
	case *pb.GmGiftCodeExportResponse:
		if out.BatchId != call.in.(*pb.GmGiftCodeExportRequest).BatchId || len(out.Codes) == 0 || len(out.Codes) > 10000 {
			return false
		}
		for _, v := range out.Codes {
			if v.GetCodeId() <= 0 || !giftPlain.MatchString(v.Code) {
				return false
			}
		}
	case *pb.GmGiftCodeBatchListResponse:
		req := call.in.(*pb.GmGiftCodeBatchListRequest)
		if out.Page != req.Page || out.PageSize != req.PageSize || len(out.List) > int(req.PageSize) || out.Total < int64(len(out.List)) {
			return false
		}
		for _, v := range out.List {
			if v.GetId() <= 0 || v.Count < 1 || v.Count > 10000 {
				return false
			}
		}
	case *pb.GmGiftCodeListResponse:
		req := call.in.(*pb.GmGiftCodeListRequest)
		if out.Page != req.Page || out.PageSize != req.PageSize || len(out.List) > int(req.PageSize) || out.Total < int64(len(out.List)) {
			return false
		}
		for _, v := range out.List {
			if v.GetCodeId() <= 0 || !giftMask.MatchString(v.CodeMasked) || v.RedeemedCount < 0 || v.MaxRedemptions < 1 || v.RedeemedCount > v.MaxRedemptions {
				return false
			}
		}
	default:
		return false
	}
	return true
}
