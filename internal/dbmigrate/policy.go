package dbmigrate

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"sync/atomic"
	"time"

	"github.com/go-sql-driver/mysql"
)

// Policy 在进程启动时冻结模式与发布单。零值不允许自动建表。
type Policy struct {
	auto    bool
	release Release
	// 多个连接（包括重连）共享首次握手锁定的开发玩家库身份。
	player *atomic.Pointer[Binding]
}

// ResolvePolicy 默认版本化，只有显式开发模式且不存在相冲突的作业参数时才开放自动迁移。
func ResolvePolicy(env, mode, deploy, releaseFile string) (Policy, error) {
	switch mode {
	case "auto":
		if env != "mmo-dev" || (deploy != "" && deploy != env) || releaseFile != "" {
			return Policy{}, invalid("schema_mode", "mysql.schema_mode", "仅开发环境可显式启用 auto，禁止同时指定发布单")
		}
		return Policy{auto: true, player: new(atomic.Pointer[Binding])}, nil
	case "", "versioned":
		if env == "" || env != deploy || releaseFile == "" {
			return Policy{}, invalid("release_identity", "release", "缺少发布单或部署环境与 profile 不符")
		}
		r, err := ReadRelease(releaseFile, deploy)
		if err != nil {
			return Policy{}, err
		}
		return Policy{release: r}, nil
	default:
		return Policy{}, invalid("schema_mode", "mysql.schema_mode", "未知数据库结构模式")
	}
}

// Auto 表示可在通过开发库检查的连接上执行原有建表函数。
func (p Policy) Auto() bool { return p.auto }

// Release 返回已经验证的版本化发布单。
func (p Policy) Release() Release { return p.release }

// CheckDevelopment 在任何自动建表之前主动查询保留表。只有明确的表不存在才可继续，
// 无权读取的表可能被 information_schema 隐藏，不能把权限不足解释为不存在。
func CheckDevelopment(ctx context.Context, c *sql.Conn) error {
	for _, name := range []string{"schema_migrations", "mmo_schema_history", "mmo_config_imports"} {
		rows, err := c.QueryContext(ctx, "SELECT 1 FROM `"+name+"` LIMIT 0")
		if err == nil {
			rows.Close()
			return mismatch("managed_database", name, "检测到迁移元数据，禁止自动建表")
		}
		var server *mysql.MySQLError
		if !errors.As(err, &server) || server.Number != 1146 {
			return refused(5, "metadata_visibility", name, "无法确认开发库是否受管")
		}
	}
	return nil
}

// OpenNodePool 为每次新建物理连接（包括重连）安装只读检查，首次建连失败时不返回池。
func (p Policy) OpenNodePool(ctx context.Context, role, dsn string) (*sql.DB, error) {
	if role != "player" && role != "config" {
		return nil, invalid("db_role", "db", "未知库角色")
	}
	var b Binding
	var err error
	if p.auto {
		cfg, e := mysql.ParseDSN(dsn)
		if e != nil || cfg.DBName == "" {
			return nil, invalid("dsn", "mysql", "开发库连接参数错误")
		}
		b.Database = cfg.DBName
	} else {
		if p.release.Env == "" {
			return nil, invalid("release_identity", "release", "未载入发布单")
		}
		b, err = p.release.Target(role)
		if err != nil {
			return nil, err
		}
	}
	cfg, err := mysqlConfig(dsn, b.Database, false)
	if err != nil {
		return nil, err
	}
	connector, err := mysql.NewConnector(cfg)
	if err != nil {
		return nil, invalid("dsn", "mysql", "连接配置无效")
	}
	pool := sql.OpenDB(checkedConnector{connector, func(ctx context.Context, c *sql.Conn) error {
		if p.auto {
			if role == "player" {
				if err := p.pinPlayer(ctx, c, b.Database); err != nil {
					return err
				}
				return CheckDevelopment(ctx, c)
			}
			// 开发库没有发布绑定，仍须在探测保留表前检查会话。
			var auto bool
			if err := c.QueryRowContext(ctx, "SELECT @@session.autocommit").Scan(&auto); err != nil {
				return err
			}
			if !auto {
				return invalid("autocommit", "session.autocommit", "开发连接必须启用 autocommit=1")
			}
			return CheckDevelopment(ctx, c)
		}
		if e := checkSession(ctx, c, b, role == "player", true); e != nil {
			return e
		}
		return VerifyHead(ctx, c, role)
	}})
	if err = pool.PingContext(ctx); err != nil {
		pool.Close()
		return nil, safeFailure(err)
	}
	return pool, nil
}

// safeFailure 避免池重连或初始化时上层日志包含底层 SQL 和凭证。
func safeFailure(err error) error { return &failure{Diagnose(err)} }

type checkedConnector struct {
	driver.Connector
	check func(context.Context, *sql.Conn) error
}

// Connect 验真与后续使用必须是同一条物理连接。临时检查句柄不会拨号或替换连接。
func (d checkedConnector) Connect(ctx context.Context) (driver.Conn, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	raw, err := d.Connector.Connect(ctx)
	if err != nil {
		return nil, safeFailure(err)
	}
	q, ok := raw.(driver.QueryerContext)
	if !ok {
		raw.Close()
		return nil, refused(5, "connection_error", "mysql", "驱动缺少上下文查询能力")
	}
	probe := sql.OpenDB(&probeConnector{d.Connector, &borrowedConn{raw, q}})
	defer probe.Close()
	c, err := probe.Conn(ctx)
	if err == nil {
		err = d.check(ctx, c)
		c.Close()
	}
	if err != nil {
		raw.Close()
		return nil, safeFailure(err)
	}
	return raw, nil
}

// probeConnector 仅把已连接的驱动会话交给 database/sql 做结果转换，禁止重试换连接。
type probeConnector struct {
	driver.Connector
	session driver.Conn
}

// Connect 消费一次后即失效。
func (d *probeConnector) Connect(context.Context) (driver.Conn, error) {
	c := d.session
	if c == nil {
		return nil, sql.ErrConnDone
	}
	d.session = nil
	return c, nil
}

type borrowedConn struct {
	driver.Conn
	driver.QueryerContext
}

// Close 临时检查句柄不拥有物理连接，失败由外层丢弃，成功则移交业务池。
func (*borrowedConn) Close() error { return nil }
