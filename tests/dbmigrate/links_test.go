package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/example/mmo-server/internal/dbmigrate"
)

// relay 只转发至本轮已核验的 MySQL。中断只关闭本轮建立的 TCP 对，不终止数据库会话。
type relay struct {
	net.Listener
	mu      sync.Mutex
	target  *sandbox
	clients []net.Conn
	closed  bool
}

// newRelay 在回环随机端口监听，晚到的连接也要受关闭标志约束。
func newRelay(t *testing.T, s *sandbox) *relay {
	t.Helper()
	l, e := net.Listen("tcp", "127.0.0.1:0")
	must(t, e)
	r := &relay{Listener: l, target: s}
	t.Cleanup(func() {
		_ = l.Close()
		r.mu.Lock()
		defer r.mu.Unlock()
		r.closed = true
		for _, c := range r.clients {
			_ = c.Close()
		}
	})
	go func() {
		for {
			front, e := l.Accept()
			if e != nil {
				return
			}
			r.mu.Lock()
			if r.closed {
				_ = front.Close()
				r.mu.Unlock()
				return
			}
			back, e := net.DialTimeout("tcp", r.target.addr, 3*time.Second)
			if e != nil {
				_ = front.Close()
				r.mu.Unlock()
				continue
			}
			r.clients = append(r.clients, front, back)
			r.mu.Unlock()
			go func() { _, _ = io.Copy(front, back); _ = front.Close(); _ = back.Close() }()
			go func() { _, _ = io.Copy(back, front); _ = back.Close(); _ = front.Close() }()
		}
	}()
	return r
}

// change 关闭现有转发，保留监听以便发现任何意外重拨。
func (r *relay) change(s *sandbox) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.target = s
	for _, c := range r.clients {
		_ = c.Close()
	}
	return len(r.clients) / 2
}

// via 仅给待测进程使用转发地址，管理员快照连接始终直连已核验的原实例。
func (d *database) via(r *relay) *database {
	s := *d.sandbox
	s.addr = r.Addr().String()
	other := *d
	other.sandbox = &s
	return &other
}

// reconnect 先连正确的实例，再把同一 TCP 端点切到第二个本轮空实例。库名、账号一致，仅 UUID 不同。
func (l *runtimeLab) reconnect(t *testing.T) {
	d := l.migrated(t, "player", false)
	u := d.restricted(t, false)
	other := start(t)
	if other.uuid == d.uuid {
		t.Fatal("隔离实例 UUID 重复")
	}
	execSQL(t, other.admin, "CREATE DATABASE "+d.name)
	if _, err := other.admin.Exec("CREATE USER '" + u.User + "'@'%' IDENTIFIED BY '" + u.Pass + "'"); err != nil {
		t.Fatal("创建第二实例测试账号失败")
	}
	execSQL(t, other.admin, "GRANT SELECT ON "+d.name+".* TO '"+u.User+"'@'%'")
	check := other.connect(t, u.User, u.Pass, d.name)
	must(t, check.Close())
	link := newRelay(t, d.sandbox)
	r := newRun(t, d, l.migrate, false)
	p, err := dbmigrate.ResolvePolicy(r.env, "versioned", r.env, saveJSON(t, r.dir, "release.json", r.release))
	must(t, err)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	pool, err := p.OpenNodePool(ctx, "player", d.via(link).dsn(u.User, u.Pass, d.name))
	must(t, err)
	defer pool.Close()
	count(t, pool, "SELECT COUNT(*) FROM schema_migrations", 1)
	pool.SetMaxIdleConns(0)
	if link.change(other) != 1 {
		t.Fatal("首次连接数错误")
	}
	err = pool.PingContext(ctx)
	if dbmigrate.Diagnose(err).Category != "instance_mismatch" {
		t.Fatalf("新物理连接未拒绝错实例，分类 %s", dbmigrate.Diagnose(err).Category)
	}
	if link.change(other) != 2 {
		t.Fatal("未证实重连")
	}
}

// configPool 仅改变本轮实例的新连接默认值。配置库允许只读，但不得接受隐式事务。
func (l *runtimeLab) configPool(t *testing.T) {
	d := l.migrated(t, "config", false)
	u := d.restricted(t, false)
	r := newRun(t, d, l.migrate, false)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if !d.owned(ctx) {
		t.Fatal("配置池实例归属不符")
	}
	p, e := dbmigrate.ResolvePolicy(r.env, "versioned", r.env, saveJSON(t, r.dir, "release.json", r.release))
	must(t, e)
	dsn := d.dsn(u.User, u.Pass, d.name)
	before := snapshotOf(t, d, false, false)
	count(t, d.DB, "SELECT @@global.autocommit", 1)
	defer execSQL(t, d.DB, "SET GLOBAL autocommit=1")
	execSQL(t, d.DB, "SET GLOBAL autocommit=0")
	probe := d.connect(t, "root", d.password, d.name)
	count(t, probe, "SELECT @@session.autocommit", 0)
	must(t, probe.Close())
	at := d.mark(t)
	pool, e := p.OpenNodePool(ctx, "config", dsn)
	if pool != nil {
		pool.Close()
		t.Fatal("连接池错误接受非自动提交配置会话")
	}
	if got := dbmigrate.Diagnose(e); got.Code != 2 || got.Category != "autocommit" || got.Object != "session.autocommit" {
		t.Fatal("配置池未准确拒绝 autocommit=0")
	}
	if reads, writes := d.audit(t, u.User, at); reads != 1 || writes != 0 {
		t.Fatalf("配置池拒绝读取 %d 写入 %d", reads, writes)
	}
	execSQL(t, d.DB, "SET GLOBAL autocommit=1")
	pool, e = p.OpenNodePool(ctx, "config", dsn)
	must(t, e)
	count(t, pool, "SELECT @@session.autocommit", 1)
	must(t, pool.Close())
	compare(t, before, snapshotOf(t, d, false, false))
}

