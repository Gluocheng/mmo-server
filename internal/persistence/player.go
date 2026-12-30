package persistence

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/example/mmo-server/internal/persistence/model"
	"github.com/example/mmo-server/internal/protocol"
	"google.golang.org/protobuf/proto"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// 多角色相关错误。
var (
	// ErrPlayerLimitExceeded 账号未删除角色数已达上限。
	ErrPlayerLimitExceeded = errors.New("player limit exceeded")
	// ErrPlayerNameTaken 全服未删除角色名已被占用。
	ErrPlayerNameTaken = errors.New("player name taken")
	// ErrPlayerNotFound 角色 player_id 不存在或不属于该账号。
	ErrPlayerNotFound = errors.New("player not found")
	// ErrPlayerDeleted 角色已被软删除。
	ErrPlayerDeleted = errors.New("player deleted")
)

func playerInfoFromModel(m model.Player) *protocol.PlayerInfo {
	return &protocol.PlayerInfo{
		PlayerId: m.PlayerID,
		Name:     m.Name,
	}
}

// countPlayersByUIDInTx 统计该账号下未删除角色数，用于上限校验。
func countPlayersByUIDInTx(ctx context.Context, uid int64) (int64, error) {
	var n int64
	err := DBFromContext(ctx).WithContext(ctx).
		Model(&model.Player{}).
		Where("uid = ? AND deleted_at IS NULL", uid).
		Count(&n).Error
	return n, err
}

// ListPlayersByUIDContext 返回该账号下未删除角色列表，按创建时间升序。
func ListPlayersByUIDContext(parent context.Context, uid int64) ([]*protocol.PlayerInfo, error) {
	if err := ensureDB(); err != nil {
		return nil, err
	}
	if uid < 1 {
		return nil, nil
	}

	ctx, cancel := opContext(parent)
	defer cancel()

	var players []model.Player
	if err := DBFromContext(ctx).WithContext(ctx).
		Where("uid = ? AND deleted_at IS NULL", uid).
		Order("created_at asc, player_id asc").
		Find(&players).Error; err != nil {
		return nil, err
	}
	out := make([]*protocol.PlayerInfo, 0, len(players))
	for i := range players {
		out = append(out, playerInfoFromModel(players[i]))
	}
	return out, nil
}

// ListPlayersByUID 是 ListPlayersByUIDContext 的便捷入口。
func ListPlayersByUID(uid int64) ([]*protocol.PlayerInfo, error) {
	return ListPlayersByUIDContext(context.Background(), uid)
}

// GetPlayerByPlayerIDContext 按 player_id 取角色，并校验归属与未删除；
// found 为 false 表示不存在、不属于该账号或已删除。
func GetPlayerByPlayerIDContext(parent context.Context, uid, playerID int64) (*protocol.PlayerInfo, bool, error) {
	if err := ensureDB(); err != nil {
		return nil, false, err
	}
	if uid < 1 || playerID < 1 {
		return nil, false, nil
	}

	ctx, cancel := burstContext(parent)
	defer cancel()

	var p model.Player
	err := DBFromContext(ctx).WithContext(ctx).
		Where("player_id = ? AND uid = ?", playerID, uid).
		First(&p).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	if p.DeletedAt != nil {
		return nil, false, nil
	}
	return proto.Clone(playerInfoFromModel(p)).(*protocol.PlayerInfo), true, nil
}

// GetPlayerByPlayerID 是 GetPlayerByPlayerIDContext 的便捷入口。
func GetPlayerByPlayerID(uid, playerID int64) (*protocol.PlayerInfo, bool, error) {
	return GetPlayerByPlayerIDContext(context.Background(), uid, playerID)
}

// lockCharacterAccount 在计数前以账号行串行化同账号的创角和软删恢复。
func lockCharacterAccount(tx *gorm.DB, uid int64) error {
	return tx.Clauses(clause.Locking{Strength: "UPDATE"}).Select("uid").Where("uid = ?", uid).Take(&model.Account{}).Error
}

// createPlayerInTx 在事务内创建角色，受角色数上限和全服未删除重名约束。
// playerID 大于 0 时使用已经领走的编号；否则仍在本事务内发号，回滚会退回编号。
func createPlayerInTx(ctx context.Context, uid int64, name string, playerID int64) (*protocol.PlayerInfo, bool, error) {
	name = strings.TrimSpace(name)
	if uid < 1 || name == "" {
		return nil, false, nil
	}

	// 历史创角入口允许独立分配的 UID；没有账号时恢复必定拒绝，不存在名额竞争。
	if err := lockCharacterAccount(DBFromContext(ctx).WithContext(ctx), uid); err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, false, err
	}
	count, err := countPlayersByUIDInTx(ctx, uid)
	if err != nil {
		return nil, false, err
	}
	if count >= int64(MaxCharacters()) {
		return nil, false, ErrPlayerLimitExceeded
	}

	// 全服未删除角色名唯一。active_name 有唯一索引，已删除的行这一列为空。
	var dup model.Player
	dupErr := DBFromContext(ctx).WithContext(ctx).
		Where("active_name = ?", name).
		First(&dup).Error
	if dupErr == nil {
		return nil, false, ErrPlayerNameTaken
	} else if !errors.Is(dupErr, gorm.ErrRecordNotFound) {
		return nil, false, dupErr
	}

	if playerID < 1 {
		var err error
		playerID, err = nextPlayerIDInTx(ctx)
		if err != nil {
			return nil, false, err
		}
	}

	active := name
	p := model.Player{
		PlayerID:   playerID,
		UID:        uid,
		Name:       name,
		ActiveName: &active,
	}
	if err := DBFromContext(ctx).WithContext(ctx).Create(&p).Error; err != nil {
		if isDuplicateEntry(err) {
			return nil, false, ErrPlayerNameTaken
		}
		return nil, false, err
	}
	return playerInfoFromModel(p), true, nil
}

// deletePlayerInTx 软删除角色，校验归属；已删除返回 ErrPlayerDeleted。
func deletePlayerInTx(ctx context.Context, uid, playerID int64) error {
	if uid < 1 || playerID < 1 {
		return ErrPlayerNotFound
	}

	var p model.Player
	err := DBFromContext(ctx).WithContext(ctx).
		Where("player_id = ? AND uid = ?", playerID, uid).
		First(&p).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return ErrPlayerNotFound
	}
	if err != nil {
		return err
	}
	if p.DeletedAt != nil {
		return ErrPlayerDeleted
	}

	now := time.Now()
	return DBFromContext(ctx).WithContext(ctx).
		Model(&p).
		Updates(map[string]any{
			"deleted_at":  now,
			"active_name": nil,
		}).Error
}

// isDuplicateEntry 判断插入是否撞上未删除角色名的唯一索引。
func isDuplicateEntry(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "Duplicate entry") ||
		strings.Contains(msg, "UNIQUE constraint failed") ||
		strings.Contains(msg, "Error 1062")
}
