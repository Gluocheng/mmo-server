package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	cproto "github.com/cherry-game/cherry/net/proto"
	"github.com/go-sql-driver/mysql"
	"golang.org/x/crypto/bcrypt"
	"google.golang.org/protobuf/proto"
)

// cluster 只由已核验的临时服务、随机种子和本轮构建的可执行文件组成。
type cluster struct {
	owner *testing.T
	*runtimeLab
	*services
	p, c                                   *database
	pu                                     map[string]credential
	cu                                     credential
	release                                map[string]any
	env, gmToken, gmUser, gmPass, password string
	addr                                   map[string]string
}

type process struct {
	id   string
	cmd  *exec.Cmd
	done chan struct{}
	mu   sync.Mutex
	log  bytes.Buffer
}

// Write 收集启动证据但不输出节点日志，其中可能含连接参数。
func (p *process) Write(data []byte) (int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.log.Write(data)
}

// output 读取实时日志快照，避免与命令管道竞争。
func (p *process) output() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.log.String()
}

// reason 只允许回报固定诊断片段与失败位置，不转发配置、地址、口令或请求参数。
func (p *process) reason() string {
	known := regexp.MustCompile(`[\p{Han}]+|[a-z_]+\.go:[0-9]+|panic|Error [0-9]+|denied|sql: Scan error|failed|incorrect|fatal|connect refused|connection refused|timeout|not found|unsupported|invalid|listen|address already in use|register|running|ERROR|WARN|Discover|Nats|connected|failed|error`)
	parts := known.FindAllString(p.output(), -1)
	if len(parts) > 20 {
		parts = parts[len(parts)-20:]
	}
	return strings.Join(parts, " ")
}

// stop 只使用本次成功启动后保留的进程句柄，不按 PID、端口或名称终止进程。
func (p *process) stop(t *testing.T) {
	t.Helper()
	select {
	case <-p.done:
		return
	default:
	}
	if err := p.cmd.Process.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
		t.Errorf("无法停止本轮 %s", p.id)
	}
	select {
	case <-p.done:
	case <-time.After(8 * time.Second):
		t.Errorf("本轮 %s 未退出", p.id)
	}
}

// freeAddress 只为子进程选择由系统分配的本机回环端口。
func freeAddress(t *testing.T) string {
	t.Helper()
	ln, e := net.Listen("tcp4", "127.0.0.1:0")
	must(t, e)
	addr := ln.Addr().String()
	must(t, ln.Close())
	return addr
}

// checkTargets 对落盘的 profile 做二次解析，避免新增节点参数回落到默认地址。
func (x *cluster) checkTargets(t *testing.T, path, role string) {
	t.Helper()
	var p struct {
		Redis   struct{ Address, Password string }
		Cluster struct {
			NATS struct{ Address, User, Password string }
		}
		MySQL struct {
			DSN    string
			Config string `json:"config_dsn"`
		}
	}
	raw, e := os.ReadFile(path)
	must(t, e)
	must(t, json.Unmarshal(raw, &p))
	n := p.Cluster.NATS
	u, e := url.Parse(n.Address)
	if e != nil || u.Scheme != "nats" || u.Host != x.services.addr || u.Hostname() != "127.0.0.1" || u.Port() == "" || n.User != x.user || n.Password != x.pass || x.nc.ConnectedServerName() != x.prefix {
		t.Fatal("NATS 实际目标不符")
	}
	if role == "master" {
		return
	}
	if p.Redis.Address != x.redis.Addr() || !strings.HasPrefix(p.Redis.Address, "127.0.0.1:") || p.Redis.Password != x.redisPass {
		t.Fatal("Redis 实际目标不符")
	}
	for d, dsn := range map[*database]string{x.p: p.MySQL.DSN, x.c: p.MySQL.Config} {
		if d == x.c && role != "gm" && role != "game" {
			if dsn != "" {
				t.Fatal("意外配置库凭证")
			}
			continue
		}
		c, e := mysql.ParseDSN(dsn)
		if e != nil || c.Net != "tcp" || c.Addr != d.sandbox.addr || c.DBName != d.name || !strings.HasPrefix(c.Addr, "127.0.0.1:") {
			t.Fatal("MySQL 实际目标不符")
		}
	}
}

