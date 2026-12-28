package gmapp

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	cproto "github.com/cherry-game/cherry/net/proto"
	"github.com/example/mmo-server/internal/gmmail"
	"github.com/example/mmo-server/internal/persistence"
	"github.com/example/mmo-server/internal/persistence/model"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/wrapperspb"
	"gorm.io/gorm"
)

const mailUserID = "9007199254740993"

var testTarget = strings.Repeat("d", 64)
var mailTestID = testTarget + ":a62fbdf8-66f8-46f8-baf6-098014ffb38f"

// mailTestApp 所有身份、玩家及任务只存放在独立 SQLite 库和进程内会话中。
func mailTestApp(t *testing.T) (*App, *gorm.DB) {
	t.Helper()
	db := persistence.UseMemoryDBForTest(t)
	for _, u := range []model.GMUser{{ID: 9007199254740993, Username: "alice", Role: "admin"}, {ID: 2, Username: "bob", Role: "operator"}} {
		if err := db.Create(&u).Error; err != nil {
			t.Fatal(err)
		}
		if err := persistence.PutGMSession(u.Username, persistence.GMSession{UserID: u.ID, Username: u.Username, Role: u.Role}, time.Minute); err != nil {
			t.Fatal(err)
		}
	}
	a := New("", "", "", "", "machine")
	a.remoteSubject = "isolated"
	return a, db
}

// mailHTTP 构造具名请求，默认带预览时的管理员和目标，故意切号时保留旧头。
func mailHTTP(method, op, body, who string) *http.Request {
	r := httptest.NewRequest(method, "/gm/mail/"+op, strings.NewReader(body))
	if who == "machine" {
		r.Header.Set("X-GM-Token", who)
	} else if who != "" {
		r.AddCookie(&http.Cookie{Name: gmSessionCookie, Value: who})
	}
	if method == "POST" {
		r.Header.Set("X-GM-Mail-User-Id", mailUserID)
		r.Header.Set("X-GM-Mail-Route", "isolated")
		r.Header.Set("X-GM-Mail-Target", testTarget)
	}
	return r
}

// mailLoop 模拟 Cherry 传输，仍须经过实际的游戏服事务与内部编解码。
func mailLoop(domain, method string, msg proto.Message) (*cproto.Response, error) {
	if domain != "mail" || method != gmmail.Method {
		return nil, errors.New("unexpected route")
	}
	op, a, m, ok := gmmail.DecodeCall(msg.(*wrapperspb.BytesValue))
	if !ok {
		return nil, errors.New("bad request")
	}
	out, c := persistence.ManageMail(context.Background(), op, a, m, nil)
	if c != 0 {
		return &cproto.Response{Code: c}, nil
	}
	packet, e := gmmail.Encode(op, a, out, 10)
	if e != nil {
		return nil, e
	}
	raw, e := proto.Marshal(packet)
	return &cproto.Response{Data: raw}, e
}

// TestGMMailHTTP 覆盖混合凭证、过期、共享令牌、越权、路由目标漂移、参数和方法。
func TestGMMailHTTP(t *testing.T) {
	a, db := mailTestApp(t)
	mux := http.NewServeMux()
	a.registerRoutes(mux)
	const resume = `{"jobId":"1","pauseVersion":"1","reason":"已修复","requestId":"ID"}`
	valid := `{"title":"补偿","content":"请查收","requestId":"ID"}`
	for _, tc := range []struct {
		method, path, body, who string
		want                    int
	}{
		{"GET", "context", "", "", 401}, {"GET", "context", "", "expired", 401}, {"GET", "context", "", "alice", 503},
		{"POST", "send-all", valid, "bob", 403}, {"POST", "resume", resume, "bob", 403},
		{"POST", "send-all", valid, "alice", 503}, {"POST", "send", valid, "alice", 400},
		{"POST", "send-all", `{"playerId":1,"title":"a","content":"b","requestId":"ID"}`, "alice", 400},
		{"POST", "resume", resume, "alice", 503}, {"POST", "resume", strings.Replace(resume, "已修复", "  ", 1), "alice", 400},
		{"POST", "resume", strings.Replace(resume, "已修复", strings.Repeat("长", 257), 1), "alice", 400},
		{"POST", "resume", strings.Replace(resume, `"pauseVersion":"1"`, `"pauseVersion":"0"`, 1), "alice", 400},
		{"POST", "resume", strings.Replace(resume, "ID", "old-id", 1), "alice", 400},
		{"GET", "resume", "", "alice", 405}, {"GET", "send", "", "alice", 405}, {"POST", "list", "", "alice", 405},
		{"GET", "job?jobId=1", "", "machine", 503}, {"GET", "job", "", "machine", 400}, {"GET", "claims?playerId=2&page=1&pageSize=20", "", "bob", 503},
		{"GET", "claims?playerId=-1", "", "alice", 400}, {"GET", "list", "", "bob", 503}, {"GET", "list?pageSize=101", "", "alice", 400},
		{"GET", "list?playerId=1&playerId=2", "", "alice", 400},
	} {
		r := mailHTTP(tc.method, tc.path, strings.Replace(tc.body, "ID", mailTestID, 1), tc.who)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		if w.Code != tc.want {
			t.Errorf("%s %s %s got %d want %d", tc.method, tc.path, tc.who, w.Code, tc.want)
		}
	}
	for _, op := range []string{"context", "send", "send-all", "resume", "list", "claims"} {
		method := "GET"
		if gmmail.Write(op) {
			method = "POST"
		}
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, mailHTTP(method, op, "{}", "machine"))
		if w.Code != 403 {
			t.Error(op, w.Code)
		}
	}
	for _, tc := range []struct {
		k, v string
		want int
	}{
		{"X-GM-Token", "machine", 403}, {"Authorization", "Bearer machine", 403}, {"X-GM-Mail-User-Id", "2", 403},
		{"X-GM-Mail-Route", "else", 400}, {"X-GM-Mail-Target", strings.Repeat("f", 64), 400}, {"X-GM-Mail-Target", "", 400},
	} {
		r := mailHTTP("POST", "send-all", strings.Replace(valid, "ID", mailTestID, 1), "alice")
		r.Header.Set(tc.k, tc.v)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		if w.Code != tc.want {
			t.Errorf("%s: %d", tc.k, w.Code)
		}
	}
	if e := db.Model(&model.GMUser{}).Where("username=?", "alice").Update("disabled", true).Error; e != nil {
		t.Fatal(e)
	}
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, mailHTTP("GET", "context", "", "alice"))
	if w.Code != 403 {
		t.Error("禁用后仍可用")
	}
}

