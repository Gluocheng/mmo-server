package gmapp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	cproto "github.com/cherry-game/cherry/net/proto"
	gcruntime "github.com/example/mmo-server/gameconfig/pkg/runtime"
	"github.com/example/mmo-server/internal/code"
	"github.com/example/mmo-server/internal/gmauth"
	"github.com/example/mmo-server/internal/persistence"
	"github.com/example/mmo-server/internal/persistence/model"
	pb "github.com/example/mmo-server/internal/protocol"
	"google.golang.org/protobuf/proto"
)

const giftRoot = "/gm/giftcode/batches"
const giftCreateBody = `{"requestId":"gm:1191a4cb-89b8-4feb-85e1-000000000001","name":"测试","items":[{"itemId":1001,"count":3}],"count":3}`
const giftDisableBody = `{"requestId":"gm:1191a4cb-89b8-4feb-85e1-000000000002","reason":"停用"}`

// giftRPC 经真实 Protobuf 编解码调用数据库事务，避免连接外部节点。
func giftRPC(domain, method string, in proto.Message) (*cproto.Response, error) {
	if domain != "giftcode" {
		return nil, errors.New("domain")
	}
	data, err := proto.Marshal(in)
	if err != nil {
		return nil, err
	}
	req := in.ProtoReflect().Type().New().Interface()
	if err := proto.Unmarshal(data, req); err != nil {
		return nil, err
	}
	ctx := context.Background()
	var out proto.Message
	var c int32
	switch method {
	case "create":
		out, c = persistence.GMCreateGiftCodes(ctx, "isolated", req.(*pb.GmGiftCodeCreateRequest))
	case "batches":
		out, c = persistence.GMListGiftBatches(ctx, "isolated", req.(*pb.GmGiftCodeBatchListRequest))
	case "codes":
		out, c = persistence.GMListGiftCodes(ctx, "isolated", req.(*pb.GmGiftCodeListRequest))
	case "export":
		out, c = persistence.GMExportGiftCodes(ctx, "isolated", req.(*pb.GmGiftCodeExportRequest))
	case "disable":
		out, c = persistence.GMDisableGiftBatch(ctx, "isolated", req.(*pb.GmGiftCodeDisableRequest))
	default:
		return nil, errors.New("method")
	}
	data, err = proto.Marshal(out)
	return &cproto.Response{Code: c, Data: data}, err
}

// giftGet 查询和独立导出均无写操作头。
func giftGet(path, who string) *http.Request {
	r := httptest.NewRequest("GET", path, nil)
	r.AddCookie(&http.Cookie{Name: gmSessionCookie, Value: who})
	return r
}

