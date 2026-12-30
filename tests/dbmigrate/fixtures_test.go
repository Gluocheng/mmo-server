package main

import (
	"database/sql"
	"encoding/json"
	"flag"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"gorm.io/driver/mysql"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

var mode = flag.String("dbmigrate", "", "请从 fixtures、accept、runtime 或 release 专用作业启动")
var develop func(*gorm.DB, string) error

const baseDir = "../../migrations"

type snapshot map[string]string
type manifest struct {
	Role       string
	Version    int
	File       string `json:"-"`
	MySQL      string
	Collation  string
	Tables     map[string]string
	SQLHash    string `json:"sql_sha256"`
	SchemaHash string `json:"schema_sha256"`
}

// latestVersion 显式声明各库当前目标。历史登记和 V1 中断样本始终读取 000001。
func latestVersion(role string) int {
	return map[string]int{"player": 2, "config": 1}[role]
}

// readManifest 保留 V1 中断样本的原始 SQL 及其校验。
func readManifest(t *testing.T, role string) (manifest, string) {
	t.Helper()
	return readVersion(t, role, 1)
}

// readVersion 独立核对各版本号、表数、SQL 原始字节和 Go JSON 编码的结构摘要。
func readVersion(t *testing.T, role string, version int) (manifest, string) {
	t.Helper()
	var m manifest
	key := fmt.Sprintf("%s/%06d", role, version)
	want := map[string]int{"player/000001": 19, "player/000002": 28, "config/000001": 14}[key]
	data, err := os.ReadFile(filepath.Join(baseDir, "manifest", key+".json"))
	must(t, err)
	must(t, json.Unmarshal(data, &m))
	tables, err := json.Marshal(m.Tables)
	must(t, err)
	if want == 0 || len(m.Tables) != want || m.MySQL != "8.0.46" || m.Collation != collation ||
		m.Role != role || m.Version != version || sumBytes(tables) != m.SchemaHash {
		t.Fatal("清单版本、表数或结构摘要不符", key)
	}
	paths, err := filepath.Glob(filepath.Join(baseDir, key+"_*.up.sql"))
	must(t, err)
	if len(paths) != 1 || version == 1 && filepath.Base(paths[0]) != "000001_baseline.up.sql" {
		t.Fatal("迁移文件缺失、重复或基线文件名改变", key)
	}
	m.File = filepath.Base(paths[0])
	raw, err := os.ReadFile(paths[0])
	must(t, err)
	if sumBytes(raw) != m.SQLHash {
		t.Fatal("脚本摘要不符", key)
	}
	return m, string(raw)
}

// applyVersion 仅供原始 SQL 对照及构造历史样本。整版共用一个连接以保留种子事务。
func (d *database) applyVersion(t *testing.T, version int) {
	t.Helper()
	_, raw := readVersion(t, d.role, version)
	db := d.connect(t, d.user, d.pass, d.name)
	defer db.Close()
	conn, err := db.Conn(t.Context())
	must(t, err)
	defer conn.Close()
	for _, q := range strings.Split(strings.TrimSpace(raw), ";\n") {
		if q = strings.TrimSpace(q); q != "" {
			_, err = conn.ExecContext(t.Context(), q)
			must(t, err)
		}
	}
}

// reference 通过本轮独立库账号执行真实开发迁移，始终不拿生产 SQL 库建模。
func (d *database) reference(t *testing.T) {
	t.Helper()
	db := d.connect(t, d.user, d.pass, d.name)
	defer db.Close()
	g, err := gorm.Open(mysql.New(mysql.Config{Conn: db}), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	must(t, err)
	must(t, develop(g, d.role))
}

// rowsOf 对小型样本逐行编码，区分 NULL 和空值，独立于数据库返回顺序。
func rowsOf(t *testing.T, db *sql.DB, q string, args ...any) []string {
	t.Helper()
	rs, err := db.Query(q, args...)
	must(t, err)
	defer rs.Close()
	columns, err := rs.Columns()
	must(t, err)
	var result []string
	for rs.Next() {
		row := make([]any, len(columns))
		dst := make([]any, len(columns))
		for i := range row {
			dst[i] = &row[i]
		}
		must(t, rs.Scan(dst...))
		raw, err := json.Marshal(row)
		must(t, err)
		result = append(result, string(raw))
	}
	must(t, rs.Err())
	slices.Sort(result)
	return result
}

// tableNames 所有对象名都取自本轮临时数据库。
func tableNames(t *testing.T, db *sql.DB) []string {
	t.Helper()
	rs, err := db.Query("SELECT TABLE_NAME FROM information_schema.TABLES WHERE TABLE_SCHEMA=DATABASE() AND TABLE_TYPE='BASE TABLE' ORDER BY TABLE_NAME")
	must(t, err)
	defer rs.Close()
	var names []string
	for rs.Next() {
		var n string
		must(t, rs.Scan(&n))
		names = append(names, n)
	}
	must(t, rs.Err())
	return names
}

var nextID = regexp.MustCompile(" AUTO_INCREMENT=[0-9]+")
var indexLine = regexp.MustCompile(`^(?:PRIMARY KEY|UNIQUE KEY|KEY) `)

// canonical 忽略自增水位和索引之间的展示次序，保留列序、索引列序、注释和完整列定义。
func canonical(ddl string) string {
	var columns, keys []string
	for _, line := range strings.Split(nextID.ReplaceAllString(ddl, ""), "\n") {
		line = strings.TrimSuffix(strings.TrimSpace(line), ",")
		if indexLine.MatchString(line) {
			keys = append(keys, line)
		} else {
			columns = append(columns, line)
		}
	}
	slices.Sort(keys)
	return strings.Join(append(columns, keys...), "\n")
}

// snapshotOf 只在初始参考对照时剔除种子写入时间；拒绝操作则连元数据、更新时间及视图与触发器一起复核。
func snapshotOf(t *testing.T, d *database, modelsOnly, initial bool) snapshot {
	t.Helper()
	result := snapshot{}
	for _, name := range tableNames(t, d.DB) {
		if modelsOnly && (name == "schema_migrations" || name == "mmo_schema_history" || name == "mmo_config_imports") {
			continue
		}
		var table, ddl string
		must(t, d.QueryRow("SHOW CREATE TABLE `"+name+"`").Scan(&table, &ddl))
		q := "SELECT * FROM `" + name + "`"
		if initial {
			ddl = canonical(ddl)
			switch name {
			case "id_sequences":
				q = "SELECT name,next_value FROM id_sequences"
			case "gm_roles":
				q = "SELECT id,code,name,is_builtin,created_at IS NOT NULL,updated_at IS NOT NULL,updated_by FROM gm_roles"
			case "gm_role_permissions":
				q = "SELECT role_code,perm,created_at IS NOT NULL FROM gm_role_permissions"
			}
		}
		result[name] = ddl + "\n" + strings.Join(rowsOf(t, d.DB, q), "\n")
	}
	result["#views"] = strings.Join(rowsOf(t, d.DB, "SELECT TABLE_NAME,VIEW_DEFINITION FROM information_schema.VIEWS WHERE TABLE_SCHEMA=DATABASE()"), "\n")
	result["#triggers"] = strings.Join(rowsOf(t, d.DB, "SELECT TRIGGER_NAME,ACTION_STATEMENT FROM information_schema.TRIGGERS WHERE TRIGGER_SCHEMA=DATABASE()"), "\n")
	return result
}

// compare 避免把实际行值、账号等敏感字段输出到 CI。
func compare(t *testing.T, a, b snapshot) {
	t.Helper()
	for name, v := range a {
		if w, ok := b[name]; !ok || w != v {
			t.Errorf("结构或行集差异 %s", name)
		}
	}
	for name := range b {
		if _, ok := a[name]; !ok {
			t.Errorf("多余对象 %s", name)
		}
	}
}

// count 要求给定数据条件有精确可验证的结果。
func count(t *testing.T, db *sql.DB, q string, n int) {
	t.Helper()
	var got int
	must(t, db.QueryRow(q).Scan(&got))
	if got != n {
		t.Fatalf("%s 得到 %d，预期 %d", q, got, n)
	}
}

// checkInitial 要求模型、正式 SQL 与最新清单三方相符。fixtures 逐版执行已核验的脚本。
func checkInitial(t *testing.T, ref, d *database, cli string) {
	t.Helper()
	m, _ := readVersion(t, d.role, latestVersion(d.role))
	if cli == "" {
		for v := 1; v <= m.Version; v++ {
			d.applyVersion(t, v)
		}
	} else {
		checkNew(t, d, cli)
	}
	if d.role == "player" {
		checkGMSeeds(t, d)
	}
	if got := len(tableNames(t, ref.DB)); got != len(m.Tables) {
		t.Fatalf("开发模型 %d 表，清单要求 %d 表", got, len(m.Tables))
	}
	a, b := snapshotOf(t, ref, true, true), snapshotOf(t, d, true, true)
	compare(t, a, b)
	for name, ddl := range m.Tables {
		if !strings.HasPrefix(a[name], canonical(ddl)+"\n") {
			t.Errorf("%s 与冻结清单不符", name)
		}
	}
	if d.role == "player" {
		count(t, d.DB, "SELECT next_value FROM id_sequences WHERE name='player_id'", 100001)
	} else {
		count(t, d.DB, "SELECT COUNT(*) FROM cfg_version", 0)
	}
	t.Logf("%s 开发库、SQL 库与清单对照 %d 表", d.role, len(m.Tables))
}

// TestIsolatedMySQL 普通单测无参数直接跳过。显式作业缺少桥接、Docker、CLI 或样本一律失败。
func TestIsolatedMySQL(t *testing.T) {
	if *mode == "" {
		t.Skip("显式执行 go run ./tests/dbmigrate fixtures、accept、runtime 或 release")
	}
	if develop == nil || (*mode != "accept" && *mode != "fixtures" && *mode != "runtime" && *mode != "release") {
		t.Fatal("不接受外部目标，请使用专用启动器")
	}
	cli := ""
	if *mode == "accept" || *mode == "runtime" || *mode == "release" {
		cli = filepath.Join(t.TempDir(), "db-migrate.exe")
		c := exec.Command("go", "build", "-mod=readonly", "-o", cli, "./cmd/db-migrate")
		c.Dir = "../.."
		c.Env = cleanEnv(os.Environ())
		out, err := c.CombinedOutput()
		if err != nil {
			t.Fatalf("无法构建正式迁移程序：%s", out)
		}
	} else {
		t.Log("仅验证样本与独立 SQL，不计入 CLI 验收")
	}
	s := start(t)
	if !t.Run("audit", s.enableAudit) {
		t.Fatal("隔离审计未通过自检")
	}
	if *mode == "runtime" {
		runRuntime(t, s, cli)
		return
	}
	if *mode == "release" {
		runRelease(t, s, cli)
		return
	}
	t.Run("DB-08A/interruptFirstDDL", func(t *testing.T) { crashAt(t, s, cli, false) })
	t.Run("DB-08A/interruptClean", func(t *testing.T) { crashAt(t, s, cli, true) })
	for _, role := range []string{"player", "config"} {
		t.Run("DB-01/"+role, func(t *testing.T) {
			ref, d := s.newDB(t, role), s.newDB(t, role)
			ref.reference(t)
			checkInitial(t, ref, d, cli)
		})
	}
	if t.Failed() {
		t.Fatal("初始对照不通过，停止使用该基线")
	}
	exercise(t, s, cli)
}

// TestSnapshotGuards 反向确认对照器能识别索引列互换和列注释变化。
func TestSnapshotGuards(t *testing.T) {
	const ddl = "CREATE TABLE a (\n a int,\n b int COMMENT '字段',\n KEY ix (a,b),\n PRIMARY KEY (a)\n) ENGINE=InnoDB AUTO_INCREMENT=42"
	base := snapshot{"a": canonical(ddl)}
	for _, other := range []string{strings.ReplaceAll(ddl, "(a,b)", "(b,a)"), strings.ReplaceAll(ddl, "字段", "注释变更")} {
		if maps.Equal(base, snapshot{"a": canonical(other)}) {
			t.Fatal("未识别结构漂移")
		}
	}
}
