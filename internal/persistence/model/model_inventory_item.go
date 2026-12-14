package model

// InventoryItem 背包槽位行：每个 (player_id, bag_type, slot) 至多一条记录。
type InventoryItem struct {
	ID           int64 `gorm:"column:id;primaryKey;autoIncrement;comment:物品记录编号"`
	PlayerID     int64 `gorm:"column:player_id;uniqueIndex:idx_player_bag_slot;not null;comment:角色编号"`
	BagType      int32 `gorm:"column:bag_type;uniqueIndex:idx_player_bag_slot;not null;default:1;comment:背包类型编号（1为通用背包）"` // 背包类型键，1=通用背包
	Slot         int32 `gorm:"column:slot;uniqueIndex:idx_player_bag_slot;not null;comment:格子序号（从0开始）"`                   // 槽位 0..slot_count-1
	ItemID       int32 `gorm:"column:item_id;not null;comment:道具配置编号"`
	Count        int32 `gorm:"column:count;not null;comment:格内物品数量"`
	EnhanceLevel int32 `gorm:"column:enhance_level;not null;default:0;comment:装备强化等级（非装备为0）"` // 装备强化等级，非装备为 0
}

// TableComment 返回角色背包格子与物品表的中文说明。
func (InventoryItem) TableComment() string { return "角色背包格子与物品" }

func (InventoryItem) TableName() string {
	return "inventory_items"
}
