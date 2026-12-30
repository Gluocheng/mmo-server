package main

import (
	"maps"
	"os"
	"os/exec"
	"strings"
	"testing"
)

// startActivityNode 只有 game 和 GM 需要登记活动键。沿用迁移夹具的凭证、节点表、
// 发布绑定及目标校验，在自己的临时 profile 中增加 gm.ops，不替换 dbmigrate 的任何源文件。
func (h *opsLab) startActivityNode(t *testing.T, id string) *process {
	t.Helper()
	if (id != "10001" && id != "gm-1") || h.switchKey == "" {
		t.Fatal("未登记本轮活动键或节点")
	}
	x := h.cluster
	role := "game"
	if id == "gm-1" {
		role = "gm"
	}
	node := map[string][]map[string]any{}
	for _, n := range []string{"master-1", "login-1", "login-2", "10001", "gate-1", "gate-2", "gm-1"} {
		k, _, _ := strings.Cut(n, "-")
		if n == "10001" {
			k = "game"
		}
		node[k] = append(node[k], map[string]any{"node_id": n, "enabled": true, "address": x.addr[n], "__settings__": map[string]any{}})
	}
	cfg := map[string]any{"env": x.env, "print_level": "info", "debug": false, "node": node,
		"cluster":    map[string]any{"discovery": map[string]any{"mode": "nats"}, "nats": map[string]any{"address": "nats://" + x.services.addr, "user": x.user, "password": x.pass, "master_node_id": "master-1", "prefix": x.prefix, "pool_size": 1, "request_timeout": 3}},
		"mysql":      map[string]any{"schema_mode": "versioned", "dsn": x.p.dsn(x.pu[id].User, x.pu[id].Pass, x.p.name), "config_dsn": x.c.dsn(x.cu.User, x.cu.Pass, x.c.name), "max_open_conns": 8, "game_max_open_conns": 4},
		"redis":      map[string]any{"address": x.redis.Addr(), "password": x.redisPass, "key_prefix": x.prefix},
		"auth":       map[string]any{"session_policy": "kick_old", "max_devices_per_uid": 2, "session_workers": 1},
		"gameconfig": map[string]any{"allow_reload": true}, "mail": map[string]any{"cleanup_minutes": 720},
		"gm": map[string]any{"ops": map[string]any{"switch_keys": []string{h.switchKey}}},
	}
	dir := x.owner.TempDir()
	x.checkTargets(t, saveJSON(t, dir, "profile.json", cfg), role)
	release := maps.Clone(x.release)
	for k, d := range map[string]*database{"player": x.p, "config": x.c} {
		binding := maps.Clone(release[k].(map[string]any))
		binding["database"] = d.name
		release[k] = binding
	}
	args := []string{"-path=profile.json", "-release-file=" + saveJSON(t, dir, "release.json", release)}
	env := append(cleanEnv(os.Environ()), "MMO_DEPLOY_ENV="+x.env)
	if role == "gm" {
		if !strings.HasPrefix(x.addr[id], "127.0.0.1:") {
			t.Fatal("GM 未使用本轮回环地址")
		}
		args = append(args, "-http="+x.addr[id], "-nats=nats://"+x.user+":"+x.pass+"@"+x.services.addr, "-prefix="+x.prefix)
		env = append(env, "GM_HTTP_TOKEN="+x.gmToken, "GM_BOOTSTRAP_USER="+x.gmUser, "GM_BOOTSTRAP_PASSWORD="+x.gmPass)
	} else {
		args = append(args, "-node="+id)
	}
	cmd := exec.Command(x.executable(role), args...)
	cmd.Dir, cmd.Env = dir, env
	p := &process{id: id, cmd: cmd, done: make(chan struct{})}
	cmd.Stdout, cmd.Stderr = p, p
	must(t, cmd.Start())
	go func() { _ = cmd.Wait(); close(p.done) }()
	x.owner.Cleanup(func() { p.stop(x.owner) })
	return p
}
