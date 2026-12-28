package main

import (
	"encoding/json"
	"fmt"
	"maps"
	"strconv"
	"testing"
	"time"
)

var mailWrites = []string{"send", "send-all", "resume"}

// permissions 使用具名 Cookie、过期 Cookie、裸令牌和混带令牌逐一调用真实接口。
func (h *mailLab) permissions(t *testing.T) {
	before := mailState(t, h.player)
	for _, u := range []mailUser{{token: true}, {bearer: true}} {
		r := h.call(t, u, "mail/job?jobId=1", nil).ok(t)
		if r.JobID != "1" || r.Total != "1" || r.Success != "0" || r.Failed != "1" || r.Status != "paused" {
			t.Fatal("机器进度快照错误")
		}
		for k := range r.fields {
			switch k {
			case "jobId", "status", "total", "success", "failed", "code", "message":
			default:
				t.Fatal("机器令牌越权读取字段", k)
			}
		}
		for _, op := range []string{"context", "list", "claims?playerId=" + largePlayer} {
			h.call(t, u, "mail/"+op, nil).reject(t, 403)
		}
		for _, op := range mailWrites {
			h.call(t, u, "mail/"+op, h.body(op)).reject(t, 403)
		}
	}
	for _, op := range []string{"context", "list", "job?jobId=1", "claims?playerId=" + largePlayer} {
		h.call(t, mailUser{}, "mail/"+op, nil).reject(t, 401)
		h.call(t, h.operator, "mail/"+op, nil).ok(t)
	}
	for _, op := range mailWrites {
		b := h.body(op)
		h.call(t, mailUser{}, "mail/"+op, b).reject(t, 401)
		if op != "send" {
			h.call(t, h.operator, "mail/"+op, b).reject(t, 403)
		}
		for _, test := range []string{"token", "bearer", "expired", "switched"} {
			u := h.admin
			switch test {
			case "token":
				u.token = true
			case "bearer":
				u.bearer = true
			case "expired":
				u.cookie = token(24)
				u.token = true
			case "switched":
				u.cookie = h.other.cookie
			}
			h.call(t, u, "mail/"+op, b).reject(t, 403)
		}
	}
	execSQL(t, h.player.DB, "UPDATE gm_users SET disabled=1 WHERE id=?", h.other.id)
	defer execSQL(t, h.player.DB, "UPDATE gm_users SET disabled=0 WHERE id=?", h.other.id)
	for _, op := range mailWrites {
		h.call(t, h.other, "mail/"+op, h.body(op)).reject(t, 403)
	}
	compare(t, before, mailState(t, h.player))
}

// binding 改路由、目标、单号前缀及旧单格式，不能创建邮件或消费暂停版本。
func (h *mailLab) binding(t *testing.T) {
	before := mailState(t, h.player)
	for _, op := range mailWrites {
		for _, what := range []string{"route", "target", "old", "prefix", "missing"} {
			u, b := h.admin, h.body(op)
			switch what {
			case "route":
				u.route += ".other"
			case "target":
				u.target = token(32)
				// 同步替换单号前缀，确保请求能通过格式校验，命中真实库身份比对。
				b["requestId"] = u.target + b["requestId"].(string)[64:]
			case "old":
				b["requestId"] = "old-format"
			case "prefix":
				b["requestId"] = token(32) + b["requestId"].(string)[64:]
			case "missing":
				u.id = ""
			}
			r := h.call(t, u, "mail/"+op, b)
			switch what {
			case "missing":
				r.reject(t, 403)
			case "route", "target":
				r.reject(t, 400)
				r.business(t, 40075)
				if what == "route" {
					mailCount(t, h.player, 1, "SELECT COUNT(*) FROM gm_ops_logs WHERE action=? AND operator=? AND result_code=40075 AND LOCATE(?,detail)>0", "mail."+op+".reject", h.admin.name, b["requestId"])
				}
			default:
				r.reject(t, 400)
				r.business(t, 40070)
			}
		}
	}
	bad := h.body("send")
	delete(bad, "playerId")
	h.call(t, h.admin, "mail/send", bad).reject(t, 400)
	bad["playerId"] = largePlayer
	h.call(t, h.admin, "mail/send-all", bad).reject(t, 400)
	compare(t, before, mailState(t, h.player))
}

