package model

import "time"

// Player 是角色模型；同账号可持有多个未删除角色，player_id 全局短数字序列分配。
type Player struct {
	PlayerID int64  `gorm:"column:player_id;primaryKey;autoIncrement:false;comment:角色编号"`
	UID      int64  `gorm:"column:uid;index;not null;comment:所属账号编号"`
	Name     string `gorm:"column:name;size:32;not null;comment:角色名称"`
	// ActiveName 未删除时等于角色名，删除后为空。唯一索引只约束还在使用的名字。
	ActiveName *string    `gorm:"column:active_name;size:32;uniqueIndex:idx_players_active_name;comment:未删除角色的唯一名称（删除后置空）"`
	DeletedAt  *time.Time `gorm:"column:deleted_at;index;comment:删除时间（空表示未删除）"`
	CreatedAt  time.Time  `gorm:"column:created_at;autoCreateTime;comment:创建时间"`
}

// TableComment 返回游戏角色表的中文说明。
func (Player) TableComment() string { return "游戏角色" }

func (Player) TableName() string {
	return "players"
}
