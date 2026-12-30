package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/example/mmo-server/internal/dbmigrate"
)

// TestHandover 使用本地临时状态卷覆盖未批准、错实例、验真失败、成功接管与旧单重放。
func TestHandover(t *testing.T) {
	dir := t.TempDir()
	r, err := dbmigrate.ReadRelease("../../migrations/examples/release.json", "isolated-example")
	if err != nil {
		t.Fatal(err)
	}
	r.ID = "B"
	r.Content.PreviousReleaseID = "A"
	snap := dbmigrate.Snapshot{Version: 1, Tables: map[string]dbmigrate.TableDigest{"cfg_item": {Rows: 1, SHA256: hash(nil)}}}
	r.Content.Before, r.Content.After = snap, snap
	old := r
	old.ID = "A"
	old.Content.Import = true
	old.Content.PreviousReleaseID = ""
	old.Content.Before = dbmigrate.Snapshot{Tables: map[string]dbmigrate.TableDigest{}}
	old.Content.PackageSHA256 = hash(nil)
	if old.Validate(r.Env) != nil || r.Validate(r.Env) != nil {
		t.Fatal("无效发布夹具")
	}
	book, lock, err := openJournal(dir, r.Env)
	if err != nil {
		t.Fatal(err)
	}
	book.Current, book.Previous, book.Active = "P", "Q", "A"
	book.Runs["A"] = &checkpoint{Fingerprint: hash([]byte("a")), Evidence: hash([]byte("backup")), Ready: true, Stage: "ready",
		Target: targetHash(old), Player: old.Player.Version, Config: old.Config.Version}
	if err = book.save(); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(book.file)
	if err != nil {
		t.Fatal(err)
	}
	fp, sha := hash([]byte("b")), hash([]byte("release"))
	j := job{options: options{action: "begin", mode: "rollback", image: hash(nil), handover: filepath.Join(dir, "approval.json")},
		report: &report{Player: r.Player.Version, Config: r.Config.Version}, book: book, r: r}
	a := handover{From: "A", To: "B", Fingerprint: book.Runs["A"].Fingerprint, Release: sha, Image: j.image, Approved: true, Stopped: true, Evidence: "checkpoint", Env: r.Env}
	for _, kind := range []string{"approval", "stop", "evidence", "id", "from", "fingerprint", "env", "release", "image", "binding", "not_ready", "import", "verify", "ok"} {
		v := a
		j.r = r
		book.Runs["A"].Ready = true
		switch kind {
		case "approval":
			v.Approved = false
		case "stop":
			v.Stopped = false
		case "evidence":
			v.Evidence = " "
		case "id":
			v.To = "C"
		case "from":
			v.From = "Z"
		case "fingerprint":
			v.Fingerprint = hash(nil)
		case "env":
			v.Env = "other"
		case "release":
			v.Release = hash(nil)
		case "image":
			v.Image = sha
		case "binding":
			j.r.Config.Database = "other"
		case "not_ready":
			book.Runs["A"].Ready = false
		case "import":
			j.r.Content.Import = true
		}
		b, _ := json.Marshal(v)
		if err = os.WriteFile(j.handover, b, 0600); err != nil {
			t.Fatal(err)
		}
		checked := false
		err = j.transfer(fp, sha, func() error {
			checked = true
			if book.Active != "A" {
				t.Fatal("已提前解除原占用")
			}
			if kind == "verify" {
				return dbmigrate.InvalidState()
			}
			return nil
		})
		if checked != (kind == "ok" || kind == "verify") || (err == nil) != (kind == "ok") {
			t.Fatalf("%s 核验=%v err=%v", kind, checked, err)
		}
		if err != nil {
			data, e := os.ReadFile(book.file)
			if e != nil || string(data) != string(before) || book.Active != "A" || book.Runs["B"] != nil {
				t.Fatalf("拒绝交接改变了状态 %s", kind)
			}
		}
	}
	lock.Close()
	book, lock, err = openJournal(dir, r.Env)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	x, y := book.Runs["A"], book.Runs["B"]
	if book.Current != "P" || book.Previous != "Q" || book.Active != "B" || x.Ready || x.Finished || x.Stage != "superseded" || x.Successor != "B" || y.Predecessor != "A" || x.Handover == "" || x.Handover != y.Handover || y.Ready || y.Evidence != "" {
		t.Fatal("持久交接证据不完整")
	}
	if _, err = book.reserve(options{action: "apply"}, old, a.Fingerprint, ""); err == nil {
		t.Fatal("允许旧单抢回")
	}
	if _, err = book.reserve(options{action: "finish"}, r, fp, sha); err == nil {
		t.Fatal("新单绕过 apply")
	}
	book.Active = ""
	if _, err = book.reserve(options{action: "begin"}, old, a.Fingerprint, ""); err == nil {
		t.Fatal("后续允许重放")
	}
}

// TestHandoverCLI 仅 begin 接受显式的交接文件。
func TestHandoverCLI(t *testing.T) {
	args := []string{"begin", "-release-file=r", "-state-dir=s", "-player-profile=p", "-config-profile=c", "-image-sha256=x", "-artifact=a", "-handover=h"}
	if o, ok := parse(args); !ok || o.handover != "h" {
		t.Fatal("缺交接文件")
	}
	if _, ok := parse(append(args, "-baseline=both")); ok {
		t.Fatal("交接不能隐式登记")
	}
	args[0] = "preflight"
	if _, ok := parse(args); ok {
		t.Fatal("错误阶段")
	}
}
