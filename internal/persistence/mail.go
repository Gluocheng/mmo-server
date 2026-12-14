package persistence

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	cprofile "github.com/cherry-game/cherry/profile"
	"github.com/example/mmo-server/internal/code"
	"github.com/example/mmo-server/internal/gtime"
	"github.com/example/mmo-server/internal/persistence/model"
	"github.com/example/mmo-server/internal/protocol"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// MailConfig 集中定义各入口共用的邮件生命周期与单批上限。
type MailConfig struct {
	DefaultDays, RewardDays, MaxItems, PageSize, TakeBatch, DeleteBatch, DeliveryBatch, CleanupMinutes, CleanupBatch int
	CleanupRounds, ArchiveBatch, DiskWarnDays                                                                        int
	ArchiveEnabled                                                                                                   bool
	DiskFreeMB                                                                                                       int64
}

// MailSettings 读取节点配置，越界值回退到默认值，避免无界查询。
func MailSettings() MailConfig {
	value := func(key string, fallback, limit int) int {
		if cprofile.Name() == "" {
			return fallback
		}
		n := cprofile.GetConfig("mail").GetInt(key, fallback)
		if n < 1 || n > limit {
			return fallback
		}
		return n
	}
	cfg := MailConfig{
		CleanupRounds: value("cleanup_rounds", 8, 100), ArchiveBatch: value("archive_batch", 200, 500),
		DefaultDays: value("default_days", 30, 3650), RewardDays: value("reward_days", 7, 3650),
		MaxItems: value("max_items", 10, 100), PageSize: value("page_size", 20, 100),
		TakeBatch: value("take_batch", 50, 100), DeleteBatch: value("delete_batch", 100, 500),
		DeliveryBatch: value("delivery_batch", 500, 2000), CleanupMinutes: value("cleanup_minutes", 10, 1440), CleanupBatch: value("cleanup_batch", 500, 2000),
	}
	if cprofile.Name() != "" {
		c := cprofile.GetConfig("mail")
		cfg.ArchiveEnabled = c.GetBool("archive_enabled", false)
		cfg.DiskFreeMB = c.GetInt64("disk_free_mb", 0)
		cfg.DiskWarnDays = value("disk_warn_days", 0, 3650)
	}
	return cfg
}

var (
	ErrMailMissing  = errors.New("邮件不存在")
	ErrMailExpired  = errors.New("邮件已过期")
	ErrMailClaimed  = errors.New("邮件已领取")
	ErrMailPending  = errors.New("附件待领取")
	ErrMailInvalid  = errors.New("邮件参数无效")
	ErrMailConflict = errors.New("发信业务号冲突")
)

// MailErrorCode 统一映射玩家接口和跨 Actor 业务错误。
func MailErrorCode(err error) int32 {
	switch {
	case err == nil:
		return code.OK
	case errors.Is(err, ErrMailMissing), errors.Is(err, gorm.ErrRecordNotFound):
		return code.MailMissing
	case errors.Is(err, ErrMailExpired):
		return code.MailExpired
	case errors.Is(err, ErrMailClaimed):
		return code.MailClaimed
	case errors.Is(err, ErrMailPending):
		return code.MailPending
	case errors.Is(err, ErrMailConflict):
		return code.MailConflict
	case errors.Is(err, ErrBagFull):
		return code.BagFull
	case errors.Is(err, ErrMailInvalid), errors.Is(err, ErrBagInvalid):
		return code.MailInvalid
	default:
		return code.MailFailed
	}
}

// DeliverMail 在发信事务中固化收件状态。后续邮件查询以角色维度的过期时间为准。
func DeliverMail(ctx context.Context, playerID, mailID int64, legacyID *int64) (model.PlayerMail, error) {
	var row model.PlayerMail
	if playerID <= 0 || mailID <= 0 {
		return row, ErrMailInvalid
	}
	tx := DBFromContext(ctx).WithContext(ctx)
	var m model.Mail
	if err := tx.First(&m, mailID).Error; err != nil {
		return row, err
	}
	var n int64
	if err := tx.Model(&model.MailAttachment{}).Where("mail_id = ?", mailID).Count(&n).Error; err != nil {
		return row, err
	}
	row = model.PlayerMail{MailID: mailID, PlayerID: playerID, DeliveredAt: gtime.Now().Truncate(time.Millisecond), ExpireAt: m.ExpireAt, HasAttachments: n > 0, LegacyClaimID: legacyID}
	if err := tx.Create(&row).Error; err != nil {
		return model.PlayerMail{}, err
	}
	return row, nil
}

// activeInbox 统一过滤已删除、已过期的邮件。即使清理任务延迟也不会显示过期记录。
func activeInbox(ctx context.Context, playerID int64) *gorm.DB {
	return DBFromContext(ctx).WithContext(ctx).Model(&model.PlayerMail{}).Where("player_id = ? AND deleted_at IS NULL AND (player_mails.expire_at IS NULL OR player_mails.expire_at > ?)", playerID, gtime.Now())
}

// InboxSummary 在一条查询中计算两个角标，已读但未领取的附件仍计入待领。
func InboxSummary(ctx context.Context, playerID int64) (*protocol.MailSummary, error) {
	var row struct{ Unread, Pending int64 }
	err := activeInbox(ctx, playerID).Select("COUNT(CASE WHEN read_at IS NULL THEN 1 END) AS unread, COUNT(CASE WHEN has_attachments = ? AND claimed_at IS NULL THEN 1 END) AS pending", true).Scan(&row).Error
	return &protocol.MailSummary{Unread: row.Unread, Pending: row.Pending}, err
}

