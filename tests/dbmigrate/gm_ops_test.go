package main

import (
	"errors"
	"slices"
	"testing"

	"github.com/example/mmo-server/internal/gmauth"
	"github.com/go-sql-driver/mysql"
)

// checkGMSeeds 对照权限目录逐项检查，禁止为 admin 落行或为 operator 多授、少授权限。
func checkGMSeeds(t *testing.T, d *database) {
	t.Helper()
	count(t, d.DB, "SELECT COUNT(*) FROM gm_roles", 2)
	count(t, d.DB, `SELECT COUNT(*) FROM gm_roles WHERE is_builtin=1 AND BINARY updated_by='system'
 AND created_at IS NOT NULL AND updated_at IS NOT NULL
 AND ((BINARY code='admin' AND BINARY name='管理员') OR (BINARY code='operator' AND BINARY name='运营'))`, 2)
	want := gmauth.OperatorDefaultPermissions()
	count(t, d.DB, "SELECT COUNT(*) FROM gm_role_permissions", len(want))
	rs, err := d.Query("SELECT perm FROM gm_role_permissions WHERE BINARY role_code='operator' AND created_at IS NOT NULL ORDER BY BINARY perm")
	must(t, err)
	defer rs.Close()
	var got []string
	for rs.Next() {
		var perm string
		must(t, rs.Scan(&perm))
		got = append(got, perm)
	}
	must(t, rs.Err())
	if !slices.Equal(got, want) {
		t.Fatalf("operator 权限与代码目录不符，实际 %v，预期 %v", got, want)
	}
	t.Logf("内置角色 2 个，admin 无权限行，operator 权限 %d 项", len(got))
}

// checkGMUpgrade 用不同发布号从已登记的 000001 前推，验证历史数据和运营人员后续调整均能保留。
func checkGMUpgrade(t *testing.T, d *database, cli string, before snapshot) {
	t.Helper()
	r := newRun(t, d, cli, true)
	const accounts = "SELECT uid,nickname,password,banned,ban_reason,banned_until,muted,mute_reason,muted_until,created_at FROM accounts"
	const gmUsers = "SELECT id,username,password_hash,display_name,role,disabled,created_at FROM gm_users"
	users, players := rowsOf(t, d.DB, gmUsers), rowsOf(t, d.DB, accounts)
	first := rowsOf(t, d.DB, "SELECT * FROM mmo_schema_history WHERE version=1")
	r.check(t, 0, true, "verify", "-against=current")
	r.reject(t, 3, diagnostic{"state_mismatch", "state"}, "verify", "-against=target")
	r.check(t, 0, false, "up")
	checkMetadata(t, d, 2, "baseline")
	r.check(t, 0, true, "verify", "-against=target")
	if !slices.Equal(first, rowsOf(t, d.DB, "SELECT * FROM mmo_schema_history WHERE version=1")) {
		t.Fatal("升级改写了 000001 历史")
	}
	var release string
	must(t, d.QueryRow("SELECT release_id FROM mmo_schema_history WHERE version=2").Scan(&release))
	if release != r.release["release_id"] {
		t.Fatal("000002 未记录实际发布号")
	}
	if !slices.Equal(players, rowsOf(t, d.DB, accounts)) || !slices.Equal(users, rowsOf(t, d.DB, gmUsers)) {
		t.Fatal("账号或 GM 用户的原有字段被改写")
	}
	count(t, d.DB, "SELECT COUNT(*) FROM accounts WHERE password_changed_at=0", len(players))
	count(t, d.DB, "SELECT COUNT(*) FROM gm_users WHERE session_version=0", len(users))
	// 旧库另外 17 张表的建表语句和完整行集必须逐字相同。
	after := snapshotOf(t, d, true, false)
	for name, want := range before {
		if name != "accounts" && name != "gm_users" && after[name] != want {
			t.Fatalf("升级改写了原有对象 %s", name)
		}
	}
	checkGMSeeds(t, d)
	checkGMUniqueKeys(t, d)
	// 同一发布单、另一发布单重复 up 都不得重置模板，包含运营人员主动清空权限的情况。
	execSQL(t, d.DB, "UPDATE gm_roles SET name='值班运营',updated_by='manager' WHERE code='operator'")
	execSQL(t, d.DB, "DELETE FROM gm_role_permissions WHERE role_code='operator'")
	execSQL(t, d.DB, "INSERT INTO gm_roles(code,name,updated_by) VALUES('custom','自定义','manager')")
	execSQL(t, d.DB, "INSERT INTO gm_role_permissions(role_code,perm) VALUES('custom',?)", gmauth.PermAuthMe)
	r.check(t, 0, true, "up")
	newRun(t, d, cli, true).check(t, 0, true, "up")
	t.Log("000001 升至 000002，账号、GM 用户与原表数据保留，重复执行未写入或恢复被删除的权限")
}

// checkGMUniqueKeys 通过真实冲突验证唯一约束。只认可 MySQL 重复键错误，排除其他 SQL 失败。
func checkGMUniqueKeys(t *testing.T, d *database) {
	t.Helper()
	tx, err := d.Begin()
	must(t, err)
	defer tx.Rollback()
	for _, q := range []string{
		"INSERT INTO gm_roles(code,name) VALUES('admin','重复角色')",
		"INSERT INTO gm_role_permissions(role_code,perm) VALUES('operator','gm.me')",
		"INSERT INTO gift_code_items(code_id,item_id,count) VALUES(1,2,3),(1,2,4)",
		"INSERT INTO gift_codes(batch_id,code,status) VALUES(1,'TEST','active'),(2,'TEST','active')",
		`INSERT INTO gift_code_redemptions(code_id,uid,player_id,request_id,mail_id,player_mail_id)
 VALUES(1,2,3,'first',4,5),(1,2,6,'second',7,8)`,
		`INSERT INTO gift_code_redemptions(code_id,uid,player_id,request_id,mail_id,player_mail_id)
 VALUES(1,2,3,'same',4,5),(2,3,6,'same',7,8)`,
		`INSERT INTO gm_ops_receipts(request_id,operator_username,op,params_hash,response,audit_id)
 VALUES('a','test','rename','x','{}',1),('b','test','rename','y','{}',1)`,
	} {
		_, err := tx.Exec(q)
		var sqlErr *mysql.MySQLError
		if !errors.As(err, &sqlErr) || sqlErr.Number != 1062 {
			t.Fatalf("唯一约束未返回 1062，语句 %s，错误 %v", q, err)
		}
	}
}
