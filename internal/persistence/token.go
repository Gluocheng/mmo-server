package persistence

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/example/mmo-server/internal/gtime"
	"github.com/example/mmo-server/internal/persistence/model"
	"github.com/redis/go-redis/v9"
	"gorm.io/gorm"
)

func accessTokenKey(token string) string {
	return fmt.Sprintf("%s:access:%s", KeyPrefix(), token)
}

func refreshTokenKey(token string) string {
	return fmt.Sprintf("%s:refresh:%s", KeyPrefix(), token)
}

func refreshUsedKey(token string) string {
	return fmt.Sprintf("%s:refresh_used:%s", KeyPrefix(), token)
}

var ErrRefreshTokenReplay = errors.New("refresh token replay detected")
var ErrAccessTokenInvalid = errors.New("access token invalid")
var ErrRefreshTokenInvalid = errors.New("refresh token invalid")
var ErrDeviceMismatch = errors.New("token device mismatch")

func newToken() (string, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(raw), nil
}

// IssueTokenPairContext 为已确认身份的账号签发当前密码版本的令牌。
func IssueTokenPairContext(parent context.Context, uid int64, deviceID string) (string, int64, string, int64, error) {
	return issueTokenPairContext(parent, uid, deviceID, nil)
}

// IssueLoginTokenPair 仅接受密码校验时的版本，防止并发重置后为旧密码签发新版本令牌。
func IssueLoginTokenPair(uid int64, deviceID string, verifiedVersion int64) (string, int64, string, int64, error) {
	return issueTokenPairContext(context.Background(), uid, deviceID, &verifiedVersion)
}

// issueTokenPairContext 在写 Redis 前校验版本，之后即使发生重置也只会写入已经失效的旧版本。
func issueTokenPairContext(parent context.Context, uid int64, deviceID string, verifiedVersion *int64) (accessToken string, accessExpireAt int64, refreshToken string, refreshExpireAt int64, err error) {
	if err = Init(); err != nil {
		return "", 0, "", 0, err
	}
	if uid < 1 {
		return "", 0, "", 0, fmt.Errorf("uid invalid")
	}
	deviceID = strings.TrimSpace(deviceID)
	if deviceID == "" {
		return "", 0, "", 0, fmt.Errorf("device id empty")
	}

	ctx, cancel := opContext(parent)
	defer cancel()
	version, err := accountTokenVersion(ctx, uid)
	if err != nil {
		return "", 0, "", 0, err
	}
	if verifiedVersion != nil && *verifiedVersion != version {
		return "", 0, "", 0, ErrInvalidPassword
	}
	return issueTokenPairAtVersion(ctx, uid, deviceID, version)
}

func IssueTokenPair(uid int64, deviceID string) (accessToken string, accessExpireAt int64, refreshToken string, refreshExpireAt int64, err error) {
	return IssueTokenPairContext(context.Background(), uid, deviceID)
}

// accountTokenVersion 始终从账号表读版本，Redis 清理失败或昵称缓存过期都不能延长旧令牌的寿命。
func accountTokenVersion(ctx context.Context, uid int64) (int64, error) {
	var acc model.Account
	err := db.WithContext(ctx).Select("password_changed_at").Where("uid = ?", uid).Take(&acc).Error
	return acc.PasswordChangedAt, err
}

// verifiedToken 对账号不存在、格式错误和版本失效统一返回对应的无效令牌错误。
func verifiedToken(ctx context.Context, raw string, invalid error) (int64, string, int64, error) {
	uid, device, version, err := parseTokenValue(raw)
	if err != nil {
		return 0, "", 0, invalid
	}
	current, err := accountTokenVersion(ctx, uid)
	if errors.Is(err, gorm.ErrRecordNotFound) || (err == nil && current != version) {
		return 0, "", 0, invalid
	}
	return uid, device, version, err
}

