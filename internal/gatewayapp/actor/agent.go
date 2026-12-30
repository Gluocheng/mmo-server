package actor

import (
	"net"
	"strings"

	cstring "github.com/cherry-game/cherry/extend/string"
	cfacade "github.com/cherry-game/cherry/facade"
	clog "github.com/cherry-game/cherry/logger"
	cactor "github.com/cherry-game/cherry/net/actor"
	"github.com/cherry-game/cherry/net/parser/pomelo"
	pmessage "github.com/cherry-game/cherry/net/parser/pomelo/message"
	cproto "github.com/cherry-game/cherry/net/proto"
	cprofile "github.com/cherry-game/cherry/profile"
	"github.com/example/mmo-server/internal/authcfg"
	"github.com/example/mmo-server/internal/code"
	"github.com/example/mmo-server/internal/loginroute"
	"github.com/example/mmo-server/internal/persistence"
	"github.com/example/mmo-server/internal/protocol"
	"github.com/example/mmo-server/internal/sessionkey"
	"google.golang.org/protobuf/proto"
)

const (
	loginRoute        = "gate.user.login"
	issueTokenRoute   = "gate.user.issueToken"
	refreshTokenRoute = "gate.user.refreshToken"

	policyKickOld     = "kick_old"
	policyCoexist     = "coexist"
	policyDeviceLimit = "device_limit"
)

var beforeEnterRoutes = map[string]struct{}{
	"game.player.select": {},
	"game.player.create": {},
	"game.player.enter":  {},
}

var notLoginKick = &protocol.CodeOnly{Code: code.PlayerDenyLogin}

func loginTargetPath(app cfacade.IApplication) string {
	return loginroute.NextSessionPath(loginNodeIDs(app), authcfg.SessionWorkers())
}

func passwordTargetPath(app cfacade.IApplication) string {
	return loginroute.NextPasswordPath(loginNodeIDs(app), authcfg.PasswordWorkers())
}

func loginNodeIDs(app cfacade.IApplication) []string {
	if app == nil || app.Discovery() == nil {
		return nil
	}
	list := app.Discovery().ListByType("login")
	ids := make([]string, 0, len(list))
	for _, member := range list {
		if member == nil {
			continue
		}
		id := cstring.ToString(member.GetNodeID())
		if id != "" {
			ids = append(ids, id)
		}
	}
	sortStrings(ids)
	return ids
}

func sortStrings(ids []string) {
	for i := 1; i < len(ids); i++ {
		j := i
		for j > 0 && ids[j] < ids[j-1] {
			ids[j], ids[j-1] = ids[j-1], ids[j]
			j--
		}
	}
}

// AgentActor 每个连接一个子 Actor
type AgentActor struct {
	cactor.Base
}

func (p *AgentActor) OnInit() {
	p.Local().Register("issueToken", p.issueToken)
	p.Local().Register("login", p.login)
	p.Local().Register("refreshToken", p.refreshToken)
	p.Local().Register("logout", p.logout)
	p.Remote().Register("setSession", p.setSession)
}

func (p *AgentActor) issueToken(session *cproto.Session, req *protocol.IssueTokenRequest) {
	if req == nil {
		pomelo.ResponseCode(p, session.AgentPath, session.Sid, session.GetMID(), code.LoginFail)
		return
	}
	agent, ok := pomelo.GetAgentWithSID(p.ActorID())
	if !ok {
		pomelo.ResponseCode(p, session.AgentPath, session.Sid, session.GetMID(), code.LoginFail)
		return
	}
	target := passwordTargetPath(p.App())
	if target == "" {
		pomelo.ResponseCode(p, session.AgentPath, session.Sid, session.GetMID(), code.LoginRPCFail)
		return
	}
	rsp := &protocol.IssueTokenResponse{}
	reqCopy := proto.Clone(req).(*protocol.IssueTokenRequest)
	reqCopy.ClientIp = clientIPFromRemoteAddr(agent.RemoteAddr())
	errCode := p.App().ActorSystem().CallWait(p.PathString(), target, "issueToken", reqCopy, rsp)
	if code.IsFail(errCode) {
		pomelo.ResponseCode(p, session.AgentPath, session.Sid, session.GetMID(), mapAuthCode(errCode, code.LoginRPCFail))
		return
	}
	if rsp.AccessToken != "" {
		// 已绑定的连接请求另一组凭据时，不替换当前登录态用于刷新、登出的令牌。
		if agent, ok := pomelo.GetAgentWithSID(p.ActorID()); ok && matchesLogin(agent.Session(), rsp.Uid, strings.TrimSpace(req.DeviceId)) {
			agent.Session().Set(sessionkey.AccessToken, rsp.AccessToken)
			agent.Session().Set(sessionkey.Token, rsp.AccessToken)
			agent.Session().Set(sessionkey.RefreshToken, rsp.RefreshToken)
		}
	}
	pomelo.Response(p, session.AgentPath, session.Sid, session.GetMID(), rsp)
}

