package persistence

import (
	"context"
	"fmt"
	"math"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/example/mmo-server/internal/code"
	"github.com/example/mmo-server/internal/gmauth"
	"github.com/example/mmo-server/internal/persistence/model"
	pb "github.com/example/mmo-server/internal/protocolpb/gen"
	"google.golang.org/protobuf/proto"
	"gorm.io/gorm"
)

const testOpsRoute = "cherry-node.remote.game.10001"

// testGMWrite 使用单连接的独立 SQLite，模拟真实具名操作者与内存库目标。
func testGMWrite(t *testing.T) (*gorm.DB, *pb.GmOpsAccess) {
	t.Helper()
	tx := UseMemoryDBForTest(t)
	pool, err := tx.DB()
	if err != nil {
		t.Fatal(err)
	}
	pool.SetMaxOpenConns(1)
	if err := tx.Create(&model.GMUser{ID: 8, Username: "admin1", Role: gmauth.AdminRole, PasswordHash: "gm-unchanged"}).Error; err != nil {
		t.Fatal(err)
	}
	return tx, &pb.GmOpsAccess{UserId: 8, Username: "admin1", Role: gmauth.AdminRole, Route: testOpsRoute, TargetId: strings.Repeat("d", 64)}
}

// testGMID 生成目标绑定的非零操作号。
func testGMID(n int) string {
	return fmt.Sprintf("%s:12345678-1234-1234-1234-%012d", strings.Repeat("d", 64), n)
}

// testGMPlayer 构造活跃或已软删的角色行。
func testGMPlayer(t *testing.T, tx *gorm.DB, id, uid int64, name string, deleted bool) model.Player {
	t.Helper()
	player := model.Player{PlayerID: id, UID: uid, Name: name}
	if deleted {
		now := time.Now()
		player.DeletedAt = &now
	} else {
		player.ActiveName = &name
	}
	if err := tx.Create(&player).Error; err != nil {
		t.Fatal(err)
	}
	return player
}

// TestGMPlayerRename 检查单号重放只成功一次，实名拒绝审计和业务回执隔离。
func TestGMPlayerRename(t *testing.T) {
	ctx := context.Background()
	tx, a := testGMWrite(t)
	testGMPlayer(t, tx, 1, 17, "原名", false)
	testGMPlayer(t, tx, 2, 18, "重名", false)
	testGMPlayer(t, tx, 3, 19, "已删除", true)
	r := &pb.GmPlayerRenameRequest{PlayerId: 1, NewName: "  新名 ", Reason: " 申请改名 ", RequestId: testGMID(1), Access: a}
	kicks := 0
	kick := func(uid int64) {
		if uid != 17 {
			t.Fatal(uid)
		}
		kicks++
	}
	first, c := GMPlayerRename(ctx, testOpsRoute, r, kick)
	if c != code.OK || first.Name != "新名" || first.PlayerId != 1 || first.RequestId != r.RequestId {
		t.Fatal(first, c)
	}
	again, c := GMPlayerRename(ctx, testOpsRoute, r, kick)
	if c != code.OK || !proto.Equal(first, again) || kicks != 1 {
		t.Fatal(again, c, kicks)
	}
	r.NewName = "另一个"
	if _, c := GMPlayerRename(ctx, testOpsRoute, r, kick); c != code.GmOperationConflict {
		t.Fatal(c)
	}
	cases := []struct {
		id           int64
		name, reason string
		want         int32
	}{
		{1, "新名", "a", code.GmBadRequest}, {1, "重名", "a", code.GmBadRequest},
		{1, "新角色", "  ", code.GmBadRequest}, {1, strings.Repeat("字", 33), "a", code.GmBadRequest},
		{1, "合法", strings.Repeat("字", 257), code.GmBadRequest}, {3, "合法", "a", code.GmBadRequest},
		{math.MaxInt64, "无此人", "a", code.GmTargetNotFound},
	}
	for i, tc := range cases {
		r.PlayerId, r.NewName, r.Reason, r.RequestId = tc.id, tc.name, tc.reason, testGMID(i+2)
		if _, c := GMPlayerRename(ctx, testOpsRoute, r, kick); c != tc.want {
			t.Fatalf("case %d: %v", i, c)
		}
	}
	var player model.Player
	if err := tx.First(&player, 1).Error; err != nil || player.Name != "新名" || player.ActiveName == nil || *player.ActiveName != "新名" || kicks != 1 {
		t.Fatal(player, err, kicks)
	}
	var receipts []model.GMOpsReceipt
	if err := tx.Find(&receipts).Error; err != nil || len(receipts) != 1 || receipts[0].AuditID <= 0 || receipts[0].NodeID != "10001" {
		t.Fatal(receipts, err)
	}
	var logs []model.GMOpLog
	if err := tx.Order("id").Find(&logs).Error; err != nil || len(logs) != len(cases)+2 {
		t.Fatal(logs, err)
	}
	for i, l := range logs {
		if l.Operator != "admin1" || len(l.Detail) > 1024 || strings.Contains(l.Detail, ":12345678-") {
			t.Fatal(l)
		}
		if i == 0 && (l.ID != receipts[0].AuditID || l.Action != "player.rename" || l.TargetUID != 17) || i > 0 && l.Action != "player.rename.reject" {
			t.Fatal(l)
		}
	}
}

