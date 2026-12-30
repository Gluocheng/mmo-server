package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/alicebob/miniredis/v2/server"
	"github.com/nats-io/nats.go"
)

const natsImage = "nats@sha256:b83efabe3e7def1e0a4a31ec6e078999bb17c80363f881df35edc70fcb6bb927"

type services struct {
	addr, user, pass, prefix, redisPass string
	nc                                  *nats.Conn
	redis                               *miniredis.Miniredis
	removed                             sync.Map
}

// natsEndpoint 只接受本轮唯一网络、无挂载且仅映射一个动态回环端口的容器。
func natsEndpoint(raw, network string) (string, error) {
	var info struct {
		Networks map[string]struct{ NetworkID string }
		Ports    map[string][]struct{ HostIP, HostPort string }
		Mounts   []any
	}
	if err := json.Unmarshal([]byte(raw), &info); err != nil {
		return "", err
	}
	if len(info.Networks) != 1 || len(network) != 64 {
		return "", fmt.Errorf("NATS 必须只连接本轮独立网络")
	}
	for _, link := range info.Networks {
		if link.NetworkID != network {
			return "", fmt.Errorf("NATS 网络 ID 不符")
		}
	}
	p := info.Ports["4222/tcp"]
	if len(p) != 1 || p[0].HostIP != "127.0.0.1" || info.Mounts == nil || len(info.Mounts) != 0 {
		return "", fmt.Errorf("NATS 端口或挂载与隔离要求不符")
	}
	for k, v := range info.Ports {
		if k != "4222/tcp" && len(v) > 0 {
			return "", fmt.Errorf("NATS 额外映射")
		}
	}
	port, err := strconv.Atoi(p[0].HostPort)
	if err != nil || port <= 1024 || port > 65535 || port == 4222 {
		return "", fmt.Errorf("禁止固定或非法 NATS 端口")
	}
	return net.JoinHostPort("127.0.0.1", p[0].HostPort), nil
}

// newServices 在本轮进程中建立带密码的 Redis 测试实例，另启动无卷、仅回环的独立 NATS。
func newServices(t *testing.T) *services {
	t.Helper()
	x := &services{user: "u" + token(6), pass: token(18), prefix: "test" + token(8), redisPass: token(20), redis: miniredis.NewMiniRedis()}
	x.redis.RequireAuth(x.redisPass)
	must(t, x.redis.StartAddr("127.0.0.1:0"))
	t.Cleanup(x.redis.Close)
	x.redis.Server().SetPreHook(func(_ *server.Peer, cmd string, args ...string) bool {
		if strings.EqualFold(cmd, "srem") && len(args) == 2 {
			x.removed.Store(args[0]+"/"+args[1], true)
		}
		return false
	})
	n := &sandbox{nonce: x.prefix}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	// 清理按后进先出执行，容器必须先于独立网络移除。
	network := privateNetwork(t, ctx, n.nonce)
	name := "dbm-nats-" + n.nonce
	t.Cleanup(func() {
		if x.nc != nil {
			x.nc.Close()
		}
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		// 启动超时可能已建容器却未收到 ID。只查本轮随机名称和标签，仍须核实完整 ID。
		if n.id == "" {
			found, err := docker(ctx, "container", "ls", "--all", "--quiet", "--no-trunc",
				"--filter", "label="+label+"="+n.nonce, "--filter", "name=^/"+name+"$").Output()
			if err != nil {
				t.Errorf("无法核实 NATS 启动失败后的容器状态")
				return
			}
			n.id = strings.TrimSpace(string(found))
			if n.id == "" {
				return
			}
		}
		if !n.owned(ctx) || docker(ctx, "rm", "--force", n.id).Run() != nil {
			t.Errorf("NATS 归属或清理失败 %.12s", n.id)
			return
		}
		t.Logf("已清理本轮 NATS %.12s，关闭进程内 Redis", n.id)
	})
	c := docker(ctx, "run", "--rm", "--detach", "--pull=never", "--network", network, "--label", label+"="+n.nonce,
		"--name", name, "-p", "127.0.0.1::4222", "-e", "TEST_USER", "-e", "TEST_PASS", "--entrypoint", "/bin/sh", natsImage,
		"-c", `exec nats-server --user "$TEST_USER" --pass "$TEST_PASS" --name `+n.nonce)
	c.Env = append(c.Env, "TEST_USER="+x.user, "TEST_PASS="+x.pass)
	out, err := c.Output()
	n.id = strings.TrimSpace(string(out))
	must(t, err)
	if !n.owned(ctx) {
		t.Fatal("NATS 归属不符")
	}
	// 双向核实：网络仅含本容器，容器也只接入本网络，之后才可连接回环端口。
	members, err := docker(ctx, "network", "inspect", "--format",
		`{{.Id}} {{index .Labels "mmo.dbmigrate.run"}}{{range $id, $_ := .Containers}} {{$id}}{{end}}`, network).Output()
	if err != nil || strings.TrimSpace(string(members)) != network+" "+n.nonce+" "+n.id {
		t.Fatal("NATS 网络归属或独占状态不符")
	}
	raw, e := n.inspect(ctx, `{"networks":{{json .NetworkSettings.Networks}},"ports":{{json .NetworkSettings.Ports}},"mounts":{{json .Mounts}}}`)
	must(t, e)
	x.addr, e = natsEndpoint(raw, network)
	must(t, e)
	for {
		x.nc, e = nats.Connect("nats://"+x.addr, nats.UserInfo(x.user, x.pass), nats.NoReconnect(), nats.Timeout(time.Second))
		if e == nil {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("本轮 NATS 未就绪")
		case <-time.After(50 * time.Millisecond):
		}
	}
	if x.nc.ConnectedServerName() != n.nonce || !n.owned(ctx) {
		t.Fatal("NATS 身份不符")
	}
	t.Logf("临时 NATS %.12s 身份核对通过，独立网络 %.12s，地址 %s，进程内 Redis %s", n.id, network, x.addr, x.redis.Addr())
	return x
}

