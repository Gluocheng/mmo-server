package gmapp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2/server"
	cfacade "github.com/cherry-game/cherry/facade"
	cactor "github.com/cherry-game/cherry/net/actor"
	cproto "github.com/cherry-game/cherry/net/proto"
	cserializer "github.com/cherry-game/cherry/net/serializer"
	cprofile "github.com/cherry-game/cherry/profile"
	gcruntime "github.com/example/mmo-server/gameconfig/pkg/runtime"
	"github.com/example/mmo-server/internal/code"
	"github.com/example/mmo-server/internal/gameapp/bag"
	"github.com/example/mmo-server/internal/gameapp/gm"
	"github.com/example/mmo-server/internal/gmauth"
	"github.com/example/mmo-server/internal/gtime"
	"github.com/example/mmo-server/internal/persistence"
	"github.com/example/mmo-server/internal/persistence/model"
	pb "github.com/example/mmo-server/internal/protocolpb/gen"
	"google.golang.org/protobuf/proto"
)

// TestGMBagRoutes 覆盖四个真实路由，合法请求到达离线的 RPC 边界，拒绝请求不能进入转发。
func TestGMBagRoutes(t *testing.T) {
	a, db := mailTestApp(t)
	mux := http.NewServeMux()
	a.registerRoutes(mux)
	const path = "/gm/player/bag/clear/confirm"
	clear := fmt.Sprintf(`{"playerId":"7","bagType":2,"confirmName":"甲","confirmText":"确认清空","previewId":"%s","requestId":"%s"}`, mailTestID, mailTestID)
	move := fmt.Sprintf(`{"playerId":7,"bagType":2,"fromSlot":0,"toSlot":3,"confirmText":"确认移动","previewId":"%s","requestId":"%s"}`, mailTestID, mailTestID)
	for url, body := range map[string]string{
		path: clear, "/gm/player/bag/clear/preview": `{"playerId":7,"bagType":2}`,
		"/gm/player/bag/move-slot/preview": `{"playerId":"7","bagType":2,"fromSlot":0,"toSlot":3}`,
		"/gm/player/bag/move-slot/confirm": move,
	} {
		playerOpsAssert(t, mux, playerOpsRequest(url, body), 503, code.GmSessionUnavailable)
	}
	for _, tc := range []struct {
		edit   func(*http.Request)
		status int
		c      int32
	}{
		{func(r *http.Request) { r.Method = http.MethodGet }, 405, code.GmBadRequest},
		{func(r *http.Request) { r.Header.Del("Cookie") }, 401, code.GmUnauthorized},
		{func(r *http.Request) { r.Header.Set("X-GM-Token", "machine") }, 403, code.GmForbidden},
		{func(r *http.Request) { r.Header.Del("Cookie"); r.Header.Set("Authorization", "Bearer machine") }, 403, code.GmForbidden},
		{func(r *http.Request) {
			r.Header.Set("Cookie", gmSessionCookie+"=bob")
			r.Header.Set("X-GM-User-Id", "2")
		}, 403, code.GmForbidden},
		{func(r *http.Request) { r.Header.Add("X-GM-User-Id", mailUserID) }, 403, code.GmForbidden},
		{func(r *http.Request) { r.Header.Set("X-GM-User-Id", "2") }, 403, code.GmForbidden},
		{func(r *http.Request) { r.Header.Set("X-GM-Target", strings.Repeat("e", 64)) }, 409, code.GmPreviewMismatch},
		{func(r *http.Request) { r.Header.Add("X-GM-Target", testTarget) }, 409, code.GmPreviewMismatch},
		{func(r *http.Request) { r.Header.Del("X-GM-Route") }, 409, code.GmPreviewMismatch},
		{func(r *http.Request) { r.Header.Add("X-GM-Route", "isolated") }, 409, code.GmPreviewMismatch},
	} {
		r := playerOpsRequest(path, clear)
		tc.edit(r)
		playerOpsAssert(t, mux, r, tc.status, tc.c)
	}
	for _, bad := range []string{
		strings.Replace(move, `"fromSlot":0,`, "", 1), strings.Replace(move, `"fromSlot":0`, `"fromSlot":null`, 1),
		strings.Replace(move, `"fromSlot":0`, `"fromSlot":3`, 1), strings.Replace(move, `"fromSlot":0`, `"fromSlot":-1`, 1),
		strings.Replace(move, `"bagType":2`, `"bagType":2.0`, 1), strings.Replace(move, `"playerId":7`, `"playerId":7e0`, 1),
		strings.Replace(move, "{", `{"access":{},`, 1), strings.Replace(move, "{", `{"playerId":7,`, 1),
		strings.ReplaceAll(move, mailTestID, strings.ToUpper(mailTestID)), strings.ReplaceAll(move, mailTestID, testTarget+":00000000-0000-0000-0000-000000000000"),
	} {
		playerOpsAssert(t, mux, playerOpsRequest("/gm/player/bag/move-slot/confirm", bad), 400, code.GmBadRequest)
	}
	var n int64
	if err := db.Model(&model.GMOpLog{}).Where("action = ?", gmauth.PermBagMove+".reject").Count(&n).Error; err != nil || n != 10 {
		t.Fatal(err, n)
	}
}

