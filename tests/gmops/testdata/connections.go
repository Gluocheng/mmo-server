package main

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	p "github.com/example/mmo-server/internal/protocol"
	"github.com/gorilla/websocket"
)

// watchedConn 只观察原始 TCP 连接的关闭，不解析修改流量。与网关主动清理的 SREM
// 共同证明设备真的断开，不能只靠令牌失效、Redis 列表变空或调用超时判通过。
type watchedConn struct {
	net.Conn
	closed atomic.Bool
}

// Read 记录对端断开，超时不能充当连接关闭证据。
func (c *watchedConn) Read(b []byte) (int, error) {
	n, err := c.Conn.Read(b)
	var ne net.Error
	if err != nil && !(errors.As(err, &ne) && ne.Timeout()) {
		c.closed.Store(true)
	}
	return n, err
}

// Close 收到服务端 Kick 后 Cherry 客户端会主动关闭连接，测试清理在所有断言之后才执行。
func (c *watchedConn) Close() error {
	c.closed.Store(true)
	return c.Conn.Close()
}

type watchedDevice struct {
	*opsDevice
	conn *watchedConn
	sid  string
}

// watchDevice Cherry 客户端只读取默认拨号器。本专用包串行运行，仅在同步拨号时
// 置换为限定本轮已启动 gate-2 的直连拨号器，失败或返回均立即恢复原值。
func (g *opsGM) watchDevice(t *testing.T, nick, pw string, uid int64) *watchedDevice {
	t.Helper()
	gate := opsGates["device_limit"]
	addr := g.liveAddr(t, gate)
	var conn *watchedConn
	original := websocket.DefaultDialer
	defer func() { websocket.DefaultDialer = original }()
	websocket.DefaultDialer = &websocket.Dialer{HandshakeTimeout: 8 * time.Second, NetDialContext: func(ctx context.Context, network, dest string) (net.Conn, error) {
		if network != "tcp" || dest != addr || conn != nil {
			return nil, errors.New("拒绝非本轮 WS 目标")
		}
		raw, err := (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, "tcp4", addr)
		if err != nil {
			return nil, err
		}
		conn = &watchedConn{Conn: raw}
		return conn, nil
	}}
	d := g.bindPassword(t, gate, nick, pw, "d"+token(5), uid, false)
	if conn == nil || conn.closed.Load() {
		t.Fatal("未观察到独立的 WS 连接")
	}
	sid := g.redis.HGet(g.deviceHash(d), "gatewaySid")
	if sid == "" {
		t.Fatal("设备未写入 SID")
	}
	return &watchedDevice{d, conn, sid}
}

// deviceHash 对照设计中的真实会话键，所有字段都来自已核验的 WS 应答。
func (g *opsGM) deviceHash(d *opsDevice) string {
	return g.prefix + ":gmops:device:" + opsID(d.uid) + ":" + d.id
}

// liveDevices 通过现有连接查询角色列表，不重新签发凭证。逐一核实 SID、两种索引和令牌版本。
func (g *opsGM) liveDevices(t *testing.T, version int64, devices ...*watchedDevice) {
	t.Helper()
	uid := devices[0].uid
	var want []*opsDevice
	for _, d := range devices {
		if d.uid != uid || d.conn.closed.Load() || g.redis.HGet(g.deviceHash(d.opsDevice), "gatewaySid") != d.sid {
			t.Fatal("应保留的连接已断开或 SID 被替换")
		}
		g.pair(t, d.opsDevice, version)
		// 即使令牌键还在，丢失反向索引也会使此后无法完整吊销。
		for _, member := range []string{"a:" + d.access, "r:" + d.refresh} {
			if ok, err := g.redis.IsMember(g.prefix+":tokens:uid:"+opsID(uid), member); err != nil || !ok {
				t.Fatal("仍在线的设备缺少令牌索引")
			}
		}
		request(t, d.ws, "game.player.select", &p.None{}, &p.PlayerSelectResponse{})
		want = append(want, d.opsDevice)
	}
	g.records(t, uid, want...)
	g.limitMembers(t, uid, want...)
}

