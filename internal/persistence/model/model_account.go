package model

import "time"

// Account 是登录账号模型；uid 由服务端生成，不能依赖数据库自增。
type Account struct {
	UID               int64     `gorm:"column:uid;primaryKey;autoIncrement:false;comment:账号编号"`
	Nickname          string    `gorm:"column:nickname;size:64;uniqueIndex;not null;comment:登录账号名"`
	Password          string    `gorm:"column:password;size:128;not null;comment:登录密码哈希"`
	Banned            bool      `gorm:"column:banned;not null;default:false;comment:是否封禁"`
	BanReason         string    `gorm:"column:ban_reason;size:256;comment:封禁原因"`
	BannedUntil       int64     `gorm:"column:banned_until;not null;default:0;comment:封禁截止时间（Unix秒，封禁时0表示永久）"` // 到期 unix 秒；0=永久
	Muted             bool      `gorm:"column:muted;not null;default:false;comment:是否禁言"`
	MuteReason        string    `gorm:"column:mute_reason;size:256;comment:禁言原因"`
	MutedUntil        int64     `gorm:"column:muted_until;not null;default:0;comment:禁言截止时间（Unix秒，禁言时0表示永久）"` // 到期 unix 秒；0=永久
	CreatedAt         time.Time `gorm:"column:created_at;autoCreateTime;comment:账号创建时间"`
	PasswordChangedAt int64     `gorm:"column:password_changed_at;not null;default:0;comment:密码最近修改时间（Unix秒，0表示从未重置）"`
}

// TableComment 返回游戏账号与封禁禁言状态表的中文说明。
func (Account) TableComment() string { return "游戏账号与封禁禁言状态" }

func (Account) TableName() string {
	return "accounts"
}
