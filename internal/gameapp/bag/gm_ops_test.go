package bag

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"strings"
	"testing"
	"time"

	gcruntime "github.com/example/mmo-server/gameconfig/pkg/runtime"
	"github.com/example/mmo-server/internal/code"
	"github.com/example/mmo-server/internal/gmauth"
	"github.com/example/mmo-server/internal/gtime"
	"github.com/example/mmo-server/internal/persistence"
	"github.com/example/mmo-server/internal/persistence/model"
	"github.com/example/mmo-server/internal/protocol"
	"github.com/google/uuid"
	"google.golang.org/protobuf/proto"
	"gorm.io/gorm"
)

// bagOpsFixture 构造独立玩家库、内存配表、具名账号和一格尚未落库的在线背包。
func bagOpsFixture(t *testing.T, move bool) (*actorBag, *gorm.DB, persistence.GMBagOperation) {
	t.Helper()
	db := persistence.UseMemoryDBForTest(t)
	if err := gcruntime.SeedDemoItems(context.Background(), db); err != nil {
		t.Fatal(err)
	}
	for _, row := range []any{
		&model.Account{UID: 51, Nickname: "test"},
		&model.Player{UID: 51, PlayerID: 7, Name: "角色甲"},
		&model.GMUser{ID: 9, Username: "ops", Role: "admin"},
	} {
		if err := db.Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}
	mb := newMemBag()
	mb.set(0, memSlot{itemID: 1001, count: 4, level: 6})
	p := &actorBag{playerID: 7, bags: map[int32]*memBag{2: mb}}
	op := persistence.GMBagOperation{UID: 51, NodeID: "10001", Perm: gmauth.PermBagClear, Route: "cherry-demo.remote.game.10001",
		Req: &protocol.GmBagOpsRequest{PlayerId: 7, BagType: 2, Access: &protocol.GmOpsAccess{
			UserId: 9, Username: "ops", Role: "admin", TargetId: strings.Repeat("d", 64), Route: "cherry-demo.remote.game.10001"}}}
	if move {
		op.Perm = gmauth.PermBagMove
		op.Req.FromSlot, op.Req.ToSlot = proto.Int32(0), proto.Int32(3)
	}
	return p, db, op
}

// runBagOps 用 Actor 的真实串行入口验证业务码，不依赖任何节点或外部连接。
func runBagOps(t *testing.T, p *actorBag, op persistence.GMBagOperation, want int32) *protocol.GmBagOpsResponse {
	t.Helper()
	out, c := p.runGMBag(context.Background(), op)
	if c != want || (want == code.OK) != (out != nil) {
		t.Fatalf("got %d, want %d, out=%v", c, want, out)
	}
	return out
}

// confirmBagOps 从预览原样填入确认单，后续测试仅改变指定字段。
func confirmBagOps(op persistence.GMBagOperation, preview *protocol.GmBagOpsResponse) persistence.GMBagOperation {
	op.Confirm = true
	op.Req = proto.Clone(op.Req).(*protocol.GmBagOpsRequest)
	op.Req.RequestId = op.Req.Access.TargetId + ":" + uuid.NewString()
	op.Req.PreviewId, op.Req.ConfirmName, op.Req.ConfirmText = preview.PreviewId, preview.ConfirmName, preview.ConfirmPhrase
	return op
}

// checkBagOps 验证成功审计和回执数，失败时预览可重试，拒绝记录不得包含输入文本。
func checkBagOps(t *testing.T, db *gorm.DB, op persistence.GMBagOperation, n int64) {
	t.Helper()
	var records []model.GMOpsReceipt
	if err := db.Where("request_id = ?", op.Req.RequestId).Find(&records).Error; err != nil || int64(len(records)) != n {
		t.Fatal(err, records)
	}
	var logs []model.GMOpLog
	if err := db.Where("action = ?", op.Perm).Find(&logs).Error; err != nil || int64(len(logs)) != n {
		t.Fatal(err, logs)
	}
	var prev model.GMOpsPreview
	if err := db.Where("preview_id = ?", op.Req.PreviewId).Take(&prev).Error; err != nil || (prev.Status == "used") != (n > 0) {
		t.Fatal(err, prev)
	}
	if n > 0 && (records[0].AuditID != logs[0].ID || !strings.Contains(logs[0].Detail, op.Req.PreviewId) || logs[0].ResultCode != code.OK) {
		t.Fatal(records, logs)
	}
}

