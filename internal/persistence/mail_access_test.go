package persistence

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/example/mmo-server/internal/code"
	"github.com/example/mmo-server/internal/gmmail"
	"github.com/example/mmo-server/internal/persistence/model"
	pb "github.com/example/mmo-server/internal/protocolpb/gen"
	"google.golang.org/protobuf/proto"
	"gorm.io/gorm"
)

// newVerifiedMailUser 只从本轮内存库创建操作者，账号和目标需同时有效。
func newVerifiedMailUser(t *testing.T) gmmail.Access {
	t.Helper()
	user := model.GMUser{ID: 9007199254740993, Username: "reviewer", Role: GMRoleAdmin}
	if e := db.Create(&user).Error; e != nil {
		t.Fatal(e)
	}
	return gmmail.Access{UserID: user.ID, Username: user.Username, Role: user.Role, TargetID: strings.Repeat("d", 64), Route: "test"}
}

// TestMailAccessRollback 创建审计失败必须回滚收件、全服任务和名单，且不得发送提交后通知。
func TestMailAccessRollback(t *testing.T) {
	for _, op := range []string{"send", "send-all"} {
		t.Run(op, func(t *testing.T) {
			UseMemoryDBForTest(t)
			user := newVerifiedMailUser(t)
			if e := db.Create(&model.Player{PlayerID: 17, UID: 15, Name: "recipient"}).Error; e != nil {
				t.Fatal(e)
			}
			fail := true
			if e := db.Callback().Create().Before("gorm:create").Register("isolate:mail-audit", func(tx *gorm.DB) {
				if fail && tx.Statement.Table == "gm_ops_logs" {
					tx.AddError(errors.New("denied audit"))
				}
			}); e != nil {
				t.Fatal(e)
			}
			req := &pb.GmMailSendRequest{RequestId: user.TargetID + ":9210b2ff-3add-4258-9ddf-f8d318a2eebd", Title: "test", Content: "private-body"}
			if op == "send" {
				req.PlayerId = 17
			}
			pushes := 0
			run := func(a gmmail.Access, want int32) proto.Message {
				t.Helper()
				v, c := ManageMail(context.Background(), op, a, req, func(GMMailNotification) { pushes++ })
				if c != want {
					t.Fatalf("got %d, want %d", c, want)
				}
				return v
			}
			run(user, code.MailFailed)
			if pushes != 0 {
				t.Fatal("回滚后仍然通知")
			}
			for _, row := range []any{&model.Mail{}, &model.PlayerMail{}, &model.MailDeliveryJob{}, &model.MailDeliveryTarget{}, &model.GMOpLog{}} {
				var n int64
				if e := db.Model(row).Count(&n).Error; e != nil || n != 0 {
					t.Fatalf("回滚后遗留 %T", row)
				}
			}
			fail = false
			// 模拟提交已落库但本地未获得确认，必须经同库同账号回查且不重复记创建。
			pool, e := db.DB()
			if e != nil {
				t.Fatal(e)
			}
			orig := db.Statement.ConnPool
			fault := &lostResumeAckPool{DB: pool}
			db.Statement.ConnPool = fault
			sent := run(user, code.OK)
			db.Statement.ConnPool = orig
			if !fault.lost {
				t.Fatal("未注入丢回执")
			}
			var logs []model.GMOpLog
			if e := db.Find(&logs).Error; e != nil || len(logs) != 1 || logs[0].Action != "mail."+op || strings.Contains(logs[0].Detail, req.Content) {
				t.Fatal("创建审计错误")
			}
			if again := run(user, code.OK); !proto.Equal(sent, again) {
				t.Fatal("重放编号变化")
			}
			bad := user
			bad.Role = GMRoleOperator
			run(bad, code.GmForbidden)
			if e := db.Model(&model.GMUser{}).Where("id=?", user.UserID).Update("disabled", true).Error; e != nil {
				t.Fatal(e)
			}
			run(user, code.GmForbidden)
		})
	}
}

// TestMailBoundResume 恢复成功后再次暂停，旧回执只还原当时结果。不能跨用户、目标或权限读取。
func TestMailBoundResume(t *testing.T) {
	req := newMailJobTest(t, "paused", nil)
	a := newVerifiedMailUser(t)
	ctx := context.Background()
	req.RequestId = a.TargetID + ":023cffce-b1e6-40f5-bda5-510e6cfed8f2"
	if err := db.Model(&model.MailDeliveryJob{}).Where("id=?", req.JobId).Update("last_error", "private-marker").Error; err != nil {
		t.Fatal(err)
	}
	do := func(actor gmmail.Access, want int32) proto.Message {
		t.Helper()
		out, c := ManageMail(ctx, "resume", actor, req, nil)
		if c != want {
			t.Fatalf("got %d want %d", c, want)
		}
		return out
	}
	got := do(a, code.OK)
	if strings.Contains(got.(*pb.GmMailJobResponse).LastError, "private-marker") {
		t.Fatal("历史错误泄露")
	}
	if e := db.Model(&model.MailDeliveryJob{}).Where("id=?", req.JobId).Updates(map[string]any{"pause_version": 2, "status": "paused"}).Error; e != nil {
		t.Fatal(e)
	}
	if again := do(a, code.OK); !proto.Equal(again, got) {
		t.Fatal("恢复回执被新状态覆盖")
	}
	b := a
	b.TargetID = strings.Repeat("a", 64)
	alt := req.RequestId
	req.RequestId = b.TargetID + alt[64:]
	do(b, code.MailConflict)
	req.RequestId = alt
	b = a
	b.UserID = 2
	b.Username = "other"
	if e := db.Create(&model.GMUser{ID: b.UserID, Username: b.Username, Role: b.Role}).Error; e != nil {
		t.Fatal(e)
	}
	do(b, code.MailConflict)
	if e := db.Model(&model.GMUser{}).Where("id=?", a.UserID).Update("disabled", true).Error; e != nil {
		t.Fatal(e)
	}
	do(a, code.GmForbidden)
	job, c := GMMailJob(&pb.GmMailQueryRequest{JobId: req.JobId})
	if c != code.OK || job.Status != "paused" || job.PauseVersion != 2 {
		t.Fatal("误恢复了新一轮暂停")
	}
}

// TestMailHistoryRedaction 完整保留大整数归属核对，只允许合格的道具快照进入响应。
func TestMailHistoryRedaction(t *testing.T) {
	const id = 9007199254740993
	if got := SafeClaimItems(`[{"ID":22,"MailID":9007199254740993,"ItemID":10,"Count":2}]`, id); got != `[{"ItemID":10,"Count":2}]` {
		t.Fatal(got)
	}
	for _, s := range []string{"private-marker", "[]", `[{"ItemID":1,"Count":2,"password":"private-marker"}]`, `[{"MailID":9007199254740992,"ItemID":10,"Count":1}]`, `[{"ItemID":1,"Count":0}]`, `[{"ItemID":1,"Count":2,"Count":3}]`} {
		if SafeClaimItems(s, id) != "" {
			t.Fatal("损坏或越权快照被接受")
		}
	}
	historical := &pb.GmMailJobResponse{JobId: 1, MailId: 2, LastError: "private-marker", Status: "pending", PauseVersion: 1}
	raw, err := proto.Marshal(historical)
	if err != nil {
		t.Fatal(err)
	}
	out, c := resumeResult(model.MailResumeReceipt{RequestHash: "h", Response: raw}, "h")
	if c != code.OK || strings.Contains(out.LastError, "private-marker") {
		t.Fatal("历史恢复快照泄露")
	}
}
