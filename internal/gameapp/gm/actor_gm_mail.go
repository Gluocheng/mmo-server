package gm

import (
	"context"
	"fmt"
	"time"

	cfacade "github.com/cherry-game/cherry/facade"
	clog "github.com/cherry-game/cherry/logger"
	"github.com/cherry-game/cherry/net/parser/pomelo"
	"github.com/example/mmo-server/internal/gameapp/mail"
	"github.com/example/mmo-server/internal/persistence"
	pb "github.com/example/mmo-server/internal/protocolpb/gen"
)

type actorGMMail struct{ pomelo.ActorBase }

// OnInit 注册发信、进度和审计查询，范围由具体写入口决定。
func (p *actorGMMail) OnInit() {
	p.Remote().Register("send", p.send)
	p.Remote().Register("send-all", p.sendAll)
	p.Remote().Register("job", persistence.GMMailJob)
	p.Remote().Register("resume", persistence.ResumeGMMailJob)
	p.Remote().Register("list", persistence.GMMailList)
	p.Remote().Register("claims", persistence.GMMailClaims)
}

// send 向单一角色投递。
func (p *actorGMMail) send(r *pb.GmMailSendRequest) (*pb.GmMailSendResponse, int32) {
	return p.deliver(r, false)
}

// sendAll 仅创建全服任务，不在 GM 调用内等待所有收件人。
func (p *actorGMMail) sendAll(r *pb.GmMailSendRequest) (*pb.GmMailSendResponse, int32) {
	return p.deliver(r, true)
}

// deliver 审计所有业务结果，详情只记录可追溯的编号。
func (p *actorGMMail) deliver(r *pb.GmMailSendRequest, all bool) (*pb.GmMailSendResponse, int32) {
	action := persistence.GMActionMailSend
	if all {
		action = persistence.GMActionMailSendAll
	}
	out, c := persistence.SendGMMail(context.Background(), r, all, mailNotifier(p))
	detail := fmt.Sprintf("requestId=%.128q mailId=%d playerMailId=%d jobId=%d", r.GetRequestId(), out.GetMailId(), out.GetPlayerMailId(), out.GetJobId())
	persistence.WriteGMOpLog(r.GetOperator(), action, 0, r.GetPlayerId(), detail, c)
	return out, c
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
