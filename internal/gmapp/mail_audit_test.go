package gmapp

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	cproto "github.com/cherry-game/cherry/net/proto"
	"github.com/example/mmo-server/internal/code"
	"github.com/example/mmo-server/internal/persistence"
	"github.com/example/mmo-server/internal/persistence/model"
	"google.golang.org/protobuf/proto"
)

// TestMailLogVisibility 通过真实路由和会话中间件核对计数、分页、按动作筛选与令牌回退。
func TestMailLogVisibility(t *testing.T) {
	a, db := mailTestApp(t)
	mux := http.NewServeMux()
	a.registerRoutes(mux)
	for _, action := range []string{"bag.grant", "mail.send", "mail.send-all.replay", "mail.resume.reject", "mail.resume"} {
		detail := "visible"
		if strings.HasPrefix(action, "mail.") {
			detail = "private-mail-marker"
		}
		if err := db.Create(&model.GMOpLog{Operator: "bob", Action: action, Detail: detail}).Error; err != nil {
			t.Fatal(err)
		}
	}
	for _, who := range []string{"token", "bearer", "expired-token", "expired-bearer", "mixed", "duplicate", "alice", "bob", "disabled", "role-changed", "renamed", "deleted"} {
		t.Run(who, func(t *testing.T) {
			named := who == "alice" || who == "bob"
			// 保留签发时的 Cookie，只变更库内账号；每次查询均须重新检查。
			var change error
			cookie := ""
			switch who {
			case "alice", "bob":
				cookie = who
			case "duplicate":
				cookie = "alice"
			case "disabled", "role-changed", "renamed", "deleted":
				cookie = "bob"
				var original model.GMUser
				if err := db.First(&original, 2).Error; err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() {
					if err := db.Save(&original).Error; err != nil {
						t.Fatal(err)
					}
				})
				user := db.Model(&model.GMUser{}).Where("id = ?", original.ID)
				switch who {
				case "disabled":
					change = user.Update("disabled", true).Error
				case "role-changed":
					change = user.Update("role", model.GMRoleAdmin).Error
				case "renamed":
					change = user.Update("username", "BOB").Error
				case "deleted":
					change = user.Delete(&model.GMUser{}).Error
				}
				if change != nil {
					t.Fatal(change)
				}
			}
			for _, action := range []string{"", "bag.grant", "mail.send", "mail.send-all.replay", "mail.resume.reject", "mail.resume"} {
				r := httptest.NewRequest(http.MethodGet, "/gm/ops/logs?allowMail=true&action="+action, nil)
				if cookie != "" {
					r.AddCookie(&http.Cookie{Name: gmSessionCookie, Value: cookie})
				}
				if who == "duplicate" {
					r.AddCookie(&http.Cookie{Name: gmSessionCookie, Value: "bob"})
				}
				if strings.HasPrefix(who, "expired") {
					r.AddCookie(&http.Cookie{Name: gmSessionCookie, Value: "invalid"})
				}
				if who == "mixed" {
					r.AddCookie(&http.Cookie{Name: gmSessionCookie, Value: "alice"})
				}
				if strings.HasSuffix(who, "bearer") {
					r.Header.Set("Authorization", "Bearer machine")
				} else if cookie == "" {
					r.Header.Set("X-GM-Token", "machine")
				}
				if action == "" {
					r.URL.RawQuery += "&pageSize=1"
				}
				w := httptest.NewRecorder()
				mux.ServeHTTP(w, r)
				var got struct {
					Total int
					List  []persistence.GMOpLogView
				}
				if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &got) != nil || got.List == nil {
					t.Fatalf("日志查询失败 %s %d", action, w.Code)
				}
				total := 1
				if named && action == "" {
					total = 5
				}
				if !named && strings.HasPrefix(action, "mail.") {
					total = 0
				}
				if got.Total != total || len(got.List) != min(total, 1) {
					t.Errorf("%s total=%d rows=%d", action, got.Total, len(got.List))
				}
				if !named && (strings.Contains(w.Body.String(), "private-mail-marker") || len(got.List) > 0 && got.List[0].Action != "bag.grant") {
					t.Error("未授权会话看到了邮件日志")
				}
				if named && strings.HasPrefix(action, "mail.") && !strings.Contains(w.Body.String(), "private-mail-marker") {
					t.Error("具名邮件日志缺失")
				}
			}
		})
	}
}

// TestMailDeniedAudit 具名越权保留可核对的单号，伪造身份、坏单号、重复键和超限请求不得入日志或改变鉴权。
func TestMailDeniedAudit(t *testing.T) {
	a, db := mailTestApp(t)
	for _, tc := range []struct {
		op, body string
		keep     bool
	}{
		{"send-all", `{"requestId":"ID","operator":"forged","content":"secret-marker","title":"test"}`, true},
		{"resume", `{"jobId":"9007199254740993","pauseVersion":"3","requestId":"ID","operator":"forged","reason":"secret-marker"}`, true},
		{"send-all", `{"requestId":"secret-marker"}`, false},
		{"send-all", `{"requestId":"ID","requestId":"secret-marker"}`, false},
		{"resume", `{"requestId":"ID","reason":"` + strings.Repeat("x", 1<<20) + `"}`, false},
		{"resume", `{"requestId":"ID",`, false},
		{"resume", `{"requestId":"` + strings.Repeat("c", 64) + mailTestID[64:] + `"}`, false},
	} {
		body := strings.Replace(tc.body, "ID", mailTestID, 1)
		r := mailHTTP("POST", tc.op, body, "bob")
		r.Header.Set("X-GM-Mail-User-Id", "2")
		w := httptest.NewRecorder()
		a.handleMail(w, r, tc.op, func(string, string, proto.Message) (*cproto.Response, error) {
			t.Fatal("拒绝请求被转发")
			return nil, nil
		})
		var res errorRsp
		if w.Code != 403 || json.Unmarshal(w.Body.Bytes(), &res) != nil || res.Code != code.GmForbidden {
			t.Fatalf("鉴权结果发生变化 %d", w.Code)
		}
		var log model.GMOpLog
		if e := db.Last(&log).Error; e != nil {
			t.Fatal(e)
		}
		if log.Action != "mail."+tc.op+".reject" || log.ResultCode != code.GmForbidden || log.Operator != "bob" || !strings.Contains(log.Detail, "userId=2 ") {
			t.Fatal("审计身份或动作错误")
		}
		if strings.Contains(log.Detail, "secret-marker") || strings.Contains(log.Detail, "forged") || strings.Contains(log.Detail, mailTestID) != tc.keep || !tc.keep && !strings.Contains(log.Detail, "requestId= ") {
			t.Fatal("拒绝审计保留了错误字段")
		}
		if tc.op == "resume" && tc.keep && !strings.Contains(log.Detail, "jobId=9007199254740993") {
			t.Fatal("任务号丢失或截断")
		}
	}
}