// TestGMBagHTTPFailure 不公开网络错误，转发后结果不明与明确拒绝分开处理。
func TestGMBagHTTPFailure(t *testing.T) {
	a, _ := mailTestApp(t)
	body := fmt.Sprintf(`{"playerId":7,"bagType":2,"fromSlot":0,"toSlot":1,"confirmText":"确认移动","previewId":"%s","requestId":"%s"}`, mailTestID, mailTestID)
	for _, tc := range []struct {
		reply  *cproto.Response
		err    error
		status int
		c      int32
	}{
		{nil, errors.New("secret"), 409, code.GmOperationPending},
		{&cproto.Response{}, nil, 409, code.GmOperationPending},
		{&cproto.Response{Code: code.GmPreviewExpired}, nil, 410, code.GmPreviewExpired},
		{&cproto.Response{Code: code.GmPreviewMismatch}, nil, 409, code.GmPreviewMismatch},
		{&cproto.Response{Code: code.GmOperationConflict}, nil, 409, code.GmOperationConflict},
		{&cproto.Response{Code: code.GmOperationInProgress}, nil, 409, code.GmOperationInProgress},
	} {
		h := a.bagOpsHandler(gmauth.PermBagMove, true, func(string, string, proto.Message) (*cproto.Response, error) { return tc.reply, tc.err })
		playerOpsAssert(t, h, playerOpsRequest("/", body), tc.status, tc.c)
	}
}

// bagTestNode 只提供本地 Actor 所需的节点和序列化能力，不初始化网络和业务服务。
type bagTestNode struct {
	cfacade.IApplication
	sys cfacade.IActorSystem
}

// ActorSystem 与真实节点共用同一套父子 Actor 邮箱。
func (n bagTestNode) ActorSystem() cfacade.IActorSystem { return n.sys }

// NodeID 与临时配置中的游戏节点编号一致。
func (bagTestNode) NodeID() string { return "10001" }

// NodeType 用于构造和复核 game 实际订阅主题。
func (bagTestNode) NodeType() string { return "game" }

// Serializer 复用真实节点的 Protobuf 序列化器。
func (bagTestNode) Serializer() cfacade.ISerializer { return cserializer.NewProtobuf() }

// 用真实的 OnFindChild 按需创建子 Actor，测试期间不启动无关的邮件轮询和定时刷盘。
type bagTestGMRoot struct{ gm.ActorGM }
type bagTestRoot struct{ bag.ActorBags }

// OnInit 用就绪消息同步 GM 根 Actor 的启动。
func (p *bagTestGMRoot) OnInit() { p.Remote().Register("ready", func() int32 { return code.OK }) }

// OnInit 用就绪消息同步背包根 Actor 的启动。
func (p *bagTestRoot) OnInit() { p.Remote().Register("ready", func() int32 { return code.OK }) }

