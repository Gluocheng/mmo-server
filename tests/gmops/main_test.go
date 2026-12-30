package main

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// stream 只构造 go test 事件，逐项删改来验证专门作业不能被空跑、跳过或错误的包蒙混通过。
func stream(j job, change func(event) []event) io.Reader {
	var buf bytes.Buffer
	seen := map[string]bool{}
	write := func(name, action string) {
		for _, v := range change(event{Package: module + j.pkg, Test: name, Action: action}) {
			if err := json.NewEncoder(&buf).Encode(v); err != nil {
				panic(err)
			}
		}
	}
	write("", "start")
	write(j.suite, "run")
	var group string
	for _, id := range required(j) {
		if seen[id] {
			panic("重复的必跑用例")
		}
		seen[id] = true
		parent := id[:strings.LastIndex(id, "/")]
		if parent != group {
			if group != "" && group != j.suite {
				write(group, "pass")
			}
			if parent != j.suite {
				write(parent, "run")
			}
			group = parent
		}
		write(id, "run")
		write(id, "pass")
	}
	if group != "" && group != j.suite {
		write(group, "pass")
	}
	write(j.suite, "pass")
	write("", "pass")
	return &buf
}

// TestEvidence 每个模式的清单至少有一个叶子。任何一个事件缺失都必须阻断该模式。
func TestEvidence(t *testing.T) {
	for mode, j := range jobs {
		t.Run(mode, func(t *testing.T) {
			if len(required(j)) == 0 || verify(stream(j, func(e event) []event { return []event{e} }), io.Discard, j) != nil {
				t.Fatal("完整事件未通过")
			}
			for _, id := range append([]string{"", j.suite}, required(j)...) {
				for _, fault := range []string{"missing", "passOnly", "unfinished", "skip", "fail", "duplicate", "otherPackage", "text"} {
					events := stream(j, func(e event) []event {
						if e.Test == id {
							switch fault {
							case "missing":
								return nil
							case "passOnly":
								if e.Action != "pass" {
									return nil
								}
							case "unfinished":
								if e.Action == "pass" {
									return nil
								}
							case "skip", "fail":
								if e.Action == "pass" {
									e.Action = fault
								}
							case "duplicate":
								return []event{e, e}
							case "otherPackage":
								e.Package += "/other"
							case "text":
								e.Action = "output"
								e.Output = "--- PASS: " + id
							}
						}
						return []event{e}
					})
					if verify(events, io.Discard, j) == nil {
						t.Fatal("错误事件未被拦截", fault, id)
					}
				}
			}
			if verify(strings.NewReader("{"), io.Discard, j) == nil {
				t.Fatal("损坏的事件未被拦截")
			}
		})
	}
}

// TestBrowserOverlay 必须只加载本套件的浏览器桥接文件。普通单测无需安装前端依赖。
func TestBrowserOverlay(t *testing.T) {
	root := t.TempDir()
	path, err := overlay(jobs["browser"], root, root)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var spec struct{ Replace map[string]string }
	dest := filepath.Join(root, "tests/gmops/zz_gmops_browser_test.go")
	source := filepath.Join(root, "tests/gmops/testdata/browser.go")
	if json.Unmarshal(raw, &spec) != nil || len(spec.Replace) != 1 || spec.Replace[dest] != source {
		t.Fatal("未接入指定浏览器桥接文件")
	}
}

// TestBrowserWorkDir 不启动 Node，确认仓库、临时目录和浏览器脚本严格分离。
func TestBrowserWorkDir(t *testing.T) {
	dir := t.TempDir()
	src := []string{"SystemRoot=C:\\Windows", "SystemDrive=secret", "NODE_OPTIONS=secret", "MYSQL_HOST=secret", "PATH=tool", "TMP=secret", "GM_HTTP_TOKEN=secret", "GOPATH=secret", "HTTP_PROXY=secret"}
	cmd, err := browserCommand(t.Context(), dir, src)
	if err != nil {
		t.Fatal(err)
	}
	real, err := filepath.EvalSymlinks(dir)
	if err != nil || cmd.Dir != real || !filepath.IsAbs(cmd.Args[1]) || underDir(real, cmd.Args[1]) || filepath.Base(cmd.Args[1]) != "run.mjs" {
		t.Fatal("浏览器路径或工作目录不符合隔离要求")
	}
	env := strings.Join(cmd.Env, "\n")
	if strings.Contains(env, "secret") || runtime.GOOS == "windows" && !strings.Contains(env, "SystemDrive=C:") {
		t.Fatal("浏览器盘符未由系统目录推导或继承了额外设置")
	}
	for _, k := range []string{"TMP", "TEMP", "TMPDIR"} {
		if !strings.Contains(env, k+"="+real) {
			t.Fatal("浏览器临时路径错误", k)
		}
	}
	pkg, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(dir, "occupied"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{".", dir, pkg, os.TempDir()} {
		if _, e := browserCommand(t.Context(), bad, src); e == nil {
			t.Fatal("未拒绝已有目录或相对路径")
		}
	}
}

// TestIsolation 禁止接收任何外部配置或走隐式环境入口；不启动测试子进程。
func TestIsolation(t *testing.T) {
	for _, args := range [][]string{nil, {"bad"}, {"full", "--dsn=test"}, {"mysql", "-profile=a"}, {"sessions", "--dsn=test"}, {"gameplay", "--url"}, {"fixtures", "--redis=other"}, {"browser", "--url"}} {
		if run(args, io.Discard) == nil {
			t.Fatal("接受了外部参数")
		}
	}
	env := cleanEnv([]string{"path=local", "GM_HTTP_TOKEN=secret", "REDIS_URL=secret", "MYSQL_HOST=secret", "NATS_URL=secret", "DOCKER_HOST=secret", "MMO_MAIL_FAULT_PORT=secret", "GOFLAGS=secret", "HTTP_PROXY=secret", "goenv=secret", "MMO_TEST_CHILD_INBOX=secret"})
	s := strings.Join(env, ";")
	if strings.Contains(s, "secret") || !strings.Contains(s, "GOPROXY=off") || !strings.Contains(s, "path=local") {
		t.Fatal("子进程环境不符合隔离要求")
	}
}
