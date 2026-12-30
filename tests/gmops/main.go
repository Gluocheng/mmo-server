// 在仓库根目录显式运行 go run -mod=readonly ./tests/gmops <模式>。
// 普通 go test 只运行判据自测；外部进程、临时库和登录身份均由专用作业现场创建。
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

const module = "github.com/example/mmo-server/"

type job struct{ pkg, suite, cases string }

// 专项和全套使用同一批会话判据，不能只把回归注册到较小的作业里。
const resetChecks = "OPS-07/allReset OPS-07/allRevoke OPS-07/revokeAudit"
const bindingChecks = "OPS-09/sameUID OPS-09/otherUID"
const authChecks = "OPS-12/version OPS-12/roundTrip OPS-12/permissionsOnly OPS-12/createReason OPS-12/passwordReason"

// gameplay 与 full 的验收项完全相同。各项独立计数，避免缺少兑换或并发证据时只凭管理页通过。
const gameplayChecks = "OPS-01/preview OPS-02/actor OPS-03/replay OPS-10/gift OPS-10/collision OPS-10/redeem OPS-10/invalid OPS-10/stock OPS-11/switch"

// 事件清单独立于测试注册，缺少真实用例时必须失败。
var jobs = map[string]job{
	"fixtures": {"tests/dbmigrate", "TestOpsFixtures", "storage nodes device_limit kick_old"},
	"sqlite":   {"tests/gmops", "TestOpsSQLite", "permissions transaction receipt rollback"},
	"mysql":    {"tests/dbmigrate", "TestOpsMySQL", "empty upgrade model triggers OPS-04/storage OPS-04/nodes OPS-04/gm OPS-04/audit OPS-04/receipt"},
	"sessions": {"tests/dbmigrate", "TestOpsSessions", "storage nodes gm " + resetChecks + " " + bindingChecks + " " + authChecks},
	"gameplay": {"tests/dbmigrate", "TestOpsGameplay", "storage nodes gm " + gameplayChecks},
	"full": {"tests/dbmigrate", "TestOpsFull", `
 storage nodes gm
 OPS-08/credentials OPS-08/disabled OPS-08/renamed OPS-08/role OPS-08/deleted OPS-08/expired OPS-08/outage OPS-08/gm_users OPS-08/gm_roles OPS-08/gm_role_permissions
 OPS-09/kick_old OPS-09/device_limit OPS-09/pagination OPS-09/permissions OPS-09/outage ` + bindingChecks + `
 ` + gameplayChecks + ` OPS-04/audit OPS-04/receipt OPS-05/rename OPS-05/online OPS-06/restore OPS-06/banned
 OPS-07/reset ` + resetChecks + ` OPS-12/matrix OPS-12/context OPS-12/game OPS-12/lastAdmin ` + authChecks + ` OPS-13/mail OPS-13/legacy`},
	"browser": {"tests/gmops", "TestOpsBrowser", "confirm errors devices permissions"},
}

// cleanEnv 只保留本机编译和启动依赖，不读取原测试入口、代理、凭据或远端 Docker 上下文。
func cleanEnv(src []string) []string {
	env := []string{"GOENV=off", "GOFLAGS=", "GOWORK=off", "GOTOOLCHAIN=local", "GOPROXY=off", "GOTELEMETRY=off"}
	for _, item := range src {
		k, _, ok := strings.Cut(item, "=")
		if !ok {
			continue
		}
		switch strings.ToUpper(k) {
		case "PATH", "SYSTEMROOT", "WINDIR", "TEMP", "TMP", "TMPDIR", "HOME", "APPDATA", "LOCALAPPDATA", "USERPROFILE", "GOCACHE", "GOMODCACHE", "GOPATH", "PATHEXT":
			env = append(env, item)
		}
	}
	// Windows 子进程会展开 %SystemDrive% 以定位系统缓存。只从系统目录推导本地盘符，
	// 不继承任意 SystemDrive 值，避免环境缺项时将字面路径写进仓库。
	for _, item := range env {
		k, v, _ := strings.Cut(item, "=")
		if strings.EqualFold(k, "SystemRoot") && filepath.IsAbs(v) {
			if drive := filepath.VolumeName(v); len(drive) == 2 && drive[1] == ':' {
				env = append(env, "SystemDrive="+drive)
			}
			break
		}
	}
	return env
}

