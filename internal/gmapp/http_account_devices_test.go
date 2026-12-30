package gmapp

import (
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/example/mmo-server/internal/code"
	"github.com/example/mmo-server/internal/gmauth"
	"github.com/example/mmo-server/internal/gtime"
	"github.com/example/mmo-server/internal/persistence"
	"github.com/example/mmo-server/internal/persistence/model"
)

// deviceTestApp 构造带独立 SQLite + miniredis 的 GM 应用，并写入 admin/operator 具名会话。
func deviceTestApp(t *testing.T) (*miniredis.Miniredis, *http.ServeMux) {
	t.Helper()
	db := persistence.UseMemoryDBForTest(t)
	mr := persistence.UseRedisForTest(t)
	for _, u := range []model.GMUser{
		{ID: 101, Username: "devadm", Role: persistence.GMRoleAdmin},
		{ID: 102, Username: "devop", Role: persistence.GMRoleOperator},
	} {
		if err := db.Create(&u).Error; err != nil {
			t.Fatal(err)
		}
		if err := persistence.PutGMSession(u.Username, persistence.GMSession{UserID: u.ID, Username: u.Username, Role: u.Role}, time.Minute); err != nil {
			t.Fatal(err)
		}
	}
	a := New("", "", "", "", "machine")
	a.remoteSubject = "isolated"
	mux := http.NewServeMux()
	a.registerRoutes(mux)
	return mr, mux
}

// deviceGet 通过真实 GM 路由以指定会话、共享令牌或匿名身份发起查询。
func deviceGet(mux http.Handler, path, who string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, path, nil)
	if who == "token" {
		req.Header.Set("X-GM-Token", "machine")
	} else if who != "" {
		req.AddCookie(&http.Cookie{Name: gmSessionCookie, Value: who})
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	return rec
}

// TestAccountDevicesListMaskingAndPermissions 覆盖 operator 默认无完整 IP、admin 可见完整 IP、排序与 active。
func TestAccountDevicesListMaskingAndPermissions(t *testing.T) {
	_, mux := deviceTestApp(t)
	now := gtime.UnixNow()
	records := []persistence.DeviceRecord{
		{UID: 5001, DeviceID: "dev-old", LoginAt: now - 300, LastSeenAt: now - 200, ExpireAt: now - 1,
			ClientIP: "2001:db8:85a3::8a2e:370:7334", GateNodeID: "gate-1", GatewaySid: "sid-1"},
		{UID: 5001, DeviceID: "dev-new", LoginAt: now - 100, LastSeenAt: now - 10, ExpireAt: now + 600,
			ClientIP: "10.20.30.40", GateNodeID: "gate-2", GatewaySid: "sid-2"},
		{UID: 5001, DeviceID: "dev-mid", LoginAt: now - 200, LastSeenAt: now - 100, ExpireAt: now + 60,
			ClientIP: "192.168.1.9", GateNodeID: "gate-1", GatewaySid: "sid-3"},
	}
	for _, rec := range records {
		if err := persistence.RecordDeviceLogin(rec); err != nil {
			t.Fatal(err)
		}
	}

	// operator 默认有 account.devices.read、无 account.devices.ip：返回掩码 IP，不返回 clientIp。
	rec := deviceGet(mux, "/gm/account/devices?uid=5001", "devop")
	if rec.Code != http.StatusOK {
		t.Fatalf("operator status=%d body=%s", rec.Code, rec.Body.String())
	}
	var rsp map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &rsp); err != nil {
		t.Fatal(err)
	}
	if rsp["code"] != float64(0) || rsp["uid"] != "5001" || rsp["total"] != float64(3) ||
		rsp["page"] != float64(1) || rsp["pageSize"] != float64(20) {
		t.Fatalf("operator meta rsp=%v", rsp)
	}
	list, _ := rsp["list"].([]any)
	if len(list) != 3 {
		t.Fatalf("list len=%d body=%s", len(list), rec.Body.String())
	}
	first := list[0].(map[string]any)
	second := list[1].(map[string]any)
	third := list[2].(map[string]any)
	// 按 lastSeenAt 倒序：dev-new, dev-mid, dev-old。
	if first["deviceId"] != "dev-new" || second["deviceId"] != "dev-mid" || third["deviceId"] != "dev-old" {
		t.Fatalf("order wrong: %v %v %v", first["deviceId"], second["deviceId"], third["deviceId"])
	}
	if first["ipMasked"] != "10.20.*.*" || first["gateNodeId"] != "gate-2" || first["active"] != true {
		t.Fatalf("first item=%v", first)
	}
	if _, ok := first["clientIp"]; ok {
		t.Fatalf("operator must not see clientIp: %v", first)
	}
	if third["ipMasked"] != "2001:db8:*" || third["active"] != false {
		t.Fatalf("third item=%v", third)
	}
	if _, leaked := rsp["token"]; leaked {
		t.Fatal("response must not include token")
	}
	for _, banned := range []string{"sid-1", "sid-2", "gatewaySid", "clientIp"} {
		if strings.Contains(rec.Body.String(), banned) {
			t.Fatalf("operator response leaked %q: %s", banned, rec.Body.String())
		}
	}

	// admin 有 account.devices.ip：返回完整 clientIp。
	admRec := deviceGet(mux, "/gm/account/devices?uid=5001", "devadm")
	if admRec.Code != http.StatusOK {
		t.Fatalf("admin status=%d body=%s", admRec.Code, admRec.Body.String())
	}
	var admRsp struct {
		List []struct {
			DeviceID string `json:"deviceId"`
			ClientIP string `json:"clientIp"`
			IPMasked string `json:"ipMasked"`
		} `json:"list"`
	}
	if err := json.Unmarshal(admRec.Body.Bytes(), &admRsp); err != nil {
		t.Fatal(err)
	}
	if len(admRsp.List) != 3 || admRsp.List[0].ClientIP != "10.20.30.40" || admRsp.List[0].IPMasked != "10.20.*.*" {
		t.Fatalf("admin list=%+v", admRsp.List)
	}
	if admRsp.List[2].ClientIP != "2001:db8:85a3::8a2e:370:7334" || admRsp.List[2].IPMasked != "2001:db8:*" {
		t.Fatalf("admin ipv6 item=%+v", admRsp.List[2])
	}
}

