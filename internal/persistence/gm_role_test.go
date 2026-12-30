package persistence

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/example/mmo-server/internal/code"
	"github.com/example/mmo-server/internal/gmauth"
	"github.com/example/mmo-server/internal/gmmail"
	"github.com/example/mmo-server/internal/persistence/model"
	pb "github.com/example/mmo-server/internal/protocolpb/gen"
	"gorm.io/gorm"
)

// gmAccessFixture 运行真实开发迁移，账号、角色和权限均来自独立内存库。
func gmAccessFixture(t *testing.T) (*gorm.DB, GMSession, GMOpsAccess) {
	t.Helper()
	d := UseMemoryDBForTest(t)
	if err := d.Create(&[]model.GMUser{{ID: 1, Username: "root", Role: GMRoleAdmin}, {ID: 2, Username: "staff", Role: GMRoleOperator}}).Error; err != nil {
		t.Fatal(err)
	}
	return d, GMSession{UserID: 1, Username: "root", Role: GMRoleAdmin}, GMOpsAccess{UserID: 2, Username: "staff", Role: GMRoleOperator, TargetID: strings.Repeat("d", 64), Route: "isolated"}
}

// TestVerifyGMSessionUserIdentity 匹配用户编号与大小写敏感快照；拒绝时只可采信库内审计名。
func TestVerifyGMSessionUserIdentity(t *testing.T) {
	_, actor, _ := gmAccessFixture(t)
	for _, bad := range []*GMSession{nil, {}, {UserID: 1, Username: "ROOT", Role: GMRoleAdmin}, {UserID: 2, Username: "root", Role: GMRoleOperator}, {UserID: 1, Username: "root", Role: GMRoleOperator}, {UserID: 1, Username: "root", Role: "!"}, {UserID: 3, Username: "root", Role: GMRoleAdmin}} {
		if _, err := VerifyGMSessionUser(bad); !errors.Is(err, ErrGMSessionGone) {
			t.Errorf("未拒绝 %+v，错误 %v", bad, err)
		}
	}
	if u, err := VerifyGMSessionUser(&actor); err != nil || u.ID != 1 || u.Username != "root" {
		t.Fatalf("有效账号校验错误 %+v %v", u, err)
	}
}

