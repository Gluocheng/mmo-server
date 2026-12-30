package persistence

import (
	"errors"
	"strings"

	"github.com/example/mmo-server/gameconfig/pkg/schema"
	"github.com/example/mmo-server/internal/dbschema"
	"github.com/example/mmo-server/internal/gmauth"
	"github.com/example/mmo-server/internal/persistence/model"
	"gorm.io/gorm"
)

// playerModels 列出业务库模型，供迁移和建表注释检查共用。
func playerModels() []any {
	return []any{
		&model.Account{},
		&model.Player{},
		&model.IDSequence{},
		&model.InventoryItem{},
		&model.GMOpLog{},
		&model.GMUser{},
		&model.RewardClaim{},
		&model.Mail{}, &model.MailAttachment{}, &model.PlayerMail{},
		&model.MailDeliveryJob{}, &model.MailDeliveryTarget{}, &model.MailResumeReceipt{},
		&model.MailClaimLog{}, &model.KillDelivery{},
		&model.MailArchive{}, &model.MailArchiveCursor{}, &model.MailStorageSample{},
		&model.PlayerEquipment{},
		// GM 运营表随 000002 迁移一并创建，阶段 3-5 的接口直接复用模型。
		&model.GMOpsPreview{}, &model.GMOpsReceipt{},
		&model.GiftCodeBatch{}, &model.GiftCode{}, &model.GiftCodeItem{}, &model.GiftCodeRedemption{},
		&model.OpsSwitch{},
		// RBAC 角色与角色权限点表随 000002 创建；默认种子在开发自动迁移后补齐。
		&model.GMRole{}, &model.GMRolePermission{},
	}
}

func autoMigrateModels(db *gorm.DB) error {
	if err := dbschema.AutoMigrate(db, playerModels()...); err != nil {
		return err
	}
	// 旧版已暂停任务从版本 1 开始，重复迁移不能改变已发给运营的版本。
	if err := db.Model(&model.MailDeliveryJob{}).Where("status = ? AND pause_version = 0", "paused").UpdateColumn("pause_version", 1).Error; err != nil {
		return err
	}
	// 到期查询按删除状态和时间定位，避免每轮重扫已清理的历史记录。
	if !db.Migrator().HasIndex(&model.PlayerMail{}, "idx_mail_cleanup") {
		if err := db.Exec("CREATE INDEX idx_mail_cleanup ON player_mails (deleted_at, expire_at, id)").Error; err != nil && !db.Migrator().HasIndex(&model.PlayerMail{}, "idx_mail_cleanup") {
			return err
		}
	}
	if err := backfillActiveNames(db); err != nil {
		return err
	}
	if err := initializePlayerIDSequence(db); err != nil {
		return err
	}
	if err := downgradePlayerUIDUniqueIndex(db); err != nil {
		return err
	}
	if err := downgradeInventorySlotUniqueIndex(db); err != nil {
		return err
	}
	if err := migrateInventorySlots(db); err != nil {
		return err
	}
	return db.Transaction(seedGMRBAC)
}

// backfillActiveNames 给已有的未删除角色补上 active_name。已删除的行保持空。
func backfillActiveNames(db *gorm.DB) error {
	if !db.Migrator().HasColumn(&model.Player{}, "active_name") {
		return nil
	}
	return db.Exec("UPDATE players SET active_name = name WHERE deleted_at IS NULL AND active_name IS NULL").Error
}

// autoMigrateConfig 在配置库上建 cfg_*。玩家库不调用。
func autoMigrateConfig(db *gorm.DB) error {
	return dbschema.AutoMigrate(db, schema.Models()...)
}

// downgradePlayerUIDUniqueIndex 将 players.uid 由唯一索引降级为普通索引，支持一账号多角。
// GORM AutoMigrate 不会自动删除既有索引，这里显式处理；索引不存在时忽略错误。
func downgradePlayerUIDUniqueIndex(db *gorm.DB) error {
	migrator := db.Migrator()
	// 部分历史库可能为 uni_players_uid，一并尝试清理
	if migrator.HasIndex(&model.Player{}, "uni_players_uid") {
		_ = migrator.DropIndex(&model.Player{}, "uni_players_uid")
	}
	// 内存库没有 information_schema，索引已在时直接留下。
	if db.Dialector.Name() == "sqlite" {
		if migrator.HasIndex(&model.Player{}, "idx_players_uid") {
			return nil
		}
		return migrator.CreateIndex(&model.Player{}, "idx_players_uid")
	}
	// 已经是普通索引时不再删除重建。两个登录进程同时迁移时，删除再建会撞上 Duplicate key name。
	state, err := indexUniqueness(db, "players", "idx_players_uid")
	if err != nil {
		return err
	}
	if state == indexNonUnique {
		return nil
	}
	if state == indexUnique {
		_ = migrator.DropIndex(&model.Player{}, "idx_players_uid")
	}
	if err := migrator.CreateIndex(&model.Player{}, "idx_players_uid"); err != nil && !isDuplicateKeyName(err) {
		return err
	}
	return nil
}

const (
	indexMissing = iota
	indexUnique
	indexNonUnique
)

func indexUniqueness(db *gorm.DB, table, index string) (int, error) {
	var rows []struct {
		NonUnique int `gorm:"column:NON_UNIQUE"`
	}
	err := db.Raw(
		`SELECT NON_UNIQUE FROM information_schema.STATISTICS WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = ? AND INDEX_NAME = ? LIMIT 1`,
		table, index,
	).Scan(&rows).Error
	if err != nil {
		return indexMissing, err
	}
	if len(rows) == 0 {
		return indexMissing, nil
	}
	if rows[0].NonUnique == 0 {
		return indexUnique, nil
	}
	return indexNonUnique, nil
}

