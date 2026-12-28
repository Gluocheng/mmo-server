package configimport

import (
	"crypto/sha256"
	"fmt"
	"maps"
	"testing"

	"github.com/example/mmo-server/gameconfig/pkg/schema"
	"github.com/example/mmo-server/internal/dbmigrate"
)

// TestFrozenBundle 使用真实的生成数据验证两种布尔值及摘要副本，无任何外部连接。
func TestFrozenBundle(t *testing.T) {
	b, err := Load("../../gameconfig/gen/data")
	if err != nil {
		t.Fatal(err)
	}
	if len(b.tables) != len(schema.Models())-1 || len(b.PackageSHA256()) != 64 {
		t.Fatal("输入表不全")
	}
	found, other := false, false
	for _, row := range b.tables[0].rows {
		if row[0] == int32(3001) {
			found = row[5] == false
		}
		if row[5] == true {
			other = true
		}
	}
	if !found || !other {
		t.Fatal("任务信件必须保留 false 且对照道具为 true")
	}
	s := b.Snapshot(1)
	delete(s.Tables, "cfg_item")
	if maps.Equal(s.Tables, b.Snapshot(1).Tables) {
		t.Fatal("快照泄漏内部状态")
	}
}

// TestRowEncoding 列序、主键排序和显式零值均以写前数据为准。
func TestRowEncoding(t *testing.T) {
	rows := []schema.CfgBagType{{ID: 2, Name: "b", SlotCount: 0}, {ID: 1, Name: "a", SlotCount: 3}}
	b := Bundle{summary: map[string]dbmigrate.TableDigest{}}
	if err := b.freeze(rows); err != nil {
		t.Fatal(err)
	}
	rows[1].Name = "changed"
	want := fmt.Sprintf("%x", sha256.Sum256([]byte("[1,\"a\",3]\n[2,\"b\",0]\n")))
	if b.summary["cfg_bag_type"].SHA256 != want || b.tables[0].rows[0][1] != "a" {
		t.Fatal("编码不符")
	}
	if b.freeze(append(rows, rows[0])) == nil {
		t.Fatal("重复主键未拒绝")
	}
}
