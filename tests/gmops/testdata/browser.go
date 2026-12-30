// 仅由 gmops browser 的 overlay 加入测试包。常规 go test 不构建页面、不启动浏览器。
package main

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// TestOpsBrowser 四组共用同一份真实页面构建。每例独享浏览器上下文，失败后仍跑其他例。
// 名单独立于脚本，空跑、漏例、未知结果、进程失败或清理失败都不能被计为通过。
func TestOpsBrowser(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 9*time.Minute)
	defer cancel()
	cmd, setupErr := browserCommand(ctx, t.TempDir(), os.Environ())
	if setupErr != nil {
		t.Fatal(setupErr)
	}
	if cmd.Err != nil || !filepath.IsAbs(cmd.Path) {
		t.Fatal("缺少本机 Node.js 绝对路径")
	}
	// 不转发浏览器栈、页面、用户输入、下载内容或原始请求。
	cmd.Stderr = io.Discard
	out, err := cmd.Output()
	if _, e := os.Lstat(filepath.Join(cmd.Dir, "%SystemDrive%")); !os.IsNotExist(e) {
		t.Error("临时目录中仍出现未展开的系统盘路径")
	}
	var report struct {
		Stage    string
		Results  map[string]map[string]string
		Repeated map[string]int
	}
	if json.Unmarshal(out, &report) != nil {
		t.Error("未收到浏览器报告，请检查本机 Node.js、测试脚本及执行时限")
	} else if report.Stage != "done" || len(report.Results) != 4 {
		switch report.Stage {
		case "dependencies":
			t.Error("本机缺少可用的 playwright-core 或前端依赖")
		case "build":
			t.Error("离线构建失败，请核实控制台页面、路由和本地依赖")
		case "launch":
			t.Error("隔离 Chromium 启动失败，请核实本机浏览器与 Playwright 版本")
		case "cleanup":
			t.Error("浏览器或临时目录清理失败")
		default:
			t.Error("浏览器未完成全部四组验收")
		}
	}

	// 允许回报的诊断仅有固定类别和测试源码行号。
	safe := regexp.MustCompile(`^(assert|timeout|request|page|privacy|error)(@[a-z]+\.mjs:[0-9]+)?$`)
	check := func(group, cases string) {
		t.Run(group, func(t *testing.T) {
			got := report.Results[group]
			names := strings.Fields(cases)
			if len(got) != len(names) {
				t.Errorf("实际收到 %d 项，应有 %d 项", len(got), len(names))
			}
			for _, name := range names {
				if count := report.Repeated[name]; count > 1 {
					t.Logf("%s 同一操作号渲染了 %d 个原单重试按钮，请检查页面", name, count)
				}
				status := got[name]
				if status == "pass" {
					continue
				}
				if !safe.MatchString(status) {
					status = "缺少通过证据"
				}
				t.Errorf("%s 未通过（%s）", name, status)
			}
			if !t.Failed() {
				t.Logf("离线 Chromium 通过 %d 项", len(names))
			}
		})
	}
	check("confirm", "ban unban mute unmute kick grant deduct maintenance resume notice time zero reload rename restore clear move")
	check("errors", "password identity target rejected conflict")
	check("devices", "masked full outage denied")
	check("permissions", "menu withdraw session admin switch export exportTarget manage")
	if err != nil {
		t.Error("离线浏览器进程未正常通过")
	}
}
