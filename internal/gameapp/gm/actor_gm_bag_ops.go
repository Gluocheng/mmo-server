package gm

import (
	"context"
	"time"

	ccode "github.com/cherry-game/cherry/code"
	cfacade "github.com/cherry-game/cherry/facade"
	cproto "github.com/cherry-game/cherry/net/proto"
	"github.com/example/mmo-server/internal/code"
	"github.com/example/mmo-server/internal/gmauth"
	"github.com/example/mmo-server/internal/nodecfg"
	"github.com/example/mmo-server/internal/persistence"
	"github.com/example/mmo-server/internal/protocol"
	"google.golang.org/protobuf/proto"
)

// registerBagOps 固定内部路由，客户端不能指定 UID、权限或执行阶段。
func (p *actorGMBag) registerBagOps() {
	p.Remote().Register("clearPreview", p.bagOpsHandler("gmClearPreview", gmauth.PermBagClear, false))
	p.Remote().Register("clearConfirm", p.bagOpsHandler("gmClearConfirm", gmauth.PermBagClear, true))
	p.Remote().Register("movePreview", p.bagOpsHandler("gmMovePreview", gmauth.PermBagMove, false))
	p.Remote().Register("moveConfirm", p.bagOpsHandler("gmMoveConfirm", gmauth.PermBagMove, true))
}

// bagOpsHandler 角色离线时由 ActorBags.OnFindChild 创建，失败或超时也绝不降级直写。
func (p *actorGMBag) bagOpsHandler(method, perm string, confirm bool) func(*protocol.GmBagOpsRequest) (*protocol.GmBagOpsResponse, int32) {
	return func(req *protocol.GmBagOpsRequest) (*protocol.GmBagOpsResponse, int32) {
		op := persistence.GMBagOperation{Perm: perm, Confirm: confirm, Req: req}
		if !persistence.ValidGMBagRequest(req, perm, confirm) {
			op.Reject(context.Background(), code.GmBadRequest)
			return nil, code.GmBadRequest
		}
		rec, found, err := persistence.GetPlayerByID(req.PlayerId)
		if err != nil {
			return nil, code.GmSessionUnavailable
		}
		// 软删后仍可按 UID 核对原单。子 Actor 先复核当前权限和回执，
		// 无回执时由 applyLocked 锁定角色并拒绝已删除角色的首次写入。
		if !found || rec.Uid < 1 || (rec.Deleted && !confirm) {
			c := int32(code.GmTargetNotFound)
			if confirm {
				c = code.GmPreviewMismatch
			}
			op.Reject(context.Background(), c)
			return nil, c
		}
		rsp, c := p.callBagChild(rec.Uid, method, req)
		if c == code.OK {
			return rsp, code.OK
		}
		if c < 40000 {
			if confirm {
				return nil, code.GmOperationPending
			}
			return nil, code.GmSessionUnavailable
		}
		return nil, c
	}
}

// callBagChild 只投递到本节点按角色查出的 UID 背包。框架本地 CallWait 的无缓冲通道
// 在超时后无人接收，会卡住子 Actor。每次独占一个单槽通道，超时也不能关闭或复用。
func (p *actorGMBag) callBagChild(uid int64, method string, req *protocol.GmBagOpsRequest) (*protocol.GmBagOpsResponse, int32) {
	switch method {
	case "gmClearPreview", "gmClearConfirm", "gmMovePreview", "gmMoveConfirm":
	default:
		return nil, code.GmBadRequest
	}
	if uid < 1 || req == nil || p.Path().NodeID != p.App().NodeID() {
		return nil, code.GmBadRequest
	}
	reply := make(chan interface{}, 1)
	msg := cfacade.GetMessage()
	msg.Source, msg.Target = p.Path().String(), p.NewChildPath("bag", uid)
	// 投递后接收者可能比当前 RPC 活得更久，不能再引用原请求及其嵌套字段。
	msg.FuncName, msg.Args, msg.ChanResult = method, proto.Clone(req), reply
	if !p.App().ActorSystem().PostRemote(&msg) {
		return nil, ccode.ActorInvokeRemoteError
	}
	timer := time.NewTimer(nodecfg.CallTimeout())
	defer timer.Stop()
	select {
	case result := <-reply:
		rsp, ok := result.(*cproto.Response)
		if !ok || rsp == nil {
			return nil, ccode.ActorResponseIsError
		}
		if rsp.Code != code.OK {
			return nil, rsp.Code
		}
		var out protocol.GmBagOpsResponse
		if len(rsp.Data) == 0 || p.App().Serializer().Unmarshal(rsp.Data, &out) != nil {
			return nil, ccode.ActorUnmarshalError
		}
		return &out, code.OK
	case <-timer.C:
		return nil, ccode.ActorCallTimeout
	}
}
