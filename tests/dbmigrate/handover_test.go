package main

import (
	"path/filepath"
	"testing"
)

// checkHandover 在同一个临时状态目录中恢复已提交导入但真实 GM 未能启动的发布。
// 签核由测试夹具生成，交接、重试、回退均走独立的正式发布器进程。
func (a *releaseRun) checkHandover(t *testing.T, svc *services, b *releaseRun, imported *importJob) {
	t.Helper()
	if a.state != b.state || a.build.image == b.build.image || a.id == b.id {
		t.Fatal("交接必须共用状态目录且使用不同的发布单和制品")
	}
	previous := a.begin(t)
	initial := a.journal(t)
	if initial.Current == "" || initial.Previous == "" || initial.Current == initial.Previous {
		t.Fatal("交接前缺少两个有效的历史成功指针")
	}
	a.ready(t, false)
	imported.receipt(t)
	state := filepath.Join(a.state, sumBytes([]byte(a.env))+".json")
	readyHash := fileSum(t, state)
	old := a.journal(t).Runs[a.id]
	if old.Fingerprint == "" || old.Target == "" || old.Successor != "" || old.Release != fileSum(t, filepath.Join(a.dir, "release.json")) {
		t.Fatal("待交接记录缺少原始发布证据")
	}
	unmodified := func(want string) {
		t.Helper()
		if fileSum(t, state) != want {
			t.Fatal("拒绝或未完成切换时发布记录被改写")
		}
	}
	// 真实发起 GM 启动并验证进程拒启，错误地址仍然只指向隔离 NATS。
	x := a.gmCluster(t, svc)
	x.gmUser, x.gmPass = "seed"+token(4), token(14)
	x.deniedNode(t, "badNATS", "gm-1", "gm nats 地址无效")
	unmodified(readyHash)
	start := a.c.mark(t)
	player, config := snapshotOf(t, a.p, false, false), snapshotOf(t, a.c, false, false)
	b.run(t, "begin", 4, "state", "release_busy", "state", true)
	unmodified(readyHash)
	digest := fileSum(t, filepath.Join(b.dir, "release.json"))
	approval := map[string]any{
		"env": a.env, "from_release_id": a.id, "from_fingerprint": old.Fingerprint,
		"to_release_id": b.id, "to_release_sha256": digest, "to_image_sha256": b.build.image,
		"approved": false, "stopped": true, "recovery_evidence": previous.point + "#" + old.Evidence,
	}
	b.handover = saveJSON(t, b.dir, "handover.json", approval)
	b.run(t, "begin", 2, "handover", "handover_invalid", "handover", true)
	unmodified(readyHash)
	approval["approved"], approval["from_fingerprint"] = true, sumBytes([]byte(old.Fingerprint))
	b.handover = saveJSON(t, b.dir, "handover.json", approval)
	b.run(t, "begin", 3, "handover", "handover_mismatch", "state", true)
	unmodified(readyHash)
	approval["from_fingerprint"] = old.Fingerprint
	b.handover = saveJSON(t, b.dir, "handover.json", approval)
	approved := fileSum(t, b.handover)
	b.run(t, "begin", 0, "stopped_pending", "", "", true)
	// 仅允许原单的交接字段发生变化，继任单不得继承原单的备份或放行状态。
	archived := old
	archived.Ready, archived.Stage, archived.Successor, archived.Handover = false, "superseded", b.id, approved
	checkPending := func() {
		t.Helper()
		j := b.journal(t)
		next := j.Runs[b.id]
		if j.Active != b.id || j.Current != initial.Current || j.Previous != initial.Previous ||
			j.Runs[a.id] != archived || next.Predecessor != a.id || next.Target != old.Target ||
			next.Handover != approved || next.Release != digest || next.Finished || next.Importing {
			t.Fatal("交接未完整保留旧单、目标绑定或提前切换了成功指针")
		}
	}
	checkPending()
	next := b.journal(t).Runs[b.id]
	if next.Stage != "stopped_pending" || next.Evidence != "" || next.Ready {
		t.Fatal("继任单错误继承原单备份或放行状态")
	}
	switched := fileSum(t, state)
	a.run(t, "apply", 4, "state", "release_busy", "state", true)
	unmodified(switched)
	b.backup(t)
	b.ready(t, true)
	b.smoke(t, svc, true)
	checkPending()
	b.finish(t)
	finished := fileSum(t, state)
	a.run(t, "apply", 3, "state", "release_finished", "release_id", true)
	unmodified(finished)
	if b.journal(t).Runs[a.id] != archived {
		t.Fatal("继任完成后原单证据丢失")
	}
	// 只读回退不允许调用导入身份，连握手也计算在内。
	var calls int
	must(t, a.c.admin.QueryRow(`SELECT COUNT(*) FROM mysql.general_log
 WHERE event_time>=? AND (user_host LIKE ? OR (command_type='Connect' AND argument LIKE ?))`,
		start, imported.user+"[%", imported.user+"@%").Scan(&calls))
	if calls != 0 {
		t.Fatal("恢复阶段使用了原导入身份")
	}
	compare(t, player, snapshotOf(t, a.p, false, false))
	compare(t, config, snapshotOf(t, a.c, false, false))
	imported.receipt(t)
	t.Log("同目录签核接管后原单不可重放，冒烟后才切换成功指针，双库未写入且导入身份零调用")
}
