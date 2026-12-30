package main

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// opsRecord 只允许公开的设备字段。gatewaySid 留在缓存，绝不能经 HTTP 返回。
type opsRecord struct {
	DeviceID, GateNodeID, IPMasked, ClientIP string
	LoginAt, LastSeenAt, ExpireAt            int64
	Active                                   bool
}

type opsPage struct {
	Code           int
	Message, UID   string
	Total          *int
	Page, PageSize int
	List           []opsRecord
}

// devicePath 将账号编号按原始十进制传递，不经过浮点数。
func devicePath(uid int64) string { return fmt.Sprintf("account/devices?uid=%d", uid) }

// records 在 GM 查询前独立核实完整 Hash 集合与索引，防止查询时清理掩盖网关遗漏。
// 对异步退出按目标状态同步；不以旧的限流集合存在或 WebSocket 登录成功代替记录检查。
func (g *opsGM) records(t *testing.T, uid int64, want ...*opsDevice) ([]opsRecord, map[string]string) {
	t.Helper()
	prefix := fmt.Sprintf("%s:gmops:device:%d:", g.prefix, uid)
	index := fmt.Sprintf("%s:gmops:device:uid:%d", g.prefix, uid)
	var ids []string
	for _, d := range want {
		ids = append(ids, d.id)
	}
	slices.Sort(ids)
	awaitOps(t, "设备记录与索引完全一致", func() bool {
		var hashes []string
		for _, key := range g.redis.Keys() {
			if id, ok := strings.CutPrefix(key, prefix); ok {
				hashes = append(hashes, id)
			}
		}
		slices.Sort(hashes)
		if !slices.Equal(hashes, ids) {
			return false
		}
		if len(ids) == 0 {
			return !g.redis.Exists(index)
		}
		members, e := g.redis.Members(index)
		return e == nil && slices.Equal(members, ids)
	})
	sid := map[string]string{}
	rows := []opsRecord{}
	var latestTTL time.Duration
	for _, d := range want {
		key := prefix + d.id
		fields, err := g.redis.HKeys(key)
		must(t, err)
		slices.Sort(fields)
		if !slices.Equal(fields, []string{"clientIp", "deviceId", "expireAt", "gateNodeId", "gatewaySid", "lastSeenAt", "loginAt"}) {
			t.Fatal("设备 Hash 字段缺失或存在额外字段")
		}
		number := func(name string) int64 {
			t.Helper()
			val, err := strconv.ParseInt(g.redis.HGet(key, name), 10, 64)
			if err != nil || val <= 0 {
				t.Fatalf("设备字段 %s 非有效时间", name)
			}
			return val
		}
		row := opsRecord{DeviceID: g.redis.HGet(key, "deviceId"), GateNodeID: g.redis.HGet(key, "gateNodeId"),
			LoginAt: number("loginAt"), LastSeenAt: number("lastSeenAt"), ExpireAt: number("expireAt"),
			ClientIP: g.redis.HGet(key, "clientIp"), IPMasked: "127.0.*.*", Active: true}
		sid[d.id] = g.redis.HGet(key, "gatewaySid")
		if row.DeviceID != d.id || row.GateNodeID != d.gate || row.ClientIP != "127.0.0.1" || sid[d.id] == "" {
			t.Fatal("缓存中的设备、网关、真实回环地址或会话编号错误")
		}
		ttl := g.redis.TTL(g.prefix + ":refresh:" + d.refresh)
		if ttl <= 0 || g.redis.TTL(key) != ttl || row.LoginAt > row.LastSeenAt || row.LastSeenAt > time.Now().Unix() ||
			row.ExpireAt <= time.Now().Unix() || row.ExpireAt < d.expiry || row.ExpireAt > d.expiry+8 {
			t.Fatal("设备时间或 TTL 与签发记录不符")
		}
		latestTTL = max(latestTTL, ttl)
		rows = append(rows, row)
	}
	if len(want) > 0 && g.redis.TTL(index) != latestTTL {
		t.Fatal("索引未跟随最近的刷新续期")
	}
	slices.SortFunc(rows, func(a, b opsRecord) int {
		if a.LastSeenAt != b.LastSeenAt {
			return cmp.Compare(b.LastSeenAt, a.LastSeenAt)
		}
		return strings.Compare(a.DeviceID, b.DeviceID)
	})
	return rows, sid
}

