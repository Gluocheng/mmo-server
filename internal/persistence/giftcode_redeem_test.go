package persistence

import (
	"bytes"
	"context"
	"fmt"
	"log"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	gcruntime "github.com/example/mmo-server/gameconfig/pkg/runtime"
	"github.com/example/mmo-server/internal/code"
	"github.com/example/mmo-server/internal/gtime"
	"github.com/example/mmo-server/internal/persistence/model"
	pb "github.com/example/mmo-server/internal/protocolpb/gen"
	"github.com/google/uuid"
	"google.golang.org/protobuf/proto"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

const redeemTestCode = "GC-0123456789ABCDEF"

// redeemFixture 仅使用本轮内存库和临时 Redis，包含同一账号的两个角色与其他账号。
func redeemFixture(t *testing.T) (*gorm.DB, *miniredis.Miniredis) {
	t.Helper()
	store := UseMemoryDBForTest(t)
	if store.Dialector.Name() == "sqlite" {
		pool, err := store.DB()
		if err != nil {
			t.Fatal(err)
		}
		pool.SetMaxOpenConns(1)
	}
	mr := UseRedisForTest(t)
	if err := gcruntime.SeedDemoItems(context.Background(), store); err != nil {
		t.Fatal(err)
	}
	for _, row := range []any{
		&[]model.Player{{PlayerID: 7, UID: 51, Name: "甲"}, {PlayerID: 8, UID: 51, Name: "乙"}, {PlayerID: 9, UID: 52, Name: "丙"}},
		&model.GiftCodeBatch{ID: 2, Status: "active", Name: "测试"},
		&model.GiftCode{ID: 1, BatchID: 2, Code: redeemTestCode, Status: "active", MaxRedemptions: 1},
		&[]model.GiftCodeItem{{CodeID: 1, ItemID: 2001, Count: 1}, {CodeID: 1, ItemID: 1001, Count: 2}},
	} {
		if err := store.Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}
	return store, mr
}

// redeemReq 每次生成新的操作号，重试显式复用同一份请求。
func redeemReq(uid, player int64) *pb.GiftCodeRedeemRequest {
	return &pb.GiftCodeRedeemRequest{PlayerId: player, Code: redeemTestCode, RequestId: fmt.Sprintf("%d:%s", uid, uuid.NewString())}
}

// redeemCheck 核对库存、流水、系统邮件、收件记录和附件成组提交。
func redeemCheck(t *testing.T, store *gorm.DB, want int64) {
	t.Helper()
	var consumed int64
	if err := store.Model(&model.GiftCode{}).Select("SUM(redeemed_count)").Scan(&consumed).Error; err != nil || consumed != want {
		t.Fatalf("库存错误 %d: %v", consumed, err)
	}
	for _, row := range []struct {
		table any
		n     int64
	}{
		{&model.GiftCodeRedemption{}, want}, {&model.Mail{}, want}, {&model.MailAttachment{}, 2 * want}, {&model.PlayerMail{}, want},
	} {
		var count int64
		if err := store.Model(row.table).Count(&count).Error; err != nil || count != row.n {
			t.Fatalf("%T=%d want %d err=%v", row.table, count, row.n, err)
		}
	}
}

// TestGiftRedeemReplay 重放优先于配表和状态；同号异码、同号换角色不能重新选择收件人。
func TestGiftRedeemReplay(t *testing.T) {
	store, _ := redeemFixture(t)
	ctx := context.Background()
	req := redeemReq(51, 7)
	var notices []GMMailNotification
	notify := func(n GMMailNotification) { notices = append(notices, n) }
	original, c := RedeemGiftCode(ctx, 51, req, notify)
	if c != code.OK || original.GetMailId() < 1 || original.PlayerMailId < 1 || len(original.Items) != 2 || original.Items[0].ItemId != 1001 || original.Items[0].Count != 2 || original.Items[1].ItemId != 2001 {
		t.Fatal(original, c)
	}
	if len(notices) != 1 || notices[0] != (GMMailNotification{UID: 51, PlayerID: 7, PlayerMailID: original.PlayerMailId}) {
		t.Fatal(notices)
	}
	var m model.Mail
	if err := store.First(&m, original.MailId).Error; err != nil || m.Source != "system" || m.MailType != "system" || m.BusinessID != "giftcode:1:51" {
		t.Fatal(err, m)
	}
	if err := store.Model(&model.GiftCodeBatch{}).Where("id=?", 2).Update("status", "disabled").Error; err != nil {
		t.Fatal(err)
	}
	gcruntime.BuildFromItems(nil, 2)
	if out, c := RedeemGiftCode(ctx, 51, req, notify); c != code.OK || !proto.Equal(original, out) {
		t.Fatal(out, c)
	}
	req.Code = "GC-ZZZZZZZZZZZZZZZZ"
	if _, c := RedeemGiftCode(ctx, 51, req, notify); c != code.GmOperationConflict {
		t.Fatal(c)
	}
	req.Code, req.PlayerId = redeemTestCode, 8
	if _, c := RedeemGiftCode(ctx, 51, req, notify); c != code.GmOperationConflict {
		t.Fatal(c)
	}
	if _, c := RedeemGiftCode(ctx, 51, redeemReq(51, 8), notify); c != code.GmGiftCodeUsed {
		t.Fatal(c)
	}
	if _, c := RedeemGiftCode(ctx, 52, redeemReq(52, 9), notify); c != code.GmGiftCodeExhausted {
		t.Fatal(c)
	}
	if len(notices) != 1 {
		t.Fatal(notices)
	}
	redeemCheck(t, store, 1)
}

// TestGiftRedeemWindow 起始时刻可以兑换，结束和单码过期时刻均不再允许。
func TestGiftRedeemWindow(t *testing.T) {
	now := gtime.Now()
	end := now.Add(time.Hour)
	b := model.GiftCodeBatch{Status: "active", StartsAt: &now, EndsAt: &end}
	g := model.GiftCode{Status: "active", MaxRedemptions: 1}
	if redeemWindowOpen(now.Add(-time.Nanosecond), b, g) || !redeemWindowOpen(now, b, g) || redeemWindowOpen(end, b, g) {
		t.Fatal("批次窗口应为左闭右开")
	}
	g.ExpiresAt = &now
	if redeemWindowOpen(now, b, g) {
		t.Fatal("单码已过期")
	}
}

// TestGiftRedeemUnavailable 失效配置、停用和过期不扣库存、不建邮件、不占用流水号。
func TestGiftRedeemUnavailable(t *testing.T) {
	now := gtime.Now()
	for _, tc := range []struct {
		name   string
		table  any
		column string
		value  any
	}{
		{"批次未开始", &model.GiftCodeBatch{}, "starts_at", now.Add(time.Hour)},
		{"批次已结束", &model.GiftCodeBatch{}, "ends_at", now.Add(-time.Hour)},
		{"批次停用", &model.GiftCodeBatch{}, "status", "disabled"},
		{"单码停用", &model.GiftCode{}, "status", "disabled"},
		{"单码过期", &model.GiftCode{}, "expires_at", now.Add(-time.Minute)},
		{"道具数量错误", &model.GiftCodeItem{}, "count", 0},
		{"超过空包容量", &model.GiftCodeItem{}, "count", 10000},
		{"配表移除", nil, "", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store, _ := redeemFixture(t)
			if tc.table == nil {
				gcruntime.BuildFromItems(nil, 2)
			} else if err := store.Model(tc.table).Where("1=1").Update(tc.column, tc.value).Error; err != nil {
				t.Fatal(err)
			}
			if out, c := RedeemGiftCode(context.Background(), 51, redeemReq(51, 7), nil); out != nil || c != code.GmGiftCodeExhausted {
				t.Fatal(out, c)
			}
			redeemCheck(t, store, 0)
		})
	}
}

