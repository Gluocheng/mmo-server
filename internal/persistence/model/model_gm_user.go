package model

import "time"

const (
	GMRoleAdmin    = "admin"
	GMRoleOperator = "operator"
)

// GMUser 是运营后台账号，与玩家 accounts 分离。
type GMUser struct {
	ID             int64     `gorm:"column:id;primaryKey;autoIncrement;comment:用户编号"`
	Username       string    `gorm:"column:username;size:64;uniqueIndex;not null;comment:登录用户名"`
	PasswordHash   string    `gorm:"column:password_hash;size:128;not null;comment:登录密码哈希"`
	DisplayName    string    `gorm:"column:display_name;size:64;comment:显示名称"`
	Role           string    `gorm:"column:role;size:32;not null;comment:权限角色编码（对应gm_roles.code，admin为内置全量角色）"`
	Disabled       bool      `gorm:"column:disabled;not null;default:false;comment:是否禁用"`
	CreatedAt      time.Time `gorm:"column:created_at;autoCreateTime;comment:创建时间"`
	SessionVersion int64     `gorm:"column:session_version;not null;default:0;comment:后台账号会话版本（变更后旧会话失效）"`
}

// TableComment 返回GM后台用户表的中文说明。
func (GMUser) TableComment() string { return "GM后台用户" }

func (GMUser) TableName() string {
	return "gm_users"
}
