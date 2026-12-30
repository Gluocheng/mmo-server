package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/go-sql-driver/mysql"
)

// holdTables 在独占的测试会话中持有表锁，清理时即使断言失败也按原连接释放。
func holdTables(t *testing.T, d *database, statements ...string) func() {
	t.Helper()
	ctx := context.Background()
	// 多次同点备份和中断演练会复用同一小连接池。取锁超时须让测试有机会清理现场。
	acquire, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	conn, err := d.Conn(acquire)
	must(t, err)
	unlocked := false
	release := func() {
		if !unlocked {
			unlocked = true
			// 立即归还连接，不能把已解锁的槽位一直占用到父测试结束。
			defer conn.Close()
			_, err := conn.ExecContext(ctx, "UNLOCK TABLES")
			must(t, err)
		}
	}
	t.Cleanup(release)
	for _, stmt := range statements {
		_, err = conn.ExecContext(ctx, stmt)
		must(t, err)
	}
	return release
}

// ddlGate 在另一个本轮空库中建一张引用第二个待建表的空子表。
// MySQL 8.0.46 的 LOCK TABLES 也会锁住被引用的父表名，第一条 DDL 不受影响。
func ddlGate(t *testing.T, d *database) func() {
	t.Helper()
	_, raw := readManifest(t, d.role)
	first, rest, ok := strings.Cut(raw, ";\n")
	if !ok || !strings.HasPrefix(first, "CREATE TABLE `accounts`") || !strings.HasPrefix(strings.TrimSpace(rest), "CREATE TABLE `gm_ops_logs`") {
		t.Fatal("冻结脚本发生变化，需重新确认中断位置")
	}
	side := d.newDB(t, "player")
	return holdTables(t, side,
		"SET SESSION FOREIGN_KEY_CHECKS=0",
		"CREATE TABLE ddl_gate (id BIGINT, FOREIGN KEY (id) REFERENCES "+d.name+".gm_ops_logs(id)) ENGINE=InnoDB",
		"LOCK TABLES ddl_gate WRITE")
}

// waitForGate 仅以本轮账号、目标库和实际等待的元数据锁为同步证据，轮询间隔不决定中断点。
func waitForGate(t *testing.T, d *database, object string, done <-chan struct{}) int64 {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	for {
		var id int64
		err := d.admin.QueryRowContext(ctx, `SELECT COALESCE(MAX(th.PROCESSLIST_ID),0)
   FROM performance_schema.metadata_locks ml JOIN performance_schema.threads th ON ml.OWNER_THREAD_ID=th.THREAD_ID
   WHERE th.PROCESSLIST_USER=? AND th.PROCESSLIST_DB=? AND ml.OBJECT_SCHEMA=? AND ml.OBJECT_NAME=? AND ml.LOCK_STATUS='PENDING'`, d.user, d.name, d.name, object).Scan(&id)
		must(t, err)
		if id > 0 {
			return id
		}
		select {
		case <-ctx.Done():
			t.Fatalf("未观察到目标锁等待 %s", object)
		case <-done:
			t.Fatalf("在同步点 %s 前迁移已结束", object)
		case <-ticker.C:
		}
	}
}

// waitClosed 客户端退出后，服务端已收到的多语句仍可能继续。必须一直持锁到原会话消失。
// 仅依赖隔离实例的元数据锁超时，绝不按连接号终止 MySQL 会话。
func waitClosed(t *testing.T, d *database, id int64) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()
	for {
		var active int
		must(t, d.admin.QueryRowContext(ctx, "SELECT COUNT(*) FROM performance_schema.threads WHERE PROCESSLIST_ID=?", id).Scan(&active))
		if active == 0 {
			return
		}
		select {
		case <-ctx.Done():
			t.Fatal("原迁移连接未在期限内退出")
		case <-ticker.C:
		}
	}
}

// startWriter 正式模式只通过刚刚 Start 的子进程句柄中断，绝不按进程名或枚举所得的 PID 操作。
// 夹具模式使用可取消的真实多语句请求，自检两个同步点；该模式不产生 CLI 验收结论。
func startWriter(t *testing.T, r *invocation) (<-chan struct{}, func()) {
	t.Helper()
	done := make(chan struct{})
	if r.cli != "" {
		cmd := r.command(t, "up")
		must(t, cmd.Start())
		child := cmd.Process
		go func() { _ = cmd.Wait(); close(done) }()
		t.Cleanup(func() {
			select {
			case <-done:
			default:
				_ = child.Kill()
				<-done
			}
		})
		return done, func() {
			must(t, child.Kill())
			<-done
			if cmd.ProcessState == nil || cmd.ProcessState.Pid() != child.Pid || cmd.ProcessState.Success() {
				t.Fatal("未能确认本轮 CLI 异常退出")
			}
			t.Logf("已通过本轮 db-migrate 子进程句柄中断 pid=%d", child.Pid)
		}
	}
	d := r.d
	_, raw := readManifest(t, d.role)
	metadata(t, d)
	cfg, err := mysql.ParseDSN(d.dsn(d.user, d.pass, d.name))
	must(t, err)
	cfg.MultiStatements = true
	db, err := sql.Open("mysql", cfg.FormatDSN())
	must(t, err)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() { cancel(); <-done; _ = db.Close() })
	script := "INSERT INTO schema_migrations VALUES(1,1);\n" + raw + `
 UPDATE schema_migrations SET dirty=0;
 INSERT INTO mmo_schema_history (version,db_role,file_name,sql_sha256,schema_sha256,action,release_id)
 VALUES (1,'player','000001_baseline.up.sql',REPEAT('a',64),REPEAT('b',64),'up','fixture');`
	var result error
	go func() { _, result = db.ExecContext(ctx, script); close(done) }()
	return done, func() {
		cancel()
		<-done
		if !errors.Is(result, context.Canceled) {
			t.Fatalf("夹具请求没有在同步点取消：%v", result)
		}
	}
}

