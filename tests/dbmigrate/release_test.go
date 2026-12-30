package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// releaseBuild 保存本轮构建的真实发布器和 GM。测试签核绑定其字节，不声称构建或部署 OCI 镜像。
type releaseBuild struct {
	*runtimeLab
	image  string
	target map[string]manifest
}

// sumBytes 统一按实际文件字节计算证据摘要。
func sumBytes(raw []byte) string { return fmt.Sprintf("%x", sha256.Sum256(raw)) }

// fileSum 不在内存或日志中保留二进制、备份和发布单内容。
func fileSum(t *testing.T, path string) string {
	t.Helper()
	f, e := os.Open(path)
	must(t, e)
	defer f.Close()
	h := sha256.New()
	_, e = io.Copy(h, f)
	must(t, e)
	return fmt.Sprintf("%x", h.Sum(nil))
}

// buildRelease 在两库各自的正式版本之后追加测试专用版本，避免覆盖真实迁移。
// 仅改变表注释，便于独立按表名确认升级和恢复结果，且不会改变业务读写语义。
func (l *runtimeLab) buildRelease(t *testing.T, label string, roles ...string) *releaseBuild {
	t.Helper()
	target := map[string]manifest{}
	temp := t.TempDir()
	overlay := map[string]string{}
	root, e := filepath.Abs(baseDir)
	must(t, e)
	for _, role := range roles {
		m, _ := readVersion(t, role, latestVersion(role))
		m.Version++
		table := map[string]string{"player": "accounts", "config": "cfg_item"}[role]
		name := fmt.Sprintf("%06d_release_probe.up.sql", m.Version)
		comment := "release_probe_" + role
		sql := []byte("ALTER TABLE `" + table + "` COMMENT='" + comment + "';\n")
		ddl := m.Tables[table]
		offset := strings.LastIndex(ddl, " COMMENT='")
		if offset <= 0 || !strings.HasSuffix(ddl, "'") {
			t.Fatal("冻结表注释与升级样本不兼容")
		}
		m.Tables[table] = ddl[:offset] + " COMMENT='" + comment + "'"
		raw, e := json.Marshal(m.Tables)
		must(t, e)
		m.SQLHash = sumBytes(sql)
		m.SchemaHash = sumBytes(raw)
		target[role] = m
		path := filepath.Join(temp, role+".sql")
		must(t, os.WriteFile(path, sql, 0600))
		overlay[filepath.Join(root, role, name)] = path
		overlay[filepath.Join(root, "manifest", role, fmt.Sprintf("%06d.json", m.Version))] = saveJSON(t, temp, role+".json", map[string]any{
			"mysql": "8.0.46", "collation": collation, "version": m.Version, "role": role, "tables": m.Tables, "schema_sha256": m.SchemaHash, "sql_sha256": m.SQLHash})
	}
	build := *l
	build.dir = temp
	args := []string{"-ldflags=-buildid=" + label}
	if len(overlay) > 0 {
		args = append(args, "-overlay="+saveJSON(t, temp, "build.json", map[string]any{"Replace": overlay}))
	}
	build.buildPrograms(t, append(args, "./cmd/db-release", "./cmd/gm")...)
	return &releaseBuild{&build, fileSum(t, build.executable("gm")), target}
}

type releasePair struct {
	p, c            *database
	state, env      string
	checks, writers map[string]credential
}

// releasePair 为每个库和角色分配独立账号。检查权限不含写表权，迁移账号不能跨库。
func newPair(t *testing.T, p, c *database) *releasePair {
	t.Helper()
	pair := &releasePair{p, c, t.TempDir(), "isolated-" + p.nonce, map[string]credential{}, map[string]credential{}}
	for _, d := range []*database{p, c} {
		const read = "SELECT,TRIGGER,EVENT,EXECUTE"
		for k, priv := range []string{read, read + ",CREATE,ALTER,INDEX,INSERT,UPDATE,DELETE"} {
			u, pw := d.account(t, priv, "*")
			group := pair.checks
			if k == 1 {
				group = pair.writers
			}
			group[d.role] = credential{u, pw}
			var n int
			must(t, d.admin.QueryRow("SELECT COUNT(*) FROM information_schema.schema_privileges WHERE grantee=? AND table_schema<>?", "'"+u+"'@'%'", d.name).Scan(&n))
			if n != 0 {
				t.Fatal("单库身份存在跨库授权")
			}
		}
	}
	return pair
}

type releaseRun struct {
	*releasePair
	build                                   *releaseBuild
	id, mode, dir, data, evidence, baseline string
	handover                                string
	doc                                     map[string]any
	importer                                credential
	compatible                              bool
	profiles                                map[string]string
}

