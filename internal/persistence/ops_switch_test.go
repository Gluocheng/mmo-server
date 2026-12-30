package persistence

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"testing"
	"time"

	cprofile "github.com/cherry-game/cherry/profile"
	"github.com/example/mmo-server/internal/code"
	"github.com/example/mmo-server/internal/gtime"
	"github.com/example/mmo-server/internal/persistence/model"
	pb "github.com/example/mmo-server/internal/protocolpb/gen"
	"google.golang.org/protobuf/proto"
	"gorm.io/gorm"
)

// switchFixture 独立库只开放两个测试键，目标与内存库的事务绑定一致。
func switchFixture(t *testing.T) (*gorm.DB, *pb.GmOpsSwitchSetRequest) {
	t.Helper()
	tx := UseMemoryDBForTest(t)
	UseOpsSwitchKeysForTest(t, "spring", "winter")
	if err := tx.Create(&model.GMUser{ID: 51, Role: "admin", Username: "tester"}).Error; err != nil {
		t.Fatal(err)
	}
	req := &pb.GmOpsSwitchSetRequest{Key: "spring", Enabled: true, Reason: "  测试活动  ", RequestId: switchTestID(1),
		Access: &pb.GmOpsAccess{UserId: 51, Username: "tester", Role: "admin", Route: "isolated", TargetId: strings.Repeat("d", 64)}}
	return tx, req
}

// switchTestID 为每次测试操作分配不同的合法操作号。
func switchTestID(n int) string { return fmt.Sprintf("gm:4a6ce019-b38c-42b1-bef4-%012x", n) }

// checkSwitchCounts 核对业务、成功审计与回执行数，不把明确拒绝算成成功。
func checkSwitchCounts(t *testing.T, tx *gorm.DB, rows, writes int64) {
	t.Helper()
	for _, tc := range []struct {
		m     any
		where string
		want  int64
	}{
		{&model.OpsSwitch{}, "", rows}, {&model.GMOpsReceipt{}, "", writes}, {&model.GMOpLog{}, "action = 'ops.switch.set'", writes},
	} {
		var count int64
		if err := tx.Model(tc.m).Where(tc.where).Count(&count).Error; err != nil || count != tc.want {
			t.Fatalf("%T count=%d want=%d err=%v", tc.m, count, tc.want, err)
		}
	}
}

// TestOpsSwitchProfile 从嵌套配置读取字符串数组，缺失、错误层级或类型不符时不能误开放。
func TestOpsSwitchProfile(t *testing.T) {
	UseMemoryDBForTest(t)
	UseOpsSwitchKeysForTest(t, "spring", "..", "wrong/path", "no space", strings.Repeat("a", 65))
	if keys := switchKeys(); len(keys) != 1 || keys[0] != "spring" {
		t.Fatalf("registered=%v", keys)
	}
	for _, gm := range []map[string]any{
		{},
		{"switch_keys": []string{"spring"}},
		{"ops": map[string]any{"switch_keys": "spring"}},
		{"ops": map[string]any{"switch_keys": []any{"spring", 1}}},
	} {
		switchTestProfile = cprofile.Wrap(gm)
		if keys := switchKeys(); len(keys) != 0 {
			t.Errorf("invalid profile registered=%v", keys)
		}
	}
}

// TestOpsSwitchWindow 精确检查开始含、结束不含，以及不设单边和关闭状态。
func TestOpsSwitchWindow(t *testing.T) {
	for _, tc := range []struct {
		enabled         bool
		start, end, now int64
		want            bool
	}{
		{true, 100, 200, 99, false}, {true, 100, 200, 100, true}, {true, 100, 200, 199, true}, {true, 100, 200, 200, false},
		{true, 0, 100, 99, true}, {true, 0, 100, 100, false}, {true, 100, 0, 100, true}, {true, 0, 0, 100, true}, {false, 0, 0, 100, false},
	} {
		row := model.OpsSwitch{Enabled: tc.enabled, StartsAt: switchTime(tc.start), EndsAt: switchTime(tc.end)}
		if got := switchView(row, time.Unix(tc.now, 0)); got.Effective != tc.want || got.StartsAt != tc.start || got.EndsAt != tc.end {
			t.Errorf("%+v got %+v", tc, got)
		}
	}
}

