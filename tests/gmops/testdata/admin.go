package main

import (
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

const legacyPerms = "gm.me gm.config.read gm.config.reload gm.account.read gm.player.read gm.bag.read gm.world.online gm.time.read gm.time.write gm.maintenance.read gm.maintenance.write gm.bag.grant gm.bag.deduct gm.player.kick gm.account.ban gm.account.unban gm.account.mute gm.account.unmute gm.world.notice gm.audit.read mail.read"
const operatorPerms = legacyPerms + " mail.context mail.send account.devices.read ops.switch.read"
const adminPerms = operatorPerms + " player.rename player.restore account.password.reset account.devices.ip player.bag.clear player.bag.move giftcode.manage giftcode.export ops.switch.write gm.user.manage mail.send_all mail.resume"

// permissionSet 对照设计中的独立目录，避免使用产品返回的权限作为授权判据。
func (g *opsGM) permissionSet(t *testing.T, u opsUser, want string) {
	t.Helper()
	r := g.call(t, u, "auth/me", nil)
	r.expect(t, 200, 0)
	var got struct {
		UserID, Username, Role string
		Permissions            []string
	}
	if json.Unmarshal(r.raw, &got) != nil || got.UserID != u.id || got.Username != u.name || got.Role != u.role {
		t.Fatal("鉴权身份与预设管理员或共享身份不符")
	}
	perms := strings.Fields(want)
	slices.Sort(perms)
	slices.Sort(got.Permissions)
	if !slices.Equal(got.Permissions, perms) {
		t.Fatal("实发权限与矩阵不符", u.role)
	}
}

// adminState 同时观察账号、角色及权限，精确比对非法写入和审计失败前后的数据。
func (g *opsGM) adminState(t *testing.T) snapshot {
	t.Helper()
	result := snapshot{}
	for _, table := range []string{"gm_users", "gm_roles", "gm_role_permissions"} {
		result[table] = strings.Join(rowsOf(t, g.p.DB, "SELECT * FROM "+table), "\n")
	}
	return result
}

// roleMatrix 实际创建和改绑自定义角色。即使授予全部权限，也只能读管理目录，不能成为内置管理员。
func (g *opsGM) roleMatrix(t *testing.T) {
	machine := opsUser{extra: "token", role: "operator", name: "system"}
	g.permissionSet(t, machine, legacyPerms)
	g.permissionSet(t, g.operator, operatorPerms)
	g.permissionSet(t, g.manager, adminPerms)
	all := strings.Fields(adminPerms)
	role := g.role(t, all...)
	name, pw := "op"+token(4), token(14)
	g.secrets = append(g.secrets, pw)
	g.call(t, g.manager, "users", opsBody{"username": name, "password": pw, "role": role, "reason": "隔离账号"}).expect(t, 200, 0)
	u := g.login(t, name, pw, role)
	g.permissionSet(t, u, adminPerms)
	for _, path := range []string{"users", "roles", "permissions"} {
		for _, subject := range []opsUser{g.operator, machine} {
			g.call(t, subject, path, nil).expect(t, 403, 40032)
		}
		for _, subject := range []opsUser{g.manager, u} {
			r := g.call(t, subject, path, nil)
			r.expect(t, 200, 0)
			var list []struct{ ID any }
			if json.Unmarshal(r.fields["list"], &list) != nil || len(list) == 0 {
				t.Fatal("已授权目录未返回实际数据", path)
			}
			if path == "permissions" {
				actual := []string{}
				for _, row := range list {
					id, ok := row.ID.(string)
					if !ok {
						t.Fatal("权限目录编号并非字符串")
					}
					actual = append(actual, id)
				}
				slices.Sort(actual)
				slices.Sort(all)
				if !slices.Equal(actual, all) {
					t.Fatal("权限目录与设计不符")
				}
			}
		}
	}
	before := g.adminState(t)
	// 拒绝时应在读取任何管理或运营正文前停止，且没有下游 RPC。
	mixed := g.manager
	mixed.extra = "bearer"
	g.observeGM(t, func() {
		for _, subject := range []opsUser{machine, g.operator, u, mixed} {
			for _, path := range []string{"roles", "roles/" + role, "users", "users/role", "users/disable", "users/password"} {
				req := g.prepare(t, subject, path, opsBody{"userId": u.id, "role": "admin", "reason": "越权操作"})
				if strings.HasPrefix(path, "roles/") {
					req.Method = http.MethodPut
					g.denyBeforeBody(t, req)
					req = g.prepare(t, subject, path, opsBody{"reason": "越权删除"})
					req.Method = http.MethodDelete
				}
				g.denyBeforeBody(t, req)
			}
		}
		for _, subject := range []opsUser{machine, g.operator, mixed} {
			for _, path := range []string{"player/rename", "player/restore", "account/password/reset", "account/password/revoke"} {
				g.denyBeforeBody(t, g.prepare(t, subject, path, opsBody{"reason": "越权操作"}))
			}
		}
	})
	compare(t, before, g.adminState(t))
	g.rows(t, 7, "SELECT COUNT(*) FROM gm_ops_logs WHERE operator=? AND action IN ('gm.role.create.reject','gm.role.update.reject','gm.role.delete.reject','gm.user.create.reject','gm.user.role.reject','gm.user.disable.reject','gm.user.password.reject') AND result_code=40032 AND LOCATE(?,detail)>0", u.name, "actorId="+u.id)
	g.rows(t, 0, "SELECT COUNT(*) FROM gm_ops_logs WHERE LOCATE(?,detail)>0 OR LOCATE('越权操作',detail)>0", pw)
	for _, code := range []string{"admin", "operator"} {
		for _, method := range []string{"PUT", "DELETE"} {
			body := opsBody{"reason": "内置保护"}
			if method == "PUT" {
				body["name"] = "非法改名"
				body["permissions"] = []string{}
			}
			req := g.prepare(t, g.manager, "roles/"+code, body)
			req.Method = method
			g.execute(t, req).expect(t, 400, 40030)
		}
	}
	compare(t, before, g.adminState(t))

	// 真触发器使 gm 账号的审计 INSERT 失败。没有到达该语句的 503 不能作为回滚证据。
	drop := opsTrigger(t, g.p, "gm_ops_logs")
	mark := g.p.mark(t)
	update := opsBody{"permissions": []string{"gm.me"}, "reason": "隔离回滚"}
	req := g.prepare(t, g.manager, "roles/"+role, update)
	req.Method = http.MethodPut
	g.execute(t, req).expect(t, 503, 40090)
	var hits int
	must(t, g.p.admin.QueryRow("SELECT COUNT(*) FROM mysql.general_log WHERE event_time>=? AND user_host LIKE ? AND command_type IN ('Execute','Query') AND LOWER(REPLACE(CONVERT(argument USING utf8mb4),CHAR(96),'')) LIKE 'insert into gm_ops_logs%'", mark, g.pu["gm-1"].User+"[%").Scan(&hits))
	if hits == 0 {
		t.Fatal("GM 未实际写入被拒绝的审计")
	}
	drop()
	compare(t, before, g.adminState(t))
	g.permissionSet(t, u, adminPerms)
	g.changeRole(t, role, "gm.me")
	g.permissionSet(t, u, "gm.me")
	g.call(t, u, "roles", nil).expect(t, 403, 40032)
	g.changeRole(t, role, "gm.me", "gm.user.manage")
	g.permissionSet(t, u, "gm.me gm.user.manage")
	g.call(t, u, "roles", nil).expect(t, 200, 0)
	bind := opsBody{"userId": u.id, "role": "operator", "reason": "改绑角色"}
	g.call(t, g.manager, "users/role", bind).expect(t, 200, 0)
	g.call(t, u, "auth/me", nil).expect(t, 401, 40029)
	fresh := g.login(t, name, pw, "operator")
	g.permissionSet(t, fresh, operatorPerms)
	id, e := strconv.ParseInt(u.id, 10, 64)
	must(t, e)
	next := token(14)
	g.secrets = append(g.secrets, next)
	g.call(t, g.manager, "users/password", opsBody{"id": id, "password": next, "reason": "隔离改密"}).expect(t, 200, 0)
	g.login(t, name, next, "operator")
	g.call(t, g.manager, "users/disable", opsBody{"id": id, "disabled": true, "reason": "隔离禁用"}).expect(t, 200, 0)
	g.call(t, fresh, "auth/me", nil).expect(t, 401, 40029)
	del := g.prepare(t, g.manager, "roles/"+role, opsBody{"reason": "回收测试角色"})
	del.Method = http.MethodDelete
	g.execute(t, del).expect(t, 200, 0)
	g.rows(t, 0, "SELECT COUNT(*) FROM gm_roles WHERE code=?", role)
	g.rows(t, 0, "SELECT COUNT(*) FROM gm_role_permissions WHERE role_code=?", role)
	g.rows(t, 0, "SELECT COUNT(*) FROM gm_ops_logs WHERE LOCATE(?,detail)>0 OR LOCATE(?,detail)>0", pw, next)
}

// lastAdmin 先锁住内置角色行，确认两个管理事务同时等待该锁再放行。
// 两位管理员各自尝试禁用、降级自己；无论提交顺序如何都必须只剩一名有效管理员。
func (g *opsGM) lastAdmin(t *testing.T) {
	a, b := g.manager, g.seed(t, "admin")
	const active = "SELECT COUNT(*) FROM gm_users WHERE role='admin' AND disabled=0"
	g.rows(t, 2, active)
	id, e := strconv.ParseInt(a.id, 10, 64)
	must(t, e)
	reqs := []*http.Request{
		g.prepare(t, a, "users/disable", opsBody{"id": id, "disabled": true, "reason": "最后管理员并发禁用"}),
		g.prepare(t, b, "users/role", opsBody{"userId": b.id, "role": "operator", "reason": "最后管理员并发降级"}),
	}
	tx, e := g.p.Begin()
	must(t, e)
	defer tx.Rollback()
	var row string
	must(t, tx.QueryRow("SELECT code FROM gm_roles WHERE code='admin' FOR UPDATE").Scan(&row))
	type response struct {
		idx  int
		resp *http.Response
		err  error
	}
	results := make(chan response, 2)
	for i, req := range reqs {
		go func() {
			r, err := g.client.Do(req)
			results <- response{i, r, err}
		}()
	}
	deadline := time.Now().Add(6 * time.Second)
	var waits int
	for time.Now().Before(deadline) {
		e = g.p.admin.QueryRow("SELECT COUNT(DISTINCT l.THREAD_ID) FROM performance_schema.data_locks l JOIN performance_schema.threads th ON th.THREAD_ID=l.THREAD_ID WHERE l.OBJECT_SCHEMA=? AND l.OBJECT_NAME='gm_roles' AND l.LOCK_STATUS='WAITING' AND th.PROCESSLIST_USER=?", g.p.name, g.pu["gm-1"].User).Scan(&waits)
		if e != nil || waits == 2 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	unlock := tx.Rollback()
	replies := []response{<-results, <-results}
	for _, out := range replies {
		if out.resp != nil {
			defer out.resp.Body.Close()
		}
	}
	must(t, e)
	must(t, unlock)
	if waits != 2 {
		t.Fatal("未证明两个本轮 GM 事务同时在等待管理员保护锁")
	}
	ok, denied := 0, 0
	for _, out := range replies {
		r := g.decode(t, reqs[out.idx], out.resp, out.err)
		u := []opsUser{a, b}[out.idx]
		action := []string{"gm.user.disable", "gm.user.role"}[out.idx]
		if r.code == 0 {
			r.expect(t, 200, 0)
			ok++
			g.call(t, u, "auth/me", nil).expect(t, 401, 40029)
			g.rows(t, 1, "SELECT COUNT(*) FROM gm_ops_logs WHERE operator=? AND action=? AND result_code=0 AND LOCATE('最后管理员',detail)>0", u.name, action)
		} else {
			r.expect(t, 400, 40030)
			denied++
			g.permissionSet(t, u, adminPerms)
			g.rows(t, 1, "SELECT COUNT(*) FROM gm_ops_logs WHERE operator=? AND action=? AND result_code=40030", u.name, action+".reject")
		}
	}
	if ok != 1 || denied != 1 {
		t.Fatal("并发禁用与降级没有恰好一笔成功和一笔拒绝")
	}
	g.rows(t, 1, active)
}
