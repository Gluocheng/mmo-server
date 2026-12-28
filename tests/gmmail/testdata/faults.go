package main

import (
	"encoding/json"

	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	cproto "github.com/cherry-game/cherry/net/proto"
	"github.com/nats-io/nats.go"
	"google.golang.org/protobuf/proto"
)

// sessionFault 只在本轮进程内 Redis 注入短暂故障。故障时不能注销会话或回退令牌，
// 恢复后须由同一 Cookie 正常读取，期间三写均不能修改业务表或新增拒绝审计。
func (h *mailLab) sessionFault(t *testing.T) {
	before := mailState(t, h.player)
	var logs int
	must(t, h.player.QueryRow("SELECT COUNT(*) FROM gm_ops_logs").Scan(&logs))
	checkSession := func() {
		t.Helper()
		h.call(t, h.admin, "auth/me", nil).ok(t)
		r := h.call(t, h.admin, "mail/context", nil).ok(t)
		if r.UserID != h.admin.id || r.TargetID != h.target {
			t.Fatal("原会话身份或目标不符")
		}
	}
	checkSession()
	func() {
		h.redis.SetError("ERR " + privateMarker)
		defer h.redis.SetError("")
		tokenUser, bearerUser := h.admin, h.admin
		tokenUser.token, bearerUser.bearer = true, true
		for _, u := range []mailUser{h.admin, tokenUser, bearerUser} {
			for _, path := range []string{"auth/me", "ops/logs", "mail/context", "mail/job?jobId=1", "mail/send", "mail/send-all", "mail/resume"} {
				code := 40001
				var b mailInput
				if op, ok := strings.CutPrefix(path, "mail/"); ok {
					code = 40076
					if op == "send" || op == "send-all" || op == "resume" {
						b = h.body(op)
					}
				}
				r := h.call(t, u, path, b)
				if r.http != 503 || r.code != code || r.setCookie {
					t.Fatalf("%s 会话故障应返回 503/%d 并保留原 Cookie，实际 %d/%d", path, code, r.http, r.code)
				}
			}
		}
	}()
	checkSession()
	compare(t, before, mailState(t, h.player))
	mailCount(t, h.player, logs, "SELECT COUNT(*) FROM gm_ops_logs")
}

// dropAck 用本轮回环代理截断真实 HTTP。转发时必须先收到服务端成功回执，再丢弃响应。
// 调用端只观察到连接断开，是否已提交由独立 SQL 查询判定。
func (h *mailLab) dropAck(t *testing.T, b mailInput, after bool) {
	t.Helper()
	done := make(chan bool, 1)
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ok := r.Method == "POST" && r.URL.Path == "/gm/mail/send-all"
		if ok && after {
			r.RequestURI = ""
			r.URL.Scheme, r.URL.Host, r.Host = "http", h.addr["gm-1"], h.addr["gm-1"]
			resp, e := h.client.Do(r)
			ok = e == nil
			if e == nil {
				var out mailResult
				ok = resp.StatusCode == 200 && json.NewDecoder(resp.Body).Decode(&out) == nil && out.Code != nil && *out.Code == 0 && out.JobID != "" && out.JobID != "0"
				resp.Body.Close()
			}
		}
		done <- ok
		panic(http.ErrAbortHandler)
	}))
	defer proxy.Close()
	local := *h.cluster
	local.addr = maps.Clone(h.addr)
	local.addr["gm-1"] = strings.TrimPrefix(proxy.URL, "http://")
	test := *h
	test.cluster = &local
	r := test.hit(h.admin, "mail/send-all", b)
	if r.err == nil || r.http != 0 {
		t.Fatal("未实际丢失回执")
	}
	select {
	case ok := <-done:
		if !ok {
			t.Fatal("未命中指定的 HTTP 截断点")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("回环代理未确认截断")
	}
}

