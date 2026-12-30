package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"testing"
)

// samplePair 用独立 CLI 使两库达到正式目标，保留旧奖励并构造受背包容量约束的物品。
func (l *runtimeLab) samplePair(t *testing.T) *releasePair {
	t.Helper()
	p := l.migrated(t, "player", true)
	execSQL(t, p.DB, "INSERT INTO inventory_items(id,player_id,bag_type,slot,item_id,count,enhance_level) VALUES (1,100009,2,3,1001,3,0)")
	return newPair(t, p, l.migrated(t, "config", false))
}

// gmCluster 让正常启动和拒启共用签核绑定的二进制、本轮受限身份和隔离服务。
func (r *releaseRun) gmCluster(t *testing.T, svc *services) *cluster {
	t.Helper()
	if fileSum(t, r.build.executable("gm")) != r.build.image {
		t.Fatal("待冒烟制品发生改变")
	}
	return &cluster{owner: t, runtimeLab: r.build.runtimeLab, services: svc, p: r.p, c: r.c, env: r.env, release: r.doc,
		pu: map[string]credential{"gm-1": r.p.restrictedFor(t, "gm")}, cu: r.c.restricted(t, false), gmToken: token(16), addr: map[string]string{"gm-1": freeAddress(t)}}
}

// smoke 不提供管理员种子，避免把业务初始化混入回退的零写入断言。
func (r *releaseRun) smoke(t *testing.T, svc *services, hasItems bool) {
	t.Helper()
	x := r.gmCluster(t, svc)
	at := r.p.mark(t)
	gm := x.startNode(t, "gm-1", "")
	defer gm.stop(t)
	x.ready(t, gm)
	x.gmCall(t, "health")
	items := x.gmCall(t, "config/catalog").Items
	found := false
	for _, item := range items {
		if item.ID == 3001 && item.Name != "" {
			found = true
		}
	}
	if found != hasItems || !hasItems && len(items) != 0 {
		t.Fatal("GM 冒烟目录与内容计划不符")
	}
	gm.stop(t)
	for d, u := range map[*database]string{r.p: x.pu["gm-1"].User, r.c: x.cu.User} {
		reads, blocked := d.audit(t, u, at)
		if reads < 3 || blocked != 0 {
			t.Fatalf("GM 受限冒烟 %s 读取=%d 未核准=%d", d.role, reads, blocked)
		}
	}
	t.Logf("真实 GM %.12s 冒烟，目录 %d 行", r.build.image, len(items))
}

// upgradePair 将受管旧库按临时新版本前推。只对配置迁移身份撤销 DELETE，令其无法开始脏版本事务。
func (l *runtimeLab) upgradePair(t *testing.T, svc *services, both bool) {
	roles := []string{"player"}
	if both {
		roles = append(roles, "config")
	}
	build := l.buildRelease(t, "test-upgrade-"+strconv.FormatBool(both), roles...)
	pair := l.samplePair(t)
	bundle := l.newImport(t, pair.c, pair.c.restricted(t, true), nil, false)
	r := pair.plan(t, build, bundle, nil)
	r.begin(t)
	if both {
		u := pair.writers["config"]
		principal := "'" + u.User + "'@'%'"
		execSQL(t, pair.c.admin, "REVOKE DELETE ON "+pair.c.name+".* FROM "+principal)
		before := snapshotOf(t, pair.c, false, false)
		start := pair.p.mark(t)
		r.run(t, "apply", 5, "up_config", "database_error", "mysql", false)
		compare(t, before, snapshotOf(t, pair.c, false, false))
		count(t, pair.p.DB, "SELECT version FROM schema_migrations WHERE dirty=0", latestVersion("player")+1)
		count(t, pair.c.DB, "SELECT version FROM schema_migrations WHERE dirty=0", latestVersion("config"))
		count(t, pair.c.DB, "SELECT COUNT(*) FROM mmo_config_imports", 0)
		var attempts int
		must(t, pair.c.admin.QueryRow("SELECT COUNT(*) FROM mysql.general_log WHERE event_time>=? AND user_host LIKE ? AND argument='DELETE FROM `schema_migrations` LIMIT 1'", start, u.User+"[%").Scan(&attempts))
		if attempts != 1 {
			t.Fatal("配置库故障未命中版本表写入")
		}
		if _, writes := pair.c.audit(t, bundle.user, start); writes != 0 {
			t.Fatal("部分失败后导入器发生写入")
		}
		j := r.journal(t)
		if j.Active != r.id || j.Current != "" || j.Runs[r.id].Ready || j.Runs[r.id].Importing || j.Runs[r.id].Stage != "player_verified" {
			t.Fatal("部分失败后检查点错误")
		}
		r.run(t, "finish", 3, "state", "not_ready", "state", true)
		execSQL(t, pair.c.admin, "GRANT DELETE ON "+pair.c.name+".* TO "+principal)
		player := snapshotOf(t, pair.p, false, false)
		at := pair.p.mark(t)
		r.ready(t, false)
		compare(t, player, snapshotOf(t, pair.p, false, false))
		if _, writes := pair.p.audit(t, pair.writers["player"].User, at); writes != 0 {
			t.Fatal("恢复时再次迁移已经达标的业务库")
		}
	} else {
		before := snapshotOf(t, pair.c, false, false)
		r.ready(t, false)
		after := snapshotOf(t, pair.c, false, false)
		for _, key := range []string{"schema_migrations", "mmo_schema_history"} {
			if before[key] != after[key] {
				t.Fatal("独立目标却修改配置库版本")
			}
		}
	}
	bundle.receipt(t)
	r.smoke(t, svc, true)
	r.finish(t)
}