// TestMailEnvelope 覆盖合法空页、大编号、纯令牌裁剪和旧共享邮件的安全回执。
func TestMailEnvelope(t *testing.T) {
	a, db := mailTestApp(t)
	ask := func(method, path, body, who string) map[string]any {
		t.Helper()
		w := httptest.NewRecorder()
		a.handleMail(w, mailHTTP(method, path, body, who), strings.Split(path, "?")[0], mailLoop)
		var got map[string]any
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &got) != nil || got["code"] != float64(0) {
			t.Fatal(path, w.Code, w.Body.String())
		}
		return got
	}
	c := ask("GET", "context", "", "alice")
	if c["userId"] != mailUserID || c["targetId"] != testTarget || c["environment"] != "mmo-dev" || c["maxItems"] != float64(10) {
		t.Fatal(c)
	}
	l := ask("GET", "list", "", "bob")
	if l["total"] != "0" || len(l["list"].([]any)) != 0 {
		t.Fatal(l)
	}
	r := ask("POST", "send-all", `{"title":"补偿","content":"请查收","operator":"forged","requestId":"`+mailTestID+`"}`, "alice")
	if r["jobId"] != "1" || r["playerMailId"] != "0" {
		t.Fatal(r)
	}
	j := ask("GET", "job?jobId=1", "", "machine")
	if len(j) != 7 || j["jobId"] != "1" || j["status"] != "completed" || j["success"] != "0" || j["failed"] != "0" || j["total"] != "0" {
		t.Fatal(j)
	}
	if err := db.Model(&model.MailDeliveryJob{}).Where("id=1").Update("last_error", "sensitive-marker").Error; err != nil {
		t.Fatal(err)
	}
	j = ask("GET", "job?jobId=1", "", "bob")
	if j["targetId"] != testTarget || strings.Contains(j["lastError"].(string), "sensitive-marker") {
		t.Fatal(j)
	}
	const id int64 = 9007199254740993
	if err := db.Create(&model.Player{PlayerID: id, UID: 7, Name: "角色"}).Error; err != nil {
		t.Fatal(err)
	}
	p := ask("GET", "player?playerId="+mailUserID, "", "bob")
	if p["targetId"] != testTarget || p["list"].([]any)[0].(map[string]any)["playerId"] != mailUserID {
		t.Fatal(p)
	}
	single := `{"title":"通知","content":"正文","playerId":"` + mailUserID + `","requestId":"` + strings.Replace(mailTestID, "a62fbdf8", "862fbdf8", 1) + `"}`
	req := mailHTTP("POST", "send", single, "bob")
	req.Header.Set("X-GM-Mail-User-Id", "2")
	w := httptest.NewRecorder()
	a.handleMail(w, req, "send", mailLoop)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"playerMailId":"1"`) {
		t.Fatal(w.Body.String())
	}
}

// TestMailBadReply 即便框架报告成功，也不能把空包、错误动作、缺标记和损坏载荷当成合法空表。
func TestMailBadReply(t *testing.T) {
	a, _ := mailTestApp(t)
	for _, b := range [][]byte{nil, {0xff}, {10, 2, '{', '}'}} {
		w := httptest.NewRecorder()
		a.handleMail(w, mailHTTP("GET", "list", "", "alice"), "list", func(string, string, proto.Message) (*cproto.Response, error) { return &cproto.Response{Data: b}, nil })
		if w.Code < 500 || !strings.Contains(w.Body.String(), `"code":40076`) {
			t.Fatal(w.Code, w.Body.String())
		}
	}
	w := httptest.NewRecorder()
	a.handleMail(w, mailHTTP("GET", "list", "", "alice"), "list", func(string, string, proto.Message) (*cproto.Response, error) { return nil, errors.New("driver-marker") })
	if w.Code != 504 || strings.Contains(w.Body.String(), "driver-marker") {
		t.Fatal(w.Code, w.Body.String())
	}
}