// page 按独立观察的预期集合切页。未授权时连空 clientIp 字段和其他位置的原始 IP 也不能出现。
func (g *opsGM) page(t *testing.T, u opsUser, uid int64, rows []opsRecord, ip bool, page, size int) {
	t.Helper()
	path := devicePath(uid)
	if page == 0 {
		page, size = 1, 20
	} else {
		path += fmt.Sprintf("&page=%d&pageSize=%d", page, size)
	}
	r := g.call(t, u, path, nil)
	r.expect(t, 200, 0)
	var got opsPage
	dec := json.NewDecoder(bytes.NewReader(r.raw))
	dec.DisallowUnknownFields()
	if dec.Decode(&got) != nil || got.UID != strconv.FormatInt(uid, 10) || got.Total == nil || *got.Total != len(rows) || got.List == nil || got.Page != page || got.PageSize != size {
		t.Fatalf("设备回执字段、账号或分页信息错误，预期总数 %d，第 %d 页", len(rows), page)
	}
	if !ip && (bytes.Contains(r.raw, []byte("127.0.0.1")) || bytes.Contains(bytes.ToLower(r.raw), []byte("clientip"))) {
		t.Fatal("未授权返回完整客户端 IP 或字段")
	}
	start := len(rows)
	if page-1 <= len(rows)/size {
		start = (page - 1) * size
	}
	want := slices.Clone(rows[start : start+min(size, len(rows)-start)])
	if !ip {
		for i := range want {
			want[i].ClientIP = ""
		}
	}
	if !slices.Equal(want, got.List) {
		t.Fatalf("第 %d 页记录与实际会话不一致或未正确掩码", page)
	}
}

// deviceLifecycle 按每个生命周期边界同时核实旧 SID、新 SID、时间更新及两种身份的实际读结果。
func (g *opsGM) deviceLifecycle(t *testing.T, policy string) {
	var login opsRecord
	var previous map[string]string
	g.wsLifecycle(t, policy, func(stage string, uid int64, want []*opsDevice) {
		rows, sid := g.records(t, uid, want...)
		switch stage {
		case "login":
			login = rows[0]
		case "refresh":
			row := rows[0]
			if row.LoginAt != login.LoginAt || row.LastSeenAt <= login.LastSeenAt || row.ExpireAt <= login.ExpireAt || sid[row.DeviceID] != previous[row.DeviceID] {
				t.Fatal("刷新没有按原始登录时间和会话续期")
			}
		case "sameDevice":
			if sid[rows[0].DeviceID] == previous[rows[0].DeviceID] {
				t.Fatal("同设备重登未覆盖旧 SID")
			}
		}
		previous = sid
		g.page(t, g.operator, uid, rows, false, 0, 0)
		g.page(t, g.manager, uid, rows, true, 0, 0)
	})
}