// limitMembers 旧限额 Set 也必须与唯一有效绑定一致，避免残留记录长期占用设备名额。
func (g *opsGM) limitMembers(t *testing.T, uid int64, devices ...*opsDevice) {
	t.Helper()
	key := g.prefix + ":session:uid:" + opsID(uid) + ":devices"
	if len(devices) == 0 {
		if g.redis.Exists(key) {
			t.Error("关闭后仍有设备限额记录")
		}
		return
	}
	var ids []string
	for _, d := range devices {
		ids = append(ids, d.id)
	}
	slices.Sort(ids)
	actual, err := g.redis.Members(key)
	if err != nil || !slices.Equal(ids, actual) {
		t.Fatalf("设备限额记录数量 %d，预期 %d 或成员不符", len(actual), len(ids))
	}
}

// resetChecks 每个子项独立创建账号和会话，重置失败不能挡住后续的补偿故障验收。
func (g *opsGM) resetChecks(t *testing.T) {
	t.Run("allReset", func(t *testing.T) { g.multiLogout(t, false, false) })
	t.Run("allRevoke", func(t *testing.T) { g.multiLogout(t, true, false) })
	t.Run("revokeAudit", func(t *testing.T) { g.multiLogout(t, true, true) })
}

// bindingChecks 同一条 WS 上分别使用另一设备、另一账号的真实凭据再次请求登录。
func (g *opsGM) bindingChecks(t *testing.T) {
	t.Run("sameUID", func(t *testing.T) { g.rebindSID(t, false) })
	t.Run("otherUID", func(t *testing.T) { g.rebindSID(t, true) })
}

