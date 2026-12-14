package gmapp

import (
	"io"
	"net/http"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/example/mmo-server/internal/code"
	pb "github.com/example/mmo-server/internal/protocolpb/gen"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
)

// registerMailRoutes 读写接口均沿用公告的运营身份认证。
func (a *App) registerMailRoutes(mux *http.ServeMux) {
	for _, op := range []string{"send", "send-all", "resume", "job", "list", "claims"} {
		mux.HandleFunc("/gm/mail/"+op, a.requireAuth(func(w http.ResponseWriter, r *http.Request) {
			a.handleMail(w, r, op)
		}))
	}
}

// handleMail 将发送范围绑定到路由，客户端不能覆盖操作人。
func (a *App) handleMail(w http.ResponseWriter, r *http.Request, op string) {
	write := op == "send" || op == "send-all" || op == "resume"
	if write && r.Method != http.MethodPost || !write && r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, errorRsp{Code: code.GmBadRequest, Message: "method not allowed"})
		return
	}
	var req, rsp proto.Message
	if op == "resume" {
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
		m := new(pb.GmMailResumeRequest)
		if err != nil || protojson.Unmarshal(body, m) != nil || m.JobId <= 0 || m.PauseVersion <= 0 ||
			strings.TrimSpace(m.RequestId) == "" || utf8.RuneCountInString(m.RequestId) > 128 ||
			strings.TrimSpace(m.Reason) == "" || utf8.RuneCountInString(m.Reason) > 256 {
			writeJSON(w, http.StatusBadRequest, errorRsp{Code: code.MailInvalid, Message: "invalid jobId, pauseVersion, requestId or reason"})
			return
		}
		// 恢复审计仅信任鉴权身份，忽略请求体中的操作人。
		m.Operator = operatorFrom(r)
		req, rsp = m, new(pb.GmMailJobResponse)
	} else if write {
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
		m := new(pb.GmMailSendRequest)
		if err != nil || protojson.Unmarshal(body, m) != nil || strings.TrimSpace(m.RequestId) == "" ||
			strings.TrimSpace(m.Title) == "" || strings.TrimSpace(m.Content) == "" || utf8.RuneCountInString(m.Title) > 64 || utf8.RuneCountInString(m.Content) > 2000 || m.Days < 0 ||
			op == "send" && m.PlayerId <= 0 || op == "send-all" && m.PlayerId != 0 {
			writeJSON(w, http.StatusBadRequest, errorRsp{Code: code.MailInvalid, Message: "invalid mail"})
			return
		}
		m.Operator = operatorFrom(r)
		req, rsp = m, new(pb.GmMailSendResponse)
	} else {
		q := r.URL.Query()
		m := new(pb.GmMailQueryRequest)
		// 缺省分页由游戏服补齐，显式传入的编号和分页必须为正数。
		for _, key := range []string{"playerId", "jobId", "page", "pageSize"} {
			if !q.Has(key) {
				continue
			}
			bits := 64
			if key == "page" || key == "pageSize" {
				bits = 32
			}
			n, err := strconv.ParseInt(q.Get(key), 10, bits)
			if err != nil || n <= 0 || key == "pageSize" && n > 100 {
				writeJSON(w, http.StatusBadRequest, errorRsp{Code: code.MailInvalid, Message: "invalid " + key})
				return
			}
			switch key {
			case "playerId":
				m.PlayerId = n
			case "jobId":
				m.JobId = n
			case "page":
				m.Page = int32(n)
			case "pageSize":
				m.PageSize = int32(n)
			}
		}
		if op == "job" && m.JobId == 0 || op == "claims" && m.PlayerId == 0 {
			writeJSON(w, http.StatusBadRequest, errorRsp{Code: code.MailInvalid, Message: "missing id"})
			return
		}
		req = m
		switch op {
		case "job":
			rsp = new(pb.GmMailJobResponse)
		case "list":
			rsp = new(pb.GmMailListResponse)
		case "claims":
			rsp = new(pb.GmMailClaimsResponse)
		}
	}
	result, err := a.callRemote("mail", op, req)
	a.writeProtoResult(w, "mail."+op, err, result, rsp)
}
