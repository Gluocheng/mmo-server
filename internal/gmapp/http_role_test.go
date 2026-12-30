package gmapp

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/example/mmo-server/internal/code"
	"github.com/example/mmo-server/internal/gmauth"
	"github.com/example/mmo-server/internal/persistence"
	"github.com/example/mmo-server/internal/persistence/model"
	"gorm.io/gorm"
)

// rbacCall 仅走真实 ServeMux，不注入已授权的上下文。
func rbacCall(t *testing.T, mux http.Handler, who, method, path, body string, want int) *httptest.ResponseRecorder {
	t.Helper()
	input := strings.NewReader(body)
	req := httptest.NewRequest(method, "/gm/"+path, input)
	switch who {
	case "machine":
		req.Header.Set("X-GM-Token", who)
	case "":
	default:
		req.AddCookie(&http.Cookie{Name: gmSessionCookie, Value: who})
	}
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	if w.Code != want {
		t.Fatalf("%s %s %s status=%d want=%d body=%s", who, method, path, w.Code, want, w.Body.String())
	}
	if want == 403 {
		var rsp errorRsp
		if json.Unmarshal(w.Body.Bytes(), &rsp) != nil || rsp.Code != code.GmForbidden {
			t.Fatalf("%s 拒绝码错误 %s", path, w.Body.String())
		}
		// 具名邮件拒绝沿用编号提取，其余拒绝不得消费正文。
		if !strings.HasPrefix(path, "mail/") && input.Len() != len(body) {
			t.Fatalf("%s 越权时读取了正文", path)
		}
	}
	return w
}

// TestPermissionRouteMatrix 逐条撤销再单独授予所需权限。无效参数的 400 和离线 NATS 的 503 都是已进入处理器的信号。
func TestPermissionRouteMatrix(t *testing.T) {
	_, db := mailTestApp(t)
	mux := testMux("machine")
	queries := 0
	if err := db.Callback().Query().After("gorm:query").Register("test:count_identity", func(tx *gorm.DB) {
		if tx.Statement.Table == "gm_users" {
			queries++
		}
	}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		method, path, perm string
		allowed            int
	}{
		{"GET", "auth/me", PermAuthMe, 200},
		{"GET", "config/catalog", PermConfigRead, 200}, {"POST", "config/reload", PermConfigReload, 400},
		{"GET", "account", PermAccountRead, 400}, {"GET", "player", PermPlayerRead, 400}, {"GET", "bag", PermBagRead, 400},
		{"GET", "world/online", PermWorldOnline, 503},
		{"GET", "time", PermTimeRead, 200}, {"POST", "time", PermTimeWrite, 400},
		{"GET", "maintenance", PermMaintenanceRead, 200}, {"POST", "maintenance", PermMaintenanceWrite, 400},
		{"POST", "bag/grant", PermBagGrant, 400}, {"POST", "bag/deduct", PermBagDeduct, 400},
		{"POST", "player/kick", PermPlayerKick, 400}, {"POST", "notice", PermWorldNotice, 400},
		{"POST", "account/ban", PermAccountBan, 400}, {"POST", "account/unban", PermAccountUnban, 400},
		{"POST", "account/mute", PermAccountMute, 400}, {"POST", "account/unmute", PermAccountUnmute, 400},
		{"GET", "users", PermUserManage, 200}, {"GET", "roles", PermUserManage, 200}, {"GET", "permissions", PermUserManage, 200},
		{"GET", "ops/logs", PermAuditRead, 200},
		{"GET", "mail/context", PermMailContext, 503}, {"GET", "mail/list", PermMailRead, 503},
		{"GET", "mail/claims?playerId=1", PermMailRead, 503}, {"GET", "mail/job?jobId=1", PermMailRead, 503},
		{"POST", "mail/send", PermMailSend, 400}, {"POST", "mail/send-all", PermMailSendAll, 400}, {"POST", "mail/resume", PermMailResume, 400},
	} {
		t.Run(tc.method+"_"+tc.path, func(t *testing.T) {
			if err := db.Where("role_code = ?", gmauth.OperatorRole).Delete(&model.GMRolePermission{}).Error; err != nil {
				t.Fatal(err)
			}
			rbacCall(t, mux, "bob", tc.method, tc.path, "{", 403)
			if err := db.Create(&model.GMRolePermission{RoleCode: gmauth.OperatorRole, Perm: tc.perm}).Error; err != nil {
				t.Fatal(err)
			}
			queries = 0
			rbacCall(t, mux, "bob", tc.method, tc.path, "{", tc.allowed)
			if (tc.path == "time" || tc.path == "maintenance") && queries != 1 {
				t.Fatalf("身份查询次数=%d", queries)
			}
			rbacCall(t, mux, "alice", tc.method, tc.path, "{", tc.allowed)
			want := 403
			if gmauth.HasTokenPermission(tc.perm) && (!strings.HasPrefix(tc.path, "mail/") || strings.HasPrefix(tc.path, "mail/job?")) {
				want = tc.allowed
			}
			rbacCall(t, mux, "machine", tc.method, tc.path, "{", want)
		})
	}
}

