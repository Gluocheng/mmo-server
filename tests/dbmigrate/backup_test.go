package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// backups 保留本轮停写点、物理导出字节及导出前独立行集/结构证据。
type backups struct {
	files, digests map[string]string
	before         map[string]snapshot
	point          string
}

// mysqlFile 只在已验明归属的容器内运行官方工具。导入证据使用新目标库的单库账号。
// 不调用本机 mysql，不拼接 shell，不允许读取宿主的选项文件。
func (d *database) mysqlFile(t *testing.T, file string, restore bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if !d.owned(ctx) || !strings.HasPrefix(d.name, "dbm"+d.nonce+d.role) {
		t.Fatal("备份容器或库名归属错误")
	}
	var uuid string
	must(t, d.QueryRow("SELECT @@server_uuid").Scan(&uuid))
	if uuid != d.uuid {
		t.Fatal("备份实例身份变化")
	}
	op := "mysqldump"
	flags := []string{"--no-tablespaces", "--set-gtid-purged=OFF", "--skip-lock-tables", "--skip-add-locks", "--skip-add-drop-table", "--skip-triggers", "--skip-comments", "--hex-blob"}
	if restore {
		if len(tableNames(t, d.DB)) != 0 {
			t.Fatal("拒绝还原到非空目标")
		}
		op = "mysql"
		flags = []string{"--binary-mode"}
	}
	args := []string{"exec", "-i", "-e", "MYSQL_PWD", d.id, op, "--no-defaults", "--protocol=tcp", "-h127.0.0.1", "-u" + d.user, "--default-character-set=utf8mb4"}
	cmd := docker(ctx, append(append(args, flags...), d.name)...)
	cmd.Env = append(cmd.Env, "MYSQL_PWD="+d.pass)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	var f *os.File
	var err error
	if restore {
		f, err = os.Open(file)
		cmd.Stdin = f
	} else {
		f, err = os.OpenFile(file, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		cmd.Stdout = f
	}
	must(t, err)
	err = cmd.Run()
	must(t, f.Close())
	if err != nil {
		// 仅输出已知错误分类和退出状态，禁止输出工具原文与行数据。
		t.Fatalf("本轮 %s %s 失败 %v，诊断摘要 %.12s", d.role, op, err, sumBytes(stderr.Bytes()))
	}
	st, err := os.Stat(file)
	must(t, err)
	if st.Size() == 0 {
		t.Fatal("导出文件为空")
	}
}

// logPoint 核对真实 binlog 坐标，不使用自造的时间戳冒充恢复日志位置。
func (s *sandbox) logPoint(t *testing.T) string {
	t.Helper()
	var file, a, b, c string
	var offset uint64
	must(t, s.admin.QueryRow("SHOW MASTER STATUS").Scan(&file, &offset, &a, &b, &c))
	if file == "" || offset == 0 {
		t.Fatal("没有可核实的日志坐标")
	}
	return fmt.Sprintf("%s:%d", file, offset)
}

// backup 同一连接持有全局读锁直至两份导出完成。binlog 位点须相同。
func (r *releaseRun) backup(t *testing.T) *backups {
	t.Helper()
	if r.p.sandbox != r.c.sandbox {
		t.Fatal("演练要求两个本轮库位于同一临时实例")
	}
	unlock := holdTables(t, r.p, "FLUSH TABLES WITH READ LOCK")
	defer unlock()
	b := &backups{files: map[string]string{}, digests: map[string]string{}, before: map[string]snapshot{}, point: r.p.logPoint(t)}
	for _, d := range []*database{r.p, r.c} {
		file := filepath.Join(r.dir, d.role+".sql")
		b.before[d.role] = snapshotOf(t, d, false, false)
		d.mysqlFile(t, file, false)
		b.files[d.role] = file
		b.digests[d.role] = fileSum(t, file)
	}
	if b.point != r.p.logPoint(t) {
		t.Fatal("双库备份位点不一致")
	}
	r.evidence = saveJSON(t, r.dir, "window.json", map[string]any{
		"release_id": r.id, "stopped": true, "backup_point": r.p.uuid + "@" + b.point,
		"player_backup": "player.sql#" + b.digests["player"], "config_backup": "config.sql#" + b.digests["config"], "restore_log": b.point})
	t.Logf("实库双备份同点 %s 摘要 player=%.12s config=%.12s", b.point, b.digests["player"], b.digests["config"])
	return b
}

// restore 在同一临时实例的新库中完整导入，保留原库给失败后的取证使用。
func (b *backups) restore(t *testing.T, s *sandbox) *releasePair {
	t.Helper()
	pair := newPair(t, s.newDB(t, "player"), s.newDB(t, "config"))
	for _, d := range []*database{pair.p, pair.c} {
		file := b.files[d.role]
		if fileSum(t, file) != b.digests[d.role] {
			t.Fatal("还原前备份摘要改变")
		}
		d.mysqlFile(t, file, true)
		compare(t, b.before[d.role], snapshotOf(t, d, false, false))
	}
	t.Logf("已还原 %s 双库并独立比较行集、版本、历史、配置回执和定义", b.point)
	return pair
}
