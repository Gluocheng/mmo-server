package gmapp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	cproto "github.com/cherry-game/cherry/net/proto"
	"github.com/example/mmo-server/internal/code"
	"github.com/example/mmo-server/internal/persistence"
	"github.com/example/mmo-server/internal/persistence/model"
	pb "github.com/example/mmo-server/internal/protocolpb/gen"
	"google.golang.org/protobuf/proto"
)

// playerOpsRequest 使用高于 JS 精确整数范围的真实管理员编号，避免测试掩盖精度损失。
func playerOpsRequest(path, body string) *http.Request {
	r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	r.AddCookie(&http.Cookie{Name: gmSessionCookie, Value: "alice"})
	r.Header.Set("X-GM-User-Id", mailUserID)
	r.Header.Set("X-GM-Route", "isolated")
	r.Header.Set("X-GM-Target", testTarget)
	return r
}

// playerOpsAssert 同时核对 HTTP 与业务状态，拒绝泄露原始故障、口令或共享凭据。
func playerOpsAssert(t *testing.T, h http.Handler, r *http.Request, status int, c int32) map[string]any {
	t.Helper()
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	var body map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || w.Code != status || body["code"] != float64(c) ||
		w.Header().Get("Cache-Control") != "no-store" || w.Header().Get("Set-Cookie") != "" || strings.Contains(w.Body.String(), "secret") {
		t.Fatalf("status=%d code=%v want=%d/%d", w.Code, body["code"], status, c)
	}
	return body
}

// playerOpsLoop 用真实 Protobuf 编解码将 HTTP 请求送到业务事务，不需连接 NATS。
func playerOpsLoop(t *testing.T) playerOpsRPC {
	t.Helper()
	return func(domain, method string, in proto.Message) (*cproto.Response, error) {
		raw, err := proto.Marshal(in)
		if err != nil {
			t.Fatal(err)
		}
		msg := in.ProtoReflect().Type().New().Interface()
		if err := proto.Unmarshal(raw, msg); err != nil {
			t.Fatal(err)
		}
		access := msg.(interface{ GetAccess() *pb.GmOpsAccess }).GetAccess()
		if access.UserId != 9007199254740993 || access.Username != "alice" || access.Role != "admin" || access.TargetId != testTarget || access.Route != "isolated" {
			t.Fatal("转发身份未绑定")
		}
		ctx := context.Background()
		var out proto.Message
		var c int32
		switch domain + "." + method {
		case "player.rename":
			out, c = persistence.GMPlayerRename(ctx, "isolated", msg.(*pb.GmPlayerRenameRequest), nil)
		case "player.restore":
			out, c = persistence.GMPlayerRestore(ctx, "isolated", msg.(*pb.GmPlayerRestoreRequest))
		case "account.passwordReset":
			out, c = persistence.GMAccountPasswordReset(ctx, "isolated", msg.(*pb.GmAccountPasswordResetRequest), nil)
		case "account.passwordRevoke":
			out, c = persistence.GMAccountPasswordRevoke(ctx, "isolated", msg.(*pb.GmAccountPasswordRevokeRequest), nil)
		default:
			t.Fatal(domain, method)
		}
		data, err := proto.Marshal(out)
		return &cproto.Response{Code: c, Data: data}, err
	}
}