// changeTarget 在离线临时包修改单一规则，重新计算文件摘要及生产加载器的离线快照。
// 不修改真实库存去模拟目标包变化。
func (j *importJob) changeTarget(t *testing.T, kind string) {
	t.Helper()
	file, id, column, value := "item_tbitem.json", 1001, "bag_type", 1
	if kind == "capacity" {
		file, id, column, value = "bag_type_tbbagtype.json", 2, "slot_count", 3
	}
	if kind == "count" {
		column, value = "max_stack", 2
	}
	path := filepath.Join(j.data, file)
	raw, e := os.ReadFile(path)
	must(t, e)
	var data []map[string]any
	must(t, json.Unmarshal(raw, &data))
	changed := false
	for _, row := range data {
		if row["id"] == float64(id) && row[column] != float64(value) {
			row[column] = value
			changed = true
		}
	}
	if !changed {
		t.Fatal("目标包样本未改变")
	}
	saveJSON(t, j.data, file, data)
	files, e := os.ReadDir(j.data)
	must(t, e)
	sums := map[string]string{}
	for _, f := range files {
		sums[f.Name()] = fileSum(t, filepath.Join(j.data, f.Name()))
	}
	expected, e := json.Marshal(sums)
	must(t, e)
	c := limitedCommand(t, j.dir, "", j.cli, "-snapshot-version=1", "-data-dir="+j.data)
	out, e := c.Output()
	must(t, e)
	var plan struct {
		Hash  string `json:"package_sha256"`
		After map[string]any
	}
	must(t, json.Unmarshal(out, &plan))
	if plan.Hash != sumBytes(expected) || plan.After["version"] != float64(1) {
		t.Fatal("离线制品摘要与修改后的包不一致")
	}
	content := j.release["content"].(map[string]any)
	if content["package_sha256"] == plan.Hash {
		t.Fatal("目标包摘要未改变")
	}
	content["package_sha256"] = plan.Hash
	content["after"] = plan.After
}

// rejectBindings 同库、空库互换及同版异环境均应在第一库变更前被精确拒绝。
func (l *runtimeLab) rejectBindings(t *testing.T, b *releaseBuild) {
	for _, kind := range []string{"same", "swap", "environment", "writer", "capacity", "bag", "count"} {
		t.Run("DB-11B/"+kind, func(t *testing.T) {
			switch kind {
			case "capacity", "bag", "count":
				pair := l.samplePair(t)
				j := l.newImport(t, pair.c, pair.c.restricted(t, true), nil, false)
				j.changeTarget(t, kind)
				r := pair.plan(t, b, j, nil)
				r.run(t, "begin", 3, "inventory", "inventory_"+kind, "inventory_items.player_id=100009.item_id=1001", true)
				if _, e := os.Stat(filepath.Join(r.state, sumBytes([]byte(r.env))+".json")); !os.IsNotExist(e) {
					t.Fatal("背包冲突后生成成功记录或占用环境")
				}
				return
			case "environment":
				pair := l.samplePair(t)
				r := pair.plan(t, b, nil, nil)
				r.doc["env"] = "other-" + token(4)
				r.run(t, "begin", 2, "release", "release_identity", "release", true)
				return
			}
			pair := newPair(t, l.newDB(t, "player"), l.newDB(t, "config"))
			r := pair.plan(t, b, nil, nil)
			switch kind {
			case "same":
				r.doc["config"].(map[string]any)["database"] = pair.p.name
				r.run(t, "begin", 2, "release", "duplicate_binding", "release", true)
			case "swap":
				r.profile(t, "player-profile", pair.c, pair.checks["config"])
				r.profile(t, "config-profile", pair.p, pair.checks["player"])
				r.run(t, "begin", 2, "verify_player", "database_mismatch", "database", true)
			case "writer":
				r.begin(t)
				r.profile(t, "config-write", pair.p, pair.writers["player"])
				r.run(t, "apply", 2, "binding_config", "database_mismatch", "database", true)
				r.run(t, "finish", 3, "state", "not_ready", "state", true)
			}
		})
	}
}

// runRelease 仅从专用入口启动，四库对照与正式发布流程都必须执行成功。
func runRelease(t *testing.T, s *sandbox, cli string) {
	l := &runtimeLab{sandbox: s, migrate: cli, dir: t.TempDir()}
	l.checkDrift(t)
	l.buildPrograms(t, "./gameconfig/cmd/import")
	l.importer = l.executable("import")
	b := l.buildRelease(t, "current")
	l.rejectBindings(t, b)
	svc := newServices(t)
	t.Run("DB-11A/playerOnly", func(t *testing.T) { l.upgradePair(t, svc, false) })
	t.Run("DB-11A/partial", func(t *testing.T) { l.upgradePair(t, svc, true) })
	l.recoveryTests(t, b, svc)
}
