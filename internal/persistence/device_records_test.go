package persistence

import (
	"context"
	"testing"
	"time"

	"github.com/example/mmo-server/internal/gtime"
	"github.com/redis/go-redis/v9"
)

// 测试辅助：由 miniredis 读取键 TTL（秒）与 Redis 存在性检查。
func mrTTL(t *testing.T, mr interface{ TTL(string) time.Duration }, key string) time.Duration {
	t.Helper()
	return mr.TTL(key)
}

func ctxBg() context.Context { return context.Background() }

// TestDeviceRecordLoginOverwriteAndTTL 覆盖同设备重复登录覆盖同 key、索引不重复、TTL 对齐刷新 TTL。
func TestDeviceRecordLoginOverwriteAndTTL(t *testing.T) {
	UseMemoryDBForTest(t)
	mr := UseRedisForTest(t)
	now := gtime.UnixNow()
	rec := DeviceRecord{
		UID: 1001, DeviceID: "dev-a", LoginAt: now, LastSeenAt: now, ExpireAt: now + 3600,
		ClientIP: "1.2.3.4", GateNodeID: "gate-1", GatewaySid: "sid-1",
	}
	if err := RecordDeviceLogin(rec); err != nil {
		t.Fatalf("login record: %v", err)
	}
	if ttl := mrTTL(t, mr, deviceRecordKey(1001, "dev-a")); ttl <= 0 || ttl > DeviceRecordTTL() {
		t.Fatalf("record ttl=%v want (0,%v]", ttl, DeviceRecordTTL())
	}
	if ttl := mrTTL(t, mr, deviceIndexKey(1001)); ttl <= 0 {
		t.Fatalf("index ttl missing: %v", ttl)
	}
	// 同设备重登覆盖同 key，仍只有一条记录和一个索引成员。
	rec2 := DeviceRecord{
		UID: 1001, DeviceID: "dev-a", LoginAt: now + 10, LastSeenAt: now + 10, ExpireAt: now + 3610,
		ClientIP: "5.6.7.8", GateNodeID: "gate-2", GatewaySid: "sid-2",
	}
	if err := RecordDeviceLogin(rec2); err != nil {
		t.Fatalf("relogin: %v", err)
	}
	list, err := ListDeviceRecords(1001)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(list) != 1 {
		t.Fatalf("records=%d want 1: %+v", len(list), list)
	}
	got := list[0]
	if got.GatewaySid != "sid-2" || got.ClientIP != "5.6.7.8" || got.LoginAt != now+10 || got.ExpireAt != now+3610 {
		t.Fatalf("overwritten record=%+v", got)
	}
	if n, _ := rdb.SCard(ctxBg(), deviceIndexKey(1001)).Result(); n != 1 {
		t.Fatalf("index members=%d want 1", n)
	}
}

// TestDeviceRecordRefreshPreservesLoginFields 刷新仅更新 lastSeenAt/expireAt，保留原 loginAt/ip/sid。
func TestDeviceRecordRefreshPreservesLoginFields(t *testing.T) {
	UseMemoryDBForTest(t)
	mr := UseRedisForTest(t)
	now := gtime.UnixNow()
	base := DeviceRecord{
		UID: 1002, DeviceID: "dev-a", LoginAt: now, LastSeenAt: now, ExpireAt: now + 3600,
		ClientIP: "1.2.3.4", GateNodeID: "gate-1", GatewaySid: "sid-1",
	}
	if err := RecordDeviceLogin(base); err != nil {
		t.Fatalf("login: %v", err)
	}
	mr.FastForward(100 * time.Second)
	refresh := DeviceRecord{
		UID: 1002, DeviceID: "dev-a", LoginAt: now + 100, LastSeenAt: now + 100, ExpireAt: now + 3700,
		ClientIP: "9.9.9.9", GateNodeID: "gate-x", GatewaySid: base.GatewaySid,
	}
	if err := RefreshDeviceSeen(refresh); err != nil {
		t.Fatalf("refresh: %v", err)
	}
	list, err := ListDeviceRecords(1002)
	if err != nil || len(list) != 1 {
		t.Fatalf("list: %+v err=%v", list, err)
	}
	got := list[0]
	if got.LoginAt != now || got.ClientIP != "1.2.3.4" || got.GatewaySid != "sid-1" || got.GateNodeID != "gate-1" {
		t.Fatalf("refresh must preserve login fields: %+v", got)
	}
	if got.LastSeenAt != now+100 || got.ExpireAt != now+3700 {
		t.Fatalf("refresh fields not updated: %+v", got)
	}
	for _, key := range []string{deviceRecordKey(base.UID, base.DeviceID), deviceIndexKey(base.UID)} {
		if ttl := mr.TTL(key); ttl != DeviceRecordTTL() {
			t.Errorf("refresh ttl(%s)=%v want %v", key, ttl, DeviceRecordTTL())
		}
	}
}