// startNode 只使用本轮生成的独立文件和凭证。每个网关的策略分别来自自己的 profile。
func (x *cluster) startNode(t *testing.T, id, variant string) *process {
	t.Helper()
	role, _, _ := strings.Cut(id, "-")
	if role == "gate" {
		role = "gateway"
	}
	if id == "10001" {
		role = "game"
	}
	node := map[string][]map[string]any{}
	for _, n := range []string{"master-1", "login-1", "login-2", "10001", "gate-1", "gate-2", "gm-1"} {
		k, _, _ := strings.Cut(n, "-")
		if n == "10001" {
			k = "game"
		}
		node[k] = append(node[k], map[string]any{"node_id": n, "enabled": true, "address": x.addr[n], "__settings__": map[string]any{}})
	}
	deploy, mode, policy := x.env, "versioned", "kick_old"
	switch variant {
	case "environment":
		deploy = "wrong-" + token(4)
	case "production":
		mode = "auto"
	}
	if id == "gate-2" {
		policy = "device_limit"
	}
	cfg := map[string]any{"env": x.env, "print_level": "info", "debug": false, "node": node,
		"cluster":    map[string]any{"discovery": map[string]any{"mode": "nats"}, "nats": map[string]any{"address": "nats://" + x.services.addr, "user": x.user, "password": x.pass, "master_node_id": "master-1", "prefix": x.prefix, "pool_size": 1, "request_timeout": 3}},
		"mysql":      map[string]any{"schema_mode": mode, "dsn": x.p.dsn(x.pu[id].User, x.pu[id].Pass, x.p.name), "config_dsn": x.c.dsn(x.cu.User, x.cu.Pass, x.c.name), "max_open_conns": 8, "game_max_open_conns": 4},
		"redis":      map[string]any{"address": x.redis.Addr(), "password": x.redisPass, "key_prefix": x.prefix},
		"auth":       map[string]any{"session_policy": policy, "max_devices_per_uid": 2, "session_workers": 1},
		"gameconfig": map[string]any{"allow_reload": true},
		"mail":       map[string]any{"cleanup_minutes": 720},
	}
	// master 不用数据库，登录和网关不使用配置库，防止无意泄露多余凭证。
	if role == "master" {
		delete(cfg, "mysql")
		delete(cfg, "redis")
	} else if role == "login" || role == "gateway" {
		delete(cfg["mysql"].(map[string]any), "config_dsn")
	}
	dir := x.owner.TempDir()
	x.checkTargets(t, saveJSON(t, dir, "profile.json", cfg), role)
	// 让正式进程解析含假标记的错误输入，任何原样输出都应失败。
	const marker = "FAKE_LEAK_MARKER"
	if variant == "badProfile" {
		must(t, os.WriteFile(dir+"/profile.json", []byte(`{"mysql":{"dsn":"FAKE_LEAK_MARKER" bad}`), 0600))
	}
	args := []string{"-path=profile.json"}
	if role == "gm" {
		auth := x.user + ":" + x.pass
		if variant == "badNATS" {
			auth = "bad%GG" + marker
		}
		args = append(args, "-http="+x.addr[id], "-nats=nats://"+auth+"@"+x.services.addr, "-prefix="+x.prefix)
	} else {
		args = append(args, "-node="+id)
	}
	if role != "master" && variant != "production" {
		release := maps.Clone(x.release)
		for k, d := range map[string]*database{"player": x.p, "config": x.c} {
			binding := maps.Clone(release[k].(map[string]any))
			binding["database"] = d.name
			if k == "config" && variant == "configBinding" {
				binding["server_uuid"] = "11111111-2222-4333-8444-555555555555"
			}
			release[k] = binding
		}
		args = append(args, "-release-file="+saveJSON(t, dir, "release.json", release))
	}
	cmd := exec.Command(x.executable(role), args...)
	cmd.Dir = dir
	cmd.Env = append(cleanEnv(os.Environ()), "MMO_DEPLOY_ENV="+deploy)
	if role == "gm" {
		cmd.Env = append(cmd.Env, "GM_HTTP_TOKEN="+x.gmToken, "GM_BOOTSTRAP_USER="+x.gmUser, "GM_BOOTSTRAP_PASSWORD="+x.gmPass)
	}
	p := &process{id: id, cmd: cmd, done: make(chan struct{})}
	cmd.Stdout = p
	cmd.Stderr = p
	must(t, cmd.Start())
	go func() { _ = cmd.Wait(); close(p.done) }()
	x.owner.Cleanup(func() { p.stop(x.owner) })
	return p
}

