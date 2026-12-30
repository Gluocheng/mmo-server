package main

import (
	"fmt"
	"testing"
	"time"

	client "github.com/cherry-game/cherry/net/parser/pomelo/client"
	p "github.com/example/mmo-server/internal/protocol"
)

type opsDevice struct {
	ws                        *client.Client
	uid                       int64
	gate, id, access, refresh string
	expiry                    int64
}

// awaitOps 等待可验证状态，不用固定延迟推测异步关闭或刷新是否完成。
func awaitOps(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(6 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("未观察到%s", what)
		}
		time.Sleep(15 * time.Millisecond)
	}
}

// bind 仅在已核验网关上签发绑定；客户端填入假 IP 验证网关必须使用 RemoteAddr。
// WS 原始错误会带请求体，沿用隔离设施的 status 和 request 保留业务码即可。
func (h *opsLab) bind(t *testing.T, gate, nick, device string, uid int64, limit bool) *opsDevice {
	t.Helper()
	return h.bindPassword(t, gate, nick, h.password, device, uid, limit)
}

// bindPassword 支持在原凭据已失效、待补偿回执尚未完成时，用新密码创建真实会话。
func (h *opsLab) bindPassword(t *testing.T, gate, nick, password, device string, uid int64, limit bool) *opsDevice {
	t.Helper()
	c := client.New(client.WithRequestTimeout(8*time.Second), client.WithErrorBreak(false))
	if c.ConnectToWS(h.liveAddr(t, gate), "") != nil {
		t.Fatal("无法连接本轮网关", gate)
	}
	t.Cleanup(c.Disconnect)
	var issued p.IssueTokenResponse
	request(t, c, "gate.user.issueToken", &p.IssueTokenRequest{Nickname: nick, Password: password, DeviceId: device, ClientIp: "192.0.2.88"}, &issued)
	if issued.Uid <= 0 || uid > 0 && uid != issued.Uid || issued.AccessToken == "" || issued.RefreshToken == "" {
		t.Fatal("签发账号或令牌错误")
	}
	h.secrets = append(h.secrets, issued.AccessToken, issued.RefreshToken)
	d := &opsDevice{ws: c, uid: issued.Uid, gate: gate, id: device, access: issued.AccessToken, refresh: issued.RefreshToken, expiry: issued.RefreshExpireAt}
	body := &p.TokenLoginRequest{AccessToken: d.access, ServerId: 10001, DeviceId: d.id}
	if limit {
		_, err := c.Request("gate.user.login", body)
		if status(err) != "40016" {
			t.Fatal("第三台设备未命中限额", status(err))
		}
		c.Disconnect()
		return d
	}
	var login p.TokenLoginResponse
	request(t, c, "gate.user.login", body, &login)
	if login.Uid != d.uid || !h.redis.Exists(h.prefix+":refresh:"+d.refresh) {
		t.Fatal("登录回执与签发不符")
	}
	key := fmt.Sprintf("%s:session:uid:%d:devices", h.prefix, d.uid)
	present, _ := h.redis.IsMember(key, d.id)
	if present != (gate == opsGates["device_limit"]) {
		t.Fatal("实际注册策略不符", gate)
	}
	return d
}

// rotate 使用原连接真刷新；按秒跨过上次签发时刻，并缩短桩中的剩余 TTL，以免未续期也判成功。
func (h *opsLab) rotate(t *testing.T, d *opsDevice) {
	t.Helper()
	now := time.Now().Unix()
	awaitOps(t, "下一秒", func() bool { return time.Now().Unix() > now })
	h.redis.FastForward(time.Minute)
	var r p.RefreshTokenResponse
	request(t, d.ws, "gate.user.refreshToken", &p.RefreshTokenRequest{RefreshToken: d.refresh}, &r)
	if r.AccessToken == "" || r.RefreshToken == "" || r.RefreshToken == d.refresh || r.AccessToken == d.access ||
		r.RefreshExpireAt <= d.expiry || h.redis.Exists(h.prefix+":refresh:"+d.refresh) || !h.redis.Exists(h.prefix+":refresh:"+r.RefreshToken) {
		t.Fatal("刷新未续期或新旧凭证未轮换")
	}
	d.access, d.refresh, d.expiry = r.AccessToken, r.RefreshToken, r.RefreshExpireAt
	h.secrets = append(h.secrets, d.access, d.refresh)
}

// wsLifecycle 夹具验证真实 WS 生命周期；完整作业在每一步另查新设备记录和 GM JSON。
func (h *opsLab) wsLifecycle(t *testing.T, policy string, observe func(string, int64, []*opsDevice)) {
	t.Helper()
	gate, nick, first := opsGates[policy], "p"+token(5), "d"+token(5)
	a := h.bind(t, gate, nick, first, 0, false)
	uid := a.uid
	check := func(stage string, want ...*opsDevice) {
		t.Helper()
		if observe != nil {
			observe(stage, uid, want)
		}
	}
	check("login", a)
	h.rotate(t, a)
	check("refresh", a)
	var out p.LogoutResponse
	request(t, a.ws, "gate.user.logout", &p.LogoutRequest{AccessToken: a.access, RefreshToken: a.refresh}, &out)
	if !out.Ok || h.redis.Exists(h.prefix+":refresh:"+a.refresh) || h.redis.Exists(h.prefix+":access:"+a.access) {
		t.Fatal("登出未吊销当前令牌")
	}
	h.checkRemoval(t, uid, a.id)
	check("logout")
	a.ws.Disconnect()

	// 清除上一次 SREM 证据，防止把登出的回调误作本次踢旧。
	key := fmt.Sprintf("%s:session:uid:%d:devices/", h.prefix, uid)
	h.removed.Delete(key + first)
	a = h.bind(t, gate, nick, first, uid, false)
	check("relogin", a)
	b := h.bind(t, gate, nick, "d"+token(5), uid, false)
	if policy == "device_limit" {
		check("two", a, b)
		h.bind(t, gate, nick, "d"+token(5), uid, true)
		check("limited", a, b)
		a.ws.Disconnect()
	}
	// kick_old 分支不主动断开第一台，必须观察到服务端主动关闭的清理证据。
	h.checkRemoval(t, uid, a.id)
	check("replace", b)
	newer := h.bind(t, gate, nick, b.id, uid, false)
	if policy == "device_limit" {
		b.ws.Disconnect()
	}
	awaitOps(t, "同设备旧连接退出", func() bool { _, ok := h.removed.Load(key + b.id); return ok })
	check("sameDevice", newer)
	h.removed.Delete(key + b.id)
	newer.ws.Disconnect()
	h.checkRemoval(t, uid, newer.id)
	check("closed")
}
