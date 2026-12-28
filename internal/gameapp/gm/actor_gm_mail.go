package gm

import (
	"context"
	"fmt"
	"time"

	cfacade "github.com/cherry-game/cherry/facade"
	clog "github.com/cherry-game/cherry/logger"
	"github.com/cherry-game/cherry/net/parser/pomelo"
	cprofile "github.com/cherry-game/cherry/profile"
	"github.com/example/mmo-server/internal/code"
	"github.com/example/mmo-server/internal/gameapp/mail"
	"github.com/example/mmo-server/internal/gmmail"
	"github.com/example/mmo-server/internal/persistence"
	pb "github.com/example/mmo-server/internal/protocolpb/gen"
	"google.golang.org/protobuf/types/known/wrapperspb"
)

type actorGMMail struct{ pomelo.ActorBase }

// OnInit 只注册有版本的管理入口，旧版裸发信或恢复请求不得绕过目标校验。
func (p *actorGMMail) OnInit() {
	p.Remote().Register(gmmail.Method, p.manage)
}

// manage 使用与 Cherry 订阅一致的主体，客户端提交的路由不能改变节点或数据库。
func (p *actorGMMail) manage(in *wrapperspb.BytesValue) (*wrapperspb.BytesValue, int32) {
	prefix := cprofile.GetConfig("cluster").GetConfig("nats").GetString("prefix", "node")
	route := fmt.Sprintf("cherry-%s.remote.%s.%s", prefix, p.App().NodeType(), p.App().NodeID())
	return dispatchMail(route, in, mailNotifier(p))
}

// dispatchMail 不接受旧明文协议；明确拒绝另记，恢复事务已有操作凭证的结果不重复记。
func dispatchMail(route string, in *wrapperspb.BytesValue, notify func(persistence.GMMailNotification)) (*wrapperspb.BytesValue, int32) {
	op, a, m, ok := gmmail.DecodeCall(in)
	if !ok {
		return nil, code.MailInvalid
	}
	if route == "" || a.Route != route {
		return nil, code.MailConflict
	}
	out, c := persistence.ManageMail(context.Background(), op, a, m, notify)
	if c != code.OK {
		switch r := m.(type) {
		case *pb.GmMailSendRequest:
			persistence.RecordMailRejection(a, op, r.RequestId, r.PlayerId, 0, c)
		case *pb.GmMailResumeRequest:
			if c == code.GmForbidden || c == code.MailInvalid {
				persistence.RecordMailRejection(a, op, r.RequestId, 0, r.JobId, c)
			}
		}
		return nil, c
	}
	reply, err := gmmail.Encode(op, a, out, min(10, persistence.MailSettings().MaxItems))
	if err != nil {
		return nil, code.MailFailed
	}
	return reply, code.OK
}

// mailNotifier 复用玩家邮箱的在线和当前角色检查。
func mailNotifier(sender cfacade.IActor) func(persistence.GMMailNotification) {
	return func(n persistence.GMMailNotification) { mail.Notify(sender, n.UID, n.PlayerID, n.PlayerMailID) }
}

// OnInit 根 Actor 随节点启动，恢复任务无需等待首次 GM 请求。
func (p *ActorGM) OnInit() {
	ctx, cancel := context.WithCancel(context.Background())
	p.stopMail = cancel
	p.mailDone = make(chan struct{})
	go p.runMail(ctx)
}

// runMail 有积压时连续处理，空闲或失败时降频查询。
func (p *ActorGM) runMail(ctx context.Context) {
	defer close(p.mailDone)
	notify := mailNotifier(p)
	for ctx.Err() == nil {
		worked, err := persistence.RunGMMailBatch(ctx, notify)
		if err != nil && ctx.Err() == nil {
			clog.Warnf("gm mail delivery: %v", err)
		}
		if worked {
			continue
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Second):
		}
	}
}

// OnStop 等待在途事务退出，避免 Actor 停止后继续推送。
func (p *ActorGM) OnStop() {
	if p.stopMail != nil {
		p.stopMail()
		<-p.mailDone
	}
}
