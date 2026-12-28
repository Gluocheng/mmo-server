package gmapp

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	cproto "github.com/cherry-game/cherry/net/proto"
	"github.com/example/mmo-server/internal/code"
	"github.com/example/mmo-server/internal/persistence"
	"github.com/example/mmo-server/internal/persistence/model"
	"google.golang.org/protobuf/proto"
)

// TestGMSessionOutage 使用同一份 Cookie 依次验证正常、故障、恢复和真实过期，禁止用令牌掩盖故障。
func TestGMSessionOutage(t *testing.T) {
	a, db := mailTestApp(t)
	mr := persistence.UseRedisForTest(t)
	sess := persistence.GMSession{UserID: 9007199254740993, Username: "alice", Role: persistence.GMRoleAdmin}
	if err := persistence.PutGMSession("alice", sess, time.Minute); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	a.registerRoutes(mux)
	mux.HandleFunc("/protected", a.requireAuth(func(http.ResponseWriter, *http.Request) {
		t.Fatal("会话故障时仍执行了受保护的处理器")
	}))
	// 只允许健康状态的上下文查询进入进程内桩，写请求和令牌降级一律不得转发。
	ask := func(path, header string, want int) errorRsp {
		t.Helper()
		r := httptest.NewRequest(http.MethodGet, path, nil)
		r.AddCookie(&http.Cookie{Name: gmSessionCookie, Value: "alice"})
		if path == "/gm/mail/send-all" {
			r = mailHTTP("POST", "send-all", `{"title":"a","content":"b","requestId":"`+mailTestID+`"}`, "alice")
		}
		if header == "token" || header == "both" {
			r.Header.Set("X-GM-Token", "machine")
		}
		if header == "bearer" || header == "both" {
			r.Header.Set("Authorization", "Bearer machine")
		}
		w := httptest.NewRecorder()
		if op, ok := strings.CutPrefix(r.URL.Path, "/gm/mail/"); ok {
			a.handleMail(w, r, op, func(domain, method string, msg proto.Message) (*cproto.Response, error) {
				if want != http.StatusOK || op != "context" {
					t.Fatalf("%s 被意外转发", op)
				}
				return mailLoop(domain, method, msg)
			})
		} else {
			mux.ServeHTTP(w, r)
		}
		var rsp errorRsp
		if w.Code != want || w.Header().Get("Set-Cookie") != "" || strings.Contains(w.Body.String(), "private-marker") ||
			json.Unmarshal(w.Body.Bytes(), &rsp) != nil {
			t.Errorf("%s %s 实际 HTTP %d，预期 %d，或响应泄露内部信息、修改 Cookie", path, header, w.Code, want)
		}
		return rsp
	}
	healthy := func() {
		t.Helper()
		for _, path := range []string{"/gm/auth/me", "/gm/mail/context"} {
			if ask(path, "", 200).Code != code.OK {
				t.Fatal("原会话应可用", path)
			}
		}
	}
	healthy()
	mr.SetError("ERR private-marker")
	if _, err := persistence.GetGMSession("alice"); err != persistence.ErrGMSessionUnavailable {
		t.Error("会话故障被误报为过期或泄露了原始错误")
	}
	for _, header := range []string{"", "token", "bearer", "both"} {
		for _, path := range []string{"/gm/auth/me", "/gm/users", "/gm/ops/logs", "/protected", "/gm/mail/context", "/gm/mail/job?jobId=1", "/gm/mail/send-all"} {
			got := ask(path, header, 503)
			if strings.HasPrefix(path, "/gm/mail/") {
				if got.Code != code.MailFailed || got.Message != "mail result unconfirmed" {
					t.Errorf("%s 邮件故障响应错误", path)
				}
			} else if got.Code != code.LoginFail || got.Message != "session unavailable" {
				t.Errorf("%s 通用故障响应错误", path)
			}
		}
	}
	var count int64
	if err := db.Model(&model.GMOpLog{}).Count(&count).Error; err != nil || count != 0 {
		t.Fatalf("会话故障产生了业务审计 %d: %v", count, err)
	}
	mr.SetError("")
	healthy()
	ask("/gm/mail/job?jobId=1", "token", 403)
	mr.FastForward(2 * time.Minute)
	if _, err := persistence.GetGMSession("alice"); !errors.Is(err, persistence.ErrGMSessionGone) {
		t.Fatal("真实 TTL 到期未识别")
	}
	for _, path := range []string{"/gm/auth/me", "/gm/ops/logs", "/gm/mail/context"} {
		if ask(path, "", 401).Code != code.GmUnauthorized {
			t.Error("过期响应错误", path)
		}
	}
	ask("/gm/mail/job?jobId=1", "bearer", 403)
	ask("/gm/ops/logs", "token", 200)

	// 键仍存在但缺少有效账号信息时，也不能采信其他凭据或通知客户端清理未决单。
	if err := persistence.PutGMSession("alice", persistence.GMSession{}, time.Minute); err != nil {
		t.Fatal(err)
	}
	ask("/gm/auth/me", "token", 503)
	ask("/gm/mail/context", "", 503)
}
