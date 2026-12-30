package gmapp

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/example/mmo-server/internal/code"
	"github.com/example/mmo-server/internal/gmauth"
	"github.com/example/mmo-server/internal/persistence"
	"github.com/example/mmo-server/internal/persistence/model"
)

// TestPermissionTemplateMatrix 验证开发种子、目录、管理员与共享令牌权限边界，防止新增权限被误授予。
func TestPermissionTemplateMatrix(t *testing.T) {
	persistence.UseMemoryDBForTest(t)
	token := []string{PermAuthMe, PermConfigRead, PermConfigReload, PermAccountRead, PermPlayerRead, PermBagRead, PermWorldOnline,
		PermTimeRead, PermTimeWrite, PermMaintenanceRead, PermMaintenanceWrite, PermBagGrant, PermBagDeduct, PermPlayerKick, PermAccountBan,
		PermAccountUnban, PermAccountMute, PermAccountUnmute, PermWorldNotice, PermAuditRead, PermMailRead}
	operator := append(slices.Clone(token), PermMailContext, PermMailSend, PermAccountDevices, PermSwitchRead)
	slices.Sort(operator)
	slices.Sort(token)
	if !slices.Equal(token, gmauth.TokenPermissions()) || !slices.Equal(operator, gmauth.OperatorDefaultPermissions()) {
		t.Fatal("令牌或运营初始权限变化")
	}
	var ids []string
	for _, p := range gmauth.Catalog() {
		if p.Name == "" || p.Group == "" || p.Description == "" || !gmauth.IsValid(p.ID) {
			t.Fatalf("目录项无效 %+v", p)
		}
		ids = append(ids, p.ID)
	}
	slices.Sort(ids)
	if !slices.Equal(ids, gmauth.All()) || len(gmauth.PermissionSet(ids)) != len(ids) {
		t.Fatal("权限目录不完整或存在重复项")
	}
	for role, want := range map[string][]string{gmauth.AdminRole: ids, gmauth.OperatorRole: operator, "absent": {}} {
		got, err := persistence.LoadGMRolePermissions(t.Context(), role)
		if err != nil || !slices.Equal(sortedPermissions(got), want) {
			t.Errorf("%s 权限=%v err=%v", role, got, err)
		}
	}
}