// TestGMConcurrentRename 并发重放同一操作号，所有请求都应拿到同一个响应，只执行一次改名和踢线。
func TestGMConcurrentRename(t *testing.T) {
	tx, a := testGMWrite(t)
	testGMPlayer(t, tx, 1, 17, "原名", false)
	req := &pb.GmPlayerRenameRequest{PlayerId: 1, NewName: "改名", Reason: "测试", RequestId: testGMID(1), Access: a}
	var kicks atomic.Int32
	const count = 8
	results := make(chan int32, count)
	for range count {
		go func() {
			out, c := GMPlayerRename(context.Background(), testOpsRoute, req, func(int64) { kicks.Add(1) })
			if c == code.OK && (out.GetName() != req.NewName || out.GetRequestId() != req.RequestId) {
				c = -1
			}
			results <- c
		}()
	}
	for range count {
		if c := <-results; c != code.OK {
			t.Error(c)
		}
	}
	var n int64
	if err := tx.Model(&model.GMOpLog{}).Count(&n).Error; err != nil || n != 1 || kicks.Load() != 1 {
		t.Fatal(n, kicks.Load(), err)
	}
}

// TestGMPlayerRestore 覆盖上限、重名、账号缺失及封禁账号恢复后保留关联物品。
func TestGMPlayerRestore(t *testing.T) {
	tx, a := testGMWrite(t)
	ctx := context.Background()
	setMaxCharactersForTest(t, 1)
	if err := tx.Create(&model.Account{UID: 21, Nickname: "banned", Banned: true}).Error; err != nil {
		t.Fatal(err)
	}
	original := testGMPlayer(t, tx, 1, 21, "已占用", true)
	testGMPlayer(t, tx, 2, 21, "在用", false)
	testGMPlayer(t, tx, 3, 22, "已占用", false)
	testGMPlayer(t, tx, 4, 99, "孤儿", true)
	if err := tx.Create(&model.InventoryItem{PlayerID: 1, ItemID: 7}).Error; err != nil {
		t.Fatal(err)
	}
	r := &pb.GmPlayerRestoreRequest{PlayerId: 1, NewName: "未占用", Reason: "找回角色", RequestId: testGMID(1), Access: a}
	for _, tc := range []struct {
		id int64
		c  int32
	}{{1, code.GmBadRequest}, {2, code.GmBadRequest}, {4, code.GmTargetNotFound}} {
		r.PlayerId = tc.id
		if _, c := GMPlayerRestore(ctx, testOpsRoute, r); c != tc.c {
			t.Fatal(tc.id, c)
		}
	}
	setMaxCharactersForTest(t, 2)
	r.PlayerId = 1
	for _, name := range []string{"", "  ", "已占用", "在用"} {
		r.NewName = name
		if _, c := GMPlayerRestore(ctx, testOpsRoute, r); c != code.GmBadRequest {
			t.Fatal(name, c)
		}
	}
	r.NewName = strings.Repeat("字", 32)
	for range 2 {
		out, c := GMPlayerRestore(ctx, testOpsRoute, r)
		if c != code.OK || out.Name != r.NewName || out.Uid != 21 || out.PlayerId != 1 || out.RequestId != r.RequestId {
			t.Fatal(out, c)
		}
	}
	var player model.Player
	if err := tx.First(&player, 1).Error; err != nil || player.DeletedAt != nil || player.ActiveName == nil || *player.ActiveName != player.Name || !player.CreatedAt.Equal(original.CreatedAt) {
		t.Fatal(player, err)
	}
	var item model.InventoryItem
	if err := tx.Where("player_id = ?", 1).Take(&item).Error; err != nil || item.ItemID != 7 {
		t.Fatal(item, err)
	}
	var account model.Account
	if err := tx.First(&account, 21).Error; err != nil || !account.Banned {
		t.Fatal(account, err)
	}
}