// crashAt 首次停在第二条建表语句前。另一子例在此时加历史表读锁，放行 DDL，直到追加历史被挡住。
// 独立连接核实物理状态和版本后才中断，始终等原会话消失才解锁。
func crashAt(t *testing.T, s *sandbox, cli string, afterClean bool) *database {
	d := s.newDB(t, "player")
	r := newRun(t, d, cli, false)
	var previous int
	must(t, d.admin.QueryRow("SELECT @@GLOBAL.lock_wait_timeout").Scan(&previous))
	execSQL(t, d.admin, "SET GLOBAL lock_wait_timeout=6")
	defer execSQL(t, d.admin, fmt.Sprintf("SET GLOBAL lock_wait_timeout=%d", previous))
	release := ddlGate(t, d)
	done, interrupt := startWriter(t, r)
	id := waitForGate(t, d, "gm_ops_logs", done)
	count(t, d.DB, "SELECT COUNT(*) FROM accounts", 0)
	count(t, d.DB, "SELECT COUNT(*) FROM schema_migrations WHERE version=1 AND dirty=1", 1)
	count(t, d.DB, "SELECT COUNT(*) FROM mmo_schema_history", 0)
	dirty := 1
	if afterClean {
		unlockHistory := holdTables(t, d, "LOCK TABLES mmo_schema_history READ")
		release()
		release = unlockHistory
		if waitForGate(t, d, "mmo_schema_history", done) != id {
			t.Fatal("写历史前更换了迁移会话")
		}
		dirty = 0
		count(t, d.DB, "SELECT COUNT(*) FROM schema_migrations WHERE version=1 AND dirty=0", 1)
	}
	interrupt()
	waitClosed(t, d, id)
	release()
	count(t, d.DB, "SELECT COUNT(*) FROM schema_migrations", 1)
	count(t, d.DB, "SELECT dirty FROM schema_migrations WHERE version=1", dirty)
	count(t, d.DB, "SELECT COUNT(*) FROM mmo_schema_history", 0)
	names := tableNames(t, d.DB)
	if afterClean {
		if len(names) != 21 {
			t.Fatalf("清除 dirty 后实际表数为 %d", len(names))
		}
		count(t, d.DB, "SELECT next_value FROM id_sequences WHERE name='player_id'", 100001)
	} else if !slices.Equal(names, []string{"accounts", "mmo_schema_history", "schema_migrations"}) {
		t.Fatalf("首条 DDL 后的实际表不符 %v", names)
	}
	t.Logf("独立连接复核现场：表数=%d，version=1，dirty=%d，成功历史=0", len(names), dirty)
	if cli != "" {
		before := snapshotOf(t, d, false, false)
		reason := diagnostic{"dirty", "schema_migrations.dirty"}
		if afterClean {
			reason = diagnostic{"history_missing", "mmo_schema_history"}
		}
		r.reject(t, 3, reason, "verify", "-against=current")
		r.reject(t, 3, reason, "up")
		compare(t, before, snapshotOf(t, d, false, false))
	}
	// 将现场交给同一次隔离作业的节点验收，不允许复用外部或上次作业的数据库。
	return d
}

// crashBeforeGMHistory 保留 V1 中断样本，另在 V2 已清除 dirty、追加历史前中断真实 CLI。
// 节点先校验目标版本，只有当前版本的现场才能验证缺历史时的拒启原因。
func crashBeforeGMHistory(t *testing.T, s *sandbox, cli string) *database {
	t.Helper()
	d := s.newDB(t, "player")
	d.applyVersion(t, 1)
	r := newRun(t, d, cli, true)
	r.check(t, 0, false, "baseline", "-version=1")
	checkMetadata(t, d, 1, "baseline")
	var previous int
	must(t, d.admin.QueryRow("SELECT @@GLOBAL.lock_wait_timeout").Scan(&previous))
	execSQL(t, d.admin, "SET GLOBAL lock_wait_timeout=6")
	defer execSQL(t, d.admin, fmt.Sprintf("SET GLOBAL lock_wait_timeout=%d", previous))
	release := holdTables(t, d, "LOCK TABLES mmo_schema_history READ")
	done, interrupt := startWriter(t, r)
	id := waitForGate(t, d, "mmo_schema_history", done)
	count(t, d.DB, "SELECT version FROM schema_migrations WHERE dirty=0", 2)
	interrupt()
	waitClosed(t, d, id)
	release()
	count(t, d.DB, "SELECT version FROM schema_migrations WHERE dirty=0", 2)
	count(t, d.DB, "SELECT COUNT(*) FROM mmo_schema_history", 1)
	count(t, d.DB, "SELECT version FROM mmo_schema_history", 1)
	checkGMSeeds(t, d)
	reason := diagnostic{"history_missing", "mmo_schema_history"}
	r.reject(t, 3, reason, "verify", "-against=current")
	r.reject(t, 3, reason, "up")
	return d
}
