package main

import (
	"bytes"
	"encoding/json"
	"maps"
	"strings"
	"testing"

	"gorm.io/driver/mysql"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// probePlayer 只给独立开发库新增字段，验证模型变更而没有配套 SQL 时能够定位。
type probePlayer struct {
	Probe int `gorm:"column:probe_only"`
}

// TableName 让试验列对应原开发表。
func (probePlayer) TableName() string { return "players" }

// checkDrift 复用已有开发迁移和正式 up 对照，再独立构造未登记旧库和单项漂移。
func (l *runtimeLab) checkDrift(t *testing.T) {
	for _, role := range []string{"player", "config"} {
		t.Run("DB-09/"+role, func(t *testing.T) {
			ref, d := l.newDB(t, role), l.newDB(t, role)
			ref.reference(t)
			checkInitial(t, ref, d, l.migrate)
		})
		sub := map[string]string{"player": "upgradePlayer", "config": "upgradeConfig"}[role]
		t.Run("DB-09/"+sub, func(t *testing.T) { existing(t, l.newDB(t, role), l.migrate) })
	}
	for _, tc := range []struct{ key, sql, category, object string }{
		{"missingColumn", "ALTER TABLE inventory_items DROP INDEX idx_player_bag_slot, DROP COLUMN slot", "missing_column", "inventory_items.slot"},
		{"indexOrder", "ALTER TABLE player_mails DROP INDEX idx_mail_cleanup, ADD INDEX idx_mail_cleanup(expire_at,deleted_at,id)", "changed_index", "player_mails.idx_mail_cleanup"},
		{"comment", "ALTER TABLE players COMMENT='drift'", "table_comment", "players.TABLE_COMMENT"},
		{"notUnique", "ALTER TABLE inventory_items DROP INDEX idx_player_bag_slot, ADD INDEX idx_player_bag_slot(player_id,bag_type,slot)", "changed_index", "inventory_items.idx_player_bag_slot"},
		{"modelOnly", "", "extra_column", "players.probe_only"},
	} {
		t.Run("DB-09/"+tc.key, func(t *testing.T) {
			d := l.newDB(t, "player")
			d.applyVersion(t, 1)
			if tc.sql != "" {
				execSQL(t, d.DB, tc.sql)
			} else {
				ref := snapshotOf(t, d, true, true)
				db := d.connect(t, d.user, d.pass, d.name)
				defer db.Close()
				g, e := gorm.Open(mysql.New(mysql.Config{Conn: db}), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
				must(t, e)
				must(t, g.Migrator().AddColumn(&probePlayer{}, "Probe"))
				after := snapshotOf(t, d, true, true)
				if !strings.Contains(after["players"], "probe_only") || ref["players"] == after["players"] {
					t.Fatal("模型单边修改未被对照器识别")
				}
				delete(ref, "players")
				delete(after, "players")
				if !maps.Equal(ref, after) {
					t.Fatal("单边修改影响其他表")
				}
			}
			r := newRun(t, d, l.migrate, true)
			r.reject(t, 3, diagnostic{tc.category, tc.object}, "verify", "-against=baseline")
			t.Logf("拒绝漂移 %s %s", tc.category, tc.object)
		})
	}
	t.Run("DB-09/disconnect", l.loseDatabase)
}

// loseDatabase 让真实 verify 在读版本时等待，关闭其唯一 TCP 转发，确保作业没有跳过或切到另一个实例。
func (l *runtimeLab) loseDatabase(t *testing.T) {
	d := l.migrated(t, "player", false)
	link := newRelay(t, d.sandbox)
	r := newRun(t, d.via(link), l.migrate, false)
	before := snapshotOf(t, d, false, false)
	start := d.mark(t)
	release := holdTables(t, d, "LOCK TABLES schema_migrations WRITE")
	cmd := r.command(t, "verify", "-against=current")
	var out bytes.Buffer
	cmd.Stdout = &out
	wait := launchCLI(t, cmd)
	id := waitForGate(t, d, "schema_migrations", nil)
	if link.change(d.sandbox) != 1 {
		t.Fatal("中断前核验连接数错误")
	}
	release()
	if wait() == nil || cmd.ProcessState.ExitCode() != 5 {
		t.Fatal("校验失联未阻断作业")
	}
	waitClosed(t, d, id)
	var diag struct {
		Code                    int
		Stage, Category, Object string
	}
	if json.Unmarshal(out.Bytes(), &diag) != nil || diag.Code != 5 || diag.Stage != "preflight" ||
		!(diag.Category == "database_error" && diag.Object == "mysql" || diag.Category == "connection_error" && diag.Object == "mysql.endpoint") {
		t.Fatalf("校验失联诊断不符 %+v", diag)
	}
	if link.change(d.sandbox) != 1 {
		t.Fatal("核验失联后重连")
	}
	reads, writes := d.audit(t, d.user, start)
	if reads == 0 || writes != 0 {
		t.Fatal("未证明真实只读核验失联")
	}
	compare(t, before, snapshotOf(t, d, false, false))
	t.Logf("核验中断 %s，实际读取 %d，零写，未重拨", diag.Category, reads)
}