// TestDeviceRecordRefreshIgnoresOldSid 同设备重登后，迟到的旧连接刷新不能修改新记录或续期任一键。
func TestDeviceRecordRefreshIgnoresOldSid(t *testing.T) {
	UseMemoryDBForTest(t)
	mr := UseRedisForTest(t)
	now := gtime.UnixNow()
	old := DeviceRecord{UID: 1006, DeviceID: "dev-a", LoginAt: now, LastSeenAt: now, ExpireAt: now + 3600, GatewaySid: "sid-old"}
	current := DeviceRecord{UID: old.UID, DeviceID: old.DeviceID, LoginAt: now + 5, LastSeenAt: now + 5, ExpireAt: now + 3605, GatewaySid: "sid-new"}
	for _, rec := range []DeviceRecord{old, current} {
		if err := RecordDeviceLogin(rec); err != nil {
			t.Fatal(err)
		}
	}
	mr.FastForward(time.Minute)
	old.LastSeenAt, old.ExpireAt = now+65, now+3665
	if err := RefreshDeviceSeen(old); err != nil {
		t.Fatal(err)
	}
	list, err := ListDeviceRecords(current.UID)
	if err != nil || len(list) != 1 || list[0] != current {
		t.Errorf("late refresh changed new session: %+v err=%v", list, err)
	}
	for _, key := range []string{deviceRecordKey(current.UID, current.DeviceID), deviceIndexKey(current.UID)} {
		if ttl := mr.TTL(key); ttl != DeviceRecordTTL()-time.Minute {
			t.Errorf("late refresh changed ttl(%s) to %v", key, ttl)
		}
	}
}

// TestDeviceRecordRefreshRecreatesMissing 记录不存在时刷新按传入字段补建并加入索引。
func TestDeviceRecordRefreshRecreatesMissing(t *testing.T) {
	UseMemoryDBForTest(t)
	UseRedisForTest(t)
	now := gtime.UnixNow()
	rec := DeviceRecord{
		UID: 1003, DeviceID: "dev-new", LoginAt: now, LastSeenAt: now, ExpireAt: now + 3600,
		ClientIP: "1.2.3.4", GateNodeID: "gate-1", GatewaySid: "sid-1",
	}
	if err := RefreshDeviceSeen(rec); err != nil {
		t.Fatalf("refresh recreate: %v", err)
	}
	list, err := ListDeviceRecords(1003)
	if err != nil || len(list) != 1 || list[0].DeviceID != "dev-new" || list[0].GatewaySid != "sid-1" {
		t.Fatalf("recreated list=%+v err=%v", list, err)
	}
}

// TestDeviceRecordRemoveRespectsGatewaySid 旧连接关闭（sid 不一致）不得误删新会话同设备记录。
func TestDeviceRecordRemoveRespectsGatewaySid(t *testing.T) {
	UseMemoryDBForTest(t)
	UseRedisForTest(t)
	now := gtime.UnixNow()
	// 旧连接先登录，同设备新连接覆盖同 key。
	if err := RecordDeviceLogin(DeviceRecord{UID: 1004, DeviceID: "dev-a", LoginAt: now, LastSeenAt: now, ExpireAt: now + 3600, ClientIP: "1.2.3.4", GateNodeID: "gate-1", GatewaySid: "sid-old"}); err != nil {
		t.Fatal(err)
	}
	if err := RecordDeviceLogin(DeviceRecord{UID: 1004, DeviceID: "dev-a", LoginAt: now + 5, LastSeenAt: now + 5, ExpireAt: now + 3605, ClientIP: "1.2.3.4", GateNodeID: "gate-1", GatewaySid: "sid-new"}); err != nil {
		t.Fatal(err)
	}
	// 旧连接 OnSessionClose 尝试删除：sid 不匹配，不删。
	removed, err := RemoveDeviceRecord(1004, "dev-a", "sid-old")
	if err != nil || removed {
		t.Fatalf("old sid remove removed=%v err=%v", removed, err)
	}
	list, err := ListDeviceRecords(1004)
	if err != nil || len(list) != 1 || list[0].GatewaySid != "sid-new" {
		t.Fatalf("new record should survive: %+v err=%v", list, err)
	}
	// 新连接自己登出/关闭：sid 一致，删除并在索引为空时清理索引。
	removed, err = RemoveDeviceRecord(1004, "dev-a", "sid-new")
	if err != nil || !removed {
		t.Fatalf("new sid remove removed=%v err=%v", removed, err)
	}
	list, err = ListDeviceRecords(1004)
	if err != nil || len(list) != 0 {
		t.Fatalf("after remove list=%+v err=%v", list, err)
	}
	if n, _ := rdb.Exists(ctxBg(), deviceIndexKey(1004)).Result(); n != 0 {
		t.Fatalf("empty index should be deleted, exists=%d", n)
	}
}

