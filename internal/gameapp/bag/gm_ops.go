package bag

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"time"

	cprofile "github.com/cherry-game/cherry/profile"
	gcruntime "github.com/example/mmo-server/gameconfig/pkg/runtime"
	"github.com/example/mmo-server/internal/code"
	"github.com/example/mmo-server/internal/gmauth"
	"github.com/example/mmo-server/internal/nodecfg"
	"github.com/example/mmo-server/internal/persistence"
	"github.com/example/mmo-server/internal/protocol"
	"google.golang.org/protobuf/proto"
)

// registerGMBagOps 每个方法固定操作和阶段，离线角色也由同一个 uid 邮箱串行处理。
func (p *actorBag) registerGMBagOps() {
	p.Remote().Register("gmClearPreview", p.gmHandler(gmauth.PermBagClear, false))
	p.Remote().Register("gmClearConfirm", p.gmHandler(gmauth.PermBagClear, true))
	p.Remote().Register("gmMovePreview", p.gmHandler(gmauth.PermBagMove, false))
	p.Remote().Register("gmMoveConfirm", p.gmHandler(gmauth.PermBagMove, true))
}

// gmHandler 从实际订阅和 Actor 路径取节点与 uid，不信任入参携带的路由。
func (p *actorBag) gmHandler(perm string, confirm bool) func(*protocol.GmBagOpsRequest) (*protocol.GmBagOpsResponse, int32) {
	return func(req *protocol.GmBagOpsRequest) (*protocol.GmBagOpsResponse, int32) {
		uid, err := strconv.ParseInt(p.ActorID(), 10, 64)
		if err != nil || uid < 1 {
			return nil, code.GmOperationConflict
		}
		prefix := cprofile.GetConfig("cluster").GetConfig("nats").GetString("prefix", "node")
		node := p.App().NodeID()
		route := fmt.Sprintf("cherry-%s.remote.%s.%s", prefix, p.App().NodeType(), node)
		ttl := cprofile.GetConfig("gm").GetConfig("ops").GetInt("preview_ttl_seconds", 300)
		// 同一时限覆盖核对、刷盘和写事务，预留 Actor 响应时间。
		ctx, cancel := context.WithTimeout(context.Background(), nodecfg.CallTimeout()-100*time.Millisecond)
		defer cancel()
		return p.runGMBag(ctx, persistence.GMBagOperation{Route: route, NodeID: node, UID: uid, Perm: perm, Confirm: confirm, TTL: time.Duration(ttl) * time.Second, Req: req})
	}
}

// runGMBag 只有首次成功提交才能替换内存。其他角色使用临时背包，不改变在线角色、穿着或卸载定时器。
func (p *actorBag) runGMBag(ctx context.Context, op persistence.GMBagOperation) (out *protocol.GmBagOpsResponse, c int32) {
	defer func() {
		if c != code.OK {
			op.Reject(ctx, c)
		}
	}()
	out, c = op.Check(ctx)
	if c != code.OK {
		return nil, c
	}
	if err := p.resolvePendingContext(ctx); err != nil {
		return nil, code.GmOperationConflict
	}
	if out != nil {
		return out, c
	}
	if p.sheet != nil && p.sheet.PlayerID > 0 && p.playerID > 0 && p.sheet.PlayerID != p.playerID {
		return nil, code.GmOperationConflict
	}
	if err := p.flushResolved(ctx); err != nil {
		return nil, code.GmSessionUnavailable
	}
	r := op.Req
	var next *memBag
	out, c = op.Apply(ctx, func(rows []persistence.GMBagSlot) (persistence.GMBagPlan, int32) {
		var empty persistence.GMBagPlan
		if !gcruntime.BagTypeExists(r.BagType) {
			if op.Confirm {
				return empty, code.GmPreviewMismatch
			}
			return empty, code.GmBadRequest
		}
		var current *memBag
		if p.playerID == r.PlayerId {
			current = p.bags[r.BagType]
		}
		if current == nil {
			current = gmLoadBag(rows)
		} else if !slices.Equal(current.gmSlots(), rows) {
			// 旧离线路径可能已改库。仅失效已刷干净的这一包，下次操作重新加载。
			delete(p.bags, r.BagType)
			return empty, code.GmPreviewMismatch
		}
		var plan persistence.GMBagPlan
		var err error
		next, plan, err = current.gmSimulate(r)
		if err != nil {
			if op.Confirm {
				return empty, code.GmPreviewMismatch
			}
			return empty, code.GmBadRequest
		}
		return plan, code.OK
	})
	if op.Confirm && next != nil {
		switch c {
		case code.OK:
			p.gmPublish(r, next)
		case code.GmOperationPending:
			// Cherry 可能在返回后回收请求。单独保存本次请求，核对前不发布副本。
			op.Req = proto.Clone(r).(*protocol.GmBagOpsRequest)
			p.gmPending = &op
		}
	}
	return out, c
}