// TestAccountDevicesPermissionBoundaries 共享令牌无 account.devices.read 被拒绝；无权限身份返回 403；ip 权限按身份集合判定。
func TestAccountDevicesPermissionBoundaries(t *testing.T) {
	_, mux := deviceTestApp(t)
	if rec := deviceGet(mux, "/gm/account/devices?uid=1", "token"); rec.Code != http.StatusForbidden {
		t.Fatalf("token status=%d body=%s", rec.Code, rec.Body.String())
	}
	if rec := deviceGet(mux, "/gm/account/devices?uid=1", ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous status=%d body=%s", rec.Code, rec.Body.String())
	}

	now := gtime.UnixNow()
	if err := persistence.RecordDeviceLogin(persistence.DeviceRecord{
		UID: 5002, DeviceID: "dev-a", LoginAt: now, LastSeenAt: now, ExpireAt: now + 60,
		ClientIP: "10.20.30.40", GateNodeID: "gate-1", GatewaySid: "sid-a",
	}); err != nil {
		t.Fatal(err)
	}
	// 通过直接构造身份校验 handler 仅按 id.has(PermAccountDevicesIP) 决定是否带 clientIp。
	a := New("", "", "", "", "")
	call := func(perms map[string]struct{}) map[string]any {
		t.Helper()
		r := httptest.NewRequest(http.MethodGet, "/gm/account/devices?uid=5002", nil)
		r = withIdentity(r, Identity{UserID: 1, Username: "custom", Role: "custom", Permissions: perms})
		w := httptest.NewRecorder()
		a.handleAccountDevices(w, r)
		if w.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
		}
		var out map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	// operator 默认权限由上面的路由响应验证，此处只验证显式授予完整 IP 权限的效果。
	withIP := call(gmauth.PermissionSet([]string{PermAccountDevices, PermAccountDevicesIP}))["list"].([]any)[0].(map[string]any)
	if withIP["clientIp"] != "10.20.30.40" {
		t.Fatalf("ip perm should include clientIp: %v", withIP)
	}
	withoutIP := call(gmauth.PermissionSet([]string{PermAccountDevices}))["list"].([]any)[0].(map[string]any)
	if _, ok := withoutIP["clientIp"]; ok {
		t.Fatalf("missing ip perm must omit clientIp: %v", withoutIP)
	}
}

