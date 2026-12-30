package actor

import (
	"strings"
	"time"

	clog "github.com/cherry-game/cherry/logger"
	"github.com/example/mmo-server/internal/gtime"
	"github.com/example/mmo-server/internal/persistence"
)

// buildLoginDeviceRecord 构造登录/刷新设备记录；now 由调用方传入，便于测试。
func buildLoginDeviceRecord(uid int64, deviceID, sid, clientIP, nodeID string, now time.Time) persistence.DeviceRecord {
	ttl := persistence.DeviceRecordTTL()
	if ttl <= 0 {
		ttl = time.Hour
	}
	nowUnix := now.Unix()
	return persistence.DeviceRecord{
		UID:        uid,
		DeviceID:   strings.TrimSpace(deviceID),
		LoginAt:    nowUnix,
		LastSeenAt: nowUnix,
		ExpireAt:   now.Add(ttl).Unix(),
		ClientIP:   strings.TrimSpace(clientIP),
		GateNodeID: nodeID,
		GatewaySid: sid,
	}
}

// recordDeviceLogin 登录成功后写入/覆盖设备记录；失败只记日志，不阻断登录。
func recordDeviceLogin(uid int64, deviceID, sid, clientIP, nodeID string) {
	if uid < 1 || strings.TrimSpace(deviceID) == "" || sid == "" {
		return
	}
	rec := buildLoginDeviceRecord(uid, deviceID, sid, clientIP, nodeID, gtime.Now())
	if err := persistence.RecordDeviceLogin(rec); err != nil {
		clog.Warnf("record device login fail uid=%d device=%s err=%v", uid, deviceID, err)
	}
}

// recordDeviceRefresh 刷新令牌成功后更新 lastSeenAt/expireAt；失败只记日志。
func recordDeviceRefresh(uid int64, deviceID, sid, clientIP, nodeID string) {
	if uid < 1 || strings.TrimSpace(deviceID) == "" || sid == "" {
		return
	}
	rec := buildLoginDeviceRecord(uid, deviceID, sid, clientIP, nodeID, gtime.Now())
	if err := persistence.RefreshDeviceSeen(rec); err != nil {
		clog.Warnf("refresh device seen fail uid=%d device=%s err=%v", uid, deviceID, err)
	}
}

// removeDeviceRecord 登出或连接关闭时按本连接 sid 条件删除设备记录；失败只记日志并依赖 TTL 过期。
func removeDeviceRecord(uid int64, deviceID, sid string) {
	if uid < 1 || strings.TrimSpace(deviceID) == "" || sid == "" {
		return
	}
	if _, err := persistence.RemoveDeviceRecord(uid, strings.TrimSpace(deviceID), sid); err != nil {
		clog.Warnf("remove device record fail uid=%d device=%s err=%v", uid, deviceID, err)
	}
}

// nodeIDOf 返回网关节点编号，测试或空应用时返回空串。
func nodeIDOf(p *AgentActor) string {
	if p == nil || p.Actor == nil {
		return ""
	}
	if app := p.App(); app != nil {
		return app.NodeID()
	}
	return ""
}