// TestPlayerOpsHTTP 验证四个接口及大整数、同号冲突、密码吊销失败与补偿后的原结果。
func TestPlayerOpsHTTP(t *testing.T) {
	a, tx := mailTestApp(t)
	mr := persistence.UseRedisForTest(t)
	if err := persistence.PutGMSession("alice", persistence.GMSession{UserID: 9007199254740993, Username: "alice", Role: "admin"}, time.Minute); err != nil {
		t.Fatal(err)
	}
	if err := tx.Create(&model.Account{UID: 99, Nickname: "tester"}).Error; err != nil {
		t.Fatal(err)
	}
	name := "原名"
	if err := tx.Create(&model.Player{PlayerID: math.MaxInt64, UID: 99, Name: name, ActiveName: &name}).Error; err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if err := tx.Create(&model.Player{PlayerID: 2, UID: 99, Name: "恢复", DeletedAt: &now}).Error; err != nil {
		t.Fatal(err)
	}
	loop := playerOpsLoop(t)
	call := func(op, body string, status int, c int32) map[string]any {
		return playerOpsAssert(t, a.playerOpsHandler(op, loop), playerOpsRequest("/", body), status, c)
	}
	rename := fmt.Sprintf(`{"playerId":9223372036854775807,"newName":"新名","reason":"改名","requestId":"%s"}`, mailTestID)
	for range 2 {
		body := call(playerRenameOp, rename, 200, code.OK)
		if body["playerId"] != strconv.FormatInt(math.MaxInt64, 10) || body["name"] != "新名" || body["requestId"] != mailTestID {
			t.Fatal(body)
		}
	}
	call(playerRenameOp, strings.Replace(rename, "新名", "别名", 1), 409, code.GmOperationConflict)
	restoreID := strings.Replace(mailTestID, "a62f", "b62f", 1)
	restore := fmt.Sprintf(`{"playerId":"2","reason":"恢复","requestId":"%s"}`, restoreID)
	body := call(playerRestoreOp, restore, 200, code.OK)
	if body["playerId"] != "2" || body["uid"] != "99" || body["name"] != "恢复" {
		t.Fatal(body)
	}
	resetID := strings.Replace(mailTestID, "a62f", "c62f", 1)
	reset := fmt.Sprintf(`{"uid":"99","newPassword":"new-secret","reason":"找回","requestId":"%s"}`, resetID)
	revoke := fmt.Sprintf(`{"uid":99,"requestId":"%s"}`, resetID)
	fail := func(domain, method string, in proto.Message) (*cproto.Response, error) {
		mr.SetError("ERR secret")
		defer mr.SetError("")
		return loop(domain, method, in)
	}
	body = playerOpsAssert(t, a.playerOpsHandler(passwordResetOp, fail), playerOpsRequest("/", reset), 503, code.GmTokenRevokePending)
	if body["message"] != "password updated; token revoke pending" || body["tokenRevoke"] != "pending" || body["requestId"] != resetID {
		t.Fatal("吊销待处理响应")
	}
	call(passwordResetOp, reset, 503, code.GmTokenRevokePending)
	// GM 已放行，补偿到达 game 前后台改密，旧请求不能清理令牌或推进回执。
	stale := func(domain, method string, in proto.Message) (*cproto.Response, error) {
		if err := persistence.SetGMUserPassword(9007199254740993, "ops-password"); err != nil {
			t.Fatal(err)
		}
		return loop(domain, method, in)
	}
	playerOpsAssert(t, a.playerOpsHandler(passwordRevokeOp, stale), playerOpsRequest("/", revoke), 403, code.GmForbidden)
	renewOpsSession(t, 1)
	call(passwordResetOp, reset, 503, code.GmTokenRevokePending)
	if body = call(passwordRevokeOp, revoke, 200, code.OK); body["revoked"] != true || body["uid"] != "99" {
		t.Fatal(body)
	}
	if body = call(passwordResetOp, reset, 200, code.OK); body["tokenRevoke"] != "revoked" || body["requestId"] != resetID {
		t.Fatal("补偿后回执")
	}
	mr.SetError("ERR unavailable")
	call(passwordResetOp, reset, 503, code.GmSessionUnavailable)
	mr.SetError("")
}

