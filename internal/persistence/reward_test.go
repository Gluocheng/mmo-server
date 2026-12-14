package persistence

import (
	"context"
	"errors"
	"testing"

	"github.com/example/mmo-server/internal/persistence/model"
)

// 验证满包转信、旧编号解析、跨角色隔离与领取后列表同步。
func TestDeliverKillItemGoesPendingUntilBagHasRoom(t *testing.T) {
	resetBagTestDB(t)
	ctx := context.Background()
	const playerID int64 = 42
	for id := int32(1); id <= 32; id++ {
		if err := AddOrStackItem(playerID, id, 1); err != nil {
			t.Fatal(err)
		}
	}
	got, err := DeliverKillItem(ctx, "full", playerID, 33, 2, 2)
	if err != nil || got.Placed || got.ClaimID < 1 {
		t.Fatal(got, err)
	}
	rows, err := ListRewardClaims(ctx, playerID)
	if err != nil || len(rows) != 1 || rows[0].ItemID != 33 || rows[0].Count != 2 {
		t.Fatal(rows, err)
	}
	id, err := RewardMailID(ctx, playerID, rows[0].ID)
	if err != nil || id != got.ClaimID {
		t.Fatal(id, err)
	}
	if _, err := RewardMailID(ctx, 43, rows[0].ID); !errors.Is(err, ErrRewardClaimMissing) {
		t.Fatal(err)
	}
	take := func(ctx context.Context, items []model.MailAttachment) error {
		return addOrStackItemInTx(ctx, playerID, testBag, items[0].ItemID, items[0].Count)
	}
	if err := ClaimMail(ctx, playerID, id, take); !errors.Is(err, ErrBagFull) {
		t.Fatal(err)
	}
	if err := RemoveItem(playerID, testBag, 1, 1); err != nil {
		t.Fatal(err)
	}
	if err := ClaimMail(ctx, playerID, id, take); err != nil {
		t.Fatal(err)
	}
	var item model.InventoryItem
	if err := db.Where("player_id = ? AND item_id = ?", playerID, 33).Take(&item).Error; err != nil || item.Count != 2 {
		t.Fatal(item, err)
	}
	if rows, err := ListRewardClaims(ctx, playerID); err != nil || len(rows) != 0 {
		t.Fatal(rows, err)
	}
}

// 验证超时补投与在线入包两种提交顺序，失败回滚后允许原号重试。
func TestDeliverKillOnce(t *testing.T) {
	resetBagTestDB(t)
	ctx := context.Background()
	calls := 0
	place := func(ctx context.Context) (int32, error) {
		calls++
		return 1, addOrStackItemInTx(ctx, 1, 1, 1, 1)
	}
	full := func(ctx context.Context) (int32, error) {
		if _, err := place(ctx); err != nil {
			return 1, err
		}
		AfterCommit(ctx, func(context.Context) { t.Error("转信后执行了入包回调") })
		return 1, ErrBagFull
	}
	failed := errors.New("入包失败")
	if _, err := DeliverKillOnce(ctx, "bag", 1, 1, 1, 2, func(context.Context) (int32, error) { return 0, failed }); !errors.Is(err, failed) {
		t.Fatal(err)
	}
	for _, key := range []string{"bag", "mail"} {
		first, second := place, full
		if key == "mail" {
			first, second = full, place
		}
		got, err := DeliverKillOnce(ctx, key, 1, 1, 1, 2, first)
		if err != nil || got.Placed != (key == "bag") || got.Replayed {
			t.Fatal(got, err)
		}
		again, err := DeliverKillOnce(ctx, key, 1, 1, 1, 2, second)
		got.Replayed = true
		if err != nil || got != again {
			t.Fatal(got, again, err)
		}
		if _, err := DeliverKillOnce(ctx, key, 1, 1, 2, 2, place); err == nil {
			t.Fatal("同一业务号接受了不同数量")
		}
	}
	var item model.InventoryItem
	if err := db.Take(&item).Error; err != nil || calls != 2 || item.Count != 1 {
		t.Fatal(item, calls, err)
	}
	if rows, err := ListRewardClaims(ctx, 1); err != nil || len(rows) != 1 {
		t.Fatal(rows, err)
	}
}

// 让新收件编号与旧奖励号恰好相同，确认两个兼容编号各自只命中一封信。
func TestMigrateRewardMails(t *testing.T) {
	resetBagTestDB(t)
	ctx := context.Background()
	fresh, err := DeliverKillOnce(ctx, "new", 1, 1, 1, 2, func(context.Context) (int32, error) { return 1, ErrBagFull })
	if err != nil {
		t.Fatal(err)
	}
	old := model.RewardClaim{ID: fresh.ClaimID, PlayerID: 1, ItemID: 2, Count: 3, Reason: "kill", MonsterID: 4}
	if err := db.Create(&old).Error; err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := MigrateRewardMails(ctx); err != nil {
			t.Fatal(err)
		}
	}
	rows, err := ListRewardClaims(ctx, 1)
	if err != nil || len(rows) != 2 || rows[0].ID != old.ID || rows[1].ID == old.ID {
		t.Fatal(rows, err)
	}
	id, err := RewardMailID(ctx, 1, old.ID)
	if err != nil || id == fresh.ClaimID {
		t.Fatal(id, err)
	}
	if err := ClaimMail(ctx, 1, id, func(ctx context.Context, a []model.MailAttachment) error {
		return addOrStackItemInTx(ctx, 1, 1, a[0].ItemID, a[0].Count)
	}); err != nil {
		t.Fatal(err)
	}
	if err := MigrateRewardMails(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := RewardMailID(ctx, 1, old.ID); !errors.Is(err, ErrRewardClaimMissing) {
		t.Fatal(err)
	}
	if err := db.Model(&old).Update("count", 4).Error; err != nil {
		t.Fatal(err)
	}
	if err := MigrateRewardMails(ctx); err == nil {
		t.Fatal("未发现附件数量不一致")
	}
}
