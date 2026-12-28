package main

import (
	"bytes"
	"encoding/json"
	"github.com/example/mmo-server/internal/configimport"
	"github.com/example/mmo-server/internal/dbmigrate"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestWindowLifecycle 验证进程锁、跨命令持久化、窗口证据、同号漂移和未就绪冒烟。
func TestWindowLifecycle(t *testing.T) {
	dir := t.TempDir()
	r := dbmigrate.Release{ID: "one", Env: "isolated"}
	j, f, e := openJournal(dir, r.Env)
	if e != nil {
		t.Fatal(e)
	}
	if _, other, e := openJournal(dir, r.Env); e == nil {
		other.Close()
		t.Fatal("锁未互斥")
	}
	o := options{action: "begin", mode: "deploy"}
	if _, e = j.reserve(o, r, "same", "sha"); e != nil {
		t.Fatal(e)
	}
	if e = j.save(); e != nil {
		t.Fatal(e)
	}
	f.Close()
	j, f, e = openJournal(dir, r.Env)
	if e != nil {
		t.Fatal(e)
	}
	defer f.Close()
	if _, e = j.reserve(o, dbmigrate.Release{ID: "other"}, "other", "sha"); dbmigrate.Diagnose(e).Code != 4 {
		t.Fatal("释放了未完成发布")
	}
	o.action = "finish"
	if _, e = j.reserve(o, r, "same", "sha"); dbmigrate.Diagnose(e).Code != 3 {
		t.Fatal("错误放行")
	}
	o.action = "apply"
	if _, e = j.reserve(o, r, "different", "sha"); dbmigrate.Diagnose(e).Category != "release_changed" {
		t.Fatal("重试允许变更")
	}
	o.evidence = filepath.Join(dir, "window")
	w := window{ID: r.ID, Point: "binlog at 1", Player: "p", Config: "c", Log: "L"}
	for _, phase := range []string{"running", "stopped", "changed"} {
		w.Stopped = phase != "running"
		w.Log = phase
		b, _ := json.Marshal(w)
		if e = os.WriteFile(o.evidence, b, 0600); e != nil {
			t.Fatal(e)
		}
		if _, e = j.reserve(o, r, "same", "sha"); (e == nil) != (phase == "stopped") {
			t.Fatal(phase, e)
		}
	}
}

// TestTargetAndInventory 覆盖不等版目标、缺主、缩容、换包、缺物品和硬顶。
func TestTargetAndInventory(t *testing.T) {
	s := dbmigrate.State{Kind: "managed", Current: 1}
	if !atTarget(s, dbmigrate.Binding{Version: 1}) || atTarget(s, dbmigrate.Binding{Version: 2}) {
		t.Fatal("按库目标判断错误")
	}
	rule := configimport.BagRule{Bag: 1, Slots: 2, Stack: 10001}
	if checkSlot(7, 3, 4, 1, 1, 9999, rule) != nil {
		t.Fatal("合法槽位")
	}
	for _, e := range []error{checkSlot(7, 0, 4, 1, 1, 1, rule), checkSlot(7, 3, 4, 2, 1, 1, rule), checkSlot(7, 3, 4, 1, 2, 1, rule), checkSlot(7, 3, 4, 1, 1, 10000, rule), checkSlot(7, 3, 4, 1, 1, 1, configimport.BagRule{})} {
		d := dbmigrate.Diagnose(e)
		if d.Code != 3 || !strings.Contains(d.Object, "player_id=7.item_id=4") {
			t.Fatal(d)
		}
	}
}

// TestRollbackContract 只接受经审核的实际镜像及完整发布单，回退禁止导入和迁移凭证。
func TestRollbackContract(t *testing.T) {
	raw := []byte("release")
	o := options{artifact: filepath.Join(t.TempDir(), "artifact"), image: hash([]byte("image")), mode: "rollback"}
	r := dbmigrate.Release{ID: "R"}
	a := artifact{ID: r.ID, Image: o.image, Release: hash(raw), Mode: o.mode, Compatible: true, Schema: "versioned"}
	for _, k := range []string{"ok", "image", "schema", "compat", "mode", "release", "import"} {
		v := a
		switch k {
		case "image":
			v.Image = hash(nil)
		case "schema":
			v.Schema = "auto"
		case "compat":
			v.Compatible = false
		case "mode":
			v.Mode = "deploy"
		case "release":
			v.Release = hash(nil)
		case "import":
			r.Content.Import = true
		}
		data, _ := json.Marshal(v)
		if e := os.WriteFile(o.artifact, data, 0600); e != nil {
			t.Fatal(e)
		}
		if _, e := verifyArtifact(o, r, raw); (e == nil) != (k == "ok") {
			t.Fatal(k, e)
		}
	}
	base := strings.Fields("apply -release-file=r -state-dir=s -player-profile=p -config-profile=c -artifact=a -image-sha256=x -mode=rollback -evidence=w")
	if _, ok := parse(base); !ok {
		t.Fatal("回退参数")
	}
	for _, flag := range []string{"-player-write=p", "-config-write=c", "-import-profile=i", "-baseline=both"} {
		if _, ok := parse(append(base, flag)); ok {
			t.Fatal("回退带写参数", flag)
		}
	}
	var out bytes.Buffer
	if run([]string{"apply", "-dsn=secret_MARKER"}, &out) != 2 || strings.Contains(out.String(), "secret_MARKER") {
		t.Fatal("输出敏感参数")
	}
}
