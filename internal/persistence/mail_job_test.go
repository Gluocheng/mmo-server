package persistence

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/example/mmo-server/internal/code"
	"github.com/example/mmo-server/internal/gtime"
	"github.com/example/mmo-server/internal/persistence/model"
	pb "github.com/example/mmo-server/internal/protocolpb/gen"
	"github.com/glebarez/sqlite"
	"google.golang.org/protobuf/proto"
	"gorm.io/gorm"
)

// newMailJobTest 固定一个未投递目标，单连接让并发请求共享 SQLite 内存库。
func newMailJobTest(t *testing.T, status string, expiry *time.Time) *pb.GmMailResumeRequest {
	t.Helper()
	tx := UseMemoryDBForTest(t)
	pool, err := tx.DB()
	if err != nil {
		t.Fatal(err)
	}
	pool.SetMaxOpenConns(1)
	m := model.Mail{ExpireAt: expiry, Source: "gm", MailType: "gm_all", BusinessID: "resume"}
	if err := tx.Create(&m).Error; err != nil {
		t.Fatal(err)
	}
	j := model.MailDeliveryJob{Status: status, MailID: m.ID, Total: 2, Success: 1, Retries: 3}
	if status == "paused" {
		j.PauseVersion = 1
	}
	if err := tx.Create(&j).Error; err != nil {
		t.Fatal(err)
	}
	if err := tx.Create(&model.MailDeliveryTarget{JobID: j.ID, PlayerID: 2, UID: 3}).Error; err != nil {
		t.Fatal(err)
	}
	return &pb.GmMailResumeRequest{JobId: j.ID, Operator: "admin", Reason: "已修复", PauseVersion: 1, RequestId: "resume-1"}
}

// TestMailIncompleteSnapshot 非末批的任务也必须在首次投递前发现残缺名单。
func TestMailIncompleteSnapshot(t *testing.T) {
	r := newMailJobTest(t, "pending", nil)
	if err := db.Model(&model.MailDeliveryJob{}).Where("id=?", r.JobId).UpdateColumn("total", 503).Error; err != nil {
		t.Fatal(err)
	}
	targets := make([]model.MailDeliveryTarget, 500)
	for i := range targets {
		targets[i] = model.MailDeliveryTarget{JobID: r.JobId, PlayerID: int64(i + 3), UID: int64(i + 4)}
	}
	if err := db.CreateInBatches(targets, 100).Error; err != nil {
		t.Fatal(err)
	}
	if worked, err := RunGMMailBatch(context.Background(), nil); err == nil || worked {
		t.Fatal(worked, err)
	}
	j, c := GMMailJob(&pb.GmMailQueryRequest{JobId: r.JobId})
	if c != code.OK || j.Status != "paused" || j.Success != 1 {
		t.Fatal(j, c)
	}
}

