package giftcode

import (
	"context"
	"errors"
	"testing"

	cproto "github.com/cherry-game/cherry/net/proto"
	gcruntime "github.com/example/mmo-server/gameconfig/pkg/runtime"
	"github.com/example/mmo-server/internal/code"
	"github.com/example/mmo-server/internal/gameapp/world"
	"github.com/example/mmo-server/internal/persistence"
	"github.com/example/mmo-server/internal/persistence/model"
	"github.com/example/mmo-server/internal/protocol"
	"github.com/example/mmo-server/internal/sessionkey"
	"github.com/google/uuid"
	"google.golang.org/protobuf/proto"
)

// TestGiftRedeemSession 网关绑定、当前角色、子 Actor 和在线路径都必须匹配。
func TestGiftRedeemSession(t *testing.T) {
	s := &cproto.Session{AgentPath: "gate-1.user", Data: map[string]string{}}
	t.Cleanup(func() { world.Leave(51) })
	reject := func(session *cproto.Session, actor string) {
		t.Helper()
		r := &protocol.GiftCodeRedeemRequest{PlayerId: 7, Code: "GC-0123456789ABCDEF", RequestId: "51:" + uuid.NewString()}
		out, c := redeemOnline(session, actor, r, nil)
		if c != code.PlayerNotFound || out != nil || r.Code != "" {
			t.Fatal("未通过会话校验的请求不能进入兑换", c)
		}
	}
	reject(nil, "51")
	reject(s, "0")
	s.Uid = 51
	reject(s, "51")
	s.Data[sessionkey.PlayerID] = "7"
	reject(s, "51")
	world.Enter(s.Uid, s.AgentPath, world.DefaultSceneID)
	reject(s, "52")
	s.Data[sessionkey.PlayerID] = "8"
	reject(s, "51")
	s.Data[sessionkey.PlayerID] = "7"
	s.AgentPath = "gate-2.user"
	reject(s, "51")
}

// TestGiftRedeemInbox 验证满包时只投递邮件，提交后断线仍可在下次进场腾出空间再领取一次。
func TestGiftRedeemInbox(t *testing.T) {
	ctx := context.Background()
	db := persistence.UseMemoryDBForTest(t)
	persistence.UseRedisForTest(t)
	if err := gcruntime.SeedDemoItems(ctx, db); err != nil {
		t.Fatal(err)
	}
	inventory := make([]model.InventoryItem, 32)
	for i := range inventory {
		inventory[i] = model.InventoryItem{PlayerID: 7, BagType: 2, Slot: int32(i), ItemID: 1001, Count: 99}
	}
	const gift = "GC-0123456789ABCDEF"
	for _, row := range []any{
		&model.Player{PlayerID: 7, UID: 51, Name: "甲"},
		&model.GiftCodeBatch{ID: 2, Status: "active", Name: "测试"},
		&model.GiftCode{ID: 1, BatchID: 2, Code: gift, Status: "active", MaxRedemptions: 1},
		&model.GiftCodeItem{CodeID: 1, ItemID: 1001, Count: 2},
		&inventory,
	} {
		if err := db.Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}
	s := &cproto.Session{Uid: 51, AgentPath: "gate-1.user", Data: map[string]string{sessionkey.PlayerID: "7"}}
	world.Enter(s.Uid, s.AgentPath, world.DefaultSceneID)
	t.Cleanup(func() { world.Leave(s.Uid) })
	raw, err := proto.Marshal(&protocol.GiftCodeRedeemRequest{PlayerId: 7, Code: gift, RequestId: "51:" + uuid.NewString()})
	if err != nil {
		t.Fatal(err)
	}
	var req protocol.GiftCodeRedeemRequest
	if err := proto.Unmarshal(raw, &req); err != nil {
		t.Fatal(err)
	}
	var push persistence.GMMailNotification
	out, c := redeemOnline(s, "51", &req, func(n persistence.GMMailNotification) {
		world.Leave(s.Uid)
		push = n
	})
	if c != code.OK || req.Code != "" || out.GetPlayerMailId() == 0 || push != (persistence.GMMailNotification{UID: 51, PlayerID: 7, PlayerMailID: out.PlayerMailId}) {
		t.Fatal(c, out, push)
	}
	if _, ok := world.AgentPath(s.Uid); ok {
		t.Fatal("离线场景未生效")
	}
	list, err := persistence.ListMail(ctx, 7, 0, 0)
	if err != nil || len(list.Mails) != 1 || list.Mails[0].Id != out.PlayerMailId || len(list.Mails[0].Items) != 1 || list.Mails[0].Items[0].ItemId != 1001 || list.Mails[0].Items[0].Count != 2 {
		t.Fatal(list, err)
	}
	world.Enter(s.Uid, s.AgentPath, world.DefaultSceneID)
	claim := func() error {
		return persistence.ClaimMail(ctx, 7, out.PlayerMailId, func(tc context.Context, items []model.MailAttachment) error {
			return persistence.AddOrStackItemToBagContext(tc, 7, 2, items[0].ItemID, items[0].Count)
		})
	}
	if err := claim(); !errors.Is(err, persistence.ErrBagFull) {
		t.Fatal("背包已满，邮件应保留", err)
	}
	if err := db.Where("player_id = ? AND bag_type = ? AND slot = ?", 7, 2, 0).Delete(&model.InventoryItem{}).Error; err != nil {
		t.Fatal(err)
	}
	if err := claim(); err != nil {
		t.Fatal(err)
	}
	if err := claim(); !errors.Is(err, persistence.ErrMailClaimed) {
		t.Fatal("重复领取", err)
	}
	var slot model.InventoryItem
	if err := db.Where("player_id = ? AND bag_type = ? AND slot = ?", 7, 2, 0).First(&slot).Error; err != nil || slot.ItemID != 1001 || slot.Count != 2 {
		t.Fatal(slot, err)
	}
}
