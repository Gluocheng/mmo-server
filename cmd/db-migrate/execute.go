package main

import (
	"github.com/example/mmo-server/internal/dbmigrate"
	"github.com/example/mmo-server/internal/migrationjob"
)

type report migrationjob.Report

// request 将严格解析后的参数传递给单库执行器。
func (o options) request() migrationjob.Request {
	return migrationjob.Request{Action: o.action, Role: o.role, Profile: o.profile, Against: o.against, Content: o.content}
}

// accepts 复用正式执行时的状态判定。
func (o options) accepts(s dbmigrate.State, target int) bool { return o.request().Accepts(s, target) }

// diagnose 禁止输出驱动原始文本。
func diagnose(err error) dbmigrate.Diagnostic { return migrationjob.Diagnose(err) }