// TestAccountDevicesInvalidLoginAt 即便尚未过期，缺失、损坏或不在有效时间范围内的登录时间也不算活跃。
func TestAccountDevicesInvalidLoginAt(t *testing.T) {
	mr, mux := deviceTestApp(t)
	now := gtime.UnixNow()
	values := map[string]string{"missing": "", "broken": "invalid", "zero": "0", "negative": "-1", "future": strconv.FormatInt(now+300, 10)}
	for device, value := range values {
		rec := persistence.DeviceRecord{UID: 5004, DeviceID: device, LoginAt: now, LastSeenAt: now, ExpireAt: now + 600, GatewaySid: "sid-" + device}
		if err := persistence.RecordDeviceLogin(rec); err != nil {
			t.Fatal(err)
		}
		key := persistence.KeyPrefix() + ":gmops:device:5004:" + device
		if value == "" {
			mr.HDel(key, "loginAt")
		} else {
			mr.HSet(key, "loginAt", value)
		}
	}
	w := deviceGet(mux, "/gm/account/devices?uid=5004", "devop")
	var rsp accountDevicesRsp
	if err := json.Unmarshal(w.Body.Bytes(), &rsp); err != nil || w.Code != http.StatusOK || len(rsp.List) != len(values) {
		t.Fatalf("status=%d body=%s err=%v", w.Code, w.Body.String(), err)
	}
	for _, item := range rsp.List {
		if item.Active {
			t.Errorf("invalid loginAt should be inactive: %+v", item)
		}
	}
}

// TestAccountDevicesValidation 参数非法统一 40030；非 GET 返回 405。
func TestAccountDevicesValidation(t *testing.T) {
	_, mux := deviceTestApp(t)
	cases := []string{
		"/gm/account/devices",
		"/gm/account/devices?uid=",
		"/gm/account/devices?uid=0",
		"/gm/account/devices?uid=-1",
		"/gm/account/devices?uid=abc",
		"/gm/account/devices?uid=5001&uid=5002",
		"/gm/account/devices?uid=5001&page=0",
		"/gm/account/devices?uid=5001&page=abc",
		"/gm/account/devices?uid=5001&pageSize=0",
		"/gm/account/devices?uid=5001&pageSize=101",
		"/gm/account/devices?uid=5001&pageSize=abc",
		"/gm/account/devices?uid=5001&pageSize=10&pageSize=20",
	}
	for _, path := range cases {
		rec := deviceGet(mux, path, "devadm")
		if rec.Code != http.StatusBadRequest {
			t.Errorf("%s status=%d body=%s", path, rec.Code, rec.Body.String())
			continue
		}
		var rsp errorRsp
		if err := json.Unmarshal(rec.Body.Bytes(), &rsp); err != nil || rsp.Code != code.GmBadRequest {
			t.Errorf("%s rsp=%+v err=%v", path, rsp, err)
		}
	}
	req := httptest.NewRequest(http.MethodPost, "/gm/account/devices?uid=5001", nil)
	req.AddCookie(&http.Cookie{Name: gmSessionCookie, Value: "devadm"})
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST status=%d body=%s", rec.Code, rec.Body.String())
	}
}

