package model

import "time"

// RewardClaim 是背包放不下时留下的待领取。领取成功后删除。
type RewardClaim struct {
	ID        int64     `gorm:"column:id;primaryKey;autoIncrement;comment:待领奖励编号"`
	PlayerID  int64     `gorm:"column:player_id;index;not null;comment:角色编号"`
	ItemID    int32     `gorm:"column:item_id;not null;comment:道具配置编号"`
	Count     int32     `gorm:"column:count;not null;comment:奖励数量"`
	Reason    string    `gorm:"column:reason;size:16;not null;comment:发放原因"`
	MonsterID int32     `gorm:"column:monster_id;not null;comment:怪物模板编号"`
	CreatedAt time.Time `gorm:"column:created_at;autoCreateTime;comment:记录创建时间"`
}

// TableComment 返回旧版背包溢出待领奖励表的中文说明。
func (RewardClaim) TableComment() string { return "旧版背包溢出待领奖励" }

// TableName 表名 player_reward_claims。
func (RewardClaim) TableName() string { return "player_reward_claims" }