// TestGMBagClear 覆盖脏包、全包稳定摘要、按类型清包、原单优先和确认单一次性。
func TestGMBagClear(t *testing.T) {
	p, db, op := bagOpsFixture(t, false)
	persistence.UseRedisForTest(t)
	mb := p.bags[2]
	mb.set(9, memSlot{itemID: 1001, count: 1})
	p.bags[4] = newMemBag()
	p.bags[4].set(0, memSlot{itemID: 2001, count: 1, level: 8})
	before := gtime.UnixNow()
	preview := runBagOps(t, p, op, code.OK)
	const canonical = `[{"slot":0,"itemId":1001,"count":4,"enhanceLevel":6},{"slot":9,"itemId":1001,"count":1,"enhanceLevel":0}]`
	if preview.SnapshotHash != fmt.Sprintf("%x", sha256.Sum256([]byte(canonical))) || preview.ConfirmPhrase != "确认清空" ||
		preview.ConfirmName != "角色甲" || preview.OperatorId != 9 || !strings.Contains(preview.Summary, "2 个槽位共 5 件") ||
		preview.ExpiresAt < before+300 || preview.ExpiresAt > gtime.UnixNow()+300 || mb.dirty() || len(mb.slots) != 2 {
		t.Fatal(preview)
	}
	again := runBagOps(t, p, op, code.OK)
	if again.SnapshotHash != preview.SnapshotHash || again.PreviewId == preview.PreviewId {
		t.Fatal(again)
	}
	confirm := confirmBagOps(op, preview)
	checkBagOps(t, db, confirm, 0)
	out := runBagOps(t, p, confirm, code.OK)
	if out.GetRemovedSlots() != 2 || out.GetRemovedItemCount() != 5 || len(p.bags[2].slots) != 0 || p.bags[2].dirty() {
		t.Fatal(out)
	}
	if err := p.flushDirty(); err != nil {
		t.Fatal(err)
	}
	var inventory []model.InventoryItem
	if err := db.Find(&inventory).Error; err != nil || len(inventory) != 1 || inventory[0].BagType != 4 || inventory[0].EnhanceLevel != 8 {
		t.Fatal(err, inventory)
	}
	p.bags[2].set(5, memSlot{itemID: 1001, count: 10})
	if got := runBagOps(t, p, confirm, code.OK); !proto.Equal(out, got) || !p.bags[2].dirty() {
		t.Fatal(got)
	}
	confirm.Req.BagType = 4
	runBagOps(t, p, confirm, code.GmOperationConflict)
	confirm.Req.BagType = 2
	checkBagOps(t, db, confirm, 1)
	runBagOps(t, p, confirmBagOps(op, preview), code.GmPreviewExpired)
}

// TestGMBagMove 确认副本与数据库一致，合并按配表上限，交换携带强化等级。
func TestGMBagMove(t *testing.T) {
	for _, tc := range []struct {
		name, action  string
		dst, from, to memSlot
	}{
		{"空格", "move", memSlot{}, memSlot{}, memSlot{1001, 4, 6}},
		{"全部合并", "merge", memSlot{1001, 2, 3}, memSlot{}, memSlot{1001, 6, 3}},
		{"部分合并", "merge", memSlot{1001, 98, 2}, memSlot{1001, 3, 6}, memSlot{1001, 99, 2}},
		{"交换", "swap", memSlot{2001, 1, 9}, memSlot{2001, 1, 9}, memSlot{1001, 4, 6}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, db, op := bagOpsFixture(t, true)
			if tc.dst.itemID != 0 {
				p.bags[2].set(3, tc.dst)
			}
			prev := runBagOps(t, p, op, code.OK)
			if prev.ConfirmPhrase != "确认移动" || prev.Summary == "" || prev.FromSlot == nil || p.bags[2].slots[0].count != 4 {
				t.Fatal(prev)
			}
			confirm := confirmBagOps(op, prev)
			out := runBagOps(t, p, confirm, code.OK)
			mb := p.bags[2]
			if mb.dirty() || mb.slots[0] != tc.from || mb.slots[3] != tc.to || out.Action != tc.action || out.SnapshotHash != prev.SnapshotHash {
				t.Fatal(out, mb)
			}
			loaded, err := loadMemBag(context.Background(), 7, 2)
			if err != nil || !maps.Equal(loaded.slots, mb.slots) {
				t.Fatal(err, loaded, mb)
			}
			if replay := runBagOps(t, p, confirm, code.OK); !proto.Equal(out, replay) {
				t.Fatal(replay)
			}
			checkBagOps(t, db, confirm, 1)
		})
	}
}