// TestOpsSwitchAuthority 修改底表和游戏时钟后必须立即读到新状态，撤销登记也不再可见。
func TestOpsSwitchAuthority(t *testing.T) {
	tx, req := switchFixture(t)
	ctx := context.Background()
	old := gtime.BiasSeconds()
	t.Cleanup(func() { gtime.SetBiasSeconds(old) })
	gtime.SetBiasSeconds(0)
	now := gtime.Now().Unix()
	req.StartsAt, req.EndsAt = now+60, now+180
	out, c := GMSetOpsSwitch(ctx, "isolated", req)
	if c != code.OK || out.Effective {
		t.Fatalf("create=%v %d", out, c)
	}
	gtime.SetBiasSeconds(120)
	view, err := GetOpsSwitch(ctx, "spring")
	if err != nil || !view.Effective || view.UpdatedBy != "tester" || view.Reason != "测试活动" || view.StartsAt != req.StartsAt || view.EndsAt != req.EndsAt {
		t.Fatalf("get=%+v %v", view, err)
	}
	replay, c := GMSetOpsSwitch(ctx, "isolated", req)
	if c != code.OK || !proto.Equal(replay, out) {
		t.Fatalf("replay=%v %d", replay, c)
	}
	gtime.SetBiasSeconds(240)
	list, err := ListOpsSwitches(ctx)
	if err != nil || len(list) != 1 || list[0].Effective {
		t.Fatalf("expired=%+v %v", list, err)
	}
	if err := tx.Model(&model.OpsSwitch{}).Where("switch_key = ?", "spring").UpdateColumns(map[string]any{"ends_at": nil, "version": 42}).Error; err != nil {
		t.Fatal(err)
	}
	view, err = GetOpsSwitch(ctx, "spring")
	if err != nil || !view.Effective || view.Version != 42 || view.EndsAt != 0 {
		t.Fatalf("direct DB read=%+v %v", view, err)
	}
	if err := tx.Create(&model.OpsSwitch{SwitchKey: "private", Enabled: true}).Error; err != nil {
		t.Fatal(err)
	}
	list, err = ListOpsSwitches(ctx)
	if err != nil || len(list) != 1 || list[0] != view {
		t.Fatalf("filtered list=%+v %v", list, err)
	}
	if _, err := GetOpsSwitch(ctx, "winter"); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("missing=%v", err)
	}
	for _, key := range []string{"", "SPRING", "private", " spring"} {
		if _, err := GetOpsSwitch(ctx, key); !errors.Is(err, ErrOpsSwitchUnknown) {
			t.Errorf("unknown %q=%v", key, err)
		}
	}
	UseOpsSwitchKeysForTest(t)
	list, err = ListOpsSwitches(ctx)
	if err != nil || len(list) != 0 || IsOpsSwitchKey("spring") {
		t.Fatalf("empty profile=%+v %v", list, err)
	}
}

