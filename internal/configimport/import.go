package configimport

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"strings"

	"github.com/example/mmo-server/gameconfig/pkg/schema"
	"github.com/example/mmo-server/internal/dbmigrate"
	"github.com/example/mmo-server/internal/dbschema"
	"gorm.io/driver/mysql"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// Result 区分本次写入和回执重试，只有提交及解锁均成功时可使用。
type Result struct {
	Version int64 `json:"cfg_version"`
	Skipped bool  `json:"skipped"`
}

// Import 在单独的配置库会话上核对绑定、获取外锁、复查绑定后才读写发布状态。
// 所有失败都原路退出，禁止换连接补写、重放或解锁。
func (b *Bundle) Import(ctx context.Context, p dbmigrate.Policy, dsn string) (result Result, err error) {
	r := p.Release()
	if err = p.CheckPackage(b.digest, b.Snapshot(r.Content.After.Version)); err != nil {
		return result, err
	}
	pool, err := p.OpenImportDB(ctx, dsn)
	if err != nil {
		return result, err
	}
	defer pool.Close()
	c, err := pool.Conn(ctx)
	if err != nil {
		return result, err
	}
	defer c.Close()
	if p.Auto() {
		// 开发保留原有自动建表，但也要重新确认没有受管元数据。
		if err = dbmigrate.CheckDevelopment(ctx, c); err != nil {
			return result, err
		}
		g, e := gorm.Open(mysql.New(mysql.Config{Conn: c}), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent), DisableAutomaticPing: true})
		if e != nil {
			return result, e
		}
		if err = dbschema.AutoMigrate(g.WithContext(ctx), schema.Models()...); err != nil {
			return result, err
		}
	} else {
		if err = dbmigrate.CheckBinding(ctx, c, r.Config, true); err != nil {
			return result, err
		}
		if err = dbmigrate.Acquire(ctx, c, r.Config.Database); err != nil {
			return result, err
		}
		defer func() {
			if e := dbmigrate.Unlock(c, r.Config.Database); e != nil {
				err = e
			}
		}()
		if err = dbmigrate.CheckBinding(ctx, c, r.Config, true); err != nil {
			return result, err
		}
		if err = dbmigrate.CheckImportSchema(ctx, c); err != nil {
			return result, err
		}
	}
	return b.replace(ctx, c, p)
}

// replace 原子地替换内容、版本和回执。已提交重试只读核对并结束事务。
func (b *Bundle) replace(ctx context.Context, c *sql.Conn, p dbmigrate.Policy) (Result, error) {
	var result Result
	tx, err := c.BeginTx(ctx, nil)
	if err != nil {
		return result, err
	}
	defer tx.Rollback()
	r := p.Release()
	before := r.Content.Before.Version
	if !p.Auto() {
		done, e := dbmigrate.ImportState(ctx, tx, r)
		if e != nil {
			return result, e
		}
		if done {
			return Result{Version: r.Content.After.Version, Skipped: true}, tx.Rollback()
		}
	} else {
		err = tx.QueryRowContext(ctx, "SELECT version FROM cfg_version WHERE id=1 FOR UPDATE").Scan(&before)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return result, err
		}
		if before < 0 || before == math.MaxInt64 {
			return result, fmt.Errorf("开发配表版本越界")
		}
	}
	for _, t := range b.tables {
		if err = t.replace(ctx, tx); err != nil {
			return result, err
		}
	}
	version := before + 1
	if before == 0 {
		_, err = tx.ExecContext(ctx, "INSERT INTO cfg_version (id,version,updated_at) VALUES (1,?,CURRENT_TIMESTAMP(3))", version)
	} else {
		var update sql.Result
		update, err = tx.ExecContext(ctx, "UPDATE cfg_version SET version=?,updated_at=CURRENT_TIMESTAMP(3) WHERE id=1 AND version=?", version, before)
		if err == nil {
			n, e := update.RowsAffected()
			if e != nil || n != 1 {
				return result, fmt.Errorf("配表版本发生并发变更")
			}
		}
	}
	if err != nil {
		return result, err
	}
	if !p.Auto() {
		if err = dbmigrate.RecordImport(ctx, tx, r); err != nil {
			return result, err
		}
	}
	if err = tx.Commit(); err != nil {
		return result, err
	}
	return Result{Version: version}, nil
}

// replace 表名与列名仅来自编译期模型。逐批绑定所有列，不触发 GORM 对 false 的默认值替换。
func (t table) replace(ctx context.Context, tx *sql.Tx) error {
	if _, err := tx.ExecContext(ctx, "DELETE FROM `"+t.name+"`"); err != nil {
		return err
	}
	prefix := "INSERT INTO `" + t.name + "` (`" + strings.Join(t.columns, "`,`") + "`) VALUES "
	unit := "(" + strings.Repeat("?,", len(t.columns)-1) + "?)"
	rows := t.rows
	for len(rows) > 0 {
		n := min(256, len(rows))
		args := make([]any, 0, n*len(t.columns))
		for _, row := range rows[:n] {
			args = append(args, row...)
		}
		if _, err := tx.ExecContext(ctx, prefix+strings.Repeat(unit+",", n-1)+unit, args...); err != nil {
			return err
		}
		rows = rows[n:]
	}
	return nil
}
