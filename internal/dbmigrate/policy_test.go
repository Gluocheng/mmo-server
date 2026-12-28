package dbmigrate

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"strings"
	"testing"

	"github.com/go-sql-driver/mysql"
)

// TestSchemaMode 默认模式及部署环境不允许回退到自动建表。
func TestSchemaMode(t *testing.T) {
	const file = "../../migrations/examples/release.json"
	for _, tc := range []struct {
		env, mode, deploy, file string
		ok, auto                bool
	}{
		{"mmo-dev", "auto", "", "", true, true}, {"mmo-dev", "auto", "production", "", false, false}, {"production", "auto", "", "", false, false},
		{"mmo-dev", "auto", "", file, false, false}, {"mmo-dev", "", "", "", false, false},
		{"isolated-example", "", "isolated-example", file, true, false}, {"isolated-example", "versioned", "isolated-example", file, true, false},
		{"wrong", "versioned", "isolated-example", file, false, false}, {"isolated-example", "invalid", "isolated-example", file, false, false},
	} {
		p, err := ResolvePolicy(tc.env, tc.mode, tc.deploy, tc.file)
		if (err == nil) != tc.ok || p.Auto() != tc.auto {
			t.Error(tc, err)
		}
	}
}

// rotatingConnector 为两次物理建连返回不同的实例标识，模拟连接池重连到错误的库实例。
type rotatingConnector struct {
	testSession
	uuid string
}

// Connect 复制当前目标，旧连接不受新目标影响。
func (d *rotatingConnector) Connect(context.Context) (driver.Conn, error) {
	return &rotatingSession{uuid: d.uuid}, nil
}

type rotatingSession struct {
	testSession
	uuid string
}

// QueryContext 在真实的绑定查询路径上模拟服务器响应。
func (s *rotatingSession) QueryContext(context.Context, string, []driver.NamedValue) (driver.Rows, error) {
	return &bindingRows{values: []driver.Value{s.uuid, "target", frozenMySQL, false, false, true}}, nil
}

// TestPoolReconnectIdentity 第一条连接通过不能使后续连接免检，拒绝后仍可恢复到原实例。
func TestPoolReconnectIdentity(t *testing.T) {
	d := &rotatingConnector{}
	b := Binding{Database: "target", ServerUUID: "approved"}
	pool := sql.OpenDB(checkedConnector{d, func(ctx context.Context, c *sql.Conn) error {
		return CheckBinding(ctx, c, b, true)
	}})
	defer pool.Close()
	pool.SetMaxIdleConns(0)
	for _, target := range []string{"approved", "other", "approved"} {
		d.uuid = target
		err := pool.PingContext(context.Background())
		if target == b.ServerUUID {
			if err != nil {
				t.Fatal(err)
			}
		} else if got := Diagnose(err); got.Code != 2 || got.Category != "instance_mismatch" {
			t.Fatalf("重连到另一实例未准确拒绝 %+v", got)
		}
	}
}

// metadataSession 模拟只有指定保留表存在或被拒绝访问的开发库。
type metadataSession struct {
	testSession
	table string
	deny  bool
}

// QueryContext 返回空结果集也代表表存在，缺少权限不能等同于缺表。
func (s *metadataSession) QueryContext(_ context.Context, query string, _ []driver.NamedValue) (driver.Rows, error) {
	if s.table == "" || !strings.Contains(query, "`"+s.table+"`") {
		return nil, &mysql.MySQLError{Number: 1146}
	}
	if s.deny {
		return nil, &mysql.MySQLError{Number: 1142}
	}
	return &bindingRows{}, nil
}

// TestDevelopmentMetadata 任何单独遗留的元数据表或无法确认其可见性均阻断自动建表。
func TestDevelopmentMetadata(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		table string
		deny  bool
		want  string
	}{
		{"", false, ""},
		{"schema_migrations", false, "managed_database"},
		{"mmo_schema_history", false, "managed_database"},
		{"mmo_config_imports", false, "managed_database"},
		{"mmo_config_imports", true, "metadata_visibility"},
	} {
		db := sql.OpenDB(&probeConnector{session: &metadataSession{table: tc.table, deny: tc.deny}})
		c, err := db.Conn(ctx)
		if err != nil {
			t.Fatal(err)
		}
		d := Diagnose(CheckDevelopment(ctx, c))
		c.Close()
		db.Close()
		if d.Category != tc.want || d.Object != tc.table {
			t.Fatalf("%+v 实际 %+v", tc, d)
		}
	}
}
