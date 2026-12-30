package gmapp

import (
	"net/http"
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

// renewOpsSession 模拟重新登录，版本由用例指定，不能从当前库反查后替换在途凭据。
func renewOpsSession(t *testing.T, version int64) {
	t.Helper()
	s := persistence.GMSession{UserID: 9007199254740993, Username: "alice", Role: "admin", SessionVersion: version}
	if err := persistence.PutGMSession("alice", s, time.Minute); err != nil {
		t.Fatal(err)
	}
}

// TestOpsInFlight 让另一管理员在 HTTP 放行后、game 收到请求前使会话失效。随后用新会话核对原单。
func TestOpsInFlight(t *testing.T) {
	for _, op := range []string{"rename", "switch"} {
		t.Run(op, func(t *testing.T) {
			app, db := mailTestApp(t)
			persistence.UseOpsSwitchKeysForTest(t, "spring")
			root := persistence.GMSession{UserID: 3, Username: "root", Role: "admin"}
			name := "原名"
			for _, row := range []any{&model.GMUser{ID: root.UserID, Username: root.Username, Role: root.Role},
				&model.Account{UID: 9, Nickname: "tester"}, &model.Player{PlayerID: 7, UID: 9, Name: name, ActiveName: &name}} {
				if err := db.Create(row).Error; err != nil {
					t.Fatal(err)
				}
			}
			stale := true
			path, body := "/", `{"playerId":"7","newName":"新名","reason":"修订","requestId":"`+mailTestID+`"}`
			loop := playerOpsLoop(t)
			if op == "switch" {
				path, body, loop = switchPath, switchBody, switchLoop
			}
			rpc := func(domain, method string, in proto.Message) (*cproto.Response, error) {
				access := in.(interface{ GetAccess() *pb.GmOpsAccess }).GetAccess()
				if access.SessionVersion == nil || stale && access.GetSessionVersion() != 0 || !stale && access.GetSessionVersion() != 1 {
					t.Fatal("转发未绑定原始签发版本")
				}
				if stale {
					const uid = 9007199254740993
					if op == "rename" {
						if err := persistence.SetGMUserPasswordAs(t.Context(), root, uid, "test-ops-password", "换密"); err != nil {
							t.Fatal(err)
						}
					} else {
						for _, disabled := range []bool{true, false} {
							if err := persistence.SetGMUserDisabledAs(t.Context(), root, uid, disabled, "轮岗"); err != nil {
								t.Fatal(err)
							}
						}
					}
				}
				return loop(domain, method, in)
			}
			mux := http.NewServeMux()
			app.registerOpsSwitchRoutes(mux, rpc)
			mux.HandleFunc("/", app.playerOpsHandler(playerRenameOp, rpc))
			req := playerOpsRequest(path, body)
			req.Header.Set("X-GM-Session-Version", "1")
			playerOpsAssert(t, mux, req, 403, code.GmForbidden)
			var n int64
			for _, q := range []string{"SELECT COUNT(*) FROM gm_ops_receipts", "SELECT COUNT(*) FROM gm_ops_logs WHERE operator='alice' AND result_code=0", "SELECT COUNT(*) FROM ops_switches", "SELECT COUNT(*) FROM players WHERE name='新名'"} {
				if err := db.Raw(q).Scan(&n).Error; err != nil || n != 0 {
					t.Fatal(q, n, err)
				}
			}
			stale = false
			renewOpsSession(t, 1)
			for range 2 {
				playerOpsAssert(t, mux, playerOpsRequest(path, body), 200, code.OK)
			}
			if err := db.Model(&model.GMOpsReceipt{}).Count(&n).Error; err != nil || n != 1 {
				t.Fatal(n, err)
			}
		})
	}
}

// TestSwitchReadBinding 只读 GM 不传目标头，伪造头也不得替换服务端绑定，转发后改密则不得返回数据。
func TestSwitchReadBinding(t *testing.T) {
	app, _ := mailTestApp(t)
	persistence.UseOpsSwitchKeysForTest(t, "spring")
	mux := http.NewServeMux()
	app.registerOpsSwitchRoutes(mux, func(domain, method string, in proto.Message) (*cproto.Response, error) {
		if in.(interface{ GetAccess() *pb.GmOpsAccess }).GetAccess().TargetId != testTarget {
			t.Fatal("未使用本机目标")
		}
		if method == "switchGet" {
			if err := persistence.SetGMUserPassword(2, "test-ops-password"); err != nil {
				t.Fatal(err)
			}
		}
		return switchLoop(domain, method, in)
	})
	checkSwitchHTTP(t, mux, switchHTTP("POST", switchPath, "alice", switchBody), 200, code.OK)
	r := switchHTTP("GET", switchRoot, "bob", "")
	r.Header.Set("X-GM-Target", strings.Repeat("e", 64))
	checkSwitchHTTP(t, mux, r, 200, code.OK)
	result := checkSwitchHTTP(t, mux, switchHTTP("GET", switchPath, "bob", ""), 403, code.GmForbidden)
	if len(result) != 2 {
		t.Fatal("拒绝响应含额外字段")
	}
}
