package dbmigrate

import (
	"strings"
	"testing"
)

// TestIndexIdentity 差异按索引名定位，索引自身的列序、唯一性及主键仍须逐项相同。
func TestIndexIdentity(t *testing.T) {
	ddl := func(keys ...string) string {
		return normalizeDDL("CREATE TABLE `t` (\n  `i` int,\n  `j` int,\n  " + strings.Join(keys, ",\n  ") + "\n) ENGINE=InnoDB")
	}
	primary := "PRIMARY KEY (`i`)"
	key := "KEY `pair` (`i`,`j`)"
	unique := "UNIQUE " + key
	other := "KEY `j_idx` (`j`)"
	w := ddl(primary, unique, other)
	if w != ddl(other, primary, unique) {
		t.Fatal("仅调整不同索引定义的先后不应产生差异")
	}
	for _, tc := range []struct{ want, got, category, name string }{
		{w, ddl(primary, key, other), "changed_index", "pair"},
		{ddl(key, primary, other), w, "changed_index", "pair"},
		{w, ddl(other, primary), "missing_index", "pair"},
		{ddl(other, primary), w, "extra_index", "pair"},
		{w, ddl(unique, other), "missing_index", "PRIMARY"},
		{ddl(unique, other), w, "extra_index", "PRIMARY"},
		{w, ddl("PRIMARY KEY (`j`)", unique, other), "changed_index", "PRIMARY"},
		{w, ddl(primary, "UNIQUE KEY `pair` (`j`,`i`)", other), "changed_index", "pair"},
	} {
		d := Diagnose(schemaDifference("t", tc.want, tc.got))
		if d.Code != 3 || d.Category != tc.category || d.Object != "t."+tc.name {
			t.Errorf("应定位 %s %s 实得 %+v", tc.category, tc.name, d)
		}
	}
}
