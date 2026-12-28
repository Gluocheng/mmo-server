package gmapp

import (
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"unicode/utf8"

	cproto "github.com/cherry-game/cherry/net/proto"
	"github.com/example/mmo-server/internal/code"
	"github.com/example/mmo-server/internal/gmmail"
	"github.com/example/mmo-server/internal/persistence"
	pb "github.com/example/mmo-server/internal/protocolpb/gen"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
)

// registerMailRoutes 统一使用严格会话，禁止 requireAuth 的共享令牌回退用于写入。
func (a *App) registerMailRoutes(mux *http.ServeMux) {
	for _, op := range []string{"context", "send", "send-all", "resume", "job", "list", "claims"} {
		mux.HandleFunc("/gm/mail/"+op, func(w http.ResponseWriter, r *http.Request) { a.handleMail(w, r, op, a.mailRemote) })
	}
}

// mailIdentity 禁用混合凭据、重复会话及令牌降级。机器仅可查看单任务计数。
func (a *App) mailIdentity(r *http.Request, op string) (gmmail.Access, int32) {
	var v gmmail.Access
	cookies := r.CookiesNamed(gmSessionCookie)
	n := len(r.Header.Values("X-GM-Token")) + len(r.Header.Values("Authorization"))
	if len(cookies) > 1 || len(cookies) == 0 && n > 1 {
		return v, code.GmForbidden
	}
	if len(cookies) == 0 {
		if n == 0 || a.token == "" || !a.tokenOK(r) {
			return v, code.GmUnauthorized
		}
		v.Token = true
		if op != "job" {
			return v, code.GmForbidden
		}
		return v, code.OK
	}
	s, e := persistence.GetGMSession(cookies[0].Value)
	// 故障时即便混带有效令牌也只能返回待核对，不能伪装成过期或降级成机器调用。
	if e != nil && !errors.Is(e, persistence.ErrGMSessionGone) {
		return v, code.MailFailed
	}
	if n > 0 {
		return v, code.GmForbidden
	}
	if e != nil {
		return v, code.GmUnauthorized
	}
	v.UserID, v.Username, v.Role = s.UserID, s.Username, s.Role
	if v.Role != persistence.GMRoleAdmin && (v.Role != persistence.GMRoleOperator || op == "send-all" || op == "resume") {
		return v, code.GmForbidden
	}
	return v, code.OK
}

// mailParams 仅解析业务载荷。操作人参数一律丢弃，游戏服核对同库账号后再注入。
func mailParams(w http.ResponseWriter, r *http.Request, op string) (proto.Message, bool) {
	m, _ := gmmail.Messages(op)
	if gmmail.Write(op) {
		raw, e := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
		if e != nil || protojson.Unmarshal(raw, m) != nil {
			return nil, false
		}
		switch v := m.(type) {
		case *pb.GmMailResumeRequest:
			v.Operator = ""
			return m, v.JobId > 0 && v.PauseVersion > 0 && strings.TrimSpace(v.Reason) != "" && utf8.RuneCountInString(v.Reason) <= 256
		case *pb.GmMailSendRequest:
			v.Operator = ""
			return m, strings.TrimSpace(v.Title) != "" && strings.TrimSpace(v.Content) != "" && utf8.RuneCountInString(v.Title) <= 64 &&
				utf8.RuneCountInString(v.Content) <= 2000 && v.Days >= 0 && (op == "send" && v.PlayerId > 0 || op == "send-all" && v.PlayerId == 0)
		}
		return nil, false
	}
	if op == "context" {
		return m, true
	}
	// 显式编号必须为正数，禁止重复参数和损坏的查询串退化成未筛选的全服结果。
	q, e := url.ParseQuery(r.URL.RawQuery)
	if e != nil {
		return nil, false
	}
	if op == "player" {
		player, err := strconv.ParseInt(q.Get("playerId"), 10, 64)
		return &pb.GmPlayerQueryRequest{PlayerId: player}, err == nil && player > 0 && len(q["playerId"]) == 1
	}
	v := m.(*pb.GmMailQueryRequest)
	for key, values := range q {
		bits := 64
		if key == "page" || key == "pageSize" {
			bits = 32
		}
		n, err := strconv.ParseInt(q.Get(key), 10, bits)
		if err != nil || n <= 0 || len(values) != 1 || (op == "job") != (key == "jobId") {
			return nil, false
		}
		switch key {
		case "playerId":
			v.PlayerId = n
		case "jobId":
			v.JobId = n
		case "page":
			v.Page = int32(n)
		case "pageSize":
			if n > 100 {
				return nil, false
			}
			v.PageSize = int32(n)
		default:
			return nil, false
		}
	}
	return m, (op != "job" || v.JobId > 0) && (op != "claims" || v.PlayerId > 0)
}

