package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptrace"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	cproto "github.com/cherry-game/cherry/net/proto"
	p "github.com/example/mmo-server/internal/protocol"
	"google.golang.org/protobuf/proto"
)

// role 创建单角色并返回其编码，权限从管理 HTTP 写入，测试账号随后只绑定该角色。
func (g *opsGM) role(t *testing.T, permissions ...string) string {
	t.Helper()
	name := "ops" + token(6)
	if permissions == nil {
		permissions = []string{}
	}
	g.call(t, g.manager, "roles", opsBody{"code": name, "name": "验收" + name, "permissions": permissions, "reason": "隔离新建"}).expect(t, 200, 0)
	return name
}

// changeRole 使用同一份实际管理协议替换权限。空数组必须清除授权。
func (g *opsGM) changeRole(t *testing.T, role string, permissions ...string) {
	t.Helper()
	if permissions == nil {
		permissions = []string{}
	}
	req := g.prepare(t, g.manager, "roles/"+role, opsBody{"permissions": permissions, "reason": "隔离授权"})
	req.Method = http.MethodPut
	g.execute(t, req).expect(t, 200, 0)
	g.rows(t, len(permissions), "SELECT COUNT(*) FROM gm_role_permissions WHERE role_code=?", role)
}

// contextFor 写权限集合与真实目标都从测试现场独立获知。伪造的查询参数不能更改结果。
func (g *opsGM) contextFor(t *testing.T, u opsUser, allowed bool) {
	t.Helper()
	r := g.call(t, u, "ops/context?userId=0&route=other&targetId=bad", nil)
	if !allowed {
		r.expect(t, 403, 40032)
		if len(r.fields) != 2 || r.fields["message"] == nil || bytes.Contains(r.raw, []byte(g.target)) || bytes.Contains(r.raw, []byte(g.route)) {
			t.Fatal("无权限获取到目标信息")
		}
		return
	}
	r.expect(t, 200, 0)
	var got struct{ UserID, Route, TargetID string }
	if json.Unmarshal(r.raw, &got) != nil || got.UserID != u.id || got.Route != g.route || got.TargetID != g.target || len(r.fields) != 5 {
		t.Fatal("操作上下文与独立库标识不符")
	}
}

// contextMatrix 逐一只授权一项，保证七个写权限相互独立。只读开关、导出和邮件不应泄露目标。
func (g *opsGM) contextMatrix(t *testing.T) {
	g.contextFor(t, g.manager, true)
	mixed := g.manager
	mixed.extra = "token"
	g.noForward(t, func() {
		for _, u := range []opsUser{g.operator, {extra: "token"}, {extra: "bearer"}, mixed} {
			g.contextFor(t, u, false)
		}
		g.call(t, opsUser{}, "ops/context", nil).expect(t, 401, 40029)
	})
	role := g.role(t)
	u := g.seed(t, role)
	g.contextFor(t, u, false)
	for _, perm := range []string{"player.rename", "player.restore", "account.password.reset", "player.bag.clear", "player.bag.move", "giftcode.manage", "ops.switch.write"} {
		g.changeRole(t, role, perm)
		g.contextFor(t, u, true)
	}
	for _, perm := range []string{"ops.switch.read", "giftcode.export", readDevices, readIP, "mail.context", "mail.send", "gm.user.manage"} {
		g.changeRole(t, role, perm)
		g.contextFor(t, u, false)
	}
	g.changeRole(t, role, "mail.context", "mail.read", "mail.send", "mail.send_all", "mail.resume")
	g.contextFor(t, u, false)
	g.call(t, u, "mail/context", nil).expect(t, 200, 0)
}

