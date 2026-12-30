package gmapp

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/example/mmo-server/internal/code"
	"github.com/example/mmo-server/internal/gmauth"
	"github.com/example/mmo-server/internal/persistence"
	"github.com/example/mmo-server/internal/persistence/model"
)

// opsContextRequest 故意伪造查询参数和头，响应必须使用本机路由、登录账号和事务实测目标。
func opsContextRequest(who string) *http.Request {
	r := httptest.NewRequest(http.MethodGet, "/gm/ops/context?route=forged&userId=1&targetId=forged", nil)
	if who != "" {
		r.AddCookie(&http.Cookie{Name: gmSessionCookie, Value: who})
	}
	r.Header.Set("X-GM-User-Id", "1")
	r.Header.Set("X-GM-Route", "forged")
	r.Header.Set("X-GM-Target", "forged")
	return r
}

// opsWithoutRead 核对真实路由拒绝发生在解析和转发之前，错误响应不能给出写入头。
func opsWithoutRead(t *testing.T, mux http.Handler, r *http.Request, status int, c int32) {
	t.Helper()
	body := strings.NewReader("secret")
	r.Body = io.NopCloser(body)
	r.ContentLength = int64(body.Len())
	res := playerOpsAssert(t, mux, r, status, c)
	if int64(body.Len()) != body.Size() || res["targetId"] != nil || res["route"] != nil || res["userId"] != nil {
		t.Fatalf("%s 读取了正文或泄露目标信息", r.URL.Path)
	}
}

// TestOpsContextRoutes 独立验证每个可取目标的权限点，单一写权限无需邮件权限或管理员身份。
func TestOpsContextRoutes(t *testing.T) {
	a, db := mailTestApp(t)
	mux := http.NewServeMux()
	a.registerRoutes(mux)
	check := func(who, uid string) {
		t.Helper()
		res := playerOpsAssert(t, mux, opsContextRequest(who), 200, code.OK)
		if len(res) != 5 || res["message"] != "ok" || res["userId"] != uid || res["route"] != "isolated" || res["targetId"] != testTarget {
			t.Fatalf("实测目标或身份错误 %v", res)
		}
	}
	check("alice", mailUserID)
	opsWithoutRead(t, mux, opsContextRequest("bob"), 403, code.GmForbidden)
	opsWithoutRead(t, mux, opsContextRequest(""), 401, code.GmUnauthorized)
	for _, who := range []string{"", "alice"} {
		r := opsContextRequest(who)
		r.Header.Set("Authorization", "Bearer machine")
		opsWithoutRead(t, mux, r, 403, code.GmForbidden)
	}
	r := opsContextRequest("alice")
	r.Method = http.MethodPost
	opsWithoutRead(t, mux, r, 405, code.GmBadRequest)

	const role = "ops_custom"
	if err := db.Create(&model.GMRole{Code: role, Name: "单项操作"}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&model.GMUser{}).Where("id = ?", 2).Update("role", role).Error; err != nil {
		t.Fatal(err)
	}
	opsWithoutRead(t, mux, opsContextRequest("bob"), 401, code.GmUnauthorized)
	sess := persistence.GMSession{UserID: 2, Username: "bob", Role: role}
	if err := persistence.PutGMSession("custom", sess, time.Minute); err != nil {
		t.Fatal(err)
	}
	for _, perm := range []string{gmauth.PermPlayerRename, gmauth.PermPlayerRestore, gmauth.PermAccountPassword,
		gmauth.PermBagClear, gmauth.PermBagMove, gmauth.PermGiftCodeManage, gmauth.PermSwitchWrite} {
		row := model.GMRolePermission{RoleCode: role, Perm: perm}
		if err := db.Create(&row).Error; err != nil {
			t.Fatal(err)
		}
		check("custom", "2")
		if perm == gmauth.PermPlayerRename {
			opsWithoutRead(t, mux, mailHTTP("GET", "context", "", "custom"), 403, code.GmForbidden)
			req := playerOpsRequest("/gm/player/rename", "")
			req.Header.Set("Cookie", gmSessionCookie+"=custom")
			req.Header.Set("X-GM-User-Id", "2")
			req.Header.Set("X-GM-Target", strings.Repeat("a", 64))
			opsWithoutRead(t, mux, req, 409, code.GmOperationConflict)
			req.Header.Set("X-GM-Target", testTarget)
			req.URL.Path = "/gm/player/restore"
			opsWithoutRead(t, mux, req, 403, code.GmForbidden)
			req.URL.Path = "/gm/player/rename"
			// 同一账号携带正确三头才进入正文校验。
			playerOpsAssert(t, mux, req, 400, code.GmBadRequest)
		}
		if err := db.Delete(&row).Error; err != nil {
			t.Fatal(err)
		}
		opsWithoutRead(t, mux, opsContextRequest("custom"), 403, code.GmForbidden)
	}
	a.remoteSubject = ""
	opsWithoutRead(t, mux, opsContextRequest("alice"), 503, code.GmSessionUnavailable)
	opsWithoutRead(t, mux, playerOpsRequest("/gm/player/rename", ""), 503, code.GmSessionUnavailable)
}

// TestOpsAuthErrors 所有运营写路由和目标查询共用鉴权，邮件只保留旧账号 403 的兼容行为。
func TestOpsAuthErrors(t *testing.T) {
	a, db := mailTestApp(t)
	mux := http.NewServeMux()
	a.registerRoutes(mux)
	check := func(mixed bool, status int, c int32) {
		t.Helper()
		for _, req := range []*http.Request{
			opsContextRequest("alice"), playerOpsRequest("/gm/player/rename", ""), playerOpsRequest("/gm/player/restore", ""),
			playerOpsRequest("/gm/account/password/reset", ""), playerOpsRequest("/gm/account/password/revoke", ""),
			mailHTTP("POST", "send", "", "alice"),
		} {
			if mixed {
				req.Header.Set("X-GM-Token", "machine")
			}
			if status == 401 && req.URL.Path == "/gm/mail/send" {
				opsWithoutRead(t, mux, req, 403, code.GmForbidden)
			} else {
				opsWithoutRead(t, mux, req, status, c)
			}
		}
	}
	check(true, 403, code.GmForbidden)
	setDisabled := func(disabled bool) {
		t.Helper()
		if err := db.Model(&model.GMUser{}).Where("username = ?", "alice").Update("disabled", disabled).Error; err != nil {
			t.Fatal(err)
		}
	}
	setDisabled(true)
	check(false, 401, code.GmUnauthorized)
	setDisabled(false)
	mr := persistence.UseRedisForTest(t)
	if err := persistence.PutGMSession("alice", persistence.GMSession{UserID: 9007199254740993, Username: "alice", Role: "admin"}, time.Minute); err != nil {
		t.Fatal(err)
	}
	mr.SetError("ERR secret")
	check(false, 503, code.GmSessionUnavailable)
	check(true, 503, code.GmSessionUnavailable)
	mr.SetError("")
	playerOpsAssert(t, mux, opsContextRequest("alice"), 200, code.OK)
	if err := db.Migrator().DropTable(&model.GMRole{}); err != nil {
		t.Fatal(err)
	}
	check(false, 503, code.GmSessionUnavailable)
}
