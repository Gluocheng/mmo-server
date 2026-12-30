package gm

import (
	"context"

	"github.com/cherry-game/cherry/net/parser/pomelo"
	"github.com/example/mmo-server/internal/persistence"
	"github.com/example/mmo-server/internal/protocol"
)

// actorGMOpsSwitch 只保存本机路由。开关状态和操作权限每次都由库内数据决定。
type actorGMOpsSwitch struct {
	pomelo.ActorBase
	route string
}

// OnInit 从本节点订阅信息生成路由，不信任调用者传入的目标。
func (p *actorGMOpsSwitch) OnInit() {
	p.route = playerOpsSubject(p)
	p.Remote().Register("switchList", p.listCluster)
	p.Remote().Register("switchGet", p.getCluster)
	p.Remote().Register("switchSet", p.setCluster)
}

// listCluster 复核读取权限并按可选键筛选。
func (p *actorGMOpsSwitch) listCluster(req *protocol.GmOpsSwitchListRequest) (*protocol.GmOpsSwitchListResponse, int32) {
	return persistence.GMListOpsSwitches(context.Background(), p.route, req)
}

// getCluster 仅返回已创建的单项开关。
func (p *actorGMOpsSwitch) getCluster(req *protocol.GmOpsSwitchGetRequest) (*protocol.GmOpsSwitchView, int32) {
	return persistence.GMGetOpsSwitch(context.Background(), p.route, req)
}

// setCluster 在同一次事务中复核操作者、目标和版本并提交回执。
func (p *actorGMOpsSwitch) setCluster(req *protocol.GmOpsSwitchSetRequest) (*protocol.GmOpsSwitchSetResponse, int32) {
	return persistence.GMSetOpsSwitch(context.Background(), p.route, req)
}
