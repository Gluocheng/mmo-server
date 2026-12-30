package persistence

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/example/mmo-server/internal/code"
	"github.com/example/mmo-server/internal/gmauth"
	"github.com/example/mmo-server/internal/gtime"
	"github.com/example/mmo-server/internal/persistence/model"
	pb "github.com/example/mmo-server/internal/protocolpb/gen"
	"github.com/go-sql-driver/mysql"
	"github.com/google/uuid"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const (
	GMBagClearPhrase = "确认清空"
	GMBagMovePhrase  = "确认移动"
)

// GMBagOperation 由背包 Actor 绑定实际节点、方法和 uid，不能取自客户端。
type GMBagOperation struct {
	Route, NodeID, Perm string
	UID                 int64
	Confirm             bool
	TTL                 time.Duration
	Req                 *pb.GmBagOpsRequest
}

// ValidGMBagRequest 两端共用。0 是合法槽号，缺省与 0 不能等价。
func ValidGMBagRequest(r *pb.GmBagOpsRequest, perm string, confirm bool) bool {
	if r.GetPlayerId() < 1 || r.BagType < 1 || r.Access == nil {
		return false
	}
	switch perm {
	case gmauth.PermBagClear:
		if r.FromSlot != nil || r.ToSlot != nil || (confirm && r.ConfirmName == "") {
			return false
		}
	case gmauth.PermBagMove:
		if r.FromSlot == nil || r.ToSlot == nil || *r.FromSlot < 0 || *r.ToSlot < 0 || *r.FromSlot == *r.ToSlot || r.ConfirmName != "" {
			return false
		}
	default:
		return false
	}
	if !confirm {
		return r.PreviewId == "" && r.RequestId == "" && r.ConfirmText == "" && r.ConfirmName == ""
	}
	return r.ConfirmText != "" && ValidGMTargetRequestID(r.PreviewId, r.Access.TargetId) && ValidGMTargetRequestID(r.RequestId, r.Access.TargetId)
}

// GMBagSlot 按 slot 升序组成数组，JSON 字段顺序固定，空包编码为 []。
type GMBagSlot struct {
	Slot         int32 `json:"slot"`
	ItemID       int32 `json:"itemId"`
	Count        int32 `json:"count"`
	EnhanceLevel int32 `json:"enhanceLevel"`
}

// GMBagPlan 由 Actor 在临时副本上计算。清空的 Before 为全包，改槽仅记录涉及的两格。
type GMBagPlan struct {
	Before  []GMBagSlot `json:"before"`
	After   []GMBagSlot `json:"after"`
	Action  string      `json:"action,omitempty"`
	Summary string      `json:"summary"`
}

// bagDigest 只接收固定字段的可序列化值，散列使用无缩进 UTF-8 JSON。
func bagDigest(v any) string {
	raw, _ := json.Marshal(v)
	return fmt.Sprintf("%x", sha256.Sum256(raw))
}

// write 将操作者和角色绑定到通用操作号、审计及参数摘要。
func (op GMBagOperation) write() *gmWrite {
	w := newGMWrite(op.Route, op.Perm, op.Req.GetRequestId(), op.Req.GetAccess())
	w.playerID, w.uid = op.Req.GetPlayerId(), op.UID
	return w
}

// receipt 除原预览参数，还绑定预览编号和输入的确认信息，重放只读原回执。
func (op GMBagOperation) receipt() model.GMOpsReceipt {
	r := op.Req
	rec := op.write().receipt(bagDigest([]any{r.BagType, r.FromSlot, r.ToSlot, r.PreviewId, r.ConfirmName, r.ConfirmText}))
	rec.NodeID = op.NodeID
	return rec
}

// verify 在当前连接实测目标。确认阶段目标发生变化时拒绝继续使用旧预览。
func (op GMBagOperation) verify(ctx context.Context) int32 {
	target, err := transactionTarget(ctx)
	if err != nil {
		return code.GmSessionUnavailable
	}
	err = VerifyGMOpsAccess(ctx, op.write().access, op.Perm, op.Route, target.ID)
	if op.Confirm && IsGMOpsTargetMismatch(err) {
		return code.GmPreviewMismatch
	}
	return GMOpsAccessCode(err)
}

