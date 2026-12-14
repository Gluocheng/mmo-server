package model

import "time"

// MailArchive 按收件编号保存完整快照，摘要用于检测副本损坏。
type MailArchive struct {
	PlayerMailID int64     `gorm:"primaryKey;autoIncrement:false;comment:原收件记录编号"`
	Payload      string    `gorm:"type:longtext;not null;comment:邮件完整快照"`
	Digest       string    `gorm:"size:64;not null;comment:快照校验摘要"`
	CreatedAt    time.Time `gorm:"comment:归档时间"`
}

// TableComment 返回邮件归档副本表的中文说明。
func (MailArchive) TableComment() string { return "邮件归档副本" }

// MailArchiveCursor 在同一事务内推进扫描进度和已复制行数。
type MailArchiveCursor struct {
	ID        int64     `gorm:"primaryKey;autoIncrement:false;comment:归档任务编号"`
	LastID    int64     `gorm:"comment:上次扫描到的收件记录编号"`
	UpperID   int64     `gorm:"comment:本轮扫描的收件编号上限"`
	Copied    int64     `gorm:"comment:已复制记录数"`
	UpdatedAt time.Time `gorm:"comment:进度更新时间"`
}

// TableComment 返回邮件归档扫描进度表的中文说明。
func (MailArchiveCursor) TableComment() string { return "邮件归档扫描进度" }

// MailStorageSample 每个 UTC 自然日只记录第一次采样，供跨节点计算增速。
type MailStorageSample struct {
	Day        string    `gorm:"size:10;primaryKey;comment:采样日期（UTC）"`
	DataBytes  int64     `gorm:"comment:数据占用字节数"`
	IndexBytes int64     `gorm:"comment:索引占用字节数"`
	CreatedAt  time.Time `gorm:"comment:采样时间"`
}

// TableComment 返回邮箱存储容量每日采样表的中文说明。
func (MailStorageSample) TableComment() string { return "邮箱存储容量每日采样" }