// TestGMWriteRollback 注入审计、回执插入和回填失败，确保同号重试不会重复踢线。
func TestGMWriteRollback(t *testing.T) {
	for _, stage := range []string{"INSERT ON gm_ops_logs", "INSERT ON gm_ops_receipts", "UPDATE ON gm_ops_receipts"} {
		t.Run(stage, func(t *testing.T) {
			tx, a := testGMWrite(t)
			testGMPlayer(t, tx, 1, 17, "原名", false)
			if err := tx.Exec("CREATE TRIGGER fail_write BEFORE " + stage + " BEGIN SELECT RAISE(ABORT, 'offline fault'); END").Error; err != nil {
				t.Fatal(err)
			}
			r := &pb.GmPlayerRenameRequest{PlayerId: 1, NewName: "成功", Reason: "测试", RequestId: testGMID(1), Access: a}
			kicks := 0
			run := func() int32 {
				_, c := GMPlayerRename(context.Background(), testOpsRoute, r, func(int64) { kicks++ })
				return c
			}
			if c := run(); c != code.GmSessionUnavailable || kicks != 0 {
				t.Fatal(c, kicks)
			}
			for _, m := range []any{&model.GMOpsReceipt{}, &model.GMOpLog{}} {
				var n int64
				if err := tx.Model(m).Count(&n).Error; err != nil || n != 0 {
					t.Fatal(n, err)
				}
			}
			var player model.Player
			if err := tx.First(&player, 1).Error; err != nil || player.Name != "原名" {
				t.Fatal(player, err)
			}
			if err := tx.Exec("DROP TRIGGER fail_write").Error; err != nil {
				t.Fatal(err)
			}
			if c := run(); c != code.OK || kicks != 1 {
				t.Fatal(c, kicks)
			}
		})
	}
}

// TestGMWriteBinding 事务内核验真实路由、数据目标、账号和操作号，拒绝伪造身份。
func TestGMWriteBinding(t *testing.T) {
	tx, a := testGMWrite(t)
	testGMPlayer(t, tx, 1, 17, "原名", false)
	r := &pb.GmPlayerRenameRequest{PlayerId: 1, NewName: "新名", Reason: "测试", Access: a}
	for _, id := range []string{"", strings.ToUpper(testGMID(1)), a.TargetId + ":00000000-0000-0000-0000-000000000000", testGMID(1) + " ", strings.Repeat("f", 64) + testGMID(1)[64:]} {
		r.RequestId = id
		if _, c := GMPlayerRename(context.Background(), testOpsRoute, r, nil); c != code.GmBadRequest {
			t.Fatal(id, c)
		}
	}
	r.RequestId = testGMID(1)
	if _, c := GMPlayerRename(context.Background(), "other", r, nil); c != code.GmOperationConflict {
		t.Fatal(c)
	}
	a.TargetId = strings.Repeat("e", 64)
	if _, c := GMPlayerRename(context.Background(), testOpsRoute, r, nil); c != code.GmOperationConflict {
		t.Fatal(c)
	}
	a.TargetId = strings.Repeat("d", 64)
	a.Username = "forged"
	if _, c := GMPlayerRename(context.Background(), testOpsRoute, r, nil); c != code.GmForbidden {
		t.Fatal(c)
	}
	var n int64
	if err := tx.Model(&model.GMOpLog{}).Where("operator = ?", "forged").Count(&n).Error; err != nil || n != 0 {
		t.Fatal(n, err)
	}
	if err := tx.Model(&model.GMOpsReceipt{}).Count(&n).Error; err != nil || n != 0 {
		t.Fatal(n, err)
	}
}
