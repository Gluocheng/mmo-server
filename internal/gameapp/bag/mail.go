package bag

import (
	"context"
	"maps"
	"slices"

	clog "github.com/cherry-game/cherry/logger"
	"github.com/example/mmo-server/internal/code"
	"github.com/example/mmo-server/internal/persistence"
	"github.com/example/mmo-server/internal/persistence/model"
	"github.com/example/mmo-server/internal/protocol"
)

// bagGrant 只复制本次入包涉及的背包。其他脏包参与刷盘，但不参与返回。
type bagGrant struct {
	playerID, mailID int64
	businessID       string
	bags             map[int32]*memBag
	changed          map[int32]bool
	diffs            []persistence.BagDiff
	committed        bool
}

// prepareGrant 拒绝过期角色的请求，避免把当前角色的脏数据写给另一个角色。
func (p *actorBag) prepareGrant(playerID int64) (*bagGrant, error) {
	if err := p.resolvePending(); err != nil {
		return nil, err
	}
	if (p.playerID != 0 && p.playerID != playerID) || (p.sheet != nil && p.sheet.PlayerID != 0 && p.sheet.PlayerID != playerID) {
		return nil, persistence.ErrBagInvalid
	}
	bags := make(map[int32]*memBag, len(p.bags))
	maps.Copy(bags, p.bags)
	return &bagGrant{playerID: playerID, bags: bags, changed: make(map[int32]bool)}, nil
}

// add 在同一份副本上连续模拟堆叠和占格。任一附件失败时整份副本作废。
func (g *bagGrant) add(ctx context.Context, itemID, count int32) (int32, error) {
	bt, err := memResolveBagType(itemID)
	if err != nil {
		return 0, err
	}
	mb := g.bags[bt]
	if !g.changed[bt] {
		if mb == nil {
			mb, err = loadMemBag(ctx, g.playerID, bt)
			if err != nil {
				return bt, err
			}
		} else {
			mb = &memBag{slots: maps.Clone(mb.slots), touched: maps.Clone(mb.touched)}
		}
		g.bags[bt] = mb
		g.changed[bt] = true
	}
	// 一份附件可能跨多栈，按单栈上限调用普通背包接口。
	limit := memMaxStack(itemID)
	if count < 1 || limit < 1 {
		return bt, persistence.ErrBagInvalid
	}
	if count > mb.itemRoom(bt, itemID) {
		return bt, persistence.ErrBagFull
	}
	for count > 0 {
		n := min(count, limit)
		if err := mb.add(bt, itemID, n); err != nil {
			return bt, err
		}
		count -= n
	}
	return bt, nil
}

// flushGrant 仅记录完整刷盘的副本。外层随后写凭证失败或提交超时时需要核对。
func (p *actorBag) flushGrant(ctx context.Context, g *bagGrant) error {
	diffs := bagDiffs(g.bags)
	rows, dirty := p.peekEquipDirty()
	if err := persistence.FlushPlayer(ctx, g.playerID, diffs, rows, dirty); err != nil {
		return err
	}
	g.diffs = diffs
	return nil
}

// publish 在 Actor 串行执行期间替换背包并确认本轮落库。
func (p *actorBag) publish(g *bagGrant) {
	g.committed = true
	p.playerID, p.bags = g.playerID, g.bags
	p.ackFlush()
}

// resolvePending 核对失败时保留原内存和副本，禁止旧脏槽覆盖可能已经提交的奖励。
func (p *actorBag) resolvePending() error {
	g := p.pending
	if g == nil {
		return nil
	}
	ok, err := persistence.BagGrantCommitted(context.Background(), g.playerID, g.mailID, g.businessID, g.diffs)
	if err != nil {
		clog.Warnf("bag grant check player_id=%d mail_id=%d err=%v", g.playerID, g.mailID, err)
		return err
	}
	if ok {
		p.publish(g)
	}
	p.pending = nil
	return nil
}

// finishGrant 未进入刷盘的重放、满包转邮件及模拟失败均不改变原背包。
func (p *actorBag) finishGrant(g *bagGrant, err error) error {
	if len(g.diffs) == 0 {
		return err
	}
	if err == nil {
		p.publish(g)
		return nil
	}
	p.pending = g
	if p.resolvePending() == nil && g.committed {
		return nil
	}
	return err
}

// mailTake 锁信后模拟全部附件，只向上层返回受影响的背包快照。
func (p *actorBag) mailTake(req *protocol.MailTakeInternal) (*protocol.MailTakeResult, int32) {
	rsp := &protocol.MailTakeResult{Id: req.GetId(), Code: code.MailInvalid}
	if req.GetPlayerId() < 1 || rsp.Id < 1 {
		return rsp, rsp.Code
	}
	g, err := p.prepareGrant(req.PlayerId)
	if err == nil {
		g.mailID = req.Id
		err = persistence.ClaimMail(context.Background(), req.PlayerId, req.Id, func(ctx context.Context, items []model.MailAttachment) error {
			if len(items) == 0 {
				return persistence.ErrBagInvalid
			}
			for _, it := range items {
				if _, err := g.add(ctx, it.ItemID, it.Count); err != nil {
					return err
				}
			}
			return p.flushGrant(ctx, g)
		})
		err = p.finishGrant(g, err)
	}
	if err != nil {
		rsp.Code = persistence.MailErrorCode(err)
		return rsp, rsp.Code
	}
	rsp.Code = code.OK
	for _, bt := range slices.Sorted(maps.Keys(g.changed)) {
		rsp.Bags = append(rsp.Bags, g.bags[bt].toProto(bt))
	}
	return rsp, code.OK
}

// rewardDeliver 业务号重放不重复入包，整份放不下交给持久层转邮件。通知由上层处理。
func (p *actorBag) rewardDeliver(req *protocol.RewardDeliverRequest) (*protocol.RewardDeliverResponse, int32) {
	if req.GetPlayerId() < 1 || req.ItemId < 1 || req.Count < 1 {
		return nil, code.BagItemInvalid
	}
	g, err := p.prepareGrant(req.PlayerId)
	if err != nil {
		return nil, bagErrorCode(err)
	}
	g.businessID = req.BusinessId
	var placedType int32
	out, err := persistence.DeliverKillOnce(context.Background(), req.BusinessId, req.PlayerId, req.ItemId, req.Count, req.MonsterId, func(ctx context.Context) (int32, error) {
		bt, err := g.add(ctx, req.ItemId, req.Count)
		if err != nil {
			return bt, err
		}
		placedType = bt
		return bt, p.flushGrant(ctx, g)
	})
	if err := p.finishGrant(g, err); err != nil {
		return nil, bagErrorCode(err)
	}
	rsp := &protocol.RewardDeliverResponse{Placed: out.Placed, BagType: out.BagType, ClaimId: out.ClaimID}
	if g.committed {
		// 提交回执丢失后，凭证核实成功时原返回值可能为空。
		rsp.Placed, rsp.BagType = true, placedType
		rsp.Bag = g.bags[placedType].toProto(placedType)
	}
	return rsp, code.OK
}
