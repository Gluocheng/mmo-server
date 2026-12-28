package persistence

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/example/mmo-server/internal/gtime"
	"github.com/example/mmo-server/internal/persistence/model"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// RunGMMailBatch 从持久化队列取一批。返回 false 表示暂时没有可执行任务。
func RunGMMailBatch(ctx context.Context, notify func(GMMailNotification)) (bool, error) {
	var job model.MailDeliveryJob
	var targets []model.MailDeliveryTarget
	var m model.Mail
	err := WithinTx(ctx, func(tc context.Context) error {
		tx := DBFromContext(tc)
		// 跨节点按任务行串行推进；失败任务延迟重试，避免阻塞新任务。
		err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("status IN ? OR (status = ? AND updated_at <= ?) OR (status IN ? AND EXISTS (SELECT 1 FROM mails WHERE mails.id = mail_delivery_jobs.mail_id AND expire_at <= ?))",
				[]string{"pending", "running"}, "retrying", time.Now().Add(-5*time.Second), []string{"paused", "retrying"}, gtime.Now()).
			Order("updated_at, id").Take(&job).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		// 暂停和退避中的任务只允许到期收尾，不消费剩余名单。
		if err := tx.Select("id", "expire_at").First(&m, job.MailID).Error; err != nil {
			return err
		}
		if mailJobExpired(m) {
			return tx.Model(&job).Update("status", "expired").Error
		}
		if job.Status == "paused" || (job.Status == "retrying" && time.Since(job.UpdatedAt) < 5*time.Second) {
			job.ID = 0
			return nil
		}
		limit := min(500, max(1, MailSettings().DeliveryBatch))
		remaining := job.Total - job.Success
		// 首次投递或从失败中恢复时核对整个名单。正常推进只消费锁内批次，
		// 避免每次都从头扫描几万条剩余目标。末批另行验证边界。
		if remaining > int64(limit) && job.Status != "running" {
			var count int64
			if err := tx.Model(&model.MailDeliveryTarget{}).Where("job_id = ?", job.ID).Count(&count).Error; err != nil {
				return err
			}
			if count != remaining {
				return fmt.Errorf("%w: 名单剩余 %d 与任务进度 %d 不符", ErrMailInvalid, count, remaining)
			}
		}
		fetch := limit
		// 末批多读一条，防止剩余数恰好等于批大小时带着多余名单完成任务。
		if remaining <= int64(limit) {
			fetch = int(max(remaining, 0)) + 1
		}
		if err := tx.Where("job_id = ?", job.ID).Order("player_id").Limit(fetch).Find(&targets).Error; err != nil {
			return err
		}
		if len(targets) == 0 || int64(len(targets)) != min(int64(limit), remaining) {
			// 探测行不计入失败批次。
			targets = targets[:min(int64(len(targets)), max(remaining, 0))]
			return fmt.Errorf("%w: 全服邮件任务待投递人数与进度不符", ErrMailInvalid)
		}
		// 同批共用一份邮件和附件状态，一次插入全部收件记录，按回填的主键通知。
		var attachments int64
		if err := tx.Model(&model.MailAttachment{}).Where("mail_id = ?", job.MailID).Count(&attachments).Error; err != nil {
			return err
		}
		now := gtime.Now().Truncate(time.Millisecond)
		rows := make([]model.PlayerMail, len(targets))
		for i, target := range targets {
			if target.PlayerID <= 0 {
				return ErrMailInvalid
			}
			rows[i] = model.PlayerMail{
				MailID: m.ID, PlayerID: target.PlayerID, DeliveredAt: now,
				ExpireAt: m.ExpireAt, HasAttachments: attachments > 0,
			}
		}
		if err := tx.Create(&rows).Error; err != nil {
			return err
		}
		if notify != nil {
			for i, target := range targets {
				AfterCommit(tc, func(context.Context) { notify(GMMailNotification{target.UID, target.PlayerID, rows[i].ID}) })
			}
		}
		// 收件、消费快照和进度一起提交，崩溃回滚时整批仍在队列中。
		last := targets[len(targets)-1].PlayerID
		removed := tx.Where("job_id = ? AND player_id <= ?", job.ID, last).Delete(&model.MailDeliveryTarget{})
		if removed.Error != nil {
			return removed.Error
		}
		if removed.RowsAffected != int64(len(targets)) {
			return fmt.Errorf("%w: 本批目标数量变化", ErrMailInvalid)
		}
		success := job.Success + int64(len(targets))
		status := "running"
		if success == job.Total {
			status = "completed"
		}
		// 不让 GORM 回填覆盖锁内原始快照，回滚后仍需用旧状态和成功数做条件更新。
		if err := tx.Model(&model.MailDeliveryJob{}).Where("id = ?", job.ID).Updates(map[string]any{
			"success": success, "failed": 0, "status": status, "last_error": "", "consecutive_failures": 0,
		}).Error; err != nil {
			return err
		}
		// 写入期间跨过截止时间，整批回滚，提交后通知也会被丢弃。
		if mailJobExpired(m) {
			return ErrMailExpired
		}
		return nil
	})
	if err == nil {
		return job.ID != 0, nil
	}
	if job.ID == 0 || ctx.Err() != nil {
		return false, err
	}
	// 回滚后按原状态和进度条件更新，避免覆盖其他节点的新进度或恢复操作。
	q := DBFromContext(ctx).WithContext(ctx).Model(&model.MailDeliveryJob{}).
		Where("id = ? AND status = ? AND success = ? AND retries = ?", job.ID, job.Status, job.Success, job.Retries)
	if errors.Is(err, ErrMailExpired) || mailJobExpired(m) {
		result := q.Update("status", "expired")
		return result.RowsAffected == 1, result.Error
	}
	failures := job.ConsecutiveFailures + 1
	status := "retrying"
	if failures >= 5 || errors.Is(err, ErrMailInvalid) || errors.Is(err, gorm.ErrRecordNotFound) || errors.Is(err, gorm.ErrDuplicatedKey) || isDuplicateEntry(err) {
		status = "paused"
	}
	// 历史任务可能含驱动原文。新失败从写入时起只保存固定分类。
	detail := "投递暂时失败"
	if status == "paused" {
		detail = "投递暂停，请核查目标与任务记录"
	}
	changes := map[string]any{"failed": len(targets), "status": status, "retries": job.Retries + 1,
		"consecutive_failures": failures, "last_error": detail}
	if status == "paused" {
		// 只有成功把任务切到暂停的节点才会增加版本。
		changes["pause_version"] = gorm.Expr("pause_version + 1")
	}
	result := q.Updates(changes)
	// 由后台投递循环统一告警，只有实际转入暂停的节点报告任务编号。
	if status == "paused" && result.RowsAffected == 1 {
		err = fmt.Errorf("全服邮件任务已暂停 jobId=%d 连续失败=%d: %w", job.ID, failures, err)
	}
	return false, errors.Join(err, result.Error)
}

// mailJobExpired 使用游戏时间判断公共信的原始截止时间，永久信没有截止时间。
func mailJobExpired(m model.Mail) bool {
	return m.ExpireAt != nil && !gtime.Now().Before(*m.ExpireAt)
}
