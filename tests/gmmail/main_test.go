package main

import (
	"bytes"
	"encoding/json"
	"io"
	"strings"
	"testing"
)

// TestEvidence 仅核对专用作业的必跑清单，不启动服务。
func TestEvidence(t *testing.T) {
	for _, missing := range []string{"", "bootstrap", "operatorAudit", "logVisibility", "disabledAudit", "sessionFault", "permissions", "disconnect", "resume", "skip"} {
		var buf bytes.Buffer
		enc := json.NewEncoder(&buf)
		emit := func(what, id string) {
			if err := enc.Encode(map[string]string{"Package": "github.com/example/mmo-server/tests/dbmigrate", "Test": id, "Action": what}); err != nil {
				t.Fatal(err)
			}
		}
		emit("start", "")
		emit("run", suite)
		for _, name := range strings.Fields(cases) {
			if missing == name {
				continue
			}
			emit("run", suite+"/"+name)
			if missing == "skip" && name == "audit" {
				emit("skip", suite+"/"+name)
			} else {
				emit("pass", suite+"/"+name)
			}
		}
		emit("pass", suite)
		emit("pass", "")
		if (verify(&buf, io.Discard) == nil) != (missing == "") {
			t.Fatal("验收事件判断错误", missing)
		}
	}
}