// resume 实际竞争同一暂停版本，并让真实投递连续失败，再对比历史回执和当前任务。
func (h *mailLab) resume(t *testing.T) {
	d := h.player
	execSQL(t, d.DB, "CREATE TRIGGER reject_delivery BEFORE INSERT ON player_mails FOR EACH ROW SIGNAL SQLSTATE '45000' SET MESSAGE_TEXT='fixture-private-error'")
	defer execSQL(t, d.DB, "DROP TRIGGER reject_delivery")
	type attempt struct {
		u mailUser
		b mailInput
		r mailResult
	}
	results := make(chan attempt, 2)
	launch := make(chan struct{})
	for _, u := range []mailUser{h.admin, h.other} {
		b := h.body("resume")
		go func() { <-launch; results <- attempt{u, b, h.hit(u, "mail/resume", b)} }()
	}
	close(launch)
	good, bad := <-results, <-results
	if good.r.code != 0 {
		good, bad = bad, good
	}
	first := good.r.ok(t)
	bad.r.business(t, 40075)
	if first.Status != "pending" || first.JobID != "1" || first.PauseVersion != "1" {
		t.Fatal("首次恢复快照不符")
	}
	mailCount(t, d, 1, "SELECT COUNT(*) FROM gm_ops_logs WHERE operator=? AND action='mail.resume' AND result_code=0 AND LOCATE(?,detail)>0 AND LOCATE(?,detail)>0", good.u.name, good.b["requestId"], good.b["reason"])
	// 只提前本轮任务的退避到期点，不直接设置暂停状态、版本和失败次数。
	deadline := time.Now().Add(25 * time.Second)
	for {
		var status string
		must(t, d.QueryRow("SELECT status FROM mail_delivery_jobs WHERE id=1").Scan(&status))
		if status == "paused" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("未出现真实的第二轮暂停")
		}
		if status == "retrying" {
			execSQL(t, d.DB, "UPDATE mail_delivery_jobs SET updated_at=NOW()-INTERVAL 1 MINUTE WHERE id=1 AND status='retrying'")
		}
		time.Sleep(150 * time.Millisecond)
	}
	mailCount(t, d, 1, "SELECT COUNT(*) FROM mail_delivery_jobs WHERE id=1 AND pause_version=2 AND consecutive_failures=5 AND success=0")
	verify := func(status string) {
		t.Helper()
		retry := h.call(t, good.u, "mail/resume", good.b).ok(t)
		if retry.Status != first.Status || retry.JobID != first.JobID || retry.PauseVersion != first.PauseVersion || retry.MailID != first.MailID {
			t.Fatal("重放未复用历史成功回执")
		}
		actual := h.waitJob(t, "1", status)
		if actual.PauseVersion != "2" || actual.Success != "0" {
			t.Fatal("旧回执导致新一轮错误推进")
		}
	}
	verify("paused")
	h.call(t, good.u, "mail/resume", h.body("resume")).business(t, 40075)
	h.call(t, bad.u, "mail/resume", good.b).business(t, 40075)
	changed := maps.Clone(good.b)
	changed["reason"] = "另一原因"
	h.call(t, good.u, "mail/resume", changed).business(t, 40075)
	execSQL(t, d.DB, "UPDATE mails SET expire_at=NOW()-INTERVAL 1 DAY WHERE id=1")
	h.waitJob(t, "1", "expired")
	verify("expired")
	fresh := h.body("resume")
	fresh["pauseVersion"] = "2"
	h.call(t, good.u, "mail/resume", fresh).business(t, 40072)
	verify("expired")
	mailCount(t, d, 0, "SELECT COUNT(*) FROM player_mails WHERE mail_id=1")
	mailCount(t, d, 1, "SELECT COUNT(*) FROM mail_resume_receipts WHERE result_code=0")
	mailCount(t, d, 1, "SELECT COUNT(*) FROM gm_ops_logs WHERE action='mail.resume' AND result_code=0")
}

// switchDatabase 保留 GM、Cookie 和路由，将同节点 game 重启至本轮另一个已迁移的业务库。
// 两边都保留同一个用户编号和收件角色，避免因缺少用户或普通鉴权失败而误判目标检查。
func (h *mailLab) switchDatabase(t *testing.T) {
	next := h.migrated(t, "player", false)
	execSQL(t, next.DB, "INSERT INTO gm_users SELECT * FROM "+h.player.name+".gm_users")
	mailPlayer(t, next, 9007199254740993, false)
	execSQL(t, next.DB, "INSERT INTO mails(id,mail_type,sender,title,content,source,business_id,created_at) VALUES(1,'gm_all','测试','暂停','通知','gm','initial',NOW(3))")
	execSQL(t, next.DB, "INSERT INTO mail_delivery_jobs(id,mail_id,status,pause_version,total,success,failed,retries,consecutive_failures,created_at,updated_at) VALUES(1,1,'paused',1,1,0,1,5,5,NOW(3),NOW(3))")
	execSQL(t, next.DB, "INSERT INTO mail_delivery_targets(job_id,player_id,uid) VALUES(1,9007199254740993,9007199254740993)")
	oldState, newState := mailState(t, h.player), mailState(t, next)
	h.p, h.pu["10001"] = next, mailAccount(t, next)
	group := []*process{h.game}
	h.restart(t, group)
	h.game = group[0]
	h.gmCall(t, "health")
	h.call(t, h.admin, "mail/context", nil).business(t, 40075)
	for _, op := range mailWrites {
		h.call(t, h.admin, "mail/"+op, h.body(op)).business(t, 40075)
	}
	compare(t, oldState, mailState(t, h.player))
	compare(t, newState, mailState(t, next))
}