// TestGiftRedeemOwnerAndFormat 逐字校验码、UID、非零标准 UUID 与玩家归属。
func TestGiftRedeemOwnerAndFormat(t *testing.T) {
	store, _ := redeemFixture(t)
	req := redeemReq(51, 7)
	for _, bad := range []string{"", "51:00000000-0000-0000-0000-000000000000", "51:AAAAAAAA-AAAA-AAAA-AAAA-AAAAAAAAAAAA", "051:" + uuid.NewString(), "52:" + uuid.NewString(), req.RequestId + " "} {
		if validRedeemID(51, bad) {
			t.Fatal("非法操作号")
		}
	}
	for _, bad := range []string{"GC-0123456789ABCDEI", "GC-0123456789ABCDEL", "GC-0123456789ABCDEO", "GC-0123456789ABCDEU", strings.ToLower(redeemTestCode), redeemTestCode + " "} {
		if redeemCodeFormat.MatchString(bad) {
			t.Fatal("不合法的 Crockford 编码")
		}
	}
	req.RequestId = "52:" + uuid.NewString()
	if _, c := RedeemGiftCode(context.Background(), 51, req, nil); c != code.GmBadRequest {
		t.Fatal(c)
	}
	if _, c := RedeemGiftCode(context.Background(), 51, redeemReq(51, 9), nil); c != code.PlayerNotFound {
		t.Fatal(c)
	}
	if err := store.Model(&model.Player{}).Where("player_id=?", 7).Update("deleted_at", gtime.Now()).Error; err != nil {
		t.Fatal(err)
	}
	if _, c := RedeemGiftCode(context.Background(), 51, redeemReq(51, 7), nil); c != code.PlayerNotFound {
		t.Fatal(c)
	}
	redeemCheck(t, store, 0)
}

