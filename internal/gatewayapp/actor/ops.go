package actor

import (
	"sync"

	cactor "github.com/cherry-game/cherry/net/actor"
	"github.com/cherry-game/cherry/net/parser/pomelo"
	"github.com/example/mmo-server/internal/code"
	"github.com/example/mmo-server/internal/protocol"
)

// ActorOps 提供仅集群可调用的网关连接管理接口。
type ActorOps struct {
	cactor.Base
}

func (p *ActorOps) AliasID() string {
	return "ops"
}

func (p *ActorOps) OnInit() {
	p.Remote().Register("kickAll", p.kickAll)
	p.Remote().Register("kickUID", p.kickUID)
}

// 登录之间仍可并行。按 UID 取快照前先等待在途认证完成，避免旧令牌已通过认证、
// 但尚未 Bind 的连接在改密踢线之后才绑定。快照完成后再执行可能触发回调的关闭操作。
var loginBarrier sync.RWMutex

// kickUID 按 SID 枚举本机所有设备。框架按 UID 只能找到最后一次绑定，不能用于多设备吊销。
// 即使本机没有命中也回传 UID，使调用方可以区分已执行与空回包。
func (p *ActorOps) kickUID(req *protocol.GmKickRequest) (*protocol.GmKickResponse, int32) {
	uid := req.GetUid()
	if uid <= 0 || req.PlayerId != 0 {
		return nil, code.GmBadRequest
	}
	var targets []*pomelo.Agent
	loginBarrier.Lock()
	pomelo.ForeachAgent(func(agent *pomelo.Agent) {
		if agent.UID() == uid {
			targets = append(targets, agent)
		}
	})
	loginBarrier.Unlock()
	for _, agent := range targets {
		agent.Kick(notLoginKick, true)
		// 即使踢线通知编码失败也要关闭连接，Close 本身可重复调用。
		agent.Close()
	}
	return &protocol.GmKickResponse{Uid: uid, Kicked: len(targets) > 0}, code.OK
}

// kickAll 关闭本节点全部 WebSocket 连接。
func (p *ActorOps) kickAll(_ *protocol.GmKickAllRequest) (*protocol.GmKickAllResponse, int32) {
	var n int32
	pomelo.ForeachAgent(func(agent *pomelo.Agent) {
		agent.Kick(&protocol.CodeOnly{Code: code.ServerMaintenance}, true)
		n++
	})
	return &protocol.GmKickAllResponse{Kicked: n}, code.OK
}
