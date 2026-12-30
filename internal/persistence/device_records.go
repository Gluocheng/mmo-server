package persistence

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	cprofile "github.com/cherry-game/cherry/profile"
	"github.com/redis/go-redis/v9"
)

// DeviceRecord 是 GM 设备会话查询的唯一数据源记录（仅存展示字段，不存任何令牌）。
// 每个 (uid, deviceId) 对应一个 Hash：<prefix>:gmops:device:<uid>:<deviceId>。
type DeviceRecord struct {
	UID        int64
	DeviceID   string
	LoginAt    int64
	LastSeenAt int64
	ExpireAt   int64
	ClientIP   string
	GateNodeID string
	GatewaySid string
}

const (
	deviceRecordFieldDeviceID   = "deviceId"
	deviceRecordFieldLoginAt    = "loginAt"
	deviceRecordFieldLastSeenAt = "lastSeenAt"
	deviceRecordFieldExpireAt   = "expireAt"
	deviceRecordFieldClientIP   = "clientIp"
	deviceRecordFieldGateNodeID = "gateNodeId"
	deviceRecordFieldGatewaySid = "gatewaySid"
)

// deviceRecordKey 为同账号同设备的历次登录复用同一个 Hash。
func deviceRecordKey(uid int64, deviceID string) string {
	return fmt.Sprintf("%s:gmops:device:%d:%s", KeyPrefix(), uid, deviceID)
}

// deviceIndexKey 将查询索引与 device_limit 的限流集合隔离。
func deviceIndexKey(uid int64) string {
	return fmt.Sprintf("%s:gmops:device:uid:%d", KeyPrefix(), uid)
}

// deviceRecordTTLFrom 计算设备记录 TTL：配置值（秒）>0 时覆盖，否则跟随 refresh TTL。
func deviceRecordTTLFrom(overrideSeconds int64, fallback time.Duration) time.Duration {
	if overrideSeconds > 0 {
		return time.Duration(overrideSeconds) * time.Second
	}
	if fallback > 0 {
		return fallback
	}
	return 24 * time.Hour
}

// DeviceRecordTTL 返回设备记录与索引的 Redis TTL。
// 配置项 gm.ops.device_ttl_seconds > 0 时覆盖，默认 0 跟随 RefreshTTL()。
func DeviceRecordTTL() time.Duration {
	override := int64(0)
	if cprofile.Name() != "" {
		override = cprofile.GetConfig("gm").GetConfig("ops").GetInt64("device_ttl_seconds", 0)
	}
	return deviceRecordTTLFrom(override, RefreshTTL())
}

// deviceRecordTTLSeconds 将 TTL 转成 Redis EXPIRE 所需的正整数秒。
func deviceRecordTTLSeconds(ttl time.Duration) int {
	sec := int(ttl / time.Second)
	if sec < 1 {
		sec = 1
	}
	return sec
}

// deviceRecordLoginLua 原子写入/覆盖 (uid,deviceId) 记录并把 deviceId 加入索引，同时续期。
// KEYS[1]=记录 Hash，KEYS[2]=uid 索引 Set；ARGV: ttl, deviceId, loginAt, lastSeenAt, expireAt, clientIp, gateNodeId, gatewaySid。
const deviceRecordLoginLua = `
local key = KEYS[1]
local index = KEYS[2]
local ttl = tonumber(ARGV[1])
redis.call('HSET', key,
  'deviceId', ARGV[2],
  'loginAt', ARGV[3],
  'lastSeenAt', ARGV[4],
  'expireAt', ARGV[5],
  'clientIp', ARGV[6],
  'gateNodeId', ARGV[7],
  'gatewaySid', ARGV[8])
redis.call('EXPIRE', key, ttl)
redis.call('SADD', index, ARGV[2])
redis.call('EXPIRE', index, ttl)
return 1
`

var deviceRecordLoginScript = redis.NewScript(deviceRecordLoginLua)

