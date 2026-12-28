package main

import (
	"context"
	"database/sql"
	"fmt"
	"maps"
	"os"
	"reflect"
	"time"

	"github.com/example/mmo-server/internal/configimport"
	"github.com/example/mmo-server/internal/dbmigrate"
	"github.com/example/mmo-server/internal/migrationjob"
)

type job struct {
	options
	*report
	ctx    context.Context
	r      dbmigrate.Release
	book   *journal
	step   *checkpoint
	bundle *configimport.Bundle
	policy dbmigrate.Policy
	dsn    string
	rules  map[int32]configimport.BagRule
	states map[string]dbmigrate.State
	after  bool
}

// execute 不自动启停服务。begin 先获得持久互斥，apply 成功只允许启动隔离于外部流量的服务。
func execute(o options, res *report) error {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()
	res.Stage = "release"
	raw, err := os.ReadFile(o.release)
	if err != nil {
		return reject(2, "file_unreadable", "release")
	}
	r, err := dbmigrate.ParseRelease(raw, os.Getenv("MMO_DEPLOY_ENV"))
	if err != nil {
		return err
	}
	res.Stage = "artifact"
	fp, err := verifyArtifact(o, r, raw)
	if err != nil {
		return err
	}
	j := job{options: o, report: res, ctx: ctx, r: r, step: &checkpoint{}, states: map[string]dbmigrate.State{}}
	if r.Content.Import {
		res.Stage = "package"
		if o.data == "" {
			return reject(2, "package_input", "data-dir")
		}
		b, e := configimport.Load(o.data)
		if e != nil {
			return reject(2, "package_input", "data-dir")
		}
		if b.PackageSHA256() != r.Content.PackageSHA256 {
			return reject(3, "package_digest", "content.package_sha256")
		}
		if !maps.Equal(b.Snapshot(r.Content.After.Version).Tables, r.Content.After.Tables) {
			return reject(3, "content_plan", "content.after")
		}
		j.bundle = b
		if o.action == "apply" && o.importer == "" {
			return reject(2, "profile_binding", "import-profile")
		}
	} else if o.importer != "" {
		return reject(2, "import_disabled", "import-profile")
	}
	if o.action == "preflight" {
		return j.check(false)
	}
	res.Stage = "state"
	book, lock, err := openJournal(o.state, r.Env)
	if err != nil {
		return err
	}
	defer lock.Close()
	j.book = book
	if o.handover != "" {
		res.Stage = "handover"
		return j.transfer(fp, hash(raw), func() error { return j.check(true) })
	}
	j.step, err = book.reserve(o, r, fp, hash(raw))
	if err != nil {
		return err
	}
	if o.action == "begin" {
		if err = j.check(false); err != nil {
			return err
		}
		return j.save("stopped_pending")
	}
	if o.action == "finish" {
		if err = j.check(true); err != nil {
			return err
		}
		j.step.Finished = true
		book.Previous, book.Current, book.Active = book.Current, r.ID, ""
		return j.save("finished")
	}
	// 重试开始即撤销上次的放行结果，任何中断都需重新验证。
	j.Player, j.Config = j.step.Player, j.step.Config
	j.step.Ready = false
	if err = j.save("checking"); err != nil {
		return err
	}
	if err = j.apply(); err != nil {
		return err
	}
	j.step.Ready = true
	if err = j.save("ready"); err != nil {
		return err
	}
	res.Ready = true
	return nil
}

// save 记录已经完成的校验点。恢复时重新读取两库，不按日志猜测数据库最终状态。
func (j *job) save(stage string) error {
	j.Stage = stage
	j.step.Stage = stage
	j.step.Player, j.step.Config = j.Player, j.Config
	return j.book.save()
}

// visit 每次只用单库授权，真实绑定与后续读取不换连接。预检不创建迁移驱动或元数据。
func (j *job) visit(role string, write bool, fn func(*sql.Conn) error) error {
	profile := j.player
	if role == "config" {
		profile = j.config
	}
	if write {
		profile = j.playerWrite
		if role == "config" {
			profile = j.configWrite
		}
	}
	db, e := dbmigrate.OpenProfile(profile, role, j.r, false)
	if e != nil {
		return e
	}
	defer db.Close()
	return j.bound(db, role, write, fn)
}

// bound 在任何第一库写入之前也要逐个验证所有写凭证对应的实际连接。
func (j *job) bound(db *sql.DB, role string, write bool, fn func(*sql.Conn) error) error {
	c, e := db.Conn(j.ctx)
	if e != nil {
		return e
	}
	defer c.Close()
	b, _ := j.r.Target(role)
	if e = dbmigrate.CheckBinding(j.ctx, c, b, write); e != nil {
		return e
	}
	if e = dbmigrate.CheckAvailable(j.ctx, c, b.Database); e != nil {
		return e
	}
	if fn == nil {
		return nil
	}
	return fn(c)
}

// atTarget 分别比较实际版本与本次两个目标，两个库无需拥有相同版号。
func atTarget(s dbmigrate.State, b dbmigrate.Binding) bool {
	return s.Kind == "managed" && !s.Dirty && s.Current == b.Version
}

