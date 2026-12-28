package nodecfg

import (
	"errors"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/cherry-game/cherry"
	cfacade "github.com/cherry-game/cherry/facade"
	cprofile "github.com/cherry-game/cherry/profile"
)

// LoadProfile 隔离框架返回的解析上下文和异常，错误中可能包含整段连接配置。
func LoadProfile(path, id string) (node cfacade.INode, err error) {
	defer func() {
		if recover() != nil || err != nil || node == nil {
			node = nil
			err = errors.New("节点 profile 加载失败")
		}
	}()
	return cprofile.Init(filepath.ToSlash(path), id)
}

// Configure 只传递已解析的节点，防止框架 panic 回显原始 profile。
// 框架重连时会记录 NATS 地址，因此认证必须使用独立 user/password 配置。
func Configure(path, id string, frontend bool) *cherry.AppBuilder {
	node, err := LoadProfile(path, id)
	if err != nil {
		panic(err)
	}
	addr := cprofile.GetConfig("cluster").GetConfig("nats").GetString("address", "")
	if (os.Getenv("MMO_DEPLOY_ENV") != "" && !ValidNATS(addr)) || strings.ContainsAny(addr, "@?#") {
		panic("NATS 需明确端点且不能包含凭证或查询参数")
	}
	return cherry.ConfigureNode(node, frontend, cherry.Cluster)
}

// ValidNATS 验证每个地址显式指定主机和有效端口，避免空值使用客户端默认服务。
func ValidNATS(address string) bool {
	for _, s := range strings.Split(address, ",") {
		if !strings.Contains(s, "://") {
			s = "nats://" + s
		}
		u, err := url.Parse(s)
		if err != nil || u.Hostname() == "" || net.ParseIP(u.Hostname()).IsUnspecified() {
			return false
		}
		port, e := strconv.ParseUint(u.Port(), 10, 16)
		if e != nil || port == 0 {
			return false
		}
	}
	return true
}
