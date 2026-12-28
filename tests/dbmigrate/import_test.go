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
	"strconv"
	"strings"
	"testing"
)

type importJob struct {
	*invocation
	data    string
	version int
	id      string
}

// packageDir 只读取仓库的生成配表数据，复制到本轮目录。新包在首张表写入明显不同的名称。
func packageDir(t *testing.T, changed bool) (string, string) {
	t.Helper()
	dir := t.TempDir()
	input := "../../gameconfig/gen/data"
	files, err := filepath.Glob(filepath.Join(input, "*.json"))
	must(t, err)
	if len(files) != 13 {
		t.Fatal("配表包必须包含 13 个文件")
	}
	hashes := map[string]string{}
	for _, f := range files {
		raw, err := os.ReadFile(f)
		must(t, err)
		name := filepath.Base(f)
		if changed && name == "item_tbitem.json" {
			var items []map[string]any
			must(t, json.Unmarshal(raw, &items))
			found := false
			for _, it := range items {
				if it["id"] == float64(1001) {
					it["name"] = "阶段三新道具"
					found = true
				}
			}
			if !found {
				t.Fatal("缺失 1001")
			}
			raw, err = json.Marshal(items)
			must(t, err)
		}
		hashes[name] = fmt.Sprintf("%x", sha256.Sum256(raw))
		must(t, os.WriteFile(filepath.Join(dir, name), raw, 0600))
	}
	raw, err := json.Marshal(hashes)
	must(t, err)
	return dir, fmt.Sprintf("%x", sha256.Sum256(raw))
}

// newImport 先离线生成核准快照并独立核对原始包摘要，绝不从导入后的库反推期望。
func (l *runtimeLab) newImport(t *testing.T, d *database, cred credential, prev *importJob, changed bool) *importJob {
	t.Helper()
	r := newRun(t, d, l.importer, false)
	r.user, r.pass = cred.User, cred.Pass
	j := &importJob{invocation: r, id: r.release["release_id"].(string), version: 1}
	before := r.release["content"].(map[string]any)["before"]
	last := ""
	if prev != nil {
		last = prev.id
		j.version = prev.version + 1
		before = prev.release["content"].(map[string]any)["after"]
	}
	data, digest := packageDir(t, changed)
	j.data = data
	c := limitedCommand(t, r.dir, "", l.importer, "-snapshot-version="+strconv.Itoa(j.version), "-data-dir="+data)
	raw, err := c.Output()
	must(t, err)
	var bundle struct {
		Digest string         `json:"package_sha256"`
		After  map[string]any `json:"after"`
	}
	must(t, json.Unmarshal(raw, &bundle))
	if bundle.Digest != digest || bundle.After["version"] != float64(j.version) {
		t.Fatal("离线输入版本或包摘要错误")
	}
	r.release["content"] = map[string]any{"import": true, "previous_release_id": last, "package_sha256": digest, "before": before, "after": bundle.After}
	return j
}

// cmd 只提供配置库连接，临时目录中没有应用 profile。
func (j *importJob) cmd(t *testing.T) *exec.Cmd {
	t.Helper()
	profile := map[string]any{"env": j.env, "mysql": map[string]any{"schema_mode": "versioned", "config_dsn": j.cliDSN(t)}}
	saveJSON(t, j.dir, "profile.json", profile)
	saveJSON(t, j.dir, "release.json", j.release)
	return limitedCommand(t, j.dir, j.env, j.cli, "-profile=profile.json", "-release-file=release.json", "-data-dir="+j.data)
}

// receipt 用新建的独立只读观察会话检查本次提交和内容版本。
func (j *importJob) receipt(t *testing.T) {
	t.Helper()
	d := j.d
	db := d.connect(t, "root", d.password, d.name)
	defer db.Close()
	count(t, db, "SELECT version FROM cfg_version WHERE id=1", j.version)
	count(t, db, "SELECT COUNT(*) FROM mmo_config_imports", j.version)
	plan := j.release["content"].(map[string]any)
	var n int
	must(t, db.QueryRow(`SELECT COUNT(*) FROM mmo_config_imports WHERE release_id=? AND previous_release_id=?
 AND before_version=? AND after_version=? AND package_sha256=?`, j.id, plan["previous_release_id"], j.version-1, j.version, plan["package_sha256"]).Scan(&n))
	if n != 1 {
		t.Fatal("本次事务回执错误")
	}
	count(t, db, "SELECT COUNT(*) FROM cfg_item WHERE (id=3001 AND discardable=0) OR (id=1001 AND discardable=1)", 2)
}