// lockedMail 在事务中先锁定归属正确的记录，避免领取与删除竞争。
func lockedMail(ctx context.Context, playerID, id int64) (model.PlayerMail, error) {
	var row model.PlayerMail
	if playerID <= 0 || id <= 0 {
		return row, ErrMailInvalid
	}
	err := DBFromContext(ctx).WithContext(ctx).Clauses(clause.Locking{Strength: "UPDATE"}).Where("id = ? AND player_id = ? AND deleted_at IS NULL", id, playerID).Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return row, ErrMailMissing
	}
	if err != nil {
		return row, err
	}
	if row.ExpireAt != nil && !row.ExpireAt.After(gtime.Now()) {
		return row, ErrMailExpired
	}
	return row, nil
}

// ClaimMail 锁定收件记录，将入包、领取流水及邮件状态作为一个原子操作提交。
func ClaimMail(ctx context.Context, playerID, id int64, apply func(context.Context, []model.MailAttachment) error) error {
	return (*MailClaimBatch)(nil).Claim(ctx, playerID, id, apply)
}

// MailClaimBatch 在一次背包 Actor 调用中复用只读附件，绝不缓存角色的可领取状态。
type MailClaimBatch struct {
	items               map[int64][]model.MailAttachment
	Lock, Flush, Commit time.Duration
}

// PrepareMailClaims 按角色批量读取不可变附件，锁行后仍用真实 mail_id 查找，缺失时回源。
func PrepareMailClaims(ctx context.Context, playerID int64, ids []int64) (*MailClaimBatch, error) {
	var rows []model.MailAttachment
	err := DBFromContext(ctx).WithContext(ctx).Table("mail_attachments a").
		Select("a.*").Joins("JOIN player_mails pm ON pm.mail_id = a.mail_id").
		Where("pm.player_id = ? AND pm.id IN ?", playerID, ids).Order("a.id").Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	b := &MailClaimBatch{items: make(map[int64][]model.MailAttachment, len(ids))}
	for _, r := range rows {
		b.items[r.MailID] = append(b.items[r.MailID], r)
	}
	return b, nil
}

// Claim 每封都单独开启事务。单封入口传空批次，复用完全相同的校验和写入。
func (b *MailClaimBatch) Claim(ctx context.Context, playerID, id int64, apply func(context.Context, []model.MailAttachment) error) error {
	return WithinTx(ctx, func(txCtx context.Context) error {
		start := time.Now()
		row, err := lockedMail(txCtx, playerID, id)
		if b != nil {
			b.Lock += time.Since(start)
		}
		if err != nil {
			return err
		}
		if row.ClaimedAt != nil {
			return ErrMailClaimed
		}
		if !row.HasAttachments || apply == nil {
			return ErrMailInvalid
		}
		tx := DBFromContext(txCtx).WithContext(txCtx)
		var items []model.MailAttachment
		if b != nil {
			items = b.items[row.MailID]
		}
		if len(items) == 0 {
			if err := tx.Where("mail_id = ?", row.MailID).Order("id").Find(&items).Error; err != nil {
				return err
			}
		}
		if len(items) == 0 {
			return ErrMailInvalid
		}
		for _, item := range items {
			if item.Count <= 0 || item.ItemID <= 0 {
				return ErrMailInvalid
			}
		}
		data, err := json.Marshal(items)
		if err != nil {
			return err
		}
		// 在缓存失效回调之前记录提交完成时间，避免把 Redis 往返算入提交。
		var commitStart time.Time
		if b != nil {
			AfterCommit(txCtx, func(context.Context) { b.Commit += time.Since(commitStart) })
		}
		if err := apply(txCtx, items); err != nil {
			return err
		}
		now := gtime.Now()
		if row.ExpireAt != nil && !row.ExpireAt.After(now) {
			return ErrMailExpired
		}
		changes := map[string]any{"claimed_at": now}
		if row.ReadAt == nil {
			changes["read_at"] = now
		}
		if row.ExpireAt == nil {
			changes["expire_at"] = now.AddDate(0, 0, MailSettings().RewardDays)
		}
		if err := tx.Model(&row).Updates(changes).Error; err != nil {
			return err
		}
		err = tx.Create(&model.MailClaimLog{PlayerID: playerID, MailID: row.MailID, PlayerMailID: id, Items: string(data), CreatedAt: now}).Error
		commitStart = time.Now()
		return err
	})
}

// DeleteMails 单封禁止删除未领附件，批量仅选择已读且可删除的记录。
func DeleteMails(ctx context.Context, playerID, id int64) (int64, error) {
	var n int64
	err := WithinTx(ctx, func(txCtx context.Context) error {
		var ids []int64
		if id != 0 {
			row, err := lockedMail(txCtx, playerID, id)
			if err != nil {
				return err
			}
			if row.HasAttachments && row.ClaimedAt == nil {
				return ErrMailPending
			}
			ids = []int64{id}
		} else {
			q := activeInbox(txCtx, playerID).Where("read_at IS NOT NULL AND (has_attachments = ? OR claimed_at IS NOT NULL)", false)
			if err := q.Order("id").Limit(MailSettings().DeleteBatch).Pluck("id", &ids).Error; err != nil {
				return err
			}
		}
		if len(ids) == 0 {
			return nil
		}
		result := activeInbox(txCtx, playerID).Where("id IN ?", ids).Update("deleted_at", gtime.Now())
		n = result.RowsAffected
		return result.Error
	})
	return n, err
}

// CleanupMail 在固定截止时间内分批软删除，保留投递、领取和迁移凭证。
func CleanupMail(ctx context.Context) error {
	_, err := cleanupExpiredMail(ctx, MailSettings(), gtime.Now())
	return err
}
