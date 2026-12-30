package actor

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/example/mmo-server/internal/code"
	"github.com/example/mmo-server/internal/persistence"
	"github.com/example/mmo-server/internal/persistence/model"
	"github.com/example/mmo-server/internal/protocol"
)

// TestLoginCredentialVersion 校验密码工人传递的版本、刷新重放与改密后的登录服业务码。
func TestLoginCredentialVersion(t *testing.T) {
	tx := persistence.UseMemoryDBForTest(t)
	persistence.UseRedisForTest(t)
	pwd := new(ActorPwdWorker)
	session := new(ActorSessionWorker)
	req := &protocol.IssueTokenRequest{Nickname: "versioned", Password: "login-secret", DeviceId: "pc"}
	raw, c := pwd.hashAccount(req)
	var verified persistence.VerifiedLogin
	if c != code.OK || json.Unmarshal(raw.GetValue(), &verified) != nil || verified.UID <= 0 || verified.PasswordChangedAt != 0 {
		t.Fatal(c)
	}
	access, _, refresh, _, err := persistence.IssueLoginTokenPair(verified.UID, req.DeviceId, verified.PasswordChangedAt)
	if err != nil {
		t.Fatal(err)
	}
	login := &protocol.TokenLoginRequest{AccessToken: access, ServerId: 1, DeviceId: req.DeviceId}
	if out, c := session.authToken(login); c != code.OK || out.GetUid() != verified.UID {
		t.Fatal(c)
	}
	rotate := &protocol.RefreshTokenRequest{RefreshToken: refresh}
	pair, c := session.refreshToken(rotate)
	if c != code.OK || pair.GetRefreshToken() == "" {
		t.Fatal(c)
	}
	if _, c := session.refreshToken(rotate); c != code.RefreshTokenReplay {
		t.Fatal(c)
	}
	// 模拟改密与封禁并发发生，旧令牌不能借封禁分支探测当前账号状态。
	if err := tx.Model(&model.Account{}).Where("uid = ?", verified.UID).Updates(map[string]any{"password_changed_at": 123, "banned": true}).Error; err != nil {
		t.Fatal(err)
	}
	if _, _, _, _, err := persistence.IssueLoginTokenPair(verified.UID, req.DeviceId, verified.PasswordChangedAt); !errors.Is(err, persistence.ErrInvalidPassword) {
		t.Fatal(err)
	}
	if _, c := session.authToken(login); c != code.AccessTokenInvalid {
		t.Fatal(c)
	}
	if _, c := session.refreshToken(rotate); c != code.RefreshTokenInvalid {
		t.Fatal(c)
	}
	if _, c := session.refreshToken(&protocol.RefreshTokenRequest{RefreshToken: pair.RefreshToken}); c != code.RefreshTokenInvalid {
		t.Fatal(c)
	}
}
