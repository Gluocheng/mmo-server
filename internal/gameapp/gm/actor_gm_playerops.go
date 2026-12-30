package gm

import (
	"context"
	"fmt"

	cprofile "github.com/cherry-game/cherry/profile"
	"github.com/example/mmo-server/internal/gameapp/world"
	"github.com/example/mmo-server/internal/persistence"
	"github.com/example/mmo-server/internal/protocol"
)

// playerOpsSubject 独立按本节点的 Cherry 订阅信息拼出目标，绝不从请求中反推本机身份。
func playerOpsSubject(p gmKicker) string {
	prefix := cprofile.GetConfig("cluster").GetConfig("nats").GetString("prefix", "node")
	return fmt.Sprintf("cherry-%s.remote.%s.%s", prefix, p.App().NodeType(), p.App().NodeID())
}

// renameCluster 改名后由已提交的回调按当前在线状态通知各网关。
func (p *actorGMPlayer) renameCluster(req *protocol.GmPlayerRenameRequest) (*protocol.GmPlayerRenameResponse, int32) {
	return renamePlayer(playerOpsSubject(p), req, func(uid int64) { kickUIDOnGates(p, uid) })
}

// renamePlayer 角色在线时才踢线，重放和失败请求都不会执行提交后回调。
func renamePlayer(route string, req *protocol.GmPlayerRenameRequest, kick func(int64)) (*protocol.GmPlayerRenameResponse, int32) {
	return persistence.GMPlayerRename(context.Background(), route, req, func(uid int64) {
		if _, online := world.AgentPath(uid); online {
			kick(uid)
		}
	})
}

// restoreCluster 恢复已删除角色，无需刷新在线状态。
func (p *actorGMPlayer) restoreCluster(req *protocol.GmPlayerRestoreRequest) (*protocol.GmPlayerRestoreResponse, int32) {
	return persistence.GMPlayerRestore(context.Background(), playerOpsSubject(p), req)
}

// passwordResetCluster 密码重置后不依赖进场状态，通知全部网关断开该账号。
func (p *actorGMAccount) passwordResetCluster(req *protocol.GmAccountPasswordResetRequest) (*protocol.GmAccountPasswordResetResponse, int32) {
	// Cherry 异常诊断可能输出入参，处理完成即清除明文。
	if req != nil {
		defer func() { req.NewPassword = "" }()
	}
	return persistence.GMAccountPasswordReset(context.Background(), playerOpsSubject(p), req, p.kickSessions)
}

// passwordRevokeCluster 使用同一个操作号补偿吊销和踢线，不需要再次提供密码。
func (p *actorGMAccount) passwordRevokeCluster(req *protocol.GmAccountPasswordRevokeRequest) (*protocol.GmAccountPasswordRevokeResponse, int32) {
	return persistence.GMAccountPasswordRevoke(context.Background(), playerOpsSubject(p), req, p.kickSessions)
}

// kickSessions 网关明确答复没有连接也算清理成功，缺少任一网关回执则保留待补偿状态。
func (p *actorGMAccount) kickSessions(uid int64) error {
	_, err := kickUIDOnGates(p, uid)
	return err
}