// deviceRecordRefreshLua 在同一脚本内核对会话并刷新，旧连接不得修改记录或延长任一键的 TTL。
// 同一连接只更新 lastSeenAt/expireAt，保留原 loginAt/ip 等字段。
// 记录不存在时用传入字段补建（loginAt 取补建时刻）。
// KEYS[1]=记录 Hash，KEYS[2]=uid 索引 Set；ARGV 同登录脚本。
const deviceRecordRefreshLua = `
local key = KEYS[1]
local index = KEYS[2]
local ttl = tonumber(ARGV[1])
if redis.call('EXISTS', key) == 1 then
  if ARGV[8] == '' or redis.call('HGET', key, 'gatewaySid') ~= ARGV[8] then
    return 0
  end
  redis.call('HSET', key, 'lastSeenAt', ARGV[4], 'expireAt', ARGV[5])
else
  redis.call('HSET', key,
    'deviceId', ARGV[2],
    'loginAt', ARGV[3],
    'lastSeenAt', ARGV[4],
    'expireAt', ARGV[5],
    'clientIp', ARGV[6],
    'gateNodeId', ARGV[7],
    'gatewaySid', ARGV[8])
end
redis.call('EXPIRE', key, ttl)
redis.call('SADD', index, ARGV[2])
redis.call('EXPIRE', index, ttl)
return 1
`

var deviceRecordRefreshScript = redis.NewScript(deviceRecordRefreshLua)

// deviceRecordRemoveLua 仅在记录的 gatewaySid 与本连接一致时删除记录并移出索引，
// 避免旧连接关闭时误删同设备新登录写入的记录。
// KEYS[1]=记录 Hash，KEYS[2]=uid 索引 Set；ARGV[1]=gatewaySid，ARGV[2]=deviceId。
const deviceRecordRemoveLua = `
local key = KEYS[1]
local index = KEYS[2]
local sid = ARGV[1]
local device = ARGV[2]
if sid == '' then
  return 0
end
if redis.call('EXISTS', key) == 0 then
  redis.call('SREM', index, device)
  return 0
end
if redis.call('HGET', key, 'gatewaySid') ~= sid then
  return 0
end
redis.call('DEL', key)
redis.call('SREM', index, device)
return 1
`

var deviceRecordRemoveScript = redis.NewScript(deviceRecordRemoveLua)

// deviceIndexCleanupScript 清理前原子复查 Hash，避免误删查询期间重登的设备索引。
// KEYS[1] 是账号索引，KEYS[i+1] 是索引成员 ARGV[i] 对应的记录。
var deviceIndexCleanupScript = redis.NewScript(`
for i, member in ipairs(ARGV) do
  if redis.call('EXISTS', KEYS[i+1]) == 0 then
    redis.call('SREM', KEYS[1], member)
  end
end
return 1
`)

// RecordDeviceLoginContext 写入或覆盖 (uid,deviceId) 设备记录，并把 deviceId 加入 uid 索引。
// 同设备重复登录覆盖同一 Hash，不产生重复；TTL 与索引 TTL 均对齐 DeviceRecordTTL()。
func RecordDeviceLoginContext(parent context.Context, rec DeviceRecord) error {
	if rec.UID < 1 {
		return fmt.Errorf("uid invalid")
	}
	deviceID := strings.TrimSpace(rec.DeviceID)
	if deviceID == "" {
		return fmt.Errorf("device id empty")
	}
	if err := Init(); err != nil {
		return err
	}
	if rdb == nil {
		return fmt.Errorf("redis unavailable")
	}
	ctx, cancel := opContext(parent)
	defer cancel()
	keys := []string{deviceRecordKey(rec.UID, deviceID), deviceIndexKey(rec.UID)}
	_, err := deviceRecordLoginScript.Run(ctx, rdb, keys,
		deviceRecordTTLSeconds(DeviceRecordTTL()), deviceID,
		rec.LoginAt, rec.LastSeenAt, rec.ExpireAt, rec.ClientIP, rec.GateNodeID, rec.GatewaySid,
	).Int()
	return err
}

// RecordDeviceLogin 是 RecordDeviceLoginContext 的便捷入口。
func RecordDeviceLogin(rec DeviceRecord) error {
	return RecordDeviceLoginContext(context.Background(), rec)
}

// RefreshDeviceSeenContext 刷新设备记录的 lastSeenAt/expireAt 与 TTL；
// 仅当前 gatewaySid 可刷新，其他连接的迟到请求直接忽略；记录不存在时按 rec 补建。
func RefreshDeviceSeenContext(parent context.Context, rec DeviceRecord) error {
	if rec.UID < 1 {
		return fmt.Errorf("uid invalid")
	}
	deviceID := strings.TrimSpace(rec.DeviceID)
	if deviceID == "" {
		return fmt.Errorf("device id empty")
	}
	if err := Init(); err != nil {
		return err
	}
	if rdb == nil {
		return fmt.Errorf("redis unavailable")
	}
	ctx, cancel := opContext(parent)
	defer cancel()
	keys := []string{deviceRecordKey(rec.UID, deviceID), deviceIndexKey(rec.UID)}
	_, err := deviceRecordRefreshScript.Run(ctx, rdb, keys,
		deviceRecordTTLSeconds(DeviceRecordTTL()), deviceID,
		rec.LoginAt, rec.LastSeenAt, rec.ExpireAt, rec.ClientIP, rec.GateNodeID, rec.GatewaySid,
	).Int()
	return err
}