// TestOpsSwitchVersionReceipt 重放优先于版本校验；新建与更新冲突均不得占用操作号。
func TestOpsSwitchVersionReceipt(t *testing.T) {
	tx, req := switchFixture(t)
	ctx := context.Background()
	req.StartsAt = 1
	first, c := GMSetOpsSwitch(ctx, "isolated", req)
	if c != code.OK || first.Version != 1 || !first.Effective {
		t.Fatalf("create=%v %d", first, c)
	}
	var rec model.GMOpsReceipt
	if err := tx.Where("request_id = ?", req.RequestId).Take(&rec).Error; err != nil || rec.AuditID <= 0 ||
		rec.Op != switchAction || rec.OperatorID != req.Access.UserId || rec.TargetID != req.Access.TargetId || rec.NodeID != "isolated" {
		t.Fatalf("receipt=%+v %v", rec, err)
	}
	var audit model.GMOpLog
	if err := tx.First(&audit, rec.AuditID).Error; err != nil || audit.Action != switchAction || audit.Operator != "tester" ||
		!strings.Contains(audit.Detail, "spring") || !strings.Contains(audit.Detail, "version=1") || !strings.Contains(audit.Detail, "测试活动") {
		t.Fatalf("audit=%+v %v", audit, err)
	}
	if err := tx.Create(&model.GMUser{ID: 52, Role: "admin", Username: "another"}).Error; err != nil {
		t.Fatal(err)
	}
	for _, change := range []func(*pb.GmOpsSwitchSetRequest){
		func(r *pb.GmOpsSwitchSetRequest) { r.Access.UserId, r.Access.Username = 52, "another" },
		func(r *pb.GmOpsSwitchSetRequest) { r.ExpectedVersion = 1 },
		func(r *pb.GmOpsSwitchSetRequest) { r.Key = "winter" },
		func(r *pb.GmOpsSwitchSetRequest) { r.Enabled = false },
		func(r *pb.GmOpsSwitchSetRequest) { r.Reason = "另一个原因" },
		func(r *pb.GmOpsSwitchSetRequest) { r.StartsAt = 2 },
		func(r *pb.GmOpsSwitchSetRequest) { r.EndsAt = 10 },
	} {
		other := proto.Clone(req).(*pb.GmOpsSwitchSetRequest)
		change(other)
		if _, c := GMSetOpsSwitch(ctx, "isolated", other); c != code.GmOperationConflict {
			t.Errorf("changed request=%v %d", other, c)
		}
	}
	update := proto.Clone(req).(*pb.GmOpsSwitchSetRequest)
	update.RequestId = switchTestID(2)
	for _, v := range []int64{0, 2} {
		update.ExpectedVersion = v
		if _, c := GMSetOpsSwitch(ctx, "isolated", update); c != code.GmSwitchVersionConflict {
			t.Fatalf("conflict=%d", c)
		}
	}
	checkSwitchCounts(t, tx, 1, 1)
	update.ExpectedVersion, update.Enabled, update.StartsAt = 1, false, 0
	out, c := GMSetOpsSwitch(ctx, "isolated", update)
	if c != code.OK || out.Version != 2 || out.Enabled || out.Effective {
		t.Fatalf("update=%v %d", out, c)
	}
	var closed model.GMOpsReceipt
	var fields map[string]any
	if err := tx.Where("request_id = ?", update.RequestId).Take(&closed).Error; err != nil ||
		json.Unmarshal([]byte(closed.Response), &fields) != nil || fields["enabled"] != false || fields["effective"] != false {
		t.Fatalf("incomplete receipt=%v err=%v", fields, err)
	}
	view, err := GetOpsSwitch(ctx, "spring")
	if err != nil || view.Version != 2 || view.Enabled || view.Effective || view.StartsAt != 0 || view.EndsAt != 0 {
		t.Fatalf("close=%+v %v", view, err)
	}
	replay, c := GMSetOpsSwitch(ctx, "isolated", req)
	if c != code.OK || !proto.Equal(replay, first) {
		t.Fatalf("old replay=%v %d", replay, c)
	}
	checkSwitchCounts(t, tx, 1, 2)
}

