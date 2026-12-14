package model

import "time"

// GMOpLog 记录运营写操作（grant / kick / reload）；查询不写本表。
type GMOpLog struct {
	ID             int64     `gorm:"column:id;primaryKey;autoIncrement;comment:审计记录编号"`
	Operator       string    `gorm:"column:operator;size:64;not null;index:idx_gm_ops_operator;comment:操作人"`
	Action         string    `gorm:"column:action;size:32;not null;comment:操作类型"`
	TargetUID      int64     `gorm:"column:target_uid;comment:目标账号编号"`
	TargetPlayerID int64     `gorm:"column:target_player_id;index:idx_gm_ops_player;comment:目标角色编号"`
	Detail         string    `gorm:"column:detail;size:1024;comment:操作详情"`
	ResultCode     int32     `gorm:"column:result_code;comment:业务结果码（0表示成功）"`
	CreatedAt      time.Time `gorm:"column:created_at;autoCreateTime;index:idx_gm_ops_created_at;comment:操作时间"`
}

// TableComment 返回GM操作审计日志表的中文说明。
func (GMOpLog) TableComment() string { return "GM操作审计日志" }

func (GMOpLog) TableName() string {
	return "gm_ops_logs"
}