func clientIPFromRemoteAddr(addr string) string {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return addr
	}
	return host
}

func (p *AgentActor) login(session *cproto.Session, req *protocol.TokenLoginRequest) {
	agent, ok := pomelo.GetAgentWithSID(p.ActorID())
	if !ok {
		return
	}
	if req == nil {
		pomelo.ResponseCode(p, session.AgentPath, session.Sid, session.GetMID(), code.LoginFail)
		return
	}
	deviceID := strings.TrimSpace(req.DeviceId)
	if deviceID == "" {
		pomelo.ResponseCode(p, session.AgentPath, session.Sid, session.GetMID(), code.DeviceIDRequired)
		return
	}
	accessToken := req.AccessToken
	if accessToken == "" {
		accessToken = req.Token
	}
	if accessToken == "" {
		pomelo.ResponseCode(p, session.AgentPath, session.Sid, session.GetMID(), code.LoginFail)
		return
	}
	target := loginTargetPath(p.App())
	if target == "" {
		clog.Error("no login node in discovery")
		pomelo.ResponseCode(p, session.AgentPath, session.Sid, session.GetMID(), code.LoginRPCFail)
		return
	}
	rsp := &protocol.TokenLoginResponse{}
	authReq := &protocol.TokenLoginRequest{
		AccessToken: accessToken,
		ServerId:    req.ServerId,
		DeviceId:    deviceID,
	}
	// 让运营踢线在本次校验和绑定都完成之后枚举，避免漏掉已经校验过的旧凭据。
	loginBarrier.RLock()
	defer loginBarrier.RUnlock()
	errCode := p.App().ActorSystem().CallWait(p.PathString(), target, "authToken", authReq, rsp)
	if code.IsFail(errCode) {
		pomelo.ResponseCode(p, session.AgentPath, session.Sid, session.GetMID(), mapAuthCode(errCode, code.LoginRPCFail))
		return
	}
	if rsp.Uid < 1 || session.Sid != agent.SID() {
		pomelo.ResponseCode(p, session.AgentPath, session.Sid, session.GetMID(), code.LoginFail)
		return
	}

	policy, maxDevices := sessionPolicyConfig()
	oldAgent, bindCode := bindLogin(agent, rsp.Uid, deviceID, policy, maxDevices)
	if bindCode != code.OK {
		pomelo.ResponseCode(p, session.AgentPath, session.Sid, session.GetMID(), bindCode)
		return
	}
	if policy == policyKickOld {
		if oldAgent != nil {
			oldAgent.Kick(notLoginKick, true)
		}
		p.kickUIDOnOtherGates(rsp.Uid)
	}
	agent.Session().Set(sessionkey.ServerID, cstring.ToString(req.ServerId))
	agent.Session().Set(sessionkey.AccessToken, accessToken)
	agent.Session().Set(sessionkey.Token, accessToken)
	agent.Session().Set(sessionkey.DeviceID, deviceID)
	// 所有会话策略（kick_old/coexist/device_limit）登录成功后都写入设备记录；失败只记日志不阻断登录。
	recordDeviceLogin(rsp.Uid, deviceID, session.Sid, clientIPFromRemoteAddr(agent.RemoteAddr()), nodeIDOf(p))
	pomelo.Response(p, session.AgentPath, session.Sid, session.GetMID(), rsp)
}

// matchesLogin 对照当前连接的实际绑定。认证返回的 UID 才可信，不能只看请求带来的设备名。
func matchesLogin(s *cproto.Session, uid int64, deviceID string) bool {
	return !s.IsBind() || (s.Uid == uid && s.GetString(sessionkey.DeviceID) == deviceID)
}

