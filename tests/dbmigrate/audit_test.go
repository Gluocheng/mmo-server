package main

import (
	"crypto/sha256"
	"database/sql"
	_ "embed"
	"fmt"
	"regexp"
	"strings"
	"testing"

	"github.com/go-sql-driver/mysql"
)

// 已核准的 V1 只读查询，每段一条，独立于生产代码。新增查询必须人工核对后加入。
//
//go:embed testdata/reads.txt
var reviewedReads string

type auditKind int

const (
	denied auditKind = iota
	neutral
	read
)

// compact 仅折叠排版空白，不删除注释或多余的分号。
func compact(q string) string { return strings.Join(strings.Fields(q), " ") }

// approvedReads 只允许已复核的完整语句。GORM 读配表时有预处理及绑定值两种日志形式。
func approvedReads() map[string]bool {
	result := map[string]bool{}
	for _, query := range strings.Split(strings.ReplaceAll(reviewedReads, "\r\n", "\n"), "\n\n") {
		result[compact(query)] = true
	}
	for _, name := range strings.Fields("item bag_type equip_slot equip_attr enhance kill_reward monster scene skill spawn stat buff combat_const") {
		table := "SELECT * FROM `cfg_" + name + "`"
		result[table+" WHERE ? ORDER BY 1"] = true
		result[table+" WHERE 1 ORDER BY 1"] = true
		prefix := table + " ORDER BY "
		if name == "enhance" {
			result[prefix+"level asc"] = true
		} else {
			result[prefix+"id asc"] = true
		}
	}
	for _, v := range []string{"?", "1"} {
		result["SELECT * FROM `cfg_version` WHERE `cfg_version`.`id` = "+v+" ORDER BY `cfg_version`.`id` LIMIT "+v] = true
	}
	return result
}

var (
	allowedReads = approvedReads()
	showTable    = regexp.MustCompile("^SHOW CREATE TABLE `[a-z][a-z0-9_]*`$")
)

// classify 将会话配置、当前库的命名锁、准备动作与已执行的读取分开统计。
// 拒绝未知语句、其他锁名、CTE 和多语句，即使写入被回滚或没有命中行。
func classify(typ, q, db string) auditKind {
	switch typ {
	case "Connect":
		if strings.Contains(q, " on "+db+" ") {
			return neutral
		}
		return denied
	case "Init DB":
		if q == db {
			return neutral
		}
		return denied
	case "Close stmt", "Quit", "Ping":
		if q == "" {
			return neutral
		}
		return denied
	case "Prepare", "Execute", "Query":
	default:
		return denied
	}
	q = compact(q)
	if q == "" || strings.Contains(q, ";") || typ != "Prepare" && strings.Contains(q, "?") {
		return denied
	}
	if q == "SET NAMES utf8mb4" {
		return neutral
	}
	key := "'mmo:schema:" + fmt.Sprintf("%x", sha256.Sum256([]byte(strings.ToLower(db))))[:48] + "'"
	if typ == "Prepare" {
		key = "?"
	}
	switch q {
	case "SELECT IS_USED_LOCK(" + key + ") IS NOT NULL", "SELECT GET_LOCK(" + key + ",0)", "SELECT RELEASE_LOCK(" + key + ")":
		return neutral
	}
	if !allowedReads[q] && !showTable.MatchString(q) {
		return denied
	}
	if typ == "Prepare" {
		return neutral
	}
	return read
}

// audit 核对专属账号的全部命令类型。未知类型不允许悄悄从 WHERE 条件中漏过。
func (d *database) audit(t *testing.T, user, start string) (reads, blocked int) {
	t.Helper()
	return d.auditFor(t, user, start, "")
}

// auditFor 只对导入器的本单回执查询和无写入事务边界做精确例外，其他命令沿用原审计。
func (d *database) auditFor(t *testing.T, user, start, release string) (reads, blocked int) {
	t.Helper()
	rows, err := d.admin.Query(`SELECT command_type,argument FROM mysql.general_log
 WHERE event_time>=? AND (user_host LIKE ? OR (command_type='Connect' AND argument LIKE ?))`, start, user+"[%", user+"@%")
	must(t, err)
	defer rows.Close()
	for rows.Next() {
		var typ, q string
		must(t, rows.Scan(&typ, &q))
		if release != "" && importRead(typ, q, release) {
			continue
		}
		switch classify(typ, q, d.name) {
		case denied:
			if typ == "Connect" || typ == "Init DB" {
				t.Fatal("CLI 尝试连接非目标库")
			}
			if blocked == 0 {
				t.Logf("非只读或未核准命令 %s 摘要 %s", typ, fmt.Sprintf("%x", sha256.Sum256([]byte(compact(q))))[:12])
			}
			blocked++
		case read:
			reads++
		}
	}
	must(t, rows.Err())
	return
}

// importRead 禁止使用通配 SQL 模式。绑定值必须等于测试生成的发布号。
func importRead(typ, q, release string) bool {
	const lookup = "SELECT EXISTS(SELECT 1 FROM mmo_config_imports WHERE release_id="
	return typ == "Query" && (q == "START TRANSACTION" || q == "ROLLBACK") ||
		typ == "Prepare" && q == lookup+"?)" ||
		typ == "Execute" && q == lookup+"'"+release+"')"
}

