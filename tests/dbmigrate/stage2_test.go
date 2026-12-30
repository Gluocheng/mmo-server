package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// checkNew 只在 SQL 专用空库里运行 CLI，先留存只读和错绑场景的零写入证据。
func checkNew(t *testing.T, d *database, cli string) {
	t.Helper()
	r := newRun(t, d, cli, false)
	r.check(t, 0, true, "status")
	r.check(t, 0, true, "verify", "-against=current")
	r.reject(t, 3, diagnostic{"state_mismatch", "state"}, "baseline", "-version=1")
	r.check(t, 0, false, "up")
	checkMetadata(t, d, latestVersion(d.role), "up")
	r.check(t, 0, true, "up")
	r.check(t, 0, true, "verify", "-against=current")
	args := []string{"verify", "-against=target"}
	if d.role == "config" {
		args = append(args, "-content=before")
	}
	r.check(t, 0, true, args...)
	other := newRun(t, d, cli, false)
	other.release[d.role].(map[string]any)["server_uuid"] = "00000000-0000-4000-8000-000000000001"
	other.reject(t, 2, diagnostic{"instance_mismatch", "server_uuid"}, "up")
}

// checkMetadata 逐版核对成功历史。登记存量只允许第一版是 baseline，之后必须是 up。
func checkMetadata(t *testing.T, d *database, version int, firstAction string) {
	t.Helper()
	count(t, d.DB, "SELECT COUNT(*) FROM schema_migrations", 1)
	count(t, d.DB, "SELECT version FROM schema_migrations WHERE dirty=0", version)
	count(t, d.DB, "SELECT COUNT(*) FROM mmo_schema_history", version)
	var total int
	for v := 1; v <= version; v++ {
		m, _ := readVersion(t, d.role, v)
		action := "up"
		if v == 1 {
			action = firstAction
		}
		var n int
		must(t, d.QueryRow(`SELECT COUNT(*) FROM mmo_schema_history WHERE version=? AND db_role=?
 AND action=? AND file_name=? AND sql_sha256=? AND schema_sha256=?`, v, d.role, action, m.File, m.SQLHash, m.SchemaHash).Scan(&n))
		if n != 1 {
			t.Fatalf("第 %d 版历史角色、动作、脚本名或摘要错误", v)
		}
		total = len(m.Tables) + 2
	}
	if d.role == "config" {
		total++
		count(t, d.DB, "SELECT COUNT(*) FROM mmo_config_imports", 0)
	}
	if len(tableNames(t, d.DB)) != total {
		t.Fatal("包含元数据的总表数不符")
	}
}

// wrongBindings 两个实际空库互换，另测同库、环境错误以及无权查看隐藏对象的账号。
func wrongBindings(t *testing.T, s *sandbox, cli string) {
	p, c := s.newDB(t, "player"), s.newDB(t, "config")
	for _, d := range []*database{p, c} {
		execSQL(t, d.DB, "CREATE TABLE visible(id INT)")
		execSQL(t, d.DB, "CREATE TABLE hidden(id INT)")
		user, pass := d.account(t, "SELECT", "visible")
		limited := d.connect(t, user, pass, d.name)
		count(t, limited, "SELECT COUNT(*) FROM information_schema.TABLES WHERE TABLE_SCHEMA=DATABASE()", 1)
		_ = limited.Close()
		if cli != "" {
			r := newRun(t, d, cli, false)
			r.user, r.pass = user, pass
			r.reject(t, 3, diagnostic{"metadata_visibility", "information_schema.SELECT"}, "verify", "-against=current")
			r.reject(t, 3, diagnostic{"metadata_visibility", "information_schema.SELECT"}, "up")
		}
		execSQL(t, d.DB, "DROP TABLE visible,hidden")
	}
	if cli == "" {
		return
	}
	for _, d := range []*database{p, c} {
		for _, kind := range []string{"swap", "same", "environment", "uuid"} {
			r := newRun(t, d, cli, false)
			player := r.release["player"].(map[string]any)
			config := r.release["config"].(map[string]any)
			player["database"], config["database"] = p.name, c.name
			switch kind {
			case "swap":
				player["database"], config["database"] = c.name, p.name
			case "same":
				player["database"], config["database"] = d.name, d.name
			case "environment":
				r.release["env"] = "different"
			case "uuid":
				r.release[d.role].(map[string]any)["server_uuid"] = "00000000-0000-4000-8000-000000000001"
			}
			reason := map[string]diagnostic{
				"swap": {"database_mismatch", "database"}, "same": {"duplicate_binding", "release"},
				"environment": {"release_identity", "release"}, "uuid": {"instance_mismatch", "server_uuid"},
			}
			r.reject(t, 2, reason[kind], "up")
		}
	}
}

