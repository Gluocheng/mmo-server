package model

import "time"

// MailArchive 按收件编号保存完整快照，摘要用于检测副本损坏。
type MailArchive struct {
	PlayerMailID int64  `gorm:"primaryKey;autoIncrement:false"`
	Payload      string `gorm:"type:longtext;not null"`
	Digest       string `gorm:"size:64;not null"`
	CreatedAt    time.Time
}

// MailArchiveCursor 在同一事务内推进扫描进度和已复制行数。
type MailArchiveCursor struct {
	ID                      int64 `gorm:"primaryKey;autoIncrement:false"`
	LastID, UpperID, Copied int64
	UpdatedAt               time.Time
}

// MailStorageSample 每个 UTC 自然日只记录第一次采样，供跨节点计算增速。
type MailStorageSample struct {
	Day                   string `gorm:"size:10;primaryKey"`
	DataBytes, IndexBytes int64
	CreatedAt             time.Time
}
