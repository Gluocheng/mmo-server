package model

import "time"

// KillDelivery 按击杀事件、角色和奖励种类组成的业务号保存最终去向，供跨 Actor 重试复用。
type KillDelivery struct {
	BusinessID   string    `gorm:"primaryKey;size:128;comment:击杀奖励业务号（用于防止重复发放）"`
	PlayerID     int64     `gorm:"comment:获奖角色编号"`
	ItemID       int32     `gorm:"comment:道具配置编号"`
	Count        int32     `gorm:"comment:奖励数量"`
	MonsterID    int32     `gorm:"comment:怪物模板编号"`
	Placed       bool      `gorm:"comment:是否已直接放入背包"`
	BagType      int32     `gorm:"comment:入包的背包类型编号"`
	PlayerMailID int64     `gorm:"comment:邮件发放时的收件记录编号"`
	CreatedAt    time.Time `gorm:"comment:发放时间"`
}

// TableComment 返回击杀奖励发放去向表的中文说明。
func (KillDelivery) TableComment() string { return "击杀奖励发放去向" }
