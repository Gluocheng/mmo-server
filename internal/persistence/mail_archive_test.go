package persistence

import (
	"context"
	"errors"
	"strconv"
	"testing"
	"time"

	"github.com/example/mmo-server/internal/code"
	"github.com/example/mmo-server/internal/gtime"
	"github.com/example/mmo-server/internal/persistence/model"
	pb "github.com/example/mmo-server/internal/protocolpb/gen"
)

// TestMailArchiveCleanup 验证吞吐上限、积压年龄、默认关闭和永久奖励保护。
func TestMailArchiveCleanup(t *testing.T) {
	resetBagTestDB(t)
	ctx := context.Background()
	cfg := MailSettings()
	if cfg.ArchiveEnabled || cfg.CleanupRounds*cfg.CleanupBatch*1440/cfg.CleanupMinutes < 500000 {
		t.Fatal(cfg)
	}
	cfg.CleanupBatch, cfg.CleanupRounds = 2, 2
	past := gtime.Now().Add(-time.Hour).Truncate(time.Second)
	for i := range 5 {
		seedInbox(t, 1, strconv.Itoa(i), &past)
	}
	permanent := seedInbox(t, 1, "permanent", nil)
	r, err := maintainMail(ctx, cfg)
	if err != nil || r.Cleaned != 4 || r.Backlog != 1 || !r.Warning || r.Oldest == nil || !r.Oldest.Equal(past) || r.Archived != 0 {
		t.Fatal(r, err)
	}
	var n int64
	if err := db.Model(&model.MailArchiveCursor{}).Count(&n).Error; err != nil || n != 0 {
		t.Fatal(n, err)
	}
	cfg.ArchiveEnabled = true
	r, err = maintainMail(ctx, cfg)
	if err != nil || r.Cleaned != 1 || r.Backlog != 0 || r.Oldest != nil || r.Warning || r.Archived != 5 {
		t.Fatal(r, err)
	}
	if err := db.First(&permanent, permanent.ID).Error; err != nil || permanent.DeletedAt != nil {
		t.Fatal(permanent, err)
	}
	if err := db.Model(&model.PlayerMail{}).Count(&n).Error; err != nil || n != 6 {
		t.Fatal(n, err)
	}
}

// TestMailArchiveStorage 同日重复采样不覆盖基准，跨日增长计入索引并触发磁盘预警。
func TestMailArchiveStorage(t *testing.T) {
	resetBagTestDB(t)
	cfg := MailConfig{DiskFreeMB: 10, DiskWarnDays: 5}
	r := MailMaintenance{DailyBytes: -1, DiskDays: -1}
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for i, h := range []int{0, 2, 48} {
		s := model.MailStorageSample{CreatedAt: start.Add(time.Duration(h) * time.Hour), DataBytes: int64(i+1) << 20, IndexBytes: int64(i) << 20}
		if err := r.recordStorage(db, cfg, s); err != nil {
			t.Fatal(err)
		}
		if i < 2 && (r.DiskDays != -1 || r.Warning) {
			t.Fatal(r)
		}
	}
	if r.DailyBytes != 2<<20 || r.DiskDays != 5 || !r.Warning {
		t.Fatal(r)
	}
}

