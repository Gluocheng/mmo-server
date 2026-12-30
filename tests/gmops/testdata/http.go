package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"golang.org/x/crypto/bcrypt"
)

const faultText = "fixture-private-ops"
const readDevices = "account.devices.read"
const readIP = "account.devices.ip"

type opsUser struct {
	id, name, role, cookie, extra string
	sessionVersion                *int64
}

type opsHTTP struct {
	status, code int
	raw          []byte
	fields       map[string]json.RawMessage
	cookie       string
}

// opsGM 仅持有本轮健康检查通过的 GM 及由本轮独立身份签发的 Cookie。
type opsGM struct {
	*opsLab
	manager, operator opsUser
	fault             atomic.Pointer[opsFault]
	uid               int64
}

// startGM 预置一个仅用于读鉴权的账号，防止在空数据集上用 404 冒充通过。
func startGM(t *testing.T, h *opsLab) *opsGM {
	t.Helper()
	g := &opsGM{opsLab: h, uid: 9007199254740993}
	execSQL(t, h.p.DB, "INSERT INTO accounts(uid,nickname,password,created_at) VALUES(?,?,?,NOW(3))", g.uid, "q"+token(5), "unused")
	g.installFaults()
	g.manager = g.login(t, g.gmUser, g.gmPass, "admin")
	g.operator = g.seed(t, "operator")
	return g
}

// seed 仅向本轮玩家库写入随机测试身份，不从已有 profile、环境变量或前端读取账号。
func (g *opsGM) seed(t *testing.T, role string) opsUser {
	t.Helper()
	name, pw := "op"+token(6), token(15)
	digest, err := bcrypt.GenerateFromPassword([]byte(pw), bcrypt.MinCost)
	must(t, err)
	execSQL(t, g.p.DB, "INSERT INTO gm_users(username,password_hash,role,created_at) VALUES(?,?,?,NOW(3))", name, digest, role)
	return g.login(t, name, pw, role)
}

// login 由独立库连接确定预期身份，不以待测接口自己提供的编号作为标准。
func (g *opsGM) login(t *testing.T, name, pw, role string) opsUser {
	t.Helper()
	u := opsUser{name: name, role: role}
	must(t, g.p.QueryRow("SELECT id FROM gm_users WHERE username=? AND role=? AND disabled=0", name, role).Scan(&u.id))
	g.secrets = append(g.secrets, pw)
	r := g.call(t, opsUser{}, "auth/login", map[string]string{"username": name, "password": pw})
	r.expect(t, 200, 0)
	if r.cookie == "" {
		t.Fatal("未获得本轮 HttpOnly 会话")
	}
	// 只在签发时从本轮 Redis 捕获快照。版本 0 必须显式存在，后续转发不能补查最新版本。
	raw, err := g.redis.Get(g.prefix + ":gm:sess:" + r.cookie)
	var signed struct {
		UserID         int64
		Username, Role string
		SessionVersion *int64
	}
	if err != nil || json.Unmarshal([]byte(raw), &signed) != nil || strconv.FormatInt(signed.UserID, 10) != u.id ||
		signed.Username != name || signed.Role != role || signed.SessionVersion == nil || *signed.SessionVersion < 0 {
		t.Fatal("签发的会话身份或版本不符")
	}
	u.sessionVersion = signed.SessionVersion
	u.cookie = r.cookie
	g.secrets = append(g.secrets, u.cookie)
	return u
}

// call 只允许相对 GM 路径，客户端禁用代理与重定向；失败不打印 URL、原始响应或请求体。
func (g *opsGM) call(t *testing.T, u opsUser, path string, body any) opsHTTP {
	t.Helper()
	return g.execute(t, g.prepare(t, u, path, body))
}

// prepare 使用本轮节点的固定地址和凭据。把构造与收取响应分开，可在同一屏障前准备并发请求。
func (g *opsGM) prepare(t *testing.T, u opsUser, path string, body any) *http.Request {
	t.Helper()
	method := "GET"
	var buf bytes.Buffer
	if body != nil {
		method = "POST"
		must(t, json.NewEncoder(&buf).Encode(body))
	}
	req, err := http.NewRequest(method, "http://"+g.liveAddr(t, "gm-1")+"/gm/"+path, &buf)
	must(t, err)
	req.Header.Set("Content-Type", "application/json")
	if u.cookie != "" {
		req.AddCookie(&http.Cookie{Name: "gm_session", Value: u.cookie})
	}
	switch u.extra {
	case "":
	case "token":
		req.Header.Set("X-GM-Token", g.gmToken)
	case "bearer":
		req.Header.Set("Authorization", "Bearer "+g.gmToken)
	case "duplicateCookie":
		req.AddCookie(&http.Cookie{Name: "gm_session", Value: u.cookie})
	case "duplicateToken":
		req.Header.Add("X-GM-Token", g.gmToken)
		req.Header.Add("X-GM-Token", g.gmToken)
	case "bothTokens":
		req.Header.Set("X-GM-Token", g.gmToken)
		req.Header.Set("Authorization", "Bearer "+g.gmToken)
	default:
		t.Fatal("未知身份组合")
	}
	if body != nil && (strings.HasPrefix(path, "giftcode/") || strings.HasPrefix(path, "ops/switches/")) || strings.HasPrefix(path, "account/devices") || path == "player/rename" || path == "player/restore" || strings.HasPrefix(path, "account/password/") {
		req.Header.Set("X-GM-User-Id", u.id)
		req.Header.Set("X-GM-Route", g.route)
		req.Header.Set("X-GM-Target", g.target)
	}
	if body != nil && strings.HasPrefix(path, "mail/") && u.id != "" {
		req.Header.Set("X-GM-Mail-User-Id", u.id)
		req.Header.Set("X-GM-Mail-Route", g.route)
		req.Header.Set("X-GM-Mail-Target", g.target)
	}
	return req
}