// replay 锁定读等待并发提交结束。未找到回执才允许进入预览检查。
func (op GMBagOperation) replay(tx *gorm.DB) (*pb.GmBagOpsResponse, int32) {
	var rec model.GMOpsReceipt
	err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("request_id = ?", op.Req.RequestId).Take(&rec).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, code.OK
	}
	if err != nil {
		if bagReceiptBusy(err) {
			return nil, code.GmOperationInProgress
		}
		return nil, code.GmSessionUnavailable
	}
	expected := op.receipt()
	if rec.ParamsHash != expected.ParamsHash || rec.Op != op.Perm || rec.NodeID != op.NodeID ||
		rec.OperatorID != expected.OperatorID || rec.OperatorUsername != expected.OperatorUsername ||
		rec.TargetID != expected.TargetID || rec.TargetPlayerID != expected.TargetPlayerID {
		return nil, code.GmOperationConflict
	}
	var out pb.GmBagOpsResponse
	if protojson.Unmarshal([]byte(rec.Response), &out) != nil || out.RequestId != rec.RequestID {
		return nil, code.GmOperationPending
	}
	return &out, rec.ResultCode
}

// bagReceiptBusy 只在锁读或预占同一回执超时时返回处理中，其他存储错误不能误报为并发。
func bagReceiptBusy(err error) bool {
	var server *mysql.MySQLError
	return errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &server) && server.Number == 1205)
}

// Check 在刷盘和读取背包前校验身份，原单回放不依赖当前配表、背包内容或预览状态。
func (op GMBagOperation) Check(ctx context.Context) (*pb.GmBagOpsResponse, int32) {
	if op.UID < 1 || op.NodeID == "" || !ValidGMBagRequest(op.Req, op.Perm, op.Confirm) {
		return nil, code.GmBadRequest
	}
	var out *pb.GmBagOpsResponse
	var c int32
	err := WithinTx(ctx, func(tc context.Context) error {
		c = op.verify(tc)
		if c == code.OK && op.Confirm {
			out, c = op.replay(DBFromContext(tc))
			if c != code.OK {
				return errGMWriteRejected
			}
		}
		return nil
	})
	if err != nil && !errors.Is(err, errGMWriteRejected) {
		return nil, code.GmSessionUnavailable
	}
	return out, c
}

// Reject 仅在有可核实的具名身份、确认明确拒绝时单独审计，不记录确认输入或请求正文。
func (op GMBagOperation) Reject(ctx context.Context, c int32) {
	if !op.Confirm || (op.Perm != gmauth.PermBagClear && op.Perm != gmauth.PermBagMove) {
		return
	}
	switch c {
	case code.GmBadRequest, code.GmForbidden, code.GmTargetNotFound, code.GmPreviewExpired, code.GmPreviewMismatch, code.GmOperationConflict:
	default:
		return
	}
	w := op.write()
	if db == nil || w.access.UserID < 1 {
		return
	}
	_ = WithinTx(ctx, func(tc context.Context) error {
		if _, err := transactionTarget(tc); err != nil {
			return err
		}
		tx := DBFromContext(tc)
		var user model.GMUser
		if err := tx.Select("username", "role", "disabled").First(&user, w.access.UserID).Error; err != nil {
			return err
		}
		if user.Disabled || user.Username != w.access.Username || user.Role != w.access.Role {
			return nil
		}
		return tx.Create(w.gmAudit(w.op+".reject", c)).Error
	})
}

// Apply 在刷盘成功后复核权限。先预占唯一操作号，副本、预览、审计和回执任一失败均回滚。
// plan 只在首次执行时调用，入参是事务锁定的数据库快照；重放永远不会发布新副本。
func (op GMBagOperation) Apply(ctx context.Context, plan func([]GMBagSlot) (GMBagPlan, int32)) (*pb.GmBagOpsResponse, int32) {
	if op.UID < 1 || op.NodeID == "" || !ValidGMBagRequest(op.Req, op.Perm, op.Confirm) {
		return nil, code.GmBadRequest
	}
	var out *pb.GmBagOpsResponse
	var c int32
	prepared := false
	err := WithinTx(ctx, func(tc context.Context) error {
		if c = op.verify(tc); c != code.OK {
			return errGMWriteRejected
		}
		tx := DBFromContext(tc)
		var rec model.GMOpsReceipt
		if op.Confirm {
			rec = op.receipt()
			if err := tx.Create(&rec).Error; err != nil {
				if bagReceiptBusy(err) {
					c = code.GmOperationInProgress
					return errGMWriteRejected
				}
				if !isDuplicateEntry(err) && !errors.Is(err, gorm.ErrDuplicatedKey) {
					return errGMWriteFailed
				}
				out, c = op.replay(tx)
				if c != code.OK {
					return errGMWriteRejected
				}
				if out == nil {
					return errGMWriteFailed
				}
				return nil
			}
		}
		out, c = op.applyLocked(tc, plan)
		if c != code.OK {
			return errGMWriteRejected
		}
		if !op.Confirm {
			return nil
		}
		raw, err := protojson.Marshal(out)
		if err != nil {
			return errGMWriteFailed
		}
		audit := op.write().gmAudit(op.Perm, code.OK)
		audit.Detail += fmt.Sprintf(" requestId=%s previewId=%s bagType=%d snapshotHash=%s", out.RequestId, out.PreviewId, out.BagType, out.SnapshotHash)
		if op.Perm == gmauth.PermBagClear {
			audit.Detail += fmt.Sprintf(" removedSlots=%d removedItemCount=%d", out.GetRemovedSlots(), out.GetRemovedItemCount())
		} else {
			audit.Detail += fmt.Sprintf(" fromSlot=%d toSlot=%d action=%s", out.GetFromSlot(), out.GetToSlot(), out.Action)
		}
		if err := tx.Create(audit).Error; err != nil {
			return errGMWriteFailed
		}
		result := tx.Model(&rec).Updates(map[string]any{"response": string(raw), "audit_id": audit.ID, "result_code": code.OK})
		if result.Error != nil || result.RowsAffected != 1 {
			return errGMWriteFailed
		}
		prepared = true
		return nil
	})
	switch {
	case err == nil:
		return out, c
	case errors.Is(err, errGMWriteRejected):
		return nil, c
	case prepared:
		return nil, code.GmOperationPending
	default:
		return nil, code.GmSessionUnavailable
	}
}