// overlay 只把专用测试虚拟加入对应包，不改动被复用的测试目录或产品源码。
func overlay(j job, root, dir string) (string, error) {
	files := map[string]string{}
	add := func(dest, src string) {
		files[filepath.Join(root, dest)] = filepath.Join(root, src)
	}
	var parts []string
	if j.suite == "TestOpsSQLite" {
		parts = []string{"sqlite"}
	}
	if j.suite == "TestOpsBrowser" {
		parts = []string{"browser"}
	}
	if j.pkg == "tests/dbmigrate" {
		parts = []string{"cluster", "ws", "profile"}
		if j.suite != "TestOpsFixtures" {
			parts = append(parts, "http", "sessions", "devices", "mysql")
		}
		if j.suite == "TestOpsFull" || j.suite == "TestOpsSessions" || j.suite == "TestOpsGameplay" {
			parts = append(parts, "players", "password", "roles", "admin", "regression", "connections")
		}
		if j.suite == "TestOpsFull" || j.suite == "TestOpsGameplay" {
			parts = append(parts, "full", "legacy", "bag", "gift", "redeem", "switch")
		}
		// 与迁移作业相同的开发建表入口，仅用于独立参考库。
		if j.suite == "TestOpsMySQL" {
			add("internal/persistence/zz_dbmigrate_ref.go", "tests/dbmigrate/testdata/reference.go")
			add("tests/dbmigrate/zz_dbmigrate_ref_test.go", "tests/dbmigrate/testdata/bridge.go")
		}
	}
	for _, name := range parts {
		add(j.pkg+"/zz_gmops_"+name+"_test.go", "tests/gmops/testdata/"+name+".go")
	}
	b, err := json.Marshal(map[string]any{"Replace": files})
	if err != nil {
		return "", err
	}
	path := filepath.Join(dir, "overlay.json")
	return path, os.WriteFile(path, b, 0600)
}

// run 拒绝额外配置；即使事件流损坏也等待子进程退出，留给测试框架正常清理的机会。
func run(args []string, log io.Writer) (err error) {
	if len(args) != 1 || jobs[args[0]].suite == "" {
		return errors.New("在仓库根目录运行 go run -mod=readonly ./tests/gmops <fixtures|sqlite|mysql|sessions|gameplay|full|browser>；不接受地址、凭据、profile 或其他参数")
	}
	j := jobs[args[0]]
	if args[0] == "browser" {
		fmt.Fprintln(log, "browser 要求离线 GM 运营页面实测事件，缺少用例时即使 Go 空跑成功也会失败")
	}
	root, err := os.Getwd()
	if err != nil {
		return err
	}
	dir, err := os.MkdirTemp("", "gmops-build-")
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(dir)) }()
	spec, err := overlay(j, root, dir)
	if err != nil {
		return err
	}
	c := exec.Command("go", "test", "-mod=readonly", "-count=1", "-json", "-timeout=12m", "-overlay="+spec, "-run", "^"+j.suite+"$", "./"+j.pkg)
	c.Env = cleanEnv(os.Environ())
	c.Stderr = log
	out, err := c.StdoutPipe()
	if err != nil {
		return err
	}
	if err = c.Start(); err != nil {
		return err
	}
	proof := verify(out, log, j)
	_, _ = io.Copy(io.Discard, out)
	return errors.Join(proof, c.Wait())
}

// main 任何缺项、跳过、清理错误或子进程失败都向专用作业返回非零退出码。
func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
