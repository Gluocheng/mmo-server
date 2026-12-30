package model

import "time"

// GMRole 是 GM 角色定义。admin 为内置全量角色，不落权限行；operator 为内置可调权限角色。
type GMRole struct {
	ID        int64     `gorm:"column:id;primaryKey;autoIncrement;comment:角色编号"`
	Code      string    `gorm:"column:code;size:32;not null;uniqueIndex:idx_gm_roles_code;comment:角色编码"`
	Name      string    `gorm:"column:name;size:64;not null;comment:角色名称"`
	IsBuiltin bool      `gorm:"column:is_builtin;not null;default:false;comment:是否内置角色（不可删除）"`
	CreatedAt time.Time `gorm:"column:created_at;autoCreateTime;comment:创建时间"`
	UpdatedAt time.Time `gorm:"column:updated_at;autoUpdateTime;comment:更新时间"`
	UpdatedBy string    `gorm:"column:updated_by;size:64;not null;default:'';comment:最近修改人用户名"`
}

// TableComment 返回 GM 角色表的中文说明。
func (GMRole) TableComment() string { return "GM角色" }

func (GMRole) TableName() string { return "gm_roles" }

// GMRolePermission 是自定义/operator 角色勾选的权限点；admin 权限始终取代码目录不落行。
type GMRolePermission struct {
	RoleCode  string    `gorm:"column:role_code;size:32;primaryKey;comment:角色编码"`
	Perm      string    `gorm:"column:perm;size:64;primaryKey;comment:权限点"`
	CreatedAt time.Time `gorm:"column:created_at;autoCreateTime;comment:创建时间"`
}

// TableComment 返回 GM 角色权限点表的中文说明。
func (GMRolePermission) TableComment() string { return "GM角色权限点" }

func (GMRolePermission) TableName() string { return "gm_role_permissions" }
