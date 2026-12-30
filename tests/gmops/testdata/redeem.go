package main

import (
	"bytes"
	"strings"
	"sync"
	"testing"
	"time"

	p "github.com/example/mmo-server/internal/protocol"
	"google.golang.org/protobuf/encoding/protowire"
)

// giftUser 由实际 gateway 签发、创角并进场。账号和角色编号均取自真实响应。
type giftUser struct {
	*opsGM
	device *opsDevice
	nick   string
	id     int64
}

// giftPlayer 首次进场前可预置满包，进场后立即核实真实内存和物理槽位。
func (g *opsGM) giftPlayer(t *testing.T, packed bool) giftUser {
	t.Helper()
	nick := "p" + token(6)
	d := g.bind(t, opsGates["kick_old"], nick, "d"+token(5), 0, false)
	id := newPlayer(t, d, "g"+token(5))
	if packed {
		bag := &bagPlayer{opsGM: g, d: d, id: id, uid: d.uid}
		var slots []bagSlot
		// 材料包 32 格全放另一种材料，确保礼包中的 1002 不能合并进已有栈。
		for i := range 32 {
			slots = append(slots, bagSlot{int32(i), 1003, 9999, 0})
		}
		bag.seedBag(t, 3, slots...)
		enterPlayer(t, d, id)
		bag.checkBag(t, 3, slots...)
	} else {
		enterPlayer(t, d, id)
	}
	return giftUser{g, d, nick, id}
}

// order 一次操作号仅归当前 UID，重试时调用方保留原号。
func (u giftUser) order() string { return u.globalOrder(opsID(u.device.uid)) }

type giftResult struct {
	status      string
	mail, inbox int64
}

// giftFields 拒绝未知字段、重复字段、错误线型、负数与截断，成功回执不得含完整码。
// 使用协议字段号直接核验二进制，可在主树尚未合入生成类型时照常编译和实发 WS。
func giftFields(raw []byte, withItem bool) (int64, int64, bool) {
	var a, b int64
	hasItem := false
	for len(raw) > 0 {
		num, typ, n := protowire.ConsumeTag(raw)
		if n <= 0 {
			return 0, 0, false
		}
		raw = raw[n:]
		if num == 3 && withItem && !hasItem && typ == protowire.BytesType {
			d, k := protowire.ConsumeBytes(raw)
			if k <= 0 {
				return 0, 0, false
			}
			id, count, ok := giftFields(d, false)
			if !ok || id != 1002 || count != 5 {
				return 0, 0, false
			}
			hasItem = true
			raw = raw[k:]
			continue
		}
		if typ != protowire.VarintType {
			return 0, 0, false
		}
		v, k := protowire.ConsumeVarint(raw)
		if k <= 0 || int64(v) < 1 {
			return 0, 0, false
		}
		switch {
		case num == 1 && a == 0:
			a = int64(v)
		case num == 2 && b == 0:
			b = int64(v)
		default:
			return 0, 0, false
		}
		raw = raw[k:]
	}
	return a, b, a > 0 && b > 0 && hasItem == withItem
}

// send 按 giftcode.proto 的 code=1、playerId=2、requestId=3 发真实请求。
// 发生错误只提取业务码，Cherry 的错误包含原始请求，绝不透传到日志。
func (u giftUser) send(code, order string, playerID int64) giftResult {
	req := protowire.AppendString(protowire.AppendTag(nil, 1, protowire.BytesType), code)
	req = protowire.AppendVarint(protowire.AppendTag(req, 2, protowire.VarintType), uint64(playerID))
	req = protowire.AppendString(protowire.AppendTag(req, 3, protowire.BytesType), order)
	m, err := u.device.ws.Request("game.giftcode.redeem", req)
	if err != nil {
		return giftResult{status: status(err)}
	}
	if m == nil || bytes.Contains(m.Data, []byte(code)) {
		return giftResult{status: "响应为空或泄漏完整码"}
	}
	mail, inbox, ok := giftFields(m.Data, true)
	if !ok {
		return giftResult{status: "真实兑换回执字段错误"}
	}
	return giftResult{"OK", mail, inbox}
}

