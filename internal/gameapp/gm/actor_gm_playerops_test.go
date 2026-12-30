package gm

import (
	"strings"
	"testing"

	"github.com/example/mmo-server/internal/code"
	"github.com/example/mmo-server/internal/gameapp/world"
	"github.com/example/mmo-server/internal/persistence"
	"github.com/example/mmo-server/internal/persistence/model"
	"github.com/example/mmo-server/internal/protocol"
)

// TestGMRenameOnline 模拟上线和离线。重复同号、旧路由以及离线改名都不能误踢。
func TestGMRenameOnline(t *testing.T) {
	db := persistence.UseMemoryDBForTest(t)
	name := "旧名"
	if err := db.Create(&model.Player{UID: 777, PlayerID: 123, Name: name, ActiveName: &name}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.GMUser{ID: 1, Username: "ops", Role: "admin"}).Error; err != nil {
		t.Fatal(err)
	}
	target := strings.Repeat("d", 64)
	req := &protocol.GmPlayerRenameRequest{
		Access:   &protocol.GmOpsAccess{UserId: 1, Username: "ops", Role: "admin", TargetId: target, Route: "test"},
		PlayerId: 123, NewName: "离线改名", Reason: "测试", RequestId: target + ":aaaa1111-1111-1111-1111-111111111111",
	}
	kicks := 0
	kick := func(uid int64) {
		if uid != 777 {
			t.Fatal(uid)
		}
		kicks++
	}
	world.Leave(777)
	if _, c := renamePlayer("test", req, kick); c != code.OK || kicks != 0 {
		t.Fatal(c, kicks)
	}
	world.Enter(777, "gate-1.user", 1)
	defer world.Leave(777)
	if _, c := renamePlayer("test", req, kick); c != code.OK || kicks != 0 {
		t.Fatal(c, kicks)
	}
	req.RequestId = target + ":bbbb1111-1111-1111-1111-111111111111"
	req.NewName = "在线改名"
	if _, c := renamePlayer("mismatch", req, kick); c != code.GmOperationConflict || kicks != 0 {
		t.Fatal(c, kicks)
	}
	for range 2 {
		if _, c := renamePlayer("test", req, kick); c != code.OK || kicks != 1 {
			t.Fatal(c, kicks)
		}
	}
}
