package gm

import (
	"errors"

	cfacade "github.com/cherry-game/cherry/facade"
	clog "github.com/cherry-game/cherry/logger"
	"github.com/example/mmo-server/internal/protocol"
)

type gmKicker interface {
	App() cfacade.IApplication
	CallWait(targetPath, funcName string, arg, reply any) int32
}

var errKickIncomplete = errors.New("未取得所有网关的踢线回执")

// kickUIDOnGates 等待发现列表内每个网关的执行结果。某个网关失败仍继续通知其余网关，
// 无法完成发现、通信失败、空回执和错号一律不能作为已吊销凭据。
func kickUIDOnGates(p gmKicker, uid int64) (bool, error) {
	if uid < 1 || p == nil || p.App() == nil || p.App().Discovery() == nil {
		return false, errKickIncomplete
	}
	members := p.App().Discovery().ListByType(gateNodeType)
	if len(members) == 0 {
		return false, errKickIncomplete
	}
	var kicked bool
	var err error
	for _, member := range members {
		if member == nil || member.GetNodeID() == "" {
			err = errKickIncomplete
			continue
		}
		target := cfacade.NewPath(member.GetNodeID(), "ops")
		var rsp protocol.GmKickResponse
		rc := p.CallWait(target, "kickUID", &protocol.GmKickRequest{Uid: uid}, &rsp)
		if rc != 0 || rsp.Uid != uid {
			clog.Warnf("gm kickUID gate=%s uid=%d code=%d", member.GetNodeID(), uid, rc)
			err = errKickIncomplete
			continue
		}
		kicked = kicked || rsp.Kicked
	}
	return kicked, err
}

// kickAllOnGates 通知全部 gate 关闭本节点所有连接，返回踢到的连接数之和。
func kickAllOnGates(p gmKicker) int32 {
	if p == nil || p.App() == nil || p.App().Discovery() == nil {
		return 0
	}
	var total int32
	members := p.App().Discovery().ListByType(gateNodeType)
	for _, member := range members {
		target := cfacade.NewPath(member.GetNodeID(), "ops")
		var rsp protocol.GmKickAllResponse
		if rc := p.CallWait(target, "kickAll", &protocol.GmKickAllRequest{}, &rsp); rc != 0 {
			clog.Warnf("gm kickAll call gate=%s code=%d", member.GetNodeID(), rc)
			continue
		}
		total += rsp.Kicked
	}
	return total
}
