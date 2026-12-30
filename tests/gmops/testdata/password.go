package main

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	client "github.com/cherry-game/cherry/net/parser/pomelo/client"
	p "github.com/example/mmo-server/internal/protocol"
	"golang.org/x/crypto/bcrypt"
)

// passwordWS 登录失败、旧令牌验证都会单独建立新连接，避免复用已有的网关绑定。
func (g *opsGM) passwordWS(t *testing.T) *client.Client {
	t.Helper()
	c := client.New(client.WithRequestTimeout(8*time.Second), client.WithErrorBreak(false))
	if c.ConnectToWS(g.liveAddr(t, opsGates["kick_old"]), "") != nil {
		t.Fatal("连接本轮登录网关失败")
	}
	t.Cleanup(c.Disconnect)
	return c
}

// denyPassword 只认可具体登录业务码，网络失败不算旧密码失效。
func (g *opsGM) denyPassword(t *testing.T, nick, pw, expected string) {
	t.Helper()
	c := g.passwordWS(t)
	defer c.Disconnect()
	_, err := c.Request("gate.user.issueToken", &p.IssueTokenRequest{Nickname: nick, Password: pw, DeviceId: "d" + token(5)})
	if got := status(err); got != expected {
		t.Fatalf("签发拒绝码 %s，预期 %s", got, expected)
	}
}

// passwordSession 使用指定密码通过真实 gateway 签发，不从重置请求推断登录结果。
func (g *opsGM) passwordSession(t *testing.T, nick, pw string, uid int64) *opsDevice {
	t.Helper()
	c, dev := g.passwordWS(t), "d"+token(5)
	var r p.IssueTokenResponse
	request(t, c, "gate.user.issueToken", &p.IssueTokenRequest{Nickname: nick, Password: pw, DeviceId: dev}, &r)
	if r.Uid != uid || r.AccessToken == "" || r.RefreshToken == "" {
		t.Fatal("签发账号或令牌不符")
	}
	g.secrets = append(g.secrets, r.AccessToken, r.RefreshToken)
	return &opsDevice{ws: c, id: dev, uid: uid, gate: opsGates["kick_old"], access: r.AccessToken, refresh: r.RefreshToken, expiry: r.RefreshExpireAt}
}

// pair 核对 access、refresh 的原始版本内容，防止仅因键不存在或 Redis 故障而误过。
func (g *opsGM) pair(t *testing.T, d *opsDevice, version int64) {
	t.Helper()
	want := "v2|" + opsID(d.uid) + "|" + d.id + "|" + opsID(version)
	for _, k := range []string{":access:" + d.access, ":refresh:" + d.refresh} {
		if raw, err := g.redis.Get(g.prefix + k); err != nil || raw != want {
			t.Fatal("令牌版本值或存储状态不符")
		}
	}
}

// denyOldPair 确认密码重置已提交且 Redis 索引吊销未发生时，两个入口都按密码版本拒绝。
func (g *opsGM) denyOldPair(t *testing.T, old *opsDevice) {
	t.Helper()
	g.pair(t, old, 0)
	for _, v := range []struct {
		route, code string
		input       any
	}{
		{"gate.user.login", "40011", &p.TokenLoginRequest{AccessToken: old.access, ServerId: 10001, DeviceId: old.id}},
		{"gate.user.refreshToken", "40012", &p.RefreshTokenRequest{RefreshToken: old.refresh}},
	} {
		c := g.passwordWS(t)
		_, err := c.Request(v.route, v.input)
		c.Disconnect()
		if got := status(err); got != v.code {
			t.Fatalf("旧凭据 %s 返回 %s，应为 %s", v.route, got, v.code)
		}
	}
	g.pair(t, old, 0)
}

// resetReceipt 在独立连接上读取已提交的重置回执和对应审计，比较原操作号、目标、状态及密码脱敏。
func (g *opsGM) resetReceipt(t *testing.T, requestID, uid, state string, code int, pw string) int64 {
	t.Helper()
	var audit int64
	var raw string
	must(t, g.p.QueryRow("SELECT r.audit_id,r.response FROM gm_ops_receipts r JOIN gm_ops_logs l ON r.audit_id=l.id WHERE r.op='account.password.reset' AND l.action=r.op AND l.result_code=0 AND r.operator_id=? AND l.operator=? AND r.request_id=? AND r.target_id=? AND r.node_id='10001' AND l.target_uid=? AND r.result_code=?", g.manager.id, g.manager.name, requestID, g.target, uid, code).Scan(&audit, &raw))
	var got struct{ RequestID, UID, TokenRevoke string }
	if json.Unmarshal([]byte(raw), &got) != nil || got.RequestID != requestID || got.UID != uid || got.TokenRevoke != state || audit < 1 {
		t.Fatal("密码重置回执未按原单保存正确状态")
	}
	g.rows(t, 0, "SELECT COUNT(*) FROM gm_ops_logs WHERE LOCATE(?,detail)>0 OR LOCATE(?,detail)>0", pw, g.password)
	g.rows(t, 0, "SELECT COUNT(*) FROM gm_ops_receipts WHERE LOCATE(?,response)>0 OR LOCATE(?,response)>0", pw, g.password)
	return audit
}