// TestOpsSwitchInvalidInput 在 game 入口重验所有字段，不可信调用不能绕过 HTTP。
func TestOpsSwitchInvalidInput(t *testing.T) {
	tx, req := switchFixture(t)
	for _, change := range []func(*pb.GmOpsSwitchSetRequest){
		func(r *pb.GmOpsSwitchSetRequest) { r.Key = "other" },
		func(r *pb.GmOpsSwitchSetRequest) { r.ExpectedVersion = -1 },
		func(r *pb.GmOpsSwitchSetRequest) { r.ExpectedVersion = math.MaxInt64 },
		func(r *pb.GmOpsSwitchSetRequest) { r.StartsAt = -1 },
		func(r *pb.GmOpsSwitchSetRequest) { r.EndsAt = -1 },
		func(r *pb.GmOpsSwitchSetRequest) { r.EndsAt = 253402300800 },
		func(r *pb.GmOpsSwitchSetRequest) { r.StartsAt = 8; r.EndsAt = 8 },
		func(r *pb.GmOpsSwitchSetRequest) { r.StartsAt = 8; r.EndsAt = 7 },
		func(r *pb.GmOpsSwitchSetRequest) { r.Reason = " " },
		func(r *pb.GmOpsSwitchSetRequest) { r.Reason = strings.Repeat("测", 257) },
		func(r *pb.GmOpsSwitchSetRequest) { r.RequestId = "gm:00000000-0000-0000-0000-000000000000" },
		func(r *pb.GmOpsSwitchSetRequest) { r.RequestId = strings.ToUpper(r.RequestId) },
		func(r *pb.GmOpsSwitchSetRequest) { r.RequestId = r.Access.TargetId + r.RequestId[2:] },
	} {
		bad := proto.Clone(req).(*pb.GmOpsSwitchSetRequest)
		change(bad)
		if _, c := GMSetOpsSwitch(context.Background(), "isolated", bad); c != code.GmBadRequest {
			t.Errorf("invalid=%v code=%d", bad, c)
		}
	}
	checkSwitchCounts(t, tx, 0, 0)
	var audit model.GMOpLog
	if err := tx.Where("action = ?", switchAction+".reject").First(&audit).Error; err != nil || audit.ResultCode != code.GmBadRequest ||
		strings.Contains(audit.Detail, req.RequestId) || strings.Contains(audit.Detail, "测试活动") {
		t.Fatalf("reject=%+v %v", audit, err)
	}
}

// TestOpsSwitchRollback 在成功审计插入和回执最终更新处分别注入失败，验证新建、更新均整单回滚。
func TestOpsSwitchRollback(t *testing.T) {
	tx, req := switchFixture(t)
	ctx := context.Background()
	for i, event := range []string{"INSERT ON gm_ops_logs", "UPDATE ON gm_ops_receipts"} {
		if err := tx.Exec("CREATE TRIGGER fail_switch BEFORE " + event + " BEGIN SELECT RAISE(ABORT,'test failure'); END").Error; err != nil {
			t.Fatal(err)
		}
		req.ExpectedVersion = int64(i)
		req.RequestId = switchTestID(i + 1)
		if out, c := GMSetOpsSwitch(ctx, "isolated", req); out != nil || c != code.GmSessionUnavailable {
			t.Fatalf("failure=%v %d", out, c)
		}
		checkSwitchCounts(t, tx, int64(i), int64(i))
		if i > 0 {
			if view, err := GetOpsSwitch(ctx, "spring"); err != nil || view.Version != 1 {
				t.Fatalf("rollback=%+v %v", view, err)
			}
		}
		if err := tx.Exec("DROP TRIGGER fail_switch").Error; err != nil {
			t.Fatal(err)
		}
		if out, c := GMSetOpsSwitch(ctx, "isolated", req); c != code.OK || out.Version != int64(i+1) {
			t.Fatalf("retry=%v %d", out, c)
		}
	}
	checkSwitchCounts(t, tx, 1, 2)
}

// TestOpsSwitchConcurrent 同一内存库并发提交两个版本相同的请求，只有一个可递增；同号双击仅写一次。
func TestOpsSwitchConcurrent(t *testing.T) {
	tx, req := switchFixture(t)
	pool, err := tx.DB()
	if err != nil {
		t.Fatal(err)
	}
	pool.SetMaxOpenConns(1) // SQLite :memory: 仅同连接可见。
	ctx := context.Background()
	for i := 0; i < 3; i++ {
		start := make(chan struct{})
		results := make(chan int32, 2)
		for j := 0; j < 2; j++ {
			r := proto.Clone(req).(*pb.GmOpsSwitchSetRequest)
			r.ExpectedVersion = int64(i)
			if i > 0 {
				r.RequestId = switchTestID(i*2 + j)
			}
			go func() { <-start; _, c := GMSetOpsSwitch(ctx, "isolated", r); results <- c }()
		}
		close(start)
		counts := map[int32]int{}
		for j := 0; j < 2; j++ {
			counts[<-results]++
		}
		if i == 0 && counts[code.OK] != 2 || i > 0 && (counts[code.OK] != 1 || counts[code.GmSwitchVersionConflict] != 1) {
			t.Fatalf("round=%d results=%v", i, counts)
		}
	}
	checkSwitchCounts(t, tx, 1, 3)
}