// execute 统一执行已按隔离配置生成的请求。
func (g *opsGM) execute(t *testing.T, req *http.Request) opsHTTP {
	t.Helper()
	resp, e := g.client.Do(req)
	return g.decode(t, req, resp, e)
}

// decode 只在测试主协程读取响应和执行断言，防止并发用例因子协程 Fatal 丢失失败事件。
func (g *opsGM) decode(t *testing.T, req *http.Request, resp *http.Response, e error) opsHTTP {
	t.Helper()
	if e != nil {
		t.Fatal("隔离 GM HTTP 请求失败")
	}
	defer resp.Body.Close()
	r := opsHTTP{status: resp.StatusCode}
	r.raw, e = io.ReadAll(io.LimitReader(resp.Body, (1<<20)+1))
	if e != nil || len(r.raw) > 1<<20 {
		t.Fatalf("%s HTTP %d 回执无法完整读取", req.URL.Path, r.status)
	}
	for _, v := range append(g.secrets, faultText, "@tcp(", "gm_session=", "SQLSTATE", "WRONGTYPE") {
		if v != "" && bytes.Contains(r.raw, []byte(v)) {
			t.Fatal("GM 响应泄漏会话、连接信息或内部错误")
		}
	}
	var result struct{ Code *int }
	if json.Unmarshal(r.raw, &r.fields) != nil || json.Unmarshal(r.raw, &result) != nil || result.Code == nil {
		t.Fatalf("%s HTTP %d 缺少有效顶层业务码", req.URL.Path, r.status)
	}
	r.code = *result.Code
	if req.URL.Path == "/gm/ops/context" && resp.Header.Get("Cache-Control") != "no-store" {
		t.Fatal("操作上下文缺少 no-store")
	}
	if req.URL.Path == "/gm/auth/login" {
		for _, c := range resp.Cookies() {
			if c.Name == "gm_session" && c.HttpOnly && c.MaxAge >= 0 {
				if r.cookie != "" {
					t.Fatal("GM 重复签发 Cookie")
				}
				r.cookie = c.Value
			}
		}
	} else if len(resp.Header.Values("Set-Cookie")) != 0 {
		t.Fatal("查询或拒绝响应改写了 Cookie")
	}
	return r
}

// expect 同时确认 HTTP 与业务码，禁止把缺少路由、连接失败或错误页视为权限拒绝。
func (r opsHTTP) expect(t *testing.T, httpCode, code int) {
	t.Helper()
	if r.status != httpCode || r.code != code {
		t.Fatalf("预期 HTTP %d/%d，实际 %d/%d", httpCode, code, r.status, r.code)
	}
}

// me 同时确认十进制用户编号、角色以及运行时权限。
func (g *opsGM) me(t *testing.T, u opsUser, read, ip bool) {
	t.Helper()
	r := g.call(t, u, "auth/me", nil)
	r.expect(t, 200, 0)
	var m struct {
		UserID, Username, Role string
		Permissions            []string
	}
	if json.Unmarshal(r.raw, &m) != nil || m.UserID != u.id || m.Username != u.name || m.Role != u.role ||
		slices.Contains(m.Permissions, readDevices) != read || slices.Contains(m.Permissions, readIP) != ip {
		t.Fatal("会话身份或实时设备权限不符")
	}
}

// account 使用真正转发到 game 的旧只读接口校准观察连接，核对大整数没有丢失精度。
func (g *opsGM) account(t *testing.T) {
	t.Helper()
	r := g.call(t, g.manager, fmt.Sprintf("account?uid=%d", g.uid), nil)
	r.expect(t, 200, 0)
	var uid string
	if json.Unmarshal(r.fields["uid"], &uid) != nil || uid != strconv.FormatInt(g.uid, 10) {
		t.Fatal("账号查询未返回目标账号")
	}
}
