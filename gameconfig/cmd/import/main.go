// import 支持离线生成发布证据和按单导入。两种入口互斥，离线模式不读取任何连接信息。
package main

import (
	"context"
	"encoding/json"
	"flag"
	"io"
	"os"
	"strconv"
	"time"

	"github.com/example/mmo-server/internal/configimport"
	"github.com/example/mmo-server/internal/dbmigrate"
)

// run 使用独立参数集，防止无效参数和底层驱动错误泄漏凭证。
func run(args []string, out io.Writer) int {
	f := flag.NewFlagSet("import", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	profile := f.String("profile", "", "单库 profile，开发模式可使用原集群 profile")
	release := f.String("release-file", "", "版本化发布单")
	data := f.String("data-dir", "gameconfig/gen/data", "Luban JSON 目录")
	version := f.String("snapshot-version", "", "仅离线输出指定目标版本的包摘要和规范行快照")
	enc := json.NewEncoder(out)
	fail := func(e error) int { d := dbmigrate.Diagnose(e); _ = enc.Encode(d); return d.Code }
	bad := func(message string) int {
		_ = enc.Encode(dbmigrate.Diagnostic{Code: 2, Category: "import_input", Object: "input", Detail: message})
		return 2
	}
	if f.Parse(args) != nil || f.NArg() != 0 {
		return bad("参数无效")
	}
	offline := false
	f.Visit(func(v *flag.Flag) {
		if v.Name == "snapshot-version" {
			offline = true
		}
	})
	var target int64
	var policy dbmigrate.Policy
	var dsn string
	var err error
	if offline {
		target, err = strconv.ParseInt(*version, 10, 64)
		if err != nil || target < 1 || *profile != "" || *release != "" {
			return bad("离线快照只接受正版本和输入目录")
		}
	} else {
		if *profile == "" {
			if *release != "" || os.Getenv("MMO_DEPLOY_ENV") != "" {
				return bad("版本化作业必须显式指定配置库 profile")
			}
			*profile = "configs/mmo-cluster.json"
		}
		policy, dsn, err = dbmigrate.ReadImportPolicy(*profile, *release, os.Getenv("MMO_DEPLOY_ENV"))
		if err != nil {
			return fail(err)
		}
	}
	bundle, err := configimport.Load(*data)
	if err != nil {
		return bad("配表输入文件缺失、重复或格式与引用校验失败")
	}
	if offline {
		plan := map[string]any{"package_sha256": bundle.PackageSHA256(), "after": bundle.Snapshot(target)}
		// 只有版本 1 能确定前次回执为空。后续版本必须由发布系统给出已核准的前次发布号。
		if target == 1 {
			plan["previous_release_id"] = ""
		}
		if enc.Encode(plan) != nil {
			return 5
		}
		return 0
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	result, err := bundle.Import(ctx, policy, dsn)
	if err != nil {
		return fail(err)
	}
	if enc.Encode(result) != nil {
		return 5
	}
	return 0
}

// main 将校验和执行结果交给作业编排器。
func main() { os.Exit(run(os.Args[1:], os.Stdout)) }
