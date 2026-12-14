package persistence

import (
	"context"
	"errors"
	"strconv"
	"testing"
	"time"

	"github.com/example/mmo-server/internal/gtime"
	"github.com/example/mmo-server/internal/persistence/model"
)

// 测试邮件与真实投递共用事务和收件记录。
func seedInbox(t *testing.T, owner int64, key string, expire *time.Time) model.PlayerMail {
	t.Helper()
	var row model.PlayerMail
	err := WithinTx(context.Background(), func(ctx context.Context) error {
		m := model.Mail{Source: "test", BusinessID: key, ExpireAt: expire}
		tx := DBFromContext(ctx)
		if err := tx.Create(&m).Error; err != nil {
			return err
		}
		if err := tx.Create(&model.MailAttachment{MailID: m.ID, ItemID: 1, Count: 2}).Error; err != nil {
			return err
		}
		var err error
		row, err = DeliverMail(ctx, owner, m.ID, nil)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return row
}

// 核对未读、跨角色隔离、重复领取和事务故障后重试。
func TestInboxLifecycle(t *testing.T) {
	resetBagTestDB(t)
	ctx := context.Background()
	row := seedInbox(t, 1, "one", nil)
	if _, err := ReadMail(ctx, 2, row.ID); !errors.Is(err, ErrMailMissing) {
		t.Fatal(err)
	}
	if _, err := DeleteMails(ctx, 1, row.ID); !errors.Is(err, ErrMailPending) {
		t.Fatal(err)
	}
	if _, err := ReadMail(ctx, 1, row.ID); err != nil {
		t.Fatal(err)
	}
	summary, err := InboxSummary(ctx, 1)
	if err != nil || summary.Unread != 0 || summary.Pending != 1 {
		t.Fatal(summary, err)
	}
	failed := errors.New("模拟写入道具后中断")
	apply := func(ctx context.Context, items []model.MailAttachment) error {
		return addOrStackItemInTx(ctx, 1, 1, items[0].ItemID, items[0].Count)
	}
	err = ClaimMail(ctx, 1, row.ID, func(ctx context.Context, items []model.MailAttachment) error {
		if err := apply(ctx, items); err != nil {
			return err
		}
		return failed
	})
	if !errors.Is(err, failed) {
		t.Fatal(err)
	}
	if err := ClaimMail(ctx, 1, row.ID, apply); err != nil {
		t.Fatal(err)
	}
	if err := ClaimMail(ctx, 1, row.ID, apply); !errors.Is(err, ErrMailClaimed) {
		t.Fatal(err)
	}
	var item model.InventoryItem
	if err := db.First(&item).Error; err != nil || item.Count != 2 {
		t.Fatal(item, err)
	}
	if n, err := DeleteMails(ctx, 1, 0); n != 1 || err != nil {
		t.Fatal(n, err)
	}
}

// TestInboxCursor 同一毫秒投递超过两页，翻页期间插入的新信不能挤掉旧信。
func TestInboxCursor(t *testing.T) {
	resetBagTestDB(t)
	ctx := context.Background()
	for i := 0; i < 41; i++ {
		seedInbox(t, 1, strconv.Itoa(i), nil)
	}
	stamp := gtime.Now().Truncate(time.Millisecond)
	if err := db.Model(&model.PlayerMail{}).Where("player_id = ?", 1).Update("delivered_at", stamp).Error; err != nil {
		t.Fatal(err)
	}
	var before, id int64
	want := int64(41)
	for page := 0; page < 3; page++ {
		out, err := ListMail(ctx, 1, before, id)
		if err != nil || out.HasMore != (page < 2) {
			t.Fatal(out, err)
		}
		for _, m := range out.Mails {
			if m.Id != want || m.DeliveredAt != stamp.UnixMilli() {
				t.Fatal(m, want)
			}
			want--
			before, id = m.DeliveredAt, m.Id
		}
		if page == 0 {
			seedInbox(t, 1, "new", nil)
		}
	}
	if want != 0 {
		t.Fatal(want)
	}
}

// 到期判断独立于清理定时器；永久未领奖励不能被清理。
func TestInboxExpiry(t *testing.T) {
	resetDBForTest(t)
	ctx := context.Background()
	past := gtime.Now().Add(-time.Hour)
	old := seedInbox(t, 1, "expired", &past)
	seedInbox(t, 1, "permanent", nil)
	err := ClaimMail(ctx, 1, old.ID, func(context.Context, []model.MailAttachment) error { t.Fatal("过期仍入包"); return nil })
	if !errors.Is(err, ErrMailExpired) {
		t.Fatal(err)
	}
	if err := CleanupMail(ctx); err != nil {
		t.Fatal(err)
	}
	list, err := ListMail(ctx, 1, 0, 0)
	if err != nil || len(list.Mails) != 1 || list.Mails[0].Id == old.ID {
		t.Fatal(list, err)
	}
}
