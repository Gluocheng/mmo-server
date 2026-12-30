package main

import (
	"testing"
	"time"
)

// blockedFinish 在一次失败或中断后重新启动正式作业，先确认无法越过放行门禁。
func (r *releaseRun) blockedFinish(t *testing.T, current string) {
	t.Helper()
	j := r.journal(t)
	step := j.Runs[r.id]
	if j.Active != r.id || j.Current != current || step.Ready || step.Finished || !step.Importing || step.Stage != "importing" {
		t.Fatal("导入失败或丢回执时错误放行")
	}
	r.run(t, "finish", 3, "state", "not_ready", "state", true)
}

// interruptReceipt 先挡住配置首表 DELETE，随后锁住末次玩家表复核。
// 只有独立读到已提交的本单回执且同一发布器停在玩家库复核时才终止它。
func (r *releaseRun) interruptReceipt(t *testing.T, imp *importJob) {
	t.Helper()
	releaseConfig := holdTables(t, r.c, "LOCK TABLES cfg_item READ")
	defer releaseConfig()
	cmd := r.command(t, "apply")
	must(t, cmd.Start())
	done := make(chan struct{})
	go func() { _ = cmd.Wait(); close(done) }()
	t.Cleanup(func() {
		select {
		case <-done:
		default:
			_ = cmd.Process.Kill()
			<-done
		}
	})
	cfg := *r.c
	cfg.user = imp.user
	waitForGate(t, &cfg, "cfg_item", done)
	releasePlayer := holdTables(t, r.p, "LOCK TABLES accounts WRITE")
	defer releasePlayer()
	releaseConfig()
	p := *r.p
	p.user = r.checks["player"].User
	waitForGate(t, &p, "accounts", done)
	imp.receipt(t)
	must(t, cmd.Process.Kill())
	select {
	case <-done:
	case <-time.After(8 * time.Second):
		t.Fatal("本轮发布器未退出")
	}
	if cmd.ProcessState == nil || cmd.ProcessState.Success() || cmd.ProcessState.Pid() != cmd.Process.Pid {
		t.Fatal("未确认发布器真实中断")
	}
	releasePlayer()
	t.Log("已独立读到新配置和事务回执，在玩家库末轮核验锁等待处中断本轮发布器")
}

