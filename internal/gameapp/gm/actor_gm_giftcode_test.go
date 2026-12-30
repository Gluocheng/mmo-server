package gm

import (
	"strings"
	"testing"

	gcruntime "github.com/example/mmo-server/gameconfig/pkg/runtime"
	"github.com/example/mmo-server/internal/code"
	"github.com/example/mmo-server/internal/gmauth"
	"github.com/example/mmo-server/internal/persistence"
	"github.com/example/mmo-server/internal/persistence/model"
	pb "github.com/example/mmo-server/internal/protocol"
)

// TestGMGiftActor 直接进入游戏服处理方法，覆盖中途撤权、版本变化和伪造角色，不能依赖 HTTP 放行。
func TestGMGiftActor(t *testing.T) {
	db := persistence.UseMemoryDBForTest(t)
	// 加载与兑换一致的运行配表，1001 每格 99 件，所在背包 32 格。
	if err := gcruntime.SeedDemoItems(t.Context(), db); err != nil {
		t.Fatal(err)
	}
	p := actorGMGiftCode{route: "isolated"}
	role := model.GMRole{Code: "custom_gift", Name: "礼包"}
	user := model.GMUser{ID: 777, Username: "manager", Role: role.Code, SessionVersion: 5}
	grant := model.GMRolePermission{RoleCode: role.Code, Perm: gmauth.PermGiftCodeManage}
	export := model.GMRolePermission{RoleCode: role.Code, Perm: gmauth.PermGiftCodeExport}
	for _, row := range []any{&role, &user, &grant} {
		if err := db.Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}
	a := &pb.GmOpsAccess{UserId: user.ID, Username: user.Username, Role: role.Code, Route: p.route, TargetId: strings.Repeat("d", 64)}
	r := &pb.GmGiftCodeCreateRequest{Access: a, SessionVersion: 5, RequestId: "gm:1191a4cb-89b8-4feb-85e1-000000000001", Name: "奖励", Count: 1, Items: []*pb.GmGiftCodeItem{{ItemId: 1001, Count: 1}}}
	out, c := p.create(r)
	if c != code.OK {
		t.Fatal(c)
	}
	// 旧礼包 RPC 只携带顶层非零版本。新 RPC 两处必须相同，显式 0 不得解释为缺省。
	zero := int64(0)
	a.SessionVersion = &zero
	if data, c := p.create(r); c != code.GmForbidden || data != nil {
		t.Fatal("冲突的内层版本取回了原回执", c)
	}
	a.SessionVersion = &user.SessionVersion
	if data, c := p.create(r); c != code.OK || data.GetBatchId() != out.BatchId || data.Codes[0].Code != out.Codes[0].Code {
		t.Fatal("非零版本未能原号重放", c)
	}
	id := out.BatchId
	batches := &pb.GmGiftCodeBatchListRequest{Access: a, SessionVersion: 5, Page: 1, PageSize: 20}
	list := &pb.GmGiftCodeListRequest{Access: a, SessionVersion: 5, Page: 1, PageSize: 20, BatchId: id}
	download := &pb.GmGiftCodeExportRequest{Access: a, SessionVersion: 5, BatchId: id}
	stop := &pb.GmGiftCodeDisableRequest{Access: a, SessionVersion: 5, BatchId: id, Reason: "停用", RequestId: "gm:1191a4cb-89b8-4feb-85e1-000000000002"}
	if _, c := p.batches(batches); c != code.OK {
		t.Fatal(c)
	}
	if _, c := p.codes(list); c != code.OK {
		t.Fatal(c)
	}
	if data, c := p.export(download); c != code.GmForbidden || data != nil {
		t.Fatal("管理权限越权导出", c)
	}
	a.Role = "admin"
	if data, c := p.create(r); c != code.GmForbidden || data != nil {
		t.Fatal(c)
	}
	a.Role = user.Role
	r.SessionVersion = 4
	if data, c := p.create(r); c != code.GmForbidden || data != nil {
		t.Fatal(c)
	}
	r.SessionVersion = 5
	a.TargetId = strings.Repeat("e", 64)
	if _, c := p.disable(stop); c != code.GmOperationConflict {
		t.Fatal(c)
	}
	a.TargetId = strings.Repeat("d", 64)
	if err := db.Delete(&grant).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&export).Error; err != nil {
		t.Fatal(err)
	}
	if data, c := p.create(r); c != code.GmForbidden || data != nil {
		t.Fatal("撤权后取回明码", c)
	}
	if _, c := p.disable(stop); c != code.GmForbidden {
		t.Fatal(c)
	}
	if _, c := p.codes(list); c != code.GmForbidden {
		t.Fatal(c)
	}
	if _, c := p.batches(batches); c != code.GmForbidden {
		t.Fatal(c)
	}
	if data, c := p.export(download); c != code.OK || data.Codes[0].Code != out.Codes[0].Code {
		t.Fatal(c)
	}
	if err := db.Model(&user).Update("disabled", true).Error; err != nil {
		t.Fatal(err)
	}
	if data, c := p.export(download); c != code.GmForbidden || data != nil {
		t.Fatal(c)
	}
}
