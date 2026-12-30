package main

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/example/mmo-server/internal/gmauth"
	p "github.com/example/mmo-server/internal/persistence"
	"github.com/example/mmo-server/internal/persistence/model"
	"gorm.io/gorm"
)

// TestOpsSQLite 仅用项目注入的内存 SQLite。回执用例验证真实表约束和事务边界，
// 不把直接写入模型算作改名、背包等业务处理器的幂等或故障验收。
func TestOpsSQLite(t *testing.T) {
	memory := func(t *testing.T) *gorm.DB {
		t.Helper()
		db := p.UseMemoryDBForTest(t)
		pool, err := db.DB()
		if err != nil {
			t.Fatal(err)
		}
		pool.SetMaxOpenConns(1)
		t.Cleanup(func() { _ = pool.Close() })
		return db
	}
	t.Run("permissions", func(t *testing.T) { sqlitePermissions(t, memory(t)) })
	t.Run("transaction", func(t *testing.T) { sqliteAccess(t, memory(t)) })
	t.Run("receipt", func(t *testing.T) {
		db := memory(t)
		r := model.GMOpsReceipt{RequestID: "req1", AuditID: 1, OperatorUsername: "fixture", Op: "player.rename", ParamsHash: "hash", Response: "{}"}
		if err := db.Create(&r).Error; err != nil {
			t.Fatal(err)
		}
		for _, reuse := range []string{"request_id", "audit_id"} {
			copy := r
			if reuse == "request_id" {
				copy.AuditID++
			} else {
				copy.RequestID = "req2"
			}
			err := db.Create(&copy).Error
			if err == nil || !strings.Contains(err.Error(), "UNIQUE constraint failed: gm_ops_receipts."+reuse) {
				t.Fatalf("未命中 %s 唯一约束", reuse)
			}
		}
	})
	t.Run("rollback", func(t *testing.T) {
		pool, err := memory(t).DB()
		if err != nil {
			t.Fatal(err)
		}
		stop := errors.New("模拟业务中止")
		err = p.WithinTx(t.Context(), func(ctx context.Context) error {
			tx := p.DBFromContext(ctx)
			audit := model.GMOpLog{Operator: "fixture", Action: "player.rename"}
			if err := tx.Create(&audit).Error; err != nil {
				return err
			}
			if err := tx.Create(&model.GMOpsReceipt{RequestID: "abort", AuditID: audit.ID, OperatorUsername: "fixture", Op: audit.Action, ParamsHash: "hash", Response: "{}"}).Error; err != nil {
				return err
			}
			return stop
		})
		if !errors.Is(err, stop) {
			t.Fatalf("未到达回滚点：%v", err)
		}
		for _, q := range []string{"SELECT COUNT(*) FROM gm_ops_logs", "SELECT COUNT(*) FROM gm_ops_receipts WHERE request_id='abort'"} {
			var n int
			if err := pool.QueryRow(q).Scan(&n); err != nil || n != 0 {
				t.Fatal("事务回滚后审计或回执残留")
			}
		}
	})
}

// sqlitePermissions 使用独立的预期矩阵校验模板、自动建表种子与运行时权限，不能拿待测目录自比。
func sqlitePermissions(t *testing.T, db *gorm.DB) {
	legacy := "gm.me gm.config.read gm.config.reload gm.account.read gm.player.read gm.bag.read gm.world.online gm.time.read gm.time.write gm.maintenance.read gm.maintenance.write gm.bag.grant gm.bag.deduct gm.player.kick gm.account.ban gm.account.unban gm.account.mute gm.account.unmute gm.world.notice gm.audit.read mail.read"
	operator := legacy + " mail.context mail.send account.devices.read ops.switch.read"
	check := func(role string, got []string, expected string) {
		t.Helper()
		want := strings.Fields(expected)
		slices.Sort(want)
		slices.Sort(got)
		if !slices.Equal(got, want) {
			t.Errorf("%s 权限不符，实际 %v，预期 %v", role, got, want)
		}
	}
	check("token", gmauth.TokenPermissions(), legacy)
	check("operator", gmauth.OperatorDefaultPermissions(), operator)
	roles := []string{}
	if err := db.Table("gm_roles").Where("is_builtin=1").Order("code").Pluck("code", &roles).Error; err != nil || !slices.Equal(roles, []string{"admin", "operator"}) {
		t.Fatal("开发建表缺少内置角色")
	}
	for _, role := range []string{"operator", "admin"} {
		perms, err := p.LoadGMRolePermissions(t.Context(), role)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for perm := range perms {
			got = append(got, perm)
		}
		if role == "admin" {
			if !slices.Contains(got, "account.devices.ip") || !slices.Contains(got, "player.rename") {
				t.Fatal("admin 缺失敏感权限")
			}
			check(role, got, strings.Join(gmauth.All(), " "))
		} else {
			check(role, got, operator)
		}
	}
}

// sqliteAccess 直接调用生产事务内鉴权，使用相同身份验证授予、实时撤权及角色变更。
func sqliteAccess(t *testing.T, db *gorm.DB) {
	const perm = "account.devices.ip"
	a := p.GMOpsAccess{UserID: 41, Username: "fixture", Role: "custom", Route: "route", TargetID: strings.Repeat("a", 64)}
	exec := func(q string, args ...any) {
		t.Helper()
		if e := db.Exec(q, args...).Error; e != nil {
			t.Fatal(e)
		}
	}
	exec("INSERT INTO gm_users(id,username,password_hash,role) VALUES(41,'fixture','unused','custom')")
	exec("INSERT INTO gm_roles(code,name) VALUES('custom','查看设备')")
	if err := p.VerifyGMOpsAccess(t.Context(), a, perm, a.Route, a.TargetID); !p.IsGMOpsUnverified(err) {
		t.Fatal("事务外复核未拒绝")
	}
	check := func(subject p.GMOpsAccess, code int32) {
		t.Helper()
		err := p.WithinTx(t.Context(), func(ctx context.Context) error { return p.VerifyGMOpsAccess(ctx, subject, perm, a.Route, a.TargetID) })
		if got := p.GMOpsAccessCode(err); got != code {
			t.Fatalf("事务内鉴权码 %d，预期 %d", got, code)
		}
	}
	check(a, 40032)
	exec("INSERT INTO gm_role_permissions(role_code,perm) VALUES('custom',?)", perm)
	check(a, 0)
	bad := a
	bad.Token = true
	check(bad, 40032)
	bad = a
	bad.TargetID = strings.Repeat("b", 64)
	check(bad, 40082)
	exec("DELETE FROM gm_role_permissions WHERE role_code='custom'")
	check(a, 40032)
	exec("INSERT INTO gm_role_permissions(role_code,perm) VALUES('custom',?)", perm)
	exec("UPDATE gm_users SET role='admin' WHERE id=41")
	check(a, 40032)
	exec("UPDATE gm_users SET role='custom',disabled=1 WHERE id=41")
	check(a, 40032)
	exec("UPDATE gm_users SET disabled=0 WHERE id=41")
	check(a, 0)
	exec("DELETE FROM gm_roles WHERE code='custom'")
	check(a, 40032)
}