func VerifyAccessTokenContext(parent context.Context, token, requestDeviceID string) (int64, string, error) {
	if err := Init(); err != nil {
		return 0, "", err
	}
	token = strings.TrimSpace(token)
	requestDeviceID = strings.TrimSpace(requestDeviceID)
	if token == "" {
		return 0, "", fmt.Errorf("token empty")
	}
	ctx, cancel := opContext(parent)
	defer cancel()
	raw, err := rdb.Get(ctx, accessTokenKey(token)).Result()
	if err == redis.Nil {
		return 0, "", ErrAccessTokenInvalid
	}
	if err != nil {
		return 0, "", err
	}
	uid, tokenDeviceID, _, err := verifiedToken(ctx, raw, ErrAccessTokenInvalid)
	if err != nil {
		return 0, "", err
	}
	if requestDeviceID != "" && requestDeviceID != tokenDeviceID {
		return 0, "", ErrDeviceMismatch
	}
	return uid, tokenDeviceID, nil
}

func VerifyAccessToken(token, requestDeviceID string) (int64, string, error) {
	return VerifyAccessTokenContext(context.Background(), token, requestDeviceID)
}

// PeekRefreshTokenUID 读取 refresh token 对应 uid，不消费该 token。
func PeekRefreshTokenUID(refreshToken string) (int64, error) {
	return PeekRefreshTokenUIDContext(context.Background(), refreshToken)
}

// PeekRefreshTokenUIDContext 读取 refresh token 对应 uid。
func PeekRefreshTokenUIDContext(parent context.Context, refreshToken string) (int64, error) {
	if err := Init(); err != nil {
		return 0, err
	}
	refreshToken = strings.TrimSpace(refreshToken)
	if refreshToken == "" {
		return 0, ErrRefreshTokenInvalid
	}
	if rdb == nil {
		return 0, fmt.Errorf("redis unavailable")
	}
	ctx, cancel := opContext(parent)
	defer cancel()
	raw, err := rdb.Get(ctx, refreshTokenKey(refreshToken)).Result()
	if err == redis.Nil {
		return 0, ErrRefreshTokenInvalid
	}
	if err != nil {
		return 0, err
	}
	// 登录服会先按此 UID 判断封禁，旧版本不可抢先返回封禁状态，仍应按无效凭证处理。
	uid, _, _, err := verifiedToken(ctx, raw, ErrRefreshTokenInvalid)
	if err != nil {
		return 0, err
	}
	return uid, nil
}

// 消费和写入重放标记必须原子完成。标记保留原版本，使改密后的重放也按无效令牌处理。
var consumeRefreshToken = redis.NewScript(`
if redis.call("GET", KEYS[1]) ~= ARGV[1] then return 0 end
redis.call("SET", KEYS[2], ARGV[1], "PX", ARGV[2])
redis.call("DEL", KEYS[1])
return 1
`)

// refreshUseError 区分过期、主动吊销与已消费的刷新令牌，兼容旧版的纯标记。
func refreshUseError(ctx context.Context, token string) error {
	raw, err := rdb.Get(ctx, refreshUsedKey(token)).Result()
	if err == redis.Nil {
		return ErrRefreshTokenInvalid
	}
	if err != nil {
		return err
	}
	if raw != "1" {
		if _, _, _, err := verifiedToken(ctx, raw, ErrRefreshTokenInvalid); err != nil {
			return err
		}
	}
	return ErrRefreshTokenReplay
}

// RotateTokenPairByRefreshTokenContext 先核验版本再消费，账号库故障时仍可用原令牌重试。
func RotateTokenPairByRefreshTokenContext(parent context.Context, refreshToken string) (accessToken string, accessExpireAt int64, newRefreshToken string, refreshExpireAt int64, deviceID string, err error) {
	if err = Init(); err != nil {
		return "", 0, "", 0, "", err
	}
	refreshToken = strings.TrimSpace(refreshToken)
	if refreshToken == "" {
		return "", 0, "", 0, "", fmt.Errorf("refresh token empty")
	}

	ctx, cancel := opContext(parent)
	defer cancel()
	raw, err := rdb.Get(ctx, refreshTokenKey(refreshToken)).Result()
	if err == redis.Nil {
		return "", 0, "", 0, "", refreshUseError(ctx, refreshToken)
	}
	if err != nil {
		return "", 0, "", 0, "", err
	}
	uid, deviceID, version, err := verifiedToken(ctx, raw, ErrRefreshTokenInvalid)
	if err != nil {
		return "", 0, "", 0, "", err
	}
	keys := []string{refreshTokenKey(refreshToken), refreshUsedKey(refreshToken)}
	consumed, err := consumeRefreshToken.Run(ctx, rdb, keys, raw, RefreshTTL().Milliseconds()).Int()
	if err != nil {
		return "", 0, "", 0, "", err
	}
	if consumed != 1 {
		return "", 0, "", 0, "", refreshUseError(ctx, refreshToken)
	}
	indexRemoveMembers(ctx, uid, refreshIndexMember(refreshToken))

	// 沿用原令牌版本，不能把已校验的旧凭证升级为此刻库内的新版本。
	accessToken, accessExpireAt, newRefreshToken, refreshExpireAt, err = issueTokenPairAtVersion(ctx, uid, deviceID, version)
	if err != nil {
		return "", 0, "", 0, "", err
	}
	return accessToken, accessExpireAt, newRefreshToken, refreshExpireAt, deviceID, nil
}

