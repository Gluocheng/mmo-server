// Package dbschema 统一项目中业务库和配置库的建表选项。
package dbschema

import "gorm.io/gorm"

// WithTableComment 只为 MySQL 新表追加模型说明，避免选项串到下一张表或影响 SQLite。
func WithTableComment(db *gorm.DB, model any) *gorm.DB {
	if db.Dialector.Name() != "mysql" {
		return db
	}
	commented, ok := model.(interface{ TableComment() string })
	if !ok {
		return db
	}
	option := "COMMENT=" + db.Dialector.Explain("?", commented.TableComment())
	return db.Session(&gorm.Session{}).Set("gorm:table_options", option)
}

// AutoMigrate 按模型分别设置表注释，字段注释由 GORM 的 comment 标签生成。
func AutoMigrate(db *gorm.DB, models ...any) error {
	if db.Dialector.Name() != "mysql" {
		return db.AutoMigrate(models...)
	}
	for _, model := range models {
		if err := WithTableComment(db, model).AutoMigrate(model); err != nil {
			return err
		}
	}
	return nil
}
