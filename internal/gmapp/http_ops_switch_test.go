package gmapp

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	cproto "github.com/cherry-game/cherry/net/proto"
	"github.com/example/mmo-server/internal/code"
	"github.com/example/mmo-server/internal/gmauth"
	"github.com/example/mmo-server/internal/persistence"
	"github.com/example/mmo-server/internal/persistence/model"
	pb "github.com/example/mmo-server/internal/protocolpb/gen"
	"google.golang.org/protobuf/proto"
)

const (
	switchRoot = "/gm/ops/switches"
	switchPath = switchRoot + "/spring"
	switchBody = `{"enabled":false,"reason":"暂停","expectedVersion":0,"requestId":"gm:00000000-0000-4000-9000-000000000003"}`
)

// switchHTTP 使用进程内会话，写入默认带管理员的精确十进制编号和三项测试头。
func switchHTTP(method, path, who, body string) *http.Request {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	if who == "machine" {
		r.Header.Set("X-GM-Token", who)
	} else if who != "" {
		r.AddCookie(&http.Cookie{Name: gmSessionCookie, Value: who})
	}
	if method == "POST" {
		r.Header.Set("X-GM-User-Id", mailUserID)
		r.Header.Set("X-GM-Route", "isolated")
		r.Header.Set("X-GM-Target", testTarget)
	}
	return r
}

// checkSwitchHTTP 同时核对业务码、状态码和缓存策略，返回原始 JSON 字段以检测丢失的零值。
func checkSwitchHTTP(t *testing.T, h http.Handler, r *http.Request, status int, c int32) map[string]any {
	t.Helper()
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	var out map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || w.Code != status || out["code"] != float64(c) || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("%s %s got %d %s want %d/%d", r.Method, r.URL, w.Code, w.Body.String(), status, c)
	}
	return out
}

// switchLoop 对接游戏服实际事务，只有传输层用本地 Protobuf 往返替代。
func switchLoop(domain, method string, in proto.Message) (*cproto.Response, error) {
	if domain != "ops" {
		return nil, errors.New("unexpected domain")
	}
	ctx := context.Background()
	var out proto.Message
	var c int32
	raw, err := proto.Marshal(in)
	if err != nil {
		return nil, err
	}
	msg := in.ProtoReflect().New().Interface()
	if err := proto.Unmarshal(raw, msg); err != nil {
		return nil, err
	}
	switch method {
	case "switchList":
		out, c = persistence.GMListOpsSwitches(ctx, "isolated", msg.(*pb.GmOpsSwitchListRequest))
	case "switchGet":
		out, c = persistence.GMGetOpsSwitch(ctx, "isolated", msg.(*pb.GmOpsSwitchGetRequest))
	case "switchSet":
		out, c = persistence.GMSetOpsSwitch(ctx, "isolated", msg.(*pb.GmOpsSwitchSetRequest))
	default:
		return nil, errors.New("unexpected method")
	}
	data, err := proto.Marshal(out)
	return &cproto.Response{Code: c, Data: data}, err
}

