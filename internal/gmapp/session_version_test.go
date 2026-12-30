package gmapp

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/example/mmo-server/internal/code"
	"github.com/example/mmo-server/internal/persistence"
	"github.com/example/mmo-server/internal/persistence/model"
	"gorm.io/gorm"
)

// TestGMSessionVersionRoutes 同时覆盖两种会话存储。变更期间不发送旧 Cookie，防止靠首次拒绝时删除会话掩盖问题。
func TestGMSessionVersionRoutes(t *testing.T) {
	for _, store := range []string{"memory", "redis"} {
		t.Run(store, func(t *testing.T) {
			_, db := mailTestApp(t)
			if store == "redis" {
				persistence.UseRedisForTest(t)
				admin := persistence.GMSession{UserID: 9007199254740993, Username: "alice", Role: "admin"}
				if err := persistence.PutGMSession("alice", admin, time.Minute); err != nil {
					t.Fatal(err)
				}
			}
			mux := testMux("machine")
			change := func(path, body string) {
				t.Helper()
				rbacCall(t, mux, "alice", "POST", "users/"+path, body, 200)
			}
			login := func(password string, version int64) string {
				t.Helper()
				w := rbacCall(t, mux, "", "POST", "auth/login", `{"username":"bob","password":"`+password+`"}`, 200)
				cookies := w.Result().Cookies()
				if len(cookies) != 1 {
					t.Fatal("登录未签发唯一 Cookie")
				}
				token := cookies[0].Value
				sess, err := persistence.GetGMSession(token)
				if err != nil || sess.SessionVersion != version || sess.Role != "admin" {
					t.Fatalf("会话未保存认证时的版本 %d 或角色，err=%v", version, err)
				}
				for _, path := range []string{"auth/me", "users", "ops/context"} {
					rec := rbacCall(t, mux, token, "GET", path, "", 200)
					if strings.Contains(strings.ToLower(rec.Body.String()), "sessionversion") || strings.Contains(rec.Body.String(), "session_version") {
						t.Fatal("响应泄漏内部会话版本")
					}
				}
				return token
			}
			stale := func(token string) {
				t.Helper()
				if _, err := persistence.GetGMSession(token); err != nil {
					t.Fatalf("旧会话已不存在，无法验证账号版本: %v", err)
				}
				for _, path := range []string{"auth/me", "users", "ops/context"} {
					w := rbacCall(t, mux, token, "GET", path, "", 401)
					var result errorRsp
					if json.Unmarshal(w.Body.Bytes(), &result) != nil || result.Code != code.GmUnauthorized {
						t.Fatalf("%s 旧会话拒绝码错误", path)
					}
				}
				rbacCall(t, mux, token, "GET", "mail/context", "", 403)
			}
			const promote = `{"id":2,"role":"admin","reason":"轮岗"}`
			change("password", `{"id":2,"password":"first-pass-001","reason":"设置初始密码"}`)
			change("role", promote)
			old := login("first-pass-001", 2)
			// 非零版本须原样传入管理员写事务。相同绑定不应使登录态失效。
			rbacCall(t, mux, old, "POST", "users/role", promote, 200)
			rbacCall(t, mux, old, "GET", "auth/me", "", 200)
			change("role", `{"id":2,"role":"operator","reason":"临时调整"}`)
			change("role", promote)
			stale(old)
			current := login("first-pass-001", 4)
			for range 2 {
				change("disable", `{"id":2,"disabled":true,"reason":"离岗"}`)
			}
			change("disable", `{"id":2,"disabled":false,"reason":"返岗"}`)
			stale(current)
			current = login("first-pass-001", 5)
			change("password", `{"id":2,"password":"second-pass-002","reason":"换密"}`)
			stale(current)
			login("second-pass-002", 6)
			var user model.GMUser
			if err := db.First(&user, 2).Error; err != nil || user.SessionVersion != 6 {
				t.Fatal("账号版本递增错误", err)
			}
		})
	}
}

// TestGMLoginKeepsAuthenticatedVersion 在认证读取账号后立即改密，检查签发时没有重新读取并套用新版本。
func TestGMLoginKeepsAuthenticatedVersion(t *testing.T) {
	_, db := mailTestApp(t)
	mux := testMux("machine")
	if err := persistence.SetGMUserPassword(2, "old-pass-001"); err != nil {
		t.Fatal(err)
	}
	changed := false
	if err := db.Callback().Query().After("gorm:query").Register("test:change_after_auth_read", func(tx *gorm.DB) {
		if user, ok := tx.Statement.Dest.(*model.GMUser); !changed && ok && user.ID == 2 && user.PasswordHash != "" {
			changed = true
			if err := persistence.SetGMUserPassword(2, "new-pass-002"); err != nil {
				t.Fatal(err)
			}
		}
	}); err != nil {
		t.Fatal(err)
	}
	login := rbacCall(t, mux, "", "POST", "auth/login", `{"username":"bob","password":"old-pass-001"}`, 200)
	cookies := login.Result().Cookies()
	if !changed || len(cookies) != 1 {
		t.Fatal("未覆盖读取后改密和后续签发")
	}
	token := cookies[0].Value
	sess, err := persistence.GetGMSession(token)
	if err != nil || sess.SessionVersion != 1 {
		t.Fatal("旧密码认证获得新版本", err)
	}
	rbacCall(t, mux, token, "GET", "auth/me", "", 401)
	rbacCall(t, mux, token, "GET", "mail/context", "", 403)
}

// TestGMPasswordReasonRejected 验证创建和改密在写库前拒绝含密码的原因，失败只留下脱敏拒绝审计。
func TestGMPasswordReasonRejected(t *testing.T) {
	_, db := mailTestApp(t)
	mux := testMux("machine")
	var before, after []model.GMUser
	if err := db.Order("id").Find(&before).Error; err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ path, body string }{
		{"users", `{"username":"candidate","role":"operator","password":"bad-reason-001","reason":"现场 bad-reason-001 交接"}`},
		{"users/password", `{"id":2,"password":"  bad-reason-002  ","reason":"交接 bad-reason-002"}`},
	} {
		rec := rbacCall(t, mux, "alice", "POST", tc.path, tc.body, 400)
		var rsp errorRsp
		if json.Unmarshal(rec.Body.Bytes(), &rsp) != nil || rsp.Code != code.GmBadRequest || strings.Contains(rec.Body.String(), "bad-reason") {
			t.Fatal("拒绝码有误或回显密码", tc.path)
		}
	}
	if err := db.Order("id").Find(&after).Error; err != nil || len(after) != len(before) {
		t.Fatal("账号数量改变", err)
	}
	for i := range before {
		if before[i] != after[i] {
			t.Fatal("拒绝后账号字段有变更")
		}
	}
	var logs []model.GMOpLog
	if err := db.Order("id").Find(&logs).Error; err != nil || len(logs) != 2 {
		t.Fatal("拒绝审计数量错误", err)
	}
	for i, want := range []string{"gm.user.create.reject", "gm.user.password.reject"} {
		l := logs[i]
		if l.Action != want || l.ResultCode != code.GmBadRequest || l.Detail != "actorId="+mailUserID || l.Operator != "alice" {
			t.Fatal("拒绝审计不符合脱敏规则", want)
		}
	}
}
