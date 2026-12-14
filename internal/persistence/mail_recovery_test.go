package persistence

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/example/mmo-server/internal/persistence/model"
	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
)

// TestMailProcessRecovery 使用磁盘库和独立进程。子进程投递一批后，在领取事务中直接退出。
func TestMailProcessRecovery(t *testing.T) {
	const crashCode = 83
	path := os.Getenv("MMO_TEST_CHILD_INBOX")
	child := path != ""
	if !child {
		path = filepath.Join(t.TempDir(), "inbox.db")
	}
	store, err := gorm.Open(sqlite.Open(path), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	old := db
	db = store
	t.Cleanup(func() { db = old; pool, _ := store.DB(); pool.Close() })
	ctx := context.Background()
	if child {
		if worked, err := RunGMMailBatch(ctx, nil); err != nil || !worked {
			t.Fatal(worked, err)
		}
		err := ClaimMail(ctx, 1, 1, func(tc context.Context, items []model.MailAttachment) error {
			if err := DBFromContext(tc).Create(&model.InventoryItem{PlayerID: 1, BagType: 1, Slot: 0, ItemID: items[0].ItemID, Count: items[0].Count}).Error; err != nil {
				return err
			}
			// 绕过 defer，模拟背包写入后、领取事务提交前的进程崩溃。
			os.Exit(crashCode)
			return nil
		})
		t.Fatal("未触发故障", err)
	}
	if err := autoMigrateModels(store); err != nil {
		t.Fatal(err)
	}
	pm := seedInbox(t, 1, "personal", nil)
	broadcast := model.Mail{Source: "test", BusinessID: "all"}
	if err := store.Create(&broadcast).Error; err != nil {
		t.Fatal(err)
	}
	job := model.MailDeliveryJob{MailID: broadcast.ID, Total: 10000, Status: "pending"}
	if err := store.Create(&job).Error; err != nil {
		t.Fatal(err)
	}
	targets := make([]model.MailDeliveryTarget, job.Total)
	for i := range targets {
		targets[i] = model.MailDeliveryTarget{JobID: job.ID, PlayerID: int64(i + 1), UID: int64(i + 1)}
	}
	if err := store.CreateInBatches(targets, 500).Error; err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestMailProcessRecovery$")
	cmd.Env = append(os.Environ(), "MMO_TEST_CHILD_INBOX="+path)
	out, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != crashCode {
		t.Fatalf("子进程错误 %v %s", err, out)
	}
	var count int64
	if err := store.Model(&model.InventoryItem{}).Count(&count).Error; err != nil || count != 0 {
		t.Fatal("异常退出后出现部分入包", count, err)
	}
	if err := store.First(&job, job.ID).Error; err != nil || job.Success != 500 {
		t.Fatal(job, err)
	}
	for i := 0; i < 19; i++ {
		if worked, err := RunGMMailBatch(ctx, nil); err != nil || !worked {
			t.Fatal(i, worked, err)
		}
	}
	if err := store.Model(&model.PlayerMail{}).Where("mail_id = ?", broadcast.ID).Distinct("player_id").Count(&count).Error; err != nil || count != job.Total {
		t.Fatal(count, err)
	}
	if err := ClaimMail(ctx, 1, pm.ID, func(tc context.Context, items []model.MailAttachment) error {
		return DBFromContext(tc).Create(&model.InventoryItem{PlayerID: 1, BagType: 1, Slot: 0, ItemID: items[0].ItemID, Count: items[0].Count}).Error
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.Model(&model.MailClaimLog{}).Count(&count).Error; err != nil || count != 1 {
		t.Fatal(count, err)
	}
}