// TestGiftRedeemRate 同 UID 多角色共用额度，格式错误也受限；存储故障不能绕过限流。
func TestGiftRedeemRate(t *testing.T) {
	store, mr := redeemFixture(t)
	ctx := context.Background()
	for i := range 10 {
		r := redeemReq(51, 7+int64(i%2))
		r.Code = "invalid"
		if _, c := RedeemGiftCode(ctx, 51, r, nil); c != code.GmGiftCodeInvalid {
			t.Fatal(i, c)
		}
	}
	req := redeemReq(51, 7)
	if _, c := RedeemGiftCode(ctx, 51, req, nil); c != code.LoginRateLimited {
		t.Fatal(c)
	}
	other := redeemReq(52, 9)
	other.Code = "GC-ZZZZZZZZZZZZZZZZ"
	if _, c := RedeemGiftCode(ctx, 52, other, nil); c != code.GmGiftCodeInvalid {
		t.Fatal(c)
	}
	mr.FastForward(time.Minute)
	mr.SetError("ERR test")
	if _, c := RedeemGiftCode(ctx, 51, req, nil); c != code.GmSessionUnavailable {
		t.Fatal(c)
	}
	redeemCheck(t, store, 0)
	mr.SetError("")
	if _, c := RedeemGiftCode(ctx, 51, req, nil); c != code.OK {
		t.Fatal(c)
	}
}

// TestGiftRedeemRollback 在收件、流水回填、最后扣库存三个位置失败，均需回滚且允许原号重试。
func TestGiftRedeemRollback(t *testing.T) {
	for _, step := range []string{"INSERT ON player_mails", "UPDATE ON gift_code_redemptions", "UPDATE ON gift_codes"} {
		t.Run(step, func(t *testing.T) {
			store, _ := redeemFixture(t)
			req := redeemReq(51, 7)
			var pushes int
			notify := func(GMMailNotification) { pushes++ }
			if err := store.Exec("CREATE TRIGGER fail BEFORE " + step + " BEGIN SELECT RAISE(ABORT,'test'); END").Error; err != nil {
				t.Fatal(err)
			}
			if out, c := RedeemGiftCode(context.Background(), 51, req, notify); out != nil || c != code.MailFailed || pushes != 0 {
				t.Fatal(out, c, pushes)
			}
			redeemCheck(t, store, 0)
			if err := store.Exec("DROP TRIGGER fail").Error; err != nil {
				t.Fatal(err)
			}
			if _, c := RedeemGiftCode(context.Background(), 51, req, notify); c != code.OK || pushes != 1 {
				t.Fatal(c, pushes)
			}
			redeemCheck(t, store, 1)
		})
	}
}

// TestGiftRedeemRace 100 个不同 UID 同时争抢最后一份；同一 UID 多角色则由账号维度防重。
func TestGiftRedeemRace(t *testing.T) {
	for _, sameUID := range []bool{false, true} {
		t.Run(fmt.Sprintf("同账号=%v", sameUID), func(t *testing.T) {
			store, _ := redeemFixture(t)
			players := []model.Player{{PlayerID: 7, UID: 51}, {PlayerID: 8, UID: 51}}
			expected := code.GmGiftCodeUsed
			if !sameUID {
				expected = code.GmGiftCodeExhausted
				players = nil
				for i := int64(100); i < 200; i++ {
					players = append(players, model.Player{PlayerID: i, UID: i, Name: fmt.Sprint(i)})
				}
				if err := store.Create(&players).Error; err != nil {
					t.Fatal(err)
				}
			} else if err := store.Model(&model.GiftCode{}).Where("id=?", 1).Update("max_redemptions", 2).Error; err != nil {
				t.Fatal(err)
			}
			var ready sync.WaitGroup
			ready.Add(len(players))
			start := make(chan struct{})
			results := make(chan int32, len(players))
			var notifications atomic.Int32
			for _, pl := range players {
				go func() {
					req := redeemReq(pl.UID, pl.PlayerID)
					ready.Done()
					<-start
					_, c := RedeemGiftCode(context.Background(), pl.UID, req, func(GMMailNotification) { notifications.Add(1) })
					results <- c
				}()
			}
			ready.Wait()
			close(start)
			counts := map[int32]int{}
			for range players {
				counts[<-results]++
			}
			if counts[code.OK] != 1 || counts[expected] != len(players)-1 || notifications.Load() != 1 {
				t.Fatal(counts, notifications.Load())
			}
			redeemCheck(t, store, 1)
		})
	}
}