// TestNamedPlayerReadRoute 单独撤回任一权限都阻止按编号核对，同一 Cookie 仍可使用剩余权限。
func TestNamedPlayerReadRoute(t *testing.T) {
	_, db := mailTestApp(t)
	mux := testMux("machine")
	const byID = "player?playerId=19"
	for _, grant := range []struct {
		permissions            string
		byID, byName, mailList int
	}{
		{`["gm.player.read","mail.read"]`, 503, 503, 503},
		{`["gm.player.read"]`, 403, 503, 403},
		{`["gm.player.read","mail.read"]`, 503, 503, 503},
		{`["mail.read"]`, 403, 403, 503},
	} {
		// 单测没有连接 NATS，仅双权限放行的查询可到达远端调用并返回离线错误。
		rbacCall(t, mux, "alice", "PUT", "roles/operator", `{"permissions":`+grant.permissions+`,"reason":"核对权限"}`, 200)
		rbacCall(t, mux, "bob", "GET", byID, "", grant.byID)
		rbacCall(t, mux, "bob", "GET", "player?name=demo", "", grant.byName)
		rbacCall(t, mux, "bob", "GET", "mail/list", "", grant.mailList)
	}
	var user model.GMUser
	if err := db.First(&user, 2).Error; err != nil || user.SessionVersion != 0 {
		t.Fatal("仅调整权限不应改变会话版本", err)
	}
}

