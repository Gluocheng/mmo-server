package persistence

import (
	"bytes"
	"context"
	"fmt"
	"log"
	"math"
	"strings"
	"testing"
	"time"

	gcruntime "github.com/example/mmo-server/gameconfig/pkg/runtime"
	"github.com/example/mmo-server/gameconfig/pkg/schema"
	"github.com/example/mmo-server/internal/code"
	"github.com/example/mmo-server/internal/persistence/model"
	pb "github.com/example/mmo-server/internal/protocol"
	"google.golang.org/protobuf/proto"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// giftID 构造稳定且非零的全局操作号。
func giftID(n int) string { return fmt.Sprintf("gm:1191a4cb-89b8-4feb-85e1-%012d", n) }

// giftFixture 用真实权限和单连接内存库，避免并发用例访问不同 SQLite 实例。
func giftFixture(t *testing.T) (*gorm.DB, *pb.GmGiftCodeCreateRequest) {
	t.Helper()
	tx, a := testGMWrite(t)
	// 配置库与运行时快照同源，模拟两种共包道具和另一类单件占一格的奖励。
	if err := tx.Create(&[]schema.CfgBagType{{ID: 2, Name: "消耗品", SlotCount: 32}, {ID: 3, Name: "装备", SlotCount: 32}}).Error; err != nil {
		t.Fatal(err)
	}
	if err := tx.Create(&[]schema.CfgItem{
		{ID: 101, Name: "奖励", MaxStack: 99, Stackable: true, BagType: 2},
		{ID: 102, Name: "奖励二", MaxStack: 99, Stackable: true, BagType: 2},
		{ID: 103, Name: "装备", MaxStack: 1, BagType: 3},
	}).Error; err != nil {
		t.Fatal(err)
	}
	if err := gcruntime.Load(context.Background(), tx); err != nil {
		t.Fatal(err)
	}
	return tx, &pb.GmGiftCodeCreateRequest{Access: a, RequestId: giftID(1), Name: " 礼包 ", Count: 3, StartsAt: 1800000000, EndsAt: 1800000100, Items: []*pb.GmGiftCodeItem{{ItemId: 102, Count: 3}, {ItemId: 101, Count: 2}, {ItemId: 101, Count: 1}}}
}

// giftCount 对实际落库行数做断言，不打印包含明码的模型或查询参数。
func giftCount(t *testing.T, tx *gorm.DB, row any, want int64) {
	t.Helper()
	var n int64
	if err := tx.Model(row).Count(&n).Error; err != nil || n != want {
		t.Fatalf("%T count=%d want=%d err=%v", row, n, want, err)
	}
}

// TestGMGiftLifecycle 同参重放不重查已变更配置，不重复发码。检查数量、时间窗、审计和回执脱敏。
func TestGMGiftLifecycle(t *testing.T) {
	tx, r := giftFixture(t)
	ctx := context.Background()
	first, c := GMCreateGiftCodes(ctx, testOpsRoute, r)
	if c != code.OK || first.GetCount() != 3 || len(first.GetCodes()) != 3 || first.BatchId <= 0 || first.RequestId != r.RequestId {
		t.Fatal(c)
	}
	var b model.GiftCodeBatch
	if err := tx.First(&b, first.BatchId).Error; err != nil || b.Name != "礼包" || b.Status != "active" || b.CreatedBy != r.Access.Username || b.StartsAt.Unix() != r.StartsAt || b.EndsAt.Unix() != r.EndsAt {
		t.Fatal("批次内容错误")
	}
	giftCount(t, tx.Where("count = ?", 3), &model.GiftCodeItem{}, 6)
	giftCount(t, tx.Where("max_redemptions = 1 AND redeemed_count = 0 AND status = 'active'"), &model.GiftCode{}, 3)
	if err := tx.Delete(&schema.CfgItem{}, 101).Error; err != nil {
		t.Fatal(err)
	}
	r.Name = "礼包"
	r.MaxRedemptions = 1
	r.Items = []*pb.GmGiftCodeItem{{ItemId: 101, Count: 3}, {ItemId: 102, Count: 3}}
	again, c := GMCreateGiftCodes(ctx, testOpsRoute, r)
	if c != code.OK || !proto.Equal(first, again) {
		t.Fatal("规范化重放失败", c)
	}
	giftCount(t, tx, &model.GMOpLog{}, 1)
	var rec model.GMOpsReceipt
	if tx.First(&rec).Error != nil || rec.AuditID <= 0 || rec.OperatorID != r.Access.UserId || rec.RequestID != r.RequestId || rec.TargetID != r.Access.TargetId || rec.Op != GMGiftCreate {
		t.Fatal("回执绑定错误")
	}
	giftCount(t, tx.Where("id = ? AND action = ?", rec.AuditID, GMGiftCreate), &model.GMOpLog{}, 1)
	disabled := &pb.GmGiftCodeDisableRequest{Access: r.Access, RequestId: giftID(2), BatchId: first.BatchId, Reason: "停止发放 " + first.Codes[0].Code}
	for _, n := range []int{2, 2, 3} {
		disabled.RequestId = giftID(n)
		result, c := GMDisableGiftBatch(ctx, testOpsRoute, disabled)
		if c != code.OK || result.GetStatus() != "disabled" || result.GetRequestId() != disabled.RequestId {
			t.Fatal("停用失败", c)
		}
	}
	if tx.First(&b, first.BatchId).Error != nil || b.Status != "disabled" {
		t.Fatal("未停用批次")
	}
	giftCount(t, tx, &model.GMOpsReceipt{}, 3)
	giftCount(t, tx.Where("action = ?", GMGiftDisable), &model.GMOpLog{}, 2)
	disabled.Reason = "改动"
	if out, c := GMDisableGiftBatch(ctx, testOpsRoute, disabled); c != code.GmOperationConflict || out != nil {
		t.Fatal(c)
	}
	if out, c := GMExportGiftCodes(ctx, testOpsRoute, &pb.GmGiftCodeExportRequest{Access: r.Access, BatchId: first.BatchId}); c != code.OK || len(out.GetCodes()) != 3 || out.Codes[1].Code != first.Codes[1].Code {
		t.Fatal("导出错误", c)
	}
	var rows []model.GMOpsReceipt
	var audits []model.GMOpLog
	if tx.Find(&rows).Error != nil || tx.Find(&audits).Error != nil {
		t.Fatal("读取审计失败")
	}
	for _, it := range first.Codes {
		if !giftPattern.MatchString(it.Code) || it.CodeId <= 0 || strings.Contains(fmt.Sprint(rows, audits), it.Code) {
			t.Fatal("明码格式错误或泄露")
		}
	}
}

// TestGMGiftBinding 原单即使由另一名管理员重放也不能取回明码。参数、路由和目标都不能替换。
func TestGMGiftBinding(t *testing.T) {
	tx, r := giftFixture(t)
	ctx := context.Background()
	if _, c := GMCreateGiftCodes(ctx, testOpsRoute, r); c != code.OK {
		t.Fatal(c)
	}
	if err := tx.Create(&model.GMUser{ID: 9, Username: "second", Role: "admin"}).Error; err != nil {
		t.Fatal(err)
	}
	for _, alter := range []func(*pb.GmGiftCodeCreateRequest){
		func(v *pb.GmGiftCodeCreateRequest) { v.Access.UserId = 9; v.Access.Username = "second" },
		func(v *pb.GmGiftCodeCreateRequest) { v.Access.TargetId = strings.Repeat("c", 64) },
		func(v *pb.GmGiftCodeCreateRequest) { v.Access.Route = "wrong" },
		func(v *pb.GmGiftCodeCreateRequest) { v.Name = "other" },
		func(v *pb.GmGiftCodeCreateRequest) { v.Count++ },
		func(v *pb.GmGiftCodeCreateRequest) { v.MaxRedemptions = 2 },
		func(v *pb.GmGiftCodeCreateRequest) { v.EndsAt++ },
		func(v *pb.GmGiftCodeCreateRequest) { v.Items[0].Count++ },
	} {
		v := proto.Clone(r).(*pb.GmGiftCodeCreateRequest)
		alter(v)
		if out, c := GMCreateGiftCodes(ctx, testOpsRoute, v); out != nil || c != code.GmOperationConflict {
			t.Fatal("错误接受重放", c)
		}
	}
	if _, c := GMDisableGiftBatch(ctx, testOpsRoute, &pb.GmGiftCodeDisableRequest{Access: r.Access, RequestId: r.RequestId, BatchId: 1, Reason: "停止"}); c != code.GmOperationConflict {
		t.Fatal(c)
	}
	giftCount(t, tx.Where("action = ? AND result_code = ?", GMGiftCreate+".reject", code.GmOperationConflict), &model.GMOpLog{}, 8)
	giftCount(t, tx, &model.GMOpsReceipt{}, 1)
	giftCount(t, tx, &model.GiftCodeBatch{}, 1)
}

// TestGMGiftValidation 覆盖数量、时间、ID、合并溢出、非法配置，所有明确拒绝均无业务写入。
func TestGMGiftValidation(t *testing.T) {
	tx, r := giftFixture(t)
	for i, alter := range []func(*pb.GmGiftCodeCreateRequest){
		func(v *pb.GmGiftCodeCreateRequest) { v.RequestId = giftID(3) + " " },
		func(v *pb.GmGiftCodeCreateRequest) { v.RequestId = strings.ToUpper(v.RequestId) },
		func(v *pb.GmGiftCodeCreateRequest) { v.RequestId = "gm:00000000-0000-0000-0000-000000000000" },
		func(v *pb.GmGiftCodeCreateRequest) { v.Items = nil },
		func(v *pb.GmGiftCodeCreateRequest) { v.Items[0] = nil },
		func(v *pb.GmGiftCodeCreateRequest) { v.Items[0].ItemId = 777 },
		func(v *pb.GmGiftCodeCreateRequest) { v.Items[0].Count = -1 },
		func(v *pb.GmGiftCodeCreateRequest) { v.Items[1].Count = math.MaxInt32 },
		func(v *pb.GmGiftCodeCreateRequest) {
			for i := int32(1); i <= 11; i++ {
				v.Items = append(v.Items, &pb.GmGiftCodeItem{ItemId: i, Count: 1})
			}
		},
		func(v *pb.GmGiftCodeCreateRequest) { v.Name = "  " },
		func(v *pb.GmGiftCodeCreateRequest) { v.Name = strings.Repeat("测", 65) },
		func(v *pb.GmGiftCodeCreateRequest) { v.Count = 10001 },
		func(v *pb.GmGiftCodeCreateRequest) { v.Count = 0 },
		func(v *pb.GmGiftCodeCreateRequest) { v.MaxRedemptions = -1 },
		func(v *pb.GmGiftCodeCreateRequest) { v.StartsAt = -1 },
		func(v *pb.GmGiftCodeCreateRequest) { v.EndsAt = v.StartsAt },
		func(v *pb.GmGiftCodeCreateRequest) { v.EndsAt = math.MaxInt64 },
	} {
		v := proto.Clone(r).(*pb.GmGiftCodeCreateRequest)
		alter(v)
		if out, c := GMCreateGiftCodes(context.Background(), testOpsRoute, v); out != nil || c != code.GmBadRequest {
			t.Fatalf("case %d code %d", i, c)
		}
	}
	giftCount(t, tx, &model.GMOpsReceipt{}, 0)
	giftCount(t, tx, &model.GiftCodeBatch{}, 0)
	giftCount(t, tx.Where("action = ?", GMGiftCreate+".reject"), &model.GMOpLog{}, 17)
}

// TestGMGiftCollision 用真实唯一键制造碰撞，验证最多重试五次与整批回滚。
func TestGMGiftCollision(t *testing.T) {
	tx, r := giftFixture(t)
	ctx := context.Background()
	// 开启 SQL 级日志，验证插入和唯一键异常均不会回显完整码。
	var buf bytes.Buffer
	tx.Logger = logger.New(log.New(&buf, "", 0), logger.Config{LogLevel: logger.Info})
	r.Count = 1
	first, c := GMCreateGiftCodes(ctx, testOpsRoute, r)
	if c != code.OK {
		t.Fatal(c)
	}
	r.RequestId = giftID(2)
	attempts := 0
	duplicate := func() (string, error) { attempts++; return first.Codes[0].Code, nil }
	if out, c := createGMGiftCodes(ctx, testOpsRoute, r, duplicate); out != nil || c != code.GmSessionUnavailable || attempts != 6 {
		t.Fatal(c, attempts)
	}
	giftCount(t, tx, &model.GiftCodeBatch{}, 1)
	giftCount(t, tx, &model.GMOpsReceipt{}, 1)
	attempts = 0
	out, c := createGMGiftCodes(ctx, testOpsRoute, r, func() (string, error) {
		if attempts < 5 {
			return duplicate()
		}
		return randomGiftCode()
	})
	if c != code.OK || attempts != 5 || out.Codes[0].Code == first.Codes[0].Code {
		t.Fatal(c, attempts)
	}
	if buf.Len() == 0 || strings.Contains(buf.String(), first.Codes[0].Code) || strings.Contains(buf.String(), out.Codes[0].Code) {
		t.Fatal("SQL 日志脱敏失效")
	}
}

// TestGMGiftRollback 在奖励、成功审计及回执更新各阶段注入数据库错误，禁止暴露未提交的码。
func TestGMGiftRollback(t *testing.T) {
	for _, phase := range []string{"INSERT ON gift_code_items", "INSERT ON gm_ops_logs", "UPDATE ON gm_ops_receipts"} {
		t.Run(phase, func(t *testing.T) {
			tx, r := giftFixture(t)
			if err := tx.Exec("CREATE TRIGGER rollback_gift BEFORE " + phase + " BEGIN SELECT RAISE(ABORT,'test'); END").Error; err != nil {
				t.Fatal(err)
			}
			if out, c := GMCreateGiftCodes(context.Background(), testOpsRoute, r); out != nil || c != code.GmSessionUnavailable {
				t.Fatal(c)
			}
			for _, v := range []any{&model.GiftCodeBatch{}, &model.GiftCode{}, &model.GiftCodeItem{}, &model.GMOpsReceipt{}, &model.GMOpLog{}} {
				giftCount(t, tx, v, 0)
			}
			if err := tx.Exec("DROP TRIGGER rollback_gift").Error; err != nil {
				t.Fatal(err)
			}
			out, c := GMCreateGiftCodes(context.Background(), testOpsRoute, r)
			if c != code.OK {
				t.Fatal(c)
			}
			if err := tx.Exec("CREATE TRIGGER block_audit BEFORE INSERT ON gm_ops_logs BEGIN SELECT RAISE(ABORT,'test'); END").Error; err != nil {
				t.Fatal(err)
			}
			if rsp, c := GMExportGiftCodes(context.Background(), testOpsRoute, &pb.GmGiftCodeExportRequest{Access: r.Access, BatchId: out.BatchId}); c != code.GmSessionUnavailable || rsp != nil {
				t.Fatal(c)
			}
			if _, c := GMDisableGiftBatch(context.Background(), testOpsRoute, &pb.GmGiftCodeDisableRequest{RequestId: giftID(3), Access: r.Access, BatchId: out.BatchId, Reason: "停用"}); c != code.GmSessionUnavailable {
				t.Fatal(c)
			}
			giftCount(t, tx.Where("status='active'"), &model.GiftCodeBatch{}, 1)
			giftCount(t, tx, &model.GMOpsReceipt{}, 1)
		})
	}
}

// TestGMGiftConcurrent 同号并发只提交一次，其余请求仅重建原响应。
func TestGMGiftConcurrent(t *testing.T) {
	tx, r := giftFixture(t)
	concurrentGift(t, tx, r)
}

// concurrentGift 同一用例可在独立 MySQL 上验证多连接争用。
func concurrentGift(t *testing.T, tx *gorm.DB, r *pb.GmGiftCodeCreateRequest) {
	t.Helper()
	type result struct {
		out *pb.GmGiftCodeCreateResponse
		c   int32
	}
	const n = 32
	done := make(chan result, n)
	start := make(chan struct{})
	for range n {
		go func() {
			<-start
			out, c := GMCreateGiftCodes(context.Background(), testOpsRoute, r)
			done <- result{out, c}
		}()
	}
	close(start)
	var first *pb.GmGiftCodeCreateResponse
	for range n {
		select {
		case current := <-done:
			if current.c != code.OK || current.out == nil || first != nil && !proto.Equal(first, current.out) {
				t.Errorf("并发重放结果不一致 code=%d", current.c)
			}
			if first == nil {
				first = current.out
			}
		case <-time.After(30 * time.Second):
			t.Fatal("并发超时")
		}
	}
	giftCount(t, tx, &model.GMOpsReceipt{}, 1)
	giftCount(t, tx, &model.GMOpLog{}, 1)
	giftCount(t, tx, &model.GiftCodeBatch{}, 1)
	giftCount(t, tx, &model.GiftCode{}, int64(r.Count))
}

// TestGMGiftUpperBound 实际写满一万码，验证默认时间、码唯一性和跨块奖励。
func TestGMGiftUpperBound(t *testing.T) {
	tx, r := giftFixture(t)
	r.Count = 10000
	r.MaxRedemptions = 5
	r.StartsAt, r.EndsAt = 0, 0
	out, c := GMCreateGiftCodes(context.Background(), testOpsRoute, r)
	if c != code.OK || len(out.GetCodes()) != 10000 {
		t.Fatal(c)
	}
	giftCount(t, tx.Where("starts_at IS NULL AND ends_at IS NULL"), &model.GiftCodeBatch{}, 1)
	giftCount(t, tx.Where("max_redemptions = 5"), &model.GiftCode{}, 10000)
	giftCount(t, tx, &model.GiftCodeItem{}, 20000)
}

// TestGMGiftReceiptOwner 即使回执中的批次编号损坏也不能将其他操作者的明码作为创建结果返回。
func TestGMGiftReceiptOwner(t *testing.T) {
	tx, r := giftFixture(t)
	ctx := context.Background()
	first, c := GMCreateGiftCodes(ctx, testOpsRoute, r)
	if c != code.OK {
		t.Fatal(c)
	}
	if err := tx.Model(&model.GiftCodeBatch{}).Where("id = ?", first.BatchId).Update("created_by", "another").Error; err != nil {
		t.Fatal(err)
	}
	if out, c := GMCreateGiftCodes(ctx, testOpsRoute, r); c != code.GmSessionUnavailable || out != nil {
		t.Fatal(c)
	}
	giftCount(t, tx, &model.GMOpsReceipt{}, 1)
	giftCount(t, tx, &model.GMOpLog{}, 1)
}

// TestGMGiftCapacity 容量按每次兑换的合并奖励计算，同背包的不同道具不能共用尾栈。
func TestGMGiftCapacity(t *testing.T) {
	for _, tc := range []struct {
		name  string
		items []*pb.GmGiftCodeItem
		want  int32
	}{
		{"单种3168刚好装满", []*pb.GmGiftCodeItem{{ItemId: 101, Count: 3168}}, code.OK},
		{"单种3169超一件", []*pb.GmGiftCodeItem{{ItemId: 101, Count: 3169}}, code.GmBadRequest},
		{"同类合并后刚好装满", []*pb.GmGiftCodeItem{{ItemId: 101, Count: 1}, {ItemId: 101, Count: 3167}}, code.OK},
		{"同类合并后超限", []*pb.GmGiftCodeItem{{ItemId: 101, Count: 3168}, {ItemId: 101, Count: 1}}, code.GmBadRequest},
		{"同包异类刚好装满", []*pb.GmGiftCodeItem{{ItemId: 101, Count: 31 * 99}, {ItemId: 102, Count: 1}}, code.OK},
		{"同包异类尾栈不能共享", []*pb.GmGiftCodeItem{{ItemId: 101, Count: 31*99 + 1}, {ItemId: 102, Count: 1}}, code.GmBadRequest},
		{"分包分别装满", []*pb.GmGiftCodeItem{{ItemId: 101, Count: 3168}, {ItemId: 103, Count: 32}}, code.OK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tx, r := giftFixture(t)
			r.Items = tc.items
			r.MaxRedemptions = 3
			if tc.want != code.OK {
				assertGiftCapacityRejected(t, tx, r)
				return
			}
			out, c := GMCreateGiftCodes(context.Background(), testOpsRoute, r)
			if c != code.OK || out.GetCount() != r.Count {
				t.Fatal("可兑换奖励被拒", c)
			}
			giftCount(t, tx, &model.GiftCodeBatch{}, 1)
			giftCount(t, tx, &model.GMOpsReceipt{}, 1)
			if len(tc.items) == 2 && tc.items[0].ItemId == tc.items[1].ItemId {
				giftCount(t, tx.Where("item_id = ? AND count = ?", 101, 3168), &model.GiftCodeItem{}, int64(r.Count))
			}
		})
	}
}

