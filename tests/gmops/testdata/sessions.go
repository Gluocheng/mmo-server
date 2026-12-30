package main

import (
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2/server"
	cproto "github.com/cherry-game/cherry/net/proto"
	p "github.com/example/mmo-server/internal/protocol"
	"google.golang.org/protobuf/proto"
)

type opsFault struct {
	prefix string
	hits   atomic.Int32
}

// installFaults 只替换本轮 miniredis 的钩子，保留 dbmigrate 使用的 SREM 退出证据。
// 按键选中会话或设备集合，避免把鉴权失败当作读取设备失败。
func (g *opsGM) installFaults() {
	g.redis.Server().SetPreHook(func(peer *server.Peer, cmd string, args ...string) bool {
		if f := g.fault.Load(); f != nil {
			for _, arg := range args {
				if strings.HasPrefix(arg, f.prefix) {
					f.hits.Add(1)
					peer.WriteError("ERR " + faultText)
					return true
				}
			}
		}
		if strings.EqualFold(cmd, "srem") && len(args) == 2 {
			g.removed.Store(args[0]+"/"+args[1], true)
		}
		return false
	})
}

// failRedis 每次故障必须命中指定键，未访问存储就返回 503 也不能通过。
func (g *opsGM) failRedis(t *testing.T, prefix string, fn func()) {
	t.Helper()
	f := &opsFault{prefix: g.prefix + ":" + prefix}
	g.fault.Store(f)
	defer g.fault.Store(nil)
	fn()
	if f.hits.Load() == 0 {
		t.Fatal("没有命中被测 Redis 键")
	}
}

// opsSnapshot 使用独立观察连接，逐行比较拒绝前后的审计、预览和回执。
func (g *opsGM) opsSnapshot(t *testing.T) snapshot {
	t.Helper()
	out := snapshot{}
	for _, table := range []string{"gm_ops_logs", "gm_ops_previews", "gm_ops_receipts"} {
		out[table] = strings.Join(rowsOf(t, g.p.DB, "SELECT * FROM "+table), "\n")
	}
	return out
}

// noForward 使用同一真实 GM 连接发出一次成功查询作为屏障。解码校验源、目标和 UID，
// 确认订阅有效，拒绝期间没有多余的 GM 到游戏服或登录服请求。
func (g *opsGM) noForward(t *testing.T, fn func()) {
	t.Helper()
	before := g.opsSnapshot(t)
	g.observeGM(t, fn)
	compare(t, before, g.opsSnapshot(t))
}

// observeGM 用于拒绝时允许记录具名审计的路由，业务行集及预期审计由调用方独立断言。
func (g *opsGM) observeGM(t *testing.T, fn func()) {
	t.Helper()
	sub, err := g.nc.SubscribeSync("cherry-" + g.prefix + ".remote.>")
	must(t, err)
	defer sub.Unsubscribe()
	must(t, g.nc.FlushTimeout(2*time.Second))
	fn()
	g.account(t)
	must(t, g.nc.FlushTimeout(2*time.Second))
	n, _, err := sub.Pending()
	must(t, err)
	seen := 0
	for range n {
		msg, err := sub.NextMsg(2 * time.Second)
		must(t, err)
		var packet cproto.ClusterPacket
		if proto.Unmarshal(msg.Data, &packet) != nil {
			t.Fatal("无法解析本轮远程调用")
		}
		if !strings.HasPrefix(packet.SourcePath, "gm-1.") {
			continue
		}
		seen++
		var q p.GmAccountQueryRequest
		if msg.Subject != g.route || packet.SourcePath != "gm-1.gm.account" || packet.TargetPath != "10001.gm.account" ||
			packet.FuncName != "query" || proto.Unmarshal(packet.ArgBytes, &q) != nil || q.Uid != g.uid {
			t.Fatal("拒绝请求被转发")
		}
	}
	if seen != 1 {
		t.Fatalf("预期仅一次 GM 查询屏障，实际 %d 次", seen)
	}
}

// rejected 同时覆盖新路由、旧转发入口、管理员身份与审计。拒绝必须没有敏感载荷。
func (g *opsGM) rejected(t *testing.T, u opsUser, status, code int) {
	t.Helper()
	for _, path := range []string{"auth/me", "ops/logs", fmt.Sprintf("account?uid=%d", g.uid), devicePath(g.uid)} {
		r := g.call(t, u, path, nil)
		r.expect(t, status, code)
		for k := range r.fields {
			if k != "code" && k != "message" {
				t.Fatalf("拒绝时携带业务字段 %s", k)
			}
		}
	}
}