// TestGiftRedeemRequestRace 同号同参共享原邮件；两个角色用同一操作号抢不同码时也只能核销一个码。
func TestGiftRedeemRequestRace(t *testing.T) {
	for _, conflict := range []bool{false, true} {
		t.Run(fmt.Sprintf("异参=%v", conflict), func(t *testing.T) {
			store, _ := redeemFixture(t)
			first, second := redeemReq(51, 7), redeemReq(51, 7)
			second.RequestId = first.RequestId
			if conflict {
				second.PlayerId, second.Code = 8, "GC-ZZZZZZZZZZZZZZZZ"
				if err := store.Create(&model.GiftCode{ID: 2, BatchID: 2, Code: second.Code, Status: "active", MaxRedemptions: 1}).Error; err != nil {
					t.Fatal(err)
				}
				if err := store.Create(&[]model.GiftCodeItem{{CodeID: 2, ItemID: 2001, Count: 1}, {CodeID: 2, ItemID: 1001, Count: 2}}).Error; err != nil {
					t.Fatal(err)
				}
			}
			type result struct {
				out *pb.GiftCodeRedeemResponse
				c   int32
			}
			start := make(chan struct{})
			results := make(chan result, 2)
			var pushes atomic.Int32
			for _, req := range []*pb.GiftCodeRedeemRequest{first, second} {
				go func() {
					<-start
					out, c := RedeemGiftCode(context.Background(), 51, req, func(GMMailNotification) { pushes.Add(1) })
					results <- result{out, c}
				}()
			}
			close(start)
			a, b := <-results, <-results
			if a.c != code.OK {
				a, b = b, a
			}
			if a.c != code.OK || a.out.GetMailId() == 0 || pushes.Load() != 1 {
				t.Fatal(a.c, b.c, pushes.Load())
			}
			if conflict {
				if b.c != code.GmOperationConflict || b.out != nil {
					t.Fatal("同号异参没有拒绝", b.c)
				}
			} else if b.c != code.OK || !proto.Equal(a.out, b.out) {
				t.Fatal("同号重试未返回同一封邮件", b.c)
			}
			redeemCheck(t, store, 1)
		})
	}
}

// TestGiftRedeemRedaction 开启详细 SQL 日志后，成功、无效码和重复兑换都不能输出原码。
func TestGiftRedeemRedaction(t *testing.T) {
	store, _ := redeemFixture(t)
	old := store.Logger
	defer func() { store.Logger = old }()
	var logText bytes.Buffer
	store.Logger = logger.New(log.New(&logText, "", 0), logger.Config{LogLevel: logger.Info})
	missing := "GC-ZZZZZZZZZZZZZZZZ"
	for _, tc := range []struct {
		value string
		want  int32
	}{{redeemTestCode, code.OK}, {missing, code.GmGiftCodeInvalid}, {redeemTestCode, code.GmGiftCodeUsed}} {
		req := redeemReq(51, 7)
		req.Code = tc.value
		out, c := RedeemGiftCode(context.Background(), 51, req, nil)
		if c != tc.want || strings.Contains(out.String(), tc.value) {
			t.Fatal(c)
		}
	}
	var audits []model.GMOpLog
	if err := store.Find(&audits).Error; err != nil {
		t.Fatal(err)
	}
	var mails []model.Mail
	if err := store.Find(&mails).Error; err != nil {
		t.Fatal(err)
	}
	text := logText.String() + fmt.Sprint(audits, mails)
	if !strings.Contains(logText.String(), "gift_code_redemptions") || strings.Contains(text, redeemTestCode) || strings.Contains(text, missing) {
		t.Fatal("日志、审计或邮件脱敏检查失败")
	}
}
