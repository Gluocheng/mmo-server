package main

import (
	"github.com/example/mmo-server/internal/dbmigrate"
	"testing"
)

// TestActions 确认所有动作的可用库状态，不能靠传参隐式接管存量库。
func TestActions(t *testing.T) {
	empty := dbmigrate.State{Kind: "empty"}
	legacy := dbmigrate.State{Kind: "legacy"}
	managed := dbmigrate.State{Kind: "managed", Current: 1}
	for _, tc := range []struct {
		action, against        string
		empty, legacy, managed bool
	}{
		{"up", "", true, false, true}, {"baseline", "", false, true, false},
		{"verify", "baseline", false, true, false}, {"verify", "current", true, false, true}, {"verify", "target", false, false, true},
	} {
		o := options{action: tc.action, against: tc.against}
		if o.accepts(empty, 1) != tc.empty || o.accepts(legacy, 1) != tc.legacy || o.accepts(managed, 1) != tc.managed {
			t.Error(tc)
		}
	}
}

// TestStrictFlags 仅允许配置库的目标核验指定前后态，登记只能传字面值 1。
func TestStrictFlags(t *testing.T) {
	for _, tc := range []struct {
		args  []string
		valid bool
	}{
		{[]string{"baseline", "-db=player", "-version=1"}, true},
		{[]string{"baseline", "-db=player", "-version=01"}, false},
		{[]string{"verify", "-db=config", "-against=target"}, false},
		{[]string{"verify", "-db=config", "-against=target", "-content=before"}, true},
		{[]string{"verify", "-db=config", "-against=target", "-content=after"}, true},
		{[]string{"verify", "-db=player", "-against=target", "-content=before"}, false},
		{[]string{"up", "-db=player", "-db=config"}, false},
	} {
		_, ok := parse(append(tc.args, "-release-file=test.json", "-profile=test.json"))
		if ok != tc.valid {
			t.Error(tc)
		}
	}
}