// twoLogins 依靠独立 MySQL 连接的真实语句日志证明两名不同受限用户均核验过同一昵称。
// 两个 login 进程共用 Redis，账号哈希缓存的键和值必须严格唯一。
func (g *opsGM) twoLogins(t *testing.T, mark, nick, uid, hash string) {
	t.Helper()
	if g.pu["login-1"].User == g.pu["login-2"].User {
		t.Fatal("登录节点账号未隔离")
	}
	for _, node := range []string{"login-1", "login-2"} {
		var n int
		must(t, g.p.admin.QueryRow("SELECT COUNT(*) FROM mysql.general_log WHERE event_time>=? AND user_host LIKE ? AND command_type IN ('Execute','Query') AND LOWER(CONVERT(argument USING utf8mb4)) LIKE 'select%accounts%' AND LOCATE(?,argument)>0", mark, g.pu[node].User+"[%", nick).Scan(&n))
		if n == 0 {
			t.Fatal(node, "没有独立查询本轮账号")
		}
	}
	key := g.prefix + ":account:nickname:" + nick
	if raw, err := g.redis.Get(key); err != nil || raw != uid+"|"+hash || g.redis.TTL(key) <= 0 {
		t.Fatal("登录节点未共用有效的最新账号缓存")
	}
	for _, k := range g.redis.Keys() {
		if strings.Contains(k, ":account:nickname:") && strings.HasSuffix(k, ":"+nick) && k != key {
			t.Fatal("同一昵称存在重复的账号缓存")
		}
	}
}

