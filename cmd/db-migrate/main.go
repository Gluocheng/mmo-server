// db-migrate 是独立单库工具，不启动节点、不读取默认应用配置。
package main

import (
	"context"
	"encoding/json"
	"flag"
	"io"
	"os"

	"github.com/example/mmo-server/internal/dbmigrate"
	"github.com/example/mmo-server/internal/migrationjob"
)

type options struct {
	action, role, profile, release, against, content, version string
}

// parse 限定每个动作可使用的参数；未知参数和原始输入均不得写入日志。
func parse(args []string) (options, bool) {
	var o options
	if len(args) == 0 {
		return o, false
	}
	o.action = args[0]
	f := flag.NewFlagSet("db-migrate", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	f.StringVar(&o.role, "db", "", "库角色")
	f.StringVar(&o.profile, "profile", "", "单库凭证文件")
	f.StringVar(&o.release, "release-file", "", "发布单")
	switch o.action {
	case "verify":
		f.StringVar(&o.against, "against", "", "核对基准")
		f.StringVar(&o.content, "content", "", "配置快照阶段")
	case "baseline":
		f.StringVar(&o.version, "version", "", "固定为 1")
	case "up", "status":
	default:
		return o, false
	}
	if f.Parse(args[1:]) != nil || f.NArg() != 0 || o.profile == "" || o.release == "" || (o.role != "player" && o.role != "config") {
		return o, false
	}
	// Go flag 默认允许重写同名参数，重复传入的目标有歧义。
	count := 0
	for _, a := range args[1:] {
		if len(a) > 0 && a[0] == '-' {
			count++
		}
	}
	if count != f.NFlag() {
		return o, false
	}
	switch o.action {
	case "baseline":
		return o, o.version == "1"
	case "verify":
		if o.against == "target" && o.role == "config" {
			return o, o.content == "before" || o.content == "after"
		}
		return o, o.content == "" && (o.against == "baseline" || o.against == "current" || o.against == "target")
	}
	return o, true
}

// recordResult 仅允许 status 展示已读到的差异并返回 0，未知状态与读取故障一律保留非零码。
func (r *report) recordResult(err error) {
	r.Diagnostic = diagnose(err)
	if r.Code == 3 && r.Action == "status" && r.Kind != "unknown" {
		r.Code = 0
	}
}

// run 统一生成脱敏 JSON。发布门禁必须用 verify。
func run(args []string, out io.Writer) int {
	result := report{Stage: "arguments", State: dbmigrate.State{Kind: "unknown"}, Pending: []int{}, History: "unknown"}
	o, ok := parse(args)
	if !ok {
		result.Diagnostic = dbmigrate.Diagnostic{Code: 2, Category: "invalid_arguments", Object: "arguments", Detail: "需要 status|verify|baseline|up、-db、-profile、-release-file 及对应动作参数"}
	} else {
		result.Action, result.Role, result.Stage = o.action, o.role, "release"
		r, err := dbmigrate.ReadRelease(o.release, os.Getenv("MMO_DEPLOY_ENV"))
		if err == nil {
			b, _ := r.Target(o.role)
			result.Env, result.ID, result.Target = r.Env, r.ID, b.Version
			err = migrationjob.Execute(context.Background(), o.request(), r, b, (*migrationjob.Report)(&result))
		}
		result.recordResult(err)
		if result.Kind != "unknown" && !result.Dirty && result.Current >= 0 && result.Current < result.Target {
			for v := result.Current + 1; v <= result.Target; v++ {
				result.Pending = append(result.Pending, v)
			}
		}
	}
	if json.NewEncoder(out).Encode(result) != nil {
		return 5
	}
	return result.Code
}

// main 将约定退出码交给发布作业。
func main() { os.Exit(run(os.Args[1:], os.Stdout)) }