// bindLogin 同一 SID 未退出时只允许原账号、原设备。拒绝必须发生在占用名额和变更索引之前，
// 既不删除原设备，也不能影响另一个 SID 上合法的登录。原绑定无需重复写入框架 UID 索引。
func bindLogin(agent *pomelo.Agent, uid int64, deviceID, policy string, maxDevices int) (*pomelo.Agent, int32) {
	if !matchesLogin(agent.Session(), uid, deviceID) {
		return nil, code.LoginFail
	}
	if agent.IsBind() {
		return nil, code.OK
	}
	if policy == policyDeviceLimit {
		allowed, err := persistence.RegisterDeviceSession(uid, deviceID, maxDevices)
		if err != nil {
			clog.Warnf("register device session fail uid=%d err=%v", uid, err)
			return nil, code.LoginFail
		}
		if !allowed {
			return nil, code.DeviceLimitReached
		}
	}
	old, err := agent.Bind(uid)
	if err != nil {
		clog.Warnf("bind uid fail: %v", err)
		if policy == policyDeviceLimit {
			_ = persistence.RemoveDeviceSession(uid, deviceID)
		}
		return nil, code.LoginFail
	}
	return old, code.OK
}

func (p *AgentActor) refreshToken(session *cproto.Session, req *protocol.RefreshTokenRequest) {
	agent, ok := pomelo.GetAgentWithSID(p.ActorID())
	if !ok {
		return
	}
	if req == nil || req.RefreshToken == "" {
		pomelo.ResponseCode(p, session.AgentPath, session.Sid, session.GetMID(), code.LoginFail)
		return
	}
	target := loginTargetPath(p.App())
	if target == "" {
		pomelo.ResponseCode(p, session.AgentPath, session.Sid, session.GetMID(), code.LoginRPCFail)
		return
	}
	rsp := &protocol.RefreshTokenResponse{}
	errCode := p.App().ActorSystem().CallWait(p.PathString(), target, "refreshToken", req, rsp)
	if code.IsFail(errCode) || rsp.AccessToken == "" || rsp.RefreshToken == "" {
		if code.IsFail(errCode) {
			pomelo.ResponseCode(p, session.AgentPath, session.Sid, session.GetMID(), mapAuthCode(errCode, code.LoginFail))
		} else {
			pomelo.ResponseCode(p, session.AgentPath, session.Sid, session.GetMID(), code.LoginFail)
		}
		return
	}
	agent.Session().Set(sessionkey.AccessToken, rsp.AccessToken)
	agent.Session().Set(sessionkey.Token, rsp.AccessToken)
	agent.Session().Set(sessionkey.RefreshToken, rsp.RefreshToken)
	// 刷新成功后更新设备记录的 lastSeenAt/expireAt；记录缺失时按本连接补建。
	if session.Uid > 0 {
		recordDeviceRefresh(session.Uid, agent.Session().GetString(sessionkey.DeviceID), session.Sid, clientIPFromRemoteAddr(agent.RemoteAddr()), nodeIDOf(p))
	}
	pomelo.Response(p, session.AgentPath, session.Sid, session.GetMID(), rsp)
}

func (p *AgentActor) logout(session *cproto.Session, req *protocol.LogoutRequest) {
	agent, ok := pomelo.GetAgentWithSID(p.ActorID())
	if !ok {
		return
	}
	if !session.IsBind() || req == nil {
		pomelo.ResponseCode(p, session.AgentPath, session.Sid, session.GetMID(), code.LoginFail)
		return
	}
	accessToken := req.AccessToken
	if accessToken == "" {
		accessToken = req.Token
	}
	if accessToken == "" {
		accessToken = agent.Session().GetString(sessionkey.AccessToken)
	}
	refreshToken := req.RefreshToken
	if refreshToken == "" {
		refreshToken = agent.Session().GetString(sessionkey.RefreshToken)
	}
	if accessToken == "" && refreshToken == "" {
		pomelo.ResponseCode(p, session.AgentPath, session.Sid, session.GetMID(), code.LoginFail)
		return
	}
	target := loginTargetPath(p.App())
	if target == "" {
		pomelo.ResponseCode(p, session.AgentPath, session.Sid, session.GetMID(), code.LoginRPCFail)
		return
	}
	rsp := &protocol.LogoutResponse{}
	logoutReq := &protocol.LogoutRequest{
		AccessToken:  accessToken,
		RefreshToken: refreshToken,
	}
	errCode := p.App().ActorSystem().CallWait(p.PathString(), target, "logout", logoutReq, rsp)
	if code.IsFail(errCode) || !rsp.Ok {
		if code.IsFail(errCode) {
			pomelo.ResponseCode(p, session.AgentPath, session.Sid, session.GetMID(), mapAuthCode(errCode, code.LoginFail))
		} else {
			pomelo.ResponseCode(p, session.AgentPath, session.Sid, session.GetMID(), code.LoginFail)
		}
		return
	}

	if session.Uid > 0 {
		deviceID := agent.Session().GetString(sessionkey.DeviceID)
		_ = persistence.RemoveDeviceSession(session.Uid, deviceID)
		// 登出删除本连接的设备记录（按 gatewaySid 条件删除，避免误删同设备新会话记录）。
		removeDeviceRecord(session.Uid, deviceID, session.Sid)
	}
	// 先入发送队列再 Unbind。pomelo.Response 按 sid 异步查表，Unbind 会立刻删掉记录，客户端收不到回包。
	agent.Response(session, rsp)
	agent.Unbind()
	agent.Session().Remove(sessionkey.Token)
	agent.Session().Remove(sessionkey.AccessToken)
	agent.Session().Remove(sessionkey.RefreshToken)
	agent.Session().Remove(sessionkey.DeviceID)
	agent.Session().Remove(sessionkey.PlayerID)
	agent.Session().Remove(sessionkey.ServerID)
}