// TestGMBagOffline 离线未加载、同 uid 多角色及空包都不篡改在线角色的背包。
func TestGMBagOffline(t *testing.T) {
	p, db, op := bagOpsFixture(t, false)
	if err := db.Create(&model.Player{PlayerID: 8, UID: 51, Name: "角色乙"}).Error; err != nil {
		t.Fatal(err)
	}
	op.Req.PlayerId = 8
	preview := runBagOps(t, p, op, code.OK)
	if preview.ConfirmName != "角色乙" || preview.SnapshotHash != fmt.Sprintf("%x", sha256.Sum256([]byte("[]"))) {
		t.Fatal(preview)
	}
	out := runBagOps(t, p, confirmBagOps(op, preview), code.OK)
	if out.RemovedSlots == nil || out.RemovedItemCount == nil || out.GetRemovedSlots() != 0 || out.GetRemovedItemCount() != 0 || p.playerID != 7 || p.bags[2].slots[0].count != 4 {
		t.Fatal(out, p)
	}
	p = &actorBag{}
	op.Req.PlayerId = 7
	preview = runBagOps(t, p, op, code.OK)
	out = runBagOps(t, p, confirmBagOps(op, preview), code.OK)
	loaded, err := p.ensureBag(7, 2)
	if err != nil || out.GetRemovedItemCount() != 4 || len(loaded.slots) != 0 {
		t.Fatal(err, out, loaded)
	}
}

// TestGMBagReject 拒绝时不消费预览和操作号，不记录正文。
func TestGMBagReject(t *testing.T) {
	p, db, op := bagOpsFixture(t, false)
	confirm := confirmBagOps(op, runBagOps(t, p, op, code.OK))
	r := confirm.Req
	r.ConfirmName = "secret"
	runBagOps(t, p, confirm, code.GmBadRequest)
	r.ConfirmName = "角色甲"
	r.ConfirmText = "确认清空 "
	runBagOps(t, p, confirm, code.GmBadRequest)
	r.ConfirmText = "确认清空"
	r.BagType = 4
	runBagOps(t, p, confirm, code.GmPreviewMismatch)
	r.BagType = 2
	confirm.NodeID = "10002"
	runBagOps(t, p, confirm, code.GmPreviewMismatch)
	confirm.NodeID = "10001"
	if err := db.Model(&model.Account{}).Where("uid=?", 51).Update("banned", true).Error; err != nil {
		t.Fatal(err)
	}
	runBagOps(t, p, confirm, code.GmPreviewMismatch)
	if err := db.Model(&model.Account{}).Where("uid=?", 51).Update("banned", false).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&model.Player{}).Where("player_id=?", 7).Update("name", "改名").Error; err != nil {
		t.Fatal(err)
	}
	runBagOps(t, p, confirm, code.GmPreviewMismatch)
	if err := db.Model(&model.GMOpsPreview{}).Where("preview_id=?", r.PreviewId).Update("expires_at", gtime.Now().Add(-time.Second)).Error; err != nil {
		t.Fatal(err)
	}
	runBagOps(t, p, confirm, code.GmPreviewExpired)
	checkBagOps(t, db, confirm, 0)
	var logs []model.GMOpLog
	if err := db.Where("action=?", op.Perm+".reject").Find(&logs).Error; err != nil || len(logs) != 7 {
		t.Fatal(err, logs)
	}
	for _, log := range logs {
		if strings.Contains(log.Detail, "secret") || strings.Contains(log.Detail, "角色甲") {
			t.Fatal(log)
		}
	}
}