// TestGMMailJobResume 验证连续计数独立于累计值，重启轮询不推进，并发恢复仅一次生效。
func TestGMMailJobResume(t *testing.T) {
	r := newMailJobTest(t, "running", nil)
	ctx := context.Background()
	q := &pb.GmMailQueryRequest{JobId: r.JobId}
	if err := db.Exec("CREATE TRIGGER fail BEFORE INSERT ON player_mails BEGIN SELECT RAISE(ABORT,'interrupt'); END").Error; err != nil {
		t.Fatal(err)
	}
	for i := int32(1); i <= 5; i++ {
		if err := db.Model(&model.MailDeliveryJob{}).Where("id=?", r.JobId).UpdateColumn("updated_at", time.Now().Add(-time.Minute)).Error; err != nil {
			t.Fatal(err)
		}
		ok, err := RunGMMailBatch(ctx, nil)
		j, c := GMMailJob(q)
		if ok || err == nil || c != code.OK || j.ConsecutiveFailures != i || j.Retries != 3+i || j.Success != 1 || j.Failed != 1 || j.LastError == "" || i < 5 && j.Status != "retrying" || i == 5 && (j.Status != "paused" || !strings.Contains(err.Error(), "jobId=")) {
			t.Fatal(i, j, c, err)
		}
	}
	if err := db.Exec("DROP TRIGGER fail").Error; err != nil {
		t.Fatal(err)
	}
	// 从磁盘快照重新打开连接，验证暂停完全依赖持久化状态。
	path := filepath.Join(t.TempDir(), "paused.db")
	if err := db.Exec("VACUUM INTO ?", path).Error; err != nil {
		t.Fatal(err)
	}
	reopened, err := gorm.Open(sqlite.Open(path), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	pool, err := reopened.DB()
	if err != nil {
		t.Fatal(err)
	}
	pool.SetMaxOpenConns(1)
	t.Cleanup(func() { pool.Close() })
	db = reopened
	if ok, err := RunGMMailBatch(context.Background(), nil); ok || err != nil {
		t.Fatal(ok, err)
	}
	results := make(chan int32, 2)
	// 两次独立审批竞争同一轮暂停，只能有一个成功。
	for _, id := range []string{"resume-1", "resume-2"} {
		req := proto.Clone(r).(*pb.GmMailResumeRequest)
		req.RequestId = id
		go func() { _, c := ResumeGMMailJob(req); results <- c }()
	}
	a, b := <-results, <-results
	if min(a, b) != code.OK || max(a, b) != code.MailConflict {
		t.Fatal(a, b)
	}
	var logs []model.GMOpLog
	if err := db.Where("action=?", GMActionMailResume).Order("id").Find(&logs).Error; err != nil || len(logs) != 2 || logs[0].Operator != r.Operator || logs[0].CreatedAt.IsZero() || logs[0].ResultCode != code.OK || logs[1].ResultCode != code.MailConflict || !strings.Contains(logs[0].Detail, "status=paused success=1 total=2 failed=1") || !strings.Contains(logs[0].Detail, r.Reason) {
		t.Fatal(logs, err)
	}
	j, c := GMMailJob(q)
	if c != code.OK || j.Status != "pending" || j.ConsecutiveFailures != 0 || j.Retries != 8 {
		t.Fatal(j, c)
	}
	notified := 0
	for _, want := range []bool{true, false} {
		if ok, err := RunGMMailBatch(ctx, func(GMMailNotification) { notified++ }); ok != want || err != nil {
			t.Fatal(ok, err)
		}
	}
	j, c = GMMailJob(q)
	if c != code.OK || j.Status != "completed" || j.Success != 2 || j.Retries != 8 || j.Failed != 0 || notified != 1 {
		t.Fatal(j, c, notified)
	}
}

// TestGMMailJobExpired 覆盖暂停到期、恢复时到期及批量写入中跨过截止时间。
func TestGMMailJobExpired(t *testing.T) {
	for _, mode := range []string{"paused", "resume", "running", "retrying"} {
		t.Run(mode, func(t *testing.T) {
			expiry := gtime.Now().Add(-time.Minute)
			status := mode
			if mode == "resume" {
				status = "paused"
			}
			if mode == "running" {
				bias := gtime.BiasSeconds()
				t.Cleanup(func() { gtime.SetBiasSeconds(bias) })
				expiry = gtime.Now().Add(time.Hour)
			}
			r := newMailJobTest(t, status, &expiry)
			if mode == "running" {
				if err := db.Callback().Create().After("gorm:create").Register("test:expire", func(q *gorm.DB) {
					if q.Statement.Table == "player_mails" {
						gtime.SetBiasSeconds(gtime.BiasSeconds() + 7200)
					}
				}); err != nil {
					t.Fatal(err)
				}
			}
			if mode != "resume" {
				if ok, err := RunGMMailBatch(context.Background(), func(GMMailNotification) { t.Error("过期仍推送") }); !ok || err != nil {
					t.Fatal(ok, err)
				}
			}
			if _, c := ResumeGMMailJob(r); c != code.MailExpired {
				t.Fatal(c)
			}
			j, c := GMMailJob(&pb.GmMailQueryRequest{JobId: r.JobId})
			if c != code.OK || j.Status != "expired" || j.Success != 1 || j.Retries != 3 {
				t.Fatal(j, c)
			}
			var n int64
			if err := db.Model(&model.PlayerMail{}).Count(&n).Error; err != nil || n != 0 {
				t.Fatal(n, err)
			}
			if err := db.Model(&model.MailDeliveryTarget{}).Count(&n).Error; err != nil || n != 1 {
				t.Fatal(n, err)
			}
		})
	}
}

// TestGMMailJobInvalid 缺失名单立即暂停，审计不可写时禁止恢复。
func TestGMMailJobInvalid(t *testing.T) {
	r := newMailJobTest(t, "pending", nil)
	if err := db.Where("job_id=?", r.JobId).Delete(&model.MailDeliveryTarget{}).Error; err != nil {
		t.Fatal(err)
	}
	if ok, err := RunGMMailBatch(context.Background(), nil); ok || err == nil {
		t.Fatal(ok, err)
	}
	if err := db.Exec("CREATE TRIGGER no_log BEFORE INSERT ON gm_ops_logs BEGIN SELECT RAISE(ABORT,'interrupt'); END").Error; err != nil {
		t.Fatal(err)
	}
	if _, c := ResumeGMMailJob(r); c != code.MailFailed {
		t.Fatal(c)
	}
	j, c := GMMailJob(&pb.GmMailQueryRequest{JobId: r.JobId})
	if c != code.OK || j.Status != "paused" || j.ConsecutiveFailures != 1 {
		t.Fatal(j, c)
	}
}

// TestGMMailJobExtraTarget 剩余人数正好一整批时，多出的目标不能被静默遗留。
func TestGMMailJobExtraTarget(t *testing.T) {
	r := newMailJobTest(t, "running", nil)
	batch := min(500, max(1, MailSettings().DeliveryBatch))
	// 已成功一人，原名单中已有角色 2，再补一整批构造多一人的异常。
	if err := db.Model(&model.MailDeliveryJob{}).Where("id=?", r.JobId).Update("total", batch+1).Error; err != nil {
		t.Fatal(err)
	}
	extra := make([]model.MailDeliveryTarget, batch)
	for i := range extra {
		extra[i] = model.MailDeliveryTarget{JobID: r.JobId, PlayerID: int64(i + 3), UID: int64(i + 4)}
	}
	if err := db.Create(&extra).Error; err != nil {
		t.Fatal(err)
	}
	if ok, err := RunGMMailBatch(context.Background(), func(GMMailNotification) { t.Error("名单异常仍推送") }); ok || err == nil {
		t.Fatal(ok, err)
	}
	j, c := GMMailJob(&pb.GmMailQueryRequest{JobId: r.JobId})
	if c != code.OK || j.Status != "paused" || j.Success != 1 || j.Failed != int64(batch) || j.ConsecutiveFailures != 1 {
		t.Fatal(j, c)
	}
	var n int64
	if err := db.Model(&model.MailDeliveryTarget{}).Count(&n).Error; err != nil || n != int64(batch+1) {
		t.Fatal(n, err)
	}
	if err := db.Model(&model.PlayerMail{}).Count(&n).Error; err != nil || n != 0 {
		t.Fatal(n, err)
	}
}
