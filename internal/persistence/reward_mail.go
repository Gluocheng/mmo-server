package persistence

import (
	"context"
	"fmt"
	"strconv"

	"github.com/example/mmo-server/internal/gtime"
	"github.com/example/mmo-server/internal/persistence/model"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// 旧自增号保留低段。新奖励使用高段，常规收件编号加偏移后仍在 JS 安全整数范围内。
const rewardIDBase int64 = 1 << 52

// createRewardMail 在调用方事务内创建永久单附件奖励；只有历史数据携带旧编号。
func createRewardMail(ctx context.Context, r model.RewardClaim, key string) (model.PlayerMail, error) {
	tx := DBFromContext(ctx).WithContext(ctx)
	var pm model.PlayerMail
	var legacy *int64
	m := model.Mail{
		MailType: "reward", Sender: "系统", Title: "击杀奖励",
		Content: "请在背包有足够空间时领取奖励。",
		Source:  "kill", BusinessID: key, MonsterID: r.MonsterID,
		Reason: r.Reason, CreatedAt: r.CreatedAt,
	}
	if r.ID != 0 {
		legacy = &r.ID
		m.Source = "legacy_reward"
	}
	if err := tx.Create(&m).Error; err != nil {
		return pm, err
	}
	if err := tx.Create(&model.MailAttachment{MailID: m.ID, ItemID: r.ItemID, Count: r.Count}).Error; err != nil {
		return pm, err
	}
	pm, err := DeliverMail(ctx, r.PlayerID, m.ID, legacy)
	if err == nil && (pm.ID < 1 || pm.ID >= rewardIDBase) {
		return pm, fmt.Errorf("reward mail id out of range: %d", pm.ID)
	}
	return pm, err
}

// rewardRows 只投影本模块的奖励邮件，普通系统邮件不能通过旧接口领取。
func rewardRows(ctx context.Context) *gorm.DB {
	return DBFromContext(ctx).WithContext(ctx).Table("player_mails AS pm").
		Joins("JOIN mails AS m ON m.id = pm.mail_id").
		Joins("JOIN mail_attachments AS a ON a.mail_id = pm.mail_id").
		Where("m.mail_type = ? AND m.source IN ?", "reward", []string{"kill", "legacy_reward"})
}

// pendingRewards 以收件状态为准，避免新旧入口重复领取。
func pendingRewards(ctx context.Context, playerID int64) *gorm.DB {
	return rewardRows(ctx).Where("pm.player_id = ? AND pm.has_attachments = ? AND pm.claimed_at IS NULL AND pm.deleted_at IS NULL AND (pm.expire_at IS NULL OR pm.expire_at > ?)", playerID, true, gtime.Now())
}

// ListRewardClaims 返回旧客户端可领取的单附件奖励，历史编号保持不变。
func ListRewardClaims(ctx context.Context, playerID int64) ([]model.RewardClaim, error) {
	if err := ensureDB(); err != nil {
		return nil, err
	}
	var rows []model.RewardClaim
	err := pendingRewards(ctx, playerID).Select("COALESCE(pm.legacy_claim_id, pm.id + ?) AS id, pm.player_id, a.item_id, a.count, m.reason, m.monster_id, m.created_at", rewardIDBase).Order("id ASC").Scan(&rows).Error
	return rows, err
}

// RewardMailID 将旧客户端编号还原为角色收件编号，实际领取还会在背包事务中重新校验。
func RewardMailID(ctx context.Context, playerID, claimID int64) (int64, error) {
	if err := ensureDB(); err != nil {
		return 0, err
	}
	q := pendingRewards(ctx, playerID)
	if claimID >= rewardIDBase {
		q = q.Where("pm.legacy_claim_id IS NULL AND pm.id = ?", claimID-rewardIDBase)
	} else {
		q = q.Where("pm.legacy_claim_id = ?", claimID)
	}
	var id int64
	if err := q.Select("pm.id").Scan(&id).Error; err != nil {
		return 0, err
	}
	if id == 0 {
		return 0, ErrRewardClaimMissing
	}
	return id, nil
}

// MigrateRewardMails 按旧主键分批锁定并迁移，保留原表。已领取或软删除的收件记录也参与核对，绝不重新投递。
func MigrateRewardMails(ctx context.Context) error {
	const batch = 200
	var last int64
	for {
		var rows []model.RewardClaim
		err := WithinTx(ctx, func(txCtx context.Context) error {
			tx := DBFromContext(txCtx).WithContext(txCtx)
			q := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Order("id").Limit(batch)
			if last != 0 {
				q = q.Where("id > ?", last)
			}
			if err := q.Find(&rows).Error; err != nil || len(rows) == 0 {
				return err
			}
			ids := make([]int64, len(rows))
			for i, r := range rows {
				if r.ID < 1 || r.ID >= rewardIDBase || r.PlayerID < 1 || r.ItemID < 1 || r.Count < 1 {
					return fmt.Errorf("invalid legacy reward %d", r.ID)
				}
				ids[i] = r.ID
			}
			var existing []int64
			if err := tx.Model(&model.PlayerMail{}).Where("legacy_claim_id IN ?", ids).Pluck("legacy_claim_id", &existing).Error; err != nil {
				return err
			}
			seen := make(map[int64]bool, len(existing))
			for _, id := range existing {
				seen[id] = true
			}
			for _, r := range rows {
				if !seen[r.ID] {
					if _, err := createRewardMail(txCtx, r, strconv.FormatInt(r.ID, 10)); err != nil {
						return fmt.Errorf("migrate reward %d: %w", r.ID, err)
					}
				}
			}
			// 逐项比较，既检查附件数量和归属，也防止缺失一条与多出一条相互抵消。
			var got []model.RewardClaim
			if err := rewardRows(txCtx).Where("pm.legacy_claim_id IN ? AND pm.has_attachments = ? AND m.source = ?", ids, true, "legacy_reward").
				Select("pm.legacy_claim_id AS id, pm.player_id, a.item_id, a.count, m.reason, m.monster_id").
				Order("pm.legacy_claim_id").Scan(&got).Error; err != nil {
				return err
			}
			if len(got) != len(rows) {
				return fmt.Errorf("reward migration after %d: got %d attachments, want %d", last, len(got), len(rows))
			}
			for i, r := range rows {
				item := got[i]
				if item.ID != r.ID || item.PlayerID != r.PlayerID || item.ItemID != r.ItemID ||
					item.Count != r.Count || item.Reason != r.Reason || item.MonsterID != r.MonsterID {
					return fmt.Errorf("reward migration mismatch: %d", r.ID)
				}
			}
			return nil
		})
		if err != nil || len(rows) < batch {
			return err
		}
		last = rows[len(rows)-1].ID
	}
}