// assertGiftCapacityRejected 拒绝发生在生成明码前，预占回执回滚，仅保留一次脱敏拒绝审计。
func assertGiftCapacityRejected(t *testing.T, tx *gorm.DB, r *pb.GmGiftCodeCreateRequest) {
	t.Helper()
	generated := false
	out, c := createGMGiftCodes(context.Background(), testOpsRoute, r, func() (string, error) {
		generated = true
		return randomGiftCode()
	})
	if c != code.GmBadRequest || out != nil || generated {
		t.Fatalf("期望生成前返回 40030，实际 code=%d generated=%t", c, generated)
	}
	for _, row := range []any{&model.GiftCodeBatch{}, &model.GiftCode{}, &model.GiftCodeItem{}, &model.GMOpsReceipt{}} {
		giftCount(t, tx, row, 0)
	}
	giftCount(t, tx.Where("result_code = ?", code.OK), &model.GMOpLog{}, 0)
	giftCount(t, tx.Where("action = ? AND result_code = ?", GMGiftCreate+".reject", code.GmBadRequest), &model.GMOpLog{}, 1)
}

// TestGMGiftCapacityConfig 配置库与兑换时运行配表都必须存在有效道具，不能只查其中一个。
func TestGMGiftCapacityConfig(t *testing.T) {
	for _, name := range []string{"配置库缺失", "运行配表缺失", "堆叠上限无效"} {
		t.Run(name, func(t *testing.T) {
			tx, r := giftFixture(t)
			switch name {
			case "配置库缺失":
				if err := tx.Delete(&schema.CfgItem{}, 101).Error; err != nil {
					t.Fatal(err)
				}
			case "运行配表缺失":
				gcruntime.BuildFromItems(nil, 2)
			case "堆叠上限无效":
				if err := tx.Model(&schema.CfgItem{}).Where("id=?", 101).Update("max_stack", 0).Error; err != nil {
					t.Fatal(err)
				}
				if err := gcruntime.Load(context.Background(), tx); err != nil {
					t.Fatal(err)
				}
			}
			assertGiftCapacityRejected(t, tx, r)
		})
	}
}