// TestPlayerOpsRoutes 使用真实路由表，缺少 NATS 时仅有效请求能到达转发前的最后一步。
func TestPlayerOpsRoutes(t *testing.T) {
	a, tx := mailTestApp(t)
	mux := http.NewServeMux()
	a.registerRoutes(mux)
	const path = "/gm/player/rename"
	body := fmt.Sprintf(`{"playerId":"1","newName":"新名","reason":"修订","requestId":"%s"}`, mailTestID)
	for route, req := range map[string]string{
		path: body, "/gm/player/restore": body,
		"/gm/account/password/reset":  fmt.Sprintf(`{"uid":1,"newPassword":"new-secret","reason":"修订","requestId":"%s"}`, mailTestID),
		"/gm/account/password/revoke": fmt.Sprintf(`{"uid":1,"requestId":"%s"}`, mailTestID),
	} {
		playerOpsAssert(t, mux, playerOpsRequest(route, req), 503, code.GmSessionUnavailable)
	}
	for _, tc := range []struct {
		edit   func(*http.Request)
		status int
		c      int32
	}{
		{func(r *http.Request) { r.Header.Del("Cookie") }, 401, code.GmUnauthorized},
		{func(r *http.Request) { r.Header.Set("X-GM-Token", "machine") }, 403, code.GmForbidden},
		{func(r *http.Request) { r.Header.Set("Authorization", "Bearer machine") }, 403, code.GmForbidden},
		{func(r *http.Request) { r.Header.Del("Cookie"); r.Header.Set("X-GM-Token", "machine") }, 403, code.GmForbidden},
		{func(r *http.Request) { r.AddCookie(&http.Cookie{Name: gmSessionCookie, Value: "alice"}) }, 403, code.GmForbidden},
		{func(r *http.Request) {
			r.Header.Set("Cookie", gmSessionCookie+"=bob")
			r.Header.Set("X-GM-User-Id", "2")
		}, 403, code.GmForbidden},
		{func(r *http.Request) { r.Header.Set("X-GM-User-Id", "2") }, 403, code.GmForbidden},
		{func(r *http.Request) { r.Header.Add("X-GM-User-Id", mailUserID) }, 403, code.GmForbidden},
		{func(r *http.Request) { r.Header.Del("X-GM-Target") }, 409, code.GmOperationConflict},
		{func(r *http.Request) { r.Header.Set("X-GM-Target", strings.Repeat("a", 64)) }, 409, code.GmOperationConflict},
		{func(r *http.Request) { r.Header.Add("X-GM-Target", testTarget) }, 409, code.GmOperationConflict},
		{func(r *http.Request) { r.Header.Set("X-GM-Route", "other") }, 409, code.GmOperationConflict},
		{func(r *http.Request) { r.Header.Add("X-GM-Route", "isolated") }, 409, code.GmOperationConflict},
		{func(r *http.Request) { r.Method = http.MethodGet }, 405, code.GmBadRequest},
	} {
		req := playerOpsRequest(path, body)
		tc.edit(req)
		playerOpsAssert(t, mux, req, tc.status, tc.c)
	}
	for _, value := range []string{"0", "-1", "1e0", "1.0", "9223372036854775808", `"9223372036854775808"`, `"+1"`, `"01"`} {
		playerOpsAssert(t, mux, playerOpsRequest(path, strings.Replace(body, `"1"`, value, 1)), 400, code.GmBadRequest)
	}
	for _, bad := range []string{body + "{}", strings.Replace(body, "修订", " ", 1), strings.Replace(body, mailTestID, strings.ToUpper(mailTestID), 1),
		strings.Replace(body, "{", `{"playerId":1,`, 1), strings.Replace(body, "{", `{"access":{"username":"forged"},`, 1),
		strings.Replace(body, "{", `{"operator":"forged",`, 1)} {
		playerOpsAssert(t, mux, playerOpsRequest(path, bad), 400, code.GmBadRequest)
	}
	if err := tx.Model(&model.GMUser{}).Where("id = ?", 9007199254740993).Update("disabled", true).Error; err != nil {
		t.Fatal(err)
	}
	playerOpsAssert(t, mux, playerOpsRequest(path, "broken"), 401, code.GmUnauthorized)
	var n int64
	if err := tx.Model(&model.GMOpLog{}).Where("action = ? AND operator = ?", "player.rename.reject", "alice").Count(&n).Error; err != nil || n == 0 {
		t.Fatal(n, err)
	}
}

// TestPlayerOpsRemoteFailure 超时、未知码和畸形回包都保留待核对语义。
func TestPlayerOpsRemoteFailure(t *testing.T) {
	a, _ := mailTestApp(t)
	body := fmt.Sprintf(`{"playerId":"1","newName":"新名","reason":"说明","requestId":"%s"}`, mailTestID)
	for _, tc := range []struct {
		reply  *cproto.Response
		err    error
		status int
		c      int32
	}{
		{nil, errors.New("secret"), 409, code.GmOperationPending},
		{&cproto.Response{Code: -1}, nil, 409, code.GmOperationPending},
		{&cproto.Response{Data: []byte("secret")}, nil, 409, code.GmOperationPending},
		{&cproto.Response{Code: code.GmTargetNotFound}, nil, 404, code.GmTargetNotFound},
		{&cproto.Response{Code: code.GmPreviewMismatch}, nil, 409, code.GmPreviewMismatch},
		{&cproto.Response{Code: code.GmOperationInProgress}, nil, 409, code.GmOperationInProgress},
	} {
		rpc := func(string, string, proto.Message) (*cproto.Response, error) { return tc.reply, tc.err }
		playerOpsAssert(t, a.playerOpsHandler(playerRenameOp, rpc), playerOpsRequest("/", body), tc.status, tc.c)
	}
}
