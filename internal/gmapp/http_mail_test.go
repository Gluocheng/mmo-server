package gmapp

import (
	"net/http/httptest"
	"strings"
	"testing"
)

// TestGMMailHTTP 校验所有路由鉴权、参数和方法；合法请求应到达未连接的 NATS。
func TestGMMailHTTP(t *testing.T) {
	mux := testMux("secret")
	const body = `{"requestId":"gm01","playerId":1,"title":"补偿","content":"请查收","items":[{"itemId":10,"count":1}]}`
	for _, tc := range []struct {
		method, path, body string
		want               int
	}{
		{"POST", "send", body, 503},
		{"POST", "send-all", strings.Replace(body, `"playerId":1`, `"playerId":0`, 1), 503},
		{"POST", "send-all", body, 400},
		{"POST", "send", "{}", 400},
		{"GET", "send", "", 405},
		{"POST", "resume", `{"jobId":"1","reason":"已修复","pauseVersion":"1","requestId":"r1"}`, 503},
		{"POST", "resume", `{"jobId":1,"reason":"已修复","requestId":"r1"}`, 400},
		{"POST", "resume", `{"jobId":1,"reason":"已修复","pauseVersion":1}`, 400},
		{"POST", "resume", `{"jobId":1,"reason":"已修复","pauseVersion":1,"requestId":"` + strings.Repeat("a", 129) + `"}`, 400},
		{"GET", "resume", "", 405},
		{"POST", "resume", `{"jobId":0,"pauseVersion":1,"requestId":"r1","reason":"已修复"}`, 400},
		{"POST", "resume", `{"jobId":1,"pauseVersion":1,"requestId":"r1","reason":"  "}`, 400},
		{"POST", "resume", `{"jobId":1,"pauseVersion":1,"requestId":"r1","reason":"` + strings.Repeat("长", 257) + `"}`, 400},
		{"GET", "job?jobId=1", "", 503},
		{"GET", "job", "", 400},
		{"GET", "claims?playerId=2&page=1&pageSize=20", "", 503},
		{"GET", "claims?playerId=-1", "", 400},
		{"GET", "list", "", 503},
		{"GET", "list?pageSize=101", "", 400},
		{"POST", "list", "", 405},
	} {
		for _, auth := range []bool{false, true} {
			r := httptest.NewRequest(tc.method, "/gm/mail/"+tc.path, strings.NewReader(tc.body))
			want := 401
			if auth {
				r.Header.Set("X-GM-Token", "secret")
				want = tc.want
			}
			w := httptest.NewRecorder()
			mux.ServeHTTP(w, r)
			if w.Code != want {
				t.Errorf("%s %s auth=%v: got %d want %d %s", tc.method, tc.path, auth, w.Code, want, w.Body.String())
			}
		}
	}
}
