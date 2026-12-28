package main

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

const mailLogMarker = "fixture-mail-detail-only"

// logEntry 只对照可见身份、动作、明细和结果，避免把不同时区的时间格式作为验收条件。
type logEntry struct {
	ID                       int64
	Operator, Action, Detail string
	ResultCode               int
}

type logPage struct {
	Code           *int
	Page, PageSize int
	Total          *int64
	List           []logEntry
	exposesMail    bool
}

// operatorAudit 用真实暂停任务和超出 JS 安全范围的任务号，核对拒绝留痕、转发和业务库。
func (h *mailLab) operatorAudit(t *testing.T) {
	before := mailState(t, h.player)
	observer, err := h.nc.SubscribeSync(h.route)
	must(t, err)
	defer observer.Unsubscribe()
	must(t, h.nc.FlushTimeout(2*time.Second))
	for _, tc := range []struct {
		op, job string
		invalid bool
	}{
		{"send-all", "0", false}, {"resume", "1", false},
		{"resume", "9007199254740993", false}, {"send-all", "0", true},
	} {
		var last int64
		must(t, h.player.QueryRow("SELECT COALESCE(MAX(id),0) FROM gm_ops_logs").Scan(&last))
		b := h.body(tc.op)
		if tc.op == "resume" {
			b["jobId"], b["reason"] = tc.job, privateMarker
		} else {
			b["title"] = privateMarker
		}
		request := b["requestId"].(string)
		if tc.invalid {
			b["requestId"], request = privateMarker, ""
		}
		r := h.call(t, h.operator, "mail/"+tc.op, b)
		r.reject(t, 403)
		if r.code != 40032 {
			t.Fatalf("%s 拒绝码错误 %d", tc.op, r.code)
		}
		// 精确比对允许保留的字段，排除伪造身份、正文、原因、任意请求号和凭证。
		mailCount(t, h.player, 1, "SELECT COUNT(*) FROM gm_ops_logs WHERE id>?", last)
		var op, action, detail string
		var code int
		must(t, h.player.QueryRow("SELECT operator,action,detail,result_code FROM gm_ops_logs WHERE id>? AND target_player_id=0 AND target_uid=0", last).Scan(&op, &action, &detail, &code))
		want := fmt.Sprintf("userId=%s targetId=%s requestId=%s jobId=%s", h.operator.id, h.target, request, tc.job)
		if op != h.operator.name || action != "mail."+tc.op+".reject" || code != r.code || detail != want {
			t.Fatalf("%s 拒绝审计未准确保留身份及编号，或出现额外字段", tc.op)
		}
		compare(t, before, mailState(t, h.player))
	}
	// 同路由成功的上下文请求作为观察屏障，确保无订阅、无流量不会被误判为拒绝成功。
	h.call(t, h.admin, "mail/context", nil).ok(t)
	must(t, h.nc.FlushTimeout(2*time.Second))
	n, _, err := observer.Pending()
	must(t, err)
	if n != 1 {
		t.Fatalf("拒绝期间游戏路由应仅看到一次上下文核对，实际 %d 条", n)
	}
	msg, err := observer.NextMsg(2 * time.Second)
	must(t, err)
	if !strings.Contains(string(msg.Data), `"Op":"context"`) {
		t.Fatal("未观察到核对请求")
	}
}

// expiredSession 只让本轮新增的一条会话超时，保留后续用例所需的原始账号。
func (h *mailLab) expiredSession(t *testing.T) mailUser {
	u := h.login(t, h.gmUser, h.gmPass, "admin")
	h.call(t, u, "mail/context", nil).ok(t)
	key := h.prefix + ":gm:sess:" + u.cookie
	if !h.redis.Exists(key) || h.redis.TTL(key) <= 0 {
		t.Fatal("未找到本轮独占缓存的临时会话或有效期")
	}
	h.redis.SetTTL(key, time.Second)
	h.redis.FastForward(2 * time.Second)
	if h.redis.Exists(key) {
		t.Fatal("临时会话未到期")
	}
	h.call(t, u, "ops/logs", nil).reject(t, 401)
	return u
}

