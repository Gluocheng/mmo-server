// Package mail 管理每个角色的收件箱，背包变更统一交给 bag Actor。
package mail

import (
	"context"
	cfacade "github.com/cherry-game/cherry/facade"
	clog "github.com/cherry-game/cherry/logger"
	"github.com/cherry-game/cherry/net/parser/pomelo"
	cproto "github.com/cherry-game/cherry/net/proto"
	"github.com/example/mmo-server/internal/code"
	"github.com/example/mmo-server/internal/gameapp/world"
	"github.com/example/mmo-server/internal/persistence"
	"github.com/example/mmo-server/internal/protocol"
	"github.com/example/mmo-server/internal/sessionkey"
	"strconv"
	"time"
)

// ActorMails 负责邮箱子 Actor 的创建及到期清理。
type ActorMails struct{ pomelo.ActorBase }

// AliasID 注册 game.mail 路由。
func (p *ActorMails) AliasID() string { return "mail" }

// OnInit 在根 Actor 定时分批清理，读取与领取另行实时判断有效期。
func (p *ActorMails) OnInit() {
	p.Timer().AddOnce(time.Duration(persistence.MailSettings().CleanupMinutes)*time.Minute, p.cleanup)
}

// cleanup 限制单轮维护时间，出错时仍调度下一轮。
func (p *ActorMails) cleanup() {
	defer p.OnInit()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	report, err := persistence.MaintainMail(ctx)
	if err != nil || report.Warning {
		clog.Warnf("mail maintenance: %s err=%v", report, err)
	} else {
		clog.Infof("mail maintenance: %s", report)
	}
}

// OnFindChild 使用与背包相同的 UID 路由。
func (p *ActorMails) OnFindChild(msg *cfacade.Message) (cfacade.IActor, bool) {
	child, err := p.Child().Create(msg.TargetPath().ChildID, &inbox{})
	return child, err == nil
}

type inbox struct{ pomelo.ActorBase }

// OnInit 注册收件箱操作，所有角色标识均从网关会话解析。
func (p *inbox) OnInit() {
	p.Local().Register("list", p.list)
	p.Local().Register("detail", p.detail)
	p.Local().Register("take", p.take)
	p.Local().Register("takeAll", p.takeAll)
	p.Local().Register("delete", p.remove)
	p.Local().Register("deleteAll", p.removeAll)
	p.Local().Register("summary", p.summary)
	p.Remote().Register("offline", p.offline)
}

// offline 释放按 UID 创建的子 Actor。
func (p *inbox) offline() { p.Exit() }

// owner 拒绝尚未选角的请求，禁止从请求体指定收件角色。
func (p *inbox) owner(s *cproto.Session) int64 {
	id, err := strconv.ParseInt(s.GetString(sessionkey.PlayerID), 10, 64)
	if err != nil || id <= 0 {
		p.ResponseCode(s, code.PlayerNotEntered)
		return 0
	}
	return id
}

// respond 操作成功后只刷新一次红点，列表等只读请求无需推送。
func (p *inbox) respond(s *cproto.Session, playerID int64, out any, err error, changed bool) {
	if err != nil {
		rc := persistence.MailErrorCode(err)
		if rc == code.MailFailed {
			clog.Warnf("mail player=%d err=%v", playerID, err)
		}
		p.ResponseCode(s, rc)
		return
	}
	p.Response(s, out)
	if changed {
		if summary, err := persistence.InboxSummary(context.Background(), playerID); err == nil {
			p.Push(s, "onMailChange", summary)
		}
	}
}

// list 按投递时间倒序翻页。
func (p *inbox) list(s *cproto.Session, r *protocol.MailListRequest) {
	id := p.owner(s)
	if id == 0 {
		return
	}
	out, err := persistence.ListMail(context.Background(), id, r.GetBeforeTime(), r.GetBeforeId())
	p.respond(s, id, out, err, false)
}

// summary 返回当前角色未读和待领数量。
func (p *inbox) summary(s *cproto.Session, _ *protocol.None) {
	id := p.owner(s)
	if id == 0 {
		return
	}
	out, err := persistence.InboxSummary(context.Background(), id)
	p.respond(s, id, out, err, false)
}