// TestGMGiftCapacityReplay 背包缩容不能改变同号原单的结果，新单仍按当前配表校验。
func TestGMGiftCapacityReplay(t *testing.T) {
	tx, r := giftFixture(t)
	ctx := context.Background()
	r.Items = []*pb.GmGiftCodeItem{{ItemId: 101, Count: 3168}}
	first, c := GMCreateGiftCodes(ctx, testOpsRoute, r)
	if c != code.OK {
		t.Fatal(c)
	}
	if err := tx.Model(&schema.CfgBagType{}).Where("id=?", 2).Update("slot_count", 31).Error; err != nil {
		t.Fatal(err)
	}
	if err := gcruntime.Load(ctx, tx); err != nil {
		t.Fatal(err)
	}
	again, c := GMCreateGiftCodes(ctx, testOpsRoute, r)
	if c != code.OK || !proto.Equal(first, again) {
		t.Fatal("缩容后原单重放失败", c)
	}
	r.RequestId = giftID(2)
	if out, c := GMCreateGiftCodes(ctx, testOpsRoute, r); out != nil || c != code.GmBadRequest {
		t.Fatal("缩容后仍接受新批次", c)
	}
	giftCount(t, tx, &model.GiftCodeBatch{}, 1)
	giftCount(t, tx, &model.GiftCode{}, int64(r.Count))
	giftCount(t, tx, &model.GMOpsReceipt{}, 1)
	giftCount(t, tx.Where("action=? AND result_code=?", GMGiftCreate, code.OK), &model.GMOpLog{}, 1)
}
