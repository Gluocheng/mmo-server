package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"
)

// mailUser 会话与预览头分开，便于模拟切换账号后保留旧预览的浏览器。
type mailUser struct {
	id, name, role, cookie, route, target string
	token, bearer                         bool
}

type mailInput map[string]any
type mailResult struct {
	http                                                                                 int
	code                                                                                 int
	logs                                                                                 *logPage
	setCookie                                                                            bool
	err                                                                                  error
	fields                                                                               map[string]json.RawMessage
	cookie                                                                               string
	Code                                                                                 *int
	UserID, Username, Role, Environment, TargetID, RemoteSubject                         string
	MaxItems                                                                             int
	NATSConnected                                                                        bool
	MailID, PlayerMailID, JobID, Status, Total, Success, Failed, PauseVersion, LastError string
	List                                                                                 []struct {
		ID, PlayerID, MailID, PlayerMailID, JobID, Name string
		Deleted                                         *bool
		Items                                           json.RawMessage
	}
}

// hit 只请求通过 health 核验过的独立 GM。并发场景先收集结果，再在主测试协程断言。
func (h *mailLab) hit(u mailUser, path string, b mailInput) mailResult {
	var result mailResult
	method := "GET"
	var buf bytes.Buffer
	if b != nil {
		method = "POST"
		if e := json.NewEncoder(&buf).Encode(b); e != nil {
			result.err = fmt.Errorf("本轮请求编码失败")
			return result
		}
	}
	req, e := http.NewRequest(method, "http://"+h.addr["gm-1"]+"/gm/"+path, &buf)
	if e != nil {
		result.err = fmt.Errorf("临时路由错误")
		return result
	}
	req.Header.Set("Content-Type", "application/json")
	if u.cookie != "" {
		req.AddCookie(&http.Cookie{Name: "gm_session", Value: u.cookie})
	}
	if u.token {
		req.Header.Set("X-GM-Token", h.gmToken)
	}
	if u.bearer {
		req.Header.Set("Authorization", "Bearer "+h.gmToken)
	}
	if b != nil && strings.HasPrefix(path, "mail/") && u.id != "" {
		req.Header.Set("X-GM-Mail-User-Id", u.id)
		req.Header.Set("X-GM-Mail-Route", u.route)
		req.Header.Set("X-GM-Mail-Target", u.target)
	}
	r, e := h.client.Do(req)
	if e != nil {
		result.err = fmt.Errorf("本轮 HTTP 请求失败")
		return result
	}
	defer r.Body.Close()
	result.http = r.StatusCode
	result.setCookie = len(r.Header.Values("Set-Cookie")) != 0
	raw, e := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	for _, s := range []string{privateMarker, "@tcp(", h.gmToken, h.gmPass, h.player.name, h.player.uuid, u.cookie, h.pu["10001"].Pass, h.pu["gm-1"].Pass, h.services.pass, h.redisPass} {
		if s != "" && bytes.Contains(raw, []byte(s)) {
			result.err = fmt.Errorf("响应泄漏敏感原文")
			return result
		}
	}
	// 操作日志沿用普通 JSON 数字，单独解码以保留邮件 ProtoJSON 的字符串编号校验。
	if path == "ops/logs" || strings.HasPrefix(path, "ops/logs?") {
		result.logs = new(logPage)
		if e != nil || json.Unmarshal(raw, result.logs) != nil || result.logs.Code == nil {
			result.err = fmt.Errorf("操作日志回执格式错误")
			return result
		}
		result.logs.exposesMail = bytes.Contains(raw, []byte("mail.")) || bytes.Contains(raw, []byte(mailLogMarker))
		if (u.token || u.bearer) && result.logs.exposesMail {
			result.err = fmt.Errorf("令牌可见邮件审计字段")
			return result
		}
		result.code = *result.logs.Code
		return result
	}
	if e != nil || json.Unmarshal(raw, &result) != nil || json.Unmarshal(raw, &result.fields) != nil || result.Code == nil {
		result.err = fmt.Errorf("HTTP %d 回执不符合顶层 JSON 或 int64 字符串约定", r.StatusCode)
		return result
	}
	result.code = *result.Code
	for _, c := range r.Cookies() {
		if c.Name == "gm_session" && c.HttpOnly {
			result.cookie = c.Value
		}
	}
	return result
}

