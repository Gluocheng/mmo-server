package persistence

import (
	"context"
	"fmt"
	"strings"

	"github.com/example/mmo-server/internal/persistence/model"
	"github.com/example/mmo-server/internal/protocol"
)

// VerifiedLogin 仅在登录服内部传递校验时的账号和版本，避免将哈希或密码传回父 Actor。
type VerifiedLogin struct {
	UID               int64
	PasswordChangedAt int64
}

// LoginOrCreateAccountContext 兼容仅查询登录账号 ID 的调用方。
func LoginOrCreateAccountContext(parent context.Context, nickname, password string) (int64, error) {
	account, err := VerifyOrCreateLogin(parent, nickname, password)
	return account.UID, err
}

// VerifyOrCreateLogin 登录或注册账号，同时保留本次所校验密码对应的版本。
func VerifyOrCreateLogin(parent context.Context, nickname, password string) (VerifiedLogin, error) {
	if err := ensureDB(); err != nil {
		return VerifiedLogin{}, err
	}
	nickname = strings.TrimSpace(nickname)
	password = strings.TrimSpace(password)
	if nickname == "" || password == "" {
		return VerifiedLogin{}, fmt.Errorf("nickname or password empty")
	}

	ctx, cancel := opContext(parent)
	defer cancel()

	cacheKey := accountNicknameKey(nickname)
	if rdb != nil {
		if cached, err := rdb.Get(ctx, cacheKey).Result(); err == nil {
			if uid, hash, ok := parseAccountCacheValue(cached); ok {
				// 改密后的删缓存可能失败，也可能有在途登录回填旧值。只使用与权威账号行一致的哈希。
				var current model.Account
				err := DBFromContext(ctx).WithContext(ctx).Select("password", "password_changed_at").
					Where("uid = ? AND nickname = ?", uid, nickname).Take(&current).Error
				if err != nil {
					return VerifiedLogin{}, err
				}
				if hash != current.Password {
					scheduleAccountCacheRefresh(ctx, nickname, uid, current.Password)
				}
				if verifyPassword(current.Password, password) {
					return VerifiedLogin{UID: uid, PasswordChangedAt: current.PasswordChangedAt}, nil
				}
				return VerifiedLogin{}, ErrInvalidPassword
			}
		}
	}

	// 哈希在事务外算，避免 bcrypt 占着 MySQL 连接。
	// 账号若已存在，这份哈希会被事务内的校验分支丢弃，属于可接受的浪费。
	passwordHash, err := hashPassword(password)
	if err != nil {
		return VerifiedLogin{}, err
	}

	var account VerifiedLogin
	err = WithinTx(ctx, func(txCtx context.Context) error {
		var innerErr error
		account, innerErr = findOrCreateLoginInTx(txCtx, nickname, password, passwordHash)
		return innerErr
	})
	return account, err
}

func LoginOrCreateAccount(nickname, password string) (int64, error) {
	return LoginOrCreateAccountContext(context.Background(), nickname, password)
}

// CreatePlayerForUID 为账号创建角色。编号先单独领走，角色行仍在统一事务内写入。
func CreatePlayerForUIDContext(parent context.Context, uid int64, name string) (*protocol.PlayerInfo, bool, error) {
	if err := ensureDB(); err != nil {
		return nil, false, err
	}
	name = strings.TrimSpace(name)
	if uid < 1 || name == "" {
		return nil, false, nil
	}

	// 创角要在连接池上插入。2000 人同时创角时，2 秒操作时限会在队尾被掐掉。
	ctx, cancel := burstContext(parent)
	defer cancel()

	// 先领号再进创角事务。领号单独提交，创角事务不再占着序列行锁。
	playerID, err := reservePlayerID(ctx)
	if err != nil {
		return nil, false, err
	}

	var (
		info    *protocol.PlayerInfo
		created bool
	)
	err = WithinTx(ctx, func(txCtx context.Context) error {
		var innerErr error
		info, created, innerErr = createPlayerInTx(txCtx, uid, name, playerID)
		return innerErr
	})
	return info, created, err
}

func CreatePlayerForUID(uid int64, name string) (*protocol.PlayerInfo, bool, error) {
	return CreatePlayerForUIDContext(context.Background(), uid, name)
}

// DeletePlayerContext 软删除角色，校验归属；已删除返回 ErrPlayerDeleted。
func DeletePlayerContext(parent context.Context, uid, playerID int64) error {
	if err := ensureDB(); err != nil {
		return err
	}
	if uid < 1 || playerID < 1 {
		return ErrPlayerNotFound
	}

	ctx, cancel := opContext(parent)
	defer cancel()

	return WithinTx(ctx, func(txCtx context.Context) error {
		return deletePlayerInTx(txCtx, uid, playerID)
	})
}

// DeletePlayer 是 DeletePlayerContext 的便捷入口。
func DeletePlayer(uid, playerID int64) error {
	return DeletePlayerContext(context.Background(), uid, playerID)
}
