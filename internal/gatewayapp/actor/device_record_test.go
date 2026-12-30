package actor

import (
	"testing"
	"time"

	"github.com/example/mmo-server/internal/persistence"
)

// TestGatewayDeviceRecordLifecycle 覆盖登录写入、刷新保留登录时间、旧连接关闭不误删新会话记录。
func TestGatewayDeviceRecordLifecycle(t *testing.T) {
	persistence.UseMemoryDBForTest(t)
	persistence.UseRedisForTest(t)
	const uid int64 = 2001
	const device = "dev-g1"

	now := time.Unix(1700000000, 0)
	base := buildLoginDeviceRecord(uid, device, "sid-old", "10.0.0.1", "gate-1", now)
	if base.ExpireAt <= base.LoginAt || base.LoginAt != now.Unix() || base.LastSeenAt != now.Unix() {
		t.Fatalf("login record fields=%+v", base)
	}
	if base.GateNodeID != "gate-1" || base.GatewaySid != "sid-old" || base.ClientIP != "10.0.0.1" {
		t.Fatalf("login record metadata=%+v", base)
	}

	// 通过 gateway helper 实际写入（调用 gtime.Now()），随后以固定时间基准继续校验。
	recordDeviceLogin(uid, device, "sid-old", "10.0.0.1:1234", "gate-1")
	if list, err := persistence.ListDeviceRecords(uid); err != nil || len(list) != 1 {
		t.Fatalf("gateway login record not written: %+v err=%v", list, err)
	}
	if err := persistence.RecordDeviceLogin(base); err != nil {
		t.Fatalf("seed login: %v", err)
	}

	// 刷新只更新 lastSeenAt/expireAt，保留 loginAt 与 ip。
	refreshedNow := time.Unix(1700000100, 0)
	ref := buildLoginDeviceRecord(uid, device, "sid-old", "10.0.0.1", "gate-1", refreshedNow)
	if err := persistence.RefreshDeviceSeen(ref); err != nil {
		t.Fatalf("refresh: %v", err)
	}
	list, err := persistence.ListDeviceRecords(uid)
	if err != nil || len(list) != 1 {
		t.Fatalf("list after refresh: %+v err=%v", list, err)
	}
	if list[0].LoginAt != now.Unix() || list[0].LastSeenAt != refreshedNow.Unix() {
		t.Fatalf("refresh must preserve loginAt and update lastSeenAt: %+v", list[0])
	}

	// 旧连接被 kick_old 踢线，旧连接关闭时 OnSessionClose 用旧 sid 删除：同设备新会话已覆盖同 key，不误删。
	if err := persistence.RecordDeviceLogin(buildLoginDeviceRecord(uid, device, "sid-new", "10.0.0.2", "gate-1", time.Unix(1700000200, 0))); err != nil {
		t.Fatalf("relogin: %v", err)
	}
	removeDeviceRecord(uid, device, "sid-old")
	list, err = persistence.ListDeviceRecords(uid)
	if err != nil || len(list) != 1 || list[0].GatewaySid != "sid-new" {
		t.Fatalf("old sid close must not delete new record: %+v err=%v", list, err)
	}

	// 新连接自己关闭：同 sid 删除记录。
	removeDeviceRecord(uid, device, "sid-new")
	list, err = persistence.ListDeviceRecords(uid)
	if err != nil || len(list) != 0 {
		t.Fatalf("new sid close should remove record: %+v err=%v", list, err)
	}
}