// reset 只让本账号令牌索引访问失败。GM 会话、数据库与普通 Redis 读取均保持正常。
func (g *opsGM) reset(t *testing.T) {
	const resetPath = "account/password/reset"
	const revokePath = "account/password/revoke"
	nick, pw := "p"+token(6), "n"+token(15)
	g.secrets = append(g.secrets, pw)
	mark := g.p.mark(t)
	old := g.bind(t, opsGates["kick_old"], nick, "d"+token(5), 0, false)
	uid := opsID(old.uid)
	other := g.passwordSession(t, nick, g.password, old.uid)
	other.ws.Disconnect()
	var oldHash string
	must(t, g.p.QueryRow("SELECT password FROM accounts WHERE uid=? AND password_changed_at=0", uid).Scan(&oldHash))
	g.twoLogins(t, mark, nick, uid, oldHash)
	g.pair(t, old, 0)
	cache := g.prefix + ":account:nickname:" + nick
	users := rowsOf(t, g.p.DB, "SELECT * FROM gm_users")
	id := g.requestID()
	b := opsBody{"uid": uid, "requestId": id, "reason": "隔离改密", "newPassword": pw}
	retry := opsBody{"uid": uid, "requestId": id}
	index := "tokens:uid:" + uid
	if !g.redis.Exists(g.prefix + ":" + index) {
		t.Fatal("缺少初始令牌索引")
	}
	g.failRedis(t, index, func() {
		r := g.call(t, g.manager, resetPath, b)
		r.expect(t, 503, 40089)
		var v struct{ UID, RequestID, TokenRevoke, Message string }
		if json.Unmarshal(r.raw, &v) != nil || v.RequestID != id || v.UID != uid || v.TokenRevoke != "pending" || v.Message != "password updated; token revoke pending" {
			t.Fatal("吊销失败未返回可补偿的原单")
		}
	})
	g.checkRemoval(t, old.uid, old.id)
	if g.redis.Exists(cache) {
		t.Fatal("重置后仍命中旧账号缓存")
	}
	var hash string
	var version int64
	must(t, g.p.QueryRow("SELECT password,password_changed_at FROM accounts WHERE uid=?", uid).Scan(&hash, &version))
	cost, e := bcrypt.Cost([]byte(hash))
	if e != nil || cost != 9 || version <= 0 || hash == oldHash || bcrypt.CompareHashAndPassword([]byte(hash), []byte(pw)) != nil {
		t.Fatal("重置未提交新版本或密码哈希错误")
	}
	audit := g.resetReceipt(t, id, uid, "pending", 40089, pw)
	g.denyOldPair(t, old)
	g.denyPassword(t, nick, g.password, "40010")
	g.denyPassword(t, nick, g.password, "40010")
	mark = g.p.mark(t)
	one := g.passwordSession(t, nick, pw, old.uid)
	two := g.passwordSession(t, nick, pw, old.uid)
	g.twoLogins(t, mark, nick, uid, hash)
	g.pair(t, one, version)
	g.pair(t, two, version)
	// 错号、错 UID、错路由或错库都不能消耗原回执，重发 reset 也不等价于 revoke。
	g.call(t, g.manager, revokePath, opsBody{"uid": uid, "requestId": g.requestID()}).expect(t, 404, 40031)
	g.call(t, g.manager, revokePath, opsBody{"uid": opsID(g.uid), "requestId": id}).expect(t, 409, 40082)
	for k, v := range map[string]string{"X-GM-Target": strings.Repeat("0", 64), "X-GM-Route": g.route + "-other"} {
		req := g.prepare(t, g.manager, revokePath, retry)
		req.Header.Set(k, v)
		g.execute(t, req).expect(t, 409, 40082)
	}
	g.call(t, g.manager, resetPath, b).expect(t, 503, 40089)
	g.pair(t, old, 0)
	g.pair(t, one, version)
	g.pair(t, two, version)
	if audit != g.resetReceipt(t, id, uid, "pending", 40089, pw) {
		t.Fatal("错误补偿改变原始审计")
	}
	g.rows(t, 0, "SELECT COUNT(*) FROM gm_ops_logs WHERE target_uid=? AND action='account.password.revoke' AND result_code=0", uid)
	revoke := func() {
		t.Helper()
		r := g.call(t, g.manager, revokePath, retry)
		r.expect(t, 200, 0)
		var v struct {
			UID     string
			Revoked bool
		}
		if json.Unmarshal(r.raw, &v) != nil || v.UID != uid || !v.Revoked {
			t.Fatal("原单补偿响应错误")
		}
	}
	revoke()
	if audit != g.resetReceipt(t, id, uid, "revoked", 0, pw) {
		t.Fatal("没有在原回执上完成补偿")
	}
	for _, d := range []*opsDevice{old, other, one, two} {
		if g.redis.Exists(g.prefix+":access:"+d.access) || g.redis.Exists(g.prefix+":refresh:"+d.refresh) {
			t.Fatal("补偿后仍有残留令牌")
		}
	}
	if g.redis.Exists(g.prefix+":"+index) || g.redis.Exists(cache) {
		t.Fatal("补偿未完整清理本账号索引和缓存")
	}

	fresh := g.passwordSession(t, nick, pw, old.uid)
	var bound p.TokenLoginResponse
	request(t, fresh.ws, "gate.user.login", &p.TokenLoginRequest{AccessToken: fresh.access, ServerId: 10001, DeviceId: fresh.id}, &bound)
	if bound.Uid != old.uid {
		t.Fatal("补偿后新登录身份错误")
	}
	g.records(t, old.uid, fresh)
	before := g.opsSnapshot(t)
	revoke()
	r := g.call(t, g.manager, resetPath, b)
	r.expect(t, 200, 0)
	var done struct{ UID, TokenRevoke, RequestID string }
	if json.Unmarshal(r.raw, &done) != nil || done.TokenRevoke != "revoked" || done.UID != uid || done.RequestID != id {
		t.Fatal("重放未返回已完成状态")
	}
	compare(t, before, g.opsSnapshot(t))
	g.rows(t, 1, "SELECT COUNT(*) FROM gm_ops_logs WHERE target_uid=? AND action='account.password.revoke' AND result_code=0", uid)
	g.rows(t, 1, "SELECT COUNT(*) FROM gm_ops_logs WHERE target_uid=? AND action='account.password.reset' AND result_code=0", uid)
	g.rows(t, 1, "SELECT COUNT(*) FROM accounts WHERE uid=? AND password_changed_at=? AND BINARY password=?", uid, version, hash)
	if !slices.Equal(users, rowsOf(t, g.p.DB, "SELECT * FROM gm_users")) {
		t.Fatal("玩家密码操作意外修改 GM 账号")
	}
	if !g.redis.Exists(cache) {
		t.Fatal("重放已完成操作仍然清理了新缓存")
	}
	g.pair(t, fresh, version)
	g.rotate(t, fresh)
	g.records(t, old.uid, fresh)
	g.pair(t, fresh, version)
	for _, process := range g.processes {
		if strings.Contains(process.output(), pw) {
			t.Fatal("节点输出包含玩家密码", process.id)
		}
	}
}
