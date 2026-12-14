package gm

import (
	"testing"

	"github.com/example/mmo-server/internal/code"
	"github.com/example/mmo-server/internal/persistence"
	"github.com/example/mmo-server/internal/persistence/model"
	pb "github.com/example/mmo-server/internal/protocolpb/gen"
)

// TestGMMailAudit 验证空服任务直接结束，成功和冲突均保留操作人和审计结果。
func TestGMMailAudit(t *testing.T) {
	db := persistence.UseMemoryDBForTest(t)
	actor := new(actorGMMail)
	r := &pb.GmMailSendRequest{RequestId: "audit", Operator: "operator", Title: "通知", Content: "正文"}
	result, c := actor.sendAll(r)
	if c != code.OK {
		t.Fatal(c)
	}
	job, c := persistence.GMMailJob(&pb.GmMailQueryRequest{JobId: result.JobId})
	if c != code.OK || job.Total != 0 || job.Status != "completed" {
		t.Fatal(job, c)
	}
	r.PlayerId = 1
	if _, c := actor.send(r); c != code.MailConflict {
		t.Fatal(c)
	}
	var logs []model.GMOpLog
	if err := db.Order("id").Find(&logs).Error; err != nil {
		t.Fatal(err)
	}
	if len(logs) != 2 || logs[0].Operator != "operator" || logs[0].Action != persistence.GMActionMailSendAll || logs[0].ResultCode != code.OK || logs[1].Action != persistence.GMActionMailSend || logs[1].TargetPlayerID != 1 || logs[1].ResultCode != code.MailConflict {
		t.Fatal(logs)
	}
}