// plan 为每次发布固定两个目标的版本、摘要、库名和预期配表。原单重启始终复用同份文件内容。
func (p *releasePair) plan(t *testing.T, b *releaseBuild, imp, previous *importJob) *releaseRun {
	t.Helper()
	base := newRun(t, p.p, b.migrate, false)
	doc := base.release
	r := &releaseRun{releasePair: p, build: b, id: doc["release_id"].(string), mode: "deploy", dir: base.dir, doc: doc, compatible: true, profiles: map[string]string{}}
	if imp != nil {
		r.id = imp.id
		r.data = imp.data
		r.importer = credential{imp.user, imp.pass}
		doc["release_id"] = imp.id
		doc["content"] = imp.release["content"]
	} else if previous != nil {
		snapshot := previous.release["content"].(map[string]any)["after"]
		doc["content"] = map[string]any{"import": false, "before": snapshot, "after": snapshot, "previous_release_id": previous.id}
	}
	for _, d := range []*database{p.p, p.c} {
		role := d.role
		binding := doc[role].(map[string]any)
		binding["database"] = d.name
		if m, ok := b.target[role]; ok {
			binding["version"] = m.Version
			binding["sql_sha256"] = m.SQLHash
			binding["schema_sha256"] = m.SchemaHash
		}
		r.profile(t, role+"-profile", d, p.checks[role])
		r.profile(t, role+"-write", d, p.writers[role])
	}
	if imp != nil {
		r.profile(t, "import-profile", p.c, r.importer)
	}
	return r
}

// profile 只向 CLI 提供本轮对象派生的地址。交换反例也只在这两个库之间交换。
func (r *releaseRun) profile(t *testing.T, key string, d *database, u credential) {
	t.Helper()
	field := "config_dsn"
	if strings.HasPrefix(key, "player-") {
		field = "dsn"
	}
	r.profiles[key] = saveJSON(t, r.dir, key+".json", map[string]any{"env": r.env, "mysql": map[string]any{"schema_mode": "versioned", field: d.dsn(u.User, u.Pass, d.name)}})
}

// command 每个动作都是新启动的正式 db-release 进程。状态目录只能来自 t.TempDir。
func (r *releaseRun) command(t *testing.T, action string) *exec.Cmd {
	t.Helper()
	doc := saveJSON(t, r.dir, "release.json", r.doc)
	signed := saveJSON(t, r.dir, "artifact.json", map[string]any{"release_id": r.id, "image_sha256": r.build.image, "release_sha256": fileSum(t, doc), "schema_mode": "versioned", "compatible": r.compatible, "mode": r.mode})
	args := []string{action, "-release-file=" + doc, "-state-dir=" + r.state, "-image-sha256=" + r.build.image, "-artifact=" + signed, "-mode=" + r.mode, "-image-tag=test-" + r.id}
	for k, path := range r.profiles {
		if k == "player-profile" || k == "config-profile" || action == "apply" && r.mode == "deploy" {
			args = append(args, "-"+k+"="+path)
		}
	}
	if r.data != "" {
		args = append(args, "-data-dir="+r.data)
	}
	if r.baseline != "" {
		args = append(args, "-baseline="+r.baseline)
	}
	if action == "begin" && r.handover != "" {
		args = append(args, "-handover="+r.handover)
	}
	if action == "apply" {
		if r.evidence == "" {
			t.Fatal("缺少本轮真实备份证据")
		}
		args = append(args, "-evidence="+r.evidence)
	}
	if action == "finish" {
		args = append(args, "-smoke-passed")
	}
	return limitedCommand(t, r.dir, r.env, r.build.executable("db-release"), args...)
}

type releaseLog struct {
	Env, Active, Current, Previous string
	Runs                           map[string]struct {
		Stage, Image, Mode, Evidence, Inventory                             string
		Fingerprint, Release, Target, Handover, Predecessor, Successor, Tag string
		Player, Config                                                      int
		Importing, Ready, Finished                                          bool
	}
}

// journal 不读取工作区的成功标签，直接解析本轮作业独占目录中的持久化状态。
func (r *releaseRun) journal(t *testing.T) releaseLog {
	t.Helper()
	data, e := os.ReadFile(filepath.Join(r.state, sumBytes([]byte(r.env))+".json"))
	must(t, e)
	var j releaseLog
	must(t, json.Unmarshal(data, &j))
	if j.Env != r.env || j.Runs[r.id].Image != r.build.image || j.Runs[r.id].Mode != r.mode {
		t.Fatal("发布日志环境、身份或镜像不符")
	}
	return j
}

// audit 逐身份核对检查器、两份写凭证和配置导入器。只读拒绝不允许任何未知语句。
func (r *releaseRun) audit(t *testing.T, at string, readonly bool) {
	t.Helper()
	for _, d := range []*database{r.p, r.c} {
		_, blocked := d.audit(t, r.checks[d.role].User, at)
		if blocked != 0 {
			t.Error("检查身份出现非只读语句", d.role)
		}
		if readonly {
			_, blocked = d.audit(t, r.writers[d.role].User, at)
			if blocked != 0 {
				t.Error("只读阶段写身份有未核准语句", d.role)
			}
		}
	}
	if readonly && r.importer.User != "" {
		if _, blocked := r.c.auditFor(t, r.importer.User, at, r.id); blocked != 0 {
			t.Error("只读阶段发生配表写入")
		}
	}
}