func isDuplicateKeyName(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "Duplicate key name") || strings.Contains(msg, "Error 1061")
}

// initializePlayerIDSequence 按历史最大角色 ID 初始化短数字序列，避免迁移后新角色撞号。
func initializePlayerIDSequence(db *gorm.DB) error {
	var maxPlayerID int64
	if err := db.Model(&model.Player{}).Select("COALESCE(MAX(player_id), 0)").Scan(&maxPlayerID).Error; err != nil {
		return err
	}
	nextValue := maxPlayerID + 1
	if nextValue < playerIDInitialValue {
		nextValue = playerIDInitialValue
	}

	var seq model.IDSequence
	err := db.Where("name = ?", sequencePlayerID).First(&seq).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return db.Create(&model.IDSequence{Name: sequencePlayerID, NextValue: nextValue}).Error
	}
	if err != nil {
		return err
	}
	if seq.NextValue < nextValue {
		return db.Model(&seq).Update("next_value", nextValue).Error
	}
	return nil
}

// migrateInventorySlots 将 v1（无 slot / 同 player 多行 slot=0）数据迁移为按 slot 递增。
// 玩家库里若还留着拆库前的 cfg_item，按它回填 bag_type。表不在，或道具未声明类型时，回填通用背包(1)。
func migrateInventorySlots(db *gorm.DB) error {
	bagTypeByItem, err := loadBagTypeByItem(db)
	if err != nil {
		return err
	}

	var items []model.InventoryItem
	if err := db.Order("player_id asc, id asc").Find(&items).Error; err != nil {
		return err
	}
	// 唯一索引已在则槽位已合法；再按 player 压槽会与 (player,bag,slot) 冲突。
	hasSlotUnique := db.Migrator().HasIndex(&model.InventoryItem{}, "idx_player_bag_slot")
	nextSlot := make(map[int64]int32)
	for i := range items {
		item := &items[i]
		slot := nextSlot[item.PlayerID]
		updates := map[string]interface{}{}
		if item.BagType < 1 {
			bt := GeneralBagType
			if v, ok := bagTypeByItem[item.ItemID]; ok {
				bt = v
			}
			updates["bag_type"] = bt
		}
		if !hasSlotUnique && item.Slot != slot {
			updates["slot"] = slot
		}
		if len(updates) > 0 {
			if err := db.Model(item).Updates(updates).Error; err != nil {
				return err
			}
		}
		if hasSlotUnique {
			continue
		}
		nextSlot[item.PlayerID] = slot + 1
	}
	return nil
}

// loadBagTypeByItem 从玩家库残留的 cfg_item 读取 item_id -> bag_type（仅 BagType>0）。
// 配置已经拆走、这张表不在时返回空映射。
func loadBagTypeByItem(db *gorm.DB) (map[int32]int32, error) {
	if !db.Migrator().HasTable(&schema.CfgItem{}) {
		return map[int32]int32{}, nil
	}
	var cfgItems []schema.CfgItem
	if err := db.Order("id asc").Find(&cfgItems).Error; err != nil {
		return nil, err
	}
	m := make(map[int32]int32, len(cfgItems))
	for i := range cfgItems {
		if cfgItems[i].BagType > 0 {
			m[cfgItems[i].ID] = cfgItems[i].BagType
		}
	}
	return m, nil
}

// downgradeInventorySlotUniqueIndex 将 inventory_items 的旧唯一索引 (player_id, slot)
// 降级为 (player_id, bag_type, slot)。AutoMigrate 不会自动删除旧唯一索引，这里显式处理。
func downgradeInventorySlotUniqueIndex(db *gorm.DB) error {
	migrator := db.Migrator()
	// 旧唯一索引名遵循 GORM 默认命名：idx_inventory_items_player_id_slot
	if migrator.HasIndex(&model.InventoryItem{}, "idx_player_slot") {
		_ = migrator.DropIndex(&model.InventoryItem{}, "idx_player_slot")
	}
	if migrator.HasIndex(&model.InventoryItem{}, "idx_inventory_items_player_id_slot") {
		_ = migrator.DropIndex(&model.InventoryItem{}, "idx_inventory_items_player_id_slot")
	}
	return nil
}

// seedGMRBAC 在开发自动迁移时补齐内置角色与权限行，与 000002 种子语义一致。
// admin 权限由代码目录全量决定，不落权限行；operator 默认权限行只在缺失角色时写入，避免覆盖管理员调整。
func seedGMRBAC(db *gorm.DB) error {
	for _, row := range []model.GMRole{
		{Code: gmauth.AdminRole, Name: "管理员", IsBuiltin: true, UpdatedBy: GMSystemOperator},
		{Code: gmauth.OperatorRole, Name: "运营", IsBuiltin: true, UpdatedBy: GMSystemOperator},
	} {
		// 以唯一键约束协调并行启动。只为本事务首次创建的 operator 写入初始权限。
		var n int64
		if err := db.Model(&model.GMRole{}).Where("code = ?", row.Code).Count(&n).Error; err != nil {
			return err
		}
		if n != 0 {
			continue
		}
		if err := db.Create(&row).Error; err != nil {
			if isUniqueViolation(err) {
				continue
			}
			return err
		}
		if row.Code == gmauth.OperatorRole {
			if err := replaceRolePermissionsTx(db, row.Code, gmauth.OperatorDefaultPermissions()); err != nil {
				return err
			}
		}
	}
	return nil
}