// expect 网络失败、空响应或 RPC 失败一律不能充当业务拒绝。
func (r giftResult) expect(t *testing.T, want string) {
	t.Helper()
	if r.status != want {
		t.Fatalf("game.giftcode.redeem 预期 %s，实际 %s", want, r.status)
	}
}

// reward 对照实际角色和 UID 核验唯一的流水、系统邮件、收件行、附件和扣减次数。
func (u giftUser) reward(t *testing.T, c giftEntry, order string, r giftResult) {
	t.Helper()
	r.expect(t, "OK")
	uid := u.device.uid
	u.rows(t, 1, "SELECT COUNT(*) FROM gift_codes WHERE id=? AND redeemed_count=1", c.CodeID)
	u.rows(t, 1, "SELECT COUNT(*) FROM gift_code_redemptions WHERE code_id=?", c.CodeID)
	u.rows(t, 1, "SELECT COUNT(*) FROM gift_code_redemptions WHERE code_id=? AND uid=? AND player_id=? AND request_id=? AND mail_id=? AND player_mail_id=?", c.CodeID, uid, u.id, order, r.mail, r.inbox)
	u.rows(t, 1, "SELECT COUNT(*) FROM mails WHERE business_id LIKE ?", "giftcode:"+c.CodeID+":%")
	u.rows(t, 1, "SELECT COUNT(*) FROM mails WHERE id=? AND source='system' AND mail_type='system' AND business_id=?", r.mail, "giftcode:"+c.CodeID+":"+opsID(uid))
	u.rows(t, 1, "SELECT COUNT(*) FROM player_mails WHERE mail_id=?", r.mail)
	u.rows(t, 1, "SELECT COUNT(*) FROM player_mails WHERE id=? AND mail_id=? AND player_id=? AND claimed_at IS NULL", r.inbox, r.mail, u.id)
	u.rows(t, 1, "SELECT COUNT(*) FROM mail_attachments WHERE mail_id=?", r.mail)
	u.rows(t, 1, "SELECT COUNT(*) FROM mail_attachments WHERE mail_id=? AND item_id=1002 AND count=5", r.mail)
}