// TestGMBagChanged 移动外的其他槽或旧离线路径发生变化都不能沿用旧预览。
func TestGMBagChanged(t *testing.T) {
	p, db, op := bagOpsFixture(t, true)
	confirm := confirmBagOps(op, runBagOps(t, p, op, code.OK))
	p.bags[2].set(4, memSlot{1001, 5, 0})
	runBagOps(t, p, confirm, code.GmPreviewMismatch)
	checkBagOps(t, db, confirm, 0)
	confirm = confirmBagOps(op, runBagOps(t, p, op, code.OK))
	if err := db.Model(&model.InventoryItem{}).Where("slot=?", 4).Update("count", 6).Error; err != nil {
		t.Fatal(err)
	}
	runBagOps(t, p, confirm, code.GmPreviewMismatch)
	checkBagOps(t, db, confirm, 0)
	if p.bags[2].slots[0].count != 4 {
		t.Fatal("误移动")
	}
}

// TestGMBagPermissions 验证动态授权、撤权和跨操作者确认，operator 无默认清包或改槽权限。
func TestGMBagPermissions(t *testing.T) {
	for _, move := range []bool{false, true} {
		p, db, op := bagOpsFixture(t, move)
		if err := db.Create(&model.GMUser{ID: 10, Role: "operator", Username: "tester"}).Error; err != nil {
			t.Fatal(err)
		}
		admin := op.Req.Access
		op.Req.Access = &protocol.GmOpsAccess{UserId: 10, Username: "tester", Role: "operator", Route: op.Route, TargetId: admin.TargetId}
		runBagOps(t, p, op, code.GmForbidden)
		perm := model.GMRolePermission{RoleCode: "operator", Perm: op.Perm}
		if err := db.Create(&perm).Error; err != nil {
			t.Fatal(err)
		}
		confirm := confirmBagOps(op, runBagOps(t, p, op, code.OK))
		confirm.Req.Access = admin
		runBagOps(t, p, confirm, code.GmPreviewMismatch)
		confirm.Req.Access = op.Req.Access
		if err := db.Delete(&perm).Error; err != nil {
			t.Fatal(err)
		}
		runBagOps(t, p, confirm, code.GmForbidden)
		checkBagOps(t, db, confirm, 0)
	}
}

// TestGMBagRollback 分别中断回执预占、成功审计、回执定稿，均不得部分提交。
func TestGMBagRollback(t *testing.T) {
	for _, step := range []string{"INSERT ON gm_ops_receipts", "INSERT ON gm_ops_logs", "UPDATE ON gm_ops_receipts"} {
		t.Run(step, func(t *testing.T) {
			p, db, op := bagOpsFixture(t, false)
			confirm := confirmBagOps(op, runBagOps(t, p, op, code.OK))
			if err := db.Exec("CREATE TRIGGER fail BEFORE " + step + " BEGIN SELECT RAISE(ABORT,'secret'); END").Error; err != nil {
				t.Fatal(err)
			}
			runBagOps(t, p, confirm, code.GmSessionUnavailable)
			checkBagOps(t, db, confirm, 0)
			loaded, err := loadMemBag(context.Background(), 7, 2)
			if err != nil || loaded.slots[0].count != 4 || p.bags[2].slots[0].count != 4 || p.gmPending != nil {
				t.Fatal(err, loaded)
			}
			if err := db.Exec("DROP TRIGGER fail").Error; err != nil {
				t.Fatal(err)
			}
			runBagOps(t, p, confirm, code.OK)
			checkBagOps(t, db, confirm, 1)
		})
	}
}

// lostBagPool 仅测试替换内存库连接，按是否包含预占回执识别目标事务。
type lostBagPool struct {
	*sql.DB
	rollback, lost bool
}
type lostBagTx struct {
	*sql.Tx
	pool *lostBagPool
}

// BeginTx 透传真实事务及其锁，只包装提交动作。
func (p *lostBagPool) BeginTx(ctx context.Context, opts *sql.TxOptions) (gorm.ConnPool, error) {
	tx, err := p.DB.BeginTx(ctx, opts)
	if err != nil {
		return nil, err
	}
	return &lostBagTx{tx, p}, nil
}

// Commit 分别模拟已提交与回滚却未收到回执，故障仅触发一次。
func (tx *lostBagTx) Commit() error {
	var n int
	if tx.pool.lost || tx.QueryRow("SELECT COUNT(*) FROM gm_ops_receipts").Scan(&n) != nil || n == 0 {
		return tx.Tx.Commit()
	}
	tx.pool.lost = true
	if tx.pool.rollback {
		if err := tx.Tx.Rollback(); err != nil {
			return err
		}
	} else if err := tx.Tx.Commit(); err != nil {
		return err
	}
	return errors.New("模拟回执丢失")
}