// checkImport 分开核对无写入拒绝、真实写入后回滚、幂等重试，以及首次提交。
func (j *importJob) checkImport(t *testing.T, code int, category, object string, rollback bool) {
	t.Helper()
	readonly := category == "retry" || code != 0 && !rollback
	before := snapshotOf(t, j.d, false, false)
	start := j.d.mark(t)
	c := j.cmd(t)
	out, _ := c.CombinedOutput()
	if c.ProcessState == nil || bytes.Contains(out, []byte(j.pass)) || bytes.Contains(out, []byte("@tcp(")) {
		t.Fatal("导入器未正常退出或输出泄漏凭证")
	}
	var got struct {
		Category, Object string
		Code             int
		Errno            int   `json:"mysql_errno"`
		Version          int   `json:"cfg_version"`
		Skipped          *bool `json:"skipped"`
	}
	if json.Unmarshal(out, &got) != nil || c.ProcessState.ExitCode() != code || got.Code != code {
		t.Fatalf("导入器退出 %d (%s/%s)，预期 %d %s", c.ProcessState.ExitCode(), got.Category, got.Object, code, category)
	}
	if code == 0 {
		if got.Version != j.version || got.Skipped == nil || *got.Skipped != (category == "retry") {
			t.Fatal("实际导入版本或重试标记错误")
		}
		j.receipt(t)
	} else if got.Category != category || got.Object != object {
		t.Fatalf("预期 %s/%s，实际 %s/%s", category, object, got.Category, got.Object)
	}
	if readonly || rollback {
		compare(t, before, snapshotOf(t, j.d, false, false))
	}
	reads, writes := j.d.auditFor(t, j.user, start, j.id)
	if readonly && writes != 0 {
		t.Errorf("导入拒绝或重试出现 %d 个未核准命令", writes)
	}
	if category != "package_digest" && category != "content_plan" && reads == 0 {
		t.Fatal("导入器没有执行实际读取")
	}
	if rollback {
		// 审计只检查成功送达数据库的绑定执行，不能让预解析失败或未命中触发器冒充回滚。
		var inserts, rollbacks int
		must(t, j.d.admin.QueryRow(`SELECT COALESCE(SUM(command_type='Execute' AND argument LIKE 'INSERT INTO %'),0),
 COALESCE(SUM(command_type='Query' AND argument='ROLLBACK'),0) FROM mysql.general_log
 WHERE event_time>=? AND user_host LIKE ?`, start, j.user+"[%").Scan(&inserts, &rollbacks))
		if inserts < 1 || rollbacks != 1 || code == 5 && got.Errno != 30071 {
			t.Fatalf("未命中事务内注入点，插入 %d 回滚 %d 错误号 %d", inserts, rollbacks, got.Errno)
		}
		t.Logf("事务内插入 %d 次后回滚，错误号 %d，独立检查全部行、版本与回执不变", inserts, got.Errno)
	}
	t.Logf("导入 version=%d exit=%d %s 只读=%d 非只读或未知=%d", j.version, code, category, reads, writes)
}

// importTests 各场景使用各自的已迁移配置库和导入身份，互不依赖执行顺序。
func (l *runtimeLab) importTests(t *testing.T) {
	for _, kind := range []string{"DB-07A/first", "DB-07A/false", "DB-07B/rollback", "DB-07C/retry", "DB-06C/import", "DB-08B/competition", "DB-08B/disconnect"} {
		t.Run(kind, func(t *testing.T) {
			if strings.HasPrefix(kind, "DB-08B") {
				l.lockTest(t, kind)
				return
			}
			d := l.migrated(t, "config", false)
			cred := d.restricted(t, true)
			a := l.newImport(t, d, cred, nil, false)
			if kind == "DB-07C/retry" {
				// 直接丢弃已成功提交的进程输出，重试前仅以数据库事务回执确认。
				c := a.cmd(t)
				c.Stdout = io.Discard
				must(t, c.Run())
				a.receipt(t)
				a.checkImport(t, 0, "retry", "", false)
				rival := l.newImport(t, d, cred, nil, false)
				rival.checkImport(t, 3, "content_version", "cfg_version.version", false)
				other := l.newImport(t, d, cred, nil, true)
				other.release["release_id"] = a.id
				other.id = a.id
				other.checkImport(t, 3, "content_digest", "cfg_item", false)
				other.release["content"] = a.release["content"]
				other.checkImport(t, 3, "package_digest", "content.package_sha256", false)
				b := l.newImport(t, d, cred, a, false)
				b.checkImport(t, 0, "", "", false)
				a.checkImport(t, 3, "content_version", "cfg_version.version", false)
				b.checkImport(t, 0, "retry", "", false)
				return
			}
			a.checkImport(t, 0, "", "", false)
			if kind == "DB-07A/first" {
				return
			}
			b := l.newImport(t, d, cred, a, true)
			switch kind {
			case "DB-07A/false":
				execSQL(t, d.DB, `CREATE TRIGGER corrupt_false BEFORE INSERT ON cfg_item FOR EACH ROW
 SET NEW.discardable=IF(NEW.id=3001,1,NEW.discardable)`)
				b.checkImport(t, 3, "content_digest", "cfg_item", true)
			case "DB-07B/rollback":
				execSQL(t, d.DB, `CREATE TRIGGER fail_after_item BEFORE INSERT ON cfg_equip_attr FOR EACH ROW
 BEGIN IF EXISTS(SELECT 1 FROM cfg_item WHERE id=1001 AND name='阶段三新道具') THEN
 SIGNAL SQLSTATE '45000' SET MYSQL_ERRNO=30071,MESSAGE_TEXT='fixture';
 END IF; END`)
				b.checkImport(t, 5, "database_error", "mysql", true)
			case "DB-06C/import":
				execSQL(t, d.DB, "UPDATE schema_migrations SET version=2")
				b.checkImport(t, 3, "schema_version", "schema_migrations.version", false)
				execSQL(t, d.DB, "UPDATE schema_migrations SET version=1")
				execSQL(t, d.admin, "REVOKE SELECT ON "+d.name+".mmo_schema_history FROM '"+cred.User+"'@'%'")
				b.checkImport(t, 5, "access_denied", "mysql", false)
			}
		})
	}
}