// TestDeviceRecordTTLFollowsRefreshUnlessOverridden 默认 TTL 跟随 refresh，配置覆盖时取配置值。
func TestDeviceRecordTTLFollowsRefreshUnlessOverridden(t *testing.T) {
	if got := deviceRecordTTLFrom(0, 2*time.Hour); got != 2*time.Hour {
		t.Fatalf("fallback ttl=%v", got)
	}
	if got := deviceRecordTTLFrom(120, 2*time.Hour); got != 120*time.Second {
		t.Fatalf("override ttl=%v", got)
	}
	UseMemoryDBForTest(t)
	UseRedisForTest(t)
	if got := DeviceRecordTTL(); got != RefreshTTL() {
		t.Fatalf("default device ttl=%v refresh=%v", got, RefreshTTL())
	}
}

// TestDeviceRecordIndexStaleMemberCleanup 索引中指向已失效 Hash 的成员在读取时被惰性清理。
func TestDeviceRecordIndexStaleMemberCleanup(t *testing.T) {
	UseMemoryDBForTest(t)
	UseRedisForTest(t)
	now := gtime.UnixNow()
	if err := RecordDeviceLogin(DeviceRecord{UID: 1005, DeviceID: "dev-a", LoginAt: now, LastSeenAt: now, ExpireAt: now + 3600, GatewaySid: "sid-a"}); err != nil {
		t.Fatal(err)
	}
	// 模拟仅剩索引成员（记录过期被 TTL 删除）。
	if err := rdb.Del(ctxBg(), deviceRecordKey(1005, "dev-a")).Err(); err != nil {
		t.Fatal(err)
	}
	list, err := ListDeviceRecords(1005)
	if err != nil || len(list) != 0 {
		t.Fatalf("stale list=%+v err=%v", list, err)
	}
	if n, _ := rdb.SIsMember(ctxBg(), deviceIndexKey(1005), "dev-a").Result(); n {
		t.Fatal("stale index member should be removed")
	}
}

// deviceReadHook 仅拦截此次测试的 HGETALL 回包，在清理索引前同步插入一次重登，避免依赖调度时机。
type deviceReadHook func() error

// DialHook 沿用客户端默认拨号。
func (h deviceReadHook) DialHook(next redis.DialHook) redis.DialHook { return next }

// ProcessPipelineHook 不拦截流水线命令。
func (h deviceReadHook) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return next
}

// ProcessHook 在空结果已返回、调用方尚未处理时触发回调。
func (h deviceReadHook) ProcessHook(next redis.ProcessHook) redis.ProcessHook {
	return func(ctx context.Context, cmd redis.Cmder) error {
		if err := next(ctx, cmd); err != nil {
			return err
		}
		if result, ok := cmd.(*redis.MapStringStringCmd); ok && cmd.Name() == "hgetall" && len(result.Val()) == 0 {
			return h()
		}
		return nil
	}
}

// TestDeviceRecordIndexCleanupKeepsRelogin 读取时设备已过期，但清理前已重新登录，后续查询仍应可见。
func TestDeviceRecordIndexCleanupKeepsRelogin(t *testing.T) {
	UseMemoryDBForTest(t)
	UseRedisForTest(t)
	now := gtime.UnixNow()
	current := DeviceRecord{UID: 1007, DeviceID: "dev-a", GatewaySid: "sid-new", LoginAt: now, LastSeenAt: now, ExpireAt: now + 3600}
	// 模拟 Hash 已过期但索引尚存。
	if err := rdb.SAdd(ctxBg(), deviceIndexKey(current.UID), current.DeviceID).Err(); err != nil {
		t.Fatal(err)
	}
	relogged := false
	rdb.AddHook(deviceReadHook(func() error {
		relogged = true
		return RecordDeviceLogin(current)
	}))
	if _, err := ListDeviceRecords(current.UID); err != nil || !relogged {
		t.Fatalf("expired record not observed: relogged=%v err=%v", relogged, err)
	}
	list, err := ListDeviceRecords(current.UID)
	if err != nil || len(list) != 1 || list[0] != current {
		t.Fatalf("cleanup lost new session: %+v err=%v", list, err)
	}
}
