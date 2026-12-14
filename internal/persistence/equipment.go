package persistence

import (
	"context"

	"github.com/example/mmo-server/internal/persistence/model"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// EquipRow 是落库时的一个已穿部位。
type EquipRow struct {
	SlotID int32
	ItemID int32
	Level  int32
}

// LoadEquipment 读取角色当前穿着。没有行表示身上是空的。
func LoadEquipment(ctx context.Context, playerID int64) ([]EquipRow, error) {
	if err := ensureDB(); err != nil {
		return nil, err
	}
	if playerID < 1 {
		return nil, nil
	}
	var rows []model.PlayerEquipment
	err := DBFromContext(ctx).WithContext(ctx).
		Where("player_id = ?", playerID).
		Order("slot_id asc").
		Find(&rows).Error
	if err != nil {
		return nil, err
	}
	out := make([]EquipRow, 0, len(rows))
	for _, row := range rows {
		if row.ItemID < 1 {
			continue
		}
		out = append(out, EquipRow{SlotID: row.SlotID, ItemID: row.ItemID, Level: row.EnhanceLevel})
	}
	return out, nil
}

// FlushPlayer 把背包变更和当前穿着写进同一次事务。equipDirty 为真时整表替换该角色的穿着。
func FlushPlayer(ctx context.Context, playerID int64, diffs []BagDiff, worn []EquipRow, equipDirty bool) error {
	if err := ensureDB(); err != nil {
		return err
	}
	if playerID < 1 {
		return ErrBagInvalid
	}
	err := WithinTx(ctx, func(txCtx context.Context) error {
		txDB := DBFromContext(txCtx).WithContext(txCtx)
		for _, diff := range diffs {
			for _, c := range diff.Upserts {
				if c.PreviousCount > 0 {
					// 已有堆叠直接更新，避免并发插入命中同一唯一索引的重复键检查。
					// 原数量不符说明持久层与内存不一致，回滚整封，不能用副本覆盖新数据。
					result := txDB.Model(&model.InventoryItem{}).
						Where("player_id = ? AND bag_type = ? AND slot = ? AND item_id = ? AND enhance_level = ? AND count = ?", playerID, diff.BagType, c.Slot, c.ItemID, c.Level, c.PreviousCount).
						UpdateColumn("count", c.Count)
					if result.Error != nil {
						return result.Error
					}
					if result.RowsAffected != 1 {
						return gorm.ErrInvalidData
					}
					continue
				}
				if err := txDB.Clauses(clause.OnConflict{
					Columns:   []clause.Column{{Name: "player_id"}, {Name: "bag_type"}, {Name: "slot"}},
					DoUpdates: clause.AssignmentColumns([]string{"item_id", "count", "enhance_level"}),
				}).Create(&model.InventoryItem{
					PlayerID:     playerID,
					BagType:      diff.BagType,
					Slot:         c.Slot,
					ItemID:       c.ItemID,
					Count:        c.Count,
					EnhanceLevel: c.Level,
				}).Error; err != nil {
					return err
				}
			}
			if len(diff.Removes) > 0 {
				if err := txDB.Where("player_id = ? AND bag_type = ? AND slot IN ?", playerID, diff.BagType, diff.Removes).
					Delete(&model.InventoryItem{}).Error; err != nil {
					return err
				}
			}
		}
		if !equipDirty {
			return nil
		}
		if err := txDB.Where("player_id = ?", playerID).Delete(&model.PlayerEquipment{}).Error; err != nil {
			return err
		}
		for _, row := range worn {
			if row.ItemID < 1 {
				continue
			}
			if err := txDB.Create(&model.PlayerEquipment{
				PlayerID: playerID, SlotID: row.SlotID, ItemID: row.ItemID, EnhanceLevel: row.Level,
			}).Error; err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	// 邮件和击杀奖励还要写领取凭证，外层提交前删缓存会让旧数据回填。
	AfterCommit(ctx, func(commitCtx context.Context) {
		for _, diff := range diffs {
			invalidateBagCache(commitCtx, playerID, diff.BagType)
		}
	})
	return nil
}

// BagGrantCommitted 在提交回执丢失时锁读发奖凭证，等待原事务结束。
// 邮件按收件记录查，击杀按业务号查。确认入包后补做可能漏掉的缓存失效。
func BagGrantCommitted(ctx context.Context, playerID, playerMailID int64, businessID string, diffs []BagDiff) (bool, error) {
	var committed bool
	err := WithinTx(ctx, func(txCtx context.Context) error {
		tx := DBFromContext(txCtx).WithContext(txCtx).Clauses(clause.Locking{Strength: "UPDATE"})
		if playerMailID > 0 {
			var row model.PlayerMail
			if err := tx.Where("player_id = ? AND id = ?", playerID, playerMailID).Take(&row).Error; err != nil {
				return err
			}
			committed = row.ClaimedAt != nil
			return nil
		}
		var row model.KillDelivery
		if err := tx.Where("business_id = ? AND player_id = ?", businessID, playerID).Limit(1).Find(&row).Error; err != nil {
			return err
		}
		committed = row.Placed
		return nil
	})
	if err == nil && committed {
		for _, diff := range diffs {
			invalidateBagCache(ctx, playerID, diff.BagType)
		}
	}
	return committed, err
}

// BagDiff 是一个背包类型这一次要落库的变更。
type BagDiff struct {
	BagType int32
	Upserts []BagSlotChange
	Removes []int32
}
