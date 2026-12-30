package main

import (
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	p "github.com/example/mmo-server/internal/protocol"
)

// opsMail 保留所有十进制编号的原始类型。使用独立类型，避免与其他套件的回执混用。
type opsMail struct {
	UserID, RemoteSubject, TargetID, PlayerMailID, MailID, JobID, PauseVersion, Status, Total, Success, Failed string
	List                                                                                                       []struct{ PlayerID, MailID, PlayerMailID string }
}

// getMail 只解码真实 GM 应答，失败时不输出正文、业务单号或身份。
func (g *opsGM) getMail(t *testing.T, u opsUser, path string, b any) opsMail {
	t.Helper()
	r := g.call(t, u, path, b)
	r.expect(t, 200, 0)
	var m opsMail
	if json.Unmarshal(r.raw, &m) != nil {
		t.Fatal("邮件回执格式不符")
	}
	return m
}

// mail 核对单发、同号重放、玩家真实收件与附件领取，另外实跑全服任务及暂停恢复。
// 名单只包含本轮隔离账号，禁止向其他数据库或真实收件人发送。
func (g *opsGM) mail(t *testing.T) {
	d := g.bind(t, opsGates["kick_old"], "p"+token(6), "d"+token(5), 0, false)
	pid := newPlayer(t, d, "m"+token(5))
	enterPlayer(t, d, pid)
	for _, u := range []opsUser{g.manager, g.operator} {
		c := g.getMail(t, u, "mail/context", nil)
		player := g.getMail(t, u, "player?playerId="+opsID(pid), nil)
		if c.UserID != u.id || c.TargetID != g.target || c.RemoteSubject != g.route || player.TargetID != g.target {
			t.Fatal("邮件或选角目标与独立库不符")
		}
	}
	content := "私有样本" + token(8)
	b := opsBody{"requestId": g.requestID(), "playerId": opsID(pid), "title": "领取验收", "content": content, "days": 3, "operator": "forged", "items": []opsBody{{"itemId": 1002, "count": 2}, {"itemId": 1002, "count": 3}}}
	sent := g.getMail(t, g.operator, "mail/send", b)
	replay := g.getMail(t, g.manager, "mail/send", b)
	id, e := strconv.ParseInt(sent.PlayerMailID, 10, 64)
	if e != nil || id <= 0 || replay.MailID != sent.MailID || replay.PlayerMailID != sent.PlayerMailID {
		t.Fatal("重复发送回执不一致")
	}
	g.rows(t, 1, "SELECT COUNT(*) FROM mails WHERE id=? AND business_id=? AND content=?", sent.MailID, b["requestId"], content)
	g.rows(t, 1, "SELECT COUNT(*) FROM player_mails WHERE mail_id=?", sent.MailID)
	g.rows(t, 1, "SELECT COUNT(*) FROM player_mails WHERE id=? AND mail_id=? AND player_id=?", id, sent.MailID, pid)
	g.rows(t, 1, "SELECT COUNT(*) FROM mail_attachments WHERE mail_id=? AND item_id=1002 AND count=5", sent.MailID)
	var inbox p.MailListResponse
	request(t, d.ws, "game.mail.list", &p.MailListRequest{}, &inbox)
	found := 0
	for _, msg := range inbox.Mails {
		if msg.Id == id && msg.Title == "领取验收" && len(msg.Items) == 1 && msg.Items[0].ItemId == 1002 && msg.Items[0].Count == 5 {
			found++
		}
	}
	if found != 1 {
		t.Fatal("玩家未收到唯一的指定邮件及合并附件")
	}
	var taken p.MailTakeResult
	request(t, d.ws, "game.mail.take", &p.MailRequest{Id: id}, &taken)
	if taken.Code != 0 || taken.Id != id {
		t.Fatal("真实 WS 领取附件失败")
	}
	g.rows(t, 1, "SELECT COUNT(*) FROM mail_claim_logs WHERE mail_id=? AND player_id=? AND player_mail_id=?", sent.MailID, pid, id)
	for _, path := range []string{"list", "claims"} {
		got := g.getMail(t, g.operator, "mail/"+path+"?playerId="+opsID(pid), nil)
		if len(got.List) != 1 || got.Total != "1" || got.List[0].PlayerID != opsID(pid) || got.List[0].MailID != sent.MailID || got.List[0].PlayerMailID != sent.PlayerMailID {
			t.Fatal("邮件列表或领取流水未对应本轮实际收件人", path)
		}
	}
	for _, a := range []struct{ op, who string }{{"mail.send", g.operator.name}, {"mail.send.replay", g.manager.name}} {
		g.rows(t, 1, "SELECT COUNT(*) FROM gm_ops_logs WHERE action=? AND operator=? AND result_code=0 AND LOCATE(?,detail)>0", a.op, a.who, b["requestId"])
	}

	// 只预设暂停现场，恢复、投递与回执均由真实 GM 和 game 处理。
	res, e := g.p.Exec("INSERT INTO mails(mail_type,sender,title,content,source,business_id,created_at) VALUES('gm_all','GM','暂停样本','隔离','gm',?,NOW(3))", g.requestID())
	must(t, e)
	mailID, e := res.LastInsertId()
	must(t, e)
	res, e = g.p.Exec("INSERT INTO mail_delivery_jobs(mail_id,status,pause_version,total,success,failed,retries,consecutive_failures,last_error,created_at,updated_at) VALUES(?,'paused',1,1,0,1,5,5,'fixture',NOW(3),NOW(3))", mailID)
	must(t, e)
	job, e := res.LastInsertId()
	must(t, e)
	execSQL(t, g.p.DB, "INSERT INTO mail_delivery_targets(job_id,player_id,uid) VALUES(?,?,?)", job, pid, d.uid)
	jobPath := "mail/job?jobId=" + opsID(job)
	all := opsBody{"requestId": g.requestID(), "title": "隔离全服", "content": content, "days": 3}
	resume := opsBody{"requestId": g.requestID(), "jobId": opsID(job), "pauseVersion": "1", "reason": "本轮隔离恢复"}
	before := rowsOf(t, g.p.DB, "SELECT * FROM mails")
	g.observeGM(t, func() {
		for _, subject := range []opsUser{{extra: "token"}, {extra: "bearer"}} {
			for _, path := range []string{"mail/list", "mail/claims?playerId=" + opsID(pid), "mail/context"} {
				g.call(t, subject, path, nil).expect(t, 403, 40032)
			}
			g.denyBeforeBody(t, g.prepare(t, subject, "mail/send", b))
			g.denyBeforeBody(t, g.prepare(t, subject, "mail/send-all", all))
			g.denyBeforeBody(t, g.prepare(t, subject, "mail/resume", resume))
		}
		g.call(t, g.operator, "mail/send-all", all).expect(t, 403, 40032)
		g.call(t, g.operator, "mail/resume", resume).expect(t, 403, 40032)
	})
	if !slices.Equal(before, rowsOf(t, g.p.DB, "SELECT * FROM mails")) {
		t.Fatal("未授权调用修改邮件")
	}
	for _, subject := range []opsUser{{extra: "token"}, {extra: "bearer"}} {
		r := g.call(t, subject, jobPath, nil)
		r.expect(t, 200, 0)
		var v opsMail
		if len(r.fields) != 7 || json.Unmarshal(r.raw, &v) != nil || v.JobID != opsID(job) || v.Total != "1" || v.Failed != "1" || v.Success != "0" || v.Status != "paused" || v.TargetID != "" || v.PauseVersion != "" {
			t.Fatal("机器令牌查询不符合仅计数约束")
		}
	}
	for _, u := range []opsUser{g.manager, g.operator} {
		v := g.getMail(t, u, jobPath, nil)
		if v.PauseVersion != "1" || v.TargetID != g.target || v.Status != "paused" {
			t.Fatal("具名任务状态或目标错误")
		}
	}
	continued := g.getMail(t, g.manager, "mail/resume", resume)
	if continued.JobID != opsID(job) || continued.PauseVersion != "1" || continued.Status != "pending" {
		t.Fatal("原版本恢复回执错误")
	}
	g.waitMail(t, continued.JobID, 1)
	g.rows(t, 1, "SELECT COUNT(*) FROM player_mails WHERE player_id=? AND mail_id=?", pid, mailID)
	var total int
	must(t, g.p.QueryRow("SELECT COUNT(*) FROM players WHERE deleted_at IS NULL").Scan(&total))
	scheduled := g.getMail(t, g.manager, "mail/send-all", all)
	g.waitMail(t, scheduled.JobID, total)
	g.rows(t, total, "SELECT COUNT(*) FROM player_mails WHERE mail_id=?", scheduled.MailID)
	g.rows(t, 0, "SELECT COUNT(*) FROM player_mails m JOIN players p ON m.player_id=p.player_id WHERE m.mail_id=? AND p.deleted_at IS NOT NULL", scheduled.MailID)
	g.rows(t, 0, "SELECT COUNT(*) FROM gm_ops_logs WHERE operator='forged' OR LOCATE(?,detail)>0 OR LOCATE(?,detail)>0 OR LOCATE(?,detail)>0", content, g.operator.cookie, g.gmToken)
	for _, v := range []struct {
		user opsUser
		want int
	}{{g.operator, 1}, {opsUser{extra: "token"}, 0}} {
		r := g.call(t, v.user, "ops/logs?action=mail.send", nil)
		r.expect(t, 200, 0)
		var result struct {
			Total int
			List  []json.RawMessage
		}
		if json.Unmarshal(r.raw, &result) != nil || result.Total != v.want || len(result.List) != v.want {
			t.Fatal("邮件审计记录或计数可见性不符")
		}
	}
}

