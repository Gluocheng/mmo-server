package main

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

// underDir 路径必须提前解析为绝对物理路径，按路径分量比较，避免同名前缀误判。
func underDir(parent, child string) bool {
	rel, err := filepath.Rel(parent, child)
	return err == nil && rel != "." && filepath.IsLocal(rel)
}

// browserCommand 仅接受本轮 t.TempDir。Node、Playwright 和 Chromium 的工作目录统一在仓库外。
// 用已确认的包路径定位脚本和控制台源码，不在临时目录搜索项目、脚本、用户配置或服务地址。
func browserCommand(ctx context.Context, dir string, src []string) (*exec.Cmd, error) {
	fail := errors.New("离线浏览器目录或环境核验失败")
	pkg, err := os.Getwd()
	if err != nil {
		return nil, fail
	}
	pkg, err = filepath.EvalSymlinks(pkg)
	if err != nil || !filepath.IsAbs(pkg) {
		return nil, fail
	}
	root := filepath.Dir(filepath.Dir(pkg))
	if filepath.Join(root, "tests", "gmops") != pkg {
		return nil, fail
	}
	script := filepath.Join(pkg, "browser", "run.mjs")
	for _, file := range []string{script, filepath.Join(root, "go.mod"), filepath.Join(root, "web", "gm-console", "package.json")} {
		actual, e := filepath.EvalSymlinks(file)
		if e != nil || actual != file {
			return nil, fail
		}
		if fi, e := os.Stat(file); e != nil || !fi.Mode().IsRegular() {
			return nil, fail
		}
	}
	mod, err := os.ReadFile(filepath.Join(root, "go.mod"))
	first, _, _ := strings.Cut(string(mod), "\n")
	if err != nil || strings.TrimSpace(first) != "module "+strings.TrimSuffix(module, "/") {
		return nil, fail
	}
	tmp, err := filepath.EvalSymlinks(os.TempDir())
	if err != nil || !filepath.IsAbs(dir) {
		return nil, fail
	}
	cwd, err := filepath.EvalSymlinks(dir)
	if err != nil || !underDir(tmp, cwd) || underDir(root, cwd) || cwd == root || strings.HasPrefix(cwd, `\\`) {
		return nil, fail
	}
	if entries, e := os.ReadDir(cwd); e != nil || len(entries) != 0 {
		return nil, fail
	}
	// 普通参数自测无需安装 Node；真正启动时由调用方验证工具可用且使用绝对路径。
	cmd := exec.CommandContext(ctx, "node", script)
	cmd.Dir = cwd
	hasDrive := false
	for _, item := range cleanEnv(src) {
		k, _, _ := strings.Cut(item, "=")
		switch strings.ToUpper(k) {
		case "SYSTEMDRIVE":
			hasDrive = true
		case "PATH", "PATHEXT", "SYSTEMROOT", "WINDIR", "HOME", "USERPROFILE", "APPDATA", "LOCALAPPDATA":
		default:
			continue
		}
		cmd.Env = append(cmd.Env, item)
	}
	if runtime.GOOS == "windows" && !hasDrive {
		return nil, fail
	}
	cmd.Env = append(cmd.Env, "TEMP="+cwd, "TMP="+cwd, "TMPDIR="+cwd)
	return cmd, nil
}
