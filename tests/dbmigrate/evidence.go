package main

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"
)

const testPackage = "github.com/example/mmo-server/tests/dbmigrate"
const integration = "TestIsolatedMySQL"

// requiredCases 独立列出专用作业的最小验收集合。避免因重命名、过滤错误或漏注册而空跑通过。
func requiredCases(scenario string) []string {
	cases := strings.Fields(`
 audit
 DB-01/player DB-01/config DB-01/bindings DB-01/partialRevokes
 DB-02/player DB-02/config DB-02/noParseTime
 DB-03/index DB-03/indexOrder DB-03/comment DB-03/columnComment DB-03/table
 DB-03/name DB-03/duplicate DB-03/deleted DB-03/mixed DB-03/uid DB-03/paused
 DB-03/sequence DB-03/overflow DB-03/view DB-03/trigger
 DB-04/duplicate DB-04/missingSlot DB-04/oldIndex DB-04/order DB-04/notUnique DB-04/invalidBag DB-04/negativeSlot
 DB-05A/noMapping DB-05A/wrongCount DB-05A/extraAttachment DB-05A/expired DB-05A/deletedPending
 DB-05A/claimedBadLog DB-05A/claimedMissingLog DB-05A/pendingWithLog
 DB-08A/firstDDL DB-08A/cleanMissingHistory DB-08A/zeroRows DB-08A/multipleRows DB-08A/skippedVersion
 DB-08A/tamperedHistory DB-08A/missingTable DB-08A/interruptFirstDDL DB-08A/interruptClean
 `)
	if scenario == "accept" {
		cases = append(cases, "DB-08A/competition", "DB-08A/interruptGMHistory", "DB-01/partialRevokes/verify", "DB-01/partialRevokes/baseline",
			"DB-01/autocommit/player", "DB-01/autocommit/config", "DB-02/autocommit/player", "DB-02/autocommit/config")
	}
	if scenario == "runtime" {
		cases = strings.Fields(`
 audit DB-10/sqlite DB-10/auto DB-10/managed DB-10/managedConfig DB-10/production
 DB-06A/limit DB-06A/disconnect DB-06A/catalog DB-06A/cluster DB-06A/nodeAudit
 DB-06B/configVersion DB-06B/configBinding DB-06B/bootstrap
 DB-06C/privileges DB-06C/denied DB-06C/missing DB-06C/ahead DB-06C/environment DB-06C/reconnect DB-06C/import DB-06C/catalogDenied
 DB-06C/configAutocommit DB-06C/badProfile DB-06C/badNATS
 DB-05B/reward DB-07A/first DB-07A/false DB-07B/rollback DB-07C/retry
 DB-08B/dirty DB-08B/history DB-08B/competition DB-08B/disconnect
 `)
	}
	if scenario == "release" {
		cases = strings.Fields(`
 audit DB-09/player DB-09/config DB-09/upgradePlayer DB-09/upgradeConfig DB-09/missingColumn DB-09/indexOrder DB-09/comment DB-09/notUnique DB-09/modelOnly DB-09/disconnect
 DB-11A/playerOnly DB-11A/partial
 DB-11B/same DB-11B/swap DB-11B/environment DB-11B/writer DB-11B/capacity DB-11B/bag DB-11B/count
 DB-11C/empty DB-11C/recover DB-11C/rollback DB-11C/handover DB-11C/restore
 `)
	}
	for i := range cases {
		cases[i] = integration + "/" + cases[i]
	}
	return append(cases, integration)
}

// verifyTests 使用 go test -json 的事件判断，不把普通文本、包级成功或只启动未完成当作通过。
func verifyTests(in io.Reader, log io.Writer, scenario string) error {
	return verifyEvents(in, log, testPackage, requiredCases(scenario))
}

// verifyEvents 对主作业和独立 SQLite 子作业统一核对包名、启动及完成事件。
func verifyEvents(in io.Reader, log io.Writer, pkg string, required []string) error {
	dec := json.NewDecoder(in)
	states := make(map[string]string)
	for {
		var event struct{ Package, Action, Test, Output string }
		if err := dec.Decode(&event); err == io.EOF {
			break
		} else if err != nil {
			return fmt.Errorf("验收事件格式无效：%w", err)
		}
		if event.Output != "" {
			fmt.Fprint(log, event.Output)
		}
		if event.Package != pkg {
			continue
		}
		switch event.Action {
		case "run":
			if states[event.Test] != "" {
				return fmt.Errorf("测试重复启动 %s", event.Test)
			}
			states[event.Test] = "run"
		case "pass":
			if event.Test != "" && states[event.Test] != "run" {
				return fmt.Errorf("未见测试启动 %s", event.Test)
			}
			states[event.Test] = "pass"
		case "fail", "skip":
			states[event.Test] = event.Action
		}
	}
	for _, id := range append(required, "") {
		if states[id] != "pass" {
			return fmt.Errorf("未确认通过 %s %s", id, states[id])
		}
	}
	return nil
}