// denyBeforeBody 利用 HTTP 100-continue 观察服务端是否试图读取请求体。仅向通过
// liveAddr 归属校验的专属 GM 发请求，提前拒绝时不会发送正文。
func (g *opsGM) denyBeforeBody(t *testing.T, req *http.Request) {
	t.Helper()
	if req.ContentLength <= 0 || req.URL.Host != g.liveAddr(t, "gm-1") {
		t.Fatal("鉴权探针缺少正文或目标不符")
	}
	var read atomic.Bool
	req.Header.Set("Expect", "100-continue")
	req.Close = true
	tr := &http.Transport{Proxy: nil, DisableKeepAlives: true, ExpectContinueTimeout: 5 * time.Second}
	defer tr.CloseIdleConnections()
	cli := &http.Client{Transport: tr, Timeout: 8 * time.Second, CheckRedirect: g.client.CheckRedirect}
	req = req.WithContext(httptrace.WithClientTrace(req.Context(), &httptrace.ClientTrace{Got100Continue: func() { read.Store(true) }}))
	resp, e := cli.Do(req)
	r := g.decode(t, req, resp, e)
	if r.status != 403 || r.code != 40032 || read.Load() {
		t.Fatalf("%s %s 拒绝异常 HTTP=%d code=%d 读取正文=%t", req.Method, req.URL.Path, r.status, r.code, read.Load())
	}
}

// gameRename 不经过 GM 的第一道校验，在本轮真实游戏服验证已签发身份的事务复核。
// 仅使用本轮命名空间、独立创建的自定义 GM 和真实角色，不能指定目标节点。
func (g *opsGM) gameRename(t *testing.T, u opsUser, id int64, name string, expected int32) {
	t.Helper()
	if g.nc.ConnectedServerName() != g.prefix || g.route != "cherry-"+g.prefix+".remote.game.10001" {
		t.Fatal("NATS 目标不符")
	}
	uid, e := strconv.ParseInt(u.id, 10, 64)
	must(t, e)
	b := g.playerWrite(id, name)
	if u.sessionVersion == nil {
		t.Fatal("缺少登录时签发的会话版本")
	}
	in := &p.GmPlayerRenameRequest{
		PlayerId: id, NewName: name, RequestId: b["requestId"].(string), Reason: "隔离复核",
		Access: &p.GmOpsAccess{UserId: uid, Username: u.name, Role: u.role, Route: g.route, TargetId: g.target, SessionVersion: u.sessionVersion},
	}
	cp := cproto.BuildClusterPacket("gm-1.gm.player", "10001.gm.player", "rename")
	cp.ArgBytes, e = proto.Marshal(in)
	must(t, e)
	buf, e := proto.Marshal(cp)
	must(t, e)
	before := rowsOf(t, g.p.DB, "SELECT * FROM players WHERE player_id=?", id)
	const success = "SELECT id FROM gm_ops_logs WHERE action='player.rename' AND result_code=0 ORDER BY id"
	audits := rowsOf(t, g.p.DB, success)
	msg, e := g.nc.Request(g.route, buf, 5*time.Second)
	if e != nil {
		t.Fatal("游戏服权限复核未收到响应")
	}
	var out cproto.Response
	if proto.Unmarshal(msg.Data, &out) != nil || out.Code != expected {
		t.Fatalf("游戏服复核返回 %d，预期 %d", out.Code, expected)
	}
	if expected != 0 {
		if !slices.Equal(before, rowsOf(t, g.p.DB, "SELECT * FROM players WHERE player_id=?", id)) {
			t.Fatal("拒绝后游戏服仍改写角色")
		}
		if !slices.Equal(audits, rowsOf(t, g.p.DB, success)) {
			t.Fatal("拒绝后仍产生改名成功审计")
		}
		g.rows(t, 0, "SELECT COUNT(*) FROM gm_ops_receipts WHERE request_id=?", in.RequestId)
		return
	}
	var reply p.GmPlayerRenameResponse
	if proto.Unmarshal(out.Data, &reply) != nil || reply.Name != name || reply.PlayerId != id || reply.RequestId != in.RequestId {
		t.Fatal("游戏服改名对照回执错误")
	}
	g.rows(t, 1, "SELECT COUNT(*) FROM players WHERE player_id=? AND name=? AND active_name=?", id, name, name)
	g.rows(t, 1, "SELECT COUNT(*) FROM gm_ops_receipts r JOIN gm_ops_logs l ON l.id=r.audit_id WHERE r.request_id=? AND r.operator_id=? AND r.op='player.rename' AND r.result_code=0 AND l.action=r.op AND l.target_player_id=? AND l.result_code=0", in.RequestId, u.id, id)
}