// TestGMOpsAccessRecheck 在 HTTP 放行与 game 实际写入之间改变账号和权限，事务内必须重新判断。
func TestGMOpsAccessRecheck(t *testing.T) {
	d, actor, a := gmAccessFixture(t)
	ctx := t.Context()
	const perm = gmauth.PermPlayerRename
	verify := func(access GMOpsAccess, p string, want int32) {
		t.Helper()
		err := WithinTx(ctx, func(tc context.Context) error {
			return VerifyGMOpsAccess(tc, access, p, a.Route, a.TargetID)
		})
		if GMOpsAccessCode(err) != want {
			t.Fatalf("权限 %q 实际 %v 预期 %d", p, err, want)
		}
	}
	if err := VerifyGMOpsAccess(ctx, a, perm, a.Route, a.TargetID); !IsGMOpsUnverified(err) || GMOpsAccessCode(err) != code.GmSessionUnavailable {
		t.Fatalf("缺事务未拒绝 %v", err)
	}
	verify(a, perm, code.GmForbidden)
	admin := a
	admin.UserID, admin.Username, admin.Role = actor.UserID, actor.Username, actor.Role
	verify(admin, perm, code.OK)
	for _, bad := range []string{"", "unknown"} {
		verify(admin, bad, code.GmForbidden)
		if _, c := CheckGMOpsAccess(ctx, bad, admin); c != code.GmForbidden {
			t.Fatalf("非法权限 %q 未拒绝 %d", bad, c)
		}
	}
	mismatch := admin
	mismatch.Route = "other"
	verify(mismatch, perm, code.GmOperationConflict)
	mismatch.TargetID = "other"
	if id, c := CheckGMOpsAccess(ctx, perm, mismatch); id != a.TargetID || c != code.GmOperationConflict {
		t.Fatalf("目标不符 id=%s code=%d", id, c)
	}
	token := admin
	token.Token = true
	verify(token, perm, code.GmForbidden)
	if _, err := UpdateGMRole(ctx, actor, a.Role, "", []string{perm}, "授予改名"); err != nil {
		t.Fatal(err)
	}
	if id, c := CheckGMOpsAccess(ctx, perm, a); id != a.TargetID || c != code.OK {
		t.Fatalf("HTTP 前置核验失败 %s %d", id, c)
	}
	verify(a, perm, code.OK)
	if _, err := UpdateGMRole(ctx, actor, a.Role, "", nil, "收回"); err != nil {
		t.Fatal(err)
	}
	verify(a, perm, code.GmForbidden)
	if err := autoMigrateModels(d); err != nil {
		t.Fatal(err)
	}
	if got, err := LoadGMRolePermissions(ctx, a.Role); err != nil || len(got) != 0 {
		t.Fatalf("重启恢复了被移除的权限 %v %v", got, err)
	}
	if _, err := UpdateGMRole(ctx, actor, a.Role, "", []string{perm}, "授予"); err != nil {
		t.Fatal(err)
	}
	if err := SetGMUserDisabled(a.UserID, true); err != nil {
		t.Fatal(err)
	}
	verify(a, perm, code.GmForbidden)
	if err := SetGMUserDisabled(a.UserID, false); err != nil {
		t.Fatal(err)
	}
	// 曾被禁用的账号即使身份完全相同，旧版本 0 也不能通过任何一端。
	verify(a, perm, code.GmForbidden)
	if _, c := CheckGMOpsAccess(ctx, perm, a); c != code.GmForbidden {
		t.Fatalf("旧版本通过 HTTP 前置核验 %d", c)
	}
	a.SessionVersion = 1
	verify(a, perm, code.OK)
	if _, err := SetGMUserRole(ctx, actor, a.UserID, GMRoleAdmin, "晋升"); err != nil {
		t.Fatal(err)
	}
	verify(a, perm, code.GmForbidden)
	if _, err := SetGMUserRole(ctx, actor, a.UserID, GMRoleOperator, "复原"); err != nil {
		t.Fatal(err)
	}
	verify(a, perm, code.GmForbidden)
	a.SessionVersion = 3
	verify(a, perm, code.OK)
	if err := d.Where("code = ?", a.Role).Delete(&model.GMRole{}).Error; err != nil {
		t.Fatal(err)
	}
	verify(a, perm, code.GmForbidden)
	if got, err := LoadGMRolePermissions(ctx, a.Role); err != nil || len(got) != 0 {
		t.Fatalf("孤立权限行导致放行 %v %v", got, err)
	}
	if _, c := CheckGMOpsAccess(ctx, perm, a); c != code.GmForbidden {
		t.Fatal("孤立权限行通过 HTTP 复核", c)
	}
	if err := d.Migrator().DropTable(&model.GMRole{}); err != nil {
		t.Fatal(err)
	}
	verify(admin, perm, code.GmSessionUnavailable)
	if _, c := CheckGMOpsAccess(ctx, perm, a); c != code.GmSessionUnavailable {
		t.Fatal("角色表故障映射错误", c)
	}
}

// TestResolveGMOpsTarget 验证即使 HTTP 已有身份快照，目标查询仍须在事务内复核账号、授权与真实连接。
func TestResolveGMOpsTarget(t *testing.T) {
	d, actor, a := gmAccessFixture(t)
	staff := GMSession{UserID: a.UserID, Username: a.Username, Role: a.Role}
	check := func(sess GMSession, want string, status int32) {
		t.Helper()
		if id, c := ResolveGMOpsTarget(t.Context(), sess); id != want || c != status {
			t.Fatalf("目标查询得到 %q/%d，预期 %q/%d", id, c, want, status)
		}
	}
	check(actor, a.TargetID, code.OK)
	check(staff, "", code.GmForbidden)
	if _, err := UpdateGMRole(t.Context(), actor, staff.Role, "", []string{gmauth.PermSwitchWrite}, "开关管理"); err != nil {
		t.Fatal(err)
	}
	check(staff, a.TargetID, code.OK)
	if err := SetGMUserDisabled(staff.UserID, true); err != nil {
		t.Fatal(err)
	}
	check(staff, "", code.GmForbidden)
	if err := d.Model(&model.GMUser{}).Where("id = ?", staff.UserID).Updates(map[string]any{"disabled": false, "role": GMRoleAdmin}).Error; err != nil {
		t.Fatal(err)
	}
	check(staff, "", code.GmForbidden)

	// 仅关闭本进程 SQLite 的目标替身，保持数据库连接不变。没有可核实的玩家库时绝不返回或接受自报目标。
	memoryTest = false
	defer func() { memoryTest = true }()
	check(actor, "", code.GmSessionUnavailable)
	a.UserID, a.Username, a.Role = actor.UserID, actor.Username, actor.Role
	if id, c := CheckGMOpsAccess(t.Context(), gmauth.PermPlayerRename, a); id != "" || c != code.GmSessionUnavailable {
		t.Fatalf("目标不可核验时写入校验得到 %q/%d", id, c)
	}
}