// bagActorLoop 使用临时 profile 与真实邮箱串行调用，跳过外部 NATS 连接。
func bagActorLoop(t *testing.T) playerOpsRPC {
	t.Helper()
	t.Chdir(t.TempDir())
	path := "bag-test.json"
	raw := `{"node":{"game":[{"node_id":"10001"}]},"cluster":{"nats":{"prefix":"test","request_timeout":1}},"gm":{"ops":{"preview_ttl_seconds":73}}}`
	if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := cprofile.Init(path, "10001"); err != nil {
		t.Fatal(err)
	}
	sys := cactor.NewSystem()
	sys.SetApp(bagTestNode{sys: sys})
	t.Cleanup(sys.Stop)
	for id, root := range map[string]cfacade.IActorHandler{"gm": &bagTestGMRoot{}, "bag": &bagTestRoot{}} {
		actor, err := sys.CreateActor(id, root)
		if err != nil {
			t.Fatal(err)
		}
		msg := cfacade.GetMessage()
		msg.Source, msg.Target, msg.FuncName, msg.ChanResult = "10001.http", "10001."+id, "ready", make(chan any, 1)
		actor.PostRemote(&msg)
		select {
		case <-msg.ChanResult:
		case <-time.After(3 * time.Second):
			t.Fatal("根 Actor 未启动", id)
		}
	}
	return func(domain, method string, in proto.Message) (*cproto.Response, error) {
		payload, err := proto.Marshal(in)
		if err != nil {
			return nil, err
		}
		var req pb.GmBagOpsRequest
		if err := proto.Unmarshal(payload, &req); err != nil {
			return nil, err
		}
		var out pb.GmBagOpsResponse
		c := sys.CallWait("10001.http", "10001.gm."+domain, method, &req, &out)
		data, err := proto.Marshal(&out)
		return &cproto.Response{Code: c, Data: data}, err
	}
}