// TestAccountDevicesPagination 分页默认 20、上限 100，按 lastSeenAt 倒序切片且 total 为全量。
func TestAccountDevicesPagination(t *testing.T) {
	_, mux := deviceTestApp(t)
	now := gtime.UnixNow()
	for i := 0; i < 25; i++ {
		rec := persistence.DeviceRecord{
			UID: 5003, DeviceID: "dev-" + string(rune('a'+i)), LoginAt: now - int64(i), LastSeenAt: now - int64(i),
			ExpireAt: now + 600, ClientIP: "10.0.0.1", GateNodeID: "gate-1", GatewaySid: "sid-" + string(rune('a'+i)),
		}
		if err := persistence.RecordDeviceLogin(rec); err != nil {
			t.Fatal(err)
		}
	}
	// 默认 pageSize=20。
	rec := deviceGet(mux, "/gm/account/devices?uid=5003", "devop")
	if rec.Code != http.StatusOK {
		t.Fatalf("default status=%d body=%s", rec.Code, rec.Body.String())
	}
	var rsp accountDevicesRsp
	if err := json.Unmarshal(rec.Body.Bytes(), &rsp); err != nil {
		t.Fatal(err)
	}
	if rsp.Total != 25 || rsp.Page != 1 || rsp.PageSize != 20 || len(rsp.List) != 20 {
		t.Fatalf("default page rsp total=%d page=%d size=%d len=%d", rsp.Total, rsp.Page, rsp.PageSize, len(rsp.List))
	}
	if rsp.List[0].DeviceID != "dev-a" || rsp.List[19].DeviceID != "dev-t" {
		t.Fatalf("default order first=%s last=%s", rsp.List[0].DeviceID, rsp.List[19].DeviceID)
	}
	// 第 2 页 pageSize=10。
	rec = deviceGet(mux, "/gm/account/devices?uid=5003&page=2&pageSize=10", "devop")
	if rec.Code != http.StatusOK {
		t.Fatalf("page2 status=%d body=%s", rec.Code, rec.Body.String())
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &rsp); err != nil {
		t.Fatal(err)
	}
	if rsp.Total != 25 || rsp.Page != 2 || rsp.PageSize != 10 || len(rsp.List) != 10 {
		t.Fatalf("page2 rsp total=%d page=%d size=%d len=%d", rsp.Total, rsp.Page, rsp.PageSize, len(rsp.List))
	}
	if rsp.List[0].DeviceID != "dev-k" || rsp.List[9].DeviceID != "dev-t" {
		t.Fatalf("page2 order first=%s last=%s", rsp.List[0].DeviceID, rsp.List[9].DeviceID)
	}
	// 越界页返回空列表且 total 不变。
	rec = deviceGet(mux, "/gm/account/devices?uid=5003&page=9&pageSize=10", "devop")
	if rec.Code != http.StatusOK {
		t.Fatalf("page9 status=%d body=%s", rec.Code, rec.Body.String())
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &rsp); err != nil {
		t.Fatal(err)
	}
	if rsp.Total != 25 || len(rsp.List) != 0 {
		t.Fatalf("page9 rsp total=%d len=%d", rsp.Total, len(rsp.List))
	}
	// 直接计算偏移量时，下面两个页码乘以每页 4 条会分别溢出为负数和零。
	for _, page := range []int{math.MaxInt, 1<<(strconv.IntSize-2) + 1} {
		rec = deviceGet(mux, "/gm/account/devices?uid=5003&page="+strconv.Itoa(page)+"&pageSize=4", "devop")
		if err := json.Unmarshal(rec.Body.Bytes(), &rsp); err != nil || rec.Code != http.StatusOK ||
			rsp.Page != page || rsp.Total != 25 || rsp.List == nil || len(rsp.List) != 0 {
			t.Errorf("page=%d status=%d body=%s err=%v", page, rec.Code, rec.Body.String(), err)
		}
	}
}

// TestAccountDevicesRedisFailure 设备 Redis 读取失败必须返回 503 脱敏错误，不得返回空列表。
func TestAccountDevicesRedisFailure(t *testing.T) {
	persistence.UseMemoryDBForTest(t)
	mr := persistence.UseRedisForTest(t)
	const marker = "device_SECRET_marker"
	mr.SetError("ERR " + marker)
	a := New("", "", "", "", "")
	r := httptest.NewRequest(http.MethodGet, "/gm/account/devices?uid=5009", nil)
	r = withIdentity(r, Identity{UserID: 1, Username: "adm", Role: persistence.GMRoleAdmin, Permissions: gmauth.PermissionSet([]string{PermAccountDevices, PermAccountDevicesIP})})
	w := httptest.NewRecorder()
	a.handleAccountDevices(w, r)
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	var rsp errorRsp
	if err := json.Unmarshal(w.Body.Bytes(), &rsp); err != nil {
		t.Fatal(err)
	}
	if rsp.Code != code.GmSessionUnavailable || rsp.Message != "device records unavailable" {
		t.Fatalf("rsp=%+v", rsp)
	}
	if strings.Contains(w.Body.String(), marker) || strings.Contains(w.Body.String(), "list") {
		t.Fatalf("redis failure leaked or returned list: %s", w.Body.String())
	}
}

// TestMaskClientIP 覆盖 IPv4/IPv6/非法输入掩码规则。
func TestMaskClientIP(t *testing.T) {
	cases := map[string]string{
		"1.2.3.4":                      "1.2.*.*",
		"10.20.30.40":                  "10.20.*.*",
		"192.168.1.9:5678":             "192.168.*.*",
		"2001:db8:85a3::8a2e:370:7334": "2001:db8:*",
		"[2001:db8::1]:443":            "2001:db8:*",
		"::1":                          "0:0:*",
		"":                             "",
		"not-an-ip":                    "",
	}
	for in, want := range cases {
		if got := MaskClientIP(in); got != want {
			t.Errorf("MaskClientIP(%q)=%q want %q", in, got, want)
		}
	}
}
