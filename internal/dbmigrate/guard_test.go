package dbmigrate

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestNoAmbiguousJSON 禁止同一字段先后冲突，被解析器静默覆盖。
func TestNoAmbiguousJSON(t *testing.T) {
	path := filepath.Join(t.TempDir(), "profile.json")
	for _, raw := range []string{`{"env":"one","Env":"two"}`, `{"env":"one","env":"two"}`, `{"env":"one"}{}`} {
		if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
			t.Fatal(err)
		}
		var s struct {
			Env string `json:"env"`
		}
		if readJSON(path, &s) == nil {
			t.Fatal("歧义 JSON 未被拒绝")
		}
	}
	if validClaimItems(`[{"ID":9,"ID":1,"MailID":2,"ItemID":3,"Count":4}]`, 1, 2, 3, 4) {
		t.Fatal("重复附件编号通过")
	}
}

// TestErrorRedaction 确保底层驱动携带的 SQL 和 DSN 不进入命令输出。
func TestErrorRedaction(t *testing.T) {
	code, detail := Describe(errors.New("hidden@tcp(host)/db CREATE TABLE hidden"))
	if code != 5 || strings.Contains(detail, "hidden") {
		t.Fatal(code, detail)
	}
}

// TestProfile 使用无真实地址的示例，只检查解码，禁止在此打开连接。
func TestProfile(t *testing.T) {
	r, err := ReadRelease("../../migrations/examples/release.json", "isolated-example")
	if err != nil {
		t.Fatal(err)
	}
	for _, role := range []string{"player", "config"} {
		db, err := OpenProfile("../../migrations/examples/"+role+".json", role, r, false)
		if err != nil {
			t.Fatal(err)
		}
		if db.Stats().OpenConnections != 0 {
			t.Fatal("校验 profile 不得连接")
		}
		db.Close()
	}
	for _, bad := range []string{"?multiStatements=true", "?charset=latin1", "?sql_mode=x", "?allowAllFiles=true"} {
		path := filepath.Join(t.TempDir(), "bad.json")
		if err = os.WriteFile(path, []byte(`{"env":"isolated-example","mysql":{"dsn":"u:p@tcp(example.invalid:1)/replace_player`+bad+`"}}`), 0600); err != nil {
			t.Fatal(err)
		}
		if db, e := OpenProfile(path, "player", r, true); e == nil {
			db.Close()
			t.Fatal(bad)
		}
	}
}
