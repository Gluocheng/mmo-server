// Package migrationjob 实现单库命令及发布编排共用的锁内检查和逐版迁移。
package migrationjob

import (
	"context"
	"database/sql"
	"errors"

	"github.com/example/mmo-server/internal/dbmigrate"
	"github.com/example/mmo-server/migrations"
	"github.com/golang-migrate/migrate/v4"
	"github.com/golang-migrate/migrate/v4/database"
	"github.com/golang-migrate/migrate/v4/database/mysql"
	"github.com/golang-migrate/migrate/v4/source/iofs"
)

// Request 每次只指定一份单库凭据。基线永远只登记 1。
type Request struct{ Action, Role, Profile, Against, Content string }

// Report 保存可安全交给发布器的单库实测状态。
type Report struct {
	dbmigrate.State
	dbmigrate.Diagnostic
	Action   string `json:"action,omitempty"`
	Stage    string `json:"stage"`
	Role     string `json:"db,omitempty"`
	Env      string `json:"env,omitempty"`
	ID       string `json:"release_id,omitempty"`
	Server   string `json:"server_uuid,omitempty"`
	Database string `json:"database,omitempty"`
	Target   int    `json:"target"`
	Pending  []int  `json:"pending"`
	History  string `json:"history"`
}

// Accepts 限制未登记库唯一的写入口；核验基准不能互换。
func (o Request) Accepts(s dbmigrate.State, target int) bool {
	switch o.Action {
	case "baseline":
		return s.Kind == "legacy"
	case "up":
		return s.Kind == "empty" || s.Kind == "managed" && s.Current <= target
	case "verify":
		switch o.Against {
		case "baseline":
			return s.Kind == "legacy"
		case "current":
			return s.Kind == "empty" || s.Kind == "managed" && s.Current <= target
		case "target":
			return s.Kind == "managed" && s.Current == target
		}
	}
	return o.Action == "status"
}

// Diagnose 迁移驱动把原始错误和整段 SQL 放在一起，只提取底层错误做分类。
func Diagnose(err error) dbmigrate.Diagnostic {
	var value database.Error
	var ptr *database.Error
	switch {
	case errors.As(err, &value) && value.OrigErr != nil:
		err = value.OrigErr
	case errors.As(err, &ptr) && ptr.OrigErr != nil:
		err = ptr.OrigErr
	}
	return dbmigrate.Diagnose(err)
}

// Execute 专用池只借出一个会话。锁内复查通过前绝不初始化会建表的驱动。
func Execute(ctx context.Context, o Request, r dbmigrate.Release, b dbmigrate.Binding, res *Report) (err error) {
	binding, targetErr := r.Target(o.Role)
	if targetErr != nil || b != binding {
		return dbmigrate.InvalidState()
	}
	res.Target = b.Version
	write := o.Action == "up" || o.Action == "baseline"
	res.Stage = "profile"
	db, err := dbmigrate.OpenProfile(o.Profile, o.Role, r, write)
	if err != nil {
		return err
	}
	defer db.Close()
	res.Stage = "connect"
	c, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	var locked bool
	var m *migrate.Migrate
	defer func() {
		// 必须先在原会话解锁；Migrate.Close 会关闭底层连接，专用池最后销毁。
		if locked {
			if e := dbmigrate.Unlock(c, b.Database); e != nil {
				res.Stage = "unlock"
				err = e
			}
		}
		if m != nil {
			srcErr, dbErr := m.Close()
			if err == nil {
				err = errors.Join(srcErr, dbErr)
			}
		} else if e := c.Close(); err == nil {
			err = e
		}
	}()
	res.Stage = "binding"
	if err = dbmigrate.CheckBinding(ctx, c, b, write); err != nil {
		return err
	}
	// 只有真实连接匹配后才向发布编排返回已验证的绑定。
	res.Server, res.Database = b.ServerUUID, b.Database
	if write {
		// 优先报告锁占用，避免把正在执行的 DDL 误报为损坏的历史。
		res.Stage = "lock"
		if err = dbmigrate.CheckAvailable(ctx, c, b.Database); err != nil {
			return err
		}
	}
	res.Stage = "preflight"
	if err = inspect(ctx, c, o, r, res); err != nil || !write {
		return err
	}
	res.Stage = "lock"
	if err = dbmigrate.Acquire(ctx, c, b.Database); err != nil {
		return err
	}
	locked = true
	res.Stage = "locked-binding"
	if err = dbmigrate.CheckBinding(ctx, c, b, true); err != nil {
		return err
	}
	res.Stage = "locked-preflight"
	if err = inspect(ctx, c, o, r, res); err != nil {
		return err
	}
	if res.Current == b.Version {
		return nil
	}

	versions, err := dbmigrate.Catalog(o.Role)
	if err != nil {
		return err
	}
	res.Stage = "metadata"
	// 驱动初始化本身就可能建表，出错时不能沿用写入前的空库或清洁状态。
	defer func() {
		if err != nil {
			res.State = dbmigrate.State{Kind: "unknown"}
			res.History = "unknown"
		}
	}()
	source, err := iofs.New(migrations.Files, o.Role)
	if err != nil {
		return err
	}
	driver, err := mysql.WithConnection(ctx, c, &mysql.Config{DatabaseName: b.Database, NoLock: true})
	if err != nil {
		source.Close()
		return err
	}
	m, err = migrate.NewWithInstance("iofs", source, "mysql", driver)
	if err != nil {
		source.Close()
		return err
	}
	if res.Current == 0 {
		if err = createMetadata(ctx, c, o.Role); err != nil {
			return err
		}
	}
	for _, v := range versions[res.Current:] {
		res.Stage = o.Action
		res.History = "unknown"
		if o.Action == "baseline" {
			// Force 只出现在已验真的存量库，固定登记 V1，不接受外部版本号。
			err = m.Force(1)
		} else {
			err = m.Steps(1)
		}
		if err != nil {
			return err
		}
		res.Stage = "postcheck"
		if err = dbmigrate.FinishStep(ctx, c, r, v, o.Action); err != nil {
			return err
		}
		res.State = dbmigrate.State{Kind: "managed", Current: v.Version}
		res.History = "matched"
		if o.Action == "baseline" {
			break
		}
	}
	return nil
}

// inspect 只读核验结构、历史及所选快照，并将状态与动作前提分开报告。
func inspect(ctx context.Context, c *sql.Conn, o Request, r dbmigrate.Release, res *Report) error {
	var err error
	res.State, err = dbmigrate.Inspect(ctx, c, r, o.Role, o.Content == "after")
	res.History = res.State.HistoryState()
	if err != nil {
		return err
	}
	if !o.Accepts(res.State, res.Target) {
		return dbmigrate.InvalidState()
	}
	return nil
}

// createMetadata 版本表由驱动管理，业务库不创建配置导入回执表。
func createMetadata(ctx context.Context, c *sql.Conn, role string) error {
	files := []string{"history.sql"}
	if role == "config" {
		files = append(files, "imports.sql")
	}
	for _, name := range files {
		body, err := migrations.Files.ReadFile("metadata/" + name)
		if err != nil {
			return err
		}
		if _, err = c.ExecContext(ctx, string(body)); err != nil {
			return err
		}
	}
	return nil
}