func RotateTokenPairByRefreshToken(refreshToken string) (accessToken string, accessExpireAt int64, newRefreshToken string, refreshExpireAt int64, deviceID string, err error) {
	return RotateTokenPairByRefreshTokenContext(context.Background(), refreshToken)
}

// issueTokenPairAtVersion 将同一个已验证版本写入访问和刷新令牌。
func issueTokenPairAtVersion(ctx context.Context, uid int64, deviceID string, version int64) (accessToken string, accessExpireAt int64, refreshToken string, refreshExpireAt int64, err error) {
	accessToken, err = newToken()
	if err != nil {
		return "", 0, "", 0, err
	}
	refreshToken, err = newToken()
	if err != nil {
		return "", 0, "", 0, err
	}
	accessExpireAt = gtime.Now().Add(AccessTTL()).Unix()
	refreshExpireAt = gtime.Now().Add(RefreshTTL()).Unix()
	tokenValue := fmt.Sprintf("v2|%d|%s|%d", uid, deviceID, version)
	if err := rdb.Set(ctx, accessTokenKey(accessToken), tokenValue, AccessTTL()).Err(); err != nil {
		return "", 0, "", 0, err
	}
	if err := rdb.Set(ctx, refreshTokenKey(refreshToken), tokenValue, RefreshTTL()).Err(); err != nil {
		_ = rdb.Del(ctx, accessTokenKey(accessToken)).Err()
		return "", 0, "", 0, err
	}
	if err := indexAddTokenPair(ctx, uid, accessToken, refreshToken); err != nil {
		_ = rdb.Del(ctx, accessTokenKey(accessToken), refreshTokenKey(refreshToken)).Err()
		return "", 0, "", 0, err
	}
	return accessToken, accessExpireAt, refreshToken, refreshExpireAt, nil
}

// parseTokenValue 旧格式默认版本零。设备编号允许含分隔符，版本仅从 v2 值的末段读取。
func parseTokenValue(raw string) (int64, string, int64, error) {
	body, v2 := strings.CutPrefix(raw, "v2|")
	id, device, ok := strings.Cut(body, "|")
	uid, err := strconv.ParseInt(id, 10, 64)
	if !ok || err != nil || uid < 1 {
		return 0, "", 0, ErrAccessTokenInvalid
	}
	var version int64
	if v2 {
		pos := strings.LastIndexByte(device, '|')
		if pos < 1 {
			return 0, "", 0, ErrAccessTokenInvalid
		}
		version, err = strconv.ParseInt(device[pos+1:], 10, 64)
		device = device[:pos]
	}
	device = strings.TrimSpace(device)
	if err != nil || version < 0 || device == "" {
		return 0, "", 0, ErrAccessTokenInvalid
	}
	return uid, device, version, nil
}

