package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/example/mmo-server/internal/dbmigrate"
)

// TestOfflineSnapshot 不加载任何 profile，生成可直接嵌入发布单的两项证据。
func TestOfflineSnapshot(t *testing.T) {
	var out bytes.Buffer
	if run([]string{"-snapshot-version=7", "-data-dir=../../gen/data"}, &out) != 0 {
		t.Fatal(out.String())
	}
	var plan dbmigrate.ContentPlan
	if err := json.Unmarshal(out.Bytes(), &plan); err != nil || len(plan.PackageSHA256) != 64 || plan.After.Version != 7 || plan.After.Tables["cfg_item"].Rows == 0 {
		t.Fatal("离线快照缺失")
	}
	for _, args := range [][]string{{"-snapshot-version=0"}, {"-snapshot-version=1", "-release-file=blocked"}, {"-snapshot-version=2", "-profile=blocked"}} {
		if run(args, &out) != 2 {
			t.Fatal("离线参数未拒绝")
		}
	}
}

// TestWrongPackageOffline 配置库凭证只含不可解析的占位地址。错误包在建连前拒绝。
func TestWrongPackageOffline(t *testing.T) {
	t.Setenv("MMO_DEPLOY_ENV", "isolated-example")
	const root = "../../../migrations/examples/"
	r, err := dbmigrate.ReadRelease(root+"release.json", "isolated-example")
	if err != nil {
		t.Fatal(err)
	}
	r.Content.Import = true
	r.Content.PackageSHA256 = r.Player.SQLSHA256
	r.Content.After = dbmigrate.Snapshot{Version: 1, Tables: map[string]dbmigrate.TableDigest{"cfg_item": {Rows: 1, SHA256: r.Player.SQLSHA256}}}
	data, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "release.json")
	if err = os.WriteFile(file, data, 0600); err != nil {
		t.Fatal(err)
	}
	p, _, err := dbmigrate.ReadImportPolicy(root+"config.json", file, r.Env)
	if err != nil {
		t.Fatal(err)
	}
	if dbmigrate.Diagnose(p.CheckPackage("bad", r.Content.After)).Category != "package_digest" {
		t.Fatal("错误包未拒绝")
	}
	if dbmigrate.Diagnose(p.CheckPackage(r.Content.PackageSHA256, r.Content.Before)).Category != "content_plan" {
		t.Fatal("错误行摘要未拒绝")
	}
	if _, _, err = dbmigrate.ReadImportPolicy(root+"player.json", file, r.Env); err == nil {
		t.Fatal("导入器误收业务库 profile")
	}
	mixed := filepath.Join(t.TempDir(), "mixed.json")
	body := `{"env":"isolated-example","mysql":{"schema_mode":"versioned","config_dsn":"config","dsn":"player"}}`
	if err = os.WriteFile(mixed, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	if _, _, err = dbmigrate.ReadImportPolicy(mixed, file, r.Env); err == nil {
		t.Fatal("版本化导入器误收双库凭证")
	}
}
