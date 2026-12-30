package main

import "testing"

// TestOpsGameplay 单独复跑背包、礼包码和活动开关，避免反复启动无关的会话回归。
func TestOpsGameplay(t *testing.T) {
	g := startGM(t, newOpsCluster(t, opsRuntime(t, true, true), true, "season"+token(6)))
	g.gameplay(t)
}

// gameplay 放在旧邮件验收之后，避免背包 pending 用例的单发和库存并发的百个账号污染旧邮件计数。
func (g *opsGM) gameplay(t *testing.T) {
	t.Run("OPS-01", func(t *testing.T) { t.Run("preview", g.bagPreview) })
	t.Run("OPS-02", func(t *testing.T) { t.Run("actor", g.bagActor) })
	t.Run("OPS-03", func(t *testing.T) { t.Run("replay", g.bagReplay) })
	t.Run("OPS-10", func(t *testing.T) {
		t.Run("gift", g.gift)
		t.Run("collision", g.giftCollision)
		t.Run("redeem", g.giftRedeem)
		t.Run("invalid", g.giftInvalid)
		t.Run("stock", g.giftStock)
	})
	t.Run("OPS-11", func(t *testing.T) { t.Run("switch", g.switches) })
}

// TestOpsFull 各场景使用同一套真实服务，最后管理员保护放在所有需要管理写的场景之后。
func TestOpsFull(t *testing.T) {
	g := startGM(t, newOpsCluster(t, opsRuntime(t, true, true), true, "season"+token(6)))
	// 两个登录进程使用不同的受限数据库身份，便于从独立审计连接验证确实走过两端。
	g.pu["login-2"] = g.p.restrictedFor(t, "login")
	g.secrets = append(g.secrets, g.pu["login-2"].Pass)
	g.boot(t, "login-2")
	t.Run("OPS-08", g.sessionCases)
	t.Run("OPS-09", func(t *testing.T) {
		for _, policy := range []string{"kick_old", "device_limit"} {
			t.Run(policy, func(t *testing.T) { g.deviceLifecycle(t, policy) })
		}
		t.Run("pagination", g.pagination)
		t.Run("permissions", g.customAccess)
		t.Run("outage", g.deviceOutage)
		g.bindingChecks(t)
	})
	t.Run("OPS-04", g.writeFailures)
	t.Run("OPS-05", func(t *testing.T) {
		t.Run("rename", g.renameOffline)
		t.Run("online", g.renameOnline)
	})
	t.Run("OPS-06", func(t *testing.T) {
		t.Run("restore", g.restore)
		t.Run("banned", g.restoreBanned)
	})
	t.Run("OPS-07", func(t *testing.T) {
		t.Run("reset", g.reset)
		g.resetChecks(t)
	})
	t.Run("OPS-13", func(t *testing.T) {
		t.Run("mail", g.mail)
		t.Run("legacy", g.legacy)
	})
	g.gameplay(t)
	// 并发保护可能使本轮初始管理员被禁用，放在全部依赖此身份的场景之后。
	t.Run("OPS-12", func(t *testing.T) {
		t.Run("context", g.contextMatrix)
		t.Run("game", g.gameAccess)
		t.Run("matrix", g.roleMatrix)
		g.authChecks(t)
		t.Run("lastAdmin", g.lastAdmin)
	})
}
