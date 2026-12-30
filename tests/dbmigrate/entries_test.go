package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	cprofile "github.com/cherry-game/cherry/profile"
	"github.com/example/mmo-server/internal/dbmigrate"
	"github.com/example/mmo-server/internal/persistence"
)

// entryInput 只经本轮子进程的标准输入传递，不接收可选地址或磁盘 profile。
type entryInput struct {
	ID, Nonce, UUID, Password, Player, Config, Kind string
	P, C                                            credential
	Release                                         map[string]any
}

// TestRuntimeEntry 每个延迟路径均在独立进程使用未经 Init 预热的真实持久层。
func TestRuntimeEntry(t *testing.T) {
	if *mode != "entry" || develop == nil {
		t.Skip("仅供隔离父进程调用")
	}
	var in entryInput
	must(t, json.NewDecoder(os.Stdin).Decode(&in))
	s := &sandbox{id: in.ID, nonce: in.Nonce, password: in.Password, uuid: in.UUID}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if !s.owned(ctx) || !strings.HasPrefix(in.Player, "dbm"+s.nonce+"player") || !strings.HasPrefix(in.Config, "dbm"+s.nonce+"config") {
		t.Fatal("子进程拒绝非本轮目标")
	}
	raw, err := s.inspect(ctx, `{"Tmpfs":{{json .HostConfig.Tmpfs}},"Mounts":{{json .Mounts}},"Ports":{{json .NetworkSettings.Ports}}}`)
	must(t, err)
	s.addr, err = endpoint(raw)
	must(t, err)
	owner := s.connect(t, "root", in.Password, "")
	must(t, owner.Close())
	cache := miniredis.NewMiniRedis()
	secret := token(16)
	cache.RequireAuth(secret)
	must(t, cache.StartAddr("127.0.0.1:0"))
	defer cache.Close()
	dir := t.TempDir()
	env, mode := "isolated-"+s.nonce, "versioned"
	path := saveJSON(t, dir, "release.json", in.Release)
	if in.Kind == "auto" || in.Kind == "managed" || in.Kind == "managedConfig" {
		env = "mmo-dev"
		mode = "auto"
		path = ""
	}
	profile := map[string]any{"env": env, "node": map[string]any{"gm": []any{map[string]any{"node_id": "gm-1", "enabled": true}}},
		"redis": map[string]any{"address": cache.Addr(), "password": secret, "key_prefix": s.nonce},
		"mysql": map[string]any{"schema_mode": mode, "dsn": s.dsn(in.P.User, in.P.Pass, in.Player), "config_dsn": s.dsn(in.C.User, in.C.Pass, in.Config)}}
	_, err = cprofile.Init(filepath.ToSlash(saveJSON(t, dir, "profile.json", profile)), "gm-1")
	must(t, err)
	must(t, persistence.ConfigureSchema(path))
	switch in.Kind {
	case "limit":
		_, err = persistence.IsLoginBlocked("127.0.0.1", "fixture")
	case "disconnect":
		err = persistence.RemoveDeviceSession(77, "test")
	case "catalog":
		_, err = persistence.ListCfgBagTypes()
	case "managed", "managedConfig":
		open := persistence.DB
		if in.Kind == "managedConfig" {
			open = persistence.ConfigDB
		}
		g, e := open()
		if g != nil || dbmigrate.Diagnose(e).Category != "managed_database" {
			t.Fatal("开发入口获得受管库句柄或未准确拒绝")
		}
		fmt.Println("ENTRY_OK", in.Kind)
		return
	case "auto":
		must(t, persistence.Init())
		_, err = persistence.ConfigDB()
		must(t, err)
		fmt.Println("ENTRY_OK auto")
		return
	default:
		t.Fatal("未识别的入口")
	}
	if dbmigrate.Diagnose(err).Category != "schema_version" {
		t.Fatalf("错版原因不匹配 %s", dbmigrate.Diagnose(err).Category)
	}
	if in.Kind == "catalog" {
		g, e := persistence.ConfigDB()
		if g != nil || e == nil {
			t.Fatal("目录错版后获得句柄")
		}
	} else {
		g, e := persistence.DB()
		if g != nil || e == nil {
			t.Fatal("业务库错版后获得句柄")
		}
	}
	fmt.Println("ENTRY_OK", in.Kind)
}

// entryTests 本轮容器只允许动态回环地址，子进程重新核实归属和实例 UUID。
func (l *runtimeLab) entryTests(t *testing.T) {
	for _, kind := range []string{"limit", "disconnect", "catalog", "managed", "managedConfig", "auto"} {
		prefix := "DB-06A/"
		if kind == "managed" || kind == "auto" || kind == "managedConfig" {
			prefix = "DB-10/"
		}
		t.Run(prefix+kind, func(t *testing.T) {
			var p, c *database
			if kind == "auto" {
				p = l.newDB(t, "player")
				c = l.newDB(t, "config")
			} else {
				p = l.migrated(t, "player", false)
				c = l.migrated(t, "config", false)
			}
			r := newRun(t, p, l.migrate, false)
			r.release["config"].(map[string]any)["database"] = c.name
			in := entryInput{l.id, l.nonce, l.uuid, l.password, p.name, c.name, kind, credential{p.user, p.pass}, credential{c.user, c.pass}, r.release}
			env := r.env
			focus := p
			if kind == "auto" || kind == "managed" || kind == "managedConfig" {
				env = "mmo-dev"
				if kind == "managedConfig" {
					focus = c
				}
			} else {
				in.P = p.restricted(t, false)
				in.C = c.restricted(t, false)
				if kind == "catalog" {
					focus = c
				}
				execSQL(t, focus.DB, "UPDATE schema_migrations SET version=version+1")
			}
			before := snapshotOf(t, focus, false, false)
			exe, e := os.Executable()
			must(t, e)
			cmd := limitedCommand(t, t.TempDir(), env, filepath.Clean(exe), "-test.run=^TestRuntimeEntry$", "-test.v", "-dbmigrate=entry")
			raw, e := json.Marshal(in)
			must(t, e)
			cmd.Stdin = bytes.NewReader(raw)
			start := focus.mark(t)
			out, e := cmd.CombinedOutput()
			if e != nil || !bytes.Contains(out, []byte("ENTRY_OK "+kind)) || !bytes.Contains(out, []byte("--- PASS: TestRuntimeEntry")) {
				// 不回显含配置的子进程原始输出，只保留失败位置、已知错误和调用栈文件名。
				why := regexp.MustCompile(`[a-zA-Z_]+\.go:[0-9]+|[\p{Han}]+|access_denied|connection_error|schema_version|panic|flag provided but not defined`).FindAll(out, 14)
				t.Fatalf("独立入口 %s 失败 %v，诊断 %s", kind, e, why)
			}
			if kind == "auto" {
				if len(tableNames(t, p.DB)) != 28 || len(tableNames(t, c.DB)) != 14 {
					t.Fatal("开发模式表数不符")
				}
				count(t, p.DB, "SELECT next_value FROM id_sequences WHERE name='player_id'", 100001)
				return
			}
			compare(t, before, snapshotOf(t, focus, false, false))
			user := in.P.User
			if focus == c {
				user = in.C.User
			}
			reads, blocked := focus.audit(t, user, start)
			if reads == 0 || blocked != 0 {
				t.Fatalf("延迟入口读取 %d，未核准 %d", reads, blocked)
			}
		})
	}
	t.Run("DB-06C/reconnect", l.reconnect)
	t.Run("DB-06C/configAutocommit", l.configPool)
}
