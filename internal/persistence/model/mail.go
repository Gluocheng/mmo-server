package model

import "time"

// Mail 是可供多个角色共享的不可变邮件内容。
type Mail struct {
	ID          int64      `gorm:"comment:邮件编号"`
	MailType    string     `gorm:"size:24;not null;comment:邮件类型"`
	Sender      string     `gorm:"size:64;not null;comment:发件人名称"`
	Title       string     `gorm:"size:255;not null;comment:邮件标题"`
	Content     string     `gorm:"type:text;not null;comment:邮件正文"`
	Source      string     `gorm:"size:32;uniqueIndex:idx_mail_business;not null;comment:发放来源"`
	BusinessID  string     `gorm:"size:128;uniqueIndex:idx_mail_business;not null;comment:来源内唯一业务号"`
	RequestHash string     `gorm:"size:64;comment:发放请求参数摘要"`
	CreatedAt   time.Time  `gorm:"comment:邮件创建时间"`
	ExpireAt    *time.Time `gorm:"comment:公共截止时间（空表示永久有效）"`
	MonsterID   int32      `gorm:"comment:关联怪物模板编号"`
	Reason      string     `gorm:"size:64;comment:发放原因"`
}

// TableComment 返回公共邮件内容表的中文说明。
func (Mail) TableComment() string { return "公共邮件内容" }

// PlayerMail 独立记录各角色的收取、阅读及领取状态。到期时间支持领取后单独设置。
type PlayerMail struct {
	ID             int64      `gorm:"index:idx_mail_page,priority:4;comment:收件记录编号"`
	PlayerID       int64      `gorm:"uniqueIndex:idx_player_mail;index:idx_mail_page,priority:1;not null;comment:收件角色编号"`
	MailID         int64      `gorm:"uniqueIndex:idx_player_mail;index;not null;comment:公共邮件编号"`
	DeliveredAt    time.Time  `gorm:"precision:3;index:idx_mail_page,priority:3;not null;comment:投递时间"`
	ReadAt         *time.Time `gorm:"comment:阅读时间（空表示未读）"`
	ClaimedAt      *time.Time `gorm:"comment:附件领取时间"`
	DeletedAt      *time.Time `gorm:"index:idx_mail_page,priority:2;comment:删除时间（空表示未删除）"`
	ExpireAt       *time.Time `gorm:"index;comment:收件到期时间（空表示永久有效）"`
	HasAttachments bool       `gorm:"comment:是否包含附件"`
	LegacyClaimID  *int64     `gorm:"uniqueIndex;comment:迁移前的待领奖励记录编号"`
}

// TableComment 返回角色收件记录表的中文说明。
func (PlayerMail) TableComment() string { return "角色收件记录" }

// MailAttachment 是共享的道具发放清单。
type MailAttachment struct {
	ID     int64 `gorm:"comment:附件编号"`
	MailID int64 `gorm:"index;not null;comment:公共邮件编号"`
	ItemID int32 `gorm:"comment:道具配置编号"`
	Count  int32 `gorm:"comment:附件道具数量"`
}

// TableComment 返回邮件共享附件表的中文说明。
func (MailAttachment) TableComment() string { return "邮件共享附件" }

// MailClaimLog 在入包事务内写入，永久保留领取凭证。
type MailClaimLog struct {
	ID           int64     `gorm:"comment:领取流水编号"`
	PlayerID     int64     `gorm:"index;comment:领取角色编号"`
	MailID       int64     `gorm:"index;comment:公共邮件编号"`
	PlayerMailID int64     `gorm:"uniqueIndex;not null;comment:收件记录编号（防止重复领取）"`
	Items        string    `gorm:"type:text;comment:实际领取的道具清单"`
	CreatedAt    time.Time `gorm:"comment:领取时间"`
}

// TableComment 返回邮件附件领取流水表的中文说明。
func (MailClaimLog) TableComment() string { return "邮件附件领取流水" }

// MailDeliveryJob 保存全服投递进度，进程重启后可续发。
type MailDeliveryJob struct {
	PauseVersion        int64     `gorm:"not null;default:0;comment:暂停版本号（每次暂停递增，恢复后保留）"` // 每次转入暂停递增，恢复后不归零。
	ID                  int64     `gorm:"comment:投递任务编号"`
	MailID              int64     `gorm:"uniqueIndex;comment:公共邮件编号"`
	Total               int64     `gorm:"comment:目标角色总数"`
	Success             int64     `gorm:"comment:已成功投递人数"`
	Failed              int64     `gorm:"comment:最近失败批次的目标数"`
	Status              string    `gorm:"size:24;index;comment:任务状态（待投递、运行、重试、暂停、完成或过期）"`
	LastError           string    `gorm:"size:512;comment:最近一次投递错误"`
	Retries             int       `gorm:"comment:累计重试次数"`
	ConsecutiveFailures int       `gorm:"not null;default:0;comment:连续失败次数"` // 成功推进或人工恢复后清零，累计重试数保留。
	CreatedAt           time.Time `gorm:"comment:任务创建时间"`
	UpdatedAt           time.Time `gorm:"comment:任务更新时间"`
}

// TableComment 返回全服邮件投递任务表的中文说明。
func (MailDeliveryJob) TableComment() string { return "全服邮件投递任务" }

// MailResumeReceipt 保存每个恢复操作的原始结果，回执丢失时无需推断当前任务状态。
type MailResumeReceipt struct {
	RequestID   string    `gorm:"primaryKey;size:128;comment:恢复请求唯一操作号"`
	RequestHash string    `gorm:"not null;size:64;comment:请求参数与操作人摘要"` // 绑定任务、暂停版本、操作者和原因。
	ResultCode  int32     `gorm:"not null;comment:恢复结果码（0表示成功）"`
	Response    []byte    `gorm:"comment:成功时的任务响应快照（Protobuf）"` // 成功时保存提交时的任务快照，后续推进不改变重放结果。
	AuditID     int64     `gorm:"not null;uniqueIndex;comment:关联的GM审计记录编号"`
	CreatedAt   time.Time `gorm:"comment:凭证创建时间"`
}

// TableComment 返回GM邮件任务恢复操作凭证表的中文说明。
func (MailResumeReceipt) TableComment() string { return "GM邮件任务恢复操作凭证" }

// MailDeliveryTarget 固化发送时已有的收件人。
type MailDeliveryTarget struct {
	JobID    int64 `gorm:"primaryKey;autoIncrement:false;comment:投递任务编号"`
	PlayerID int64 `gorm:"primaryKey;autoIncrement:false;comment:目标角色编号"`
	UID      int64 `gorm:"comment:目标账号编号"`
}

// TableComment 返回全服邮件待投递名单表的中文说明。
func (MailDeliveryTarget) TableComment() string { return "全服邮件待投递名单" }
