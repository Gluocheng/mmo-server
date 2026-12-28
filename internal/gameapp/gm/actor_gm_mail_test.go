package gm

import (
	"github.com/example/mmo-server/internal/code"
	"github.com/example/mmo-server/internal/gmmail"
	"github.com/example/mmo-server/internal/persistence"
	"github.com/example/mmo-server/internal/persistence/model"
	pb "github.com/example/mmo-server/internal/protocolpb/gen"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/wrapperspb"
	"strings"
	"testing"
)

// TestGMMailAudit 验证新入口拒绝旧请求、绑定路由、空服任务直接结束、重放和拒绝分开审计。
func TestGMMailAudit(t *testing.T) {
	db := persistence.UseMemoryDBForTest(t)
	user := model.GMUser{ID: 19, Username: "operator", Role: "admin"}
	if e := db.Create(&user).Error; e != nil {
		t.Fatal(e)
	}
	a := gmmail.Access{UserID: 19, Username: user.Username, Role: user.Role, Route: "test", TargetID: strings.Repeat("d", 64)}
	r := &pb.GmMailSendRequest{RequestId: a.TargetID + ":5a52cb7c-64aa-449a-8bf5-068e239c3fb3", Operator: "forged", Title: "通知", Content: "secret-marker"}
	raw, _ := proto.Marshal(r)
	if _, c := dispatchMail("test", wrapperspb.Bytes(raw), nil); c == 0 {
		t.Fatal("旧请求通过")
	}
	send := func(op, route string, want int32) *pb.GmMailSendResponse {
		t.Helper()
		in, e := gmmail.Encode(op, a, r, 0)
		if e != nil {
			t.Fatal(e)
		}
		out, c := dispatchMail(route, in, nil)
		if c != want {
			t.Fatalf("want %v, got %v", want, c)
		}
		if c != 0 {
			return nil
		}
		data, _ := proto.Marshal(out)
		reply, _, ok := gmmail.DecodeReply(data, op, a)
		if !ok {
			t.Fatal("响应校验失败")
		}
		return reply.(*pb.GmMailSendResponse)
	}
	send("send-all", "other", code.MailConflict)
	result := send("send-all", "test", 0)
	job, c := persistence.GMMailJob(&pb.GmMailQueryRequest{JobId: result.JobId})
	if c != code.OK || job.Total != 0 || job.Status != "completed" {
		t.Fatal(job, c)
	}
	if !proto.Equal(result, send("send-all", "test", 0)) {
		t.Fatal("重放改变任务号")
	}
	r.PlayerId = 1
	send("send", "test", code.MailConflict)
	var logs []model.GMOpLog
	if e := db.Order("id").Find(&logs).Error; e != nil {
		t.Fatal(e)
	}
	if len(logs) != 3 || logs[0].Action != persistence.GMActionMailSendAll || logs[0].ResultCode != 0 || logs[1].Action != "mail.send-all.replay" || logs[2].Action != "mail.send.reject" || logs[2].TargetPlayerID != 1 || logs[2].ResultCode != code.MailConflict {
		t.Fatal(logs)
	}
	for _, log := range logs {
		if log.Operator != "operator" || strings.Contains(log.Detail, "secret-marker") || !strings.Contains(log.Detail, "userId=19") {
			t.Fatal("审计归属或脱敏异常")
		}
	}
}
