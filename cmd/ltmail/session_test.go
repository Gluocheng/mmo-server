package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// TestParallelUnconfirmed 让一批写请求都到达回环桩，再主动断开两条连接，另给一份坏回执。
// 以桩实际收到的请求号核对每个序号，不能换号重发、只报首错，或带出正文和凭证。
func TestParallelUnconfirmed(t *testing.T) {
	const n = 4
	const cookie, title = "fixture-session-only", "fixture-private-title"
	target := strings.Repeat("a", 64)
	var mu sync.Mutex
	var ids [n]string
	var writes int
	ready := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if c, e := r.Cookie("gm_session"); e != nil || c.Value != cookie {
			t.Error("未使用测试会话")
		}
		switch r.Method + " " + r.URL.Path {
		case "GET /gm/mail/context":
			fmt.Fprintf(w, `{"code":0,"userId":"2","username":"tester","role":"admin","environment":"test","remoteSubject":"test-route","targetId":"%s","maxItems":10}`, target)
		case "GET /gm/player":
			fmt.Fprintf(w, `{"code":0,"targetId":"%s","list":[{"playerId":%q,"name":"tester","deleted":false}]}`, target, r.URL.Query().Get("playerId"))
		case "POST /gm/mail/send":
			var b struct{ PlayerID, RequestID, Content, Title string }
			if json.NewDecoder(r.Body).Decode(&b) != nil || b.Title != title || b.Content == "" || !strings.HasPrefix(b.RequestID, target+":") {
				t.Error("发信参数错误")
				return
			}
			player, e := strconv.Atoi(b.PlayerID)
			i := player - 100
			if e != nil || i < 0 || i >= n {
				t.Error("收件人不符")
				return
			}
			mu.Lock()
			writes++
			if ids[i] != "" {
				t.Error("丢失回执后重复提交")
			}
			ids[i] = b.RequestID
			if writes == n {
				close(ready)
			}
			mu.Unlock()
			select {
			case <-ready:
			case <-r.Context().Done():
				return
			}
			switch i {
			case 0, 3:
				panic(http.ErrAbortHandler)
			case 1:
				fmt.Fprint(w, `{"code":0,"mailId":"1","playerMailId":"2"}`)
			case 2:
				fmt.Fprint(w, cookie, b.Content, b.Title)
			}
		default:
			t.Error("意外请求")
		}
	}))
	defer server.Close()
	s := gmSession{gmTarget: gmTarget{GM: server.URL, Username: "tester", UserID: "2", Environment: "test", RemoteSubject: "test-route", TargetID: target},
		client: server.Client(), cookie: &http.Cookie{Name: "gm_session", Value: cookie}}
	s.client.Timeout = 5 * time.Second
	err := parallel("造数", n, 0, func(i int) error {
		_, e := s.send(int64(100+i), title, 0)
		return e
	})
	mu.Lock()
	defer mu.Unlock()
	if err == nil || writes != n {
		t.Fatal("未拒绝未确认批次或写请求数量错误")
	}
	report := err.Error()
	if strings.Contains(report, cookie) || strings.Contains(report, title) || strings.Contains(report, "压测") {
		t.Fatal("对账结果泄漏凭证或正文")
	}
	lines := strings.Split(report, "\n")
	if len(lines) != 3 || strings.Contains(report, ids[1]) {
		t.Fatal("未逐笔保留失败请求，或将成功请求列入未决清单")
	}
	for j, i := range []int{0, 2, 3} {
		if ids[i] == "" || strings.Count(report, ids[i]) != 1 || !strings.HasPrefix(lines[j], fmt.Sprintf("造数[%d]: requestId=%s", i, ids[i])) {
			t.Fatalf("未能按原序号和原请求号核对第 %d 笔", i)
		}
	}
}

// TestGM 只使用随机回环桩，覆盖全链路身份、目标、范围、回执和脱敏校验。
func TestGM(t *testing.T) {
	for _, scenario := range []string{"ok", "targetPin", "endpoint", "redirect", "offline", "route", "role", "cookie", "userId", "changed", "deleted", "playerTarget", "missingReceipt", "rejected", "jobTarget", "jobCount", "jobFailed", "paused", "badJSON"} {
		t.Run(scenario, func(t *testing.T) { checkGM(t, scenario) })
	}
}