// existing 验证有行的合格旧库可接管。业务数据即使只改一个字段也不能通过。
func existing(t *testing.T, d *database, cli string) {
	d.applyVersion(t, 1)
	if d.role == "player" {
		oldPlayer(t, d.DB)
		execSQL(t, d.DB, `INSERT INTO gm_users(username,password_hash,display_name,role,disabled)
 VALUES ('legacy_admin','hash_a','管理员甲','admin',0),('legacy_operator','hash_b','运营乙','operator',1)`)
		correctedSlots(t, d.DB)
		count(t, d.DB, "SELECT MAX(player_id) FROM players", 120345)
		count(t, d.DB, "SELECT next_value FROM id_sequences WHERE name='player_id'", 150001)
		count(t, d.DB, "SELECT pause_version FROM mail_delivery_jobs WHERE status='paused'", 3)
		count(t, d.DB, "SELECT COUNT(*) FROM player_mails WHERE legacy_claim_id IS NOT NULL", 3)
		count(t, d.DB, "SELECT COUNT(*) FROM mail_claim_logs", 2)
	} else {
		oldConfig(t, d.DB)
		count(t, d.DB, "SELECT version FROM cfg_version", 7)
	}
	if cli == "" {
		return
	}
	r := newRun(t, d, cli, true)
	r.reject(t, 3, diagnostic{"state_mismatch", "state"}, "up")
	r.check(t, 0, true, "verify", "-against=baseline")
	r.reject(t, 2, diagnostic{"invalid_arguments", "arguments"}, "baseline", "-version=2")
	if d.role == "config" {
		execSQL(t, d.DB, "UPDATE cfg_item SET name='非核准版本' WHERE id=1001")
		r.reject(t, 3, diagnostic{"content_digest", "cfg_item"}, "verify", "-against=baseline")
		r.reject(t, 3, diagnostic{"content_digest", "cfg_item"}, "baseline", "-version=1")
		execSQL(t, d.DB, "UPDATE cfg_item SET name='测试道具' WHERE id=1001")
	}
	before := snapshotOf(t, d, true, false)
	r.check(t, 0, false, "baseline", "-version=1")
	checkMetadata(t, d, 1, "baseline")
	compare(t, before, snapshotOf(t, d, true, false))
	r.reject(t, 3, diagnostic{"state_mismatch", "state"}, "baseline", "-version=1")
	if d.role == "player" {
		checkGMUpgrade(t, d, cli, before)
		return
	}
	r.check(t, 0, true, "up")
}

// metadata 原样加载冻结元数据结构，在每个隔离库独立再现中断落盘状态。
func metadata(t *testing.T, d *database) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(baseDir, "manifest", "metadata.json"))
	must(t, err)
	var m manifest
	must(t, json.Unmarshal(raw, &m))
	for _, table := range []string{"schema_migrations", "mmo_schema_history"} {
		execSQL(t, d.DB, m.Tables[table])
	}
}

