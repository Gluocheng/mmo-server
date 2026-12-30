package actor

import (
	"testing"

	"github.com/cherry-game/cherry/net/parser/pomelo"
	"github.com/example/mmo-server/internal/code"
	"github.com/example/mmo-server/internal/persistence"
	"github.com/example/mmo-server/internal/sessionkey"
)

// TestSIDLoginBinding 已绑定的 SID 跨设备、跨账号登录均不能更改索引、设备配额或其他连接。
// 真实令牌轮换后仍能以原设备通过验证，另一 SID 继续正常使用。
func TestSIDLoginBinding(t *testing.T) {
	persistence.UseMemoryDBForTest(t)
	mr := persistence.UseRedisForTest(t)
	uid, err := persistence.LoginOrCreateAccount("binding-test", "isolated-password")
	if err != nil {
		t.Fatal(err)
	}
	a, _ := boundPipe(t, uid, "first")
	second, _ := boundPipe(t, uid, "second")
	other, _ := boundPipe(t, uid+1, "other")
	access, _, refresh, _, err := persistence.IssueTokenPair(uid, "first")
	if err != nil {
		t.Fatal(err)
	}
	a.Session().Set(sessionkey.AccessToken, access)
	a.Session().Set(sessionkey.RefreshToken, refresh)
	// 换绑拒绝必须早于任何 Redis 操作，包括脚本占位和旧设备删除。
	before := mr.CommandCount()
	for _, policy := range []string{policyKickOld, policyCoexist, policyDeviceLimit} {
		for _, next := range []struct {
			user   int64
			device string
		}{{uid, "third"}, {uid, "second"}, {uid + 1, "first"}, {uid + 1, "other"}} {
			if old, c := bindLogin(a, next.user, next.device, policy, 3); c != code.LoginFail || old != nil {
				t.Fatal("未登出换绑未被拒绝", policy, c)
			}
		}
	}
	if a.UID() != uid || a.Session().GetString(sessionkey.DeviceID) != "first" || a.Session().GetString(sessionkey.AccessToken) != access || a.Session().GetString(sessionkey.RefreshToken) != refresh {
		t.Fatal("拒绝换绑后原始会话被覆盖")
	}
	if mr.CommandCount() != before {
		t.Fatal("拒绝换绑时触碰了 Redis")
	}
	// 新 SID 仍可独立通过设备注册，再由原设备正常刷新。
	third, _ := boundPipe(t, 0, "new")
	if _, c := bindLogin(third, uid, "new", policyDeviceLimit, 3); c != code.OK || mr.CommandCount() <= before {
		t.Fatal("新连接无法通过正常注册", c)
	}
	next, _, _, _, device, err := persistence.RotateTokenPairByRefreshToken(refresh)
	if err != nil || device != "first" {
		t.Fatal("原设备正常刷新失败", err)
	}
	verified, _, err := persistence.VerifyAccessToken(next, device)
	if err != nil || verified != uid {
		t.Fatal("新凭据无效", err)
	}
	if old, c := bindLogin(a, verified, device, policyDeviceLimit, 3); old != nil || c != code.OK {
		t.Fatal("原设备重登影响其他连接", c)
	}
	for _, agent := range []*pomelo.Agent{a, second, other, third} {
		if found, ok := pomelo.GetAgentWithSID(agent.SID()); !ok || found != agent || agent.State() != pomelo.AgentWorking {
			t.Fatal("其他连接被改变")
		}
	}
	if current, _ := pomelo.GetAgentWithUID(uid); current != third {
		t.Fatal("旧 SID 夺回了另一设备的 UID 索引")
	}
	if current, _ := pomelo.GetAgentWithUID(uid + 1); current != other {
		t.Fatal("无关账号被重新绑定")
	}
}