// mailAuditIDs 只提取类型受限的编号，业务号入库前还须按本库目标和 UUID 复核。
func mailAuditIDs(req proto.Message) (string, int64, int64) {
	switch v := req.(type) {
	case *pb.GmMailSendRequest:
		return v.RequestId, max(v.PlayerId, 0), 0
	case *pb.GmMailResumeRequest:
		return v.RequestId, 0, max(v.JobId, 0)
	}
	return "", 0, 0
}

// mailRPC 让 HTTP 逻辑可由进程内测试桩验证，生产始终由 callRemote 路由。
type mailRPC func(string, string, proto.Message) (*cproto.Response, error)

// mailRemote 不能将公开健康页的 HTTP 成功视为可以投递。
func (a *App) mailRemote(domain, method string, msg proto.Message) (*cproto.Response, error) {
	if a.natsConn == nil || !a.natsConn.IsConnected() {
		return nil, errNATSDisconnected
	}
	return a.callRemote(domain, method, msg)
}

// handleMail 在 HTTP、实际连接及游戏节点分别校验身份，不根据预览或 URL 推断玩家库。
func (a *App) handleMail(w http.ResponseWriter, r *http.Request, op string, rpc mailRPC) {
	w.Header().Set("Cache-Control", "no-store")
	access, c := a.mailIdentity(r, op)
	var requestID string
	var playerID, jobID int64
	reject := func(result int32) {
		// 本地拒绝只在 GM 已冻结的本库留痕，不把未经确认的请求头当作目标。
		audit := access
		audit.TargetID = ""
		persistence.RecordMailRejection(audit, op, requestID, playerID, jobID, result)
		writeMailFailure(w, result, true)
	}
	if c != code.OK {
		// 具名会话已确认但权限不足。沿用 1 MiB 和 ProtoJSON 限制，忽略解析结果对鉴权的影响。
		// 匿名、令牌和身份不明请求均不读正文，任何拒绝均不进入转发路径。
		if access.UserID > 0 && gmmail.Write(op) && r.Method == http.MethodPost {
			denied, _ := mailParams(w, r, op)
			requestID, playerID, jobID = mailAuditIDs(denied)
		}
		reject(c)
		return
	}
	write := gmmail.Write(op)
	if write && r.Method != http.MethodPost || !write && r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, errorRsp{Code: code.GmBadRequest, Message: "method not allowed"})
		return
	}
	req, ok := mailParams(w, r, op)
	requestID, playerID, jobID = mailAuditIDs(req)
	if !ok {
		reject(code.MailInvalid)
		return
	}
	access.Route = a.remoteSubject
	if access.Route == "" {
		reject(code.MailFailed)
		return
	}
	if write {
		expected := func(key, value string) bool { return len(r.Header.Values(key)) == 1 && r.Header.Get(key) == value }
		if !expected("X-GM-Mail-User-Id", strconv.FormatInt(access.UserID, 10)) {
			reject(code.GmForbidden)
			return
		}
		access.TargetID = r.Header.Get("X-GM-Mail-Target")
		if !expected("X-GM-Mail-Route", access.Route) || access.TargetID == "" || !expected("X-GM-Mail-Target", access.TargetID) {
			reject(code.MailConflict)
			return
		}
		if !gmmail.ValidID(requestID, access.TargetID) {
			reject(code.MailInvalid)
			return
		}
	}
	target, c := persistence.CheckMailAccess(r.Context(), op, access)
	if c != code.OK {
		reject(c)
		return
	}
	access.TargetID = target.ID
	envelope, e := gmmail.Encode(op, access, req, 0)
	if e != nil {
		reject(code.MailInvalid)
		return
	}
	reply, e := rpc("mail", gmmail.Method, envelope)
	if e != nil {
		status := http.StatusGatewayTimeout
		if errors.Is(e, errNATSDisconnected) {
			status = http.StatusServiceUnavailable
		}
		writeJSON(w, status, errorRsp{Code: code.MailFailed, Message: "mail service unavailable"})
		return
	}
	if reply == nil {
		writeMailFailure(w, code.MailFailed, true)
		return
	}
	if reply.Code != code.OK {
		// 只有业务明确拒绝才记失败，框架异常、超时和未确认回执绝不推断成业务失败。
		writeMailFailure(w, reply.Code, false)
		return
	}
	out, limit, valid := gmmail.DecodeReply(reply.Data, op, access)
	if !valid || !validMailReply(op, req, out) {
		writeMailFailure(w, code.MailFailed, true)
		return
	}
	writeMailSuccess(w, op, access, target.Environment, limit, out)
}
