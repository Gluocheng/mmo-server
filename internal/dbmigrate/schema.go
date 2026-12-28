package dbmigrate

import (
	"context"
	"database/sql"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/example/mmo-server/migrations"
)

// State 区分真正空库、未登记存量库和受管库，不以单表是否存在推测版本。
type State struct {
	Kind    string `json:"state"`
	Current int    `json:"current"`
	Dirty   bool   `json:"dirty"`
	history string
}

// HistoryState 未查到版本或历史时不能把未核验当成匹配。
func (s State) HistoryState() string {
	if s.history == "" {
		return "unknown"
	}
	return s.history
}

// InvalidState 表示库本身通过检查，但当前状态不能执行请求的动作。
func InvalidState() error {
	return mismatch("state_mismatch", "state", "当前状态不满足动作前提，存量须单独登记且只能登记一次")
}

// exactGrant 只接受与目标同名的授权。仅在通配模式下反斜线才转义下划线。
// 发布单限定库名为字母、数字、下划线和连字符，不推断其他通配模式。
func exactGrant(scope, database string, partial bool) bool {
	if !partial {
		scope = strings.ReplaceAll(scope, `\_`, "_")
	}
	return scope == database
}

// checkVisibility 只认当前账号直接授权。开启部分撤权后，全局权限无法证明目标库可见。
// 多个库级模式同时命中时 MySQL 可能只采用其一，不能把不同模式的权限拼在一起。
func checkVisibility(ctx context.Context, c *sql.Conn) error {
	const grants = `SELECT @@global.partial_revokes,DATABASE(),scope_name,privilege_type FROM (
 SELECT grantee,NULL AS scope_name,privilege_type FROM information_schema.user_privileges
 WHERE @@global.partial_revokes=0
 UNION ALL
 SELECT grantee,table_schema,privilege_type FROM information_schema.schema_privileges
 WHERE BINARY table_schema=BINARY DATABASE()
 OR (@@global.partial_revokes=0 AND BINARY DATABASE() LIKE BINARY table_schema ESCAPE 0x5C)
 ) AS p WHERE BINARY grantee=BINARY CONCAT(CHAR(39),REPLACE(CURRENT_USER(),'@',CONCAT(CHAR(39),'@',CHAR(39))),CHAR(39))`
	rows, err := c.QueryContext(ctx, grants)
	if err != nil {
		return err
	}
	defer rows.Close()
	global, local := map[string]bool{}, map[string]bool{}
	var pattern string
	var ambiguous bool
	for rows.Next() {
		var partial bool
		var database, privilege string
		var scope sql.NullString
		if err := rows.Scan(&partial, &database, &scope, &privilege); err != nil {
			return err
		}
		if !scope.Valid {
			if !partial {
				global[privilege] = true
			}
			continue
		}
		if !exactGrant(scope.String, database, partial) || pattern != "" && pattern != scope.String {
			ambiguous = true
		}
		pattern = scope.String
		local[privilege] = true
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, privilege := range []string{"SELECT", "TRIGGER", "EVENT", "EXECUTE"} {
		if !global[privilege] && (ambiguous || !local[privilege]) {
			return mismatch("metadata_visibility", "information_schema."+privilege, "无法确认元数据可见性，请核对目标库直接授权 "+privilege+" 及库名转义")
		}
	}
	return nil
}

// inventory 先盘点全部用户对象；视图、触发器、事件及存储程序均不属于 V1。
func inventory(ctx context.Context, c *sql.Conn, collation string) (map[string]bool, error) {
	if err := checkVisibility(ctx, c); err != nil {
		return nil, err
	}
	var actual, engine string
	if err := c.QueryRowContext(ctx, "SELECT @@collation_database,@@default_storage_engine").Scan(&actual, &engine); err != nil {
		return nil, err
	}
	if actual != collation {
		return nil, mismatch("collation", "collation_database", "库排序规则与清单不匹配")
	}
	if engine != "InnoDB" {
		return nil, mismatch("storage_engine", "default_storage_engine", "默认引擎必须是 InnoDB")
	}
	const query = `SELECT table_type,table_name FROM information_schema.tables WHERE table_schema=DATABASE()
 UNION ALL SELECT 'trigger',trigger_name FROM information_schema.triggers WHERE trigger_schema=DATABASE()
 UNION ALL SELECT 'event',event_name FROM information_schema.events WHERE event_schema=DATABASE()
 UNION ALL SELECT 'routine',routine_name FROM information_schema.routines WHERE routine_schema=DATABASE()`
	rows, err := c.QueryContext(ctx, query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	names := make(map[string]bool)
	for rows.Next() {
		var kind, name string
		if err = rows.Scan(&kind, &name); err != nil {
			return nil, err
		}
		if !safeName.MatchString(name) {
			return nil, mismatch("unexpected_object", kind, "存在非基线对象 "+kind)
		}
		if kind != "BASE TABLE" {
			return nil, mismatch("unexpected_object", name, "存在非基线对象 "+kind+" "+name)
		}
		names[name] = true
	}
	return names, rows.Err()
}

var counter = regexp.MustCompile("^([)] ENGINE=InnoDB) AUTO_INCREMENT=[0-9]+")

// normalizeDDL 仅移除动态计数器、规范索引定义顺序；保留列序、属性、索引内部顺序和注释。
func normalizeDDL(ddl string) string {
	lines := strings.Split(ddl, "\n")
	n := len(lines) - 1
	if n < 2 {
		return ddl
	}
	first := n
	for i := 1; i < n; i++ {
		lines[i] = strings.TrimSuffix(lines[i], ",")
		if first == n && !strings.HasPrefix(lines[i], "  \x60") {
			first = i
		}
	}
	sort.Strings(lines[first:n])
	return lines[0] + "\n" + strings.Join(lines[1:n], ",\n") + "\n" + counter.ReplaceAllString(lines[n], "$1")
}

// compareTables 仅将已核验的内嵌标识符拼到 SHOW 语句，错误只显示对象路径。
func compareTables(ctx context.Context, c *sql.Conn, names map[string]bool, want map[string]string) error {
	if err := checkDefinitions(ctx, c, names, want); err != nil {
		return err
	}
	for _, name := range slices.Sorted(maps.Keys(names)) {
		if _, ok := want[name]; !ok {
			return mismatch("extra_table", name, "多余表 "+name)
		}
	}
	return nil
}

// checkDefinitions 仅检查指定子集，便于在读取版本前单独核对元数据。
func checkDefinitions(ctx context.Context, c *sql.Conn, names map[string]bool, want map[string]string) error {
	for _, name := range slices.Sorted(maps.Keys(want)) {
		if !names[name] {
			return mismatch("missing_table", name, "缺表 "+name)
		}
		var table, ddl string
		if err := c.QueryRowContext(ctx, "SHOW CREATE TABLE `"+name+"`").Scan(&table, &ddl); err != nil {
			return err
		}
		got := normalizeDDL(ddl)
		if got != want[name] {
			return schemaDifference(name, want[name], got)
		}
	}
	return nil
}

// indexDefinitions 忽略不同索引之间的排列，保留每个索引的种类、列序以及全部属性。
// 此映射仅用于定位，最终拒绝仍由完整 DDL 比较决定。
func indexDefinitions(lines []string) map[string]string {
	definitions := make(map[string]string)
	for _, line := range lines {
		line = strings.TrimSuffix(strings.TrimSpace(line), ",")
		if strings.HasPrefix(line, "PRIMARY KEY ") {
			definitions["PRIMARY"] = line
			continue
		}
		before, rest, ok := strings.Cut(line, "`")
		if !ok || !strings.HasSuffix(before, "KEY ") {
			continue
		}
		name, _, ok := strings.Cut(rest, "`")
		if ok && safeName.MatchString(name) {
			definitions[name] = line
		}
	}
	return definitions
}

// indexDifference 先按名称对齐，避免同名 KEY 变成 UNIQUE KEY 后误把排序邻居当作变化项。
func indexDifference(expected, actual []string) (string, string) {
	want, got := indexDefinitions(expected), indexDefinitions(actual)
	for _, name := range slices.Sorted(maps.Keys(want)) {
		if def, ok := got[name]; !ok {
			return "missing_index", name
		} else if def != want[name] {
			return "changed_index", name
		}
	}
	for _, name := range slices.Sorted(maps.Keys(got)) {
		if _, ok := want[name]; !ok {
			return "extra_index", name
		}
	}
	return "", ""
}

// schemaDifference 定位首项定义差异。实际库只允许回显安全的对象名。
func schemaDifference(table, want, got string) error {
	actual := strings.Split(got, "\n")
	expected := strings.Split(want, "\n")
	category, object := "schema_drift", table
	for i, line := range expected {
		if i < len(actual) && strings.TrimSuffix(actual[i], ",") == strings.TrimSuffix(line, ",") {
			continue
		}
		change := "changed_"
		if len(actual) > len(expected) {
			change = "extra_"
			line = actual[i]
		} else if len(actual) < len(expected) {
			change = "missing_"
		}
		if strings.HasPrefix(line, ") ENGINE=") {
			category, object = "table_options", table+".TABLE_OPTIONS"
			if i < len(actual) {
				before, _, _ := strings.Cut(line, " COMMENT=")
				after, _, _ := strings.Cut(actual[i], " COMMENT=")
				if before == after {
					category, object = "table_comment", table+".TABLE_COMMENT"
				}
			}
			break
		}
		if !strings.HasPrefix(line, "  `") {
			if kind, name := indexDifference(expected, actual); name != "" {
				category, object = kind, table+"."+name
			}
			break
		}
		words := strings.Split(line, "`")
		if len(words) > 2 && safeName.MatchString(words[1]) {
			object = table + "." + words[1]
			if strings.TrimSpace(words[0]) == "" {
				category = change + "column"
				if change == "changed_" {
					before, _, _ := strings.Cut(line, " COMMENT ")
					after, _, _ := strings.Cut(actual[i], " COMMENT ")
					if strings.TrimSuffix(before, ",") == strings.TrimSuffix(after, ",") {
						category = "column_comment"
					}
				}
			}
			break
		}
		break
	}
	return mismatch(category, object, "结构漂移 "+object)
}

// metadata 按库角色筛选固定元数据，配置库回执不可出现在业务库。
func metadata(role string) (map[string]string, error) {
	m, err := loadManifest("metadata", "metadata", 1)
	if err != nil {
		return nil, err
	}
	// 两份元数据建表脚本按固定次序合并原始字节，执行驱动创建版本表前即核验。
	history, e1 := migrations.Files.ReadFile("metadata/history.sql")
	imports, e2 := migrations.Files.ReadFile("metadata/imports.sql")
	if e1 != nil || e2 != nil || digest(append(history, imports...)) != m.SQLSHA256 {
		return nil, invalid("manifest_digest", "manifest.metadata", "内嵌元数据 SQL 摘要不匹配")
	}
	if role == "player" {
		delete(m.Tables, "mmo_config_imports")
	}
	return m.Tables, nil
}

// Inspect 只读预检，返回的状态仅在 err 为空时可用于执行决策。
func Inspect(ctx context.Context, c *sql.Conn, r Release, role string, after bool) (State, error) {
	state := State{Kind: "unknown"}
	versions, err := Catalog(role)
	if err != nil {
		return state, err
	}
	names, err := inventory(ctx, c, versions[0].Collation)
	if err != nil {
		return state, err
	}
	if len(names) == 0 {
		state.Kind = "empty"
		state.history = "absent"
		if role == "config" && r.Content.Before.Version != 0 {
			return state, mismatch("content_version", "cfg_version.version", "空库与导入前内容版本冲突")
		}
		return state, nil
	}
	meta, err := metadata(role)
	if err != nil {
		return state, err
	}
	found := 0
	for name := range meta {
		if names[name] {
			found++
		}
	}
	switch found {
	case 0:
		state.Kind = "legacy"
		state.history = "absent"
		if err = compareTables(ctx, c, names, versions[0].Tables); err != nil {
			return state, err
		}
	case len(meta):
		state.Kind = "managed"
		// 在读版本和历史之前排除同名伪表，缺列同样属于结构差异。
		if err = checkDefinitions(ctx, c, names, meta); err != nil {
			return state, err
		}
		if err = readVersion(ctx, c, &state); err != nil {
			return state, err
		}
		if state.Current < 1 || state.Current > len(versions) {
			return state, mismatch("schema_version", "schema_migrations.version", "schema_migrations 未知版本")
		}
		if err = checkHistory(ctx, c, versions[:state.Current]); err != nil {
			if code, _ := Describe(err); code == 3 {
				state.history = "mismatch"
			}
			return state, err
		}
		for name := range meta {
			delete(names, name)
		}
		state.history = "matched"
		if err = compareTables(ctx, c, names, versions[state.Current-1].Tables); err != nil {
			return state, err
		}
	default:
		for _, name := range slices.Sorted(maps.Keys(meta)) {
			if !names[name] {
				return state, mismatch("metadata_incomplete", name, "迁移元数据缺少 "+name)
			}
		}
	}
	return state, verifyData(ctx, c, r, role, state.Kind == "managed", after)
}

// readVersion 聚合时同时核对行数，防止空表、多行被 LIMIT 1 隐藏。
func readVersion(ctx context.Context, c *sql.Conn, state *State) error {
	var rows, dirty int
	err := c.QueryRowContext(ctx, "SELECT COUNT(*),COALESCE(MAX(version),0),COALESCE(MAX(dirty),0) FROM schema_migrations").Scan(&rows, &state.Current, &dirty)
	if err != nil {
		return err
	}
	state.Dirty = dirty != 0
	if rows != 1 {
		return mismatch("version_cardinality", "schema_migrations", fmt.Sprintf("schema_migrations 必须恰有一行，实际 %d 行", rows))
	}
	if state.Dirty {
		return mismatch("dirty", "schema_migrations.dirty", "schema_migrations 处于 dirty 状态")
	}
	return nil
}

// checkHistory 核对已成功的整个连续前缀，不能用清洁的当前版掩盖缺失历史。
func checkHistory(ctx context.Context, c *sql.Conn, versions []Manifest) error {
	rows, err := c.QueryContext(ctx, "SELECT version,db_role,file_name,sql_sha256,schema_sha256,action,release_id FROM mmo_schema_history ORDER BY version")
	if err != nil {
		return err
	}
	defer rows.Close()
	n := 0
	for rows.Next() {
		var v int
		var role, file, sqlHash, schemaHash, action, id string
		if err = rows.Scan(&v, &role, &file, &sqlHash, &schemaHash, &action, &id); err != nil {
			return err
		}
		if n >= len(versions) || v != n+1 {
			return mismatch("history_gap", "mmo_schema_history.version", "mmo_schema_history 断号或多余版本")
		}
		m := versions[n]
		// 只定位历史中不匹配的字段，不回显数据库内可能被篡改的原值。
		field := ""
		switch {
		case m.Role != role:
			field = "db_role"
		case m.File != file:
			field = "file_name"
		case m.SQLSHA256 != sqlHash:
			field = "sql_sha256"
		case m.SchemaSHA256 != schemaHash:
			field = "schema_sha256"
		case !releaseID.MatchString(id):
			field = "release_id"
		case action != "up" && action != "reconcile" && !(action == "baseline" && v == 1):
			field = "action"
		}
		if field != "" {
			return mismatch("history_mismatch", "mmo_schema_history."+field, fmt.Sprintf("mmo_schema_history 第 %d 版 %s 不符", v, field))
		}
		n++
	}
	if err = rows.Err(); err != nil {
		return err
	}
	if n != len(versions) {
		return mismatch("history_missing", "mmo_schema_history", "mmo_schema_history 缺失成功记录")
	}
	return nil
}

// VerifyHead 供后续节点启动检查使用，须在已绑定的连接上运行，不创建版本表。
func VerifyHead(ctx context.Context, c *sql.Conn, role string) error {
	list, err := Catalog(role)
	if err != nil {
		return err
	}
	var state State
	if err = readVersion(ctx, c, &state); err != nil {
		return err
	}
	if state.Current != len(list) {
		return mismatch("schema_version", "schema_migrations.version", "结构版本不兼容")
	}
	return checkHistory(ctx, c, list)
}

// FinishStep 在锁内先验真再写成功历史；中断留下历史缺口，下一次普通升级会拒绝。
func FinishStep(ctx context.Context, c *sql.Conn, r Release, m Manifest, action string) error {
	var state State
	if err := readVersion(ctx, c, &state); err != nil {
		return err
	}
	if state.Current != m.Version {
		return mismatch("version_step", "schema_migrations.version", "迁移后版本未按预期推进")
	}
	names, err := inventory(ctx, c, m.Collation)
	if err != nil {
		return err
	}
	want, err := metadata(m.Role)
	if err != nil {
		return err
	}
	maps.Copy(want, m.Tables)
	if err = compareTables(ctx, c, names, want); err != nil {
		return err
	}
	if err = verifyData(ctx, c, r, m.Role, true, false); err != nil {
		return err
	}
	list, err := Catalog(m.Role)
	if err != nil {
		return err
	}
	if err = checkHistory(ctx, c, list[:m.Version-1]); err != nil {
		return err
	}
	_, err = c.ExecContext(ctx, `INSERT INTO mmo_schema_history (version,db_role,file_name,sql_sha256,schema_sha256,action,release_id)
 VALUES (?,?,?,?,?,?,?)`, m.Version, m.Role, m.File, m.SQLSHA256, m.SchemaSHA256, action, r.ID)
	if err != nil {
		return err
	}
	return checkHistory(ctx, c, list[:m.Version])
}
