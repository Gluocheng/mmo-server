package gmapp

import (
	"encoding/json"
	"net/http"
	"strconv"

	"github.com/example/mmo-server/internal/code"
	"github.com/example/mmo-server/internal/gmmail"
	"github.com/example/mmo-server/internal/persistence"
	pb "github.com/example/mmo-server/internal/protocolpb/gen"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/emptypb"
)

// writeMailFailure 只传递明确的业务码。未知的框架错误、空包和损坏响应都须待核对。
func writeMailFailure(w http.ResponseWriter, c int32, local bool) {
	status := http.StatusOK
	message := "mail operation rejected"
	switch c {
	case code.GmSessionUnavailable:
		status, message = http.StatusServiceUnavailable, "session unavailable"
	case code.GmUnauthorized:
		status = http.StatusUnauthorized
	case code.GmForbidden:
		status = http.StatusForbidden
	case code.MailInvalid, code.GmBadRequest, code.MailConflict:
		if local {
			status = http.StatusBadRequest
		}
	case code.MailMissing, code.MailExpired, code.PlayerNotFound, code.GmTargetNotFound:
	default:
		c = code.MailFailed
		message = "mail result unconfirmed"
		if local {
			status = http.StatusServiceUnavailable
		}
	}
	writeJSON(w, status, errorRsp{Code: c, Message: message})
}

// validMailReply 不接受缺少对应编号、范围混淆或任务矛盾的成功回执。
func validMailReply(op string, req, out proto.Message) bool {
	switch v := out.(type) {
	case *emptypb.Empty:
		return op == "context"
	case *pb.GmPlayerQueryResponse:
		return len(v.List) == 1 && v.List[0] != nil && v.List[0].PlayerId == req.(*pb.GmPlayerQueryRequest).PlayerId && v.List[0].Name != ""
	case *pb.GmMailSendResponse:
		return v.MailId > 0 && (op == "send" && v.PlayerMailId > 0 && v.JobId == 0 || op == "send-all" && v.JobId > 0 && v.PlayerMailId == 0)
	case *pb.GmMailJobResponse:
		if v.JobId <= 0 || v.MailId <= 0 || v.Success < 0 || v.Success > v.Total || v.Failed < 0 || v.Failed > v.Total-v.Success ||
			v.PauseVersion < 0 || v.Retries < 0 || v.ConsecutiveFailures < 0 || v.CreatedAt <= 0 || v.UpdatedAt <= 0 {
			return false
		}
		if op == "resume" {
			r := req.(*pb.GmMailResumeRequest)
			return r.JobId == v.JobId && r.PauseVersion == v.PauseVersion && v.Status == "pending"
		}
		if req.(*pb.GmMailQueryRequest).JobId != v.JobId {
			return false
		}
		switch v.Status {
		case "completed":
			return v.Success == v.Total && v.Failed == 0
		case "paused":
			return v.PauseVersion > 0
		case "running", "pending", "retrying", "expired":
			return true
		}
	case *pb.GmMailListResponse:
		q := req.(*pb.GmMailQueryRequest)
		if !validMailPage(q, v.Total, len(v.List)) {
			return false
		}
		for _, r := range v.List {
			if r == nil || r.MailId <= 0 || r.JobId < 0 || r.PlayerId < 0 || r.PlayerMailId < 0 || r.Source == "" || r.MailType == "" ||
				r.CreatedAt <= 0 || r.ExpireAt < 0 || q.PlayerId > 0 && (r.PlayerId != q.PlayerId || r.PlayerMailId <= 0) {
				return false
			}
			for _, it := range r.Items {
				if it == nil || it.ItemId <= 0 || it.Count <= 0 {
					return false
				}
			}
		}
		return true
	case *pb.GmMailClaimsResponse:
		q := req.(*pb.GmMailQueryRequest)
		if !validMailPage(q, v.Total, len(v.List)) {
			return false
		}
		for _, r := range v.List {
			if r == nil || r.PlayerId != q.PlayerId || r.Id <= 0 || r.MailId <= 0 || r.PlayerMailId <= 0 || r.CreatedAt <= 0 {
				return false
			}
		}
		return true
	}
	return false
}

// validMailPage 合法的空页由总量和偏移共同确定，不能把解码失败当空表。
func validMailPage(q *pb.GmMailQueryRequest, total int64, n int) bool {
	size := int64(q.PageSize)
	if size == 0 {
		size = 20
	}
	offset := int64(max(q.Page-1, 0)) * size
	return total >= 0 && int64(n) == min(size, max(int64(0), total-offset))
}

// writeMailSuccess 用 ProtoJSON 保留十进制 int64 和显式零值。机器查询只构造允许公开的五个字段。
func writeMailSuccess(w http.ResponseWriter, op string, a gmmail.Access, env string, limit int, out proto.Message) {
	fields := map[string]any{}
	switch v := out.(type) {
	case *pb.GmMailJobResponse:
		if a.Token {
			decimal := func(n int64) string { return strconv.FormatInt(n, 10) }
			writeJSON(w, http.StatusOK, map[string]any{"code": 0, "message": "ok", "jobId": decimal(v.JobId), "status": v.Status, "total": decimal(v.Total), "success": decimal(v.Success), "failed": decimal(v.Failed)})
			return
		}
		v.LastError = persistence.SafeJobError(v.LastError)
	case *pb.GmMailClaimsResponse:
		for _, r := range v.List {
			r.Items = persistence.SafeClaimItems(r.Items, r.MailId)
		}
	}
	raw, e := protoJSON.Marshal(out)
	if e != nil || json.Unmarshal(raw, &fields) != nil || fields == nil {
		writeMailFailure(w, code.MailFailed, true)
		return
	}
	fields["code"], fields["message"] = 0, "ok"
	if op == "context" || op == "player" || op == "job" {
		fields["targetId"] = a.TargetID
	}
	if op == "context" {
		fields["userId"] = strconv.FormatInt(a.UserID, 10)
		fields["username"], fields["role"] = a.Username, a.Role
		fields["environment"], fields["remoteSubject"], fields["maxItems"] = env, a.Route, limit
	}
	writeJSON(w, http.StatusOK, fields)
}