// waitMail 使用真实进度和实际投递结果作为完成条件，不用固定延迟猜测。
func (g *opsGM) waitMail(t *testing.T, job string, total int) {
	t.Helper()
	deadline := time.Now().Add(35 * time.Second)
	for {
		v := g.getMail(t, g.manager, "mail/job?jobId="+job, nil)
		if v.TargetID != g.target || v.JobID != job {
			t.Fatal("任务返回错误的玩家库或单号")
		}
		if v.Status == "completed" {
			if v.Total != strconv.Itoa(total) || v.Success != v.Total || v.Failed != "0" {
				t.Fatal("投递计数与现场人数不符")
			}
			return
		}
		if time.Now().After(deadline) || v.Status == "paused" {
			t.Fatal("隔离投递未完成")
		}
		time.Sleep(120 * time.Millisecond)
	}
}

// legacy 实测旧接口矩阵。所有物品、封禁和公告都仅针对隔离库内自建数据。
// 使用同一组有效入参验证未授权账号不转发、授权账号写入且审计身份正确。
func (g *opsGM) legacy(t *testing.T) {
	const pid int64 = 9007199254741212
	name := "test" + token(5)
	execSQL(t, g.p.DB, "INSERT INTO players(player_id,uid,name,active_name,created_at) VALUES(?,?,?,?,NOW(3))", pid, g.uid, name, name)
	reads := []string{"config/catalog", "account?uid=" + opsID(g.uid), "player?playerId=" + opsID(pid), "bag?playerId=" + opsID(pid) + "&bagType=3", "world/online", "time", "maintenance", "ops/logs"}
	item := opsBody{"playerId": pid, "itemId": 1002, "count": 2, "bagType": 3}
	account := opsBody{"uid": g.uid, "reason": "隔离管理"}
	writes := []struct {
		path, action string
		body         opsBody
	}{
		{"bag/grant", "bag.grant", item}, {"bag/deduct", "bag.deduct", item}, {"player/kick", "player.kick", opsBody{"playerId": pid}},
		{"account/ban", "account.ban", account}, {"account/unban", "account.unban", account}, {"account/mute", "account.mute", account}, {"account/unmute", "account.unmute", account},
		{"notice", "world.notice", opsBody{"text": "仅本轮隔离公告"}}, {"time", "time.set", opsBody{"biasSeconds": 0}}, {"maintenance", "world.maintenance", opsBody{"enabled": false}}, {"config/reload", "config.reload", opsBody{}},
	}
	u := g.seed(t, g.role(t))
	g.noForward(t, func() {
		for _, path := range reads {
			g.call(t, u, path, nil).expect(t, 403, 40032)
		}
		for _, op := range writes {
			g.denyBeforeBody(t, g.prepare(t, u, op.path, op.body))
		}
	})
	g.changeRole(t, u.role, strings.Fields(legacyPerms)...)
	for _, subject := range []opsUser{g.manager, g.operator, {extra: "token", name: "system"}, u} {
		for _, path := range reads {
			r := g.call(t, subject, path, nil)
			if r.status != 200 || r.code != 0 {
				t.Fatalf("旧接口 %s HTTP=%d code=%d", strings.Split(path, "?")[0], r.status, r.code)
			}
		}
		for _, op := range writes {
			var last int64
			must(t, g.p.QueryRow("SELECT COALESCE(MAX(id),0) FROM gm_ops_logs").Scan(&last))
			r := g.call(t, subject, op.path, op.body)
			if r.status != 200 || r.code != 0 {
				t.Fatalf("旧写接口 %s HTTP=%d code=%d", op.path, r.status, r.code)
			}
			g.rows(t, 1, "SELECT COUNT(*) FROM gm_ops_logs WHERE id>? AND operator=? AND action=? AND result_code=0", last, subject.name, op.action)
			switch op.path {
			case "bag/grant":
				g.rows(t, 2, "SELECT COALESCE(SUM(count),0) FROM inventory_items WHERE player_id=? AND item_id=1002", pid)
			case "bag/deduct":
				g.rows(t, 0, "SELECT COALESCE(SUM(count),0) FROM inventory_items WHERE player_id=? AND item_id=1002", pid)
			case "account/ban", "account/unban", "account/mute", "account/unmute":
				col, want := "banned", 1
				if strings.HasSuffix(op.path, "mute") {
					col = "muted"
				}
				if strings.Contains(op.path, "/un") {
					want = 0
				}
				g.rows(t, want, fmt.Sprintf("SELECT %s FROM accounts WHERE uid=?", col), g.uid)
			}
		}
	}
}
