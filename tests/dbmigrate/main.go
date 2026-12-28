// dbmigrate 在独立的临时 MySQL 中验证迁移样本或正式 CLI。仅显式运行本命令才会启动容器。
package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// cleanEnv 不继承外部测试入口、连接配置、Go 额外参数或 Docker 的远端上下文。
func cleanEnv(env []string) []string {
	var out []string
	for _, item := range env {
		key, _, _ := strings.Cut(item, "=")
		switch strings.ToUpper(key) {
		case "PATH", "SYSTEMROOT", "WINDIR", "TEMP", "TMP", "TMPDIR", "HOME", "APPDATA",
			"LOCALAPPDATA", "USERPROFILE", "GOCACHE", "GOMODCACHE", "GOPATH", "PATHEXT":
			out = append(out, item)
		}
	}
	return append(out, "GOENV=off", "GOFLAGS=", "GOWORK=off", "GOTOOLCHAIN=local", "GOPROXY=off")
}

// run 仅在临时 overlay 中桥接未导出的开发建表函数，不向生产包添加测试入口。
func run(args []string) error {
	if len(args) != 1 || (args[0] != "fixtures" && args[0] != "accept" && args[0] != "runtime" && args[0] != "release") {
		return fmt.Errorf("在仓库根目录运行 go run -mod=readonly ./tests/dbmigrate fixtures、accept、runtime 或 release")
	}
	root, err := os.Getwd()
	if err != nil {
		return err
	}
	tmp, err := os.MkdirTemp("", "mmo-migration-build-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	src := filepath.Join(root, "tests", "dbmigrate", "testdata")
	overlay := map[string]map[string]string{"Replace": {
		filepath.Join(root, "internal", "persistence", "zz_dbmigrate_ref.go"): filepath.Join(src, "reference.go"),
		filepath.Join(root, "tests", "dbmigrate", "zz_dbmigrate_ref_test.go"): filepath.Join(src, "bridge.go"),
	}}
	raw, err := json.Marshal(overlay)
	if err != nil {
		return err
	}
	name := filepath.Join(tmp, "overlay.json")
	if err = os.WriteFile(name, raw, 0600); err != nil {
		return err
	}
	cmd := exec.Command("go", "test", "-mod=readonly", "-overlay="+name, "-count=1", "-timeout=12m",
		"-json", "-run", "^"+integration+"$", "./tests/dbmigrate", "-args", "-dbmigrate="+args[0])
	cmd.Env, cmd.Stderr = cleanEnv(os.Environ()), os.Stderr
	// 边验证边显示长作业进度。事件损坏时也要排空管道，让测试进程执行完清理。
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	evidenceErr := verifyTests(out, os.Stdout, args[0])
	_, _ = io.Copy(io.Discard, out)
	if err := cmd.Wait(); err != nil {
		return err
	}
	return evidenceErr
}

// main 任何构建、连接、断言或清理失败都令专用作业退出非零。
func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
