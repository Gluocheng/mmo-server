package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type invocation struct {
	d                         *database
	cli, dir, env, user, pass string
	release                   map[string]any
	noParseTime               bool
}

// newRun 独立构造发布单。绑定来自容器内部探测和创建库记录，永远不反查待测 DSN。
func newRun(t *testing.T, d *database, cli string, existing bool) *invocation {
	t.Helper()
	env := "isolated-" + d.nonce
	content := map[string]any{"version": 0, "tables": map[string]any{}}
	if existing && d.role == "config" {
		content = oldDigest()
	}
	release := map[string]any{"env": env, "release_id": "test-" + token(8), "content": map[string]any{
		"import": false, "before": content, "after": content,
	}}
	for _, role := range []string{"player", "config"} {
		m, _ := readVersion(t, role, latestVersion(role))
		name := d.name
		if role != d.role {
			name += "peer"
		}
		release[role] = map[string]any{"server_uuid": d.uuid, "database": name, "version": m.Version,
			"sql_sha256": m.SQLHash, "schema_sha256": m.SchemaHash}
	}
	return &invocation{d: d, cli: cli, dir: t.TempDir(), env: env, user: d.user, pass: d.pass, release: release}
}

// oldDigest 根据固定输入推导期望值，不读取待测库。
func oldDigest() map[string]any {
	tables := map[string]any{}
	for k, row := range map[string]string{
		"cfg_bag_type": `[1,"通用",32]`,
		"cfg_item":     `[1001,"测试道具","material",99,true,false,"none",1,0,0]`,
	} {
		tables[k] = map[string]any{"rows": 1, "sha256": fmt.Sprintf("%x", sha256.Sum256([]byte(row+"\n")))}
	}
	return map[string]any{"version": 7, "tables": tables}
}

// command 运行新构建的迁移二进制。独立空工作目录防止读取仓库 profile。
func (r *invocation) command(t *testing.T, args ...string) *exec.Cmd {
	t.Helper()
	key := "dsn"
	if r.d.role == "config" {
		key = "config_dsn"
	}
	profile := map[string]any{"env": r.env, "mysql": map[string]any{"schema_mode": "versioned", key: r.cliDSN(t)}}
	for file, data := range map[string]any{"profile.json": profile, "release.json": r.release} {
		raw, err := json.Marshal(data)
		must(t, err)
		must(t, os.WriteFile(filepath.Join(r.dir, file), raw, 0600))
	}
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	t.Cleanup(cancel)
	cmd := exec.CommandContext(ctx, r.cli, append(args, "-profile=profile.json", "-release-file=release.json", "-db="+r.d.role)...)
	cmd.Dir = r.dir
	cmd.Env = append(cleanEnv(os.Environ()), "MMO_DEPLOY_ENV="+r.env)
	return cmd
}

// mark 使用服务器时钟划分每次调用，以免测试进程和容器时区或时钟漂移。
func (d *database) mark(t *testing.T) string {
	t.Helper()
	var start string
	must(t, d.QueryRow("SELECT CAST(NOW(6) AS CHAR)").Scan(&start))
	return start
}

// check 同时验证进程退出码、结构化记录、语句类别及零写入前后状态。
func (r *invocation) check(t *testing.T, code int, noWrite bool, args ...string) diagnostic {
	t.Helper()
	var before snapshot
	if noWrite {
		before = snapshotOf(t, r.d, false, false)
	}
	start := r.d.mark(t)
	cmd := r.command(t, args...)
	out, err := cmd.CombinedOutput()
	if cmd.ProcessState == nil {
		t.Fatal(err)
	}
	actual := cmd.ProcessState.ExitCode()
	reads, writes := r.d.audit(t, r.user, start)
	if noWrite {
		compare(t, before, snapshotOf(t, r.d, false, false))
		if writes != 0 {
			t.Errorf("%v 出现未核准命令 %d 次", args, writes)
		}
	}
	msg := strings.TrimSpace(string(out))
	if strings.Contains(msg, r.pass) || strings.Contains(msg, "@tcp(") {
		t.Fatal("CLI 输出泄漏连接参数")
	}
	got, valid := validateReport(out, code, args[0], r.d.role, reads)
	if actual != code || !valid {
		t.Fatalf("%v 期望退出 %d 且有匹配的 JSON 和查询证据，实际 %d，读取 %d 次，%s", args, code, actual, reads, msg)
	}
	t.Logf("%s %v exit=%d 实际只读=%d 非只读或未知=%d", r.d.role, args, actual, reads, writes)
	return got
}