// TestRoleCRUDAndRelogin 验证角色的完整生命周期、权限即时生效与角色快照失效。
func TestRoleCRUDAndRelogin(t *testing.T) {
	_, db := mailTestApp(t)
	mux := testMux("machine")
	admin := func(method, path, body string, status int) *httptest.ResponseRecorder {
		t.Helper()
		return rbacCall(t, mux, "alice", method, path, body, status)
	}
	roles := admin("GET", "roles", "", 200)
	var result struct{ List []persistence.GMRoleView }
	if json.Unmarshal(roles.Body.Bytes(), &result) != nil || len(result.List) != 2 || !result.List[0].IsBuiltin || result.List[0].Code != "admin" || !slices.Equal(result.List[0].Permissions, gmauth.All()) || !slices.Equal(result.List[1].Permissions, gmauth.OperatorDefaultPermissions()) {
		t.Fatalf("角色种子错误 %s", roles.Body.String())
	}
	catalog := admin("GET", "permissions", "", 200)
	var items struct{ List []gmauth.PermissionInfo }
	if json.Unmarshal(catalog.Body.Bytes(), &items) != nil || !slices.Equal(items.List, gmauth.Catalog()) {
		t.Fatal("目录不一致")
	}
	const create = `{"code":"case_mgr","name":"客服","permissions":["gm.me","gm.me"],"reason":"新增客服"}`
	admin("POST", "roles", create, 200)
	admin("POST", "roles", create, 400)
	admin("POST", "roles", strings.Replace(create, "case_mgr", "ABC", 1), 400)
	admin("POST", "roles", `{"code":"bad_role","name":"非法","permissions":["unknown"],"reason":"secret-marker"}`, 400)
	admin("PUT", "roles/case_mgr", `{"permissions":["gm.me"],"reason":" "}`, 400)
	admin("PUT", "roles/case_mgr", `{"reason":"遗漏权限"}`, 400)
	admin("PUT", "roles/admin", `{"permissions":[],"reason":"越界"}`, 400)
	admin("PUT", "roles/operator", `{"name":"越界","permissions":[],"reason":"越界"}`, 400)
	for _, role := range []string{"admin", "operator"} {
		admin("DELETE", "roles/"+role, `{"reason":"越界"}`, 400)
	}
	admin("PUT", "roles/operator", `{"permissions":["gm.me"],"reason":"收回审计"}`, 200)
	rbacCall(t, mux, "bob", "GET", "ops/logs", "", 403)
	admin("POST", "users/role", `{"userId":"2","role":"absent","reason":"无效"}`, 400)
	admin("POST", "users/role", `{"id":2,"userId":"3","role":"admin","reason":"歧义"}`, 400)
	admin("POST", "users/password", `{"id":2,"password":"secret-marker","reason":"交接"}`, 200)
	admin("POST", "users/role", `{"userId":"2","role":"case_mgr","reason":"改绑"}`, 200)
	rbacCall(t, mux, "bob", "GET", "auth/me", "", 401)
	rbacCall(t, mux, "bob", "GET", "ops/logs", "", 401)
	rbacCall(t, mux, "bob", "GET", "mail/list", "", 403)
	login := rbacCall(t, mux, "", "POST", "auth/login", `{"username":"bob","password":"secret-marker"}`, 200)
	cookies := login.Result().Cookies()
	if len(cookies) != 1 {
		t.Fatal("登录未签发会话")
	}
	fresh := cookies[0].Value
	check := func(want ...string) {
		t.Helper()
		rec := rbacCall(t, mux, fresh, "GET", "auth/me", "", 200)
		var me meRsp
		if json.Unmarshal(rec.Body.Bytes(), &me) != nil || me.Role != "case_mgr" || me.UserID != "2" || !slices.Equal(me.Permissions, want) {
			t.Fatalf("新权限不符 %s", rec.Body.String())
		}
	}
	check(PermAuthMe)
	rbacCall(t, mux, fresh, "GET", "ops/logs", "", 403)
	admin("PUT", "roles/case_mgr", `{"name":"高级客服","permissions":["gm.me","gm.audit.read"],"reason":"授权"}`, 200)
	check(PermAuditRead, PermAuthMe)
	rbacCall(t, mux, fresh, "GET", "ops/logs", "", 200)
	admin("PUT", "roles/case_mgr", `{"permissions":["gm.me"],"reason":"撤权"}`, 200)
	rbacCall(t, mux, fresh, "GET", "ops/logs", "", 403)
	check(PermAuthMe)
	admin("DELETE", "roles/case_mgr", `{"reason":"在用"}`, 400)
	admin("POST", "users/disable", `{"id":2,"disabled":true,"reason":"离职"}`, 200)
	admin("DELETE", "roles/case_mgr", `{"reason":"禁用仍在用"}`, 400)
	admin("POST", "users/role", `{"id":2,"role":"operator","reason":"调整"}`, 200)
	admin("DELETE", "roles/case_mgr", `{"reason":"下架"}`, 200)
	var n int64
	if err := db.Model(&model.GMRolePermission{}).Where("role_code = ?", "case_mgr").Count(&n).Error; err != nil || n != 0 {
		t.Fatalf("权限未清理 %d %v", n, err)
	}
	if ok, err := persistence.GMRoleExists(t.Context(), "case_mgr"); err != nil || ok {
		t.Fatalf("角色删除失败 %v", err)
	}
	var logs []model.GMOpLog
	if err := db.Find(&logs).Error; err != nil {
		t.Fatal(err)
	}
	counts := map[string]int{}
	for _, l := range logs {
		if l.Operator != "alice" || strings.Contains(l.Detail, "secret-marker") || (l.ResultCode == 0 && !strings.Contains(l.Detail, "reason=")) {
			t.Fatalf("审计异常 %+v", l)
		}
		counts[l.Action]++
	}
	for action, want := range map[string]int{"gm.role.create": 1, "gm.role.update": 3, "gm.role.delete": 1, "gm.user.role": 2, "gm.role.delete.reject": 4, "gm.user.password": 1, "gm.user.disable": 1} {
		if counts[action] != want {
			t.Errorf("%s 期望 %d 条审计，实际 %d", action, want, counts[action])
		}
	}
}

