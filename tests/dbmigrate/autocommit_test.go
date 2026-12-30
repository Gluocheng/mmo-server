package main

import (
	"context"
	"testing"
	"time"
)

// 绑定查询须与审计清单中的已审语句一致，不能以全局默认值代替当前连接状态。
const bindingRead = "SELECT @@server_uuid,DATABASE(),@@version,@@global.read_only,@@global.super_read_only,@@session.autocommit"

// checkWriterClosed 用独立管理会话核验本次 CLI 只建立了一条连接，且在这条连接上
// 查询了会话自动提交状态。写入成功须有锁前、锁内两次绑定，拒绝则只到首次绑定。
func (r *invocation) checkWriterClosed(t *testing.T, start string, wantBindings int) {
	t.Helper()
	var sessions, connects, bindings int
	var id int64
	must(t, r.d.admin.QueryRow(`SELECT COUNT(DISTINCT thread_id), COALESCE(MIN(thread_id),0),
 COALESCE(SUM(command_type='Connect'),0),
 COALESCE(SUM(command_type IN ('Query','Execute') AND BINARY argument=BINARY ?),0)
 FROM mysql.general_log WHERE event_time>=?
 AND (user_host LIKE ? OR (command_type='Connect' AND argument LIKE ?))`,
		bindingRead, start, r.user+"[%", r.user+"@%").Scan(&sessions, &id, &connects, &bindings))
	if id == 0 || sessions != 1 || connects != 1 || bindings != wantBindings {
		t.Fatalf("迁移会话=%d，新连接=%d，实际绑定=%d，期望单一新连接绑定 %d 次", sessions, connects, bindings, wantBindings)
	}
	waitClosed(t, r.d, id)
}

// rejectWithoutAutocommit 仅串行修改本轮容器的新连接默认值，退出此函数即恢复。
// 已连接的管理会话保留自动提交，另开一条连接证明新会话确实继承了 0。
func (r *invocation) rejectWithoutAutocommit(t *testing.T, args ...string) {
	t.Helper()
	d := r.d
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if !d.owned(ctx) {
		t.Fatal("无法核实本轮容器，拒绝修改自动提交默认值")
	}
	count(t, d.DB, "SELECT @@GLOBAL.autocommit AND @@SESSION.autocommit", 1)
	defer execSQL(t, d.DB, "SET GLOBAL autocommit=1")
	execSQL(t, d.DB, "SET GLOBAL autocommit=0")
	probe := d.connect(t, d.user, d.pass, d.name)
	defer probe.Close()
	count(t, probe, "SELECT @@SESSION.autocommit", 0)
	count(t, d.DB, "SELECT @@SESSION.autocommit", 1)
	start := d.mark(t)
	r.reject(t, 2, diagnostic{"autocommit", "session.autocommit"}, args...)
	r.checkWriterClosed(t, start, 1)
}

// checkRejectedSnapshot 恢复自动提交后重连，排除旧事务快照掩盖结构或数据变化。
func (d *database) checkRejectedSnapshot(t *testing.T, before snapshot) {
	t.Helper()
	observer := *d
	observer.DB = d.connect(t, "root", d.password, d.name)
	defer observer.Close()
	count(t, observer.DB, "SELECT @@SESSION.autocommit", 1)
	compare(t, before, snapshotOf(t, &observer, false, false))
	count(t, observer.DB, `SELECT COUNT(*) FROM information_schema.TABLES WHERE TABLE_SCHEMA=DATABASE()
 AND TABLE_NAME IN ('schema_migrations','mmo_schema_history','mmo_config_imports')`, 0)
}

// checkAutocommit 在同一空库或等价旧库上只改变新会话默认值。两次 CLI 退出后
// 均另建观察连接，避免借助写入会话本身未提交的行误判成功。
func checkAutocommit(t *testing.T, d *database, cli string, legacy bool) {
	t.Helper()
	args := []string{"up"}
	if legacy {
		d.applyVersion(t, 1)
		if d.role == "player" {
			oldPlayer(t, d.DB)
		} else {
			oldConfig(t, d.DB)
		}
		args = []string{"baseline", "-version=1"}
	}
	r := newRun(t, d, cli, legacy)
	// 避免准备数据或验证默认值的连接出现在 CLI 专属账号的审计记录里。
	r.user, r.pass = d.account(t, "ALL PRIVILEGES", "*")
	before := snapshotOf(t, d, false, false)
	r.rejectWithoutAutocommit(t, args...)
	d.checkRejectedSnapshot(t, before)
	if t.Failed() {
		t.Fatal("自动提交关闭时拒绝证据不完整，不继续写入该库")
	}
	t.Logf("%s %s 新会话 autocommit=0，首次绑定拒绝，重连确认快照不变且无元数据表", d.role, args[0])

	start := d.mark(t)
	r.check(t, 0, false, args...)
	r.checkWriterClosed(t, start, 2)
	committed := *d
	committed.DB = d.connect(t, "root", d.password, d.name)
	defer committed.Close()
	version := latestVersion(d.role)
	if legacy {
		version = 1
	}
	checkMetadata(t, &committed, version, args[0])
	var records int
	must(t, committed.QueryRow("SELECT COUNT(*) FROM mmo_schema_history WHERE release_id=?", r.release["release_id"]).Scan(&records))
	if records != version {
		t.Fatal("重连后读到的成功历史与发布单不匹配")
	}
	if legacy {
		compare(t, before, snapshotOf(t, &committed, true, false))
	}
	r.check(t, 0, true, "verify", "-against=current")
	t.Logf("%s %s 新会话 autocommit=1，锁前和锁内绑定，断开重连确认 version=%d、dirty=0、本次历史 %d 行", d.role, args[0], version, records)
}