// TestNATSIsolationGuards 只用合成 inspect 数据，普通单测不得启动 Docker。
func TestNATSIsolationGuards(t *testing.T) {
	id := strings.Repeat("a", 64)
	good := `{"networks":{"own":{"NetworkID":"` + id + `"}},"ports":{"4222/tcp":[{"HostIP":"127.0.0.1","HostPort":"47988"}]},"mounts":[]}`
	if got, err := natsEndpoint(good, id); err != nil || got != "127.0.0.1:47988" {
		t.Fatalf("独立 NATS 地址核验失败 %q %v", got, err)
	}
	for name, bad := range map[string]string{
		"wrongNetwork": strings.Replace(good, id, strings.Repeat("b", 64), 1),
		"alsoBridge":   strings.Replace(good, `"own":`, `"bridge":{},"own":`, 1),
		"noNetwork":    strings.Replace(good, `"networks":`, `"missing":`, 1),
		"mount":        strings.Replace(good, "[]", `[{"Type":"bind"}]`, 1),
		"extraPort":    strings.Replace(good, `"4222/tcp":`, `"8222/tcp":[{}],"4222/tcp":`, 1),
		"public":       strings.Replace(good, "127.0.0.1", "0.0.0.0", 1),
		"fixed":        strings.Replace(good, "47988", "4222", 1),
		"invalid":      strings.Replace(good, "47988", "65536", 1),
	} {
		if _, err := natsEndpoint(bad, id); err == nil {
			t.Errorf("误接受非隔离的 NATS 设置 %s", name)
		}
	}
}

// checkRemoval 按随机设备和账号检查真实 SREM 命令；kick_old 下不存在集合并不能证明执行过移除。
func (s *services) checkRemoval(t *testing.T, uid int64, device string) {
	t.Helper()
	key := fmt.Sprintf("%s:session:uid:%d:devices", s.prefix, uid)
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		_, removed := s.removed.Load(key + "/" + device)
		present, _ := s.redis.IsMember(key, device)
		if removed && !present {
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatal("断连后未观察到目标设备移除")
}
