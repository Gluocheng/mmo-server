package model

import "time"

// IDSequence 保存需要全局短 ID 的业务序列，next_value 表示下一次可分配值。
type IDSequence struct {
	Name      string    `gorm:"column:name;size:64;primaryKey;comment:序列名称"`
	NextValue int64     `gorm:"column:next_value;not null;comment:下一个可分配的编号"`
	UpdatedAt time.Time `gorm:"column:updated_at;autoUpdateTime;comment:上次更新时间"`
}

// TableComment 返回全局编号分配序列表的中文说明。
func (IDSequence) TableComment() string { return "全局编号分配序列" }

func (IDSequence) TableName() string {
	return "id_sequences"
}
