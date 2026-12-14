package model

import "time"

// Mail 是可供多个角色共享的不可变邮件内容。
type Mail struct {
	ID          int64
	MailType    string `gorm:"size:24;not null"`
	Sender      string `gorm:"size:64;not null"`
	Title       string `gorm:"size:255;not null"`
	Content     string `gorm:"type:text;not null"`
	Source      string `gorm:"size:32;uniqueIndex:idx_mail_business;not null"`
	BusinessID  string `gorm:"size:128;uniqueIndex:idx_mail_business;not null"`
	RequestHash string `gorm:"size:64"`
	CreatedAt   time.Time
	ExpireAt    *time.Time
	MonsterID   int32
	Reason      string `gorm:"size:64"`
}

// PlayerMail 独立记录各角色的收取、阅读及领取状态。到期时间支持领取后单独设置。
type PlayerMail struct {
	ID             int64     `gorm:"index:idx_mail_page,priority:4"`
	PlayerID       int64     `gorm:"uniqueIndex:idx_player_mail;index:idx_mail_page,priority:1;not null"`
	MailID         int64     `gorm:"uniqueIndex:idx_player_mail;index;not null"`
	DeliveredAt    time.Time `gorm:"precision:3;index:idx_mail_page,priority:3;not null"`
	ReadAt         *time.Time
	ClaimedAt      *time.Time
	DeletedAt      *time.Time `gorm:"index:idx_mail_page,priority:2"`
	ExpireAt       *time.Time `gorm:"index"`
	HasAttachments bool
	LegacyClaimID  *int64 `gorm:"uniqueIndex"`
}

// MailAttachment 是共享的道具发放清单。
type MailAttachment struct {
	ID     int64
	MailID int64 `gorm:"index;not null"`
	ItemID int32
	Count  int32
}

// MailClaimLog 在入包事务内写入，永久保留领取凭证。
type MailClaimLog struct {
	ID           int64
	PlayerID     int64  `gorm:"index"`
	MailID       int64  `gorm:"index"`
	PlayerMailID int64  `gorm:"uniqueIndex;not null"`
	Items        string `gorm:"type:text"`
	CreatedAt    time.Time
}

// MailDeliveryJob 保存全服投递进度，进程重启后可续发。
type MailDeliveryJob struct {
	PauseVersion           int64 `gorm:"not null;default:0"` // 每次转入暂停递增，恢复后不归零。
	ID                     int64
	MailID                 int64 `gorm:"uniqueIndex"`
	Total, Success, Failed int64
	Status                 string `gorm:"size:24;index"`
	LastError              string `gorm:"size:512"`
	Retries                int
	ConsecutiveFailures    int `gorm:"not null;default:0"` // 成功推进或人工恢复后清零，累计重试数保留。
	CreatedAt, UpdatedAt   time.Time
}

// MailResumeReceipt 保存每个恢复操作的原始结果，回执丢失时无需推断当前任务状态。
type MailResumeReceipt struct {
	RequestID   string `gorm:"primaryKey;size:128"`
	RequestHash string `gorm:"not null;size:64"` // 绑定任务、暂停版本、操作者和原因。
	ResultCode  int32  `gorm:"not null"`
	Response    []byte // 成功时保存提交时的任务快照，后续推进不改变重放结果。
	AuditID     int64  `gorm:"not null;uniqueIndex"`
	CreatedAt   time.Time
}

// MailDeliveryTarget 固化发送时已有的收件人。
type MailDeliveryTarget struct {
	JobID    int64 `gorm:"primaryKey;autoIncrement:false"`
	PlayerID int64 `gorm:"primaryKey;autoIncrement:false"`
	UID      int64
}
