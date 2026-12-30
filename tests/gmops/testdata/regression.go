package main

import (
	"slices"
	"strconv"
	"strings"
	"testing"
)

// TestOpsSessions 只复测会话、改密补偿和设备绑定，不把通过的专项当作全量验收。
func TestOpsSessions(t *testing.T) {
	h := opsCluster(t, opsRuntime(t, true, true), false)
	// 同 SID 再登录只依赖真实网关。GM 尚未就绪时也必须产出这部分独立证据。
	t.Run("OPS-09", (&opsGM{opsLab: h}).bindingChecks)
	h.bootGM(t)
	g := startGM(t, h)
	t.Run("OPS-07", g.resetChecks)
	t.Run("OPS-12", g.authChecks)
}

// authChecks 在每项中创建独立身份，避免缺列阻断对实际旧会话行为的检查。
func (g *opsGM) authChecks(t *testing.T) {
	t.Run("version", g.versionCheck)
	t.Run("roundTrip", g.roleRoundTrip)
	t.Run("permissionsOnly", g.permissionsOnly)
	t.Run("createReason", func(t *testing.T) { g.passwordReason(t, true) })
	t.Run("passwordReason", func(t *testing.T) { g.passwordReason(t, false) })
}

// bindRole 只使用本轮的管理身份，受测用户在改绑期间不发出任何请求。
func (g *opsGM) bindRole(t *testing.T, u opsUser, role string) {
	t.Helper()
	g.call(t, g.manager, "users/role", opsBody{"userId": u.id, "role": role, "reason": "隔离改绑"}).expect(t, 200, 0)
	g.rows(t, 1, "SELECT COUNT(*) FROM gm_users WHERE id=? AND role=? AND disabled=0", u.id, role)
}

// versionCheck 验证正式迁移的版本列及真实管理事务的递增行为，单独调权限不得使会话换代。
func (g *opsGM) versionCheck(t *testing.T) {
	g.rows(t, 1, "SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='gm_users' AND column_name='session_version' AND is_nullable='NO'")
	role := g.role(t, "gm.me")
	u := g.seed(t, role)
	version := func() int64 {
		t.Helper()
		var n int64
		must(t, g.p.QueryRow("SELECT session_version FROM gm_users WHERE id=?", u.id).Scan(&n))
		return n
	}
	start := version()
	g.changeRole(t, role, "gm.me", "gm.user.manage")
	if version() != start {
		t.Fatal("单改角色权限递增了用户会话版本")
	}
	g.bindRole(t, u, "operator")
	middle := version()
	g.bindRole(t, u, role)
	if middle <= start || version() <= middle {
		t.Fatal("改绑和改回未分别递增会话版本")
	}
}

// roleRoundTrip 严禁在降级与恢复间用旧 Cookie 请求。排除中途请求主动清理了 Redis 会话的假阳性。
func (g *opsGM) roleRoundTrip(t *testing.T) {
	name, pw := "op"+token(5), token(15)
	g.secrets = append(g.secrets, pw)
	g.call(t, g.manager, "users", opsBody{"username": name, "password": pw, "role": "admin", "reason": "隔离临时管理身份"}).expect(t, 200, 0)
	stale := g.login(t, name, pw, "admin")
	id, err := strconv.ParseInt(stale.id, 10, 64)
	must(t, err)
	// 不给全套的最后管理员并发用例遗留额外的启用中管理员。
	t.Cleanup(func() {
		g.call(t, g.manager, "users/disable", opsBody{"id": id, "disabled": true, "reason": "隔离身份回收"}).expect(t, 200, 0)
	})
	g.permissionSet(t, stale, adminPerms)
	if g.redis.TTL(g.prefix+":gm:sess:"+stale.cookie) <= 0 {
		t.Fatal("降级前未建立有效会话")
	}
	g.bindRole(t, stale, "operator")
	g.bindRole(t, stale, "admin")
	for _, path := range []string{"auth/me", "users", "ops/context"} {
		r := g.call(t, stale, path, nil)
		if r.status != 401 || r.code != 40029 || len(r.fields) != 2 {
			t.Errorf("恢复角色后旧 Cookie 在 %s 未失效 HTTP=%d code=%d", path, r.status, r.code)
		}
	}
	fresh := g.login(t, name, pw, "admin")
	if fresh.id != stale.id || fresh.cookie == stale.cookie {
		t.Fatal("重新登录未签发独立的新会话")
	}
	g.permissionSet(t, fresh, adminPerms)
	g.contextFor(t, fresh, true)
	g.call(t, fresh, "users", nil).expect(t, 200, 0)
}