// RefreshDeviceSeen 是 RefreshDeviceSeenContext 的便捷入口。
func RefreshDeviceSeen(rec DeviceRecord) error {
	return RefreshDeviceSeenContext(context.Background(), rec)
}

// RemoveDeviceRecordContext 仅当记录仍由本连接（gatewaySid 一致）写入时删除记录与索引成员。
// 返回是否实际删除。gatewaySid 为空时拒绝删除，避免跨连接误删。
func RemoveDeviceRecordContext(parent context.Context, uid int64, deviceID, gatewaySid string) (bool, error) {
	if uid < 1 {
		return false, nil
	}
	deviceID = strings.TrimSpace(deviceID)
	gatewaySid = strings.TrimSpace(gatewaySid)
	if deviceID == "" || gatewaySid == "" {
		return false, nil
	}
	if err := Init(); err != nil {
		return false, err
	}
	if rdb == nil {
		return false, fmt.Errorf("redis unavailable")
	}
	ctx, cancel := opContext(parent)
	defer cancel()
	keys := []string{deviceRecordKey(uid, deviceID), deviceIndexKey(uid)}
	n, err := deviceRecordRemoveScript.Run(ctx, rdb, keys, gatewaySid, deviceID).Int()
	if err != nil {
		return false, err
	}
	return n == 1, nil
}

// RemoveDeviceRecord 是 RemoveDeviceRecordContext 的便捷入口。
func RemoveDeviceRecord(uid int64, deviceID, gatewaySid string) (bool, error) {
	return RemoveDeviceRecordContext(context.Background(), uid, deviceID, gatewaySid)
}

// ListDeviceRecordsContext 读取 uid 索引下的全部设备记录。
// 索引中指向已失效 Hash 的成员会被惰性清理；Redis 读取失败直接返回错误，不返回空列表。
func ListDeviceRecordsContext(parent context.Context, uid int64) ([]DeviceRecord, error) {
	if uid < 1 {
		return nil, fmt.Errorf("uid invalid")
	}
	if err := Init(); err != nil {
		return nil, err
	}
	if rdb == nil {
		return nil, fmt.Errorf("redis unavailable")
	}
	ctx, cancel := opContext(parent)
	defer cancel()
	indexKey := deviceIndexKey(uid)
	members, err := rdb.SMembers(ctx, indexKey).Result()
	if err != nil && err != redis.Nil {
		return nil, err
	}
	out := make([]DeviceRecord, 0, len(members))
	staleKeys := []string{indexKey}
	var stale []any
	for _, member := range members {
		deviceID := strings.TrimSpace(member)
		key := deviceRecordKey(uid, deviceID)
		fields, err := rdb.HGetAll(ctx, key).Result()
		if err != nil && err != redis.Nil {
			return nil, err
		}
		if len(fields) == 0 {
			staleKeys = append(staleKeys, key)
			stale = append(stale, member)
			continue
		}
		if deviceID == "" {
			continue
		}
		rec := DeviceRecord{
			UID:        uid,
			DeviceID:   fields[deviceRecordFieldDeviceID],
			LoginAt:    parseDeviceRecordInt64(fields[deviceRecordFieldLoginAt]),
			LastSeenAt: parseDeviceRecordInt64(fields[deviceRecordFieldLastSeenAt]),
			ExpireAt:   parseDeviceRecordInt64(fields[deviceRecordFieldExpireAt]),
			ClientIP:   fields[deviceRecordFieldClientIP],
			GateNodeID: fields[deviceRecordFieldGateNodeID],
			GatewaySid: fields[deviceRecordFieldGatewaySid],
		}
		if rec.DeviceID == "" {
			rec.DeviceID = deviceID
		}
		out = append(out, rec)
	}
	if len(stale) > 0 {
		if err := deviceIndexCleanupScript.Run(ctx, rdb, staleKeys, stale...).Err(); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// ListDeviceRecords 是 ListDeviceRecordsContext 的便捷入口。
func ListDeviceRecords(uid int64) ([]DeviceRecord, error) {
	return ListDeviceRecordsContext(context.Background(), uid)
}

// parseDeviceRecordInt64 将缺失或格式损坏的时间戳视为无效值 0。
func parseDeviceRecordInt64(raw string) int64 {
	n, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
	if err != nil {
		return 0
	}
	return n
}
