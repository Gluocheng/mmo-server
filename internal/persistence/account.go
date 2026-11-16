package persistence

import (
	"context"

	"errors"

	"fmt"

	"strconv"

	clog "github.com/cherry-game/cherry/logger"

	"github.com/example/mmo-server/internal/persistence/model"

	"strings"

	"golang.org/x/crypto/bcrypt"

	"gorm.io/gorm"
)

var ErrInvalidPassword = errors.New("invalid password")

// bcryptCost 是新密码的哈希成本。默认 10 在 12 核上把 2000 人签发排到网关 20 秒超时。
// 9 大约快一倍。已有账号的哈希自带成本，校验不受这次调整影响。
const bcryptCost = 9

func accountNicknameKey(nickname string) string {

	return fmt.Sprintf("%s:account:nickname:%s", KeyPrefix(), strings.ToLower(nickname))

}

func hashPassword(password string) (string, error) {

	hashed, err := bcrypt.GenerateFromPassword([]byte(password), bcryptCost)

	if err != nil {

		return "", err

	}

	return string(hashed), nil

}

func verifyPassword(hashed, password string) bool {

	return bcrypt.CompareHashAndPassword([]byte(hashed), []byte(password)) == nil

}

func accountCacheValue(uid int64, passwordHash string) string {

	return strconv.FormatInt(uid, 10) + "|" + passwordHash

}

func parseAccountCacheValue(v string) (int64, string, bool) {

	parts := strings.SplitN(v, "|", 2)

	if len(parts) != 2 {

		return 0, "", false

	}

	uid, err := strconv.ParseInt(parts[0], 10, 64)

	if err != nil || uid < 1 {

		return 0, "", false

	}

	return uid, parts[1], true

}

func scheduleAccountCacheRefresh(ctx context.Context, nickname string, uid int64, passwordHash string) {
	if rdb == nil {
		return
	}

	cacheKey := accountNicknameKey(nickname)

	value := accountCacheValue(uid, passwordHash)

	AfterCommit(ctx, func(commitCtx context.Context) {

		if err := rdb.Set(commitCtx, cacheKey, value, CacheTTL()).Err(); err != nil {

			clog.Warnf("persistence: after commit account cache failed nickname=%s err=%v", nickname, err)

		}

	})

}

// findOrCreateAccountInTx 在事务内查号或建号。passwordHash 是调用方在事务外算好的哈希，
// 只在需要新建时使用；账号已存在时丢弃，改用库里已有的哈希校验。
func findOrCreateAccountInTx(ctx context.Context, nickname, password, passwordHash string) (int64, error) {

	var acc model.Account

	err := DBFromContext(ctx).WithContext(ctx).Where("nickname = ?", nickname).First(&acc).Error

	if err == nil {

		if !verifyPassword(acc.Password, password) {

			return 0, ErrInvalidPassword

		}

		scheduleAccountCacheRefresh(ctx, nickname, acc.UID, acc.Password)

		return acc.UID, nil

	}

	if err != gorm.ErrRecordNotFound {

		return 0, err

	}

	if passwordHash == "" {
		var hErr error
		passwordHash, hErr = hashPassword(password)
		if hErr != nil {
			return 0, hErr
		}
	}

	uid, err := nextUID()
	if err != nil {
		return 0, err
	}

	acc = model.Account{

		UID: uid,

		Nickname: nickname,

		Password: passwordHash,
	}

	if err = DBFromContext(ctx).WithContext(ctx).Create(&acc).Error; err != nil {

		var existed model.Account

		qErr := DBFromContext(ctx).WithContext(ctx).Where("nickname = ?", nickname).First(&existed).Error

		if qErr != nil {

			return 0, err

		}

		if !verifyPassword(existed.Password, password) {

			return 0, ErrInvalidPassword

		}

		acc = existed

	}

	scheduleAccountCacheRefresh(ctx, nickname, acc.UID, acc.Password)

	return acc.UID, nil

}

func FindOrCreateAccountContext(parent context.Context, nickname, password string) (int64, error) {
	return LoginOrCreateAccountContext(parent, nickname, password)
}

// FindOrCreateAccount 兼容入口，委托给 LoginOrCreateAccount。
func FindOrCreateAccount(nickname, password string) (int64, error) {
	return FindOrCreateAccountContext(context.Background(), nickname, password)
}