// personal 对照实际收件号、唯一归属、合并后数量和创建/重放审计。
func (h *mailLab) personal(t *testing.T) {
	b := h.body("send")
	b["items"] = []mailInput{{"itemId": 1002, "count": 2}, {"itemId": 1002, "count": 3}}
	out := h.call(t, h.operator, "mail/send", b).ok(t)
	checkedID(t, out.MailID)
	checkedID(t, out.PlayerMailID)
	mailCount(t, h.player, 1, "SELECT COUNT(*) FROM player_mails WHERE mail_id=? AND id=? AND player_id=?", out.MailID, out.PlayerMailID, largePlayer)
	mailCount(t, h.player, 1, "SELECT COUNT(*) FROM player_mails WHERE mail_id=?", out.MailID)
	mailCount(t, h.player, 1, "SELECT COUNT(*) FROM mail_attachments WHERE mail_id=? AND item_id=1002 AND count=5", out.MailID)
	before := mailState(t, h.player)
	replay := h.call(t, h.admin, "mail/send", b).ok(t)
	if replay.MailID != out.MailID || replay.PlayerMailID != out.PlayerMailID {
		t.Fatal("重放收件编号改变")
	}
	h.assertAudit(t, h.operator, "mail.send", b)
	h.assertAudit(t, h.admin, "mail.send.replay", b)
	delete(b, "playerId")
	h.call(t, h.admin, "mail/send-all", b).business(t, 40075)
	for _, n := range []int{1, 2147483647} {
		bad := h.body("send")
		bad["items"] = []mailInput{{"itemId": 1002, "count": 2147483646}, {"itemId": 1002, "count": n}}
		h.call(t, h.admin, "mail/send", bad).business(t, 40070)
	}
	compare(t, before, mailState(t, h.player))
}

// assertAudit 要求动作、真实账号、目标、业务号、结果码同时匹配，绝不能把正文或令牌写进详情。
func (h *mailLab) assertAudit(t *testing.T, u mailUser, action string, b mailInput) {
	t.Helper()
	mailCount(t, h.player, 1, "SELECT COUNT(*) FROM gm_ops_logs WHERE operator=? AND action=? AND result_code=0 AND LOCATE(?,detail)>0 AND LOCATE(?,detail)>0 AND LOCATE(?,detail)>0", u.name, action, b["requestId"], h.target, "userId="+u.id)
	mailCount(t, h.player, 0, "SELECT COUNT(*) FROM gm_ops_logs WHERE operator='forged' OR LOCATE(?,detail)>0 OR LOCATE(?,detail)>0 OR LOCATE(?,detail)>0", mailBody, h.gmToken, u.cookie)
}

// auditRollback 用单库触发器使创建审计失败，不靠假错误模拟事务回滚。
func (h *mailLab) auditRollback(t *testing.T) {
	before := mailState(t, h.player)
	execSQL(t, h.player.DB, "CREATE TRIGGER reject_audit BEFORE INSERT ON gm_ops_logs FOR EACH ROW BEGIN IF NEW.action IN ('mail.send','mail.send-all') AND NEW.result_code=0 THEN SIGNAL SQLSTATE '45000' SET MESSAGE_TEXT='fixture-private-error'; END IF; END")
	defer execSQL(t, h.player.DB, "DROP TRIGGER reject_audit")
	for _, op := range []string{"send", "send-all"} {
		b := h.body(op)
		b["items"] = []mailInput{{"itemId": 1002, "count": 1}}
		h.call(t, h.admin, "mail/"+op, b).business(t, 40076)
		compare(t, before, mailState(t, h.player))
	}
}

// waitJob 以正式接口的已提交状态为同步条件，不按固定睡眠猜测投递时间。
func (h *mailLab) waitJob(t *testing.T, id, status string) mailResult {
	t.Helper()
	end := time.Now().Add(35 * time.Second)
	for {
		out := h.call(t, h.admin, "mail/job?jobId="+id, nil).ok(t)
		if out.TargetID != h.target || out.JobID != id {
			t.Fatal("进度返回目标错误")
		}
		if out.Status == status {
			return out
		}
		if time.Now().After(end) {
			t.Fatal("未到达预期任务状态", status)
		}
		time.Sleep(150 * time.Millisecond)
	}
}

