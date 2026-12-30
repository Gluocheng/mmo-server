package migrations_test

import (
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/example/mmo-server/internal/dbmigrate"
	"github.com/example/mmo-server/internal/persistence/model"
	"gorm.io/gorm/schema"
)

// TestGMOpsMigration 离线核对 SQL、结构摘要和模型注释、主键、索引，防止单边修改漏过普通单测。
func TestGMOpsMigration(t *testing.T) {
	versions, err := dbmigrate.Catalog("player")
	if err != nil {
		t.Fatal(err)
	}
	if len(versions) < 2 || len(versions[0].Tables) != 19 || len(versions[1].Tables) != 28 {
		t.Fatal("000001 或 000002 业务表数不符")
	}
	base, gm := versions[0], versions[1]
	if base.SQLSHA256 != "986affdb9efdd95b5c62cafacb00b06c7f1957af1c977b2e106218c8cae5395a" ||
		base.SchemaSHA256 != "d7856c97b48cfd20498e656c7ca5b0b791fbef1563664d1555f2fbe79ceb2ec8" {
		t.Fatal("冻结的 000001 被改写")
	}
	for table, ddl := range base.Tables {
		if table != "gm_users" && table != "accounts" && gm.Tables[table] != ddl {
			t.Errorf("000002 意外变更了 %s", table)
		}
	}
	han := regexp.MustCompile(`\p{Han}`)
	for _, m := range []interface{ TableComment() string }{
		model.Account{}, model.GMUser{}, model.GMRole{}, model.GMRolePermission{},
		model.GMOpsPreview{}, model.GMOpsReceipt{}, model.GiftCodeBatch{}, model.GiftCode{},
		model.GiftCodeItem{}, model.GiftCodeRedemption{}, model.OpsSwitch{},
	} {
		s, err := schema.Parse(m, &sync.Map{}, schema.NamingStrategy{})
		if err != nil {
			t.Fatal(err)
		}
		ddl := gm.Tables[s.Table]
		if !han.MatchString(m.TableComment()) || !strings.HasSuffix(ddl, " COMMENT='"+m.TableComment()+"'") {
			t.Errorf("%s 表注释不符", s.Table)
		}
		lines := strings.Split(ddl, "\n")
		indexes := s.ParseIndexes()
		if len(lines) != len(s.DBNames)+len(indexes)+3 {
			t.Errorf("%s 列数或索引数不符", s.Table)
			continue
		}
		for i, name := range s.DBNames {
			line := strings.TrimSuffix(lines[i+1], ",")
			comment := s.FieldsByDBName[name].Comment
			if !strings.HasPrefix(line, "  `"+name+"` ") || !han.MatchString(comment) || !strings.HasSuffix(line, " COMMENT '"+comment+"'") {
				t.Errorf("%s.%s 列顺序或注释不符", s.Table, name)
			}
		}
		// 规范化结构只排序索引之间的展示次序，保留复合键内部列序及唯一性。
		keys := []string{"PRIMARY KEY (`" + strings.Join(s.PrimaryFieldDBNames, "`,`") + "`)"}
		for _, ix := range indexes {
			var fields []string
			for _, field := range ix.Fields {
				fields = append(fields, field.DBName)
			}
			keys = append(keys, strings.TrimSpace(ix.Class+" KEY `"+ix.Name+"` (`"+strings.Join(fields, "`,`")+"`)"))
		}
		slices.Sort(keys)
		if !strings.Contains(ddl, "\n  "+strings.Join(keys, ",\n  ")+"\n)") {
			t.Errorf("%s 主键、二级索引或唯一约束不符", s.Table)
		}
	}
}
