package bag

import (
	"context"
	"errors"
	"testing"

	cfg "github.com/example/mmo-server/gameconfig/gen/cfg"
	gcruntime "github.com/example/mmo-server/gameconfig/pkg/runtime"
	"github.com/example/mmo-server/internal/code"
	"github.com/example/mmo-server/internal/gameapp/equip"
	"github.com/example/mmo-server/internal/persistence"
	"github.com/example/mmo-server/internal/persistence/model"
	"github.com/example/mmo-server/internal/protocol"
	"gorm.io/gorm"
)

// grantFixture 准备两个道具分类和一个带未落库堆叠的在线角色。
func grantFixture(t *testing.T) (*actorBag, *gorm.DB) {
	t.Helper()
	db := persistence.UseMemoryDBForTest(t)
	gcruntime.BuildFromItems([]*cfg.ItemItem{
		{Id: 10, BagType: 1, Stackable: true, MaxStack: 10},
		{Id: 11, BagType: 2, Stackable: true, MaxStack: 10},
	}, 1)
	p := &actorBag{playerID: 7, bags: map[int32]*memBag{1: newMemBag()}}
	p.bags[1].set(0, memSlot{itemID: 10, count: 3})
	return p, db
}

// grantLetter 使用不同的内容 ID 和收件 ID，验证接口按收件记录领取。
func grantLetter(t *testing.T) *protocol.MailTakeInternal {
	t.Helper()
	req := &protocol.MailTakeInternal{PlayerId: 7}
	err := persistence.WithinTx(context.Background(), func(ctx context.Context) error {
		db := persistence.DBFromContext(ctx)
		if err := db.Create(&model.Mail{ID: 99, Source: "test", BusinessID: "bag"}).Error; err != nil {
			return err
		}
		if err := db.Create(&[]model.MailAttachment{
			{MailID: 99, ItemID: 10, Count: 5}, {MailID: 99, ItemID: 10, Count: 4}, {MailID: 99, ItemID: 11, Count: 1},
		}).Error; err != nil {
			return err
		}
		row, err := persistence.DeliverMail(ctx, 7, 99, nil)
		req.Id = row.ID
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return req
}

// TestMailColdStack 在首次加载与刷盘之间改变原堆叠，校验首次领取同样拒绝覆盖。
func TestMailColdStack(t *testing.T) {
	p, db := grantFixture(t)
	delete(p.bags, 1)
	if err := db.Create(&model.InventoryItem{PlayerID: 7, BagType: 1, Slot: 0, ItemID: 10, Count: 3}).Error; err != nil {
		t.Fatal(err)
	}
	g, err := p.prepareGrant(7)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, err = g.add(ctx, 10, 1); err != nil {
		t.Fatal(err)
	}
	if err = db.Model(&model.InventoryItem{}).Where("player_id = ?", 7).Update("count", 5).Error; err != nil {
		t.Fatal(err)
	}
	if err = p.flushGrant(ctx, g); !errors.Is(err, gorm.ErrInvalidData) || p.bags[1] != nil {
		t.Fatal(err)
	}
}

// TestMailStackConflict 已落库堆叠被外部改写时，领取不得覆盖新值或遗留流水。
func TestMailStackConflict(t *testing.T) {
	p, db := grantFixture(t)
	req := grantLetter(t)
	if err := db.Create(&model.InventoryItem{PlayerID: 7, BagType: 1, Slot: 0, ItemID: 10, Count: 4}).Error; err != nil {
		t.Fatal(err)
	}
	p.bags[1].clearTouched()
	if _, rc := p.mailTake(req); rc != code.MailFailed {
		t.Fatal(rc)
	}
	var item model.InventoryItem
	if err := db.First(&item).Error; err != nil || item.Count != 4 || p.bags[1].slots[0].count != 3 {
		t.Fatal(item, err)
	}
	var n int64
	if err := db.Model(&model.MailClaimLog{}).Count(&n).Error; err != nil || n != 0 {
		t.Fatal(n, err)
	}
	// 重新读入真实库存后同一封可正常领取，跨栈部分按新增槽位写入。
	p.bags[1].slots[0] = memSlot{itemID: 10, count: 4}
	if _, rc := p.mailTake(req); rc != code.OK {
		t.Fatal(rc)
	}
	if err := db.First(&item).Error; err != nil || item.Count != 10 || p.bags[1].slots[1].count != 3 {
		t.Fatal(item, err)
	}
}

// TestMailBatchInterrupted 确定性地在第一次提交后切断请求，按返回的末条编号继续领取。
func TestMailBatchInterrupted(t *testing.T) {
	p, db := grantFixture(t)
	first := grantLetter(t)
	m := model.Mail{Source: "test", BusinessID: "resume"}
	if err := db.Create(&m).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.MailAttachment{MailID: m.ID, ItemID: 10, Count: 2}).Error; err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	second, err := persistence.DeliverMail(ctx, 7, m.ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	req := &protocol.MailBatchInternal{PlayerId: 7, Ids: []int64{first.Id, second.ID}}
	calls := 0
	out, rc := p.runMailBatch(req, func() bool { calls++; return calls > 1 })
	if rc != code.OK || !out.HasMore || len(out.Results) != 1 || out.Results[0].Code != 0 || out.Results[0].Id != first.Id {
		t.Fatal(out, rc)
	}
	ids, more, err := persistence.PendingMailIDs(ctx, 7, out.Results[0].Id)
	if err != nil || more || len(ids) != 1 || ids[0] != second.ID {
		t.Fatal(ids, more, err)
	}
	req.Ids = ids
	out, rc = p.runMailBatch(req, func() bool { return false })
	if rc != code.OK || out.HasMore || len(out.Results) != 1 || out.Results[0].Code != 0 || p.bags[1].slots[1].count != 4 {
		t.Fatal(out, rc)
	}
	for _, id := range []int64{first.Id, second.ID} {
		var n int64
		if err := db.Model(&model.MailClaimLog{}).Where("player_mail_id = ?", id).Count(&n).Error; err != nil || n != 1 {
			t.Fatal(id, n, err)
		}
	}
}

// TestMailBatchIsolation 首封跨包失败、下一封成功，再次请求只能领取剩余附件。
func TestMailBatchIsolation(t *testing.T) {
	p, db := grantFixture(t)
	first := grantLetter(t)
	full := newMemBag()
	for i := int32(0); i < memSlotCount(2); i++ {
		full.set(i, memSlot{itemID: 11, count: 10})
	}
	p.bags[2] = full
	m := model.Mail{Source: "test", BusinessID: "next"}
	if err := db.Create(&m).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.MailAttachment{MailID: m.ID, ItemID: 10, Count: 1}).Error; err != nil {
		t.Fatal(err)
	}
	second, err := persistence.DeliverMail(context.Background(), 7, m.ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	req := &protocol.MailBatchInternal{PlayerId: 7, Ids: []int64{first.Id, second.ID, second.ID}}
	neverStop := func() bool { return false }
	out, rc := p.runMailBatch(req, neverStop)
	if rc != code.OK || len(out.Results) != 3 || out.Results[0].Code != code.BagFull || out.Results[1].Code != 0 || out.Results[2].Code != code.MailClaimed || len(out.Bags) != 1 || len(out.Results[1].Bags) != 0 || p.bags[1].slots[0].count != 4 {
		t.Fatal(out, rc)
	}
	// 模拟腾出格子后重试，已领取的第二封不可重复入包。
	delete(p.bags[2].slots, 0)
	out, rc = p.runMailBatch(req, neverStop)
	if rc != code.OK || len(out.Results) != 3 || out.Results[0].Code != 0 || out.Results[1].Code != code.MailClaimed || len(out.Bags) != 2 || p.bags[1].slots[1].count != 3 {
		t.Fatal(out, rc)
	}
	for _, id := range []int64{first.Id, second.ID} {
		var n int64
		if err := db.Model(&model.MailClaimLog{}).Where("player_mail_id = ?", id).Count(&n).Error; err != nil || n != 1 {
			t.Fatal(id, n, err)
		}
	}
}

// TestMailGrantAtomic 验证后续附件满包、写领取日志失败、重试以及重复领取。
func TestMailGrantAtomic(t *testing.T) {
	p, db := grantFixture(t)
	req := grantLetter(t)
	p.sheet = equip.OpenTest(7, 0)
	p.sheet.SetWorn(1, 2001, 6)
	p.sheet.SetWorn(2, 2002, 3)
	p.bags[4] = newMemBag()
	if rc := p.sheet.Mutate(&protocol.EquipApply{PlayerId: 7, Op: 2, TargetSlot: 1}, &memStock{mb: p.bags[4], bagType: 4}); rc != code.OK {
		t.Fatal(rc)
	}
	full := newMemBag()
	for i := int32(0); i < memSlotCount(2); i++ {
		full.set(i, memSlot{itemID: 11, count: 10})
	}
	p.bags[2] = full
	if rsp, rc := p.mailTake(req); rc != code.BagFull || rsp.Code != rc || len(rsp.Bags) != 0 || p.bags[1].slots[0].count != 3 {
		t.Fatal(rsp, rc)
	}
	delete(p.bags, 2)
	if err := db.Exec("CREATE TRIGGER fail_claim BEFORE INSERT ON mail_claim_logs BEGIN SELECT RAISE(ABORT, 'rollback'); END").Error; err != nil {
		t.Fatal(err)
	}
	if rsp, rc := p.mailTake(req); rc != code.MailFailed || rsp.Code != rc || p.pending != nil {
		t.Fatal(rsp, rc)
	}
	if _, dirty := p.sheet.PeekDirty(); !dirty || !p.bags[4].dirty() || !p.bags[1].dirty() || p.bags[1].slots[0].count != 3 || p.bags[2] != nil {
		t.Fatal("回滚后脏状态改变")
	}
	var n int64
	if err := db.Model(&model.InventoryItem{}).Count(&n).Error; err != nil || n != 0 {
		t.Fatal(n, err)
	}
	if err := db.Exec("DROP TRIGGER fail_claim").Error; err != nil {
		t.Fatal(err)
	}
	rsp, rc := p.mailTake(req)
	if rc != code.OK || rsp.Code != rc || rsp.Id != req.Id || len(rsp.Bags) != 2 || len(rsp.Bags[0].Items) != 2 || rsp.Bags[0].Items[1].Count != 2 || rsp.Bags[1].Items[0].ItemId != 11 {
		t.Fatal(rsp, rc)
	}
	if _, dirty := p.sheet.PeekDirty(); dirty || len(bagDiffs(p.bags)) != 0 {
		t.Fatal("提交后仍有脏标记")
	}
	rows, err := persistence.LoadEquipment(context.Background(), 7)
	if err != nil || len(rows) != 1 || rows[0].Level != 3 {
		t.Fatal(rows, err)
	}
	var item model.InventoryItem
	if err := db.Where("bag_type = 4").Take(&item).Error; err != nil || item.EnhanceLevel != 6 {
		t.Fatal(item, err)
	}
	if rsp, rc := p.mailTake(req); rc != code.MailClaimed || rsp.Code != rc || len(rsp.Bags) != 0 {
		t.Fatal(rsp, rc)
	}
}

// TestRewardGrantReplay 验证成功重放和满包转信都不会再次修改在线背包。
func TestRewardGrantReplay(t *testing.T) {
	p, db := grantFixture(t)
	req := &protocol.RewardDeliverRequest{BusinessId: "one", PlayerId: 7, MonsterId: 1, ItemId: 10, Count: 4}
	for i := 0; i < 2; i++ {
		rsp, rc := p.rewardDeliver(req)
		if rc != code.OK || !rsp.Placed || rsp.BagType != 1 || p.bags[1].slots[0].count != 7 || p.bags[1].dirty() {
			t.Fatal(rsp, rc)
		}
	}
	var row model.InventoryItem
	if err := db.Take(&row).Error; err != nil || row.Count != 7 {
		t.Fatal(row, err)
	}
	for i := int32(1); i < memSlotCount(1); i++ {
		p.bags[1].set(i, memSlot{itemID: 10, count: 10})
	}
	req.BusinessId = "two"
	var id int64
	for i := 0; i < 2; i++ {
		rsp, rc := p.rewardDeliver(req)
		if rc != code.OK || rsp.Placed || rsp.ClaimId < 1 || (i > 0 && id != rsp.ClaimId) || p.bags[1].slots[0].count != 7 || !p.bags[1].dirty() {
			t.Fatal(rsp, rc)
		}
		id = rsp.ClaimId
	}
}

// TestGrantLostReply 模拟提交成功但回执丢失，核对前不允许旧脏槽刷回。
func TestGrantLostReply(t *testing.T) {
	p, db := grantFixture(t)
	g, err := p.prepareGrant(7)
	if err != nil {
		t.Fatal(err)
	}
	g.businessID = "lost"
	_, err = persistence.DeliverKillOnce(context.Background(), g.businessID, 7, 10, 2, 1, func(ctx context.Context) (int32, error) {
		bt, err := g.add(ctx, 10, 2)
		if err != nil {
			return bt, err
		}
		return bt, p.flushGrant(ctx, g)
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Exec("ALTER TABLE kill_deliveries RENAME TO unavailable").Error; err != nil {
		t.Fatal(err)
	}
	if err := p.finishGrant(g, errors.New("提交回执丢失")); err == nil || p.pending == nil {
		t.Fatal("凭证暂不可读")
	}
	p.flushDirty()
	if err := db.Exec("ALTER TABLE unavailable RENAME TO kill_deliveries").Error; err != nil {
		t.Fatal(err)
	}
	mb, err := p.ensureBag(7, 1)
	if err != nil || mb.slots[0].count != 5 || mb.dirty() || p.pending != nil {
		t.Fatal(mb, err)
	}
	var row model.InventoryItem
	if err := db.Take(&row).Error; err != nil || row.Count != 5 {
		t.Fatal(row, err)
	}
}
