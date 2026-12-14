package persistence

import (
	"context"
	"errors"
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
	err := WithinTx(ctx, func(tc context.Context) error {
		tx := DBFromContext(tc)
		// 跨节点按任务行串行推进；失败任务延迟重试，避免阻塞新任务。
		err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("status IN ? OR (status = ? AND updated_at <= ?)", []string{"pending", "running"}, "retrying", time.Now().Add(-5*time.Second)).
			Order("updated_at, id").Take(&job).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		if err := tx.Where("job_id = ?", job.ID).Order("player_id").Limit(min(500, max(1, MailSettings().DeliveryBatch))).Find(&targets).Error; err != nil {
			return err
		}
		if len(targets) == 0 {
			return errors.New("全服邮件任务缺少待投递角色")
		}
		// 同批共用一份邮件和附件状态，一次插入全部收件记录，按回填的主键通知。
		var m model.Mail
		if err := tx.Select("id", "expire_at").First(&m, job.MailID).Error; err != nil {
			return err
		}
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
		if err := tx.Where("job_id = ? AND player_id <= ?", job.ID, last).Delete(&model.MailDeliveryTarget{}).Error; err != nil {
			return err
		}
		success := job.Success + int64(len(targets))
		status := "running"
		if success == job.Total {
			status = "completed"
		}
		return tx.Model(&job).Updates(map[string]any{"success": success, "failed": 0, "status": status, "last_error": ""}).Error
	})
	if err == nil {
		return job.ID != 0, nil
	}
	if job.ID == 0 || ctx.Err() != nil {
		return false, err
	}
	// 回滚后另存失败信息；条件更新避免覆盖其他节点已提交的新进度。
	detail := []rune(err.Error())
	recordErr := DBFromContext(ctx).WithContext(ctx).Model(&model.MailDeliveryJob{}).
		Where("id = ? AND success = ? AND retries = ?", job.ID, job.Success, job.Retries).
		Updates(map[string]any{"failed": len(targets), "status": "retrying", "retries": job.Retries + 1, "last_error": string(detail[:min(len(detail), 512)])}).Error
	return false, errors.Join(err, recordErr)
}
