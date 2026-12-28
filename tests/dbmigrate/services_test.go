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
	c := docker(ctx, "run", "--rm", "--detach", "--pull=never", "--label", label+"="+n.nonce,
		"--name", "dbm-nats-"+n.nonce, "-p", "127.0.0.1::4222", "-e", "TEST_USER", "-e", "TEST_PASS", "--entrypoint", "/bin/sh", natsImage,
		"-c", `exec nats-server --user "$TEST_USER" --pass "$TEST_PASS" --name `+n.nonce)
	c.Env = append(c.Env, "TEST_USER="+x.user, "TEST_PASS="+x.pass)
	out, err := c.Output()
	must(t, err)
	n.id = strings.TrimSpace(string(out))
	t.Cleanup(func() {
		if x.nc != nil {
			x.nc.Close()
		}
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		if !n.owned(ctx) || docker(ctx, "rm", "--force", n.id).Run() != nil {
			t.Errorf("NATS 归属或清理失败 %.12s", n.id)
			return
		}
		t.Logf("已清理本轮 NATS %.12s，关闭进程内 Redis", n.id)
	})
	if !n.owned(ctx) {
		t.Fatal("NATS 归属不符")
	}
	raw, e := n.inspect(ctx, `{"ports":{{json .NetworkSettings.Ports}},"mounts":{{json .Mounts}}}`)
	must(t, e)
	var info struct {
		Ports  map[string][]struct{ HostIP, HostPort string }
		Mounts []any
	}
	must(t, json.Unmarshal([]byte(raw), &info))
	p := info.Ports["4222/tcp"]
	if len(p) != 1 || p[0].HostIP != "127.0.0.1" || len(info.Mounts) != 0 {
		t.Fatal("NATS 端口或挂载与隔离要求不符")
	}
	for k, v := range info.Ports {
		if k != "4222/tcp" && len(v) > 0 {
			t.Fatal("NATS 额外映射")
		}
	}
	port, e := strconv.Atoi(p[0].HostPort)
	must(t, e)
	if port <= 1024 || port > 65535 || port == 4222 {
		t.Fatal("禁止固定或非法 NATS 端口")
	}
	x.addr = net.JoinHostPort("127.0.0.1", p[0].HostPort)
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
	t.Logf("临时 NATS %.12s 身份核对通过，地址 %s，进程内 Redis %s", n.id, x.addr, x.redis.Addr())
	return x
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
