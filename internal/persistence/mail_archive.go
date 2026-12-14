package persistence

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/example/mmo-server/internal/persistence/model"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// ArchivedMail 包含重建收件状态所需的共享内容、附件和永久领取凭证副本。
type ArchivedMail struct {
	Inbox model.PlayerMail
	Mail  model.Mail
	Items []model.MailAttachment
	Claim *model.MailClaimLog
}

// ArchiveConfirmedMailBatch 仅在开启复制后供离线核对使用。调用方必须逐封确认背包已无待确认事务。
// confirmed 在事务内执行，应只查询预先核对的名单，不得访问数据库。返回复制行数。
func ArchiveConfirmedMailBatch(ctx context.Context, confirmed func(playerID, playerMailID int64) bool) (int64, error) {
	cfg := MailSettings()
	if !cfg.ArchiveEnabled {
		return 0, nil
	}
	return archiveMailBatch(ctx, cfg.ArchiveBatch, confirmed)
}

// archiveMailBatch 串行锁定检查点，扫描有界主键窗口。到尾部后回绕，补捞晚删除或任务刚完成的旧编号。
func archiveMailBatch(ctx context.Context, limit int, confirmed func(int64, int64) bool) (int64, error) {
	if limit < 1 || limit > 500 {
		return 0, ErrMailInvalid
	}
	var copied int64
	err := DBFromContext(ctx).WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		cursor := model.MailArchiveCursor{ID: 1}
		if err := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&cursor).Error; err != nil {
			return err
		}
		lock := clause.Locking{Strength: "UPDATE"}
		if err := tx.Clauses(lock).First(&cursor, 1).Error; err != nil {
			return err
		}
		// 固定本轮上界。即使新投递速度高于扫描速度，也能回到较晚删除的低编号。
		if cursor.UpperID == 0 {
			if err := tx.Model(&model.PlayerMail{}).Select("COALESCE(MAX(id), 0)").Scan(&cursor.UpperID).Error; err != nil {
				return err
			}
		}
		var window []int64
		if err := tx.Model(&model.PlayerMail{}).Where("id > ? AND id <= ?", cursor.LastID, cursor.UpperID).Order("id").Limit(limit).Pluck("id", &window).Error; err != nil {
			return err
		}
		if len(window) > 0 {
			var rows []model.PlayerMail
			// 不锁活跃信件。排除旧奖励映射及已复制行，领取事务未确认时不依赖时间推断安全性。
			q := tx.Clauses(lock).Where("id IN ? AND deleted_at IS NOT NULL AND legacy_claim_id IS NULL", window).
				Where("NOT EXISTS (SELECT 1 FROM mail_archives a WHERE a.player_mail_id = player_mails.id)")
			if confirmed == nil {
				q = q.Where("claimed_at IS NULL")
			}
			if err := q.Order("id").Find(&rows).Error; err != nil {
				return err
			}
			var candidates []model.PlayerMail
			for _, r := range rows {
				if r.ClaimedAt != nil && (confirmed == nil || !confirmed(r.PlayerID, r.ID)) {
					continue
				}
				if r.ClaimedAt == nil && r.ExpireAt == nil {
					continue
				}
				candidates = append(candidates, r)
			}
			var err error
			copied, err = copyDeletedMail(tx, candidates)
			if err != nil {
				return err
			}
		}
		if len(window) == limit && window[len(window)-1] < cursor.UpperID {
			cursor.LastID = window[len(window)-1]
		} else {
			cursor.LastID, cursor.UpperID = 0, 0
		}
		cursor.Copied += copied
		return tx.Save(&cursor).Error
	})
	if err != nil {
		return 0, err
	}
	return copied, nil
}

// loadMailSnapshots 批量读取关联数据，避免全服信按角色重复查库。
func loadMailSnapshots(tx *gorm.DB, rows []model.PlayerMail) ([]ArchivedMail, error) {
	var ids, mailIDs []int64
	for _, r := range rows {
		ids = append(ids, r.ID)
		mailIDs = append(mailIDs, r.MailID)
	}
	var mails []model.Mail
	var items []model.MailAttachment
	var claims []model.MailClaimLog
	if err := tx.Where("id IN ?", mailIDs).Find(&mails).Error; err != nil {
		return nil, err
	}
	if err := tx.Where("mail_id IN ?", mailIDs).Order("id").Find(&items).Error; err != nil {
		return nil, err
	}
	if err := tx.Where("player_mail_id IN ?", ids).Find(&claims).Error; err != nil {
		return nil, err
	}
	content := map[int64]model.Mail{}
	attachments := map[int64][]model.MailAttachment{}
	logs := map[int64]*model.MailClaimLog{}
	for _, m := range mails {
		content[m.ID] = m
	}
	for _, a := range items {
		attachments[a.MailID] = append(attachments[a.MailID], a)
	}
	for i, c := range claims {
		logs[c.PlayerMailID] = &claims[i]
	}
	var result []ArchivedMail
	for _, r := range rows {
		s := ArchivedMail{r, content[r.MailID], attachments[r.MailID], logs[r.ID]}
		if !s.valid() {
			return nil, fmt.Errorf("收件 %d 的归档关联不一致", r.ID)
		}
		result = append(result, s)
	}
	return result, nil
}