// permissionsOnly 只调整权限行，同一 Cookie 的下一次请求应立即反映增删，无需重新登录。
func (g *opsGM) permissionsOnly(t *testing.T) {
	role := g.role(t, "gm.me")
	u := g.seed(t, role)
	g.permissionSet(t, u, "gm.me")
	for _, enable := range []bool{true, false} {
		if enable {
			g.changeRole(t, role, "gm.me", "gm.user.manage", "player.rename")
			g.call(t, u, "users", nil).expect(t, 200, 0)
			g.permissionSet(t, u, "gm.me gm.user.manage player.rename")
		} else {
			g.changeRole(t, role, "gm.me")
			g.call(t, u, "users", nil).expect(t, 403, 40032)
			g.permissionSet(t, u, "gm.me")
		}
		g.contextFor(t, u, enable)
	}
}

// passwordReason 构造把新密码夹在原因中间的输入。脱敏检查覆盖 HTTP、审计和真实进程输出，
// 只输出命中计数，错误时绝不在验收报告回显合成密码。
func (g *opsGM) passwordReason(t *testing.T, create bool) {
	secret := token(16)
	g.secrets = append(g.secrets, secret)
	path, action := "users", "gm.user.create"
	body := opsBody{"password": secret, "reason": "复核前缀 " + secret + " 复核后缀"}
	if create {
		body["username"] = "op" + token(6)
		body["role"] = "operator"
	} else {
		path, action = "users/password", "gm.user.password"
		user := g.seed(t, "operator")
		id, err := strconv.ParseInt(user.id, 10, 64)
		must(t, err)
		body["id"] = id
	}
	before := rowsOf(t, g.p.DB, "SELECT * FROM gm_users")
	var mark int64
	must(t, g.p.QueryRow("SELECT COALESCE(MAX(id),0) FROM gm_ops_logs").Scan(&mark))
	r := g.call(t, g.manager, path, body)
	if r.status != 400 || r.code != 40030 || len(r.fields) != 2 {
		t.Errorf("原因包含新密码未脱敏拒绝 HTTP=%d code=%d", r.status, r.code)
	}
	if !slices.Equal(before, rowsOf(t, g.p.DB, "SELECT * FROM gm_users")) {
		t.Error("敏感原因仍写入后台账号")
	}
	var leaked, rejected, success int
	must(t, g.p.QueryRow("SELECT COUNT(*) FROM gm_ops_logs WHERE id>? AND LOCATE(?,CONCAT_WS('/',operator,action,detail))>0", mark, secret).Scan(&leaked))
	must(t, g.p.QueryRow("SELECT COUNT(*) FROM gm_ops_logs WHERE id>? AND operator=? AND action=? AND result_code=40030", mark, g.manager.name, action+".reject").Scan(&rejected))
	must(t, g.p.QueryRow("SELECT COUNT(*) FROM gm_ops_logs WHERE id>? AND action=? AND result_code=0", mark, action).Scan(&success))
	if leaked != 0 || rejected != 1 || success != 0 {
		t.Errorf("敏感原因审计含新密码=%d、拒绝=%d、成功=%d", leaked, rejected, success)
	}
	for _, proc := range g.processes {
		if strings.Contains(proc.output(), secret) {
			t.Error("进程输出包含新密码", proc.id)
		}
	}
}