// TestAdminGuard 不可通过授予全权限或旧有账号管理权限接管管理员账号。
func TestAdminGuard(t *testing.T) {
	_, db := mailTestApp(t)
	mux := testMux("machine")
	raw, _ := json.Marshal(gmauth.All())
	rbacCall(t, mux, "alice", "PUT", "roles/operator", `{"permissions":`+string(raw)+`,"reason":"测试所有权限"}`, 200)
	rbacCall(t, mux, "bob", "GET", "users", "", 200)
	for _, tc := range []struct{ method, path, body string }{
		{"POST", "users", `{"username":"fake","role":"admin","password":"secret-marker","reason":"提权"}`},
		{"POST", "users/password", `{"id":` + mailUserID + `,"password":"secret-marker","reason":"提权"}`},
		{"POST", "users/disable", `{"id":` + mailUserID + `,"disabled":true,"reason":"提权"}`},
		{"POST", "users/role", `{"userId":2,"role":"admin","reason":"提权"}`},
		{"POST", "roles", "{"}, {"PUT", "roles/operator", "{"}, {"DELETE", "roles/operator", "{"},
	} {
		for _, who := range []string{"bob", "machine"} {
			rbacCall(t, mux, who, tc.method, tc.path, tc.body, 403)
		}
	}
	var n int64
	if err := db.Model(&model.GMOpLog{}).Where("action LIKE ? AND result_code = ? AND detail NOT LIKE ?", "%.reject", code.GmForbidden, "%secret-marker%").Count(&n).Error; err != nil || n != 14 {
		t.Fatalf("拒绝审计错误 n=%d err=%v", n, err)
	}
	rbacCall(t, mux, "alice", "POST", "users/role", `{"userId":"`+mailUserID+`","role":"operator","reason":"降级"}`, 400)
	rbacCall(t, mux, "alice", "POST", "users/disable", `{"id":`+mailUserID+`,"disabled":true,"reason":"停用"}`, 400)
	rbacCall(t, mux, "alice", "POST", "users", `{"username":"new","role":"missing","password":"secret-marker","reason":"不存在角色"}`, 400)
	rbacCall(t, mux, "alice", "POST", "users", `{"username":"new","role":"admin","password":"secret-marker","reason":"替补"}`, 200)
	rbacCall(t, mux, "alice", "POST", "users/role", `{"userId":"`+mailUserID+`","role":"operator","reason":"交接"}`, 200)
	rbacCall(t, mux, "alice", "GET", "auth/me", "", 401)
}

// TestRoleStoreFailure 权限库故障不得降级，令牌在整个过程中不能查角色表。
func TestRoleStoreFailure(t *testing.T) {
	_, db := mailTestApp(t)
	mux := testMux("machine")
	if err := db.Migrator().DropTable(&model.GMRolePermission{}); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"auth/me", "ops/logs", "mail/context", "mail/list"} {
		w := rbacCall(t, mux, "bob", "GET", path, "", 503)
		var out errorRsp
		if json.Unmarshal(w.Body.Bytes(), &out) != nil || out.Code != code.GmSessionUnavailable || out.Message != "session unavailable" || w.Header().Get("Set-Cookie") != "" {
			t.Errorf("%s 故障响应 %s", path, w.Body.String())
		}
	}
	if err := db.Migrator().DropTable(&model.GMRole{}); err != nil {
		t.Fatal(err)
	}
	rbacCall(t, mux, "alice", "GET", "auth/me", "", 503)
	w := rbacCall(t, mux, "machine", "GET", "auth/me", "", 200)
	var me meRsp
	if json.Unmarshal(w.Body.Bytes(), &me) != nil || !strings.Contains(w.Body.String(), `"userId":""`) || !slices.Equal(me.Permissions, gmauth.TokenPermissions()) {
		t.Fatalf("令牌身份错误 %s", w.Body.String())
	}
}