// ready 必须等到实际注册；网关和 GM 还要核对监听地址。
func (x *cluster) ready(t *testing.T, p *process) {
	t.Helper()
	need := []string{"application is running."}
	if p.id == "gm-1" {
		need = []string{"gm: http starting", "gm: nats connected"}
	} else if p.id != "master-1" {
		need = append(need, "[sendRegister2Master] OK.")
	}
	if strings.HasPrefix(p.id, "gate-") {
		need = append(need, "Websocket connector listening at Address "+x.addr[p.id])
	}
	deadline := time.After(18 * time.Second)
	for {
		out := p.output()
		ready := true
		for _, key := range need {
			if !strings.Contains(out, key) {
				ready = false
			}
		}
		select {
		case <-p.done:
			t.Fatalf("%s 提前退出 %s", p.id, p.reason())
		case <-deadline:
			t.Fatalf("%s 启动超时 %s", p.id, p.reason())
		case <-time.After(20 * time.Millisecond):
			if ready {
				return
			}
		}
	}
}

// restart 订阅本轮 master 的真实移除通知，清退旧实例后发起整组并发启动。
func (x *cluster) restart(t *testing.T, group []*process) {
	t.Helper()
	sub, err := x.nc.SubscribeSync("cherry." + x.prefix + ".discovery.master-1.remove")
	must(t, err)
	defer sub.Unsubscribe()
	must(t, x.nc.FlushTimeout(2*time.Second))
	waiting := map[string]bool{}
	for _, p := range group {
		select {
		case <-p.done:
			t.Fatalf("%s 重启前已退出", p.id)
		default:
		}
		waiting[p.id] = true
		p.stop(t)
	}
	deadline := time.Now().Add(15 * time.Second)
	for len(waiting) > 0 {
		msg, err := sub.NextMsg(time.Until(deadline))
		if err != nil {
			t.Fatalf("master 未移除 %v", waiting)
		}
		var id cproto.NodeID
		must(t, proto.Unmarshal(msg.Data, &id))
		delete(waiting, id.Value)
	}
	for i, p := range group {
		group[i] = x.startNode(t, p.id, "")
	}
	for _, p := range group {
		x.ready(t, p)
	}
	t.Logf("已收到 master 移除通知并重新注册 %d 个节点", len(group))
}

// deniedNode 同时验证诊断、退出、未开放服务与两库全量快照及独立语句审计。
func (x *cluster) deniedNode(t *testing.T, kind, id, why string) {
	t.Helper()
	switch kind {
	case "denied":
		principal := "'" + x.pu[id].User + "'@'%'"
		execSQL(t, x.admin, "REVOKE SELECT ON "+x.p.name+".mmo_schema_history FROM "+principal)
		defer execSQL(t, x.admin, "GRANT SELECT ON "+x.p.name+".mmo_schema_history TO "+principal)
	case "catalogDenied":
		// 结构版本可读并不表示 GM 能读取目录，拒绝时仍须保留空管理员表。
		principal := "'" + x.cu.User + "'@'%'"
		execSQL(t, x.admin, "REVOKE SELECT ON "+x.c.name+".cfg_item FROM "+principal)
		defer execSQL(t, x.admin, "GRANT SELECT ON "+x.c.name+".cfg_item TO "+principal)
	case "ahead", "configVersion":
		d := x.p
		if kind == "configVersion" {
			d = x.c
		}
		execSQL(t, d.DB, "UPDATE schema_migrations SET version=version+1")
		defer execSQL(t, d.DB, "UPDATE schema_migrations SET version=?", latestVersion(d.role))
	case "missing":
		execSQL(t, x.p.DB, "DELETE FROM schema_migrations")
		defer execSQL(t, x.p.DB, "INSERT INTO schema_migrations VALUES(?,0)", latestVersion("player"))
	case "dirty", "history":
		// 直接使用本轮真实中断的 DB-08A 现场，不通过手工写版本行构造异常。
		y := *x
		x = &y
		var d *database
		if kind == "history" {
			d = crashBeforeGMHistory(t, x.sandbox, x.migrate)
		} else {
			d = crashAt(t, x.sandbox, x.migrate, false)
		}
		x.p = d
		x.pu = map[string]credential{id: d.restricted(t, false)}
	}
	a, b := snapshotOf(t, x.p, false, false), snapshotOf(t, x.c, false, false)
	start := x.p.mark(t)
	p := x.startNode(t, id, kind)
	select {
	case <-p.done:
	case <-time.After(12 * time.Second):
		t.Fatalf("%s 没有拒启 %s", kind, p.reason())
	}
	out := p.output()
	for _, s := range []string{"FAKE_LEAK_MARKER", x.redisPass, x.pass, x.gmToken, x.gmPass, x.pu[id].Pass, x.cu.Pass} {
		if strings.Contains(out, s) {
			t.Fatal("拒绝日志泄漏假标记或本轮凭据")
		}
	}
	if p.cmd.ProcessState.ExitCode() == 0 || !strings.Contains(out, why) || strings.Contains(out, "application is running.") || strings.Contains(out, "http listening") || strings.Contains(out, "gm: http starting") || strings.Contains(out, "connector listening") || strings.Contains(out, "sendRegister2Master") {
		t.Errorf("%s 退出或拒启诊断不符 %s", kind, p.reason())
	}
	compare(t, a, snapshotOf(t, x.p, false, false))
	compare(t, b, snapshotOf(t, x.c, false, false))
	pr, pw := x.p.audit(t, x.pu[id].User, start)
	cr, cw := x.c.audit(t, x.cu.User, start)
	offline := kind == "environment" || kind == "production" || kind == "badProfile"
	if pw+cw != 0 || offline && pr+cr != 0 || !offline && (pr == 0 || id == "gm-1" && cr == 0) {
		t.Fatalf("拒启时读写异常 player=%d/%d config=%d/%d", pr, pw, cr, cw)
	}
	if id == "gm-1" {
		count(t, x.p.DB, "SELECT COUNT(*) FROM gm_users", 0)
	}
	t.Logf("%s 拒启核对 %s，业务/配置实际读 %d/%d，双库零写", id, why, pr, cr)
}