// disabledAudit 通过管理接口禁用当前会话对应的账号，沿用原 Cookie 核对明细和总数。
func (h *mailLab) disabledAudit(t *testing.T) {
	u := h.operator
	id := checkedID(t, u.id)
	const mailPath = "ops/logs?action=mail.send"
	before := h.call(t, u, mailPath, nil).ok(t).logs
	if before.Total == nil || *before.Total == 0 || len(before.List) == 0 || !before.exposesMail {
		t.Fatal("禁用前未实际看到邮件审计")
	}
	setDisabled := func(disabled bool) {
		t.Helper()
		h.call(t, h.admin, "users/disable", mailInput{"id": id, "disabled": disabled}).ok(t)
		mailCount(t, h.player, 1, "SELECT COUNT(*) FROM gm_users WHERE id=? AND disabled=?", id, disabled)
	}
	defer setDisabled(false)
	setDisabled(true)
	if !h.redis.Exists(h.prefix + ":gm:sess:" + u.cookie) {
		t.Fatal("未保留有效期内的旧会话，不能验证禁用后重新查权")
	}
	var ordinary int64
	must(t, h.player.QueryRow("SELECT COUNT(*) FROM gm_ops_logs WHERE action NOT LIKE 'mail.%'").Scan(&ordinary))
	if ordinary == 0 {
		t.Fatal("缺少普通日志，无法核对计数")
	}
	for _, tc := range []struct {
		path  string
		total int64
	}{
		{"ops/logs", ordinary}, {"ops/logs?pageSize=1", ordinary},
		{mailPath, 0}, {"ops/logs?action=mail.resume.reject&allowMail=true", 0},
	} {
		got := h.call(t, u, tc.path, nil).ok(t).logs
		if got.exposesMail || got.Total == nil || *got.Total != tc.total || got.List == nil ||
			len(got.List) != min(got.PageSize, int(tc.total)) || got.PageSize <= 0 {
			t.Fatalf("禁用后旧会话可见邮件审计或普通记录计数错误，路径 %s", tc.path)
		}
	}
}

// logVisibility 将邮件和普通记录交错排列，从独立连接取全集，在内存中过滤后分页核对。
func (h *mailLab) logVisibility(t *testing.T) {
	expired := h.expiredSession(t)
	for _, action := range []string{"bag.grant", "mail.send", "bag.deduct", "mail.send-all.replay", "mail.resume.reject"} {
		detail := "fixture-ordinary"
		if strings.HasPrefix(action, "mail.") {
			detail = mailLogMarker
		}
		execSQL(t, h.player.DB, "INSERT INTO gm_ops_logs(operator,action,detail,result_code,created_at) VALUES(?,?,?,?,NOW(3))", h.operator.name, action, detail, 40032)
	}
	rows, err := h.player.Query("SELECT id,operator,action,COALESCE(detail,''),COALESCE(result_code,0) FROM gm_ops_logs ORDER BY id DESC")
	must(t, err)
	defer rows.Close()
	var all []logEntry
	for rows.Next() {
		var row logEntry
		must(t, rows.Scan(&row.ID, &row.Operator, &row.Action, &row.Detail, &row.ResultCode))
		all = append(all, row)
	}
	must(t, rows.Err())
	if len(all) < 5 || all[0].Detail != mailLogMarker || all[4].Action != "bag.grant" {
		t.Fatal("缺少交错日志样本")
	}
	for _, who := range []struct {
		name  string
		user  mailUser
		named bool
	}{
		{"admin", h.admin, true}, {"operator", h.operator, true},
		{"token", mailUser{token: true}, false}, {"bearer", mailUser{bearer: true}, false},
		{"expired-token", mailUser{cookie: expired.cookie, token: true}, false},
		{"expired-bearer", mailUser{cookie: expired.cookie, bearer: true}, false},
		{"mixed-token", mailUser{cookie: h.admin.cookie, token: true}, false},
		{"mixed-bearer", mailUser{cookie: h.operator.cookie, bearer: true}, false},
	} {
		for _, q := range []struct {
			action string
			page   int
		}{
			{"", 0}, {"mail.send", 0}, {"mail.send-all.replay", 0}, {"mail.resume.reject", 0}, {"bag.grant", 0},
			{"", 1}, {"", 2}, {"", 3},
		} {
			path, page, size := "ops/logs", 1, 20
			if q.action != "" {
				path += "?action=" + q.action
			}
			if q.page > 0 {
				page, size = q.page, 1
				path += fmt.Sprintf("?operator=%s&page=%d&pageSize=1", h.operator.name, page)
			}
			var want []logEntry
			for _, row := range all {
				if !who.named && strings.HasPrefix(row.Action, "mail.") {
					continue
				}
				if q.action != "" && row.Action != q.action || q.page > 0 && row.Operator != h.operator.name {
					continue
				}
				want = append(want, row)
			}
			got := h.call(t, who.user, path, nil).ok(t).logs
			total := len(want)
			want = want[min((page-1)*size, total):min(page*size, total)]
			if got.Total == nil || *got.Total != int64(total) || got.Page != page || got.PageSize != size ||
				got.List == nil || !slices.Equal(got.List, want) {
				t.Fatalf("%s 动作=%q 第 %d 页明细或计数错误，期望总计 %d 条、本页 %d 条", who.name, q.action, page, total, len(want))
			}
		}
	}
}