// badReply 仅在本轮 game 已停止后，使用本轮 NATS 响应桩给真实 GM 注入缺失成功标记和非法载荷。
// 这验证 GM 拒绝异常回执，不能代替真实游戏服的成功用例。
func (h *mailLab) badReply(t *testing.T) {
	h.game.stop(t)
	for i, payload := range [][]byte{nil, {0xff, 0x80}} {
		raw, err := proto.Marshal(&cproto.Response{Data: payload})
		must(t, err)
		seen := make(chan error, 1)
		sub, err := h.nc.Subscribe(h.route, func(m *nats.Msg) { seen <- m.Respond(raw) })
		must(t, err)
		must(t, h.nc.FlushTimeout(2*time.Second))
		out := h.call(t, h.admin, "mail/list", nil)
		must(t, sub.Unsubscribe())
		select {
		case e := <-seen:
			must(t, e)
		case <-time.After(2 * time.Second):
			t.Fatal("未到达本轮故障响应器")
		}
		if out.http != 503 || out.code != 40076 || out.List != nil {
			t.Fatal("损坏的 NATS 响应未被拒绝", i)
		}
	}
}

// disconnect 保持 game 正常运行，只中断 GM 的独占回环连接。恢复后再做同路由
// context 核验，以其响应作为队列屏障，防止把重连时才生效的写入误判成零写。
func (h *mailLab) disconnect(t *testing.T) {
	d := h.player
	execSQL(t, d.DB, "INSERT INTO mails(id,mail_type,sender,title,content,source,business_id,created_at) VALUES(1000,'gm_all','测试','暂停','通知','gm','disconnect',NOW(3))")
	execSQL(t, d.DB, "INSERT INTO mail_delivery_jobs(id,mail_id,status,pause_version,total,success,failed,retries,consecutive_failures,created_at,updated_at) VALUES(1000,1000,'paused',1,1,0,1,5,5,NOW(3),NOW(3))")
	execSQL(t, d.DB, "INSERT INTO mail_delivery_targets(job_id,player_id,uid) VALUES(1000,20003,20003)")
	before := mailState(t, d)
	observer, e := h.nc.SubscribeSync(h.route)
	must(t, e)
	defer observer.Unsubscribe()
	must(t, h.nc.FlushTimeout(2*time.Second))
	wait := func(connected bool) {
		t.Helper()
		deadline := time.Now().Add(15 * time.Second)
		for {
			health := h.call(t, mailUser{}, "health", nil).ok(t)
			if health.RemoteSubject != h.route {
				t.Fatal("断连期间 GM 身份变化")
			}
			if health.NATSConnected == connected {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("未观察到 NATS 连接状态 %t", connected)
			}
			time.Sleep(30 * time.Millisecond)
		}
	}
	frozen := map[string]mailInput{}
	for _, op := range mailWrites {
		frozen[op] = h.body(op)
	}
	frozen["resume"]["jobId"] = "1000"
	// 转发器互斥锁阻止新连接建链。三写期间只关闭本轮已验证的连接。
	func() {
		h.transport.mu.Lock()
		defer h.transport.mu.Unlock()
		if len(h.transport.clients) < 2 {
			t.Fatal("缺少本轮 GM 连接")
		}
		for _, conn := range h.transport.clients {
			_ = conn.Close()
		}
		wait(false)
		for _, op := range mailWrites {
			r := h.call(t, h.admin, "mail/"+op, frozen[op])
			if r.http != 503 || r.code != 40076 {
				t.Errorf("%s 断连响应错误 HTTP=%d code=%d", op, r.http, r.code)
			}
			t.Logf("health code=0 natsConnected=false，%s HTTP=%d code=%d", op, r.http, r.code)
		}
		compare(t, before, mailState(t, d))
	}()
	wait(true)
	h.call(t, h.admin, "mail/context", nil).ok(t)
	must(t, h.nc.FlushTimeout(2*time.Second))
	n, _, e := observer.Pending()
	must(t, e)
	seenContext := false
	for range n {
		msg, e := observer.NextMsg(2 * time.Second)
		must(t, e)
		for _, op := range append([]string{"context"}, mailWrites...) {
			if strings.Contains(string(msg.Data), `"Op":"`+op+`"`) {
				if op == "context" {
					seenContext = true
				} else {
					t.Errorf("恢复连接后转发了断连期间的 %s", op)
				}
			}
		}
	}
	if !seenContext {
		t.Fatal("未观察到恢复后的核对请求")
	}
	for _, op := range mailWrites {
		var writes int
		q := "SELECT COUNT(*) FROM mails WHERE business_id=?"
		if op == "resume" {
			q = "SELECT COUNT(*) FROM mail_resume_receipts WHERE request_id=? AND result_code=0"
		}
		must(t, d.QueryRow(q, frozen[op]["requestId"]).Scan(&writes))
		if writes != 0 {
			t.Errorf("重连后 %s 实际已提交 %d 次", op, writes)
		}
		mailCount(t, d, 0, "SELECT COUNT(*) FROM gm_ops_logs WHERE LOCATE(?,detail)>0", frozen[op]["requestId"])
	}
	compare(t, before, mailState(t, d))
}
