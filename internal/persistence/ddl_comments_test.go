package persistence

import (
	"regexp"
	"strings"
	"testing"

	"github.com/example/mmo-server/gameconfig/pkg/schema"
	"github.com/example/mmo-server/internal/dbschema"
	"gorm.io/driver/mysql"
	"gorm.io/gorm"
)

// TestMySQLDDLComments 离线生成两库的 MySQL 建表语句，防止新增表或字段遗漏中文说明。
func TestMySQLDDLComments(t *testing.T) {
	db, err := gorm.Open(mysql.New(mysql.Config{SkipInitializeWithVersion: true}), &gorm.Config{
		DryRun: true, DisableAutomaticPing: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	pool, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	// 在执行前读取完整 SQL，检查注释确实出现在 DDL 中。
	var ddl string
	if err := db.Callback().Raw().Before("gorm:raw").Register("test:ddl", func(tx *gorm.DB) {
		ddl = tx.Statement.SQL.String()
	}); err != nil {
		t.Fatal(err)
	}
	han := regexp.MustCompile(`\p{Han}`)
	for _, m := range append(playerModels(), schema.Models()...) {
		stmt := &gorm.Statement{DB: db}
		if err := stmt.Parse(m); err != nil {
			t.Fatal(err)
		}
		ddl = ""
		if err := dbschema.WithTableComment(db, m).Migrator().CreateTable(m); err != nil {
			t.Fatal(err)
		}
		model, ok := m.(interface{ TableComment() string })
		if !ok || !han.MatchString(model.TableComment()) || !strings.Contains(ddl, "COMMENT='"+model.TableComment()+"'") {
			t.Errorf("%s 缺少中文表注释", stmt.Table)
		}
		for name, field := range stmt.Schema.FieldsByDBName {
			if !han.MatchString(field.Comment) || !strings.Contains(ddl, "COMMENT '"+field.Comment+"'") {
				t.Errorf("%s.%s 缺少中文字段注释", stmt.Table, name)
			}
		}
	}
}
