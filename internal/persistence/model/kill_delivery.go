package model

import "time"

// KillDelivery 按击杀事件、角色和奖励种类组成的业务号保存最终去向，供跨 Actor 重试复用。
type KillDelivery struct {
	BusinessID   string `gorm:"primaryKey;size:128"`
	PlayerID     int64
	ItemID       int32
	Count        int32
	MonsterID    int32
	Placed       bool
	BagType      int32
	PlayerMailID int64
	CreatedAt    time.Time
}