// gmLoadBag 只用事务内锁定的行加载内存，避免在同一事务中再借一条连接。
func gmLoadBag(rows []persistence.GMBagSlot) *memBag {
	mb := newMemBag()
	for _, s := range rows {
		mb.slots[s.Slot] = memSlot{itemID: s.ItemID, count: s.Count, level: s.EnhanceLevel}
	}
	return mb
}

// gmSlots 对全包或涉及的非空槽按槽号升序规范化；空包也返回 []。
func (mb *memBag) gmSlots(only ...int32) []persistence.GMBagSlot {
	out := make([]persistence.GMBagSlot, 0)
	for _, slot := range mb.sortedSlots() {
		if len(only) > 0 && !slices.Contains(only, slot) {
			continue
		}
		s := mb.slots[slot]
		out = append(out, persistence.GMBagSlot{Slot: slot, ItemID: s.itemID, Count: s.count, EnhanceLevel: s.level})
	}
	return out
}

// gmSimulate 改槽直接复用玩家的 move，保留堆叠上限、强化等级和部分合并语义。
func (mb *memBag) gmSimulate(r *protocol.GmBagOpsRequest) (*memBag, persistence.GMBagPlan, error) {
	next := newMemBag()
	var plan persistence.GMBagPlan
	if r.FromSlot == nil {
		plan.Before, plan.After = mb.gmSlots(), next.gmSlots()
		var total int64
		for _, s := range plan.Before {
			total += int64(s.Count)
		}
		plan.Summary = fmt.Sprintf("将清空 %d 个槽位共 %d 件物品，清空后剩余 0 件", len(plan.Before), total)
		return next, plan, nil
	}
	from, to := *r.FromSlot, *r.ToSlot
	maps.Copy(next.slots, mb.slots)
	if err := next.move(r.BagType, from, to); err != nil {
		return nil, plan, err
	}
	plan.Before, plan.After = mb.gmSlots(from, to), next.gmSlots(from, to)
	src, dst := mb.slots[from], mb.slots[to]
	switch {
	case dst.itemID == 0:
		plan.Action = "move"
		plan.Summary = fmt.Sprintf("将槽 %d 的道具 %d 共 %d 件移至空槽 %d", from, src.itemID, src.count, to)
	case dst.itemID == src.itemID:
		plan.Action = "merge"
		plan.Summary = fmt.Sprintf("将道具 %d 从槽 %d 合并至槽 %d，数量由 %d、%d 变为 %d、%d", src.itemID, from, to, src.count, dst.count, next.slots[from].count, next.slots[to].count)
	default:
		plan.Action = "swap"
		plan.Summary = fmt.Sprintf("将交换槽 %d 的道具 %d（强化 %d）与槽 %d 的道具 %d（强化 %d）", from, src.itemID, src.level, to, dst.itemID, dst.level)
	}
	return next, plan, nil
}

// gmPublish 只发布当前服务角色的变更，离线临时副本提交后释放，下次进场从库加载。
func (p *actorBag) gmPublish(r *protocol.GmBagOpsRequest, mb *memBag) {
	if p.playerID != r.PlayerId {
		return
	}
	if p.bags == nil {
		p.bags = make(map[int32]*memBag)
	}
	p.bags[r.BagType] = mb
	p.ackFlush()
}

// resolveGMPending 核对结果期间保留原内存；有回执才从库重载，空包为非 nil 的空数组。
func (p *actorBag) resolveGMPending(ctx context.Context) error {
	op := p.gmPending
	rows, err := op.Recover(ctx)
	if err != nil {
		return err
	}
	if rows != nil {
		p.gmPublish(op.Req, gmLoadBag(rows))
	}
	p.gmPending = nil
	return nil
}