// TestGMBagHTTPActors 离线玩家从 HTTP 到两级子 Actor，双击同号只提交一份成功审计。
func TestGMBagHTTPActors(t *testing.T) {
	a, db := mailTestApp(t)
	pool, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	pool.SetMaxOpenConns(1)
	if err := gcruntime.SeedDemoItems(context.Background(), db); err != nil {
		t.Fatal(err)
	}
	for _, row := range []any{&model.Account{UID: 51, Nickname: "test"}, &model.Player{PlayerID: 9007199254740993, UID: 51, Name: "甲"},
		&model.InventoryItem{PlayerID: 9007199254740993, BagType: 2, Slot: 0, ItemID: 1001, Count: 3}} {
		if err := db.Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}
	loop := bagActorLoop(t)
	a.remoteSubject = "cherry-test.remote.game.10001"
	request := func(s string) *http.Request {
		r := playerOpsRequest("/", s)
		r.Header.Set("X-GM-Route", a.remoteSubject)
		return r
	}
	const base = `"playerId":"9007199254740993","bagType":2`
	const move = base + `,"fromSlot":0,"toSlot":3`
	start := gtime.UnixNow()
	prev := playerOpsAssert(t, a.bagOpsHandler(gmauth.PermBagMove, false, loop), request("{"+move+"}"), 200, code.OK)
	if prev["playerId"] != mailUserID || prev["fromSlot"] != float64(0) || prev["confirmPhrase"] != "确认移动" ||
		prev["expiresAt"] != fmt.Sprint(start+73) && prev["expiresAt"] != fmt.Sprint(gtime.UnixNow()+73) {
		t.Fatal(prev)
	}
	confirm := fmt.Sprintf(`{%s,"previewId":"%s","requestId":"%s","confirmText":"确认移动"}`, move, prev["previewId"], mailTestID)
	h := a.bagOpsHandler(gmauth.PermBagMove, true, loop)
	done := make(chan *httptest.ResponseRecorder, 2)
	for range 2 {
		go func() { w := httptest.NewRecorder(); h.ServeHTTP(w, request(confirm)); done <- w }()
	}
	for range 2 {
		w := <-done
		var body map[string]any
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &body) != nil || body["action"] != "move" || body["fromSlot"] != float64(0) || body["requestId"] != mailTestID {
			t.Fatal(w.Code, w.Body)
		}
	}
	var n int64
	if err := db.Model(&model.GMOpLog{}).Count(&n).Error; err != nil || n != 1 {
		t.Fatal(n, err)
	}
	prev = playerOpsAssert(t, a.bagOpsHandler(gmauth.PermBagClear, false, loop), request("{"+base+"}"), 200, code.OK)
	if prev["operatorId"] != mailUserID || prev["confirmName"] != "甲" || prev["confirmPhrase"] != "确认清空" {
		t.Fatal(prev)
	}
	id := strings.Replace(mailTestID, "a62f", "b62f", 1)
	clear := fmt.Sprintf(`{%s,"previewId":"%s","requestId":"%s","confirmName":"甲","confirmText":"确认清空"}`, base, prev["previewId"], id)
	// 改密发生在 HTTP 放行后，过期确认不能消费预览或写成功回执。新会话可原号确认及重放之前的改槽。
	stale := func(domain, method string, in proto.Message) (*cproto.Response, error) {
		if err := persistence.SetGMUserPassword(9007199254740993, "ops-password"); err != nil {
			t.Fatal(err)
		}
		return loop(domain, method, in)
	}
	playerOpsAssert(t, a.bagOpsHandler(gmauth.PermBagClear, true, stale), request(clear), 403, code.GmForbidden)
	if err := db.Model(&model.GMOpsReceipt{}).Where("request_id = ?", id).Count(&n).Error; err != nil || n != 0 {
		t.Fatal(n, err)
	}
	renewOpsSession(t, 1)
	out := playerOpsAssert(t, a.bagOpsHandler(gmauth.PermBagClear, true, loop), request(clear), 200, code.OK)
	if out["removedSlots"] != float64(1) || out["removedItemCount"] != "3" || out["requestId"] != id || out["playerId"] != mailUserID {
		t.Fatal(out)
	}

	// 保留一张未消费的预览，确保软删后只读已完成回执，不能执行首次确认。
	pending := playerOpsAssert(t, a.bagOpsHandler(gmauth.PermBagClear, false, loop), request("{"+base+"}"), 200, code.OK)
	fresh := strings.Replace(clear, prev["previewId"].(string), pending["previewId"].(string), 1)
	fresh = strings.Replace(fresh, id, strings.Replace(id, "b62f", "c62f", 1), 1)
	if err := db.Model(&model.Player{}).Where("player_id = ?", mailUserID).Update("deleted_at", gtime.Now()).Error; err != nil {
		t.Fatal(err)
	}
	replayed := playerOpsAssert(t, h, request(confirm), 200, code.OK)
	if replayed["action"] != "move" || replayed["requestId"] != mailTestID {
		t.Fatal(replayed)
	}
	clearHandler := a.bagOpsHandler(gmauth.PermBagClear, true, loop)
	replayed = playerOpsAssert(t, clearHandler, request(clear), 200, code.OK)
	if replayed["removedItemCount"] != "3" || replayed["snapshotHash"] != out["snapshotHash"] {
		t.Fatal(replayed)
	}
	playerOpsAssert(t, h, request(strings.Replace(confirm, `"toSlot":3`, `"toSlot":4`, 1)), 409, code.GmOperationConflict)
	playerOpsAssert(t, clearHandler, request(fresh), 409, code.GmPreviewMismatch)
	playerOpsAssert(t, a.bagOpsHandler(gmauth.PermBagClear, false, loop), request("{"+base+"}"), 404, code.GmTargetNotFound)
	// 在 HTTP 检查与 game 执行之间禁用管理员，历史回执也必须受事务内复核约束。
	disable := func(domain, method string, in proto.Message) (*cproto.Response, error) {
		if err := db.Model(&model.GMUser{}).Where("id = ?", mailUserID).Update("disabled", true).Error; err != nil {
			t.Fatal(err)
		}
		return loop(domain, method, in)
	}
	playerOpsAssert(t, a.bagOpsHandler(gmauth.PermBagMove, true, disable), request(confirm), 403, code.GmForbidden)
	for _, q := range []struct {
		query string
		want  int64
	}{
		{"SELECT COUNT(*) FROM gm_ops_receipts", 2},
		{"SELECT COUNT(*) FROM gm_ops_previews WHERE status='pending'", 1},
		{"SELECT COUNT(*) FROM gm_ops_logs WHERE action IN ('player.bag.clear','player.bag.move')", 2},
	} {
		if err := db.Raw(q.query).Scan(&n).Error; err != nil || n != q.want {
			t.Fatal(q.query, n, err)
		}
	}
}

