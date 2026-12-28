package dbmigrate

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"strings"
	"testing"
)

// targetDriver 模拟启动探测和事务内的物理连接，无需 MySQL 或真实 DSN。
type targetDriver struct {
	testSession
	uuid, name, version          string
	ro, super, sessionRO, broken bool
}

// Connect 每次获取当前指定的会话状态。
func (d *targetDriver) Connect(context.Context) (driver.Conn, error) { return d, nil }

// QueryContext 区分启动握手和事务内核验，故意对未知查询报错。
func (d *targetDriver) QueryContext(_ context.Context, q string, _ []driver.NamedValue) (driver.Rows, error) {
	if d.broken || !strings.Contains(q, "@@server_uuid,DATABASE()") {
		return nil, errors.New("private-connection-marker")
	}
	values := []driver.Value{d.uuid, d.name, d.autocommit}
	if strings.Contains(q, "@@session.transaction_read_only") {
		values = []driver.Value{d.uuid, d.name, d.version, d.ro, d.super, d.autocommit, d.sessionRO}
	}
	return &targetRows{bindingRows{values}}, nil
}

type targetRows struct{ bindingRows }

// Columns 只需与探测返回的字段数相同。
func (r *targetRows) Columns() []string { return make([]string, len(r.values)) }

// TestPlayerTarget 在同一策略下切换连接、库名、会话或实例状态，不能覆盖已冻结的目标。
func TestPlayerTarget(t *testing.T) {
	const uuid = "11111111-1111-1111-1111-111111111111"
	ctx := context.Background()
	d := &targetDriver{testSession: testSession{autocommit: true}, uuid: uuid, name: "player", version: frozenMySQL}
	pool := sql.OpenDB(d)
	defer pool.Close()
	pool.SetMaxIdleConns(0)
	p, err := ResolvePolicy("mmo-dev", "auto", "", "")
	if err != nil {
		t.Fatal(err)
	}
	pin := func() error {
		c, e := pool.Conn(ctx)
		if e != nil {
			return e
		}
		defer c.Close()
		return p.pinPlayer(ctx, c, "player")
	}
	if _, e := p.PlayerTargetOn(ctx, pool); e == nil {
		t.Fatal("未锁定时提前放行")
	}
	if err = pin(); err != nil {
		t.Fatal(err)
	}
	managed := Policy{release: Release{Env: "mmo-dev", Player: Binding{ServerUUID: uuid, Database: "player"}}}
	first, err := managed.PlayerTargetOn(ctx, pool)
	if err != nil || first.Environment != "mmo-dev" || first.ID != digest([]byte(`["mmo-dev","11111111-1111-1111-1111-111111111111","player"]`)) {
		t.Fatal(first, err)
	}
	for _, candidate := range []Policy{p, managed} {
		original := *d
		for _, mutate := range []func(){
			func() { d.uuid = "22222222-2222-2222-2222-222222222222" }, func() { d.name = "other" },
			func() { d.ro = true }, func() { d.super = true }, func() { d.autocommit = false }, func() { d.sessionRO = true }, func() { d.broken = true },
		} {
			mutate()
			if dst, e := candidate.PlayerTargetOn(ctx, pool); e == nil || dst.ID != "" || strings.Contains(e.Error(), "private-connection-marker") {
				t.Fatal("错误目标或会话未被安全拒绝")
			}
			if (d.uuid != uuid || d.name != "player" || !d.autocommit) && pin() == nil {
				t.Fatal("重连未拒绝")
			}
			*d = original
			if dst, e := candidate.PlayerTargetOn(ctx, pool); e != nil || dst != first {
				t.Fatal("失败覆盖了锁定目标")
			}
		}
	}
	managed.release.Env = "other"
	if dst, e := managed.PlayerTargetOn(ctx, pool); e != nil || dst.ID == first.ID {
		t.Fatal("跨环境复用标识")
	}
	d.version = "8.0.35"
	if _, e := managed.PlayerTargetOn(ctx, pool); e == nil {
		t.Fatal("版本化实例版本漂移未拒绝")
	}
}