// TestMailArchiveCursor 回绕时只补复制已完成任务，故障回滚后同一窗口可重试。
func TestMailArchiveCursor(t *testing.T) {
	resetBagTestDB(t)
	ctx := context.Background()
	past := gtime.Now().Add(-time.Hour)
	first := seedInbox(t, 1, "paused", &past)
	second := seedInbox(t, 2, "expired", &past)
	legacy := seedInbox(t, 3, "legacy", &past)
	if err := db.Model(&legacy).Update("legacy_claim_id", 77).Error; err != nil {
		t.Fatal(err)
	}
	job := model.MailDeliveryJob{MailID: first.MailID, Status: "paused", Total: 1}
	if err := db.Create(&job).Error; err != nil {
		t.Fatal(err)
	}
	if err := CleanupMail(ctx); err != nil {
		t.Fatal(err)
	}
	if n, err := archiveMailBatch(ctx, 1, nil); err != nil || n != 0 {
		t.Fatal(n, err)
	}
	if err := db.Exec("CREATE TRIGGER fail_archive BEFORE INSERT ON mail_archives BEGIN SELECT RAISE(ABORT, 'failed'); END").Error; err != nil {
		t.Fatal(err)
	}
	if _, err := archiveMailBatch(ctx, 1, nil); err == nil {
		t.Fatal("写入故障未返回")
	}
	var cursor model.MailArchiveCursor
	if err := db.First(&cursor).Error; err != nil || cursor.LastID != first.ID || cursor.Copied != 0 {
		t.Fatal(cursor, err)
	}
	if err := db.Exec("DROP TRIGGER fail_archive").Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&job).Updates(map[string]any{"status": "completed", "success": 1}).Error; err != nil {
		t.Fatal(err)
	}
	// 模拟任务计数已完成但名单仍残留。第一次处理第二封，回绕后第一封仍须跳过。
	target := model.MailDeliveryTarget{JobID: job.ID, PlayerID: first.PlayerID, UID: 1}
	if err := db.Create(&target).Error; err != nil {
		t.Fatal(err)
	}
	for _, want := range []int64{1, 0} {
		if n, err := archiveMailBatch(ctx, 5, nil); err != nil || n != want {
			t.Fatal(n, want, err)
		}
	}
	if err := db.Delete(&target).Error; err != nil {
		t.Fatal(err)
	}
	for _, want := range []int64{1, 0} {
		if n, err := archiveMailBatch(ctx, 5, nil); err != nil || n != want {
			t.Fatal(n, want, err)
		}
	}
	page, err := RehearseMailRestore(ctx, first.ID, 2)
	if err != nil || len(page) != 1 || page[0].Inbox.ID != second.ID || page[0].Items[0].Count != 2 {
		t.Fatal(page, err)
	}
	if err := db.Model(&model.MailArchive{}).Where("player_mail_id = ?", first.ID).Update("payload", "{}").Error; err != nil {
		t.Fatal(err)
	}
	if _, err := RehearseMailRestore(ctx, 0, 2); err == nil {
		t.Fatal("副本损坏未检出")
	}
	if err := db.Delete(&model.MailArchive{}, first.ID).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := RehearseMailRestore(ctx, 0, 2); err == nil {
		t.Fatal("副本缺行未检出")
	}
}