// giftRedeem 以 GM 创建的真码满包兑换。先触发投递回滚，再原单重试，重连腾格后只可领取一次。
func (g *opsGM) giftRedeem(t *testing.T) {
	defer g.giftPrivacy(t)
	g.contextFor(t, g.manager, true)
	b := g.createGifts(t, g.manager, g.giftOrder(2))
	u := g.giftPlayer(t, true)
	c, id := b.Codes[0], u.order()
	before := g.giftState(t)
	func() {
		name := "blocked" + token(6)
		execSQL(t, g.p.DB, "CREATE TRIGGER "+name+" BEFORE INSERT ON mail_attachments FOR EACH ROW SIGNAL SQLSTATE '45000' SET MESSAGE_TEXT='"+faultText+"'")
		defer execSQL(t, g.p.DB, "DROP TRIGGER "+name)
		at := g.p.mark(t)
		u.send(c.Code, id, u.id).expect(t, "40076")
		var hits int
		must(t, g.p.admin.QueryRow("SELECT COUNT(*) FROM mysql.general_log WHERE event_time>=? AND user_host LIKE ? AND command_type IN ('Execute','Query') AND LOWER(REPLACE(CONVERT(argument USING utf8mb4),CHAR(96),'')) LIKE 'insert into mail_attachments%'", at, g.pu["10001"].User+"[%").Scan(&hits))
		if hits == 0 {
			t.Fatal("没有命中真实发件事务")
		}
		compare(t, before, g.giftState(t))
	}()
	result := u.send(c.Code, id, u.id)
	u.reward(t, c, id, result)
	claimed := g.giftState(t)
	if u.send(c.Code, id, u.id) != result {
		t.Fatal("同号重试没有返回相同的兑换邮件")
	}
	u.send(c.Code, u.order(), u.id).expect(t, "40086")
	u.send(b.Codes[1].Code, id, u.id).expect(t, "40082")
	compare(t, claimed, g.giftState(t))
	_, e := u.device.ws.Request("game.mail.take", &p.MailRequest{Id: result.inbox})
	if status(e) != "40022" {
		t.Fatal("满包领取错误码不符", status(e))
	}
	g.rows(t, 0, "SELECT COUNT(*) FROM mail_claim_logs WHERE player_mail_id=?", result.inbox)
	u.device.ws.Disconnect()
	g.checkRemoval(t, u.device.uid, u.device.id)
	g.rows(t, 1, "SELECT COUNT(*) FROM player_mails WHERE id=? AND claimed_at IS NULL", result.inbox)
	fresh := g.bind(t, u.device.gate, u.nick, "d"+token(5), u.device.uid, false)
	enterPlayer(t, fresh, u.id)
	var inbox p.MailListResponse
	request(t, fresh.ws, "game.mail.list", &p.MailListRequest{}, &inbox)
	hits := 0
	for _, m := range inbox.Mails {
		if m.Id == result.inbox && len(m.Items) == 1 && m.Items[0].ItemId == 1002 && m.Items[0].Count == 5 {
			hits++
		}
	}
	if hits != 1 {
		t.Fatal("重新登录未看到唯一的未领兑换邮件")
	}
	request(t, fresh.ws, "game.bag.remove", &p.BagRemoveRequest{BagType: 3, BySlot: true, Slot: 0, Count: 9999}, &p.BagListResponse{})
	var taken p.MailTakeResult
	request(t, fresh.ws, "game.mail.take", &p.MailRequest{Id: result.inbox}, &taken)
	if taken.Id != result.inbox || taken.Code != 0 {
		t.Fatal("重登领取兑换邮件失败")
	}
	_, e = fresh.ws.Request("game.mail.take", &p.MailRequest{Id: result.inbox})
	if status(e) != "40073" {
		t.Fatal("重复领取未拒绝", status(e))
	}
	g.rows(t, 1, "SELECT COUNT(*) FROM mail_claim_logs WHERE mail_id=? AND player_id=? AND player_mail_id=?", result.mail, u.id, result.inbox)
	g.rows(t, 1, "SELECT COUNT(*) FROM inventory_items WHERE player_id=? AND bag_type=3 AND item_id=1002 AND count=5", u.id)
}

// stockFixture 只造兑换前的物理数据，独立于管理路由的可用性。成功流水和邮件必须由游戏服产生。
func (g *opsGM) stockFixture(t *testing.T) giftEntry {
	t.Helper()
	out := giftEntry{Code: "GC-" + strings.ToUpper(token(8))}
	res, err := g.p.Exec("INSERT INTO gift_code_batches(name,status,created_by,created_at) VALUES(?,'active',?,NOW(3))", "库存"+token(4), g.manager.name)
	must(t, err)
	batch, err := res.LastInsertId()
	must(t, err)
	res, err = g.p.Exec("INSERT INTO gift_codes(batch_id,code,status,max_redemptions,redeemed_count,created_at) VALUES(?,?,'active',1,0,NOW(3))", batch, out.Code)
	if err != nil {
		t.Fatal("独立库存夹具写入失败")
	}
	code, err := res.LastInsertId()
	must(t, err)
	out.CodeID = opsID(code)
	execSQL(t, g.p.DB, "INSERT INTO gift_code_items(code_id,item_id,count) VALUES(?,1002,5)", code)
	return out
}