// TestGMGiftHTTP 真实路由、会话版本、分页、精确编号、掩码与单独导出授权。
func TestGMGiftHTTP(t *testing.T) {
	app, db := mailTestApp(t)
	// 加载与兑换一致的运行配表，1001 每格 99 件，所在背包 32 格。
	if err := gcruntime.SeedDemoItems(t.Context(), db); err != nil {
		t.Fatal(err)
	}
	for _, row := range []any{
		&model.GMRole{Code: "export_only", Name: "仅导出"},
		&model.GMRolePermission{RoleCode: "export_only", Perm: gmauth.PermGiftCodeExport},
		&model.GMUser{ID: 7, Role: "export_only", Username: "exporter", SessionVersion: 7},
		&model.GMRole{Code: "manage_only", Name: "仅管理"},
		&model.GMRolePermission{RoleCode: "manage_only", Perm: gmauth.PermGiftCodeManage},
		&model.GMUser{ID: 8, Role: "manage_only", Username: "manager", SessionVersion: 8},
	} {
		if err := db.Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}
	for _, s := range []persistence.GMSession{{UserID: 7, Username: "exporter", Role: "export_only", SessionVersion: 7}, {UserID: 8, Username: "manager", Role: "manage_only", SessionVersion: 8}} {
		if err := persistence.PutGMSession(s.Username, s, time.Minute); err != nil {
			t.Fatal(err)
		}
	}
	for _, table := range []string{"gift_code_batches", "gift_codes"} {
		if err := db.Exec("INSERT INTO sqlite_sequence(name,seq) VALUES(?,9007199254740992)", table).Error; err != nil {
			t.Fatal(err)
		}
	}
	mux := http.NewServeMux()
	app.registerGiftCodeRoutes(mux, giftRPC)
	post := func(path, body string) *http.Request {
		r := playerOpsRequest(path, body)
		r.Header.Set("Cookie", gmSessionCookie+"=manager")
		r.Header.Set("X-GM-User-Id", "8")
		return r
	}
	// 超容量返回 40030，拒绝后允许修正奖励并使用原操作号。
	over := strings.Replace(giftCreateBody, `"count":3`, `"count":3169`, 1)
	playerOpsAssert(t, mux, post(giftRoot, over), 400, code.GmBadRequest)
	res := playerOpsAssert(t, mux, post(giftRoot, giftCreateBody), 200, code.OK)
	if res["batchId"] != mailUserID || res["count"] != float64(3) {
		t.Fatal("创建编号或数量异常")
	}
	first := res["codes"].([]any)[0].(map[string]any)
	plain := first["code"].(string)
	if first["codeId"] != mailUserID || !giftPlain.MatchString(plain) {
		t.Fatal("码格式或编号错误")
	}
	path := giftRoot + "/" + mailUserID
	codes := "/gm/giftcode/codes?batchId=" + mailUserID
	for _, url := range []string{giftRoot, codes} {
		playerOpsAssert(t, mux, giftGet(url, "exporter"), 403, code.GmForbidden)
	}
	playerOpsAssert(t, mux, giftGet(path+"/export", "manager"), 403, code.GmForbidden)
	playerOpsAssert(t, mux, playerOpsRequest(giftRoot, giftCreateBody), 409, code.GmOperationConflict)
	exported := playerOpsAssert(t, mux, giftGet(path+"/export", "exporter"), 200, code.OK)
	if exported["batchId"] != mailUserID || exported["codes"].([]any)[0].(map[string]any)["code"] != plain {
		t.Fatal("导出错误")
	}
	page := playerOpsAssert(t, mux, giftGet(codes+"&page=1&pageSize=2", "manager"), 200, code.OK)
	list := page["list"].([]any)
	raw, _ := json.Marshal(page)
	if len(list) != 2 || fmt.Sprint(page["total"]) != "3" || strings.Contains(string(raw), plain) {
		t.Fatal("分页或脱敏错误")
	}
	row := list[0].(map[string]any)
	if row["codeMasked"] != "GC-****"+plain[len(plain)-3:] || row["codeId"] != mailUserID || row["redeemedCount"] != float64(0) || row["maxRedemptions"] != float64(1) {
		t.Fatal("列表字段异常")
	}
	page = playerOpsAssert(t, mux, giftGet(codes+"&page=2&pageSize=2", "manager"), 200, code.OK)
	if len(page["list"].([]any)) != 1 {
		t.Fatal("翻页错误")
	}
	for range 2 {
		rsp := playerOpsAssert(t, mux, post(path+"/disable", giftDisableBody), 200, code.OK)
		if rsp["batchId"] != mailUserID || rsp["status"] != "disabled" {
			t.Fatal("停用错误")
		}
	}
	page = playerOpsAssert(t, mux, giftGet(giftRoot, "manager"), 200, code.OK)
	batch := page["list"].([]any)[0].(map[string]any)
	if batch["id"] != mailUserID || batch["status"] != "disabled" || batch["count"] != float64(3) || batch["createdBy"] != "manager" || fmt.Sprint(batch["startsAt"]) != "0" {
		t.Fatal("批次列表字段异常")
	}
	var logs []model.GMOpLog
	if err := db.Find(&logs).Error; err != nil {
		t.Fatal(err)
	}
	for _, log := range logs {
		if strings.Contains(log.Detail, plain) {
			t.Fatal("明码进入审计")
		}
	}
	var n int64
	if db.Model(&model.GMOpLog{}).Where("action = ? AND operator = ?", persistence.GMGiftExport, "exporter").Count(&n).Error != nil || n != 1 {
		t.Fatal("缺少导出审计")
	}
}