// pagination 两台真实设备跨秒登录，先登录者刷新后应排到首位，越界页不得回绕。
func (g *opsGM) pagination(t *testing.T) {
	gate, nick := opsGates["device_limit"], "p"+token(5)
	a := g.bind(t, gate, nick, "a"+token(5), 0, false)
	old, _ := g.records(t, a.uid, a)
	awaitOps(t, "第二个设备的登录时刻", func() bool { return time.Now().Unix() > old[0].LastSeenAt })
	b := g.bind(t, gate, nick, "b"+token(5), a.uid, false)
	rows, _ := g.records(t, a.uid, a, b)
	if rows[0].DeviceID != b.id {
		t.Fatal("未构造不同的最近登录时间")
	}
	for _, page := range []int{1, 2, 3} {
		g.page(t, g.operator, a.uid, rows, false, page, 1)
	}
	g.rotate(t, a)
	rows, _ = g.records(t, a.uid, a, b)
	if rows[0].DeviceID != a.id || rows[0].LastSeenAt <= rows[1].LastSeenAt {
		t.Fatal("刷新后未获得新的最近访问时间")
	}
	g.page(t, g.manager, a.uid, rows, true, 1, 1)
	g.page(t, g.manager, a.uid, rows, true, 1, 100)
	g.page(t, g.manager, a.uid, rows, true, int(^uint(0)>>1), 100)
	for _, q := range []string{"", "?uid=0", "?uid=9223372036854775808", "?uid=1&uid=2", "?uid=1&page=0", "?uid=1&pageSize=101", "?uid=1&pageSize=1&pageSize=2"} {
		g.call(t, g.manager, "account/devices"+q, nil).expect(t, 400, 40030)
	}
}

// customAccess 对同一自定义角色的同一 Cookie 加授和撤销 IP 权限，再只保留 IP 权限，验证两项不可互相替代。
func (g *opsGM) customAccess(t *testing.T) {
	d := g.bind(t, opsGates["kick_old"], "p"+token(5), "d"+token(5), 0, false)
	rows, _ := g.records(t, d.uid, d)
	role := "ops" + token(5)
	execSQL(t, g.p.DB, "INSERT INTO gm_roles(code,name,updated_by) VALUES(?,?,?)", role, "设备核验", g.manager.name)
	grant := func(p string) {
		execSQL(t, g.p.DB, "INSERT INTO gm_role_permissions(role_code,perm,created_at) VALUES(?,?,NOW(3))", role, p)
	}
	revoke := func(p string) {
		execSQL(t, g.p.DB, "DELETE FROM gm_role_permissions WHERE role_code=? AND perm=?", role, p)
	}
	grant("gm.me")
	grant(readDevices)
	u := g.seed(t, role)
	g.me(t, u, true, false)
	g.page(t, u, d.uid, rows, false, 0, 0)
	grant(readIP)
	g.me(t, u, true, true)
	g.page(t, u, d.uid, rows, true, 0, 0)
	revoke(readIP)
	g.me(t, u, true, false)
	g.page(t, u, d.uid, rows, false, 0, 0)
	revoke(readDevices)
	grant(readIP)
	g.me(t, u, false, true)
	g.noForward(t, func() {
		r := g.call(t, u, devicePath(d.uid), nil)
		r.expect(t, 403, 40032)
		if r.fields["list"] != nil || r.fields["total"] != nil || bytes.Contains(r.raw, []byte("127.0.0.1")) {
			t.Fatal("只有 IP 权限仍可读取设备")
		}
	})
}

// deviceOutage 先证实设备存在，再分别只让索引或 Hash 读取报错。身份服务仍须健康，恢复后仍能查到原记录。
func (g *opsGM) deviceOutage(t *testing.T) {
	d := g.bind(t, opsGates["kick_old"], "p"+token(5), "d"+token(5), 0, false)
	rows, _ := g.records(t, d.uid, d)
	g.page(t, g.manager, d.uid, rows, true, 0, 0)
	for _, key := range []string{fmt.Sprintf("gmops:device:uid:%d", d.uid), fmt.Sprintf("gmops:device:%d:%s", d.uid, d.id)} {
		g.failRedis(t, key, func() {
			g.me(t, g.manager, true, true)
			r := g.call(t, g.manager, devicePath(d.uid), nil)
			r.expect(t, 503, 40090)
			if r.fields["list"] != nil || r.fields["total"] != nil {
				t.Fatal("设备读取故障伪装成正常列表")
			}
		})
		g.page(t, g.manager, d.uid, rows, true, 0, 0)
	}
}
