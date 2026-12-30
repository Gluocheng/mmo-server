package model

import "time"

// GMOpsPreview 保存背包清空或改槽的预览快照；确认时在业务事务内标记为已使用。
type GMOpsPreview struct {
	PreviewID        string     `gorm:"column:preview_id;size:128;primaryKey;comment:预览编号"`
	OperatorID       int64      `gorm:"column:operator_id;not null;index:idx_gm_ops_previews_operator_created,priority:1;comment:操作者账号编号"`
	OperatorUsername string     `gorm:"column:operator_username;size:64;not null;comment:操作者用户名"`
	Op               string     `gorm:"column:op;size:32;not null;comment:操作类型"`
	TargetID         string     `gorm:"column:target_id;type:char(64);not null;default:'';comment:玩家库目标标识"`
	NodeID           string     `gorm:"column:node_id;size:64;not null;comment:处理节点编号"`
	TargetPlayerID   int64      `gorm:"column:target_player_id;not null;default:0;comment:目标角色编号"`
	TargetUID        int64      `gorm:"column:target_uid;not null;default:0;comment:目标账号编号"`
	BagType          int32      `gorm:"column:bag_type;not null;default:0;comment:背包类型编号"`
	ParamsHash       string     `gorm:"column:params_hash;type:char(64);not null;comment:请求参数摘要"`
	SnapshotHash     string     `gorm:"column:snapshot_hash;type:char(64);not null;comment:预览快照摘要"`
	SnapshotJSON     string     `gorm:"column:snapshot_json;type:text;not null;comment:预览快照JSON"`
	Status           string     `gorm:"column:status;size:16;not null;default:'pending';comment:预览状态（pending待确认、used已使用、expired已过期）"`
	ExpiresAt        time.Time  `gorm:"column:expires_at;not null;index:idx_gm_ops_previews_expires_at;comment:过期时间"`
	CreatedAt        time.Time  `gorm:"column:created_at;autoCreateTime;index:idx_gm_ops_previews_operator_created,priority:2;comment:创建时间"`
	UsedAt           *time.Time `gorm:"column:used_at;comment:确认使用时间（空表示未使用）"`
}

// TableComment 返回 GM 运营预览快照表的中文说明。
func (GMOpsPreview) TableComment() string { return "GM运营预览快照" }

func (GMOpsPreview) TableName() string { return "gm_ops_previews" }

// GMOpsReceipt 是 GM 新写操作的幂等回执；与业务变更、成功审计在同一事务提交。
type GMOpsReceipt struct {
	RequestID        string    `gorm:"column:request_id;size:128;primaryKey;comment:请求唯一操作号"`
	OperatorID       int64     `gorm:"column:operator_id;not null;default:0;comment:操作者账号编号"`
	OperatorUsername string    `gorm:"column:operator_username;size:64;not null;comment:操作者用户名"`
	Op               string    `gorm:"column:op;size:32;not null;comment:操作类型"`
	TargetID         string    `gorm:"column:target_id;type:char(64);not null;default:'';comment:玩家库目标标识"`
	NodeID           string    `gorm:"column:node_id;size:64;not null;default:'';comment:处理节点编号"`
	TargetPlayerID   int64     `gorm:"column:target_player_id;not null;default:0;comment:目标角色编号"`
	ParamsHash       string    `gorm:"column:params_hash;type:char(64);not null;comment:请求参数摘要"`
	ResultCode       int32     `gorm:"column:result_code;not null;default:0;comment:业务结果码（0表示成功）"`
	Response         string    `gorm:"column:response;type:longtext;not null;comment:提交时的响应快照JSON"`
	AuditID          int64     `gorm:"column:audit_id;not null;uniqueIndex:idx_gm_ops_receipts_audit_id;comment:关联的GM审计记录编号"`
	CreatedAt        time.Time `gorm:"column:created_at;autoCreateTime;comment:回执创建时间"`
}

// TableComment 返回 GM 运营操作回执表的中文说明。
func (GMOpsReceipt) TableComment() string { return "GM运营操作回执" }

func (GMOpsReceipt) TableName() string { return "gm_ops_receipts" }

// GiftCodeBatch 是礼包码批次，停用后不可再兑换；不提供删除。
type GiftCodeBatch struct {
	ID        int64      `gorm:"column:id;primaryKey;autoIncrement;comment:批次编号"`
	Name      string     `gorm:"column:name;size:64;not null;comment:批次名称"`
	Status    string     `gorm:"column:status;size:16;not null;index:idx_gift_code_batches_status;comment:批次状态（active可用、disabled停用）"`
	StartsAt  *time.Time `gorm:"column:starts_at;comment:开始时间（空表示立即生效）"`
	EndsAt    *time.Time `gorm:"column:ends_at;comment:结束时间（空表示长期有效）"`
	CreatedBy string     `gorm:"column:created_by;size:64;not null;comment:创建人用户名"`
	CreatedAt time.Time  `gorm:"column:created_at;autoCreateTime;comment:创建时间"`
}

