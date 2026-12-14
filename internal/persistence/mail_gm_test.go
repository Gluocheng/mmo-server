package persistence

import (
	"context"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/example/mmo-server/internal/code"
	"github.com/example/mmo-server/internal/persistence/model"
	pb "github.com/example/mmo-server/internal/protocolpb/gen"
)

// TestSystemMailSources 校验业务号只在同一来源内去重，全服邮件在后台列表仅出现一次。
func TestSystemMailSources(t *testing.T) {
	resetBagTestDB(t)
	ctx := context.Background()
	for i := int64(1); i <= 2; i++ {
		if err := db.Create(&model.Player{PlayerID: i, UID: i}).Error; err != nil {
			t.Fatal(err)
		}
	}
	req := &pb.GmMailSendRequest{RequestId: "event", Title: "活动", Content: "奖励"}
	if _, c := SendSystemMail(ctx, "gm", req, true, nil); c != code.MailInvalid {
		t.Fatal(c)
	}
	for _, source := range []string{"system", "activity"} {
		out, c := SendSystemMail(ctx, source, req, true, nil)
		if c != code.OK || out.JobId == 0 {
			t.Fatal(out, c)
		}
		if ok, err := RunGMMailBatch(ctx, nil); !ok || err != nil {
			t.Fatal(ok, err)
		}
		again, c := SendSystemMail(ctx, source, req, true, nil)
		if c != code.OK || again.JobId != out.JobId {
			t.Fatal(again, c)
		}
	}
	list, c := GMMailList(&pb.GmMailQueryRequest{})
	if c != code.OK || list.Total != 2 || len(list.List) != 2 || list.List[0].Source == list.List[1].Source {
		t.Fatal(list, c)
	}
}

// TestGMMailPersonal 验证重复投递、附件归并、个人归属和后台流水查询。
func TestGMMailPersonal(t *testing.T) {
	resetBagTestDB(t)
	ctx := context.Background()
	if err := db.Create(&model.Player{PlayerID: 1, UID: 2}).Error; err != nil {
		t.Fatal(err)
	}
	r := &pb.GmMailSendRequest{RequestId: "one", PlayerId: 1, Title: strings.Repeat("信", 64), Content: "正文", Items: []*pb.MailItem{{ItemId: 10, Count: 1}, {ItemId: 10, Count: 2}}}
	var notes []GMMailNotification
	notify := func(n GMMailNotification) { notes = append(notes, n) }
	first, c := SendGMMail(ctx, r, false, notify)
	if c != code.OK || first.PlayerMailId <= 0 {
		t.Fatal(first, c)
	}
	r.Items = []*pb.MailItem{{ItemId: 10, Count: 3}}
	second, c := SendGMMail(ctx, r, false, notify)
	if c != code.OK || second.PlayerMailId != first.PlayerMailId || len(notes) != 1 || notes[0] != (GMMailNotification{2, 1, first.PlayerMailId}) {
		t.Fatal(second, c, notes)
	}
	r.Content = "变更"
	if _, c := SendGMMail(ctx, r, false, nil); c != code.MailConflict {
		t.Fatal(c)
	}
	r.PlayerId = 0
	if _, c := SendGMMail(ctx, r, true, nil); c != code.MailConflict {
		t.Fatal(c)
	}
	r.RequestId = "missing"
	r.PlayerId = 99
	if _, c := SendGMMail(ctx, r, false, nil); c != code.PlayerNotFound {
		t.Fatal(c)
	}
	list, c := GMMailList(&pb.GmMailQueryRequest{})
	if c != 0 || list.Total != 1 || len(list.List) != 1 {
		t.Fatal(list, c)
	}
	v := list.List[0]
	if v.PlayerMailId != first.PlayerMailId || v.ExpireAt-v.CreatedAt != 30*86400 || len(v.Items) != 1 || v.Items[0].Count != 3 {
		t.Fatal(v)
	}
	if err := db.Create(&model.MailClaimLog{PlayerID: 1, MailID: first.MailId, PlayerMailID: first.PlayerMailId, Items: "[]"}).Error; err != nil {
		t.Fatal(err)
	}
	claims, c := GMMailClaims(&pb.GmMailQueryRequest{PlayerId: 1})
	if c != 0 || claims.Total != 1 || claims.List[0].PlayerMailId != first.PlayerMailId {
		t.Fatal(claims, c)
	}
}

