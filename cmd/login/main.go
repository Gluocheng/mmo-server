package main

import (
	"flag"
	"os"

	"github.com/example/mmo-server/internal/loginapp"
)

func main() {
	var (
		releaseFile = flag.String("release-file", "", "数据库版本化发布单")
		profile     = flag.String("path", "configs/mmo-cluster.json", "profile json path")
		node        = flag.String("node", "login-1", "node id in profile")
	)
	flag.Parse()
	if *node == "" {
		flag.Usage()
		os.Exit(1)
	}
	loginapp.Run(*profile, *node, *releaseFile)
}