// recoveryTests 演练真实新库发布、已到导入阶段的中断恢复、先前版本的兼容性门禁和同点双库恢复。
func (l *runtimeLab) recoveryTests(t *testing.T, b *releaseBuild, svc *services) {
	t.Run("DB-11C/empty", func(t *testing.T) {
		pair := newPair(t, l.newDB(t, "player"), l.newDB(t, "config"))
		first := pair.plan(t, b, nil, nil)
		first.begin(t)
		other := pair.plan(t, b, nil, nil)
		other.run(t, "begin", 4, "state", "release_busy", "state", true)
		first.ready(t, false)
		checkMetadata(t, pair.p, latestVersion("player"), "up")
		checkMetadata(t, pair.c, latestVersion("config"), "up")
		first.smoke(t, svc, false)
		first.finish(t)
		first.run(t, "apply", 3, "state", "release_finished", "release_id", true)
		// 空库建表后才可逐表授权；另用内容发布单执行首次导入。
		bundle := l.newImport(t, pair.c, pair.c.restricted(t, true), nil, false)
		next := pair.plan(t, b, bundle, nil)
		next.begin(t)
		next.ready(t, false)
		bundle.receipt(t)
		next.smoke(t, svc, true)
		next.finish(t)
	})
	pair := l.samplePair(t)
	u := pair.c.restricted(t, true)
	old := l.newImport(t, pair.c, u, nil, false)
	candidate := l.buildRelease(t, "previous")
	prior := pair.plan(t, candidate, old, nil)
	prior.begin(t)
	prior.ready(t, false)
	old.receipt(t)
	prior.smoke(t, svc, true)
	prior.finish(t)
	bundle := l.newImport(t, pair.c, u, old, true)
	r := pair.plan(t, b, bundle, nil)
	backup := r.begin(t)
	ok := t.Run("DB-11C/recover", func(t *testing.T) {
		// 阻断回执追加，必须已发出写配置命令，旧行、版本和回执保持完整。
		principal := "'" + u.User + "'@'%'"
		execSQL(t, pair.c.admin, "REVOKE INSERT ON "+pair.c.name+".mmo_config_imports FROM "+principal)
		begin := pair.c.mark(t)
		r.run(t, "apply", 5, "importing", "access_denied", "mysql", false)
		var updates, rollbacks int
		must(t, pair.c.admin.QueryRow(`SELECT SUM(command_type='Execute' AND argument LIKE 'UPDATE cfg_version SET version=%'),SUM(command_type='Query' AND argument='ROLLBACK')
 FROM mysql.general_log WHERE event_time>=? AND user_host LIKE ?`, begin, u.User+"[%").Scan(&updates, &rollbacks))
		if updates != 1 || rollbacks != 1 {
			t.Fatal("未命中回执追加前的配置升版和事务回滚")
		}
		for _, d := range []*database{pair.p, pair.c} {
			compare(t, backup.before[d.role], snapshotOf(t, d, false, false))
		}
		r.blockedFinish(t, prior.id)
		execSQL(t, pair.c.admin, "GRANT INSERT ON "+pair.c.name+".mmo_config_imports TO "+principal)
		r.interruptReceipt(t, bundle)
		r.blockedFinish(t, prior.id)
		r.ready(t, true)
		bundle.receipt(t)
		r.smoke(t, svc, true)
		r.finish(t)
	})
	if ok {
		t.Run("DB-11C/rollback", func(t *testing.T) {
			// 不同结构的真实制品即使携带兼容声明也不能接受旧目标。
			if candidate.image == b.image {
				t.Fatal("未形成独立回退制品")
			}
			bad := pair.plan(t, candidate, nil, bundle)
			bad.mode = "rollback"
			bad.compatible = false
			bad.run(t, "begin", 2, "artifact", "artifact_mismatch", "artifact", true)
			newer := l.buildRelease(t, "future", "player")
			mismatch := pair.plan(t, candidate, nil, bundle)
			mismatch.build = newer
			mismatch.mode = "rollback"
			mismatch.run(t, "begin", 2, "release", "target_mismatch", "player", true)
			rollback := pair.plan(t, candidate, nil, bundle)
			rollback.mode = "rollback"
			before := rollback.begin(t)
			rollback.ready(t, true)
			rollback.smoke(t, svc, true)
			rollback.finish(t)
			bundle.receipt(t)
			for _, d := range []*database{pair.p, pair.c} {
				compare(t, before.before[d.role], snapshotOf(t, d, false, false))
			}
			if rollback.journal(t).Previous != r.id {
				t.Fatal("未保留回退前成功记录")
			}
		})
		t.Run("DB-11C/handover", func(t *testing.T) {
			third := l.newImport(t, pair.c, u, bundle, false)
			a := pair.plan(t, b, third, nil)
			successor := pair.plan(t, candidate, nil, third)
			successor.mode = "rollback"
			a.checkHandover(t, svc, successor, third)
		})
	}
	t.Run("DB-11C/restore", func(t *testing.T) {
		restored := backup.restore(t, l.sandbox)
		verify := restored.plan(t, b, nil, old)
		verify.run(t, "preflight", 0, "inventory", "", "", true)
		verify.smoke(t, svc, true)
		count(t, restored.c.DB, "SELECT version FROM cfg_version WHERE id=1", 1)
		count(t, restored.c.DB, "SELECT COUNT(*) FROM mmo_config_imports", 1)
		count(t, restored.p.DB, "SELECT count FROM inventory_items WHERE item_id=1001 AND player_id=100009", 3)
	})
}