// call 校验传输与响应结构，业务成功或拒绝另外判断。
func (h *mailLab) call(t *testing.T, u mailUser, path string, b mailInput) mailResult {
	t.Helper()
	r := h.hit(u, path, b)
	if r.err != nil {
		t.Fatalf("%s %v", path, r.err)
	}
	return r
}

// ok 不把 HTTP 200 携带的失败业务码、网络错误当成成功。
func (r mailResult) ok(t *testing.T) mailResult {
	t.Helper()
	if r.err != nil || r.http != 200 || r.code != 0 {
		t.Fatalf("预期成功，实际 HTTP=%d code=%d err=%v", r.http, r.code, r.err)
	}
	return r
}

// reject 限定预期 HTTP 集合，拒绝空响应、非业务错误及意外成功。
func (r mailResult) reject(t *testing.T, status ...int) {
	t.Helper()
	for _, v := range status {
		if r.err == nil && r.http == v && r.code != 0 {
			return
		}
	}
	t.Fatalf("预期拒绝 %v，实际 HTTP=%d code=%d err=%v", status, r.http, r.code, r.err)
}

// business 精确检查 game 的结果，拒绝用接口不存在或权限不足冒充业务断言。
func (r mailResult) business(t *testing.T, n int) {
	t.Helper()
	if r.err != nil || r.code != n || r.http != 200 && r.http != 400 {
		t.Fatalf("预期业务码 %d，实际 HTTP=%d code=%d err=%v", n, r.http, r.code, r.err)
	}
}

// login 从独立数据库连接取得预期账号。不从待测 context 自行生成预期值。
func (h *mailLab) login(t *testing.T, name, password, role string) mailUser {
	t.Helper()
	var id string
	must(t, h.player.QueryRow("SELECT id FROM gm_users WHERE username=? AND role=? AND disabled=0", name, role).Scan(&id))
	r := h.call(t, mailUser{}, "auth/login", mailInput{"username": name, "password": password}).ok(t)
	if r.cookie == "" || r.Username != name || r.Role != role {
		t.Fatal("隔离账号登录失败")
	}
	return mailUser{id: id, name: name, role: role, cookie: r.cookie, target: h.target, route: h.route}
}

// newMailID 使用独立标准 UUID，绑定本轮目标。
func (h *mailLab) newMailID() string {
	return h.target + ":" + token(4) + "-" + token(2) + "-4" + token(2)[1:] + "-8" + token(2)[1:] + "-" + token(6)
}

// body 同时带上伪造的操作者，服务端必须使用具名会话中核实过的真实账号。
func (h *mailLab) body(op string) mailInput {
	m := mailInput{"requestId": h.newMailID(), "operator": "forged"}
	if op == "resume" {
		m["jobId"], m["pauseVersion"], m["reason"] = "1", "1", "已修复并复核"
		return m
	}
	m["title"], m["content"], m["days"] = "集成测试", mailBody, 30
	if op == "send" {
		m["playerId"] = largePlayer
	}
	return m
}

// mailState 允许单独增加拒绝审计，其他业务记录和恢复凭证必须保持完全一致。
func mailState(t *testing.T, d *database) snapshot {
	t.Helper()
	result := snapshot{}
	for _, table := range []string{"mails", "mail_attachments", "player_mails", "mail_claim_logs", "mail_delivery_jobs", "mail_delivery_targets", "mail_resume_receipts"} {
		result[table] = strings.Join(rowsOf(t, d.DB, "SELECT * FROM "+table), "\n")
	}
	return result
}

// expectCount 使用独立连接查数据库证据，不输出行内容。
func mailCount(t *testing.T, d *database, n int, q string, args ...any) {
	t.Helper()
	var got int
	must(t, d.QueryRow(q, args...).Scan(&got))
	if got != n {
		t.Fatalf("行数不符，预期 %d 实际 %d", n, got)
	}
}

// checkedID 校验非零主键且不丢失精度。
func checkedID(t *testing.T, id string) int64 {
	t.Helper()
	n, e := strconv.ParseInt(id, 10, 64)
	if e != nil || n < 1 || strconv.FormatInt(n, 10) != id {
		t.Fatal("编号为空或超界")
	}
	return n
}