// TestGMGiftHTTPReject 正文校验、混带凭据、越权及错误目标都在转发前拒绝。
func TestGMGiftHTTPReject(t *testing.T) {
	app, db := mailTestApp(t)
	mux := http.NewServeMux()
	app.registerGiftCodeRoutes(mux, func(string, string, proto.Message) (*cproto.Response, error) {
		t.Fatal("不应转发")
		return nil, nil
	})
	for _, field := range []string{`"access":null`, `"sessionVersion":1`, `"session_version":7`, `"count":2`, `"maxRedemptions":0`, `"maxRedemptions":2147483648`, `"startsAt":20,"endsAt":20`} {
		body := "{" + field + "," + giftCreateBody[1:]
		playerOpsAssert(t, mux, playerOpsRequest(giftRoot, body), 400, code.GmBadRequest)
	}
	for _, path := range []string{giftRoot + "?page=0", giftRoot + "?pageSize=101", giftRoot + "?page=1&page=1", giftRoot + "/01/export", "/gm/giftcode/codes?batchId=9223372036854775808", "/gm/giftcode/codes"} {
		playerOpsAssert(t, mux, giftGet(path, "alice"), 400, code.GmBadRequest)
	}
	for _, header := range []string{"X-GM-User-Id", "X-GM-Route", "X-GM-Target"} {
		for _, duplicate := range []bool{true, false} {
			req := playerOpsRequest(giftRoot, giftCreateBody)
			if duplicate {
				req.Header.Add(header, req.Header.Get(header))
			} else {
				req.Header.Del(header)
			}
			status, c := 409, code.GmOperationConflict
			if header == "X-GM-User-Id" {
				status, c = 403, code.GmForbidden
			}
			playerOpsAssert(t, mux, req, status, c)
		}
	}
	if err := db.Where("role_code = ? AND perm = ?", "operator", gmauth.PermGiftCodeManage).Delete(&model.GMRolePermission{}).Error; err != nil {
		t.Fatal(err)
	}
	r := playerOpsRequest(giftRoot, "secret")
	r.Header.Set("Cookie", gmSessionCookie+"=bob")
	r.Header.Set("X-GM-User-Id", strconv.Itoa(2))
	opsWithoutRead(t, mux, r, 403, code.GmForbidden)
	for _, mix := range []bool{true, false} {
		r = playerOpsRequest(giftRoot, giftCreateBody)
		r.Header.Set("X-GM-Token", "machine")
		if !mix {
			r.Header.Del("Cookie")
		}
		opsWithoutRead(t, mux, r, 403, code.GmForbidden)
	}
	var audit model.GMOpLog
	if db.Where("action=? AND operator=?", persistence.GMGiftCreate+".reject", "bob").First(&audit).Error != nil || strings.Contains(audit.Detail, "secret") {
		t.Fatal("拒绝审计不正确")
	}
}

// TestGMGiftHTTPFailure 真实注册入口无 NATS 时失败关闭，发送后结果未知不暴露错误详情。
func TestGMGiftHTTPFailure(t *testing.T) {
	a, _ := mailTestApp(t)
	real := http.NewServeMux()
	a.registerRoutes(real)
	playerOpsAssert(t, real, playerOpsRequest(giftRoot, giftCreateBody), 503, code.GmSessionUnavailable)
	playerOpsAssert(t, real, giftGet(giftRoot+"/1/export", "alice"), 503, code.GmSessionUnavailable)
	for _, err := range []error{errors.New("secret"), nil} {
		mux := http.NewServeMux()
		a.registerGiftCodeRoutes(mux, func(string, string, proto.Message) (*cproto.Response, error) {
			return &cproto.Response{Data: []byte("secret")}, err
		})
		playerOpsAssert(t, mux, playerOpsRequest(giftRoot, giftCreateBody), 409, code.GmOperationPending)
		playerOpsAssert(t, mux, giftGet(giftRoot, "alice"), 503, code.GmSessionUnavailable)
	}
}