// retry 分别在转发之前和真实服务端已提交之后截断客户端连接。两种情况均原单重试。
func (h *mailLab) retry(t *testing.T) {
	for i, after := range []bool{false, true} {
		b := h.body("send-all")
		h.dropAck(t, b, after)
		n := 0
		if after {
			n = 1
		}
		mailCount(t, h.player, n, "SELECT COUNT(*) FROM mails WHERE business_id=?", b["requestId"])
		var prior string
		if after {
			must(t, h.player.QueryRow("SELECT j.id FROM mail_delivery_jobs j JOIN mails m ON m.id=j.mail_id WHERE m.business_id=?", b["requestId"]).Scan(&prior))
		}
		added := int64(22000 + i)
		mailPlayer(t, h.player, added, false)
		out := h.call(t, h.admin, "mail/send-all", b).ok(t)
		checkedID(t, out.JobID)
		checkedID(t, out.MailID)
		if after && prior != out.JobID {
			t.Fatal("丢回执后任务号改变")
		}
		replay := h.call(t, h.other, "mail/send-all", b).ok(t)
		if replay.JobID != out.JobID || replay.MailID != out.MailID {
			t.Fatal("重复建单")
		}
		h.assertAudit(t, h.admin, "mail.send-all", b)
		h.assertAudit(t, h.other, "mail.send-all.replay", b)
		job := h.waitJob(t, out.JobID, "completed")
		if job.Total != "3" || job.Success != "3" || job.Failed != "0" {
			t.Fatal("名单进度错误")
		}
		mailCount(t, h.player, 3, "SELECT COUNT(DISTINCT player_id) FROM player_mails WHERE mail_id=? AND player_id IN (9007199254740993,20003,22000)", out.MailID)
		mailCount(t, h.player, 3, "SELECT COUNT(*) FROM player_mails WHERE mail_id=?", out.MailID)
		mailCount(t, h.player, 1, "SELECT COUNT(*) FROM mail_delivery_jobs WHERE mail_id=?", out.MailID)
		changed := maps.Clone(b)
		changed["content"] = "修改"
		h.call(t, h.admin, "mail/send-all", changed).business(t, 40075)
	}
}

// pages 独立插入大编号历史、已软删和过期信、正确及损坏的领取快照，避免把造数当实际领取。
func (h *mailLab) pages(t *testing.T) {
	const pid = "33000"
	const base int64 = 9007199254740992
	mailPlayer(t, h.player, 33000, false)
	for i := int64(1); i <= 21; i++ {
		id := base + i
		execSQL(t, h.player.DB, "INSERT INTO mails(id,mail_type,sender,title,content,source,business_id,created_at,expire_at) VALUES(?,'gm','GM','分页','文本','gm',?,NOW(3),NOW(3)-INTERVAL 1 DAY)", id, h.newMailID())
		execSQL(t, h.player.DB, "INSERT INTO player_mails(id,player_id,mail_id,delivered_at,claimed_at,deleted_at) VALUES(?,?,?,NOW(3),NOW(3),NOW(3))", id+100, pid, id)
		snap := fmt.Sprintf(`[{"ID":1,"MailID":%d,"ItemID":1002,"Count":5}]`, id)
		if i == 21 {
			snap = privateMarker
		}
		execSQL(t, h.player.DB, "INSERT INTO mail_claim_logs(id,player_id,mail_id,player_mail_id,items,created_at) VALUES(?,?,?,?,?,NOW(3))", id+200, pid, id, id+100, snap)
	}
	for _, op := range []string{"list", "claims"} {
		for page := 1; page <= 3; page++ {
			path := "mail/" + op + "?playerId=" + pid
			if page > 1 {
				path += "&page=" + strconv.Itoa(page)
			}
			r := h.call(t, h.operator, path, nil).ok(t)
			if r.Total != "21" || r.List == nil || len(r.List) != []int{20, 1, 0}[page-1] {
				t.Fatal("总量或分页错误", op, page)
			}
			for i, row := range r.List {
				want := base + 21 - int64(i+20*(page-1))
				if row.PlayerID != pid || row.MailID != fmt.Sprint(want) || row.PlayerMailID != fmt.Sprint(want+100) {
					t.Fatal("角色串号或邮件排序错误")
				}
				if op == "claims" {
					var raw string
					must(t, json.Unmarshal(row.Items, &raw))
					if row.ID != fmt.Sprint(want+200) {
						t.Fatal("流水编号不符")
					}
					if want == base+21 {
						if raw != "" {
							t.Fatal("损坏快照未置空")
						}
						continue
					}
					var items []map[string]int
					must(t, json.Unmarshal([]byte(raw), &items))
					if len(items) != 1 || !maps.Equal(items[0], map[string]int{"ItemID": 1002, "Count": 5}) {
						t.Fatal("快照应仅包含校验后的道具和数量")
					}
				}
			}
		}
		h.call(t, h.admin, "mail/"+op+"?playerId="+pid+"&pageSize=101", nil).reject(t, 400)
		other := h.call(t, h.admin, "mail/"+op+"?playerId="+largePlayer, nil).ok(t)
		for _, row := range other.List {
			if row.PlayerID != largePlayer {
				t.Fatal("切换角色串号")
			}
		}
	}
	h.call(t, h.admin, "mail/claims", nil).reject(t, 400)
}
