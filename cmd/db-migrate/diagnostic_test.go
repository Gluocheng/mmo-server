package main

import (
	"bytes"
	"encoding/json"
	"io"
	"strings"
	"testing"

	"github.com/go-sql-driver/mysql"
	"github.com/golang-migrate/migrate/v4/database"

	"github.com/example/mmo-server/internal/dbmigrate"
)

// TestWrappedError 错误为指针或值时均禁止回显查询与驱动里的连接信息。
func TestWrappedError(t *testing.T) {
	wrapped := database.Error{OrigErr: &mysql.MySQLError{Number: 1142, Message: "secret@tcp(local)"}, Query: []byte("CREATE TABLE secret(id INT)")}
	for _, e := range []error{wrapped, &wrapped} {
		d := diagnose(e)
		b, err := json.Marshal(d)
		if err != nil || strings.Contains(string(b), "secret") || d.Code != 5 || d.Category != "access_denied" || d.MySQLErrno != 1142 {
			t.Fatalf("错误诊断 %s", b)
		}
	}
}

// TestStatusExit 即使已经识别出受管库，后续的读取中断也不能被 status 降为成功。
func TestStatusExit(t *testing.T) {
	for _, tc := range []struct {
		action, kind string
		err          error
		code         int
	}{
		{"status", "managed", io.ErrUnexpectedEOF, 5},
		{"verify", "managed", io.ErrUnexpectedEOF, 5},
		{"status", "managed", dbmigrate.InvalidState(), 0},
		{"status", "unknown", dbmigrate.InvalidState(), 3},
		{"verify", "managed", dbmigrate.InvalidState(), 3},
	} {
		r := report{Action: tc.action, State: dbmigrate.State{Kind: tc.kind}}
		r.recordResult(tc.err)
		if r.Code != tc.code || r.Category == "" || r.Object == "" {
			t.Errorf("期望 %d，得到 %+v", tc.code, r)
		}
	}
}

// TestCLIFields 固定可供发布和黑盒测试判断的 JSON 字段，无效参数不能回显。
func TestCLIFields(t *testing.T) {
	var out bytes.Buffer
	if run([]string{"unknown", "-secret=private"}, &out) != 2 {
		t.Fatal("非法命令未拒绝")
	}
	var r map[string]any
	if json.Unmarshal(out.Bytes(), &r) != nil || r["category"] != "invalid_arguments" || r["stage"] != "arguments" || r["object"] != "arguments" || strings.Contains(out.String(), "private") {
		t.Fatal(out.String())
	}
}
