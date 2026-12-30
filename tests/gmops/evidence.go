package main

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"
)

type event struct{ Package, Test, Action, Output string }

// verify 同时要求指定包、主测试、每个中间分组和最终子项按顺序启动并通过。
// 不接受任意文本 PASS、其他包的同名测试或仅有包级成功的空跑。
func verify(in io.Reader, log io.Writer, j job) error {
	dec := json.NewDecoder(in)
	state := map[string]string{}
	var failed []string
	for {
		var e event
		if err := dec.Decode(&e); err == io.EOF {
			break
		} else if err != nil {
			return fmt.Errorf("验收事件损坏")
		}
		if e.Action == "build-output" {
			fmt.Fprint(log, e.Output)
			continue
		}
		if e.Package != module+j.pkg {
			continue
		}
		if e.Action == "output" {
			// 不转发客户端、驱动和框架输出中可能包含的原始请求或连接信息。
			v := strings.TrimSpace(e.Output)
			if strings.HasPrefix(v, "=== RUN") || strings.HasPrefix(v, "--- ") || strings.HasPrefix(v, "zz_gmops_") ||
				strings.Contains(v, "已清理本轮") || strings.Contains(v, "临时容器 ") || strings.Contains(v, "临时 NATS ") {
				fmt.Fprintln(log, v)
			}
			continue
		}
		id := e.Test
		parent := ""
		if k := strings.LastIndex(id, "/"); k >= 0 {
			parent = id[:k]
		}
		switch e.Action {
		case "start", "run":
			if state[id] != "" || (id == "") != (e.Action == "start") || id != "" && state[parent] != "run" {
				return fmt.Errorf("验收启动顺序错误或重复运行 %s", id)
			}
			state[id] = "run"
		case "pass", "skip", "fail":
			if state[id] != "run" || id != "" && state[parent] != "run" {
				return fmt.Errorf("验收缺少启动事件或重复结束 %s", id)
			}
			state[id] = e.Action
			if e.Action != "pass" {
				failed = append(failed, id+"="+e.Action)
			}
		}
	}
	for _, id := range append([]string{"", j.suite}, required(j)...) {
		if state[id] == "" {
			failed = append(failed, id+" 缺失")
		}
	}
	for id, s := range state {
		if s == "run" {
			failed = append(failed, id+" 未完成")
		}
	}
	if len(failed) > 0 {
		return fmt.Errorf("%s 未通过：%s", j.suite, strings.Join(failed, "，"))
	}
	return nil
}

// required 叶子事件必须由对应 suite 产生，避免相同短名称串用。
func required(j job) []string {
	names := strings.Fields(j.cases)
	for i := range names {
		names[i] = j.suite + "/" + names[i]
	}
	return names
}