// TestGMMailInvalid 覆盖长度、道具有效性、合并溢出与种类上限。
func TestGMMailInvalid(t *testing.T) {
	resetBagTestDB(t)
	r := &pb.GmMailSendRequest{RequestId: "bad", Title: "信", Content: "正文"}
	invalid := func() {
		t.Helper()
		if _, c := SendGMMail(context.Background(), r, true, nil); c != code.MailInvalid {
			t.Fatal(r, c)
		}
	}
	r.Title = strings.Repeat("信", 65)
	invalid()
	r.Title = "信"
	r.Content = strings.Repeat("字", 2001)
	invalid()
	r.Content = "正文"
	r.Items = []*pb.MailItem{{ItemId: math.MaxInt32, Count: 1}}
	invalid()
	r.Items = []*pb.MailItem{{ItemId: 10, Count: math.MaxInt32}, {ItemId: 10, Count: 1}}
	invalid()
	r.Items = nil
	for i := int32(1); i <= 11; i++ {
		r.Items = append(r.Items, &pb.MailItem{ItemId: i, Count: 1})
	}
	if _, ok := normalizeGMMail(r, true); ok {
		t.Fatal("附件种类超限")
	}
}

// TestGMMailRecovery 模拟批中失败和进程重启，确认名单固定且事务回滚不产生通知。
func TestGMMailRecovery(t *testing.T) {
	resetBagTestDB(t)
	ctx := context.Background()
	now := time.Now()
	players := []model.Player{{PlayerID: 502, UID: 2, DeletedAt: &now}}
	for i := int64(1); i <= 501; i++ {
		players = append(players, model.Player{PlayerID: i, UID: i + 10})
	}
	if err := db.CreateInBatches(players, 100).Error; err != nil {
		t.Fatal(err)
	}
	req := &pb.GmMailSendRequest{RequestId: "all", Title: "公告", Content: "全服"}
	out, c := SendGMMail(ctx, req, true, nil)
	if c != 0 || out.JobId <= 0 {
		t.Fatal(out, c)
	}
	q := &pb.GmMailQueryRequest{JobId: out.JobId}
	if err := db.Create(&model.Player{PlayerID: 503, UID: 3}).Error; err != nil {
		t.Fatal(err)
	}
	again, c := SendGMMail(ctx, req, true, nil)
	if c != 0 || again.JobId != out.JobId {
		t.Fatal(again, c)
	}
	if err := db.Exec("CREATE TRIGGER interrupt BEFORE INSERT ON player_mails WHEN NEW.player_id=2 BEGIN SELECT RAISE(ABORT,'test'); END").Error; err != nil {
		t.Fatal(err)
	}
	seen := map[int64]int{}
	notify := func(n GMMailNotification) { seen[n.PlayerID]++ }
	if _, err := RunGMMailBatch(ctx, notify); err == nil || len(seen) != 0 {
		t.Fatal(err, seen)
	}
	j, c := GMMailJob(q)
	if c != 0 || j.Total != 501 || j.Success != 0 || j.Retries != 1 || j.Failed != 500 || j.LastError == "" {
		t.Fatal(j, c)
	}
	if err := db.Exec("DROP TRIGGER interrupt").Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&model.MailDeliveryJob{}).Where("id = ?", out.JobId).UpdateColumn("updated_at", now.Add(-time.Minute)).Error; err != nil {
		t.Fatal(err)
	}
	for _, n := range []int64{500, 501} {
		if ok, err := RunGMMailBatch(ctx, notify); !ok || err != nil {
			t.Fatal(ok, err)
		}
		j, c = GMMailJob(q)
		if c != 0 || j.Success != n || j.Failed != 0 || int64(len(seen)) != n {
			t.Fatal(j, c, len(seen))
		}
	}
	if j.Status != "completed" || seen[502] != 0 || seen[503] != 0 {
		t.Fatal(j)
	}
	if ok, err := RunGMMailBatch(ctx, notify); ok || err != nil {
		t.Fatal(ok, err)
	}
	list, c := GMMailList(&pb.GmMailQueryRequest{})
	if c != 0 || list.Total != 1 || list.List[0].JobId != out.JobId {
		t.Fatal(list, c)
	}
}
