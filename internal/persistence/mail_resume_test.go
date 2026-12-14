package persistence

import (
	"context"
	"database/sql"
	"errors"
	"testing"

	"github.com/example/mmo-server/internal/code"
	"github.com/example/mmo-server/internal/persistence/model"
	pb "github.com/example/mmo-server/internal/protocolpb/gen"
	"google.golang.org/protobuf/proto"
	"gorm.io/gorm"
)

// checkResumeRecords 核对每次独立操作仅产生一对审计和凭证。
func checkResumeRecords(t *testing.T, want int64) {
	t.Helper()
	var n int64
	if err := db.Model(&model.GMOpLog{}).Where("action=?", GMActionMailResume).Count(&n).Error; err != nil || n != want {
		t.Fatal("审计", n, err)
	}
	if err := db.Model(&model.MailResumeReceipt{}).Count(&n).Error; err != nil || n != want {
		t.Fatal("凭证", n, err)
	}
}

// TestMailResumeReplay 同号并发只恢复一次，下一轮暂停不能被旧请求解除。
func TestMailResumeReplay(t *testing.T) {
	r := newMailJobTest(t, "paused", nil)
	results := make(chan *pb.GmMailJobResponse, 2)
	for range 2 {
		go func() {
			out, c := ResumeGMMailJob(r)
			if c != code.OK {
				t.Error(c)
			}
			results <- out
		}()
	}
	a, b := <-results, <-results
	if !proto.Equal(a, b) || a.GetStatus() != "pending" || a.PauseVersion != 1 {
		t.Fatal(a, b)
	}
	checkResumeRecords(t, 1)
	// 缺失目标会让投递器立即再次暂停。
	if err := db.Where("job_id=?", r.JobId).Delete(&model.MailDeliveryTarget{}).Error; err != nil {
		t.Fatal(err)
	}
	if ok, err := RunGMMailBatch(context.Background(), nil); ok || err == nil {
		t.Fatal(ok, err)
	}
	if out, c := ResumeGMMailJob(r); c != code.OK || !proto.Equal(a, out) {
		t.Fatal(out, c)
	}
	r.PauseVersion = 2
	if _, c := ResumeGMMailJob(r); c != code.MailConflict {
		t.Fatal(c)
	}
	checkResumeRecords(t, 1)
	r.RequestId = "late"
	r.PauseVersion = 1
	if _, c := ResumeGMMailJob(r); c != code.MailConflict {
		t.Fatal(c)
	}
	j, c := GMMailJob(&pb.GmMailQueryRequest{JobId: r.JobId})
	if c != code.OK || j.Status != "paused" || j.PauseVersion != 2 {
		t.Fatal(j, c)
	}
	if err := db.Create(&model.MailDeliveryTarget{JobID: r.JobId, PlayerID: 2, UID: 3}).Error; err != nil {
		t.Fatal(err)
	}
	r.PauseVersion = 2
	r.RequestId = "fresh"
	if out, c := ResumeGMMailJob(r); c != code.OK || out.Status != "pending" {
		t.Fatal(out, c)
	}
	checkResumeRecords(t, 3)
}

// lostResumeAckPool 仅在测试的首笔真实提交成功后丢弃回执。
type lostResumeAckPool struct {
	*sql.DB
	lost bool
}
type lostResumeAckTx struct {
	*sql.Tx
	pool *lostResumeAckPool
}

// BeginTx 保留后续核实事务的正常提交行为。
func (p *lostResumeAckPool) BeginTx(ctx context.Context, opts *sql.TxOptions) (gorm.ConnPool, error) {
	tx, err := p.DB.BeginTx(ctx, opts)
	if err != nil || p.lost {
		return tx, err
	}
	return &lostResumeAckTx{tx, p}, nil
}

// Commit 让业务层收到错误，但数据库已经持久化操作结果。
func (tx *lostResumeAckTx) Commit() error {
	if err := tx.Tx.Commit(); err != nil {
		return err
	}
	tx.pool.lost = true
	return errors.New("模拟提交回执丢失")
}

// TestMailResumeLostAck 从已提交的凭证恢复结果，不能补写失败审计。
func TestMailResumeLostAck(t *testing.T) {
	r := newMailJobTest(t, "paused", nil)
	verifyResumeLostAck(t, r)
	checkResumeRecords(t, 1)
}

// verifyResumeLostAck 让内存库和隔离 MySQL 走同一条故障路径。
func verifyResumeLostAck(t *testing.T, r *pb.GmMailResumeRequest) {
	t.Helper()
	pool, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	orig := db.Statement.ConnPool
	defer func() { db.Statement.ConnPool = orig }()
	fault := &lostResumeAckPool{DB: pool}
	db.Statement.ConnPool = fault
	out, c := ResumeGMMailJob(r)
	if !fault.lost || c != code.OK || out.Status != "pending" {
		t.Fatal(fault.lost, out, c)
	}
	if again, c := ResumeGMMailJob(r); c != code.OK || !proto.Equal(out, again) {
		t.Fatal(again, c)
	}
}

// TestMailResumeRollback 凭证写入失败时回滚状态和审计，允许原请求重试。
func TestMailResumeRollback(t *testing.T) {
	r := newMailJobTest(t, "paused", nil)
	if err := db.Exec("CREATE TRIGGER fail_receipt BEFORE INSERT ON mail_resume_receipts BEGIN SELECT RAISE(ABORT,'interrupt'); END").Error; err != nil {
		t.Fatal(err)
	}
	if _, c := ResumeGMMailJob(r); c != code.MailFailed {
		t.Fatal(c)
	}
	checkResumeRecords(t, 0)
	j, c := GMMailJob(&pb.GmMailQueryRequest{JobId: r.JobId})
	if c != code.OK || j.Status != "paused" {
		t.Fatal(j, c)
	}
	if err := db.Exec("DROP TRIGGER fail_receipt").Error; err != nil {
		t.Fatal(err)
	}
	if _, c := ResumeGMMailJob(r); c != code.OK {
		t.Fatal(c)
	}
	checkResumeRecords(t, 1)
}

// TestMailResumeMigration 重复迁移只补齐旧暂停任务的版本。
func TestMailResumeMigration(t *testing.T) {
	r := newMailJobTest(t, "paused", nil)
	for _, version := range []int64{0, 3} {
		if err := db.Model(&model.MailDeliveryJob{}).Where("id=?", r.JobId).UpdateColumn("pause_version", version).Error; err != nil {
			t.Fatal(err)
		}
		if err := autoMigrateModels(db); err != nil {
			t.Fatal(err)
		}
		j, c := GMMailJob(&pb.GmMailQueryRequest{JobId: r.JobId})
		if c != code.OK || j.PauseVersion != max(version, 1) {
			t.Fatal(j, c)
		}
	}
}
