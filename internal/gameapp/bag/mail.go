package bag

import (
	"context"
	"maps"
	"slices"
	"strconv"
	"time"

	clog "github.com/cherry-game/cherry/logger"
	"github.com/example/mmo-server/internal/code"
	"github.com/example/mmo-server/internal/gameapp/world"
	"github.com/example/mmo-server/internal/nodecfg"
	"github.com/example/mmo-server/internal/persistence"
	"github.com/example/mmo-server/internal/persistence/model"
	"github.com/example/mmo-server/internal/protocol"
)

// bagGrant 只复制本次入包涉及的背包。其他脏包参与刷盘，但不参与返回。
type bagGrant struct {
	playerID, mailID int64
	businessID       string
	bags             map[int32]*memBag
	loaded           map[int32]*memBag // 本事务首次加载的原始槽位，提交前不发布到 Actor。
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
			if g.loaded == nil {
				g.loaded = make(map[int32]*memBag)
			}
			g.loaded[bt] = mb
		}
		mb = &memBag{slots: maps.Clone(mb.slots), touched: maps.Clone(mb.touched)}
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
	// 旧包中未标脏的堆叠已落库。只增加数量时避免反复尝试插入相同的唯一键。
	for _, diff := range diffs {
		base := p.bags[diff.BagType]
		if base == nil {
			base = g.loaded[diff.BagType]
		}
		if base == nil {
			continue
		}
		for i, c := range diff.Upserts {
			old, exists := base.slots[c.Slot]
			_, dirty := base.touched[c.Slot]
			if exists && !dirty && old.itemID == c.ItemID && old.level == c.Level && old.count < c.Count {
				diff.Upserts[i].PreviousCount = old.count
			}
		}
	}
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
	return p.resolvePendingContext(context.Background())
}

// resolvePendingContext GM 调用需把剩余时间传给锁定读，避免等待上笔事务超过调用方时限。
func (p *actorBag) resolvePendingContext(ctx context.Context) error {
	if p.gmPending != nil {
		if err := p.resolveGMPending(ctx); err != nil {
			return err
		}
	}
	g := p.pending
	if g == nil {
		return nil
	}
	ok, err := persistence.BagGrantCommitted(ctx, g.playerID, g.mailID, g.businessID, g.diffs)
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
	changed := map[int32]bool{}
	rsp, rc := p.takeOne(req, nil, changed)
	if rc == code.OK {
		rsp.Bags = p.changedBags(changed)
	}
	return rsp, rc
}

// takeOne 为每封信创建独立副本，只在确认提交后记录变更包类型。
func (p *actorBag) takeOne(req *protocol.MailTakeInternal, batch *persistence.MailClaimBatch, changed map[int32]bool) (*protocol.MailTakeResult, int32) {
	rsp := &protocol.MailTakeResult{Id: req.GetId(), Code: code.MailInvalid}
	if req.GetPlayerId() < 1 || rsp.Id < 1 {
		return rsp, rsp.Code
	}
	g, err := p.prepareGrant(req.PlayerId)
	if err == nil {
		g.mailID = req.Id
		err = batch.Claim(context.Background(), req.PlayerId, req.Id, func(ctx context.Context, items []model.MailAttachment) error {
			if len(items) == 0 {
				return persistence.ErrBagInvalid
			}
			for _, it := range items {
				if _, err := g.add(ctx, it.ItemID, it.Count); err != nil {
					return err
				}
			}
			start := time.Now()
			err := p.flushGrant(ctx, g)
			if batch != nil {
				batch.Flush += time.Since(start)
			}
			return err
		})
		err = p.finishGrant(g, err)
	}
	if err != nil {
		rsp.Code = persistence.MailErrorCode(err)
		return rsp, rsp.Code
	}
	rsp.Code = code.OK
	maps.Copy(changed, g.changed)
	return rsp, code.OK
}

// changedBags 同一类型只构建最后一份快照，按类型排序以稳定推送顺序。
func (p *actorBag) changedBags(changed map[int32]bool) []*protocol.BagListResponse {
	var bags []*protocol.BagListResponse
	for _, bt := range slices.Sorted(maps.Keys(changed)) {
		bags = append(bags, p.bags[bt].toProto(bt))
	}
	return bags
}

// mailBatch 合并跨 Actor 调用，不合并领取事务。首封满包时继续尝试其余邮件。
func (p *actorBag) mailBatch(req *protocol.MailBatchInternal) (*protocol.MailBatchResponse, int32) {
	// 只在两封之间停止，不打断正在提交的事务。预留响应时间，避免调用方超时后继续发放。
	deadline := time.Unix(0, req.GetSentAtNs()).Add(nodecfg.CallTimeout() - 100*time.Millisecond)
	uid, err := strconv.ParseInt(p.ActorID(), 10, 64)
	if err != nil || uid <= 0 {
		return nil, code.MailInvalid
	}
	return p.runMailBatch(req, func() bool {
		_, online := world.AgentPath(uid)
		return !online || !time.Now().Before(deadline)
	})
}

// runMailBatch 中断时以已处理的末条为游标，剩余未处理邮件继续保留在待领列表。
func (p *actorBag) runMailBatch(req *protocol.MailBatchInternal, stop func() bool) (*protocol.MailBatchResponse, int32) {
	if req.GetPlayerId() < 1 || len(req.Ids) == 0 || len(req.Ids) > persistence.MailSettings().TakeBatch {
		return nil, code.MailInvalid
	}
	start := time.Now()
	batch, err := persistence.PrepareMailClaims(context.Background(), req.PlayerId, req.Ids)
	if err != nil {
		return nil, code.MailFailed
	}
	out := &protocol.MailBatchResponse{}
	changed := map[int32]bool{}
	for _, id := range req.Ids {
		if stop() {
			if len(out.Results) == 0 {
				return nil, code.MailFailed
			}
			out.HasMore = true
			break
		}
		r, _ := p.takeOne(&protocol.MailTakeInternal{PlayerId: req.PlayerId, Id: id}, batch, changed)
		out.Results = append(out.Results, r)
	}
	snapshot := time.Now()
	out.Bags = p.changedBags(changed)
	if req.SentAtNs > 0 {
		clog.Infof("mail_batch n=%d wait_us=%d lock_us=%d flush_us=%d commit_us=%d snapshot_us=%d total_us=%d", len(out.Results), (start.UnixNano()-req.SentAtNs)/1000, batch.Lock.Microseconds(), batch.Flush.Microseconds(), batch.Commit.Microseconds(), time.Since(snapshot).Microseconds(), time.Since(start).Microseconds())
	}
	return out, code.OK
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