// inspect 恢复导入时优先核对本单回执及后态，仅在版本仍为原值时接受完整前态。
func (j *job) inspect(role string, target bool) error {
	j.Stage = "verify_" + role
	return j.visit(role, false, func(c *sql.Conn) error {
		b, _ := j.r.Target(role)
		checkAfter := role == "config" && j.r.Content.Import && (j.step.Importing || target && j.after)
		s, e := dbmigrate.Inspect(j.ctx, c, j.r, role, checkAfter)
		if checkAfter && e != nil && !target && dbmigrate.Diagnose(e).Category == "content_version" {
			checkAfter = false
			s, e = dbmigrate.Inspect(j.ctx, c, j.r, role, false)
		}
		if e != nil {
			return e
		}
		if role == "config" {
			j.Config = s.Current
			j.after = checkAfter
		} else {
			j.Player = s.Current
		}
		j.states[role] = s
		if target || j.mode == "rollback" || j.step.Importing {
			if !atTarget(s, b) {
				return dbmigrate.InvalidState()
			}
		} else if s.Kind == "legacy" && j.baseline != role && j.baseline != "both" {
			return dbmigrate.InvalidState()
		}
		if role == "config" && (j.bundle == nil || checkAfter) && s.Kind != "empty" {
			clear(j.rules)
			return j.actualRules(c)
		}
		return nil
	})
}

// check 先确认双库，再以独立只读账号核对库存。只有停写后的快照才参与前后总量比较。
func (j *job) check(target bool) error {
	j.rules = map[int32]configimport.BagRule{}
	if j.bundle != nil {
		j.rules = j.bundle.BagRules()
	}
	if e := j.inspect("player", target); e != nil {
		return e
	}
	if e := j.inspect("config", target); e != nil {
		return e
	}
	j.Stage = "inventory"
	digest := hash(nil)
	if j.states["player"].Kind != "empty" {
		e := j.visit("player", false, func(c *sql.Conn) error {
			var err error
			digest, err = j.inventory(c)
			return err
		})
		if e != nil {
			return e
		}
	}
	if j.action == "apply" {
		if j.step.Inventory != "" && j.step.Inventory != digest {
			return reject(3, "inventory_totals", "inventory_items")
		}
		j.step.Inventory = digest
	}
	return nil
}

// writers 校验全部变更连接和导入计划。每个实际执行器还会在自己的锁内重验。
func (j *job) writers() error {
	for _, role := range []string{"player", "config"} {
		j.Stage = "binding_" + role
		if e := j.visit(role, true, nil); e != nil {
			return e
		}
	}
	if j.bundle == nil || j.after {
		return nil
	}
	j.Stage = "binding_import"
	p, dsn, e := dbmigrate.ReadImportPolicy(j.importer, j.release, j.r.Env)
	if e != nil {
		return e
	}
	if p.Auto() || !reflect.DeepEqual(p.Release(), j.r) {
		return reject(2, "release_changed", "release")
	}
	db, e := p.OpenImportDB(j.ctx, dsn)
	if e != nil {
		return e
	}
	defer db.Close()
	j.policy, j.dsn = p, dsn
	return j.bound(db, "config", true, nil)
}

// advance 复用 db-migrate 执行器。已达标的库只复核，不重复迁移或重复登记。
func (j *job) advance(role, name string) error {
	b, _ := j.r.Target(role)
	state := j.states[role]
	if !atTarget(state, b) {
		actions := []string{"up"}
		if state.Kind == "legacy" {
			actions = []string{"baseline", "up"}
		}
		for _, action := range actions {
			j.Stage = action + "_" + role
			var out migrationjob.Report
			e := migrationjob.Execute(j.ctx, migrationjob.Request{Action: action, Role: role, Profile: name}, j.r, b, &out)
			if e != nil {
				return e
			}
		}
	}
	if e := j.inspect(role, true); e != nil {
		return e
	}
	return j.save(role + "_verified")
}

// apply 升级与导入分段进行。导入意图先落盘，提交结果丢失时原单恢复只验证正确后态。
func (j *job) apply() error {
	if e := j.check(j.step.Predecessor != ""); e != nil {
		return e
	}
	if j.mode == "rollback" || j.step.Predecessor != "" {
		return j.check(true)
	}
	if e := j.writers(); e != nil {
		return e
	}
	if e := j.save("verified"); e != nil {
		return e
	}
	if !j.step.Importing {
		if e := j.advance("player", j.playerWrite); e != nil {
			return e
		}
		if e := j.advance("config", j.configWrite); e != nil {
			return e
		}
		if e := j.check(true); e != nil {
			return e
		}
	}
	if j.bundle != nil && !j.after {
		j.step.Importing = true
		if e := j.save("importing"); e != nil {
			return e
		}
		if _, e := j.bundle.Import(j.ctx, j.policy, j.dsn); e != nil {
			return e
		}
	}
	return j.check(true)
}

// reject 只接受代码中的固定类别和可信对象标识。
func reject(code int, category, object string) error {
	return dbmigrate.Refusal(code, category, object, fmt.Sprintf("发布拒绝 %s", category))
}