// TestGMBagLateReply 让真实子 Actor 在提交后的缓存 DEL 处晚于 GM 超时，
// 再向同一个 UID 查原单并发起新预览，证明迟到回复没有阻塞邮箱或串入下个请求。
func TestGMBagLateReply(t *testing.T) {
	_, db := mailTestApp(t)
	redis := persistence.UseRedisForTest(t)
	if err := gcruntime.SeedDemoItems(context.Background(), db); err != nil {
		t.Fatal(err)
	}
	for _, row := range []any{&model.Account{UID: 51, Nickname: "test"}, &model.Player{PlayerID: 7, UID: 51, Name: "甲"},
		&model.InventoryItem{PlayerID: 7, BagType: 2, Slot: 0, ItemID: 1001, Count: 3}} {
		if err := db.Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}
	loop := bagActorLoop(t)
	access := &pb.GmOpsAccess{UserId: 9007199254740993, Username: "alice", Role: "admin", TargetId: testTarget, Route: "cherry-test.remote.game.10001"}
	req := &pb.GmBagOpsRequest{Access: access, PlayerId: 7, BagType: 2, FromSlot: proto.Int32(0), ToSlot: proto.Int32(3)}
	call := func(method string, want int32) *pb.GmBagOpsResponse {
		t.Helper()
		r, err := loop("bag", method, req)
		if err != nil || r == nil || r.Code != want {
			t.Fatal(method, r, err)
		}
		var out pb.GmBagOpsResponse
		if err := proto.Unmarshal(r.Data, &out); err != nil {
			t.Fatal(err)
		}
		return &out
	}
	req.PreviewId = call("movePreview", code.OK).PreviewId
	req.RequestId = mailTestID
	req.ConfirmText = persistence.GMBagMovePhrase
	key := persistence.KeyPrefix() + ":bag:player:7:2"
	if err := redis.Set(key, "old"); err != nil {
		t.Fatal(err)
	}
	hit, release := make(chan struct{}, 1), make(chan struct{})
	redis.Server().SetPreHook(func(_ *server.Peer, cmd string, args ...string) bool {
		if strings.EqualFold(cmd, "del") && len(args) == 1 && args[0] == key {
			select {
			case hit <- struct{}{}:
			default:
			}
			select {
			case <-release:
			case <-time.After(5 * time.Second):
			}
		}
		return false
	})
	func() {
		defer close(release)
		call("moveConfirm", code.GmOperationPending)
		select {
		case <-hit:
		default:
			t.Fatal("未命中提交后 DEL")
		}
		var n int64
		if err := db.Model(&model.GMOpsReceipt{}).Where("request_id=?", mailTestID).Count(&n).Error; err != nil || n != 1 {
			t.Fatal(n, err)
		}
	}()
	if out := call("moveConfirm", code.OK); out.RequestId != mailTestID || out.Action != "move" || redis.Exists(key) {
		t.Fatal("原单未恢复", out)
	}
	req = &pb.GmBagOpsRequest{Access: access, PlayerId: 7, BagType: 2}
	if out := call("clearPreview", code.OK); out.ConfirmName != "甲" || out.PreviewId == "" || out.RequestId != "" {
		t.Fatal("后续请求收到错误回复", out)
	}
}
