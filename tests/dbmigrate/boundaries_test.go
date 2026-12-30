package main

import (
	"database/sql"
	"strings"
	"testing"

	"github.com/go-sql-driver/mysql"
)

// partialRevokes 只在新实例中新建一个有全局可见权但目标库 TRIGGER 被局部撤回的账号。
// 先由管理员确认触发器存在，再用实际检查账号证明无法枚举，拒绝仅看全局 GRANT 的实现。
func partialRevokes(t *testing.T, s *sandbox, cli string) {
	d := s.newDB(t, "player")
	d.applyVersion(t, 1)
	execSQL(t, d.DB, "CREATE TRIGGER concealed BEFORE INSERT ON players FOR EACH ROW SET NEW.uid=NEW.uid")
	const list = "SELECT COUNT(*) FROM information_schema.TRIGGERS WHERE TRIGGER_SCHEMA=DATABASE()"
	count(t, d.DB, list, 1)
	var enabled bool
	must(t, d.admin.QueryRow("SELECT @@GLOBAL.partial_revokes").Scan(&enabled))
	if !enabled {
		execSQL(t, d.admin, "SET GLOBAL partial_revokes=ON")
		defer execSQL(t, d.admin, "SET GLOBAL partial_revokes=OFF")
	}
	// 专有账号只用于此反例；给目标库建表能力，避免权限不足掩盖错误登记。
	// 其余可见性权限同时直接授给具体数据库，确保只有 TRIGGER 无法证明。
	user, pass := d.account(t, "SELECT,EVENT,EXECUTE,CREATE,INSERT,UPDATE,DELETE", "*")
	principal := "'" + user + "'@'%'"
	defer execSQL(t, d.admin, "DROP USER "+principal)
	execSQL(t, d.admin, "GRANT SELECT,TRIGGER,EVENT,EXECUTE ON *.* TO "+principal)
	execSQL(t, d.admin, "REVOKE TRIGGER ON "+d.name+".* FROM "+principal)
	limited := d.connect(t, user, pass, d.name)
	defer limited.Close()
	count(t, limited, "SELECT COUNT(*) FROM information_schema.TABLES WHERE TABLE_SCHEMA=DATABASE()", 19)
	var granted int
	must(t, d.admin.QueryRow("SELECT COUNT(*) FROM information_schema.USER_PRIVILEGES WHERE GRANTEE=? AND PRIVILEGE_TYPE='TRIGGER'", principal).Scan(&granted))
	if granted != 1 {
		t.Fatal("未确认账号具有全局 TRIGGER 授权")
	}
	count(t, limited, list, 0)
	if cli != "" {
		r := newRun(t, d, cli, false)
		r.user, r.pass = user, pass
		t.Run("verify", func(t *testing.T) {
			r.reject(t, 3, diagnostic{"metadata_visibility", "information_schema.TRIGGER"}, "verify", "-against=baseline")
		})
		t.Run("baseline", func(t *testing.T) {
			r.reject(t, 3, diagnostic{"metadata_visibility", "information_schema.TRIGGER"}, "baseline", "-version=1")
		})
	}
}

// cliDSN 仅调整本轮生成的连接参数，刻意省略 parseTime 以覆盖真实 DATETIME 行的读取。
func (r *invocation) cliDSN(t *testing.T) string {
	t.Helper()
	raw := r.d.dsn(r.user, r.pass, r.d.name)
	if !r.noParseTime {
		return raw
	}
	cfg, err := mysql.ParseDSN(raw)
	must(t, err)
	cfg.ParseTime = false
	return cfg.FormatDSN()
}

// noParseTime 以独立连接证实无 parseTime 时驱动返回非空时间字节，CLI 应主动兼容此输入。
func noParseTime(t *testing.T, s *sandbox, cli string) {
	d := s.newDB(t, "config")
	d.reference(t)
	oldConfig(t, d.DB)
	execSQL(t, d.DB, "UPDATE cfg_version SET updated_at='2026-01-01 08:02:03.456' WHERE id=1")
	r := newRun(t, d, cli, true)
	r.noParseTime = true
	raw := r.cliDSN(t)
	if strings.Contains(raw, "parseTime") {
		t.Fatal("DSN 仍含 parseTime")
	}
	db, err := sql.Open("mysql", raw)
	must(t, err)
	defer db.Close()
	var stamp any
	must(t, db.QueryRow("SELECT updated_at FROM cfg_version WHERE id=1").Scan(&stamp))
	if b, ok := stamp.([]byte); !ok || string(b) != "2026-01-01 08:02:03.456" {
		t.Fatal("未产生非空的驱动原始时间")
	}
	if cli != "" {
		before := snapshotOf(t, d, true, false)
		r.check(t, 0, true, "verify", "-against=baseline")
		r.check(t, 0, false, "baseline", "-version=1")
		r.check(t, 0, true, "verify", "-against=current")
		compare(t, before, snapshotOf(t, d, true, false))
	}
}