// TestOpsSwitchHTTPPermissions 单权限角色不需要邮件或其他运营权限；同一会话增删权限立即生效。
func TestOpsSwitchHTTPPermissions(t *testing.T) {
	a, db := mailTestApp(t)
	persistence.UseOpsSwitchKeysForTest(t, "spring", "winter")
	role := model.GMRole{Code: "season", Name: "活动管理"}
	u := model.GMUser{ID: 17, Username: "season", Role: role.Code}
	read := model.GMRolePermission{RoleCode: role.Code, Perm: gmauth.PermSwitchRead}
	for _, row := range []any{&role, &u, &read} {
		if err := db.Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := persistence.PutGMSession(u.Username, persistence.GMSession{UserID: u.ID, Username: u.Username, Role: u.Role}, time.Minute); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/gm/ops/context", a.requireNamedOps(a.handleOpsContext))
	a.registerOpsSwitchRoutes(mux, switchLoop)
	checkSwitchHTTP(t, mux, switchHTTP("GET", "/gm/ops/context", u.Username, ""), 403, code.GmForbidden)
	empty := checkSwitchHTTP(t, mux, switchHTTP("GET", switchRoot, u.Username, ""), 200, code.OK)
	if rows, ok := empty["list"].([]any); !ok || len(rows) != 0 {
		t.Fatalf("empty=%v", empty)
	}
	checkSwitchHTTP(t, mux, switchHTTP("GET", switchPath, u.Username, ""), 404, code.GmTargetNotFound)
	write := func() *http.Request {
		r := switchHTTP("POST", switchPath, u.Username, switchBody)
		r.Header.Set("X-GM-User-Id", "17")
		return r
	}
	checkSwitchHTTP(t, mux, write(), 403, code.GmForbidden)
	if err := db.Delete(&read).Error; err != nil {
		t.Fatal(err)
	}
	checkSwitchHTTP(t, mux, switchHTTP("GET", switchRoot, u.Username, ""), 403, code.GmForbidden)
	if err := db.Create(&model.GMRolePermission{RoleCode: role.Code, Perm: gmauth.PermSwitchWrite}).Error; err != nil {
		t.Fatal(err)
	}
	checkSwitchHTTP(t, mux, switchHTTP("GET", "/gm/ops/context", u.Username, ""), 200, code.OK)
	result := checkSwitchHTTP(t, mux, write(), 200, code.OK)
	if result["enabled"] != false || result["effective"] != false || result["version"] != "1" || result["key"] != "spring" ||
		result["requestId"] != "gm:00000000-0000-4000-9000-000000000003" || result["updatedAt"] == nil || len(result) != 8 {
		t.Fatalf("write=%v", result)
	}
	checkSwitchHTTP(t, mux, switchHTTP("GET", switchPath, u.Username, ""), 403, code.GmForbidden)
	single := checkSwitchHTTP(t, mux, switchHTTP("GET", switchPath, "bob", ""), 200, code.OK)
	if single["enabled"] != false || single["effective"] != false || single["startsAt"] != "0" || single["endsAt"] != "0" ||
		single["updatedBy"] != u.Username || single["reason"] != "暂停" || single["version"] != "1" || len(single) != 11 {
		t.Fatalf("single=%v", single)
	}
	for q, n := range map[string]int{"": 1, "?key=spring": 1, "?key=winter": 0} {
		list := checkSwitchHTTP(t, mux, switchHTTP("GET", switchRoot+q, "bob", ""), 200, code.OK)
		if rows, ok := list["list"].([]any); !ok || len(rows) != n {
			t.Fatalf("list=%v", list)
		}
	}
}

// TestOpsSwitchHTTPGuards 不合规身份、目标与参数都必须在 NATS 转发前拒绝。
func TestOpsSwitchHTTPGuards(t *testing.T) {
	a, db := mailTestApp(t)
	persistence.UseOpsSwitchKeysForTest(t, "spring")
	mux := http.NewServeMux()
	a.registerOpsSwitchRoutes(mux, func(string, string, proto.Message) (*cproto.Response, error) {
		t.Fatal("unexpected RPC")
		return nil, nil
	})
	for _, who := range []string{"machine", ""} {
		status, c := 403, int32(code.GmForbidden)
		if who == "" {
			status, c = 401, code.GmUnauthorized
		}
		checkSwitchHTTP(t, mux, switchHTTP("GET", switchRoot, who, ""), status, c)
		checkSwitchHTTP(t, mux, switchHTTP("POST", switchPath, who, switchBody), status, c)
	}
	mixed := switchHTTP("POST", switchPath, "alice", switchBody)
	mixed.Header.Set("X-GM-Token", "machine")
	checkSwitchHTTP(t, mux, mixed, 403, code.GmForbidden)
	checkSwitchHTTP(t, mux, switchHTTP("POST", switchPath, "bob", switchBody), 403, code.GmForbidden)
	for _, h := range []string{"X-GM-User-Id", "X-GM-Route", "X-GM-Target"} {
		status, c := 409, int32(code.GmOperationConflict)
		if h == "X-GM-User-Id" {
			status, c = 403, code.GmForbidden
		}
		for _, mode := range []string{"missing", "duplicate", "mismatch"} {
			r := switchHTTP("POST", switchPath, "alice", switchBody)
			switch mode {
			case "missing":
				r.Header.Del(h)
			case "duplicate":
				r.Header.Add(h, r.Header.Get(h))
			case "mismatch":
				r.Header.Set(h, "stale")
			}
			checkSwitchHTTP(t, mux, r, status, c)
		}
	}
	for _, path := range []string{switchRoot + "/unknown", switchRoot + "?key=unknown", switchRoot + "?key=spring&key=spring", switchRoot + "?key=", switchPath + "?key=spring", switchRoot + "?x=1"} {
		checkSwitchHTTP(t, mux, switchHTTP("GET", path, "bob", ""), 400, code.GmBadRequest)
	}
	checkSwitchHTTP(t, mux, switchHTTP("POST", switchRoot+"/unknown", "alice", switchBody), 400, code.GmBadRequest)
	checkSwitchHTTP(t, mux, switchHTTP("POST", switchRoot, "alice", switchBody), 405, code.GmBadRequest)
	checkSwitchHTTP(t, mux, switchHTTP("DELETE", switchPath, "alice", ""), 405, code.GmBadRequest)
	for _, body := range []string{
		strings.Replace(switchBody, `"enabled":false,`, "", 1),
		strings.Replace(switchBody, `"expectedVersion":0,`, "", 1),
		strings.Replace(switchBody, "false", "null", 1),
		strings.Replace(switchBody, ":0,", ":null,", 1),
		strings.Replace(switchBody, ":0,", ":0.0,", 1),
		strings.Replace(switchBody, "暂停", " ", 1),
		strings.Replace(switchBody, "gm:", "GM:", 1),
		`{"access":null,` + switchBody[1:],
		`{"key":"spring",` + switchBody[1:],
		`{"operator":"other",` + switchBody[1:],
		`{"enabled":true,` + switchBody[1:],
		`{"startsAt":10,"endsAt":10,` + switchBody[1:],
		switchBody + "{}",
	} {
		checkSwitchHTTP(t, mux, switchHTTP("POST", switchPath, "alice", body), 400, code.GmBadRequest)
	}
	var rejects int64
	if err := db.Model(&model.GMOpLog{}).Where("action = ? AND operator = ?", "ops.switch.set.reject", "alice").Count(&rejects).Error; err != nil || rejects == 0 {
		t.Fatalf("rejects=%d err=%v", rejects, err)
	}
}

// TestOpsSwitchHTTPRetry 模拟提交后回包丢失，重放核对原结果，区分同号异参与版本冲突。
func TestOpsSwitchHTTPRetry(t *testing.T) {
	a, db := mailTestApp(t)
	persistence.UseOpsSwitchKeysForTest(t, "spring")
	mux := http.NewServeMux()
	lost := false
	a.registerOpsSwitchRoutes(mux, func(domain, method string, in proto.Message) (*cproto.Response, error) {
		out, err := switchLoop(domain, method, in)
		if !lost {
			lost = true
			return nil, errors.New("private transport details")
		}
		return out, err
	})
	post := func(body string, status int, c int32) map[string]any {
		return checkSwitchHTTP(t, mux, switchHTTP("POST", switchPath, "alice", body), status, c)
	}
	if result := post(switchBody, 409, code.GmOperationPending); strings.Contains(result["message"].(string), "private") {
		t.Fatal("leaked transport details")
	}
	post(switchBody, 200, code.OK)
	post(strings.Replace(switchBody, "false", "true", 1), 409, code.GmOperationConflict)
	update := strings.Replace(switchBody, "000000000003", "000000000004", 1)
	post(update, 409, code.GmSwitchVersionConflict)
	update = strings.Replace(strings.Replace(update, "false", "true", 1), ":0,", `:"1",`, 1)
	result := post(update, 200, code.OK)
	if result["version"] != "2" || result["enabled"] != true || result["effective"] != true {
		t.Fatalf("update=%v", result)
	}
	var writes int64
	if err := db.Model(&model.GMOpLog{}).Where("action = ?", "ops.switch.set").Count(&writes).Error; err != nil || writes != 2 {
		t.Fatalf("writes=%d err=%v", writes, err)
	}
}

// TestOpsSwitchHTTPRegistration 使用生产路由且不建立连接，验证断连与未知结果有不同处理。
func TestOpsSwitchHTTPRegistration(t *testing.T) {
	a, _ := mailTestApp(t)
	persistence.UseOpsSwitchKeysForTest(t, "spring")
	mux := http.NewServeMux()
	a.registerRoutes(mux)
	checkSwitchHTTP(t, mux, switchHTTP("GET", switchPath, "bob", ""), 503, code.GmSessionUnavailable)
	checkSwitchHTTP(t, mux, switchHTTP("POST", switchPath, "alice", switchBody), 503, code.GmSessionUnavailable)
}