// TestMailArchiveReplay 复制后按原业务号查询、重发仍返回原编号，凭证核对失败时拒绝复制。
func TestMailArchiveReplay(t *testing.T) {
	resetBagTestDB(t)
	ctx := context.Background()
	if err := db.Create(&model.Player{PlayerID: 1, UID: 2}).Error; err != nil {
		t.Fatal(err)
	}
	req := &pb.GmMailSendRequest{RequestId: "history", PlayerId: 1, Title: "归档", Content: "正文", Items: []*pb.MailItem{{ItemId: 10, Count: 3}}}
	out, c := SendGMMail(ctx, req, false, nil)
	if c != code.OK {
		t.Fatal(c)
	}
	id := out.PlayerMailId
	if err := ClaimMail(ctx, 1, id, func(context.Context, []model.MailAttachment) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if _, err := DeleteMails(ctx, 1, id); err != nil {
		t.Fatal(err)
	}
	if n, err := archiveMailBatch(ctx, 10, nil); err != nil || n != 0 {
		t.Fatal(n, err)
	}
	confirmed := func(player, mail int64) bool { return player == 1 && mail == id }
	var log model.MailClaimLog
	if err := db.First(&log).Error; err != nil {
		t.Fatal(err)
	}
	items := log.Items
	if err := db.Model(&log).Update("items", "[]").Error; err != nil {
		t.Fatal(err)
	}
	if _, err := archiveMailBatch(ctx, 10, confirmed); err == nil {
		t.Fatal("凭证异常仍归档")
	}
	if err := db.Model(&log).Update("items", items).Error; err != nil {
		t.Fatal(err)
	}
	if n, err := archiveMailBatch(ctx, 10, confirmed); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	page, err := RehearseMailRestore(ctx, 0, 10)
	if err != nil || len(page) != 1 || page[0].Claim == nil || page[0].Claim.ID != log.ID || page[0].Mail.RequestHash == "" {
		t.Fatal(page, err)
	}
	// 在完全独立的空库重建原主键与唯一约束，实际执行历史查询和重复投递。
	t.Run("隔离恢复", func(t *testing.T) {
		store := UseMemoryDBForTest(t)
		s := page[0]
		for _, row := range []any{&s.Mail, &s.Items, &s.Inbox, s.Claim} {
			if err := store.Create(row).Error; err != nil {
				t.Fatal(err)
			}
		}
		claims, c := GMMailClaims(&pb.GmMailQueryRequest{PlayerId: 1})
		if c != code.OK || len(claims.List) != 1 || claims.List[0].PlayerMailId != id || claims.List[0].Items != `[{"ItemID":10,"Count":3}]` || s.Claim.Items != items {
			t.Fatal(claims, c)
		}
		replay, c := SendGMMail(ctx, req, false, nil)
		if c != code.OK || replay.PlayerMailId != id || replay.MailId != out.MailId {
			t.Fatal(replay, c)
		}
	})
	again, c := SendGMMail(ctx, req, false, nil)
	if c != code.OK || again.PlayerMailId != id || again.MailId != out.MailId {
		t.Fatal(again, c)
	}
	list, c := GMMailList(&pb.GmMailQueryRequest{})
	if c != code.OK || len(list.List) != 1 || list.List[0].PlayerMailId != id {
		t.Fatal(list, c)
	}
	if err := ClaimMail(ctx, 1, id, nil); !errors.Is(err, ErrMailMissing) {
		t.Fatal(err)
	}
}

// TestMailArchiveReward 验证击杀去向、旧编号映射与跨协议防重在复制后仍然有效。
func TestMailArchiveReward(t *testing.T) {
	resetBagTestDB(t)
	ctx := context.Background()
	full := func(context.Context) (int32, error) { return 1, ErrBagFull }
	fresh, err := DeliverKillOnce(ctx, "kill-history", 1, 1, 2, 3, full)
	if err != nil {
		t.Fatal(err)
	}
	old := model.RewardClaim{ID: 7, PlayerID: 1, ItemID: 1, Count: 2, Reason: "kill"}
	if err := db.Create(&old).Error; err != nil {
		t.Fatal(err)
	}
	if err := MigrateRewardMails(ctx); err != nil {
		t.Fatal(err)
	}
	keys := []int64{rewardIDBase + fresh.ClaimID, old.ID}
	for _, key := range keys {
		id, err := RewardMailID(ctx, 1, key)
		if err != nil {
			t.Fatal(err)
		}
		if err := ClaimMail(ctx, 1, id, func(context.Context, []model.MailAttachment) error { return nil }); err != nil {
			t.Fatal(err)
		}
		if _, err := DeleteMails(ctx, 1, id); err != nil {
			t.Fatal(err)
		}
	}
	if n, err := archiveMailBatch(ctx, 10, func(int64, int64) bool { return true }); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	if err := MigrateRewardMails(ctx); err != nil {
		t.Fatal(err)
	}
	again, err := DeliverKillOnce(ctx, "kill-history", 1, 1, 2, 3, full)
	if err != nil || !again.Replayed || again.ClaimID != fresh.ClaimID {
		t.Fatal(again, err)
	}
	for _, key := range keys {
		if _, err := RewardMailID(ctx, 1, key); !errors.Is(err, ErrRewardClaimMissing) {
			t.Fatal(key, err)
		}
	}
}