type releaseReport struct {
	Code                           *int
	Stage, Category, Object, Error string
	Ready                          *bool
	Player                         int `json:"player_version"`
	Config                         int `json:"config_version"`
}

// run 同时检查进程、结构化诊断和独立会话。失败报告不得放行启动。
func (r *releaseRun) run(t *testing.T, action string, code int, stage, category, object string, readonly bool) releaseReport {
	t.Helper()
	var a, b snapshot
	if readonly {
		a = snapshotOf(t, r.p, false, false)
		b = snapshotOf(t, r.c, false, false)
	}
	at := r.p.mark(t)
	cmd := r.command(t, action)
	output, _ := cmd.CombinedOutput()
	r.audit(t, at, readonly)
	if readonly {
		compare(t, a, snapshotOf(t, r.p, false, false))
		compare(t, b, snapshotOf(t, r.c, false, false))
	}
	if cmd.ProcessState == nil || bytes.Contains(output, []byte("@tcp(")) {
		t.Fatal("未获得安全的发布结果")
	}
	for _, creds := range []credential{r.checks["player"], r.checks["config"], r.writers["player"], r.writers["config"], r.importer} {
		if creds.Pass != "" && bytes.Contains(output, []byte(creds.Pass)) {
			t.Fatal("发布结果泄漏连接凭证")
		}
	}
	var got releaseReport
	if json.Unmarshal(output, &got) != nil || got.Code == nil || got.Ready == nil {
		t.Fatal("发布 JSON 缺失必需字段")
	}
	if cmd.ProcessState.ExitCode() != code || *got.Code != code || got.Stage != stage || got.Category != category || got.Object != object || *got.Ready != (action == "apply" && code == 0) || (got.Error == "") != (code == 0) {
		t.Fatalf("%s 预期 %d %s/%s/%s，实际 exit=%d code=%d %s/%s/%s ready=%t", action, code, stage, category, object, cmd.ProcessState.ExitCode(), *got.Code, got.Stage, got.Category, got.Object, *got.Ready)
	}
	if code == 0 {
		for _, d := range []*database{r.p, r.c} {
			if reads, _ := d.audit(t, r.checks[d.role].User, at); reads == 0 {
				t.Fatal("未实读", d.role)
			}
		}
	}
	t.Logf("%s exit=%d %s %s %s 版本=(%d,%d) ready=%t", action, code, stage, category, object, got.Player, got.Config, *got.Ready)
	return got
}

// begin 先做无状态读校验再取得环境互斥，之后才对停写状态做双库备份。
func (r *releaseRun) begin(t *testing.T) *backups {
	t.Helper()
	r.run(t, "preflight", 0, "inventory", "", "", true)
	r.run(t, "begin", 0, "stopped_pending", "", "", true)
	j := r.journal(t)
	if j.Active != r.id || j.Runs[r.id].Ready || j.Runs[r.id].Finished {
		t.Fatal("未正确占用环境")
	}
	return r.backup(t)
}

// ready 只在两份实际历史均匹配且已落盘时认可放行，不能仅以 ready 字段判定成功。
func (r *releaseRun) ready(t *testing.T, readonly bool) {
	t.Helper()
	got := r.run(t, "apply", 0, "ready", "", "", readonly)
	j := r.journal(t)
	log := j.Runs[r.id]
	if j.Active != r.id || !log.Ready || log.Finished || log.Stage != "ready" || log.Player != got.Player || log.Config != got.Config || log.Evidence != fileSum(t, r.evidence) {
		t.Fatal("ready 检查点不符")
	}
	for _, d := range []*database{r.p, r.c} {
		binding := r.doc[d.role].(map[string]any)
		v := binding["version"].(int)
		if d == r.p && got.Player != v || d == r.c && got.Config != v {
			t.Fatal("未达标却放行")
		}
		count(t, d.DB, "SELECT COUNT(*) FROM schema_migrations WHERE dirty=0 AND version="+fmt.Sprint(v), 1)
		count(t, d.DB, "SELECT COUNT(*) FROM mmo_schema_history", v)
		var n int
		must(t, d.QueryRow("SELECT COUNT(*) FROM mmo_schema_history WHERE version=? AND db_role=? AND sql_sha256=? AND schema_sha256=?", v, d.role, binding["sql_sha256"], binding["schema_sha256"]).Scan(&n))
		if n != 1 {
			t.Fatal("升级历史摘要与目标不符", d.role)
		}
	}
}

// finish 在实际双库校验或 GM 冒烟后确认成功记录原子切换。
func (r *releaseRun) finish(t *testing.T) {
	t.Helper()
	old := r.journal(t).Current
	r.run(t, "finish", 0, "finished", "", "", true)
	j := r.journal(t)
	if j.Current != r.id || j.Previous != old || j.Active != "" || !j.Runs[r.id].Finished {
		t.Fatal("成功标记或前一发布记录错误")
	}
}
