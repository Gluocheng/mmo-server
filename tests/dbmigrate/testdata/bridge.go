package main

import "github.com/example/mmo-server/internal/persistence"

// init 只为显式的隔离运行注入开发入口，普通 go test 不构建该文件。
func init() {
	develop = persistence.DBMigrateReference
}