// TestGMAdminWriteAtomic 伪造或过期的管理员不得写入，审计失败时角色、权限、用户绑定均回滚。
func TestGMAdminWriteAtomic(t *testing.T) {
	d, actor, a := gmAccessFixture(t)
	ctx := t.Context()
	for _, s := range []GMSession{{UserID: a.UserID, Username: a.Username, Role: GMRoleAdmin}, {UserID: 1, Username: "other", Role: GMRoleAdmin}, {UserID: 1, Username: "root", Role: GMRoleOperator}} {
		if _, err := CreateGMRole(ctx, s, "test_role", "测试", nil, "新建"); !errors.Is(err, ErrGMRoleForbidden) {
			t.Fatalf("伪造身份放行 %+v %v", s, err)
		}
	}
	if err := d.Migrator().DropTable(&model.GMOpLog{}); err != nil {
		t.Fatal(err)
	}
	if _, err := CreateGMRole(ctx, actor, "test_role", "测试", []string{gmauth.PermAuthMe}, "新建"); err == nil {
		t.Fatal("缺少审计仍创建角色")
	}
	if ok, err := GMRoleExists(ctx, "test_role"); err != nil || ok {
		t.Fatal("角色未回滚", err)
	}
	if _, err := UpdateGMRole(ctx, actor, a.Role, "", nil, "清空"); err == nil {
		t.Fatal("缺少审计仍改权限")
	}
	if perms, err := LoadGMRolePermissions(ctx, a.Role); err != nil || len(perms) != len(gmauth.OperatorDefaultPermissions()) {
		t.Fatal("权限未回滚", err)
	}
	if _, err := SetGMUserRole(ctx, actor, a.UserID, GMRoleAdmin, "升级"); err == nil {
		t.Fatal("缺少审计仍改角色")
	}
	if err := SetGMUserDisabledAs(ctx, actor, a.UserID, true, "停用"); err == nil {
		t.Fatal("缺少审计仍停用账号")
	}
	if err := SetGMUserPasswordAs(ctx, actor, a.UserID, "rejected-pass-001", "轮换"); err == nil {
		t.Fatal("缺少审计仍改密")
	}
	var user model.GMUser
	if err := d.First(&user, a.UserID).Error; err != nil || user.Disabled || user.PasswordHash != "" || user.SessionVersion != 0 || user.Role != a.Role {
		t.Fatal("账号字段和会话版本未一起回滚", err)
	}
	if _, err := VerifyGMSessionUser(&GMSession{UserID: a.UserID, Username: a.Username, Role: a.Role}); err != nil {
		t.Fatal("用户改绑未回滚", err)
	}
}

