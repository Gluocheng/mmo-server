package main

import (
	"bytes"
	"strings"
	"testing"
)

// TestInvalidCommands 无效动作和缺省目标都须在联网前拒绝，不能把参数中的凭证回显。
func TestInvalidCommands(t *testing.T) {
	for _, args := range [][]string{nil, {"down"}, {"force", "-dsn=hidden"}, {"up"}, {"baseline", "-version=2"}, {"verify", "-against=wrong"}, {"status", "-profile=hidden"}} {
		var out bytes.Buffer
		if code := run(args, &out); code != 2 || strings.Contains(out.String(), "hidden") {
			t.Fatalf("exit=%d out=%s", code, out.String())
		}
	}
}