// detail 首次打开时记录已读。
func (p *inbox) detail(s *cproto.Session, r *protocol.MailRequest) {
	id := p.owner(s)
	if id == 0 {
		return
	}
	out, err := persistence.ReadMail(context.Background(), id, r.GetId())
	p.respond(s, id, out, err, true)
}

// remove 单删必须提供有效编号，避免误入批量删除分支。
func (p *inbox) remove(s *cproto.Session, r *protocol.MailRequest) {
	if r.GetId() <= 0 {
		p.ResponseCode(s, code.MailInvalid)
		return
	}
	p.deleteMails(s, r.Id)
}

// removeAll 只删除已读且无待领附件的邮件。
func (p *inbox) removeAll(s *cproto.Session, _ *protocol.None) { p.deleteMails(s, 0) }

// deleteMails 返回实际删除数量。
func (p *inbox) deleteMails(s *cproto.Session, mailID int64) {
	id := p.owner(s)
	if id == 0 {
		return
	}
	n, err := persistence.DeleteMails(context.Background(), id, mailID)
	p.respond(s, id, &protocol.MailDeleteResponse{Deleted: n}, err, true)
}

// claim 每封独立提交；框架错误时交由调用方重新查询，避免重复发放。
func (p *inbox) claim(uid, playerID, id int64) *protocol.MailTakeResult {
	out := &protocol.MailTakeResult{Id: id}
	rc := p.CallWait(p.NewChildPath("bag", uid), "mailTake", &protocol.MailTakeInternal{PlayerId: playerID, Id: id}, out)
	if rc != code.OK {
		if rc < 40000 {
			rc = code.MailFailed
		}
		return &protocol.MailTakeResult{Id: id, Code: rc}
	}
	return out
}

// take 领取单封，成功后推送受影响背包。
func (p *inbox) take(s *cproto.Session, r *protocol.MailRequest) {
	id := p.owner(s)
	if id == 0 {
		return
	}
	if r.GetId() <= 0 {
		p.ResponseCode(s, code.MailInvalid)
		return
	}
	out := p.claim(s.Uid, id, r.Id)
	if out.Code != code.OK {
		p.ResponseCode(s, out.Code)
		return
	}
	p.respond(s, id, out, nil, true)
	for _, bag := range out.Bags {
		p.Push(s, "onBagChange", bag)
	}
}

// takeAll 以请求中的 id 为上批末尾游标，失败邮件保留，按背包类型只推最终快照。
func (p *inbox) takeAll(s *cproto.Session, r *protocol.MailRequest) {
	id := p.owner(s)
	if id == 0 {
		return
	}
	if r.GetId() < 0 {
		p.ResponseCode(s, code.MailInvalid)
		return
	}
	ids, more, err := persistence.PendingMailIDs(context.Background(), id, r.GetId())
	if err != nil {
		p.respond(s, id, nil, err, false)
		return
	}
	out := &protocol.MailBatchResponse{HasMore: more}
	if len(ids) > 0 {
		// 超时时部分信件可能已提交，调用方重新查询待领记录，不能整批补发。
		req := &protocol.MailBatchInternal{PlayerId: id, Ids: ids, SentAtNs: time.Now().UnixNano()}
		if rc := p.CallWait(p.NewChildPath("bag", s.Uid), "mailBatch", req, out); rc != code.OK {
			p.ResponseCode(s, code.MailFailed)
			return
		}
		out.HasMore = more || out.HasMore
	}
	p.respond(s, id, out, nil, len(out.Bags) > 0)
	for _, bag := range out.Bags {
		p.Push(s, "onBagChange", bag)
	}
}

// Notify 仅通知在线 UID，实际推送前由玩家 Actor 再核对当前角色，防止一账号多角串信。
func Notify(sender cfacade.IActor, uid, playerID, id int64) {
	if sender == nil {
		return
	}
	if _, online := world.AgentPath(uid); !online {
		return
	}
	sender.Call(cfacade.NewChildPath(sender.App().NodeID(), "player", uid), "mailArrived", &protocol.MailTakeInternal{PlayerId: playerID, Id: id})
}
