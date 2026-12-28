package persistence

import "gorm.io/gorm"

// DBMigrateReference 只在临时构建中可见，执行真实开发流程，包含手工索引和角色序列。
func DBMigrateReference(db *gorm.DB, role string) error {
	switch role {
	case "player":
		return autoMigrateModels(db)
	case "config":
		return autoMigrateConfig(db)
	default:
		panic("未知的参考库角色")
	}
}
