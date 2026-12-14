package persistence

import (
	"context"
	"errors"
	"strings"

	"github.com/example/mmo-server/internal/gtime"
	"github.com/example/mmo-server/internal/persistence/model"
	"gorm.io/gorm/clause"
)

// ErrRewardClaimMissing 表示旧协议的待领取不存在或不属于这个角色。
var ErrRewardClaimMissing = errors.New("reward claim missing")

// KillDelivery 表示最终发奖去向。ClaimID 是收件记录 ID，重放时调用方无需再次更新背包。
type KillDelivery struct {
	Placed   bool
	BagType  int32
	ClaimID  int64
	Replayed bool
}

// DeliverKillOnce 在同一事务中占用业务号并发奖。place 必须使用传入的事务上下文，内存变更留到提交后。
func DeliverKillOnce(ctx context.Context, key string, playerID int64, itemID, count, monsterID int32, place func(context.Context) (int32, error)) (KillDelivery, error) {
	if strings.TrimSpace(key) == "" || len(key) > 128 || playerID < 1 || itemID < 1 || count < 1 || place == nil {
		return KillDelivery{}, ErrBagInvalid
	}
	var out KillDelivery
	err := WithinTx(ctx, func(txCtx context.Context) error {
		tx := DBFromContext(txCtx).WithContext(txCtx)
		row := model.KillDelivery{BusinessID: key, PlayerID: playerID, ItemID: itemID, Count: count, MonsterID: monsterID, CreatedAt: gtime.Now()}
		// 冲突时等首个事务完成，再锁读最终结果。MySQL 的受影响行数会随连接选项变化，不能用来判断重放。
		if err := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&row).Error; err != nil {
			return err
		}
		var stored model.KillDelivery
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("business_id = ?", key).Take(&stored).Error; err != nil {
			return err
		}
		if stored.BusinessID != key || stored.PlayerID != playerID || stored.ItemID != itemID || stored.Count != count || stored.MonsterID != monsterID {
			return ErrMailConflict
		}
		if stored.Placed || stored.PlayerMailID != 0 {
			out = KillDelivery{Placed: stored.Placed, BagType: stored.BagType, ClaimID: stored.PlayerMailID, Replayed: true}
			return nil
		}
		// 堆叠可能部分成功才发现没有空槽。转邮件前回滚本次入包和它注册的提交回调。
		if err := tx.SavePoint("kill_place").Error; err != nil {
			return err
		}
		hooks := &txHooks{}
		bagType, err := place(context.WithValue(txCtx, txHooksKey{}, hooks))
		out.BagType = bagType
		switch {
		case errors.Is(err, ErrBagFull):
			if err := tx.RollbackTo("kill_place").Error; err != nil {
				return err
			}
			pm, err := createRewardMail(txCtx, model.RewardClaim{PlayerID: playerID, ItemID: itemID, Count: count, MonsterID: monsterID, Reason: "kill", CreatedAt: gtime.Now()}, key)
			if err != nil {
				return err
			}
			out.ClaimID = pm.ID
		case err != nil:
			return err
		default:
			out.Placed = true
			for _, hook := range hooks.callbacks {
				AfterCommit(txCtx, hook)
			}
		}
		return tx.Model(&row).Updates(map[string]any{"placed": out.Placed, "bag_type": bagType, "player_mail_id": out.ClaimID}).Error
	})
	if err != nil {
		return KillDelivery{}, err
	}
	return out, nil
}

// DeliverKillItem 在没有在线背包时持久化整份奖励，与在线发奖共享同一业务号。
func DeliverKillItem(ctx context.Context, key string, playerID int64, itemID, count, monsterID int32) (KillDelivery, error) {
	return DeliverKillOnce(ctx, key, playerID, itemID, count, monsterID, func(txCtx context.Context) (int32, error) {
		bt, err := resolvedBagType(itemID)
		if err != nil {
			return 0, err
		}
		if err := addOrStackItemInTx(txCtx, playerID, bt, itemID, count); err != nil {
			return bt, err
		}
		scheduleBagCacheRefresh(txCtx, playerID, bt)
		return bt, nil
	})
}