// giftInvalid 失效场景直接改本轮库存与道具引用，不修改配表或其他场景的物品。每次拒绝均核对行集。
func (g *opsGM) giftInvalid(t *testing.T) {
	defer g.giftPrivacy(t)
	c := g.stockFixture(t)
	u := g.giftPlayer(t, false)
	reject := func(code, order string, pid int64, want string) {
		t.Helper()
		before := g.giftState(t)
		u.send(code, order, pid).expect(t, want)
		compare(t, before, g.giftState(t))
	}
	reject(c.Code, u.order(), u.id+1, "40008")
	reject(c.Code, g.globalOrder(opsID(u.device.uid+1)), u.id, "40030")
	reject("GC-INVALID", u.order(), u.id, "40085")
	reject(strings.ToLower(c.Code), u.order(), u.id, "40085")
	execSQL(t, g.p.DB, "UPDATE gift_codes SET expires_at=NOW()-INTERVAL 1 DAY WHERE id=?", c.CodeID)
	reject(c.Code, u.order(), u.id, "40087")
	execSQL(t, g.p.DB, "UPDATE gift_codes SET expires_at=NULL WHERE id=?", c.CodeID)
	execSQL(t, g.p.DB, "UPDATE gift_code_batches SET starts_at=NOW()+INTERVAL 1 DAY WHERE id=(SELECT batch_id FROM gift_codes WHERE id=?)", c.CodeID)
	reject(c.Code, u.order(), u.id, "40087")
	execSQL(t, g.p.DB, "UPDATE gift_code_batches SET starts_at=NULL WHERE id=(SELECT batch_id FROM gift_codes WHERE id=?)", c.CodeID)
	execSQL(t, g.p.DB, "UPDATE gift_code_items SET item_id=2147483647 WHERE code_id=?", c.CodeID)
	reject(c.Code, u.order(), u.id, "40087")
	// 单独账号从零计数，前十次错误与第十一次限流不能互相替代。
	u = g.giftPlayer(t, false)
	for range 10 {
		reject("GC-INVALID", u.order(), u.id, "40085")
	}
	reject("GC-INVALID", u.order(), u.id, "40014")
}

// giftStock 一百个不同 UID 各用独立 WS 争抢同一个只剩一次的码。
// 全部请求同时放行，并且要观察到至少两个真实 game 数据库连接等待同一库存行。
func (g *opsGM) giftStock(t *testing.T) {
	defer g.giftPrivacy(t)
	const total = 100
	c := g.stockFixture(t)
	users := make([]giftUser, total)
	orders := make([]string, total)
	for i := range users {
		users[i] = g.giftPlayer(t, false)
		orders[i] = users[i].order()
		if i == 0 {
			// 用真实协议探测游戏路由。尚未合入时直接判失败，不让其余 99 个账号空跑。
			users[i].send("GC-INVALID", users[i].order(), users[i].id).expect(t, "40085")
		}
	}
	tx, err := g.p.Begin()
	must(t, err)
	defer tx.Rollback()
	var left int
	must(t, tx.QueryRow("SELECT max_redemptions-redeemed_count FROM gift_codes WHERE id=? FOR UPDATE", c.CodeID).Scan(&left))
	if left != 1 {
		t.Fatal("测试码没有恰好一次剩余库存")
	}
	results := make([]giftResult, total)
	wait := make(chan struct{})
	var ready, done sync.WaitGroup
	ready.Add(total)
	done.Add(total)
	for i, u := range users {
		go func() {
			defer done.Done()
			ready.Done()
			<-wait
			results[i] = u.send(c.Code, orders[i], u.id)
		}()
	}
	ready.Wait()
	close(wait)
	var blocked int
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		err = g.p.admin.QueryRow("SELECT COUNT(DISTINCT l.THREAD_ID) FROM performance_schema.data_locks l JOIN performance_schema.threads th ON th.THREAD_ID=l.THREAD_ID WHERE l.OBJECT_SCHEMA=? AND l.OBJECT_NAME='gift_codes' AND l.LOCK_STATUS='WAITING' AND th.PROCESSLIST_USER=?", g.p.name, g.pu["10001"].User).Scan(&blocked)
		if err != nil || blocked >= 2 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	released := tx.Rollback()
	done.Wait()
	must(t, released)
	must(t, err)
	counts := map[string]int{}
	winner := -1
	for i, r := range results {
		counts[r.status]++
		if r.status == "OK" {
			winner = i
		}
	}
	if blocked < 2 || counts["OK"] != 1 || counts["40087"] != total-1 {
		t.Fatalf("并发库存等待 %d，成功 %d，耗尽 %d，其他 %d", blocked, counts["OK"], counts["40087"], total-counts["OK"]-counts["40087"])
	}
	users[winner].reward(t, c, orders[winner], results[winner])
}
