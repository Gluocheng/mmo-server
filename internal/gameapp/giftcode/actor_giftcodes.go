// Package giftcode 仅接收已进场玩家的兑换请求，奖励统一由系统邮件发放。
package giftcode

import (
	"context"
	"strconv"
	"time"

	cfacade "github.com/cherry-game/cherry/facade"
	"github.com/cherry-game/cherry/net/parser/pomelo"
	cproto "github.com/cherry-game/cherry/net/proto"
	"github.com/example/mmo-server/internal/code"
	"github.com/example/mmo-server/internal/gameapp/mail"
	"github.com/example/mmo-server/internal/gameapp/world"
	"github.com/example/mmo-server/internal/persistence"
	"github.com/example/mmo-server/internal/protocol"
	"github.com/example/mmo-server/internal/sessionkey"
)

// ActorGiftCodes 按网关已绑定的 UID 分派，不让同一礼包码的等待阻塞其他玩家。
type ActorGiftCodes struct{ pomelo.ActorBase }

// AliasID 注册 game.giftcode.redeem 路由的处理器名。
func (p *ActorGiftCodes) AliasID() string { return "giftcode" }

// OnFindChild 使用网关与背包、邮箱共用的 UID 路由。
func (p *ActorGiftCodes) OnFindChild(msg *cfacade.Message) (cfacade.IActor, bool) {
	child, err := p.Child().Create(msg.TargetPath().ChildID, &redeemer{})
	return child, err == nil
}

type redeemer struct{ pomelo.ActorBase }

// OnInit 兑换无常驻内存，空闲时自行退出，不依赖登出通知来回收。
func (p *redeemer) OnInit() {
	p.Local().Register("redeem", p.redeem)
	p.scheduleIdle()
}

// scheduleIdle 使用 Actor 记录的真实时间，游戏时间调整不影响释放。
func (p *redeemer) scheduleIdle() {
	p.Timer().AddOnce(time.Minute, func() {
		if time.Now().Unix()-p.LastAt() >= 60 {
			p.Exit()
			return
		}
		p.scheduleIdle()
	})
}

// redeem 回包不携带原码，推送前由玩家 Actor 再次核实当前收件角色。
func (p *redeemer) redeem(s *cproto.Session, r *protocol.GiftCodeRedeemRequest) {
	if s == nil {
		return
	}
	out, c := redeemOnline(s, p.ActorID(), r, func(n persistence.GMMailNotification) { mail.Notify(p, n.UID, n.PlayerID, n.PlayerMailID) })
	if c != code.OK {
		p.ResponseCode(s, c)
		return
	}
	p.Response(s, out)
}

// redeemOnline 拒绝过期网关路径和跨角色请求；数据库还需在事务内核实归属与软删除状态。
func redeemOnline(s *cproto.Session, actorID string, r *protocol.GiftCodeRedeemRequest, notify func(persistence.GMMailNotification)) (*protocol.GiftCodeRedeemResponse, int32) {
	if r != nil {
		defer func() { r.Code = "" }()
	}
	if s == nil || !s.IsBind() || actorID != strconv.FormatInt(s.Uid, 10) || r.GetPlayerId() < 1 ||
		s.GetString(sessionkey.PlayerID) != strconv.FormatInt(r.PlayerId, 10) {
		return nil, code.PlayerNotFound
	}
	if path, online := world.AgentPath(s.Uid); !online || path != s.AgentPath {
		return nil, code.PlayerNotFound
	}
	return persistence.RedeemGiftCode(context.Background(), s.Uid, r, notify)
}
