package actor

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"

	cfacade "github.com/cherry-game/cherry/facade"
	clog "github.com/cherry-game/cherry/logger"
	cactor "github.com/cherry-game/cherry/net/actor"
	cnats "github.com/cherry-game/cherry/net/nats"
	cproto "github.com/cherry-game/cherry/net/proto"
	"github.com/example/mmo-server/internal/authcfg"
	"github.com/example/mmo-server/internal/code"
	"github.com/example/mmo-server/internal/loginapp/admit"
	"github.com/example/mmo-server/internal/persistence"
	"github.com/example/mmo-server/internal/protocol"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/wrapperspb"
)

// ActorPwd 登录服密码哈希父 Actor，路径 {node}.pwd。只负责限流和分发，不算哈希。
type ActorPwd struct {
	cactor.Base
	gate *admit.Gate
}

func (p *ActorPwd) AliasID() string {
	return "pwd"
}

// OnInit 按数据库连接池建好密码工人。工人只算哈希和写账号。
func (p *ActorPwd) OnInit() {
	n := authcfg.PasswordWorkers()
	clog.Infof("login password workers=%d", n)
	p.gate = admit.New(n)
	for i := 0; i < n; i++ {
		if _, err := p.Child().Create(strconv.Itoa(i), &ActorPwdWorker{id: i}); err != nil {
			clog.Warnf("create login password worker %d: %v", i, err)
		}
	}
}

// OnRemoteReceived 把限流和发 token 放在工人外面。工人名额只包住哈希和写账号。
func (p *ActorPwd) OnRemoteReceived(m *cfacade.Message) (bool, bool) {
	if m == nil || m.FuncName != "issueToken" {
		return true, false
	}
	go p.issueOutside(m)
	return false, false
}

// issueOutside 在工人名额外做限流、封禁和发 token。哈希交给子工人。
func (p *ActorPwd) issueOutside(m *cfacade.Message) {
	req, err := issueRequest(m)
	if err != nil || req == nil || strings.TrimSpace(req.Nickname) == "" || strings.TrimSpace(req.Password) == "" {
		replyCode(m, code.LoginFail)
		return
	}
	if c := rejectIfMaintenance(); c != code.OK {
		replyCode(m, c)
		return
	}
	if blocked, blockErr := persistence.IsLoginBlocked(req.ClientIp, req.Nickname); blockErr == nil && blocked {
		replyCode(m, code.LoginRateLimited)
		return
	}
	deviceID := strings.TrimSpace(req.DeviceId)
	if deviceID == "" {
		replyCode(m, code.DeviceIDRequired)
		return
	}

	start := 0
	if path := m.TargetPath(); path != nil && path.ChildID != "" {
		if n, conv := strconv.Atoi(path.ChildID); conv == nil {
			start = n
		}
	}
	id, ok := p.gate.AcquireFrom(start)
	if !ok {
		replyCode(m, code.LoginBusy)
		return
	}
	// 子工人只回传已验证的 UID 和密码版本，保留公开登录协议及工人名额边界。
	var reply wrapperspb.BytesValue
	rc := p.CallWait(p.NewMyChildPath(strconv.Itoa(id)), "hashAccount", req, &reply)
	p.gate.Release(id)
	var account persistence.VerifiedLogin
	if rc != code.OK || json.Unmarshal(reply.Value, &account) != nil || account.UID < 1 {
		_ = persistence.RecordLoginFailure(req.ClientIp, req.Nickname)
		if rc == code.OK {
			rc = code.LoginFail
		}
		replyCode(m, rc)
		return
	}
	if c := rejectIfBanned(account.UID); c != code.OK {
		replyCode(m, c)
		return
	}
	_ = persistence.ClearLoginFailure(req.ClientIp, req.Nickname)
	accessToken, accessExpireAt, refreshToken, refreshExpireAt, err := persistence.IssueLoginTokenPair(account.UID, deviceID, account.PasswordChangedAt)
	if err != nil {
		clog.Warnf("issueToken pair fail uid=%d err=%v", account.UID, err)
		replyCode(m, code.LoginFail)
		return
	}
	replyIssue(m, &protocol.IssueTokenResponse{
		Uid:             account.UID,
		AccessToken:     accessToken,
		AccessExpireAt:  accessExpireAt,
		RefreshToken:    refreshToken,
		RefreshExpireAt: refreshExpireAt,
	})
}

func issueRequest(m *cfacade.Message) (*protocol.IssueTokenRequest, error) {
	raw, ok := m.Args.([]byte)
	if !ok {
		return nil, errors.New("issue args")
	}
	req := &protocol.IssueTokenRequest{}
	if err := proto.Unmarshal(raw, req); err != nil {
		return nil, err
	}
	return req, nil
}

// ActorPwdWorker 只算哈希并写账号。限流和发 token 不占这个名额。
type ActorPwdWorker struct {
	cactor.Base
	id int
}

func (p *ActorPwdWorker) OnInit() {
	p.Remote().Register("hashAccount", p.hashAccount)
}

// hashAccount 在事务外算 bcrypt，再在短事务里查号或建号。
func (p *ActorPwdWorker) hashAccount(req *protocol.IssueTokenRequest) (*wrapperspb.BytesValue, int32) {
	if req == nil {
		return nil, code.LoginFail
	}
	account, err := persistence.VerifyOrCreateLogin(context.Background(), req.Nickname, req.Password)
	if err != nil || account.UID < 1 {
		clog.Warnf("issueToken account fail nickname=%s uid=%d err=%v", req.Nickname, account.UID, err)
		if errors.Is(err, persistence.ErrInvalidPassword) {
			return nil, code.InvalidPassword
		}
		return nil, code.LoginFail
	}
	data, err := json.Marshal(account)
	if err != nil {
		return nil, code.LoginFail
	}
	return wrapperspb.Bytes(data), code.OK
}

func replyCode(m *cfacade.Message, c int32) {
	replyProto(m, &cproto.Response{Code: c})
}

func replyIssue(m *cfacade.Message, rsp *protocol.IssueTokenResponse) {
	data, err := proto.Marshal(rsp)
	if err != nil {
		clog.Warnf("reply issue token err=%v", err)
		replyCode(m, code.LoginFail)
		return
	}
	replyProto(m, &cproto.Response{Code: code.OK, Data: data})
}

func replyProto(m *cfacade.Message, rsp *cproto.Response) {
	if m == nil || m.Reply == "" {
		return
	}
	body, err := proto.Marshal(rsp)
	if err != nil {
		clog.Warnf("reply login code=%d err=%v", rsp.GetCode(), err)
		return
	}
	if err = cnats.ReplySync(m.ReqID, m.Reply, body); err != nil {
		clog.Warnf("reply login code=%d err=%v", rsp.GetCode(), err)
	}
}
