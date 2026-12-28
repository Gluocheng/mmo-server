package persistence

import (
	"context"
	"fmt"
	"github.com/example/mmo-server/gameconfig/pkg/schema"
	"time"
)

// CheckCatalogAccess 在管理员写入前实际检查目录所需的两张表，不能仅据版本表推断权限。
func CheckCatalogAccess() error {
	db, err := ConfigDB()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	for _, q := range []string{"SELECT * FROM cfg_bag_type LIMIT 0", "SELECT * FROM cfg_item LIMIT 0"} {
		rows, err := db.WithContext(ctx).Raw(q).Rows()
		if err != nil || rows.Close() != nil {
			return fmt.Errorf("GM 配表目录读取失败，请检查权限")
		}
	}
	return nil
}

// ListCfgBagTypes 读取 cfg_bag_type，按 id 升序；供 GM 控制台展示类型名。
func ListCfgBagTypes() ([]schema.CfgBagType, error) {
	gdb, err := ConfigDB()
	if err != nil {
		return nil, err
	}
	var rows []schema.CfgBagType
	if err := gdb.Order("id asc").Find(&rows).Error; err != nil {
		return nil, err
	}
	return rows, nil
}

// ListCfgItems 读取 cfg_item，按 id 升序；供 GM 控制台展示道具名。
func ListCfgItems() ([]schema.CfgItem, error) {
	gdb, err := ConfigDB()
	if err != nil {
		return nil, err
	}
	var rows []schema.CfgItem
	if err := gdb.Order("id asc").Find(&rows).Error; err != nil {
		return nil, err
	}
	return rows, nil
}