// sessionCases 从有效会话出发，在库内只变更一个条件；旧 Cookie 仍存在，不能拿自然过期冒充实时拒绝。
func (g *opsGM) sessionCases(t *testing.T) {
	g.me(t, g.manager, true, true)
	g.me(t, g.operator, true, false)
	g.account(t)
	path := devicePath(g.uid)
	// 同一路径授权查询必须成功，未注册路由不能算作鉴权通过。
	g.call(t, g.operator, path, nil).expect(t, 200, 0)
	t.Run("credentials", func(t *testing.T) {
		g.noForward(t, func() {
			anonymous := g.operator
			anonymous.cookie = ""
			g.rejected(t, anonymous, 401, 40029)
			for _, mix := range []string{"token", "bearer", "duplicateCookie"} {
				u := g.operator
				u.extra = mix
				g.rejected(t, u, 403, 40032)
			}
			for _, mix := range []string{"bothTokens", "duplicateToken"} {
				u := anonymous
				u.extra = mix
				g.rejected(t, u, 403, 40032)
			}
			for _, extra := range []string{"token", "bearer"} {
				u := anonymous
				u.extra = extra
				g.call(t, u, "auth/me", nil).expect(t, 200, 0)
				r := g.call(t, u, path, nil)
				r.expect(t, 403, 40032)
				if r.fields["list"] != nil || r.fields["total"] != nil {
					t.Fatal("共享令牌收到了设备数据")
				}
			}
		})
	})
	for _, tc := range []struct{ name, sql string }{
		{"disabled", "UPDATE gm_users SET disabled=1 WHERE id=?"},
		{"renamed", "UPDATE gm_users SET username=UPPER(username) WHERE id=?"},
		{"role", "UPDATE gm_users SET role='admin' WHERE id=?"},
		{"deleted", "DELETE FROM gm_users WHERE id=?"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			u := g.seed(t, "operator")
			g.me(t, u, true, false)
			// 角色变化仅用于旧会话反例，避免为后续最后管理员并发演练遗留额外管理员。
			if tc.name == "role" {
				defer execSQL(t, g.p.DB, "UPDATE gm_users SET role='operator' WHERE id=?", u.id)
			}
			result, err := g.p.Exec(tc.sql, u.id)
			must(t, err)
			changed, err := result.RowsAffected()
			must(t, err)
			if changed != 1 || g.redis.TTL(g.prefix+":gm:sess:"+u.cookie) <= 0 {
				t.Fatal("没有构造有效的旧会话")
			}
			g.noForward(t, func() {
				g.rejected(t, u, 401, 40029)
				g.call(t, u, "mail/context", nil).expect(t, 403, 40032)
			})
		})
	}
	t.Run("expired", func(t *testing.T) {
		u := g.seed(t, "operator")
		g.me(t, u, true, false)
		key := g.prefix + ":gm:sess:" + u.cookie
		if g.redis.TTL(key) <= 0 {
			t.Fatal("临时会话不存在或未设置 TTL")
		}
		g.redis.SetTTL(key, time.Second)
		g.redis.FastForward(2 * time.Second)
		if g.redis.Exists(key) {
			t.Fatal("会话未真正过期")
		}
		g.noForward(t, func() {
			g.rejected(t, u, 401, 40029)
			g.call(t, u, "mail/context", nil).expect(t, 401, 40029)
			u.extra = "token"
			g.rejected(t, u, 403, 40032)
		})
	})
	// 临时移开一张本轮私有玩家库的表，只让指定鉴权读取失败。先恢复再用
	// 同一 Cookie 校准 NATS，避免故障期间无法成功查询使观察连接失去判别力。
	for _, table := range []string{"gm_users", "gm_roles", "gm_role_permissions"} {
		t.Run(table, func(t *testing.T) {
			u := g.operator
			g.me(t, u, true, false)
			g.noForward(t, func() {
				hidden := "fault" + token(5)
				execSQL(t, g.p.DB, "RENAME TABLE "+table+" TO "+hidden)
				defer execSQL(t, g.p.DB, "RENAME TABLE "+hidden+" TO "+table)
				g.rejected(t, u, 503, 40090)
				g.call(t, u, "mail/context", nil).expect(t, 503, 40090)
			})
			g.me(t, u, true, false)
			g.call(t, u, path, nil).expect(t, 200, 0)
		})
	}
	t.Run("outage", func(t *testing.T) {
		u := g.operator
		g.noForward(t, func() {
			for _, route := range []string{"auth/me", path} {
				for _, extra := range []string{"", "token", "bearer"} {
					u.extra = extra
					g.failRedis(t, "gm:sess:"+u.cookie, func() {
						r := g.call(t, u, route, nil)
						r.expect(t, 503, 40090)
						if r.fields["list"] != nil || r.fields["permissions"] != nil {
							t.Fatal("会话故障时下发了数据")
						}
					})
				}
			}
		})
		g.me(t, g.operator, true, false)
		g.call(t, g.operator, path, nil).expect(t, 200, 0)
	})
}
