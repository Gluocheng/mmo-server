package persistence

import (
	"context"
	"errors"
	"testing"

	"github.com/example/mmo-server/internal/persistence/model"
)

// TestLoginPasswordSnapshot 模拟校验与签发之间修改密码，以及旧缓存未能删除的情形。
func TestLoginPasswordSnapshot(t *testing.T) {
	tx := UseMemoryDBForTest(t)
	mr := UseRedisForTest(t)
	ctx := context.Background()
	verified, err := VerifyOrCreateLogin(ctx, "hero", "old-secret")
	if err != nil || verified.PasswordChangedAt != 0 || !mr.Exists(accountNicknameKey("hero")) {
		t.Fatal(verified, err)
	}
	hash, err := hashPassword("new-secret")
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Model(&model.Account{}).Where("uid = ?", verified.UID).Updates(map[string]any{"password": hash, "password_changed_at": 100}).Error; err != nil {
		t.Fatal(err)
	}
	if _, _, _, _, err := IssueLoginTokenPair(verified.UID, "pc", verified.PasswordChangedAt); !errors.Is(err, ErrInvalidPassword) {
		t.Fatal(err)
	}
	if _, err := LoginOrCreateAccount("hero", "old-secret"); !errors.Is(err, ErrInvalidPassword) {
		t.Fatal(err)
	}
	fresh, err := VerifyOrCreateLogin(ctx, "hero", "new-secret")
	if err != nil || fresh.PasswordChangedAt != 100 {
		t.Fatal(fresh, err)
	}
	if _, _, _, _, err := IssueLoginTokenPair(fresh.UID, "pc", fresh.PasswordChangedAt); err != nil {
		t.Fatal(err)
	}
}

// TestPasswordTokenVersion 覆盖旧格式兼容、版本校验和已消费令牌在改密前后的语义。
func TestPasswordTokenVersion(t *testing.T) {
	tx := UseMemoryDBForTest(t)
	mr := UseRedisForTest(t)
	if err := tx.Create(&model.Account{UID: 42, Nickname: "hero"}).Error; err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{accessTokenKey("legacy"), refreshTokenKey("legacy"), refreshTokenKey("unused")} {
		if err := mr.Set(key, "42|pc|1"); err != nil {
			t.Fatal(err)
		}
	}
	if uid, dev, err := VerifyAccessToken("legacy", "pc|1"); err != nil || uid != 42 || dev != "pc|1" {
		t.Fatal(uid, dev, err)
	}
	access, _, refresh, _, device, err := RotateTokenPairByRefreshToken("legacy")
	if err != nil || device != "pc|1" {
		t.Fatal(device, err)
	}
	if raw, err := mr.Get(accessTokenKey(access)); err != nil || raw != "v2|42|pc|1|0" {
		t.Fatal(raw, err)
	}
	if _, _, _, _, _, err := RotateTokenPairByRefreshToken("legacy"); !errors.Is(err, ErrRefreshTokenReplay) {
		t.Fatal(err)
	}
	if err := tx.Model(&model.Account{}).Where("uid=?", 42).Update("password_changed_at", 99).Error; err != nil {
		t.Fatal(err)
	}
	for _, value := range []string{"legacy", access} {
		if _, _, err := VerifyAccessToken(value, "pc|1"); !errors.Is(err, ErrAccessTokenInvalid) {
			t.Fatal(err)
		}
	}
	for _, value := range []string{"legacy", "unused", refresh, refresh} {
		if _, _, _, _, _, err := RotateTokenPairByRefreshToken(value); !errors.Is(err, ErrRefreshTokenInvalid) {
			t.Fatal(err)
		}
	}
	fresh, _, rt, _, err := IssueTokenPair(42, "pc")
	if err != nil {
		t.Fatal(err)
	}
	if raw, err := mr.Get(accessTokenKey(fresh)); err != nil || raw != "v2|42|pc|99" {
		t.Fatal(raw, err)
	}
	if uid, err := PeekRefreshTokenUID(rt); err != nil || uid != 42 {
		t.Fatal(uid, err)
	}
	next, _, nextRT, _, _, err := RotateTokenPairByRefreshToken(rt)
	if err != nil {
		t.Fatal(err)
	}
	if uid, _, err := VerifyAccessToken(next, "pc"); err != nil || uid != 42 {
		t.Fatal(uid, err)
	}
	if _, _, _, _, _, err := RotateTokenPairByRefreshToken(rt); !errors.Is(err, ErrRefreshTokenReplay) {
		t.Fatal(err)
	}
	if err := RevokeTokens(next, nextRT); err != nil {
		t.Fatal(err)
	}
	if mr.Exists(accessTokenKey(next)) || mr.Exists(refreshTokenKey(nextRT)) || peekUIDAt(context.Background(), accessTokenKey(fresh)) != 42 {
		t.Fatal("v2 token revoke")
	}
	if err := RevokeAllTokensForUID(42); err != nil || mr.Exists(accessTokenKey(fresh)) {
		t.Fatal(err)
	}
}