// waitLock 只在新库有确切持锁会话后才启动竞争者。
func (d *database) waitLock(t *testing.T) int64 {
	t.Helper()
	key := fmt.Sprintf("mmo:schema:%x", sha256.Sum256([]byte(d.name)))[:59]
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	for {
		var id int64
		must(t, d.QueryRowContext(ctx, "SELECT COALESCE(IS_USED_LOCK(?),0)", key).Scan(&id))
		if id != 0 {
			return id
		}
		select {
		case <-ctx.Done():
			t.Fatal("未观测到迁移锁")
		case <-time.After(20 * time.Millisecond):
		}
	}
}

// launchCLI 只回收本轮启动的程序，异常时按句柄结束，绝不枚举进程。
func launchCLI(t *testing.T, c *exec.Cmd) func() error {
	t.Helper()
	must(t, c.Start())
	var err error
	done := make(chan struct{})
	go func() { err = c.Wait(); close(done) }()
	t.Cleanup(func() {
		select {
		case <-done:
		default:
			_ = c.Process.Kill()
			<-done
		}
	})
	return func() error { <-done; return err }
}

// lockTest 迁移持锁时用全局读锁挡住首笔 DDL，反方向用表读锁挡住导入删除。
func (l *runtimeLab) lockTest(t *testing.T, kind string) {
	d := l.newDB(t, "config")
	m := newRun(t, d, l.migrate, false)
	if kind == "DB-08B/competition" {
		u, p := d.account(t, "SELECT", "*")
		j := l.newImport(t, d, credential{u, p}, nil, false)
		unlock := holdTables(t, d, "FLUSH TABLES WITH READ LOCK")
		wait := launchCLI(t, m.command(t, "up"))
		d.waitLock(t)
		j.checkImport(t, 4, "lock_busy", "schema_lock", false)
		unlock()
		must(t, wait())
		checkMetadata(t, d, latestVersion(d.role), "up")
	} else {
		m.check(t, 0, false, "up")
	}
	cred := d.restricted(t, true)
	j := l.newImport(t, d, cred, nil, false)
	before := snapshotOf(t, d, false, false)
	var link *relay
	if kind == "DB-08B/disconnect" {
		link = newRelay(t, d.sandbox)
		j.d = d.via(link)
		var timeout int
		must(t, d.admin.QueryRow("SELECT @@GLOBAL.lock_wait_timeout").Scan(&timeout))
		defer execSQL(t, d.admin, fmt.Sprintf("SET GLOBAL lock_wait_timeout=%d", timeout))
		execSQL(t, d.admin, "SET GLOBAL lock_wait_timeout=6")
	}
	unlock := holdTables(t, d, "LOCK TABLES cfg_item READ")
	c := j.cmd(t)
	var out strings.Builder
	c.Stdout = &out
	wait := launchCLI(t, c)
	id := d.waitLock(t)
	if link != nil {
		// 查明导入器已经走到 DELETE，再断开本轮客户端转发。
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		for {
			var n int
			must(t, d.admin.QueryRowContext(ctx, "SELECT COUNT(*) FROM mysql.general_log WHERE thread_id=? AND argument='DELETE FROM `cfg_item`'", id).Scan(&n))
			if n == 1 {
				break
			}
			select {
			case <-ctx.Done():
				t.Fatal("未进入删除步骤")
			case <-time.After(25 * time.Millisecond):
			}
		}
		if link.change(l.sandbox) != 1 {
			t.Fatal("断连前出现多会话")
		}
		var diag struct {
			Code     int
			Category string
		}
		if wait() == nil || c.ProcessState.ExitCode() != 5 || json.Unmarshal([]byte(out.String()), &diag) != nil || diag.Code != 5 || diag.Category != "unlock_unknown" {
			t.Fatalf("未报告失联退出 5，实际 %d %s", c.ProcessState.ExitCode(), diag.Category)
		}
		waitClosed(t, d, id)
		if link.change(l.sandbox) != 1 {
			t.Fatal("失联后换连接续跑")
		}
		unlock()
		compare(t, before, snapshotOf(t, d, false, false))
		j.d = d
		j.checkImport(t, 0, "", "", false)
		return
	}
	m.reject(t, 4, diagnostic{"lock_busy", "schema_lock"}, "up")
	unlock()
	must(t, wait())
	j.receipt(t)
	m.release = j.release
	m.check(t, 0, true, "verify", "-against=target", "-content=after")
	// 另用新发布单，以本次导入的后态复核迁移可再获锁。
	after := j.release["content"].(map[string]any)["after"]
	m.release["release_id"] = "test-" + token(8)
	m.release["content"] = map[string]any{"import": false, "before": after, "after": after, "previous_release_id": j.id}
	m.check(t, 0, true, "up")
}
