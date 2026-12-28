// db-release 编排停写窗口。所有输入由作业显式提供，禁止猜测任何默认连接。
package main

import (
	"encoding/json"
	"flag"
	"io"
	"os"
	"strings"

	"github.com/example/mmo-server/internal/dbmigrate"
)

const usage = `db-release preflight|begin|apply|finish
  -release-file=release.json -player-profile=player-check.json -config-profile=config-check.json
  -state-dir=专用持久目录 -image-sha256=64位小写镜像ID去掉sha256前缀 -artifact=artifact.json
  [-mode=deploy|rollback] [-image-tag=镜像标签] [-baseline=player|config|both] [-data-dir=配表目录]
  begin [-handover=handover.json] 仅用于原单 ready 后启动或冒烟失败，继任单须使用同库同版、无导入、无 baseline。
  handover.json（独立恢复审批，from_fingerprint 取环境日志 Runs[A].Fingerprint，摘要均为 64 位小写十六进制）
  {"env":"isolated","from_release_id":"A","from_fingerprint":"...","to_release_id":"B","to_release_sha256":"...","to_image_sha256":"...","approved":true,"stopped":true,"recovery_evidence":"演练和停写复核凭证编号"}
  仍需为 B 提交新的 window.json。交接不更新 Current/Previous，不允许 A 重放。
  apply 另需 -evidence=window.json
  deploy 的 apply 另需 -player-write=player.json -config-write=config.json
  计划导入时各步需 -data-dir，deploy 的 apply 另需 -import-profile=import.json
  finish 另需 -smoke-passed
  独立注入 MMO_DEPLOY_ENV。profile 沿用 db-migrate 单库格式。preflight 只读，
  begin 预检并持久占用环境，停写备份后 apply，成功才启动，冒烟后 finish。
  回退使用新发布号和 mode=rollback，content.import=false，禁传写凭证和 baseline。
  artifact.json（发布系统独立签核，release_sha256 为原始发布单文件 SHA-256）
  {"release_id":"R1","image_sha256":"...","release_sha256":"...","schema_mode":"versioned","compatible":true,"mode":"deploy"}
  window.json（操作员核实停写及一致备份后提供，同单重试沿用）
  {"release_id":"R1","stopped":true,"backup_point":"checkpoint","player_backup":"p","config_backup":"c","restore_log":"binlog"}
  返回 JSON code/stage/category/object，0 成功、2 参数或身份、3 验真、4 竞争、5 执行异常。
`

type options struct {
	handover                                                                                                                         string
	action, mode, release, player, config, playerWrite, configWrite, importer, data, state, image, artifact, evidence, baseline, tag string
	smoke                                                                                                                            bool
}

// parse 子命令严格区分只读和变更所需的凭证。
func parse(args []string) (o options, ok bool) {
	if len(args) == 0 {
		return
	}
	o.action = args[0]
	f := flag.NewFlagSet("db-release", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	f.StringVar(&o.tag, "image-tag", "", "显示标签，实际执行仍绑定镜像摘要")
	f.StringVar(&o.mode, "mode", "deploy", "作业类型")
	for name, dst := range map[string]*string{"release-file": &o.release, "player-profile": &o.player, "config-profile": &o.config, "state-dir": &o.state, "artifact": &o.artifact, "image-sha256": &o.image, "baseline": &o.baseline, "data-dir": &o.data} {
		f.StringVar(dst, name, "", name)
	}
	switch o.action {
	case "preflight":
	case "begin":
		f.StringVar(&o.handover, "handover", "", "原发布失败后的独立交接批准文件")
	case "apply":
		f.StringVar(&o.evidence, "evidence", "", "停写和备份证明")
		f.StringVar(&o.playerWrite, "player-write", "", "业务库迁移")
		f.StringVar(&o.configWrite, "config-write", "", "配置库迁移")
		f.StringVar(&o.importer, "import-profile", "", "导入专用")
	case "finish":
		f.BoolVar(&o.smoke, "smoke-passed", false, "已冒烟")
	default:
		return
	}
	if f.Parse(args[1:]) != nil || f.NArg() != 0 || o.release == "" || o.state == "" || o.image == "" || o.artifact == "" || o.player == "" || o.config == "" {
		return
	}
	// 同一参数不能后写覆盖先写，防止重复目标、凭证和审批开关。
	seen := map[string]bool{}
	for _, arg := range args[1:] {
		if strings.HasPrefix(arg, "-") {
			name, _, _ := strings.Cut(strings.TrimLeft(arg, "-"), "=")
			if seen[name] {
				return
			}
			seen[name] = true
		}
	}
	if seen["handover"] && (o.handover == "" || o.baseline != "") {
		return
	}
	switch o.baseline {
	case "", "player", "config", "both":
	default:
		return
	}
	switch o.mode {
	case "rollback":
		if o.playerWrite != "" || o.configWrite != "" || o.importer != "" || o.baseline != "" {
			return
		}
	case "deploy":
		if o.action == "apply" && (o.playerWrite == "" || o.configWrite == "") {
			return
		}
	default:
		return
	}
	ok = (o.action != "apply" || o.evidence != "") && (o.action != "finish" || o.smoke)
	return
}

type report struct {
	dbmigrate.Diagnostic
	Stage  string `json:"stage"`
	Player int    `json:"player_version"`
	Config int    `json:"config_version"`
	Ready  bool   `json:"ready"`
}

// run 仅打印结构化摘要，不向日志写入原始参数、凭据或驱动错误。
func run(args []string, out io.Writer) int {
	if len(args) == 1 && (args[0] == "-h" || args[0] == "--help") {
		io.WriteString(out, usage)
		return 0
	}
	res := report{Stage: "arguments"}
	o, ok := parse(args)
	if !ok {
		res.Diagnostic = dbmigrate.Diagnostic{Code: 2, Category: "invalid_arguments", Object: "arguments", Detail: "参数错误，请查阅 db-release -h"}
	} else {
		res.Diagnostic = dbmigrate.Diagnose(execute(o, &res))
	}
	if json.NewEncoder(out).Encode(res) != nil {
		return 5
	}
	return res.Code
}

// main 将失败状态传给上层编排，不能以旧的成功记录代替本次退出码。
func main() { os.Exit(run(os.Args[1:], os.Stdout)) }