// multiLogout 补偿场景只用一台旧会话制造 pending，再以新密码同时登录两台。
// 在真正的补偿请求之前两台均可用，不能把第一次重置的踢线效果算给后续补偿。
func (g *opsGM) multiLogout(t *testing.T, compensate, failAudit bool) {
	nick, pw, id := "p"+token(6), "n"+token(14), g.requestID()
	g.secrets = append(g.secrets, pw)
	var uid, version int64
	loginPW := g.password
	var old *opsDevice
	reset := func() opsHTTP {
		t.Helper()
		return g.call(t, g.manager, "account/password/reset", opsBody{"uid": opsID(uid), "requestId": id, "newPassword": pw, "reason": "隔离多端回归"})
	}
	if compensate {
		old = g.bind(t, opsGates["kick_old"], nick, "d"+token(5), 0, false)
		uid = old.uid
		g.failRedis(t, "tokens:uid:"+opsID(uid), func() { reset().expect(t, 503, 40089) })
		g.checkRemoval(t, uid, old.id)
		g.resetReceipt(t, id, opsID(uid), "pending", 40089, pw)
		g.pair(t, old, 0)
		must(t, g.p.QueryRow("SELECT password_changed_at FROM accounts WHERE uid=?", uid).Scan(&version))
		if version <= 0 {
			t.Fatal("未提交待补偿的版本")
		}
		loginPW = pw
	}

	a := g.watchDevice(t, nick, loginPW, uid)
	uid = a.uid
	b := g.watchDevice(t, nick, loginPW, uid)
	other := g.watchDevice(t, "p"+token(6), g.password, 0)
	if a.sid == b.sid || a.id == b.id || other.uid == uid || other.sid == a.sid || other.sid == b.sid {
		t.Fatal("未建立相互独立的两台设备与对照账号")
	}
	g.liveDevices(t, version, a, b)
	g.liveDevices(t, 0, other)
	revoke := func() opsHTTP {
		t.Helper()
		return g.call(t, g.manager, "account/password/revoke", opsBody{"uid": opsID(uid), "requestId": id})
	}
	index, cache := g.prefix+":tokens:uid:"+opsID(uid), g.prefix+":account:nickname:"+nick
	if failAudit {
		before := g.opsSnapshot(t)
		tokens, err := g.redis.Members(index)
		must(t, err)
		cached, err := g.redis.Get(cache)
		must(t, err)
		if len(tokens) != 6 || cached == "" {
			t.Fatal("故障前未保留旧令牌、两台新设备和登录缓存")
		}
		drop := opsTrigger(t, g.p, "gm_ops_logs")
		mark := g.p.mark(t)
		r := revoke()
		drop()
		r.expect(t, 503, 40090)
		// 真实 game 身份触发了指定补偿的 INSERT，排除前置服务失败造成的假阳性。
		var hits int
		must(t, g.p.admin.QueryRow("SELECT COUNT(*) FROM mysql.general_log WHERE event_time>=? AND user_host LIKE ? AND command_type IN ('Execute','Query') AND LOWER(REPLACE(CONVERT(argument USING utf8mb4),CHAR(96),'')) LIKE 'insert into gm_ops_logs%' AND LOCATE('account.password.revoke',argument)>0", mark, g.pu["10001"].User+"[%").Scan(&hits))
		if hits == 0 {
			t.Fatal("未观察到显式补偿的审计写入")
		}
		compare(t, before, g.opsSnapshot(t))
		g.resetReceipt(t, id, opsID(uid), "pending", 40089, pw)
		g.liveDevices(t, 0, other)
		closed, missing := 0, 0
		for _, d := range []*watchedDevice{a, b} {
			if d.conn.closed.Load() {
				closed++
			}
			if !g.redis.Exists(g.prefix+":access:"+d.access) || !g.redis.Exists(g.prefix+":refresh:"+d.refresh) {
				missing++
			}
		}
		remaining, idxErr := g.redis.Members(index)
		after, cacheErr := g.redis.Get(cache)
		if closed != 0 || missing != 0 || idxErr != nil || !slices.Equal(tokens, remaining) || cacheErr != nil || cached != after {
			t.Errorf("显式补偿审计失败后目标断开 %d/2，令牌缺失 %d/2，索引剩余 %d/6，登录缓存保留=%t", closed, missing, len(remaining), cached == after)
		}
		g.pair(t, old, 0)
		g.liveDevices(t, version, a, b)
		return
	}
	var result struct {
		UID, TokenRevoke, RequestID string
		Revoked                     bool
	}
	if compensate {
		r := revoke()
		r.expect(t, 200, 0)
		if json.Unmarshal(r.raw, &result) != nil || !result.Revoked || result.UID != opsID(uid) {
			t.Fatal("未返回当前账号的吊销确认")
		}
		g.rows(t, 1, "SELECT COUNT(*) FROM gm_ops_logs WHERE target_uid=? AND action='account.password.revoke' AND result_code=0", uid)
	} else {
		r := reset()
		r.expect(t, 200, 0)
		if json.Unmarshal(r.raw, &result) != nil || result.TokenRevoke != "revoked" || result.UID != opsID(uid) || result.RequestID != id {
			t.Fatal("未返回当前重置单的完整吊销回执")
		}
	}
	g.resetReceipt(t, id, opsID(uid), "revoked", 0, pw)
	if g.redis.Exists(index) || g.redis.Exists(cache) || old != nil && (g.redis.Exists(g.prefix+":access:"+old.access) || g.redis.Exists(g.prefix+":refresh:"+old.refresh)) {
		t.Error("吊销成功后仍有旧令牌、令牌索引或登录缓存")
	}
	g.assertKicked(t, a, b, other)
}

