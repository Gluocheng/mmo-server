package dbmigrate

import (
	"bytes"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/example/mmo-server/migrations"
)

// TestRelease 拷贝示例后分别损坏一项，所有错误都应在连接前被拒绝。
func TestRelease(t *testing.T) {
	r, err := ReadRelease("../../migrations/examples/release.json", "isolated-example")
	if err != nil {
		t.Fatal(err)
	}
	for _, mutate := range []func(*Release){
		func(x *Release) { x.Env = "other" },
		func(x *Release) { x.Config = x.Player },
		func(x *Release) { x.Config.Database = x.Player.Database },
		func(x *Release) { x.Player.ServerUUID = "invalid" },
		// 相对样例各自的当前版本构造错版，避免正常升版后负例变成有效发布单。
		func(x *Release) { x.Player.Version++ },
		func(x *Release) { x.Config.Version++ },
		func(x *Release) { x.Player.SQLSHA256 = strings.Repeat("0", 64) },
		func(x *Release) { x.Config.SchemaSHA256 = "" },
		func(x *Release) { x.Content.After.Version++ },
		func(x *Release) { x.Content.Import = true },
	} {
		x := r
		mutate(&x)
		if x.Validate("isolated-example") == nil {
			t.Errorf("错误发布单通过: %#v", x)
		}
	}
}

// TestFrozenBytes 确保 Windows 工作树和 embed 的校验和与规范换行一致。
func TestFrozenBytes(t *testing.T) {
	for _, glob := range []string{"*/*.sql", "manifest/*.json", "manifest/*/*.json"} {
		files, err := filepath.Glob(filepath.FromSlash("../../migrations/" + glob))
		if err != nil || len(files) == 0 {
			t.Fatal(glob, err)
		}
		for _, file := range files {
			b, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			emb, e := migrations.Files.ReadFile(strings.TrimPrefix(filepath.ToSlash(file), "../../migrations/"))
			if e != nil || !bytes.Equal(b, emb) || bytes.Contains(b, []byte{13}) {
				t.Fatalf("字节不符 %s %v", file, e)
			}
		}
	}
}

// TestSequenceBoundary 预留一批编号后仍须能用有符号 bigint 表示。
func TestSequenceBoundary(t *testing.T) {
	for _, tc := range []struct {
		next, max int64
		ok        bool
	}{{100001, 0, true}, {100000, 0, false}, {120346, 120345, true}, {120345, 120345, false}, {math.MaxInt64 - 256, 1, true}, {math.MaxInt64 - 255, 1, false}, {100001, math.MaxInt64, false}} {
		if validSequence(tc.next, tc.max) != tc.ok {
			t.Error(tc)
		}
	}
}

// TestClaimItems 验证领取代码实际保存的 Go 字段名，不能仅核对道具总数。
func TestClaimItems(t *testing.T) {
	good := `[{"ID":1,"MailID":2,"ItemID":3,"Count":4}]`
	if !validClaimItems(good, 1, 2, 3, 4) {
		t.Fatal("真实附件格式未通过")
	}
	for _, s := range []string{"null", "[]", good + good, strings.Replace(good, "2", "9", 1), strings.Replace(good, "3", "5", 1), strings.Replace(good, "4", "7", 1), strings.Replace(good, "1", "0", 1)} {
		if validClaimItems(s, 1, 2, 3, 4) {
			t.Error("非法流水通过")
		}
	}
}

// TestNormalizeDDL 消除索引定义顺序和自增计数器噪声，保留索引内部列序与注释。
func TestNormalizeDDL(t *testing.T) {
	a := "CREATE TABLE t (\n  a INT,\n  KEY z (a,b),\n  KEY x (b)\n) ENGINE=InnoDB AUTO_INCREMENT=12 COMMENT='注释'"
	b := "CREATE TABLE t (\n  a INT,\n  KEY x (b),\n  KEY z (a,b)\n) ENGINE=InnoDB COMMENT='注释'"
	if normalizeDDL(a) != normalizeDDL(b) || normalizeDDL(a) == normalizeDDL(strings.Replace(b, "a,b", "b,a", 1)) || normalizeDDL(a) == normalizeDDL(strings.Replace(b, "注释", "", 1)) {
		t.Fatal("DDL 边界不符")
	}
}

// TestDiffPath 缺失或多出的索引不能被定位到相邻的正常字段。
func TestDiffPath(t *testing.T) {
	w := "CREATE TABLE `t` (\n  `a` int,\n  KEY `ix` (`a`),\n  PRIMARY KEY (`a`)\n) ENGINE=InnoDB COMMENT='表'"
	for got, path := range map[string]string{
		strings.Replace(w, "  KEY `ix` (`a`),\n", "", 1):                        "t.ix",
		strings.Replace(w, "  KEY `ix`", "  KEY `extra` (`a`),\n  KEY `ix`", 1): "t.extra",
		strings.Replace(w, "'表'", "''", 1):                                      "t.TABLE_COMMENT",
		strings.Replace(w, "`a` int", "`a` bigint", 1):                          "t.a",
	} {
		if gotPath := Diagnose(schemaDifference("t", w, got)).Object; gotPath != path {
			t.Errorf("实际 %s，期望 %s", gotPath, path)
		}
	}
}

// TestImportPlan 即使行集没有改动，同包的新导入仍需要新发布号和递增版本。
func TestImportPlan(t *testing.T) {
	r, err := ReadRelease("../../migrations/examples/release.json", "isolated-example")
	if err != nil {
		t.Fatal(err)
	}
	table := map[string]TableDigest{"cfg_item": {Rows: 1, SHA256: strings.Repeat("a", 64)}}
	r.Content = ContentPlan{Import: true, PreviousReleaseID: "earlier", PackageSHA256: strings.Repeat("b", 64), Before: Snapshot{Version: 7, Tables: table}, After: Snapshot{Version: 8, Tables: table}}
	if err = r.Validate(r.Env); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []func(*ContentPlan){
		func(p *ContentPlan) { p.Import = false },
		func(p *ContentPlan) { p.PreviousReleaseID = r.ID },
		func(p *ContentPlan) { p.PackageSHA256 = "" },
		func(p *ContentPlan) { p.After.Version = 7 },
		func(p *ContentPlan) { p.After.Version = 9 },
	} {
		x := r
		bad(&x.Content)
		if x.Validate(r.Env) == nil {
			t.Fatal("非法发布计划通过")
		}
	}
}