// checkGM 按场景改变一处响应，确认失败发生的阶段及实际写请求次数。
func checkGM(t *testing.T, scenario string) {
	const user = "load-admin"
	const id = "9007199254740993"
	const route = "cherry-isolated.remote.game.10001"
	const secret = "fake-password-do-not-log"
	const session = "fake-session-do-not-log"
	target := strings.Repeat("b", 64)
	var reads, writes, logins, logouts, jobs atomic.Int32
	var seen sync.Map
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-GM-Token") != "" || r.Header.Get("Authorization") != "" {
			t.Error("夹带令牌")
		}
		if r.URL.Path != "/gm/health" && r.URL.Path != "/gm/auth/login" {
			c, e := r.Cookie("gm_session")
			if e != nil || c.Value != session {
				t.Error("缺少本轮会话")
			}
		}
		m := map[string]any{"code": 0}
		switch r.Method + " " + r.RequestURI {
		case "GET /gm/health":
			if scenario == "redirect" {
				http.Redirect(w, r, "/redirect", 307)
				return
			}
			m["natsConnected"] = scenario != "offline"
			m["remoteSubject"] = route
			if scenario == "route" {
				m["remoteSubject"] = "other"
			}
		case "POST /gm/auth/login":
			logins.Add(1)
			var v struct{ Username, Password string }
			if json.NewDecoder(r.Body).Decode(&v) != nil || v.Username != user || v.Password != secret {
				t.Error("压测专用登录信息错误")
			}
			if scenario != "cookie" {
				http.SetCookie(w, &http.Cookie{Name: "gm_session", Value: session, HttpOnly: true, Path: "/"})
			}
			m["username"], m["role"] = user, "admin"
			if scenario == "role" {
				m["role"] = "operator"
			}
		case "GET /gm/mail/context":
			n := reads.Add(1)
			m["userId"], m["username"], m["role"], m["environment"] = id, user, "admin", "isolated"
			m["remoteSubject"], m["targetId"], m["maxItems"] = route, target, 10
			if scenario == "userId" {
				m["userId"] = "9007199254740992"
			}
			if scenario == "changed" && n > 1 {
				m["targetId"] = strings.Repeat("c", 64)
			}
		case "GET /gm/player?playerId=" + id:
			m["targetId"] = target
			if scenario == "playerTarget" {
				m["targetId"] = "other"
			}
			m["list"] = []map[string]any{{"playerId": id, "name": "tester", "deleted": scenario == "deleted"}}
		case "POST /gm/mail/send", "POST /gm/mail/send-all":
			writes.Add(1)
			if r.Header.Get("X-GM-Mail-User-Id") != id || r.Header.Get("X-GM-Mail-Route") != route || r.Header.Get("X-GM-Mail-Target") != target {
				t.Error("预览身份或目标头缺失")
			}
			var body struct {
				PlayerID  *string
				RequestID string
			}
			if json.NewDecoder(r.Body).Decode(&body) != nil || !regexp.MustCompile("^"+target+`:[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`).MatchString(body.RequestID) {
				t.Error("请求号缺失、重复或格式错误")
			}
			if _, duplicate := seen.LoadOrStore(body.RequestID, true); duplicate {
				t.Error("不同造数请求的业务号重复")
			}
			m["mailId"] = "9"
			if r.URL.Path == "/gm/mail/send" {
				if body.PlayerID == nil || *body.PlayerID != id {
					t.Error("角色号精度或范围错误")
				}
				m["playerMailId"] = id
			} else {
				if body.PlayerID != nil {
					t.Error("全服请求不得附带角色")
				}
				m["jobId"] = id
			}
			switch scenario {
			case "missingReceipt":
				delete(m, "mailId")
			case "badJSON":
				fmt.Fprint(w, secret+session)
				return
			case "rejected":
				m["code"] = 40075
				m["message"] = secret + session
			}
		case "GET /gm/mail/job?jobId=" + id:
			jobs.Add(1)
			m["jobId"], m["mailId"], m["targetId"] = id, "9", target
			m["total"], m["success"], m["failed"], m["status"] = "10000", "10000", "0", "completed"
			m["lastError"] = secret + session
			switch scenario {
			case "jobTarget":
				m["targetId"] = "other"
			case "jobCount":
				m["total"] = "9999"
				m["success"] = "9999"
			case "jobFailed":
				m["failed"] = "1"
			case "paused":
				m["status"] = "paused"
			}
		case "POST /gm/auth/logout":
			logouts.Add(1)
		default:
			t.Error("意外请求")
		}
		_ = json.NewEncoder(w).Encode(m)
	}))
	defer endpoint.Close()
	preset := map[string]string{"gm": endpoint.URL, "gateway": "127.0.0.1:12345", "username": user, "password": secret, "environment": "isolated", "userId": id, "remoteSubject": route, "targetId": target}
	if scenario == "targetPin" {
		preset["targetId"] = ""
	}
	url := endpoint.URL
	if scenario == "endpoint" {
		url += "/other"
	}
	data, _ := json.Marshal(preset)
	path := filepath.Join(t.TempDir(), "load.json")
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	s, err := openGM(path, url, preset["gateway"])
	if err == nil {
		if _, e := s.send(0, "not-all", 0); e == nil {
			t.Error("零编号被当成全服")
		}
		var got int64
		got, err = s.send(9007199254740993, "personal", material)
		if err == nil && got != 9007199254740993 {
			t.Error("收件号精度丢失")
		}
		if err == nil {
			err = s.broadcast("all", 0, 10000)
		}
		if e := s.logout(); e != nil {
			t.Fatal("会话清理失败")
		}
	}
	if (err == nil) != (scenario == "ok") {
		t.Fatal("放行或拒绝结果错误")
	}
	if err != nil && (strings.Contains(err.Error(), secret) || strings.Contains(err.Error(), session)) {
		t.Fatal("错误文本泄密")
	}
	var wantWrites, wantJobs int32
	switch scenario {
	case "ok", "jobTarget", "jobFailed", "jobCount", "paused":
		wantWrites, wantJobs = 2, 1
	case "badJSON", "missingReceipt", "rejected":
		wantWrites = 1
	}
	if writes.Load() != wantWrites || jobs.Load() != wantJobs {
		t.Fatal("请求阶段或重试次数错误")
	}
	if scenario != "cookie" && logins.Load() != logouts.Load() {
		t.Fatal("未清理具名会话")
	}
	switch scenario {
	case "targetPin", "endpoint", "redirect", "offline", "route":
		if logins.Load() != 0 {
			t.Fatal("预检失败仍发送登录请求")
		}
	}
}
