package main

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"
)

// opsLab 持有本轮独占的进程句柄和连接；角色与预设目标不从被测接口反推。
type opsLab struct {
	*cluster
	processes     map[string]*process
	client        *http.Client
	route, target string
	switchKey     string
	secrets       []string
}

var opsGates = map[string]string{"kick_old": "gate-1", "device_limit": "gate-2"}

// opsRuntime 在开启任何容器前检查构建。仅创建本轮的 MySQL、独立网络和临时文件。
func opsRuntime(t *testing.T, nodes, gm bool) *runtimeLab {
	t.Helper()
	l := &runtimeLab{dir: t.TempDir()}
	targets := []string{"./cmd/db-migrate"}
	if nodes {
		targets = append(targets, "./gameconfig/cmd/import", "./cmd/master", "./cmd/login", "./cmd/game", "./cmd/gateway")
	}
	if gm {
		targets = append(targets, "./cmd/gm")
	}
	l.buildPrograms(t, targets...)
	l.migrate, l.importer = l.executable("db-migrate"), l.executable("import")
	l.sandbox = start(t)
	l.enableAudit(t)
	return l
}

// opsCluster 复用正式版本迁移与导入、受限凭证、profile 目标自校验及按句柄清理。
// 由父测试持有全部资源，子项结束不能导致下一项复用失效的容器或地址。
func opsCluster(t *testing.T, l *runtimeLab, gm bool) *opsLab {
	t.Helper()
	return newOpsCluster(t, l, gm, "")
}

// newOpsCluster 开关专项在启动前登记一个随机键，普通夹具继续使用默认空白名单。
func newOpsCluster(t *testing.T, l *runtimeLab, gm bool, switchKey string) *opsLab {
	t.Helper()
	p, c := l.migrated(t, "player", false), l.migrated(t, "config", false)
	if !t.Run("storage", func(t *testing.T) {
		checkMetadata(t, p, 2, "up")
		checkMetadata(t, c, 1, "up")
		checkGMSeeds(t, p)
		count(t, p.DB, "SELECT COUNT(*) FROM gm_role_permissions WHERE role_code='operator' AND perm='account.devices.read'", 1)
		count(t, p.DB, "SELECT COUNT(*) FROM gm_role_permissions WHERE perm='account.devices.ip'", 0)
	}) {
		t.Fatal("隔离基线不一致，停止启动节点")
	}
	j := l.newImport(t, c, c.restricted(t, true), nil, false)
	j.checkImport(t, 0, "", "", false)
	x := &cluster{owner: t, runtimeLab: l, services: newServices(t), p: p, c: c, pu: map[string]credential{}, cu: c.restricted(t, false),
		env: j.env, release: j.release, password: token(12), gmToken: token(20), gmUser: "ops" + token(5), gmPass: token(16), addr: map[string]string{}}
	for _, id := range []string{"gate-1", "gate-2", "gm-1"} {
		addr := freeAddress(t)
		for _, other := range x.addr {
			if addr == other {
				t.Fatal("本轮回环地址冲突")
			}
		}
		x.addr[id] = addr
	}
	x.pu["login-1"] = p.restrictedFor(t, "login")
	for _, id := range opsGates {
		x.pu[id] = p.restrictedFor(t, "gateway")
	}
	for _, id := range []string{"10001", "gm-1"} {
		user, pw := p.account(t, "SELECT,INSERT,UPDATE,DELETE", "*")
		x.pu[id] = credential{user, pw}
	}
	binding, err := json.Marshal([3]string{x.env, p.uuid, p.name})
	must(t, err)
	h := &opsLab{cluster: x, switchKey: switchKey, processes: map[string]*process{}, route: "cherry-" + x.prefix + ".remote.game.10001", target: sumBytes(binding),
		client: &http.Client{Timeout: 12 * time.Second, Transport: &http.Transport{Proxy: nil},
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
		secrets: []string{x.gmToken, x.gmPass, x.password, x.redisPass, x.pass, p.name, c.name, p.uuid, p.pass, c.pass, x.cu.Pass, l.password}}
	for _, cred := range x.pu {
		h.secrets = append(h.secrets, cred.Pass)
	}
	t.Cleanup(h.client.CloseIdleConnections)
	if !t.Run("nodes", func(t *testing.T) {
		for _, id := range []string{"master-1", "login-1", "10001", "gate-1", "gate-2"} {
			h.boot(t, id)
		}
	}) {
		t.Fatal("隔离节点未就绪")
	}
	if gm {
		h.bootGM(t)
	}
	return h
}

// bootGM 单独核验 GM 归属，允许会话专项先独立验证与 GM 无关的网关绑定。
func (h *opsLab) bootGM(t *testing.T) {
	t.Helper()
	if !t.Run("gm", func(t *testing.T) {
		h.boot(t, "gm-1")
		h.gmCall(t, "health")
		count(t, h.p.DB, "SELECT COUNT(*) FROM gm_users WHERE role='admin' AND disabled=0", 1)
	}) {
		t.Fatal("未核实本轮 GM，不提交任何凭据")
	}
}

// boot 要求本轮进程注册成功，网关日志还须包含预设监听地址。
func (h *opsLab) boot(t *testing.T, id string) {
	t.Helper()
	var p *process
	if h.switchKey != "" && (id == "10001" || id == "gm-1") {
		p = h.startActivityNode(t, id)
	} else {
		p = h.startNode(t, id, "")
	}
	h.ready(t, p)
	h.processes[id] = p
}

// liveAddr 只允许已经启动且尚未退出的本轮进程，禁止回退到任意调用方地址。
func (h *opsLab) liveAddr(t *testing.T, id string) string {
	t.Helper()
	p := h.processes[id]
	if p == nil || !strings.HasPrefix(h.addr[id], "127.0.0.1:") || h.nc.ConnectedServerName() != h.prefix {
		t.Fatal("进程身份不符")
	}
	select {
	case <-p.done:
		t.Fatal("本轮进程已退出", id)
	default:
	}
	return h.addr[id]
}

// TestOpsFixtures 验证正式迁移、配置导入、签发和两种网关策略，不依赖未合并的 GM 路由。
// 此处只检查旧令牌与限设备集合，不把成功登录当作 OPS-09 的新设备记录验收。
func TestOpsFixtures(t *testing.T) {
	h := opsCluster(t, opsRuntime(t, true, false), false)
	for _, policy := range []string{"kick_old", "device_limit"} {
		t.Run(policy, func(t *testing.T) { h.wsLifecycle(t, policy, nil) })
	}
}
