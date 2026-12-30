package persistence

import (
	"context"
	"errors"
	"strings"

	"github.com/example/mmo-server/internal/code"
	"github.com/example/mmo-server/internal/gmauth"
	"github.com/example/mmo-server/internal/persistence/model"
	pb "github.com/example/mmo-server/internal/protocolpb/gen"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// ValidGMPlayerWrite 在 HTTP 和游戏服两端校验角色名和原因。恢复时可省略名字，但不能传纯空白。
func ValidGMPlayerWrite(playerID int64, name, reason string, restore bool) bool {
	return playerID > 0 && validGMText(strings.TrimSpace(reason), 256) &&
		(restore && name == "" || validGMText(strings.TrimSpace(name), 32))
}

// GMPlayerRename 原子修改活跃名和展示名，仅首次成功提交后通知在线连接重登。
func GMPlayerRename(ctx context.Context, route string, req *pb.GmPlayerRenameRequest, kick func(int64)) (*pb.GmPlayerRenameResponse, int32) {
	w := newGMWrite(route, gmauth.PermPlayerRename, req.GetRequestId(), req.GetAccess())
	w.playerID, w.reason = req.GetPlayerId(), strings.TrimSpace(req.GetReason())
	if !ValidGMPlayerWrite(w.playerID, req.GetNewName(), w.reason, false) {
		return nil, w.reject(ctx, code.GmBadRequest)
	}
	name := strings.TrimSpace(req.NewName)
	out := new(pb.GmPlayerRenameResponse)
	result := w.run(ctx, name, out, func(tc context.Context) int32 {
		tx := DBFromContext(tc)
		player, c := w.lockPlayer(tx)
		if c != code.OK {
			return c
		}
		if player.DeletedAt != nil || player.Name == name {
			return code.GmBadRequest
		}
		if c := updateGMPlayerName(tx, player, name, false); c != code.OK {
			return c
		}
		out.PlayerId, out.Name, out.RequestId = player.PlayerID, name, w.requestID
		if kick != nil {
			AfterCommit(tc, func(context.Context) { kick(player.UID) })
		}
		return code.OK
	})
	if result != code.OK {
		return nil, result
	}
	return out, result
}

// GMPlayerRestore 先锁账号再锁角色，与创角共享名额锁。保留原主键、封禁状态和全部关联数据。
func GMPlayerRestore(ctx context.Context, route string, req *pb.GmPlayerRestoreRequest) (*pb.GmPlayerRestoreResponse, int32) {
	w := newGMWrite(route, gmauth.PermPlayerRestore, req.GetRequestId(), req.GetAccess())
	w.playerID, w.reason = req.GetPlayerId(), strings.TrimSpace(req.GetReason())
	if !ValidGMPlayerWrite(w.playerID, req.GetNewName(), w.reason, true) {
		return nil, w.reject(ctx, code.GmBadRequest)
	}
	name := strings.TrimSpace(req.NewName)
	out := new(pb.GmPlayerRestoreResponse)
	result := w.run(ctx, name, out, func(tc context.Context) int32 {
		tx := DBFromContext(tc)
		var owner model.Player
		if err := tx.Select("uid").Where("player_id = ?", w.playerID).Take(&owner).Error; err != nil {
			return gmReadCode(err)
		}
		if err := lockCharacterAccount(tx, owner.UID); err != nil {
			return gmReadCode(err)
		}
		player, c := w.lockPlayer(tx)
		if c != code.OK {
			return c
		}
		if player.DeletedAt == nil || player.UID != owner.UID {
			return code.GmBadRequest
		}
		// 鉴权或查归属已可能建立可重复读快照，必须使用当前读才能看到等待锁期间提交的创角。
		var active []model.Player
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Select("player_id").
			Where("uid = ? AND deleted_at IS NULL", player.UID).Limit(MaxCharacters()).Find(&active).Error; err != nil {
			return code.GmSessionUnavailable
		}
		if len(active) >= MaxCharacters() {
			return code.GmBadRequest
		}
		restored := name
		if restored == "" {
			restored = player.Name
		}
		if !validGMText(restored, 32) {
			return code.GmBadRequest
		}
		if c := updateGMPlayerName(tx, player, restored, true); c != code.OK {
			return c
		}
		out.PlayerId, out.Name, out.Uid, out.RequestId = player.PlayerID, restored, player.UID, w.requestID
		return code.OK
	})
	if result != code.OK {
		return nil, result
	}
	return out, result
}

// gmReadCode 区分目标不存在与底层查询失败，驱动错误不进入响应。
func gmReadCode(err error) int32 {
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return code.GmTargetNotFound
	}
	return code.GmSessionUnavailable
}

// lockPlayer 锁定真实目标行，成功审计的 UID 仅从该行取得。
func (w *gmWrite) lockPlayer(tx *gorm.DB) (*model.Player, int32) {
	var player model.Player
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("player_id = ?", w.playerID).Take(&player).Error; err != nil {
		return nil, gmReadCode(err)
	}
	w.uid = player.UID
	return &player, code.OK
}

// updateGMPlayerName 同一条 UPDATE 维护 name、active_name 和恢复标记，唯一索引拦截并发抢名。
func updateGMPlayerName(tx *gorm.DB, player *model.Player, name string, restore bool) int32 {
	var count int64
	if err := tx.Model(&model.Player{}).Where("active_name = ? AND player_id <> ?", name, player.PlayerID).Count(&count).Error; err != nil {
		return code.GmSessionUnavailable
	}
	if count != 0 {
		return code.GmBadRequest
	}
	updates := map[string]any{"name": name, "active_name": name}
	if restore {
		updates["deleted_at"] = nil
	}
	res := tx.Model(player).Updates(updates)
	if isDuplicateEntry(res.Error) || errors.Is(res.Error, gorm.ErrDuplicatedKey) {
		return code.GmBadRequest
	}
	if res.Error != nil || res.RowsAffected != 1 {
		return code.GmSessionUnavailable
	}
	return code.OK
}
