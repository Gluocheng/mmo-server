package persistence

import (
	"context"
	"testing"
	"time"

	"github.com/example/mmo-server/internal/gtime"
	"github.com/example/mmo-server/internal/persistence/model"
	"gorm.io/gorm"
)

// 验证万名角色的投递轮数、每批插入次数、通知编号和有无附件两种收件快照。
func TestGMMailBatchTenThousand(t *testing.T) {
	tx := UseMemoryDBForTest(t)
	ctx := context.Background()
	inserts := 0
	if err := tx.Callback().Create().Before("gorm:create").Register("test:count_inbox", func(q *gorm.DB) {
		if q.Statement.Table == "player_mails" {
			inserts++
		}
	}); err != nil {
		t.Fatal(err)
	}
	for _, total := range []int{10000, 3} {
		m := model.Mail{Source: "gm", MailType: "gm_all", BusinessID: "plain"}
		attached := total == 10000
		if attached {
			expiry := gtime.Now().Truncate(time.Millisecond).Add(time.Hour)
			m.BusinessID = "items"
			m.ExpireAt = &expiry
		}
		if err := tx.Create(&m).Error; err != nil {
			t.Fatal(err)
		}
		if attached {
			if err := tx.Create(&model.MailAttachment{MailID: m.ID, ItemID: 1, Count: 2}).Error; err != nil {
				t.Fatal(err)
			}
		}
		job := model.MailDeliveryJob{MailID: m.ID, Status: "pending", Total: int64(total)}
		if err := tx.Create(&job).Error; err != nil {
			t.Fatal(err)
		}
		targets := make([]model.MailDeliveryTarget, total)
		for i := range targets {
			targets[i] = model.MailDeliveryTarget{JobID: job.ID, PlayerID: int64(i + 1), UID: int64(i + 11)}
		}
		if err := tx.CreateInBatches(&targets, 500).Error; err != nil {
			t.Fatal(err)
		}
		notified := make(map[int64]int64, total)
		notify := func(n GMMailNotification) {
			if n.UID != n.PlayerID+10 || n.PlayerMailID <= 0 || notified[n.PlayerID] != 0 {
				t.Fatalf("通知异常 %+v", n)
			}
			notified[n.PlayerID] = n.PlayerMailID
		}
		inserts = 0
		start := time.Now()
		batches := (total + 499) / 500
		for range batches {
			if ok, err := RunGMMailBatch(ctx, notify); err != nil || !ok {
				t.Fatal(ok, err)
			}
		}
		t.Logf("%d 个角色，%d 批，%d 次收件插入，投递耗时 %v", total, batches, inserts, time.Since(start))
		if inserts != batches || len(notified) != total {
			t.Fatal(inserts, len(notified))
		}
		if err := tx.First(&job, job.ID).Error; err != nil || job.Status != "completed" || job.Success != job.Total {
			t.Fatal(job, err)
		}
		var rows []model.PlayerMail
		if err := tx.Where("mail_id = ?", m.ID).Find(&rows).Error; err != nil || len(rows) != total {
			t.Fatal(len(rows), err)
		}
		for _, row := range rows {
			if row.ID != notified[row.PlayerID] || row.HasAttachments != attached || row.DeliveredAt.IsZero() || row.DeliveredAt.Nanosecond()%1000000 != 0 ||
				(row.ExpireAt != nil) != attached || (attached && !row.ExpireAt.Equal(*m.ExpireAt)) {
				t.Fatalf("收件快照异常 %+v", row)
			}
		}
	}
}