// lockedBag 从唯一索引范围按槽号升序锁读，防止旧版离线发放变更被整包删除覆盖。
func lockedBag(tx *gorm.DB, playerID int64, bagType int32) ([]GMBagSlot, error) {
	rows := make([]GMBagSlot, 0)
	err := tx.Model(&model.InventoryItem{}).Clauses(clause.Locking{Strength: "UPDATE"}).
		Select("slot", "item_id", "count", "enhance_level").Where("player_id = ? AND bag_type = ?", playerID, bagType).Order("slot").Find(&rows).Error
	return rows, err
}

// applyLocked 比较全包摘要后才模拟改槽，避免源槽已空时把快照变化误报成参数错误。
func (op GMBagOperation) applyLocked(ctx context.Context, simulate func([]GMBagSlot) (GMBagPlan, int32)) (*pb.GmBagOpsResponse, int32) {
	tx, r := DBFromContext(ctx), op.Req
	lock := clause.Locking{Strength: "UPDATE"}
	var prev model.GMOpsPreview
	if op.Confirm {
		err := tx.Clauses(lock).Where("preview_id = ?", r.PreviewId).Take(&prev).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, code.GmPreviewExpired
		}
		if err != nil {
			return nil, code.GmSessionUnavailable
		}
		if prev.Status != "pending" || !gtime.Now().Before(prev.ExpiresAt) {
			return nil, code.GmPreviewExpired
		}
	}
	player, c := op.write().lockPlayer(tx)
	if c != code.OK || player.DeletedAt != nil || player.UID != op.UID {
		if c == code.GmSessionUnavailable {
			return nil, c
		}
		if op.Confirm {
			return nil, code.GmPreviewMismatch
		}
		return nil, code.GmTargetNotFound
	}
	var account model.Account
	err := tx.Clauses(lock).Select("uid", "banned", "banned_until").Where("uid = ?", op.UID).Take(&account).Error
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, code.GmSessionUnavailable
	}
	if err != nil || (account.Banned && (account.BannedUntil == 0 || account.BannedUntil > gtime.UnixNow())) {
		if op.Confirm {
			return nil, code.GmPreviewMismatch
		}
		return nil, code.GmOperationConflict
	}
	rows, err := lockedBag(tx, r.PlayerId, r.BagType)
	if err != nil {
		return nil, code.GmSessionUnavailable
	}
	params := bagDigest([]any{op.Perm, op.Route, op.UID, r.PlayerId, player.Name, r.BagType, r.FromSlot, r.ToSlot, r.Access.Role})
	out := &pb.GmBagOpsResponse{PlayerId: r.PlayerId, BagType: r.BagType, FromSlot: r.FromSlot, ToSlot: r.ToSlot, SnapshotHash: bagDigest(rows)}
	phrase := GMBagMovePhrase
	if op.Perm == gmauth.PermBagClear {
		phrase = GMBagClearPhrase
	}
	if op.Confirm {
		if prev.OperatorID != r.Access.UserId || prev.OperatorUsername != r.Access.Username || prev.Op != op.Perm ||
			prev.TargetID != r.Access.TargetId || prev.NodeID != op.NodeID || prev.TargetUID != op.UID ||
			prev.TargetPlayerID != r.PlayerId || prev.BagType != r.BagType || prev.ParamsHash != params || prev.SnapshotHash != out.SnapshotHash {
			return nil, code.GmPreviewMismatch
		}
		if r.ConfirmText != phrase || (op.Perm == gmauth.PermBagClear && r.ConfirmName != player.Name) {
			return nil, code.GmBadRequest
		}
	}
	plan, c := simulate(rows)
	if c != code.OK {
		return nil, c
	}
	// 绑定移动后的实际堆叠数量。配表热更导致相同源格产生不同结果时必须重新预览。
	raw, _ := json.Marshal(plan)
	now := gtime.Now()
	if !op.Confirm {
		if op.TTL <= 0 {
			op.TTL = 300 * time.Second
		}
		id, err := uuid.NewRandom()
		if err != nil {
			return nil, code.GmSessionUnavailable
		}
		prev = model.GMOpsPreview{
			PreviewID: r.Access.TargetId + ":" + id.String(), OperatorID: r.Access.UserId, OperatorUsername: r.Access.Username, Op: op.Perm,
			TargetID: r.Access.TargetId, NodeID: op.NodeID, TargetUID: op.UID, TargetPlayerID: r.PlayerId, BagType: r.BagType,
			ParamsHash: params, SnapshotHash: out.SnapshotHash, SnapshotJSON: string(raw), Status: "pending", CreatedAt: now, ExpiresAt: now.Add(op.TTL).Truncate(time.Second),
		}
		if tx.Create(&prev).Error != nil {
			return nil, code.GmSessionUnavailable
		}
		out.PreviewId, out.Summary, out.ConfirmPhrase = prev.PreviewID, plan.Summary, phrase
		out.TargetId, out.NodeId, out.ExpiresAt = prev.TargetID, op.NodeID, prev.ExpiresAt.Unix()
		if op.Perm == gmauth.PermBagClear {
			out.OperatorId, out.ConfirmName = r.Access.UserId, player.Name
		}
		return out, code.OK
	}
	if prev.SnapshotJSON != string(raw) {
		return nil, code.GmPreviewMismatch
	}
	res := tx.Model(&prev).Where("status = ? AND expires_at > ?", "pending", now).Updates(map[string]any{"used_at": now, "status": "used"})
	if res.Error != nil {
		return nil, code.GmSessionUnavailable
	}
	if res.RowsAffected != 1 {
		return nil, code.GmPreviewExpired
	}
	out.PreviewId, out.RequestId = r.PreviewId, r.RequestId
	if op.Perm == gmauth.PermBagClear {
		var total int64
		for _, slot := range rows {
			total += int64(slot.Count)
		}
		out.RemovedSlots, out.RemovedItemCount = proto.Int32(int32(len(rows))), proto.Int64(total)
		res = tx.Where("player_id = ? AND bag_type = ?", r.PlayerId, r.BagType).Delete(&model.InventoryItem{})
		if res.Error != nil {
			return nil, code.GmSessionUnavailable
		}
		if res.RowsAffected != int64(len(rows)) {
			return nil, code.GmPreviewMismatch
		}
		AfterCommit(ctx, func(tc context.Context) { invalidateBagCache(tc, r.PlayerId, r.BagType) })
	} else {
		diff := BagDiff{BagType: r.BagType}
		for _, s := range plan.After {
			diff.Upserts = append(diff.Upserts, BagSlotChange{Slot: s.Slot, ItemID: s.ItemID, Count: s.Count, Level: s.EnhanceLevel})
		}
		if len(plan.After) == 1 {
			diff.Removes = []int32{r.GetFromSlot()}
		}
		if err := FlushPlayer(ctx, r.PlayerId, []BagDiff{diff}, nil, false); err != nil {
			return nil, code.GmSessionUnavailable
		}
		out.Action = plan.Action
	}
	return out, code.OK
}

// Recover 在新事务中锁读回执，等待原事务结束。原操作未提交时返回 nil，不清除其他脏包。
func (op GMBagOperation) Recover(ctx context.Context) ([]GMBagSlot, error) {
	ctx, cancel := opContext(ctx)
	defer cancel()
	var slots []GMBagSlot
	err := WithinTx(ctx, func(tc context.Context) error {
		target, err := transactionTarget(tc)
		if err != nil || target.ID != op.Req.Access.TargetId {
			return errGMOpsTarget
		}
		tx := DBFromContext(tc)
		var rec model.GMOpsReceipt
		err = tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("request_id = ?", op.Req.RequestId).Take(&rec).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		if rec.ParamsHash != op.receipt().ParamsHash || rec.NodeID != op.NodeID {
			return nil
		}
		slots, err = lockedBag(tx, op.Req.PlayerId, op.Req.BagType)
		return err
	})
	if err == nil && slots != nil {
		invalidateBagCache(ctx, op.Req.PlayerId, op.Req.BagType)
	}
	return slots, err
}
