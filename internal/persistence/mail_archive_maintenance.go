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

// MailMaintenance 报告本轮处理量和剩余积压，容量指标为 -1 表示缺少采样。
type MailMaintenance struct {
	Cleaned, Backlog, Archived int64
	Oldest                     *time.Time
	DataBytes, IndexBytes      int64
	DailyBytes, DiskDays       float64
	Warning                    bool
}

// String 统一定时日志字段，时间使用游戏时钟，容量按真实时间估计。
func (r MailMaintenance) String() string {
	oldest := "-"
	if r.Oldest != nil {
		oldest = r.Oldest.Format(time.RFC3339)
	}
	return fmt.Sprintf("cleaned=%d backlog=%d oldest=%s archived=%d data_bytes=%d index_bytes=%d daily_bytes=%.0f disk_days=%.2f warning=%t", r.Cleaned, r.Backlog, oldest, r.Archived, r.DataBytes, r.IndexBytes, r.DailyBytes, r.DiskDays, r.Warning)
}

// expiredMail 查询与写回使用相同条件，避免覆盖并发删除或续期。
func expiredMail(tx *gorm.DB, now time.Time) *gorm.DB {
	return tx.Model(&model.PlayerMail{}).Where("deleted_at IS NULL AND expire_at <= ?", now)
}

// cleanupExpiredMail 每批独立提交，短批即退出，避免长事务占用连接。
func cleanupExpiredMail(ctx context.Context, cfg MailConfig, now time.Time) (int64, error) {
	tx := DBFromContext(ctx).WithContext(ctx)
	var total int64
	for range cfg.CleanupRounds {
		var ids []int64
		if err := expiredMail(tx, now).Order("expire_at, id").Limit(cfg.CleanupBatch).Pluck("id", &ids).Error; err != nil {
			return total, err
		}
		if len(ids) == 0 {
			break
		}
		result := expiredMail(tx, now).Where("id IN ?", ids).Update("deleted_at", now)
		if result.Error != nil {
			return total, result.Error
		}
		total += result.RowsAffected
		if len(ids) < cfg.CleanupBatch {
			break
		}
	}
	return total, nil
}

// MaintainMail 执行有界清理和可选复制，监测故障不影响已提交的清理。
func MaintainMail(ctx context.Context) (MailMaintenance, error) {
	return maintainMail(ctx, MailSettings())
}

// maintainMail 同一轮固定配置和过期截止时间，避免时间偏移造成统计口径变化。
func maintainMail(ctx context.Context, cfg MailConfig) (MailMaintenance, error) {
	r := MailMaintenance{DataBytes: -1, IndexBytes: -1, DailyBytes: -1, DiskDays: -1, Backlog: -1}
	now := gtime.Now()
	var err error
	r.Cleaned, err = cleanupExpiredMail(ctx, cfg, now)
	if err != nil {
		return r, err
	}
	if cfg.ArchiveEnabled {
		r.Archived, err = archiveMailBatch(ctx, cfg.ArchiveBatch, nil)
	}
	tx := DBFromContext(ctx).WithContext(ctx)
	q := expiredMail(tx, now)
	if e := q.Count(&r.Backlog).Error; e != nil {
		return r, errors.Join(err, e)
	}
	if r.Backlog > 0 {
		r.Warning = true
		var oldest model.PlayerMail
		if e := expiredMail(tx, now).Select("expire_at").Order("expire_at, id").Limit(1).Find(&oldest).Error; e != nil {
			err = errors.Join(err, e)
		}
		r.Oldest = oldest.ExpireAt
	}
	// 数据库可能部署在另一台主机，绝不使用游戏服磁盘余量代替数据库磁盘余量。
	if tx.Dialector.Name() == "mysql" {
		var sample model.MailStorageSample
		e := tx.Raw(`SELECT SUM(data_length) AS data_bytes, SUM(index_length) AS index_bytes
 FROM information_schema.tables WHERE table_schema=DATABASE() AND table_name IN ?`,
			[]string{"mails", "player_mails", "mail_attachments", "mail_claim_logs", "mail_delivery_jobs", "mail_delivery_targets", "mail_resume_receipts", "mail_archives", "mail_archive_cursors", "mail_storage_samples", "kill_deliveries"}).Scan(&sample).Error
		if e == nil {
			sample.CreatedAt = time.Now().UTC()
			e = r.recordStorage(tx, cfg, sample)
		}
		err = errors.Join(err, e)
	}
	return r, err
}

// recordStorage 用最近两个不同日期的首份样本折算日增量，缺样或未增长时不预测耗尽日期。
func (r *MailMaintenance) recordStorage(tx *gorm.DB, cfg MailConfig, s model.MailStorageSample) error {
	r.DataBytes, r.IndexBytes = s.DataBytes, s.IndexBytes
	s.Day = s.CreatedAt.UTC().Format(time.DateOnly)
	if err := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&s).Error; err != nil {
		return err
	}
	var history []model.MailStorageSample
	if err := tx.Where("day <= ?", s.Day).Order("day DESC").Limit(2).Find(&history).Error; err != nil {
		return err
	}
	if len(history) < 2 {
		return nil
	}
	a, b := history[0], history[1]
	if hours := a.CreatedAt.Sub(b.CreatedAt).Hours(); hours > 0 {
		r.DailyBytes = float64(a.DataBytes+a.IndexBytes-b.DataBytes-b.IndexBytes) * 24 / hours
		if cfg.DiskFreeMB > 0 && r.DailyBytes > 0 {
			r.DiskDays = float64(cfg.DiskFreeMB) * 1024 * 1024 / r.DailyBytes
			if cfg.DiskWarnDays > 0 && r.DiskDays <= float64(cfg.DiskWarnDays) {
				r.Warning = true
			}
		}
	}
	return nil
}