// diagnostic 同时限定错误类别和对象，不依赖可读提示的具体中文措辞。
type diagnostic struct{ category, object string }

// validateReport 拒绝任意 JSON、伪造退出码和与实际请求无关的诊断。
func validateReport(out []byte, code int, action, role string, reads int) (diagnostic, bool) {
	var report struct {
		Action, DB, Stage, Error, Category, Object string
		Code                                       *int
		Violations                                 int64
	}
	if json.Unmarshal(out, &report) != nil || report.Code == nil || *report.Code != code || report.Stage == "" {
		return diagnostic{}, false
	}
	if report.Stage != "arguments" && (report.Action != action || report.DB != role) {
		return diagnostic{}, false
	}
	got := diagnostic{report.Category, report.Object}
	if code == 0 {
		return got, reads > 0 && report.Error == "" && got == (diagnostic{}) &&
			(report.Stage == "preflight" || report.Stage == "locked-preflight" || report.Stage == "postcheck")
	}
	if got.category == "" || got.object == "" || strings.TrimSpace(report.Error) == "" || got.category == "invalid_rows" && report.Violations < 1 {
		return diagnostic{}, false
	}
	// 参数、发布单和连接配置错误在首次查询前返回。实例或自动提交错误须有实际绑定查询。
	switch code {
	case 2:
		stages := map[string]string{
			"invalid_arguments": "arguments", "duplicate_binding": "release", "release_identity": "release",
			"database_mismatch": "profile", "instance_mismatch": "binding", "autocommit": "binding",
		}
		return got, stages[got.category] == report.Stage && (reads > 0) == (report.Stage == "binding")
	case 3:
		return got, report.Stage == "preflight" && reads > 0
	case 4:
		return got, report.Stage == "lock" && reads > 0
	}
	return diagnostic{}, false
}

// reject 只有类别与对象均精确匹配才认可拒绝。必须独立证明零写入。
func (r *invocation) reject(t *testing.T, code int, want diagnostic, args ...string) {
	t.Helper()
	got := r.check(t, code, true, args...)
	if got != want {
		// 退出码与审计已核验。定位错误也判失败，并继续收集同一现场下另一个动作的诊断。
		t.Errorf("%v 缺少预期诊断 %v，实际 %v", args, want, got)
	}
}

// TestReportValidation 拒绝只有返回码、错误角色、非预期动作、缺失对象或无异常行的诊断。
func TestReportValidation(t *testing.T) {
	const record = `{"stage":"preflight","db":"player","action":"verify","code":3,"category":"invalid_rows","object":"players.active_name","violations":1,"error":"异常行"}`
	got, ok := validateReport([]byte(record), 3, "verify", "player", 1)
	if !ok || got != (diagnostic{"invalid_rows", "players.active_name"}) {
		t.Fatal("未识别有效诊断")
	}
	for _, raw := range []string{`{}`, `null`, `{"code":3}`,
		strings.Replace(record, "player", "config", 1), strings.Replace(record, "verify", "up", 1),
		strings.Replace(record, "invalid_rows", "", 1), strings.Replace(record, "players.active_name", "", 1),
		strings.Replace(record, "异常行", "", 1), strings.Replace(record, ":3", ":0", 1), strings.Replace(record, ":1", ":0", 1)} {
		if _, ok := validateReport([]byte(raw), 3, "verify", "player", 1); ok {
			t.Fatal("误接受诊断", raw)
		}
	}
	const binding = `{"stage":"binding","db":"player","action":"up","code":2,"category":"instance_mismatch","object":"server_uuid","error":"实例不符"}`
	if _, ok := validateReport([]byte(binding), 2, "up", "player", 0); ok {
		t.Fatal("未实际查询实例也被认可")
	}
	const disabled = `{"stage":"binding","db":"config","action":"baseline","code":2,"category":"autocommit","object":"session.autocommit","error":"会话未自动提交"}`
	if _, ok := validateReport([]byte(disabled), 2, "baseline", "config", 0); ok {
		t.Fatal("未实际查询自动提交状态也被认可")
	}
	if _, ok := validateReport([]byte(strings.Replace(disabled, "binding", "profile", 1)), 2, "baseline", "config", 1); ok {
		t.Fatal("配置解析失败冒充自动提交拒绝")
	}
}