// valid 核对角色、共享内容、附件顺序及领取快照，拒绝缺失或串联的凭证。
func (s ArchivedMail) valid() bool {
	r, c := s.Inbox, s.Claim
	if r.PlayerID <= 0 || r.ID <= 0 || r.MailID <= 0 || r.MailID != s.Mail.ID || r.DeletedAt == nil || r.HasAttachments != (len(s.Items) > 0) {
		return false
	}
	for _, a := range s.Items {
		if a.MailID != r.MailID || a.ItemID <= 0 || a.Count <= 0 {
			return false
		}
	}
	if r.ClaimedAt == nil {
		return c == nil
	}
	var items []model.MailAttachment
	return c != nil && r.HasAttachments && c.PlayerID == r.PlayerID && c.PlayerMailID == r.ID && c.MailID == r.MailID && json.Unmarshal([]byte(c.Items), &items) == nil && slices.Equal(items, s.Items)
}

// copyDeletedMail 仅复制完成投递的快照，读回校验通过后才允许提交检查点。
func copyDeletedMail(tx *gorm.DB, rows []model.PlayerMail) (int64, error) {
	if len(rows) == 0 {
		return 0, nil
	}
	snapshots, err := loadMailSnapshots(tx, rows)
	if err != nil {
		return 0, err
	}
	var mailIDs []int64
	for _, r := range rows {
		mailIDs = append(mailIDs, r.MailID)
	}
	// 即使成功数和状态已标为完成，也要按名单联合主键查实无剩余角色。
	// 保留未完成的任务行，避免异常的邮件类型被误判为没有投递任务。
	var jobs []struct {
		MailID int64
		Done   bool
	}
	if err := tx.Model(&model.MailDeliveryJob{}).Select(`mail_id,
		CASE WHEN status = 'completed' AND success = total AND failed = 0
		AND NOT EXISTS (SELECT 1 FROM mail_delivery_targets t WHERE t.job_id = mail_delivery_jobs.id)
		THEN 1 ELSE 0 END AS done`).Where("mail_id IN ?", mailIDs).Scan(&jobs).Error; err != nil {
		return 0, err
	}
	complete := map[int64]bool{}
	for _, j := range jobs {
		complete[j.MailID] = j.Done
	}
	var copies []model.MailArchive
	var ids []int64
	for _, s := range snapshots {
		m, r := s.Mail, s.Inbox
		done, exists := complete[m.ID]
		if (exists || strings.HasSuffix(m.MailType, "_all")) && !done {
			continue
		}
		if m.Source == "legacy_reward" || (r.ClaimedAt == nil && (m.ExpireAt == nil || m.MailType == "reward" || m.Source == "kill")) {
			continue
		}
		data, err := json.Marshal(s)
		if err != nil {
			return 0, err
		}
		copies = append(copies, model.MailArchive{PlayerMailID: r.ID, Payload: string(data), Digest: fmt.Sprintf("%x", sha256.Sum256(data))})
		ids = append(ids, r.ID)
	}
	if len(copies) == 0 {
		return 0, nil
	}
	if err := tx.CreateInBatches(&copies, 100).Error; err != nil {
		return 0, err
	}
	var stored []model.MailArchive
	if err := tx.Where("player_mail_id IN ?", ids).Order("player_mail_id").Find(&stored).Error; err != nil {
		return 0, err
	}
	if len(stored) != len(copies) {
		return 0, fmt.Errorf("归档行数不符，预期 %d 实际 %d", len(copies), len(stored))
	}
	for i, a := range stored {
		if a.PlayerMailID != ids[i] || a.Payload != copies[i].Payload || a.Digest != copies[i].Digest {
			return 0, fmt.Errorf("归档 %d 写入校验失败", ids[i])
		}
	}
	return int64(len(stored)), nil
}

// RehearseMailRestore 从副本按编号恢复到内存，逐批与在线原件核对。首次传 0，续页传末条收件编号。
// 全程只读，返回空批表示结束。每次检查已提交总数，防止副本缺行被误认为扫描结束。
func RehearseMailRestore(ctx context.Context, after int64, limit int) ([]ArchivedMail, error) {
	if after < 0 || limit < 1 || limit > 500 {
		return nil, ErrMailInvalid
	}
	var restored []ArchivedMail
	err := DBFromContext(ctx).WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var cursor model.MailArchiveCursor
		if err := tx.Where("id = 1").Find(&cursor).Error; err != nil {
			return err
		}
		var count int64
		if err := tx.Model(&model.MailArchive{}).Count(&count).Error; err != nil {
			return err
		}
		if count != cursor.Copied {
			return fmt.Errorf("归档总数不符，检查点 %d 实际 %d", cursor.Copied, count)
		}
		var batch []model.MailArchive
		if err := tx.Where("player_mail_id > ?", after).Order("player_mail_id").Limit(limit).Find(&batch).Error; err != nil {
			return err
		}
		if len(batch) == 0 {
			return nil
		}
		var ids []int64
		for _, a := range batch {
			var s ArchivedMail
			if fmt.Sprintf("%x", sha256.Sum256([]byte(a.Payload))) != a.Digest || json.Unmarshal([]byte(a.Payload), &s) != nil || s.Inbox.ID != a.PlayerMailID || !s.valid() {
				return fmt.Errorf("归档 %d 恢复失败", a.PlayerMailID)
			}
			restored = append(restored, s)
			ids = append(ids, a.PlayerMailID)
		}
		var rows []model.PlayerMail
		if err := tx.Where("id IN ?", ids).Order("id").Find(&rows).Error; err != nil {
			return err
		}
		if len(rows) != len(ids) {
			return fmt.Errorf("在线收件数量不符")
		}
		online, err := loadMailSnapshots(tx, rows)
		if err != nil {
			return err
		}
		for i, s := range online {
			raw, err := json.Marshal(s)
			if err != nil || string(raw) != batch[i].Payload {
				return fmt.Errorf("归档 %d 与在线原件不一致", ids[i])
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return restored, nil
}