func RevokeTokensContext(parent context.Context, accessToken, refreshToken string) error {
	if err := Init(); err != nil {
		return err
	}
	accessToken = strings.TrimSpace(accessToken)
	refreshToken = strings.TrimSpace(refreshToken)
	if accessToken == "" && refreshToken == "" {
		return fmt.Errorf("token empty")
	}
	ctx, cancel := opContext(parent)
	defer cancel()
	uid := tokenUIDFromKeys(ctx, accessToken, refreshToken)
	keys := make([]string, 0, 2)
	if accessToken != "" {
		keys = append(keys, accessTokenKey(accessToken))
	}
	if refreshToken != "" {
		keys = append(keys, refreshTokenKey(refreshToken))
	}
	if err := rdb.Del(ctx, keys...).Err(); err != nil {
		return err
	}
	indexRemoveMembers(ctx, uid, accessIndexMember(accessToken), refreshIndexMember(refreshToken))
	return nil
}

func tokenUIDFromKeys(ctx context.Context, accessToken, refreshToken string) int64 {
	if accessToken != "" {
		if uid := peekUIDAt(ctx, accessTokenKey(accessToken)); uid > 0 {
			return uid
		}
	}
	if refreshToken != "" {
		return peekUIDAt(ctx, refreshTokenKey(refreshToken))
	}
	return 0
}

func peekUIDAt(ctx context.Context, key string) int64 {
	raw, err := rdb.Get(ctx, key).Result()
	if err != nil {
		return 0
	}
	uid, _, _, err := parseTokenValue(raw)
	if err != nil {
		return 0
	}
	return uid
}

func uidTokensKey(uid int64) string {
	return fmt.Sprintf("%s:tokens:uid:%d", KeyPrefix(), uid)
}

func accessIndexMember(token string) string {
	if token == "" {
		return ""
	}
	return "a:" + token
}

func refreshIndexMember(token string) string {
	if token == "" {
		return ""
	}
	return "r:" + token
}

func indexAddTokenPair(ctx context.Context, uid int64, accessToken, refreshToken string) error {
	if rdb == nil || uid < 1 {
		return nil
	}
	members := make([]any, 0, 2)
	if accessToken != "" {
		members = append(members, accessIndexMember(accessToken))
	}
	if refreshToken != "" {
		members = append(members, refreshIndexMember(refreshToken))
	}
	if len(members) == 0 {
		return nil
	}
	key := uidTokensKey(uid)
	if err := rdb.SAdd(ctx, key, members...).Err(); err != nil {
		return err
	}
	ttl := RefreshTTL()
	if ttl <= 0 {
		return nil
	}
	return rdb.Expire(ctx, key, ttl).Err()
}

func indexRemoveMembers(ctx context.Context, uid int64, members ...string) {
	if rdb == nil || uid < 1 {
		return
	}
	args := make([]any, 0, len(members))
	for _, m := range members {
		if m != "" {
			args = append(args, m)
		}
	}
	if len(args) == 0 {
		return
	}
	_ = rdb.SRem(ctx, uidTokensKey(uid), args...).Err()
}

// RevokeAllTokensForUID 删除该 uid 索引内全部 access/refresh（封号用）。
func RevokeAllTokensForUID(uid int64) error {
	return RevokeAllTokensForUIDContext(context.Background(), uid)
}

// RevokeAllTokensForUIDContext 按 uid 反向索引批量吊销令牌。
func RevokeAllTokensForUIDContext(parent context.Context, uid int64) error {
	if uid < 1 {
		return nil
	}
	if rdb == nil {
		if err := Init(); err != nil {
			return err
		}
	}
	if rdb == nil {
		return nil
	}
	ctx, cancel := opContext(parent)
	defer cancel()
	key := uidTokensKey(uid)
	members, err := rdb.SMembers(ctx, key).Result()
	if err != nil && !errors.Is(err, redis.Nil) {
		return err
	}
	delKeys := make([]string, 0, len(members)+1)
	for _, m := range members {
		switch {
		case strings.HasPrefix(m, "a:"):
			delKeys = append(delKeys, accessTokenKey(strings.TrimPrefix(m, "a:")))
		case strings.HasPrefix(m, "r:"):
			tok := strings.TrimPrefix(m, "r:")
			delKeys = append(delKeys, refreshTokenKey(tok), refreshUsedKey(tok))
		}
	}
	delKeys = append(delKeys, key)
	return rdb.Del(ctx, delKeys...).Err()
}

func RevokeTokens(accessToken, refreshToken string) error {
	return RevokeTokensContext(context.Background(), accessToken, refreshToken)
}
