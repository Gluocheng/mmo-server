package gm

import (
	"strings"
	"testing"

	"github.com/example/mmo-server/internal/code"
	"github.com/example/mmo-server/internal/gmauth"
	"github.com/example/mmo-server/internal/persistence"
	"github.com/example/mmo-server/internal/persistence/model"
	pb "github.com/example/mmo-server/internal/protocolpb/gen"
	"google.golang.org/protobuf/proto"
)

// TestOpsSwitchActorPermissions 直接进入真实处理函数，验证 game 不依赖 HTTP 预先鉴权。
func TestOpsSwitchActorPermissions(t *testing.T) {
	db := persistence.UseMemoryDBForTest(t)
	persistence.UseOpsSwitchKeysForTest(t, "spring")
	p := actorGMOpsSwitch{route: "isolated"}
	role := model.GMRole{Code: "ops_switch", Name: "开关单权限"}
	user := model.GMUser{ID: 13, Username: "writer", Role: role.Code}
	write := model.GMRolePermission{RoleCode: role.Code, Perm: gmauth.PermSwitchWrite}
	read := model.GMRolePermission{RoleCode: role.Code, Perm: gmauth.PermSwitchRead}
	for _, row := range []any{&role, &user, &write} {
		if err := db.Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}
	a := &pb.GmOpsAccess{UserId: user.ID, Username: user.Username, Role: role.Code, Route: p.route}
	list := &pb.GmOpsSwitchListRequest{Access: a}
	get := &pb.GmOpsSwitchGetRequest{Key: "spring", Access: a}
	set := &pb.GmOpsSwitchSetRequest{Key: get.Key, Reason: "活动上线", Enabled: true, RequestId: "gm:00000000-0000-4000-8000-000000000001", Access: proto.Clone(a).(*pb.GmOpsAccess)}
	a.TargetId = strings.Repeat("d", 64)
	if _, c := p.listCluster(list); c != code.GmForbidden {
		t.Fatalf("write-only list=%d", c)
	}
	if _, c := p.getCluster(get); c != code.GmForbidden {
		t.Fatalf("write-only get=%d", c)
	}
	if _, c := p.setCluster(set); c != code.GmOperationConflict {
		t.Fatalf("missing target=%d", c)
	}
	set.Access.TargetId = strings.Repeat("d", 64)
	for _, tc := range []struct {
		modify func(*pb.GmOpsAccess)
		want   int32
	}{
		{func(a *pb.GmOpsAccess) { a.TargetId = strings.Repeat("e", 64) }, code.GmOperationConflict},
		{func(a *pb.GmOpsAccess) { a.Route = "wrong" }, code.GmOperationConflict},
		{func(a *pb.GmOpsAccess) { a.Username = "other" }, code.GmForbidden},
		{func(a *pb.GmOpsAccess) { a.Role = "admin" }, code.GmForbidden},
		{func(a *pb.GmOpsAccess) { a.UserId = 0 }, code.GmForbidden},
	} {
		altered := proto.Clone(set).(*pb.GmOpsSwitchSetRequest)
		tc.modify(altered.Access)
		if _, c := p.setCluster(altered); c != tc.want {
			t.Fatalf("altered=%d want=%d", c, tc.want)
		}
	}
	if out, c := p.setCluster(set); c != code.OK || out.Version != 1 || !out.Effective {
		t.Fatalf("set=%v %d", out, c)
	}
	if err := db.Delete(&write).Error; err != nil {
		t.Fatal(err)
	}
	if _, c := p.setCluster(set); c != code.GmForbidden {
		t.Fatalf("revoked replay=%d", c)
	}
	if err := db.Create(&read).Error; err != nil {
		t.Fatal(err)
	}
	if out, c := p.listCluster(list); c != code.OK || len(out.List) != 1 || out.List[0].Key != get.Key {
		t.Fatalf("read-only list=%v %d", out, c)
	}
	if out, c := p.getCluster(get); c != code.OK || !out.Effective {
		t.Fatalf("read-only get=%v %d", out, c)
	}
	if _, c := p.setCluster(set); c != code.GmForbidden {
		t.Fatalf("read-only set=%d", c)
	}
	// 同路由同名账号也不能读取另一玩家库的开关键名、更新人或原因。
	for _, target := range []string{"", strings.Repeat("e", 64)} {
		a.TargetId = target
		if out, c := p.listCluster(list); c != code.GmOperationConflict || out != nil {
			t.Errorf("异库列表未拒绝 code=%d", c)
		}
		if out, c := p.getCluster(get); c != code.GmOperationConflict || out != nil {
			t.Errorf("异库单项未拒绝 code=%d", c)
		}
	}
	a.TargetId = set.Access.TargetId
	a.Route = "stale"
	if _, c := p.getCluster(get); c != code.GmOperationConflict {
		t.Fatalf("stale route=%d", c)
	}
	a.Route = p.route
	get.Key = "other"
	if _, c := p.getCluster(get); c != code.GmBadRequest {
		t.Fatalf("unknown=%d", c)
	}
	if err := db.Model(&user).Update("disabled", true).Error; err != nil {
		t.Fatal(err)
	}
	if _, c := p.listCluster(list); c != code.GmForbidden {
		t.Fatalf("disabled=%d", c)
	}
}