// nodeTests 先执行独立拒启和权限检查，正常集群的所有进程由同一父测试负责回收。
func (l *runtimeLab) nodeTests(t *testing.T) {
	x := &cluster{owner: t, runtimeLab: l, services: newServices(t), p: l.migrated(t, "player", true), c: l.migrated(t, "config", false),
		gmToken: token(20), gmPass: token(12), gmUser: "test" + token(4), password: token(8), addr: map[string]string{}}
	for _, id := range []string{"gate-1", "gate-2", "gm-1"} {
		x.addr[id] = freeAddress(t)
	}
	x.pu = map[string]credential{}
	for id, role := range map[string]string{"login-1": "login", "login-2": "login", "gate-1": "gateway", "gate-2": "gateway", "10001": "game", "gm-1": "gm"} {
		x.pu[id] = x.p.restrictedFor(t, role)
	}
	x.cu = x.c.restricted(t, false)
	ic := x.c.restricted(t, true)
	t.Run("DB-06C/privileges", func(t *testing.T) {
		db := l.connect(t, ic.User, ic.Pass, x.c.name)
		defer db.Close()
		count(t, db, fmt.Sprintf("SELECT COUNT(*) FROM information_schema.tables WHERE table_schema='%s'", x.p.name), 0)
		var denied *mysql.MySQLError
		if _, err := db.Exec("SELECT uid FROM " + x.p.name + ".accounts LIMIT 0"); !errors.As(err, &denied) || denied.Number != 1142 {
			t.Fatal("配置导入账号访问业务表未收到预期拒绝 1142")
		}
	})
	hash, err := bcrypt.GenerateFromPassword([]byte(x.password), bcrypt.MinCost)
	must(t, err)
	execSQL(t, x.p.DB, "UPDATE accounts SET password=? WHERE uid=77", hash)
	j := l.newImport(t, x.c, ic, nil, false)
	j.checkImport(t, 0, "", "", false)
	x.release = j.release
	x.env = j.env
	for _, tc := range []struct{ key, id, why string }{
		{"DB-06B/configVersion", "gm-1", "结构版本不兼容"}, {"DB-06B/configBinding", "gm-1", "实例身份与发布单不符"},
		{"DB-06C/catalogDenied", "gm-1", "GM 配表目录读取失败"},
		{"DB-06C/badProfile", "login-1", "节点 profile 加载失败"},
		{"DB-06C/badNATS", "gm-1", "gm nats 地址无效"},
		{"DB-06C/denied", "login-1", "数据库拒绝授权"}, {"DB-06C/missing", "gate-1", "必须恰有一行"},
		{"DB-06C/ahead", "10001", "结构版本不兼容"}, {"DB-06C/environment", "login-1", "部署环境与 profile 不符"},
		{"DB-08B/dirty", "10001", "处于 dirty 状态"}, {"DB-08B/history", "gate-1", "缺失成功记录"},
		{"DB-10/production", "login-1", "仅开发环境可显式启用 auto"},
	} {
		t.Run(tc.key, func(t *testing.T) { _, kind, _ := strings.Cut(tc.key, "/"); x.deniedNode(t, kind, tc.id, tc.why) })
	}
	x.live(t)
}
