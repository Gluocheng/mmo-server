// 在仓库根目录运行 go run -mod=readonly ./tests/gmmail。
// 仅专用作业临时编入邮件用例，复用 dbmigrate 的隔离设施，不修改其文件或默认作业。
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

const suite = "TestIsolatedGMMail"
const cases = "bootstrap context operatorAudit logVisibility disabledAudit sessionFault permissions binding personal audit retry ltmail pages resume switchDatabase badReply disconnect"

// isolatedEnv 只携带编译和进程启动需要的变量，过滤代理、既有凭证和故障注入入口。
func isolatedEnv() []string {
	env := []string{"GOENV=off", "GOFLAGS=", "GOWORK=off", "GOTOOLCHAIN=local", "GOPROXY=off"}
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		switch strings.ToUpper(k) {
		case "PATH", "SYSTEMROOT", "WINDIR", "TEMP", "TMP", "TMPDIR", "HOME", "APPDATA", "LOCALAPPDATA", "USERPROFILE", "GOCACHE", "GOMODCACHE", "GOPATH", "PATHEXT":
			env = append(env, kv)
		}
	}
	return env
}

// verify 只有主测试、全部子项和对应包都执行通过，才允许专用作业成功。
func verify(in io.Reader, log io.Writer) error {
	dec := json.NewDecoder(in)
	states := map[string]string{}
	for {
		var e struct{ Package, Test, Action, Output string }
		if err := dec.Decode(&e); err == io.EOF {
			break
		} else if err != nil {
			return errors.New("验收事件损坏")
		}
		if e.Package != "github.com/example/mmo-server/tests/dbmigrate" {
			continue
		}
		if e.Output != "" {
			fmt.Fprint(log, e.Output)
		}
		switch e.Action {
		case "run", "start":
			if states[e.Test] != "" {
				return errors.New("验收重复运行")
			}
			states[e.Test] = "started"
		case "pass":
			if states[e.Test] != "started" {
				return errors.New("验收缺少启动事件")
			}
			states[e.Test] = "pass"
		case "skip", "fail":
			states[e.Test] = "failed"
		}
	}
	for _, name := range strings.Fields(cases) {
		if states[suite+"/"+name] != "pass" {
			return fmt.Errorf("%s 未通过或缺失", name)
		}
	}
	if states[suite] != "pass" || states[""] != "pass" {
		return errors.New("隔离作业未完整通过")
	}
	return nil
}

// run 在临时目录只生成 overlay 描述，测试自身不接受任何地址和数据库参数。
func run() error {
	if len(os.Args) != 1 {
		return errors.New("此作业不接受参数")
	}
	root, err := os.Getwd()
	if err != nil {
		return err
	}
	tmp, err := os.MkdirTemp("", "gm-mail-build-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	files := map[string]string{}
	for _, part := range []string{"cluster", "http", "cases", "faults", "logs"} {
		files[filepath.Join(root, "tests", "dbmigrate", "zz_gmmail_"+part+"_test.go")] = filepath.Join(root, "tests", "gmmail", "testdata", part+".go")
	}
	raw, err := json.Marshal(map[string]any{"Replace": files})
	if err != nil {
		return err
	}
	overlay := filepath.Join(tmp, "overlay.json")
	if err = os.WriteFile(overlay, raw, 0600); err != nil {
		return err
	}
	c := exec.Command("go", "test", "-mod=readonly", "-overlay="+overlay, "-json", "-count=1", "-timeout=8m", "-run", "^"+suite+"$", "./tests/dbmigrate")
	c.Env, c.Stderr = isolatedEnv(), os.Stderr
	pipe, err := c.StdoutPipe()
	if err != nil {
		return err
	}
	if err = c.Start(); err != nil {
		return err
	}
	events := verify(pipe, os.Stdout)
	_, _ = io.Copy(io.Discard, pipe)
	return errors.Join(c.Wait(), events)
}

// main 环境不完整、缺项或清理失败均非零退出。
func main() {
	if e := run(); e != nil {
		fmt.Fprintln(os.Stderr, e)
		os.Exit(1)
	}
}
