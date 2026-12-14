package persistence

import (
	"context"
	"math"
	"testing"

	gcruntime "github.com/example/mmo-server/gameconfig/pkg/runtime"
	"github.com/example/mmo-server/gameconfig/pkg/schema"
	"github.com/example/mmo-server/internal/code"
	"github.com/example/mmo-server/internal/persistence/model"
	pb "github.com/example/mmo-server/internal/protocolpb/gen"
)

// TestMailCapacityReject 验证不同道具不能共用尾栈，拒绝时不创建投递数据或推送。
func TestMailCapacityReject(t *testing.T) {
	resetBagTestDB(t)
	ctx := context.Background()
	if err := db.Create(&model.Player{PlayerID: 1, UID: 1}).Error; err != nil {
		t.Fatal(err)
	}
	req := &pb.GmMailSendRequest{RequestId: "over", PlayerId: 1, Title: "信", Content: "奖励",
		Items: []*pb.MailItem{{ItemId: 10, Count: 31*MaxBagStack + 1}, {ItemId: 11, Count: 1}}}
	if out, c := SendGMMail(ctx, req, false, func(GMMailNotification) { t.Error("拒绝时不应推送") }); c != code.MailInvalid || out != nil {
		t.Fatal(out, c)
	}
	req.PlayerId = 0
	for _, source := range []string{"system", "activity"} {
		if out, c := SendSystemMail(ctx, source, req, true, nil); c != code.MailInvalid || out != nil {
			t.Fatal(source, out, c)
		}
	}
	req.Items[0].Count = math.MaxInt32
	if _, c := SendGMMail(ctx, req, true, nil); c != code.MailInvalid {
		t.Fatal(c)
	}
	for _, row := range []any{&model.Mail{}, &model.MailAttachment{}, &model.PlayerMail{}, &model.MailDeliveryJob{}, &model.MailDeliveryTarget{}} {
		var n int64
		if err := db.Model(row).Count(&n).Error; err != nil || n != 0 {
			t.Fatalf("%T 数量=%d err=%v", row, n, err)
		}
	}
}

// TestMailCapacityReplay 验证跨包刚好装满、同种合并、临时满包和缩容后的历史重放。
func TestMailCapacityReplay(t *testing.T) {
	resetBagTestDB(t)
	ctx := context.Background()
	if err := gcruntime.SeedDemoItems(ctx, db); err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.Player{PlayerID: 1, UID: 1}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&schema.CfgBagType{}).Where("id = ?", 2).Update("slot_count", 2).Error; err != nil {
		t.Fatal(err)
	}
	if err := gcruntime.Load(ctx, db); err != nil {
		t.Fatal(err)
	}
	for slot := int32(0); slot < 2; slot++ {
		if err := db.Create(&model.InventoryItem{PlayerID: 1, BagType: 2, Slot: slot, ItemID: 1001, Count: 99}).Error; err != nil {
			t.Fatal(err)
		}
	}
	req := &pb.GmMailSendRequest{RequestId: "exact", PlayerId: 1, Title: "信", Content: "奖励",
		Items: []*pb.MailItem{{ItemId: 1001, Count: 1}, {ItemId: 1001, Count: 197}, {ItemId: 2001, Count: 32}}}
	first, c := SendGMMail(ctx, req, false, nil)
	if c != code.OK || first.PlayerMailId == 0 {
		t.Fatal(first, c)
	}
	if err := db.Model(&schema.CfgBagType{}).Where("id = ?", 2).Update("slot_count", 1).Error; err != nil {
		t.Fatal(err)
	}
	if err := gcruntime.Load(ctx, db); err != nil {
		t.Fatal(err)
	}
	again, c := SendGMMail(ctx, req, false, nil)
	if c != code.OK || again.PlayerMailId != first.PlayerMailId {
		t.Fatal(again, c)
	}
	req.RequestId = "new"
	if _, c := SendGMMail(ctx, req, false, nil); c != code.MailInvalid {
		t.Fatal(c)
	}
}