// TestGMBagLostAck 确认超时保留旧内存；玩家首次操作先查回执，再由原单重试核对或补做。
func TestGMBagLostAck(t *testing.T) {
	for _, rollback := range []bool{true, false} {
		t.Run(fmt.Sprint(rollback), func(t *testing.T) {
			p, db, op := bagOpsFixture(t, false)
			confirm := confirmBagOps(op, runBagOps(t, p, op, code.OK))
			pool, err := db.DB()
			if err != nil {
				t.Fatal(err)
			}
			old := db.Statement.ConnPool
			defer func() { db.Statement.ConnPool = old }()
			fault := &lostBagPool{DB: pool, rollback: rollback}
			db.Statement.ConnPool = fault
			runBagOps(t, p, confirm, code.GmOperationPending)
			if !fault.lost || p.gmPending == nil || p.bags[2].slots[0].count != 4 {
				t.Fatal("未保留待核对状态")
			}
			mb, err := p.ensureBag(7, 2)
			if err != nil || p.gmPending != nil || (len(mb.slots) > 0) != rollback {
				t.Fatal(err, mb)
			}
			runBagOps(t, p, confirm, code.OK)
			if len(p.bags[2].slots) > 0 {
				t.Fatal("提交后仍有旧物品")
			}
			checkBagOps(t, db, confirm, 1)
		})
	}
}

// TestGMBagGrantPending 发奖凭证仍未决时不能继续确认，恢复后同号重试。
func TestGMBagGrantPending(t *testing.T) {
	p, db, op := bagOpsFixture(t, false)
	confirm := confirmBagOps(op, runBagOps(t, p, op, code.OK))
	p.pending = &bagGrant{playerID: 7, mailID: 999}
	runBagOps(t, p, confirm, code.GmOperationConflict)
	checkBagOps(t, db, confirm, 0)
	p.pending = nil
	runBagOps(t, p, confirm, code.OK)
}

// TestGMBagReservationRace 模拟预检后另一笔同号请求先提交。写事务必须复查，不能执行第二次模拟。
func TestGMBagReservationRace(t *testing.T) {
	p, db, op := bagOpsFixture(t, true)
	confirm := confirmBagOps(op, runBagOps(t, p, op, code.OK))
	ctx := context.Background()
	if out, c := confirm.Check(ctx); c != code.OK || out != nil {
		t.Fatal(c, out)
	}
	original := runBagOps(t, p, confirm, code.OK)
	fail := func([]persistence.GMBagSlot) (persistence.GMBagPlan, int32) {
		t.Fatal("已提交操作不能再次模拟")
		return persistence.GMBagPlan{}, code.GmBadRequest
	}
	if out, c := confirm.Apply(ctx, fail); c != code.OK || !proto.Equal(out, original) {
		t.Fatal(c, out)
	}
	confirm.Req.ToSlot = proto.Int32(5)
	if _, c := confirm.Apply(ctx, fail); c != code.GmOperationConflict {
		t.Fatal(c)
	}
	checkBagOps(t, db, confirm, 1)
}

// TestGMBagBoundaries 未配置背包、空源格、目标越界和堆叠已满均拒绝生成预览。
func TestGMBagBoundaries(t *testing.T) {
	p, db, op := bagOpsFixture(t, true)
	op.Req.BagType = 9999
	runBagOps(t, p, op, code.GmBadRequest)
	op.Req.BagType = 2
	op.Req.FromSlot = proto.Int32(8)
	runBagOps(t, p, op, code.GmBadRequest)
	op.Req.FromSlot, op.Req.ToSlot = proto.Int32(0), proto.Int32(32)
	runBagOps(t, p, op, code.GmBadRequest)
	op.Req.ToSlot = proto.Int32(3)
	p.bags[2].set(3, memSlot{1001, 99, 1})
	runBagOps(t, p, op, code.GmBadRequest)
	var n int64
	if err := db.Model(&model.GMOpsPreview{}).Count(&n).Error; err != nil || n != 0 {
		t.Fatal(n, err)
	}
}