// TestGMAdminSnapshotCannotRevive 用第二个管理员在请求认证与写事务之间改绑再还原，第一个管理员的在途快照必须被拒绝。
func TestGMAdminSnapshotCannotRevive(t *testing.T) {
	_, actor, a := gmAccessFixture(t)
	ctx := t.Context()
	if _, err := VerifyGMSessionUser(&actor); err != nil {
		t.Fatal(err)
	}
	if _, err := SetGMUserRole(ctx, actor, a.UserID, GMRoleAdmin, "备用"); err != nil {
		t.Fatal(err)
	}
	other := GMSession{UserID: a.UserID, Username: a.Username, Role: GMRoleAdmin, SessionVersion: 1}
	for _, role := range []string{GMRoleOperator, GMRoleAdmin} {
		if _, err := SetGMUserRole(ctx, other, actor.UserID, role, "轮换"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := CreateGMRole(ctx, actor, "test_role", "测试", nil, "旧快照"); !errors.Is(err, ErrGMRoleForbidden) {
		t.Fatal("旧会话通过管理员事务复核", err)
	}
	if id, c := ResolveGMOpsTarget(ctx, actor); id != "" || c != code.GmForbidden {
		t.Fatal("旧会话仍可获取目标", c)
	}
	actor.SessionVersion = 2
	if _, err := CreateGMRole(ctx, actor, "test_role", "测试", nil, "新快照"); err != nil {
		t.Fatal(err)
	}
}

// TestLastAdminConcurrentChange 从两个入口同时提交降级和禁用。SQLite 单连接用于共享内存库，不模拟 InnoDB 行锁。
func TestLastAdminConcurrentChange(t *testing.T) {
	d, actor, a := gmAccessFixture(t)
	pool, err := d.DB()
	if err != nil {
		t.Fatal(err)
	}
	pool.SetMaxOpenConns(1)
	if _, err := SetGMUserRole(t.Context(), actor, a.UserID, GMRoleAdmin, "备用"); err != nil {
		t.Fatal(err)
	}
	start := make(chan struct{})
	results := make(chan error, 2)
	go func() { <-start; results <- SetGMUserDisabled(a.UserID, true) }()
	go func() {
		<-start
		_, err := SetGMUserRole(t.Context(), actor, actor.UserID, GMRoleOperator, "交接")
		results <- err
	}()
	close(start)
	x, y := <-results, <-results
	if !((x == nil && errors.Is(y, ErrGMLastAdmin)) || (y == nil && errors.Is(x, ErrGMLastAdmin))) {
		t.Fatalf("并发保护失败 %v %v", x, y)
	}
	var n int64
	if err := d.Model(&model.GMUser{}).Where("role = ? AND disabled = ?", GMRoleAdmin, false).Count(&n).Error; err != nil || n != 1 {
		t.Fatal("启用管理员数量", n, err)
	}
}

// TestMailRolePermissionRecheck 自定义角色逐次替换权限，邮件在两个事务入口均需使用相同的操作映射。
func TestMailRolePermissionRecheck(t *testing.T) {
	_, actor, a := gmAccessFixture(t)
	ctx := t.Context()
	if _, err := CreateGMRole(ctx, actor, "support", "客服", nil, "新建"); err != nil {
		t.Fatal(err)
	}
	if _, err := SetGMUserRole(ctx, actor, a.UserID, "support", "改绑"); err != nil {
		t.Fatal(err)
	}
	mail := gmmail.Access{UserID: a.UserID, Username: a.Username, Role: "support", TargetID: a.TargetID, Route: a.Route}
	for op, perm := range map[string]string{"context": gmauth.PermMailContext, "send": gmauth.PermMailSend, "send-all": gmauth.PermMailSendAll, "resume": gmauth.PermMailResume, "job": gmauth.PermMailRead, "claims": gmauth.PermMailRead, "list": gmauth.PermMailRead} {
		if _, err := UpdateGMRole(ctx, actor, mail.Role, "", []string{perm}, "临时授权"); err != nil {
			t.Fatal(err)
		}
		if _, c := CheckMailAccess(ctx, op, mail); c != code.OK {
			t.Fatal(op, c)
		}
		if _, err := UpdateGMRole(ctx, actor, mail.Role, "", nil, "撤权"); err != nil {
			t.Fatal(err)
		}
		err := mailOperationTx(ctx, op, &mail, func(context.Context) error { t.Fatal("撤权后仍执行", op); return nil })
		if mailAccessCode(err) != code.GmForbidden {
			t.Fatal(op, err)
		}
	}
}

// TestNamedPlayerRequiresBothReadPermissions 在 GM 放行和 game 查询之间分别撤销两项权限，避免单项授权漏查。
func TestNamedPlayerRequiresBothReadPermissions(t *testing.T) {
	d, actor, a := gmAccessFixture(t)
	if err := d.Create(&model.Player{PlayerID: 19, UID: 11, Name: "测试"}).Error; err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	mail := gmmail.Access{UserID: a.UserID, Username: a.Username, Role: a.Role, TargetID: a.TargetID, Route: a.Route}
	check := func(want int32) {
		t.Helper()
		out, c := ManageMail(ctx, "player", mail, &pb.GmPlayerQueryRequest{PlayerId: 19}, nil)
		if c != want || (out != nil) != (want == code.OK) {
			t.Fatalf("按编号查询得到 %d，预期 %d", c, want)
		}
	}
	both := []string{gmauth.PermMailRead, gmauth.PermPlayerRead}
	for _, keep := range both {
		if _, err := UpdateGMRole(ctx, actor, a.Role, "", both, "允许核对"); err != nil {
			t.Fatal(err)
		}
		check(code.OK)
		if _, c := CheckMailAccess(ctx, "player", mail); c != code.OK {
			t.Fatal(c)
		}
		if _, err := UpdateGMRole(ctx, actor, a.Role, "", []string{keep}, "收回其中一项"); err != nil {
			t.Fatal(err)
		}
		check(code.GmForbidden)
		if _, c := CheckMailAccess(ctx, "player", mail); c != code.GmForbidden {
			t.Fatalf("单独保留 %s 仍允许按编号查询", keep)
		}
	}
}