// TableComment 返回礼包码批次表的中文说明。
func (GiftCodeBatch) TableComment() string { return "礼包码批次" }

func (GiftCodeBatch) TableName() string { return "gift_code_batches" }

// GiftCode 是批次生成的具体兑换码；费用计数和唯一约束均落库。
type GiftCode struct {
	ID             int64      `gorm:"column:id;primaryKey;autoIncrement;comment:礼包码编号"`
	BatchID        int64      `gorm:"column:batch_id;not null;index:idx_gift_codes_batch_status,priority:1;comment:所属批次编号"`
	Code           string     `gorm:"column:code;size:32;not null;uniqueIndex:idx_gift_codes_code;comment:礼包码明文（仅创建响应与导出可见）"`
	Status         string     `gorm:"column:status;size:16;not null;index:idx_gift_codes_batch_status,priority:2;comment:礼包码状态（active可用、disabled停用）"`
	MaxRedemptions int32      `gorm:"column:max_redemptions;not null;default:1;comment:最大可兑换次数"`
	RedeemedCount  int32      `gorm:"column:redeemed_count;not null;default:0;comment:已兑换次数"`
	ExpiresAt      *time.Time `gorm:"column:expires_at;comment:过期时间（空表示随批次结束）"`
	CreatedAt      time.Time  `gorm:"column:created_at;autoCreateTime;comment:创建时间"`
}

// TableComment 返回礼包码表的中文说明。
func (GiftCode) TableComment() string { return "礼包码" }

func (GiftCode) TableName() string { return "gift_codes" }

// GiftCodeItem 是礼包码兑换后发放的道具清单。
type GiftCodeItem struct {
	CodeID int64 `gorm:"column:code_id;primaryKey;autoIncrement:false;comment:礼包码编号"`
	ItemID int32 `gorm:"column:item_id;primaryKey;autoIncrement:false;comment:道具配置编号"`
	Count  int32 `gorm:"column:count;not null;comment:发放数量"`
}

// TableComment 返回礼包码奖励道具表的中文说明。
func (GiftCodeItem) TableComment() string { return "礼包码奖励道具" }

func (GiftCodeItem) TableName() string { return "gift_code_items" }

// GiftCodeRedemption 是已兑换流水；唯一约束保证同码同账号只成功一次。
type GiftCodeRedemption struct {
	ID           int64     `gorm:"column:id;primaryKey;autoIncrement;comment:兑换流水编号"`
	CodeID       int64     `gorm:"column:code_id;not null;uniqueIndex:idx_gift_code_redemptions_code_uid;comment:礼包码编号"`
	UID          int64     `gorm:"column:uid;not null;uniqueIndex:idx_gift_code_redemptions_code_uid;comment:兑换账号编号"`
	PlayerID     int64     `gorm:"column:player_id;not null;comment:兑换角色编号"`
	RequestID    string    `gorm:"column:request_id;size:128;not null;uniqueIndex:idx_gift_code_redemptions_request_id;comment:兑换请求唯一操作号"`
	MailID       int64     `gorm:"column:mail_id;not null;comment:奖励邮件编号"`
	PlayerMailID int64     `gorm:"column:player_mail_id;not null;comment:奖励收件记录编号"`
	CreatedAt    time.Time `gorm:"column:created_at;autoCreateTime;comment:兑换时间"`
}

// TableComment 返回礼包码兑换流水表的中文说明。
func (GiftCodeRedemption) TableComment() string { return "礼包码兑换流水" }

func (GiftCodeRedemption) TableName() string { return "gift_code_redemptions" }

// OpsSwitch 是按 key 管理的活动开关；版本号用于并发更新冲突检测，不缓存不推送。
type OpsSwitch struct {
	SwitchKey string     `gorm:"column:switch_key;size:64;primaryKey;comment:活动开关唯一键"`
	Enabled   bool       `gorm:"column:enabled;not null;default:false;comment:是否启用"`
	Version   int64      `gorm:"column:version;not null;default:1;comment:版本号（每次更新递增）"`
	StartsAt  *time.Time `gorm:"column:starts_at;comment:生效开始时间（空表示不限制）"`
	EndsAt    *time.Time `gorm:"column:ends_at;comment:生效结束时间（空表示不限制）"`
	Reason    string     `gorm:"column:reason;size:256;not null;comment:更新原因"`
	UpdatedBy string     `gorm:"column:updated_by;size:64;not null;comment:更新人用户名"`
	UpdatedAt time.Time  `gorm:"column:updated_at;autoUpdateTime;comment:更新时间"`
}

// TableComment 返回活动开关表的中文说明。
func (OpsSwitch) TableComment() string { return "活动开关" }

func (OpsSwitch) TableName() string { return "ops_switches" }
