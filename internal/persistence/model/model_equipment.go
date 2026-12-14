package model

// PlayerEquipment 是角色当前穿着的一个部位。空部位不写行。
type PlayerEquipment struct {
	ID           int64 `gorm:"primaryKey;comment:穿戴记录编号"`
	PlayerID     int64 `gorm:"not null;uniqueIndex:idx_player_equip,priority:1;comment:角色编号"`
	SlotID       int32 `gorm:"not null;uniqueIndex:idx_player_equip,priority:2;comment:装备部位编号"`
	ItemID       int32 `gorm:"not null;comment:装备道具编号"`
	EnhanceLevel int32 `gorm:"column:enhance_level;not null;default:0;comment:装备强化等级"` // 这件装备的强化等级
}

// TableComment 返回角色已穿戴装备表的中文说明。
func (PlayerEquipment) TableComment() string { return "角色已穿戴装备" }

// TableName 表名 player_equipment。
func (PlayerEquipment) TableName() string { return "player_equipment" }