// enableAudit 自证零行回滚、读后写的多语句和 CTE 写都可被发现，设置或握手不充当实际读取。
func (s *sandbox) enableAudit(t *testing.T) {
	t.Helper()
	execSQL(t, s.admin, "SET GLOBAL log_output='TABLE'")
	execSQL(t, s.admin, "SET GLOBAL general_log=ON")
	d := s.newDB(t, "player")
	execSQL(t, d.DB, "CREATE TABLE audit_example (id INT)")
	cfg, err := mysql.ParseDSN(d.dsn(d.user, d.pass, d.name))
	must(t, err)
	cfg.MultiStatements = true
	db, err := sql.Open("mysql", cfg.FormatDSN())
	must(t, err)
	defer db.Close()
	db.SetMaxOpenConns(1)
	check := func(start string, wantReads, wantDenied int) {
		t.Helper()
		reads, blocked := d.audit(t, d.user, start)
		if reads != wantReads || blocked != wantDenied {
			t.Fatalf("自检读取/拒绝=%d/%d，预期 %d/%d", reads, blocked, wantReads, wantDenied)
		}
	}
	start := d.mark(t)
	execSQL(t, db, "SET NAMES utf8mb4")
	check(start, 0, 0)
	start = d.mark(t)
	count(t, db, "SELECT COUNT(*) FROM audit_example", 0)
	check(start, 1, 0)
	tx, err := db.Begin()
	must(t, err)
	start = d.mark(t)
	_, err = tx.Exec("UPDATE audit_example SET id=1 WHERE id=2")
	must(t, err)
	must(t, tx.Rollback())
	check(start, 0, 2) // UPDATE 和 ROLLBACK 均不在只读许可范围
	// 8.0.46 的 general_log 将这条多语句分成带分号的 SELECT 和 UPDATE，二者均需拒绝。
	start = d.mark(t)
	execSQL(t, db, "SELECT COUNT(*) FROM audit_example; UPDATE audit_example SET id=1 WHERE id=2")
	check(start, 0, 2)
	start = d.mark(t)
	execSQL(t, db, "WITH c AS (SELECT 2 id) UPDATE audit_example SET id=1 WHERE id IN (SELECT id FROM c)")
	check(start, 0, 1)
	count(t, d.DB, "SELECT COUNT(*) FROM audit_example", 0)
}

// TestPlayerBindingReadAudit 开发库首次绑定只认可已核准的三列查询，不能按前缀或去注释匹配。
func TestPlayerBindingReadAudit(t *testing.T) {
	const query = "SELECT @@server_uuid,DATABASE(),@@session.autocommit"
	if classify("Query", query, "db") != read {
		t.Error("玩家库绑定查询未计入已核准读取")
	}
	for _, other := range []string{
		strings.Replace(query, "@@session.autocommit", "@@global.autocommit", 1),
		query + ",@@version",
		query + "; SELECT 1",
		query + " /* binding */",
		"/* " + query + " */ SELECT 1",
	} {
		if classify("Query", other, "db") != denied {
			t.Errorf("误放行未核准的绑定查询 %s", other)
		}
	}
}

// TestSQLAudit 不依赖数据库的拒绝样本，覆盖未知语句、伪装写入和仅有连接的日志。
func TestSQLAudit(t *testing.T) {
	const basic = "SELECT COUNT(*) FROM audit_example"
	for _, q := range []string{
		"SELECT unknown_function()", "SELECT * FROM players FOR UPDATE", "SELECT 1 INTO @a", "SELECT 1 INTO OUTFILE 'x'",
		"WITH x AS (SELECT 1) UPDATE t SET id=1", basic + "; DELETE FROM t", basic + "; " + basic, basic + ";", "/*!50000 DELETE FROM t */",
		"SET GLOBAL read_only=0", "SET NAMES utf8mb4; UPDATE t SET x=2", "SELECT GET_LOCK('other',0)",
		"SET SESSION autocommit=1", "SET autocommit=0", bindingRead + "; COMMIT",
		strings.Replace(bindingRead, "@@session.autocommit", "@@global.autocommit", 1),
		"SELECT RELEASE_LOCK('other')", "SHOW CREATE TABLE `players`; DELETE FROM t", "DO 1", "CALL anything()",
	} {
		if classify("Query", q, "db") != denied {
			t.Errorf("错误放行 %s", q)
		}
	}
	for _, tc := range []struct {
		typ, q string
		want   auditKind
	}{
		{"Query", basic, read}, {"Execute", basic, read}, {"Prepare", basic, neutral}, {"Prepare", "UPDATE t SET id=1", denied},
		{"Query", bindingRead, read},
		{"Connect", "user@localhost on db using TCP/IP", neutral}, {"Init DB", "db", neutral}, {"Connect", "user@localhost on other using TCP/IP", denied},
		{"Query", "SET NAMES utf8mb4", neutral}, {"Query", "SELECT GET_LOCK(?,0)", denied}, {"Prepare", "SELECT GET_LOCK(?,0)", neutral},
		{"Unknown", basic, denied}, {"Execute", "SHOW CREATE TABLE `players`", read},
	} {
		if got := classify(tc.typ, tc.q, "db"); got != tc.want {
			t.Errorf("%s %s 分类=%d", tc.typ, tc.q, got)
		}
	}
}
