package dbmigrate

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"strings"
	"testing"
)

// testSession 仅模拟绑定查询，其他查询模拟断连。不会建立网络连接。
type testSession struct {
	driver.Conn
	autocommit bool
}

// Connect 让测试控制同一连接在两次绑定检查之间的会话状态。
func (s *testSession) Connect(context.Context) (driver.Conn, error) { return s, nil }

// Driver 不注册全局驱动。
func (s *testSession) Driver() driver.Driver { return nil }

// Close 释放内存会话。
func (s *testSession) Close() error { return nil }

// QueryContext 仅在实际读取会话自动提交开关时返回绑定结果。
func (s *testSession) QueryContext(_ context.Context, q string, _ []driver.NamedValue) (driver.Rows, error) {
	if !strings.Contains(q, "@@session.autocommit") {
		return nil, errors.New("disconnected secret@tcp(local)")
	}
	return &bindingRows{values: []driver.Value{"test", "target", frozenMySQL, false, false, s.autocommit}}, nil
}

type bindingRows struct{ values []driver.Value }

// Columns 与绑定查询的字段顺序一致。
func (r *bindingRows) Columns() []string {
	return []string{"uuid", "db", "version", "ro", "super_ro", "autocommit"}
}

// Close 无资源需清理。
func (r *bindingRows) Close() error { return nil }

// Next 绑定查询仅返回一行。
func (r *bindingRows) Next(dest []driver.Value) error {
	if r.values == nil {
		return io.EOF
	}
	copy(dest, r.values)
	r.values = nil
	return nil
}

// TestBindingRechecksAutoCommit 写前和再次核验都要读取当前会话，不能缓存上一次成功结果。
func TestBindingRechecksAutoCommit(t *testing.T) {
	s := &testSession{}
	db := sql.OpenDB(s)
	defer db.Close()
	ctx := context.Background()
	c, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	b := Binding{Database: "target", ServerUUID: "test"}
	for _, tc := range []struct {
		write, auto bool
		code        int
	}{{true, false, 2}, {true, true, 0}, {true, false, 2}, {false, false, 0}} {
		s.autocommit = tc.auto
		d := Diagnose(CheckBinding(ctx, c, b, tc.write))
		if d.Code != tc.code || tc.code == 2 && (d.Category != "autocommit" || d.Object != "session.autocommit") {
			t.Fatalf("%+v %+v", tc, d)
		}
	}
}

// TestRuntimeReadFailure 真实加载器的查询故障必须阻断发布，不能把驱动错误当作行摘要差异。
func TestRuntimeReadFailure(t *testing.T) {
	db := sql.OpenDB(&testSession{})
	defer db.Close()
	ctx := context.Background()
	c, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	d := Diagnose(loadRuntime(ctx, c))
	if d.Code != 5 || d.Category != "config_load" || strings.Contains(d.Detail, "secret") {
		t.Fatalf("错误归因 %+v", d)
	}
}