// TestStrictSessionRevokesDisabledAndChangedAccounts 旧 Cookie 在账号禁用、删除、改名或改角色后立即失效。
func TestStrictSessionRevokesDisabledAndChangedAccounts(t *testing.T) {
	for _, who := range []string{"disabled", "deleted", "renamed", "role-changed"} {
		t.Run(who, func(t *testing.T) {
			_, db := mailTestApp(t)
			if who == "role-changed" {
				// bob 原为 operator，改成 admin 后会话角色不一致，仍须拒绝。
				if err := db.Model(&model.GMUser{}).Where("id = ?", 2).Update("role", persistence.GMRoleAdmin).Error; err != nil {
					t.Fatal(err)
				}
			} else {
				q := db.Model(&model.GMUser{}).Where("id = ?", 2)
				switch who {
				case "disabled":
					if err := q.Update("disabled", true).Error; err != nil {
						t.Fatal(err)
					}
				case "deleted":
					if err := db.Delete(&model.GMUser{}, 2).Error; err != nil {
						t.Fatal(err)
					}
				case "renamed":
					if err := q.Update("username", "BOB2").Error; err != nil {
						t.Fatal(err)
					}
				}
			}
			for _, path := range []string{"/gm/auth/me", "/gm/account?uid=1", "/gm/ops/logs", "/gm/bag/grant"} {
				var r *http.Request
				if path == "/gm/bag/grant" {
					r = httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{"playerId":1,"itemId":1}`))
					r.Header.Set("Content-Type", "application/json")
				} else {
					r = httptest.NewRequest(http.MethodGet, path, nil)
				}
				r.AddCookie(&http.Cookie{Name: gmSessionCookie, Value: "bob"})
				w := httptest.NewRecorder()
				testMux("machine").ServeHTTP(w, r)
				if w.Code != http.StatusUnauthorized {
					t.Fatalf("%s %s status=%d body=%s", who, path, w.Code, w.Body.String())
				}
				var rsp errorRsp
				if json.Unmarshal(w.Body.Bytes(), &rsp) != nil || rsp.Code != code.GmUnauthorized {
					t.Fatalf("%s 响应码异常 %s", who, w.Body.String())
				}
			}
		})
	}
}

// TestStrictCredentialMixAndTokenBoundaries 混带、重复凭据拒绝；令牌不获得新写权限。
func TestStrictCredentialMixAndTokenBoundaries(t *testing.T) {
	mux := testMux("machine")
	// 无 Cookie 的共享令牌可继续访问旧只读接口。
	okReq := httptest.NewRequest(http.MethodGet, "/gm/account?uid=1", nil)
	okReq.Header.Set("X-GM-Token", "machine")
	okRec := httptest.NewRecorder()
	mux.ServeHTTP(okRec, okReq)
	if okRec.Code != http.StatusServiceUnavailable { // 无数据库/NATS 时进入业务失败，但已通过鉴权
		t.Fatalf("token legacy status=%d body=%s", okRec.Code, okRec.Body.String())
	}
	// 重复令牌头与混带 Cookie 均拒绝。
	dup := httptest.NewRequest(http.MethodGet, "/gm/account?uid=1", nil)
	dup.Header.Add("X-GM-Token", "machine")
	dup.Header.Add("Authorization", "Bearer machine")
	dupRec := httptest.NewRecorder()
	mux.ServeHTTP(dupRec, dup)
	if dupRec.Code != http.StatusForbidden {
		t.Fatalf("duplicate creds status=%d", dupRec.Code)
	}
	// V1.0 新权限点不在令牌集合内，必须拒绝。
	req := httptest.NewRequest(http.MethodGet, "/gm/permissions", nil)
	req.Header.Set("X-GM-Token", "machine")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("token 不应获得新权限: status=%d body=%s", rec.Code, rec.Body.String())
	}
}

// TestMeReturnsPermissions 具名会话的 /gm/auth/me 返回权限列表，且每次重新按库内账号计算。
func TestMeReturnsPermissions(t *testing.T) {
	db := persistence.UseMemoryDBForTest(t)
	for _, u := range []model.GMUser{{ID: 11, Username: "adm", Role: persistence.GMRoleAdmin}, {ID: 12, Username: "opr", Role: persistence.GMRoleOperator}} {
		if err := db.Create(&u).Error; err != nil {
			t.Fatal(err)
		}
		if err := persistence.PutGMSession(u.Username, persistence.GMSession{UserID: u.ID, Username: u.Username, Role: u.Role}, time.Minute); err != nil {
			t.Fatal(err)
		}
	}
	mux := testMux("machine")
	for _, tc := range []struct {
		cookie string
		want   string
	}{
		{"adm", PermGiftCodeExport}, {"opr", PermAccountDevices},
	} {
		r := httptest.NewRequest(http.MethodGet, "/gm/auth/me", nil)
		r.AddCookie(&http.Cookie{Name: gmSessionCookie, Value: tc.cookie})
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), tc.want) {
			t.Fatalf("%s me=%d body=%s", tc.cookie, w.Code, w.Body.String())
		}
	}
	// 旧令牌无新权限已在 TestStrictCredentialMixAndTokenBoundaries 覆盖。
	// operator 不能访问管理员接口 /gm/users。
	deny := httptest.NewRequest(http.MethodGet, "/gm/users", nil)
	deny.AddCookie(&http.Cookie{Name: gmSessionCookie, Value: "opr"})
	dw := httptest.NewRecorder()
	mux.ServeHTTP(dw, deny)
	if dw.Code != http.StatusForbidden {
		t.Fatalf("operator 应被权限拒绝: %d %s", dw.Code, dw.Body.String())
	}
	// 禁用后同一 Cookie 立即 401，me 也不再返回权限。
	if err := db.Model(&model.GMUser{}).Where("id = ?", 12).Update("disabled", true).Error; err != nil {
		t.Fatal(err)
	}
	after := httptest.NewRequest(http.MethodGet, "/gm/auth/me", nil)
	after.AddCookie(&http.Cookie{Name: gmSessionCookie, Value: "opr"})
	ar := httptest.NewRecorder()
	mux.ServeHTTP(ar, after)
	if ar.Code != http.StatusUnauthorized {
		t.Fatalf("禁用后 me 应 401: %d %s", ar.Code, ar.Body.String())
	}
}
