package main

import (
	"bytes"
	"encoding/json"
	"io"
	"strings"
	"testing"
)

// TestRequiredRuns 过滤器没有匹配、跳过中断用例、只有包级通过时，都不能冒充完整验收。
func TestRequiredRuns(t *testing.T) {
	for _, tc := range []struct {
		name, missing string
		allow         bool
	}{
		{"full", "", true},
		{"no-match", "all", false},
		{"main-only", "children", false},
		{"skip", "DB-08A/interruptClean", false},
		{"no-audit", "audit", false},
		{"missing-nested", "DB-01/partialRevokes/baseline", false},
		{"missing-autocommit-up", "DB-01/autocommit/config", false},
		{"missing-autocommit-baseline", "DB-02/autocommit/player", false},
		{"missing-gm-history", "DB-08A/interruptGMHistory", false},
		{"fixtures-cannot-accept", "DB-08A/competition", false},
		{"runtime-full", "", true},
		{"runtime-no-nodes", "DB-06A/cluster", false},
		{"runtime-no-rewards", "DB-05B/reward", false},
		{"runtime-no-import", "DB-07B/rollback", false},
		{"runtime-no-dirty", "DB-08B/dirty", false},
		{"runtime-no-sqlite", "DB-10/sqlite", false},
		{"release-full", "", true},
		{"release-no-drift", "DB-09/modelOnly", false},
		{"release-no-partial", "DB-11A/partial", false},
		{"release-no-restore", "DB-11C/restore", false},
		{"release-no-handover", "DB-11C/handover", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			scenario := "accept"
			if strings.HasPrefix(tc.name, "runtime-") {
				scenario = "runtime"
			}
			if strings.HasPrefix(tc.name, "release-") {
				scenario = "release"
			}
			var output bytes.Buffer
			encoder := json.NewEncoder(&output)
			emit := func(action, name string) {
				must(t, encoder.Encode(map[string]string{"Package": testPackage, "Action": action, "Test": name}))
			}
			if tc.missing != "all" {
				emit("run", integration)
				for _, id := range requiredCases(scenario) {
					if id == integration || tc.missing == "children" {
						continue
					}
					if id == integration+"/"+tc.missing {
						if tc.name == "skip" {
							emit("run", id)
							emit("skip", id)
						}
						continue
					}
					emit("run", id)
					emit("pass", id)
				}
				emit("pass", integration)
			}
			emit("pass", "")
			if err := verifyTests(&output, io.Discard, scenario); (err == nil) != tc.allow {
				t.Fatalf("验收结果判断错误：%v", err)
			}
		})
	}
}
