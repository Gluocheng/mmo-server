package dbmigrate

import (
	"context"
	"database/sql"
	"testing"
)

// TestNodeReadSession 配置库无需可写实例，但与业务库相同，不能在隐式事务中交付连接。
func TestNodeReadSession(t *testing.T) {
	db := sql.OpenDB(&testSession{})
	defer db.Close()
	c, e := db.Conn(context.Background())
	if e != nil {
		t.Fatal(e)
	}
	defer c.Close()
	d := Diagnose(checkSession(context.Background(), c, Binding{ServerUUID: "test", Database: "target"}, false, true))
	if d.Code != 2 || d.Category != "autocommit" {
		t.Fatalf("%+v", d)
	}
}