func (p *AgentActor) setSession(req *protocol.StringKeyValue) {
	if req == nil || req.Key == "" {
		return
	}
	agent, ok := pomelo.GetAgentWithSID(p.ActorID())
	if !ok {
		return
	}
	agent.Session().Set(req.Key, req.Value)
}

func (p *AgentActor) OnSessionClose(agent *pomelo.Agent) {
	session := agent.Session()
	if session.Uid > 0 {
		deviceID := session.GetString(sessionkey.DeviceID)
		_ = persistence.RemoveDeviceSession(session.Uid, deviceID)
		// 仅当记录仍是本连接写入（gatewaySid 一致）才删除，防止踢旧连接时误删同设备新会话记录。
		removeDeviceRecord(session.Uid, deviceID, session.Sid)
	}
	serverID := session.GetString(sessionkey.ServerID)
	if serverID == "" {
		p.Exit()
		return
	}
	childID := cstring.ToString(session.Uid)
	if childID != "" {
		target := cfacade.NewChildPath(serverID, "player", childID)
		p.Call(target, "sessionClose", nil)
	}
	p.Exit()
}

// OnPomeloDataRoute 网关消息路由
func OnPomeloDataRoute(agent *pomelo.Agent, route *pmessage.Route, msg *pmessage.Message) {
	session := pomelo.BuildSession(agent, msg)
	if !session.IsBind() && msg.Route != loginRoute && msg.Route != issueTokenRoute && msg.Route != refreshTokenRoute {
		agent.Kick(notLoginKick, true)
		return
	}
	if agent.NodeType() == route.NodeType() {
		targetPath := cfacade.NewChildPath(agent.NodeID(), route.HandleName(), session.Sid)
		pomelo.LocalDataRoute(agent, session, route, msg, targetPath)
		return
	}
	gameNodeRoute(agent, session, route, msg)
}

func gameNodeRoute(agent *pomelo.Agent, session *cproto.Session, route *pmessage.Route, msg *pmessage.Message) {
	if !session.IsBind() {
		return
	}
	if !session.Contains(sessionkey.PlayerID) {
		if _, ok := beforeEnterRoutes[msg.Route]; !ok {
			agent.Kick(notLoginKick, true)
			return
		}
	}
	serverID := session.GetString(sessionkey.ServerID)
	if serverID == "" {
		return
	}
	childID := cstring.ToString(session.Uid)
	targetPath := cfacade.NewChildPath(serverID, route.HandleName(), childID)
	if err := pomelo.ClusterLocalDataRoute(agent, session, route, msg, serverID, targetPath); err != nil {
		clog.Warnf("cluster route err: %v", err)
	}
}

func mapAuthCode(remoteCode int32, fallback int32) int32 {
	// 业务码约定从 40000 开始；框架码回退为 fallback
	if remoteCode >= 40000 {
		return remoteCode
	}
	return fallback
}

func sessionPolicyConfig() (policy string, maxDevices int) {
	authCfg := cprofile.GetConfig("auth")
	policy = strings.TrimSpace(authCfg.GetString("session_policy", policyKickOld))
	maxDevices = authCfg.GetInt("max_devices_per_uid", 2)
	if maxDevices < 1 {
		maxDevices = 1
	}
	return policy, maxDevices
}

func (p *AgentActor) kickUIDOnOtherGates(uid int64) {
	rsp := &cproto.PomeloKick{
		Uid:    uid,
		Reason: []byte{},
		Close:  true,
	}
	members := p.App().Discovery().ListByType(p.App().NodeType(), p.App().NodeID())
	for _, member := range members {
		target := cfacade.NewPath(member.GetNodeID(), "user")
		p.Call(target, pomelo.KickFuncName, rsp)
	}
}