// gameAccess 先实际成功，依次验证伪造目标、权限移除、空权限集、仅有孤儿授权的负例。
func (g *opsGM) gameAccess(t *testing.T) {
	const id int64 = 9007199254741211
	name, next := "old"+token(4), "new"+token(4)
	execSQL(t, g.p.DB, "INSERT INTO players(player_id,uid,name,active_name,created_at) VALUES(?,?,?,?,NOW(3))", id, g.uid, name, name)
	role := g.role(t, "player.rename")
	u := g.seed(t, role)
	g.contextFor(t, u, true)
	g.observeGM(t, func() {
		for key, c := range map[string]int{"X-GM-Target": 40082, "X-GM-Route": 40082, "X-GM-User-Id": 40032} {
			b := g.playerWrite(id, next)
			req := g.prepare(t, u, "player/rename", b)
			req.Header.Set(key, strings.Repeat("1", 64))
			status := 409
			if c == 40032 {
				status = 403
			}
			g.execute(t, req).expect(t, status, c)
			g.rows(t, 0, "SELECT COUNT(*) FROM gm_ops_receipts WHERE request_id=?", b["requestId"])
		}
	})
	g.rows(t, 1, "SELECT COUNT(*) FROM players WHERE player_id=? AND name=? AND active_name=?", id, name, name)
	g.playerSuccess(t, u, "rename", g.playerWrite(id, next), g.uid, next)
	g.changeRole(t, role, "gm.me")
	g.observeGM(t, func() { g.denyBeforeBody(t, g.prepare(t, u, "player/rename", g.playerWrite(id, name))) })
	g.gameRename(t, u, id, name, 40032)
	g.changeRole(t, role)
	g.gameRename(t, u, id, name, 40032)
	g.changeRole(t, role, "player.rename")
	g.gameRename(t, u, id, name, 0)
	// 在账号、角色和有效改名权限不变时，仅通过真实改密推进版本。相同目标和新名
	// 先用在途旧版本，再用重新签发的版本，排除因缺权限、重名等原因误拒的假阳性。
	if *u.sessionVersion != 0 {
		t.Fatal("未覆盖显式零版本的游戏服复核")
	}
	pw := token(16)
	g.secrets = append(g.secrets, pw)
	userID, err := strconv.ParseInt(u.id, 10, 64)
	must(t, err)
	g.call(t, g.manager, "users/password", opsBody{"id": userID, "password": pw, "reason": "隔离会话换代"}).expect(t, 200, 0)
	fresh := g.login(t, u.name, pw, role)
	if fresh.id != u.id || fresh.cookie == u.cookie || *fresh.sessionVersion <= *u.sessionVersion {
		t.Fatal("改密后未给同一账号签发新版本")
	}
	g.contextFor(t, fresh, true)
	g.rows(t, 1, "SELECT COUNT(*) FROM gm_role_permissions WHERE role_code=? AND perm='player.rename'", role)
	g.gameRename(t, u, id, next, 40032)
	g.gameRename(t, fresh, id, next, 0)
	// 人为构造权限行仍存在、角色记录已丢失的坏数据，限定到本轮角色并在用例结束时还原。
	execSQL(t, g.p.DB, "DELETE FROM gm_roles WHERE code=?", role)
	defer execSQL(t, g.p.DB, "INSERT INTO gm_roles(code,name,updated_by) VALUES(?,?,?)", role, "验收"+role, g.manager.name)
	g.rows(t, 1, "SELECT COUNT(*) FROM gm_role_permissions WHERE role_code=? AND perm='player.rename'", role)
	g.gameRename(t, fresh, id, name, 40032)
}