// assertKicked 读到网络关闭以及对应设备 SREM 才计数。第三条无关连接必须保留原 SID 且能继续游戏。
func (g *opsGM) assertKicked(t *testing.T, a, b, other *watchedDevice) {
	t.Helper()
	key := g.prefix + ":session:uid:" + opsID(a.uid) + ":devices/"
	deadline := time.Now().Add(4 * time.Second)
	count, removed := 0, 0
	for {
		count, removed = 0, 0
		for _, d := range []*watchedDevice{a, b} {
			if d.conn.closed.Load() {
				count++
			}
			if _, ok := g.removed.Load(key + d.id); ok {
				removed++
			}
		}
		if count == 2 && removed == 2 || time.Now().After(deadline) {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	g.liveDevices(t, 0, other)
	for _, d := range []*watchedDevice{a, b} {
		if g.redis.Exists(g.prefix+":access:"+d.access) || g.redis.Exists(g.prefix+":refresh:"+d.refresh) {
			t.Error("成功吊销后仍保留目标令牌")
		}
	}
	if count != 2 || removed != 2 {
		t.Fatalf("目标 WS 断开 %d/2，网关移除 %d/2，对照 UID 仍可请求", count, removed)
	}
	g.records(t, a.uid)
	g.limitMembers(t, a.uid)
	g.page(t, g.manager, a.uid, nil, true, 0, 0)
}

// rebindSID 另一条未绑定 WS 签发新凭据，在原来的已绑定 WS 上重新登录。
// 若明确拒绝重复登录，原身份须完整保留；若允许切换，原身份必须彻底从两种索引消失。
func (g *opsGM) rebindSID(t *testing.T, otherUID bool) {
	nick := "p" + token(5)
	first := g.watchDevice(t, nick, g.password, 0)
	g.liveDevices(t, 0, first)
	if otherUID {
		nick = "p" + token(5)
	}
	issuer := g.passwordWS(t)
	dev := "d" + token(5)
	var issued p.IssueTokenResponse
	request(t, issuer, "gate.user.issueToken", &p.IssueTokenRequest{Nickname: nick, Password: g.password, DeviceId: dev}, &issued)
	issuer.Disconnect()
	if issued.Uid <= 0 || issued.AccessToken == "" || issued.RefreshToken == "" || (issued.Uid != first.uid) != otherUID {
		t.Fatal("第二组凭据的账号不符")
	}
	g.secrets = append(g.secrets, issued.AccessToken, issued.RefreshToken)
	fresh := &opsDevice{ws: first.ws, gate: first.gate, uid: issued.Uid, id: dev, access: issued.AccessToken, refresh: issued.RefreshToken, expiry: issued.RefreshExpireAt}
	g.pair(t, fresh, 0)
	msg, err := first.ws.Request("gate.user.login", &p.TokenLoginRequest{AccessToken: fresh.access, ServerId: 10001, DeviceId: dev})
	active := fresh
	if err != nil {
		if status(err) != "40001" {
			t.Fatal("同 SID 再登录未返回明确的登录拒绝", status(err))
		}
		active = first.opsDevice
		if otherUID {
			g.records(t, fresh.uid)
			g.limitMembers(t, fresh.uid)
		}
		g.liveDevices(t, 0, first)
	} else {
		var bound p.TokenLoginResponse
		if first.ws.Serializer().Unmarshal(msg.Data, &bound) != nil || bound.Uid != fresh.uid {
			t.Fatal("同 SID 再登录回执对应错误账号")
		}
		if g.redis.HGet(g.deviceHash(fresh), "gatewaySid") != first.sid {
			t.Fatal("第二次绑定未使用原 SID")
		}
		g.noOldBinding(t, first.opsDevice, "同 SID 再登录")
		if !t.Failed() {
			g.liveDevices(t, 0, &watchedDevice{fresh, first.conn, first.sid})
		}
	}
	first.ws.Disconnect()
	g.checkRemoval(t, active.uid, active.id)
	awaitOps(t, "当前 SID 关闭后清理最新设备", func() bool { return !g.redis.Exists(g.deviceHash(active)) })
	g.noOldBinding(t, first.opsDevice, "连接关闭")
	g.noOldBinding(t, fresh, "连接关闭")
}

// noOldBinding 分开核实 Hash、GM 查询索引和设备限额集合，避免只覆盖其中一个清理路径。
func (g *opsGM) noOldBinding(t *testing.T, d *opsDevice, stage string) {
	t.Helper()
	has := g.redis.Exists(g.deviceHash(d))
	index, _ := g.redis.IsMember(g.prefix+":gmops:device:uid:"+opsID(d.uid), d.id)
	limit, _ := g.redis.IsMember(g.prefix+":session:uid:"+opsID(d.uid)+":devices", d.id)
	if has || index || limit {
		t.Errorf("%s后设备残留 Hash=%t 索引=%t 限额=%t", stage, has, index, limit)
	}
}