// interrupted 只用夹具模拟中断现场，零行、多行、跳版和缺历史分别验证，不能由 up 自动修复。
func interrupted(t *testing.T, s *sandbox, cli string) {
	for _, kind := range []string{"firstDDL", "cleanMissingHistory", "zeroRows", "multipleRows", "skippedVersion", "tamperedHistory", "missingTable"} {
		t.Run("DB-08A/"+kind, func(t *testing.T) {
			d := s.newDB(t, "player")
			m, raw := readManifest(t, d.role)
			metadata(t, d)
			if kind == "firstDDL" {
				execSQL(t, d.DB, "INSERT INTO schema_migrations VALUES(1,1)")
				execSQL(t, d.DB, strings.SplitN(raw, ";\n", 2)[0])
				count(t, d.DB, "SELECT COUNT(*) FROM information_schema.TABLES WHERE TABLE_SCHEMA=DATABASE()", 3)
			} else {
				d.applyVersion(t, 1)
				execSQL(t, d.DB, "INSERT INTO schema_migrations VALUES(1,0)")
				if kind != "cleanMissingHistory" {
					execSQL(t, d.DB, `INSERT INTO mmo_schema_history(version,db_role,file_name,sql_sha256,schema_sha256,action,release_id)
       VALUES(1,'player','000001_baseline.up.sql',?,?,'up','fixture')`, m.SQLHash, m.SchemaHash)
				}
				switch kind {
				case "zeroRows":
					execSQL(t, d.DB, "DELETE FROM schema_migrations")
				case "multipleRows":
					execSQL(t, d.DB, "INSERT INTO schema_migrations VALUES(2,0)")
				case "skippedVersion":
					execSQL(t, d.DB, "UPDATE schema_migrations SET version=3")
				case "tamperedHistory":
					execSQL(t, d.DB, "UPDATE mmo_schema_history SET sql_sha256=REPEAT('0',64)")
				case "missingTable":
					execSQL(t, d.DB, "DROP TABLE mmo_schema_history")
				}
			}
			if cli != "" {
				r := newRun(t, d, cli, false)
				reason := map[string]diagnostic{
					"firstDDL": {"dirty", "schema_migrations.dirty"}, "cleanMissingHistory": {"history_missing", "mmo_schema_history"},
					"zeroRows": {"version_cardinality", "schema_migrations"}, "multipleRows": {"version_cardinality", "schema_migrations"},
					"skippedVersion": {"schema_version", "schema_migrations.version"}, "tamperedHistory": {"history_mismatch", "mmo_schema_history.sql_sha256"},
					"missingTable": {"metadata_incomplete", "mmo_schema_history"},
				}
				r.reject(t, 3, reason[kind], "verify", "-against=current")
				r.reject(t, 3, reason[kind], "up")
			}
		})
	}
}

// compete 临时实例全局读锁在首笔写入前暂停第一个进程，观察实际持有的命名锁后才启动竞争者。
func compete(t *testing.T, s *sandbox, cli string) {
	d := s.newDB(t, "player")
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	gate, err := s.admin.Conn(ctx)
	must(t, err)
	defer gate.Close()
	second := newRun(t, d, cli, false)
	second.user, second.pass = d.account(t, "ALL PRIVILEGES", "*")
	_, err = gate.ExecContext(ctx, "FLUSH TABLES WITH READ LOCK")
	must(t, err)
	defer gate.ExecContext(context.Background(), "UNLOCK TABLES")
	first := newRun(t, d, cli, false)
	cmd := first.command(t, "up")
	must(t, cmd.Start())
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	lock := fmt.Sprintf("mmo:schema:%x", sha256.Sum256([]byte(d.name)))[:59]
	for {
		var held int
		must(t, d.QueryRowContext(ctx, "SELECT IS_USED_LOCK(?) IS NOT NULL", lock).Scan(&held))
		if held == 1 {
			break
		}
		select {
		case err := <-done:
			t.Fatalf("首进程没有按约定持锁：%v", err)
		case <-ctx.Done():
			t.Fatal("未观测到首进程持锁")
		case <-time.After(20 * time.Millisecond):
		}
	}
	// 第二进程另用独立账号，审计记录不会与持锁进程互相污染。
	second.reject(t, 4, diagnostic{"lock_busy", "schema_lock"}, "up")
	_, err = gate.ExecContext(ctx, "UNLOCK TABLES")
	must(t, err)
	must(t, <-done)
	checkMetadata(t, d, latestVersion(d.role), "up")
	second.check(t, 0, true, "up")
}

// exercise 只有正式模式才声明 CLI 结果。样本模式也必须建成每一种异常现场。
func exercise(t *testing.T, s *sandbox, cli string) {
	t.Run("DB-01/bindings", func(t *testing.T) { wrongBindings(t, s, cli) })
	for _, role := range []string{"player", "config"} {
		if cli != "" {
			t.Run("DB-01/autocommit/"+role, func(t *testing.T) { checkAutocommit(t, s.newDB(t, role), cli, false) })
			t.Run("DB-02/autocommit/"+role, func(t *testing.T) { checkAutocommit(t, s.newDB(t, role), cli, true) })
		}
		t.Run("DB-02/"+role, func(t *testing.T) { existing(t, s.newDB(t, role), cli) })
	}
	t.Run("DB-01/partialRevokes", func(t *testing.T) { partialRevokes(t, s, cli) })
	t.Run("DB-02/noParseTime", func(t *testing.T) { noParseTime(t, s, cli) })
	defects(t, s, cli)
	interrupted(t, s, cli)
	if cli != "" {
		t.Run("DB-08A/interruptGMHistory", func(t *testing.T) { crashBeforeGMHistory(t, s, cli) })
		t.Run("DB-08A/competition", func(t *testing.T) { compete(t, s, cli) })
	}
}
