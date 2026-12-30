package main

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2/server"
	p "github.com/example/mmo-server/internal/protocol"
	"golang.org/x/crypto/bcrypt"
)

// bagSlot 用独立的预期槽位生成摘要，避免用服务端自己的快照自证正确。
type bagSlot struct {
	Slot  int32 `json:"slot"`
	Item  int32 `json:"itemId"`
	Count int32 `json:"count"`
	Level int32 `json:"enhanceLevel"`
}

// bagPlayer 的在线状态只由真实网关进场建立。离线样本在确认前从未登录。
type bagPlayer struct {
	*opsGM
	d       *opsDevice
	id, uid int64
	name    string
}

// bagOnline 通过 WS 建号、进场。独立编号绕开 OPS-04 预留角色和全套用例的创角号段。
func (g *opsGM) bagOnline(t *testing.T, kind int32, slots ...bagSlot) *bagPlayer {
	t.Helper()
	d := g.bind(t, opsGates["kick_old"], "p"+token(5), "d"+token(5), 0, false)
	b := &bagPlayer{opsGM: g, d: d, uid: d.uid, name: "b" + token(5)}
	b.id = 80000000000000000 + d.uid
	execSQL(t, g.p.DB, "INSERT INTO players(player_id,uid,name,active_name,created_at) VALUES(?,?,?,?,NOW(3))", b.id, b.uid, b.name, b.name)
	b.seedBag(t, kind, slots...)
	enterPlayer(t, d, b.id)
	b.checkBag(t, kind, slots...)
	return b
}

// seedBag 只操作本轮独立库的合成角色。
func (b *bagPlayer) seedBag(t *testing.T, kind int32, slots ...bagSlot) {
	t.Helper()
	for _, s := range slots {
		execSQL(t, b.p.DB, "INSERT INTO inventory_items(player_id,bag_type,slot,item_id,count,enhance_level) VALUES(?,?,?,?,?,?)", b.id, kind, s.Slot, s.Item, s.Count, s.Level)
	}
}

// storedBag 保留完整槽序、叠加数和强化等级，空包也按 [] 计算摘要。
func (b *bagPlayer) storedBag(t *testing.T, kind int32) []bagSlot {
	t.Helper()
	rows, err := b.p.Query("SELECT slot,item_id,count,enhance_level FROM inventory_items WHERE player_id=? AND bag_type=? ORDER BY slot", b.id, kind)
	must(t, err)
	defer rows.Close()
	out := []bagSlot{}
	for rows.Next() {
		var s bagSlot
		must(t, rows.Scan(&s.Slot, &s.Item, &s.Count, &s.Level))
		out = append(out, s)
	}
	must(t, rows.Err())
	return out
}

// memoryBag 单独读取玩家视图，可在尚未刷盘时与库内快照交叉检查。
func (b *bagPlayer) memoryBag(t *testing.T, kind int32, want ...bagSlot) {
	t.Helper()
	var rsp p.BagListResponse
	request(t, b.d.ws, "game.bag.list", &p.BagListRequest{BagType: kind}, &rsp)
	var got []bagSlot
	for _, s := range rsp.Items {
		if s.BagType != kind {
			t.Fatal("WS 返回了其他类型的背包")
		}
		got = append(got, bagSlot{s.Slot, s.ItemId, s.Count, s.EnhanceLevel})
	}
	if !slices.Equal(got, want) {
		t.Fatal("玩家背包与预期槽位不一致")
	}
}

// checkBag 两个视图均与独立预期比对，不能因二者同时漏写而通过。
func (b *bagPlayer) checkBag(t *testing.T, kind int32, want ...bagSlot) {
	t.Helper()
	if !slices.Equal(b.storedBag(t, kind), want) {
		t.Fatal("数据库背包与预期槽位不一致")
	}
	if b.d != nil {
		b.memoryBag(t, kind, want...)
	}
}

// bagOrder 保留首次预览生成的原单。改参数、换人或换头的反例都不覆盖原单。
type bagOrder struct {
	*bagPlayer
	u              opsUser
	kind           int32
	path, op, hash string
	body           opsBody
}

// bagRequest 沿用具名登录与独立目标，不能用测试特权绕过 HTTP 和 game 鉴权。
func (b *bagPlayer) bagRequest(t *testing.T, u opsUser, path string, body opsBody) *http.Request {
	t.Helper()
	r := b.prepare(t, u, "player/bag/"+path, body)
	r.Header.Set("X-GM-User-Id", u.id)
	r.Header.Set("X-GM-Route", b.route)
	r.Header.Set("X-GM-Target", b.target)
	return r
}

// preview 核对顶层字段、显式零槽、十进制长编号、预览归属和刷盘后的全包摘要。
func (b *bagPlayer) preview(t *testing.T, u opsUser, kind int32, move ...int32) bagOrder {
	t.Helper()
	o := bagOrder{bagPlayer: b, u: u, kind: kind, path: "clear", op: "player.bag.clear", body: opsBody{"playerId": opsID(b.id), "bagType": kind}}
	phrase := "确认清空"
	if len(move) == 2 {
		o.path, o.op, phrase = "move-slot", "player.bag.move", "确认移动"
		o.body["fromSlot"], o.body["toSlot"] = move[0], move[1]
	}
	// 预览可以先刷玩家已有的脏数据，但不能写操作审计或抢占确认回执。
	logs := rowsOf(t, b.p.DB, "SELECT * FROM gm_ops_logs")
	receipts := rowsOf(t, b.p.DB, "SELECT * FROM gm_ops_receipts")
	r := b.execute(t, b.bagRequest(t, u, o.path+"/preview", o.body))
	r.expect(t, 200, 0)
	if !slices.Equal(logs, rowsOf(t, b.p.DB, "SELECT * FROM gm_ops_logs")) || !slices.Equal(receipts, rowsOf(t, b.p.DB, "SELECT * FROM gm_ops_receipts")) {
		t.Fatal("预览写入审计或确认回执")
	}
	var v struct {
		PreviewID, PlayerID, TargetID, NodeID, OperatorID, SnapshotHash, ConfirmName, ConfirmPhrase, Summary, ExpiresAt string
		BagType                                                                                                         int32
		FromSlot, ToSlot                                                                                                *int32
	}
	raw, err := json.Marshal(b.storedBag(t, kind))
	must(t, err)
	o.hash = sumBytes(raw)
	if json.Unmarshal(r.raw, &v) != nil || !strings.HasPrefix(v.PreviewID, b.target+":") || len(v.PreviewID) != 101 || v.TargetID != b.target || v.NodeID != "10001" || v.PlayerID != opsID(b.id) || v.BagType != kind || v.SnapshotHash != o.hash || v.Summary == "" || v.ConfirmPhrase != phrase {
		t.Fatal("预览目标、摘要、确认内容或编号错误")
	}
	if len(move) == 2 {
		if v.FromSlot == nil || v.ToSlot == nil || *v.FromSlot != move[0] || *v.ToSlot != move[1] {
			t.Fatal("改槽预览遗漏或改变起止槽")
		}
	} else {
		if v.ConfirmName != b.name || v.OperatorID != u.id || v.FromSlot != nil || v.ToSlot != nil {
			t.Fatal("清包预览未绑定角色与操作者")
		}
		o.body["confirmName"] = b.name
	}
	b.rows(t, 1, `SELECT COUNT(*) FROM gm_ops_previews WHERE preview_id=? AND target_id=? AND node_id='10001'
 AND operator_id=? AND operator_username=? AND op=? AND target_player_id=? AND target_uid=? AND bag_type=?
 AND snapshot_hash=? AND status='pending' AND used_at IS NULL AND expires_at>created_at
 AND UNIX_TIMESTAMP(expires_at)=? AND JSON_UNQUOTE(JSON_EXTRACT(snapshot_json,'$.summary'))=?`,
		v.PreviewID, b.target, u.id, u.name, o.op, b.id, b.uid, kind, o.hash, v.ExpiresAt, v.Summary)
	o.body["requestId"], o.body["previewId"], o.body["confirmText"] = b.requestID(), v.PreviewID, phrase
	return o
}

// confirm 每次构造独立请求体，重放不复用已耗尽的 Body。
func (o bagOrder) confirm(t *testing.T) *http.Request {
	t.Helper()
	return o.bagRequest(t, o.u, o.path+"/confirm", o.body)
}

// unchanged 对比拒绝前后的完整库存、预览和回执，允许拒绝审计另行追加。
func (b *bagPlayer) unchanged(t *testing.T) snapshot {
	t.Helper()
	return snapshot{
		"inventory": strings.Join(rowsOf(t, b.p.DB, "SELECT * FROM inventory_items WHERE player_id=?", b.id), "\n"),
		"previews":  strings.Join(rowsOf(t, b.p.DB, "SELECT * FROM gm_ops_previews"), "\n"),
		"receipts":  strings.Join(rowsOf(t, b.p.DB, "SELECT * FROM gm_ops_receipts"), "\n"),
		"success":   strings.Join(rowsOf(t, b.p.DB, "SELECT * FROM gm_ops_logs WHERE result_code=0"), "\n"),
	}
}

// reject 同时检查拒绝原因、脱敏及未产生任何部分成功。
func (b *bagPlayer) reject(t *testing.T, r *http.Request, httpCode, code int) {
	t.Helper()
	before := b.unchanged(t)
	result := b.execute(t, r)
	result.expect(t, httpCode, code)
	if len(result.fields) != 2 || result.fields["message"] == nil {
		t.Fatal("背包拒绝响应暴露了额外字段")
	}
	compare(t, before, b.unchanged(t))
}

// committed 在独立连接上确认唯一业务审计、预览消费及回执三者已经关联。
func (o bagOrder) committed(t *testing.T) {
	t.Helper()
	o.rows(t, 1, `SELECT COUNT(*) FROM gm_ops_receipts r JOIN gm_ops_logs l ON l.id=r.audit_id
 JOIN gm_ops_previews p ON p.preview_id=? AND p.status='used' AND p.used_at IS NOT NULL
 WHERE r.request_id=? AND r.operator_id=? AND r.operator_username=? AND r.target_id=? AND r.node_id='10001'
 AND r.target_player_id=? AND r.result_code=0 AND r.op=? AND r.op=p.op AND l.action=r.op AND l.result_code=0
 AND l.operator=r.operator_username AND l.target_uid=? AND l.target_player_id=r.target_player_id
 AND LOCATE(r.request_id,l.detail)>0 AND LOCATE(p.preview_id,l.detail)>0 AND LOCATE(p.snapshot_hash,l.detail)>0`,
		o.body["previewId"], o.body["requestId"], o.u.id, o.u.name, o.target, o.id, o.op, o.uid)
	o.rows(t, 1, "SELECT COUNT(*) FROM gm_ops_logs WHERE action=? AND result_code=0 AND LOCATE(?,detail)>0", o.op, o.body["requestId"])
}

// success 逐项核对业务结果，去掉 HTTP 信封后与原始持久化回执作 JSON 语义比较。
func (o bagOrder) success(t *testing.T, r opsHTTP, action string, slots, count int) {
	t.Helper()
	r.expect(t, 200, 0)
	var v struct {
		RequestID, PlayerID, PreviewID, SnapshotHash, RemovedItemCount, Action string
		BagType                                                                int32
		FromSlot, ToSlot, RemovedSlots                                         *int32
	}
	if json.Unmarshal(r.raw, &v) != nil || v.RequestID != o.body["requestId"] || v.PreviewID != o.body["previewId"] || v.PlayerID != opsID(o.id) || v.BagType != o.kind || v.SnapshotHash != o.hash || v.Action != action {
		t.Fatal("确认结果未绑定原预览、编号和操作")
	}
	if action == "" {
		if v.RemovedSlots == nil || int(*v.RemovedSlots) != slots || v.RemovedItemCount != strconv.Itoa(count) {
			t.Fatal("清包槽数或总数与实物不符")
		}
	} else if v.FromSlot == nil || v.ToSlot == nil || *v.FromSlot != o.body["fromSlot"] || *v.ToSlot != o.body["toSlot"] {
		t.Fatal("改槽回执缺失或改变起止槽")
	}
	o.committed(t)
	var stored string
	must(t, o.p.QueryRow("SELECT response FROM gm_ops_receipts WHERE request_id=?", v.RequestID).Scan(&stored))
	var got, want opsBody
	must(t, json.Unmarshal(r.raw, &got))
	must(t, json.Unmarshal([]byte(stored), &want))
	delete(got, "code")
	delete(got, "message")
	if !reflect.DeepEqual(got, want) {
		t.Fatal("HTTP 业务响应偏离已持久化回执")
	}
}

// bagPreview 覆盖 OPS-01。由玩家真实改槽使两类旧预览同时失效，先刷盘再统计拒绝零写。
func (g *opsGM) bagPreview(t *testing.T) {
	g.contextFor(t, g.manager, true)
	b := g.bagOnline(t, 2, bagSlot{0, 1001, 4, 0})
	clear := b.preview(t, g.manager, 2)
	move := b.preview(t, g.manager, 2, 0, 31)
	for _, args := range []opsBody{
		{"bagType": 2, "toSlot": 1}, {"bagType": 2, "fromSlot": 0, "toSlot": 32}, {"bagType": 2, "fromSlot": 1, "toSlot": 0}, {"bagType": 9999, "fromSlot": 0, "toSlot": 1},
	} {
		args["playerId"] = opsID(b.id)
		b.reject(t, b.bagRequest(t, g.manager, "move-slot/preview", args), 400, 40030)
	}
	request(t, b.d.ws, "game.bag.move", &p.BagMoveRequest{BagType: 2, FromSlot: 0, ToSlot: 1}, &p.BagListResponse{})
	b.memoryBag(t, 2, bagSlot{1, 1001, 4, 0})
	fresh := b.preview(t, g.manager, 2)
	b.checkBag(t, 2, bagSlot{1, 1001, 4, 0})
	b.reject(t, clear.confirm(t), 409, 40081)
	b.reject(t, move.confirm(t), 409, 40081)
	for header, value := range map[string]string{"X-GM-Target": token(32), "X-GM-Route": g.route + "-other"} {
		r := fresh.confirm(t)
		r.Header.Set(header, value)
		b.reject(t, r, 409, 40081)
	}
	for k, v := range map[string]string{"confirmName": "other", "confirmText": "确认移动"} {
		wrong := fresh
		wrong.body = maps.Clone(fresh.body)
		wrong.body[k] = v
		b.reject(t, wrong.confirm(t), 400, 40030)
	}
	other := fresh
	other.u = g.seed(t, g.role(t, "player.bag.clear"))
	b.reject(t, other.confirm(t), 409, 40081)
	other.u = g.operator
	b.reject(t, other.confirm(t), 403, 40032)
	execSQL(t, g.p.DB, "UPDATE accounts SET banned=1,banned_until=0 WHERE uid=?", b.uid)
	b.reject(t, fresh.confirm(t), 409, 40081)
	execSQL(t, g.p.DB, "UPDATE accounts SET banned=0 WHERE uid=?", b.uid)
	execSQL(t, g.p.DB, "UPDATE gm_ops_previews SET expires_at=NOW(3)-INTERVAL 1 MINUTE WHERE preview_id=?", fresh.body["previewId"])
	b.reject(t, fresh.confirm(t), 410, 40080)
	b.checkBag(t, 2, bagSlot{1, 1001, 4, 0})
}

// lockPreview 用专属事务制造行锁屏障。失败退出也必须先释放锁再撤触发器。
func (o bagOrder) lockPreview(t *testing.T) func() {
	t.Helper()
	tx, err := o.p.Begin()
	must(t, err)
	release := sync.OnceFunc(func() { must(t, tx.Rollback()) })
	t.Cleanup(release)
	var id string
	must(t, tx.QueryRow("SELECT preview_id FROM gm_ops_previews WHERE preview_id=? FOR UPDATE", o.body["previewId"]).Scan(&id))
	return release
}

// waitBagLock 只有指定库和账号实际进入行锁等待才允许释放屏障。
func (b *bagPlayer) waitBagLock(t *testing.T, table, user string) {
	t.Helper()
	awaitOps(t, "背包验收行锁 "+table, func() bool {
		var n int
		must(t, b.p.admin.QueryRow(`SELECT COUNT(*) FROM performance_schema.data_locks l
 JOIN performance_schema.threads th ON th.THREAD_ID=l.THREAD_ID
 WHERE l.OBJECT_SCHEMA=? AND l.OBJECT_NAME=? AND l.LOCK_STATUS='WAITING' AND th.PROCESSLIST_USER=?`,
			b.p.name, table, user).Scan(&n))
		return n > 0
	})
}

// unresolvedGrant 在隔离库阻断真实附件入账。领取事务持有收件行，另一连接排队临时移走
// 同一收件行，回滚后 Actor 无法用该行定案。还原行后必须能消解 pending 并沿用原预览。
func (o bagOrder) unresolvedGrant(t *testing.T) {
	t.Helper()
	sent := o.getMail(t, o.manager, "mail/send", opsBody{"requestId": o.requestID(), "playerId": opsID(o.id), "title": "待核对", "content": "隔离领取", "days": 3, "items": []opsBody{{"itemId": 1002, "count": 1}}})
	mid, err := strconv.ParseInt(sent.PlayerMailID, 10, 64)
	must(t, err)
	o.rows(t, 1, "SELECT COUNT(*) FROM player_mails WHERE id=? AND player_id=? AND claimed_at IS NULL", mid, o.id)
	name := "block" + token(5)
	key := hex.EncodeToString([]byte(o.body["previewId"].(string)))
	execSQL(t, o.p.DB, `CREATE TRIGGER `+name+` BEFORE INSERT ON mail_claim_logs FOR EACH ROW
 BEGIN DECLARE v BIGINT;
 IF NEW.player_mail_id=`+opsID(mid)+` THEN
 SELECT operator_id INTO v FROM gm_ops_previews WHERE preview_id=CONVERT(0x`+key+` USING utf8mb4) FOR UPDATE;
 SIGNAL SQLSTATE '45000' SET MESSAGE_TEXT='`+faultText+`';
 END IF; END`)
	drop := sync.OnceFunc(func() { execSQL(t, o.p.DB, "DROP TRIGGER "+name) })
	defer drop()
	release := o.lockPreview(t)
	defer release()
	claim := make(chan string, 1)
	go func() {
		_, e := o.d.ws.Request("game.mail.take", &p.MailRequest{Id: mid})
		claim <- status(e)
	}()
	o.waitBagLock(t, "gm_ops_previews", o.pu["10001"].User)
	var owner string
	must(t, o.p.QueryRow("SELECT SUBSTRING_INDEX(USER(),'@',1)").Scan(&owner))
	const missing int64 = 90071992547409224
	o.rows(t, 0, "SELECT COUNT(*) FROM players WHERE player_id=?", missing)
	moved := make(chan error, 1)
	go func() {
		_, e := o.p.Exec("UPDATE player_mails SET player_id=? WHERE id=? AND player_id=?", missing, mid, o.id)
		moved <- e
	}()
	o.waitBagLock(t, "player_mails", owner)
	release()
	must(t, <-moved)
	restore := sync.OnceFunc(func() {
		execSQL(t, o.p.DB, "UPDATE player_mails SET player_id=? WHERE id=? AND player_id=?", o.id, mid, missing)
	})
	defer restore()
	if got := <-claim; got != "40076" {
		t.Fatal("领取未命中回滚故障", got)
	}
	drop()
	o.rows(t, 1, "SELECT COUNT(*) FROM player_mails WHERE id=? AND player_id=? AND claimed_at IS NULL", mid, missing)
	o.rows(t, 0, "SELECT COUNT(*) FROM mail_claim_logs WHERE player_mail_id=?", mid)
	o.rows(t, 0, "SELECT COUNT(*) FROM inventory_items WHERE player_id=? AND item_id=1002", o.id)
	if _, e := o.d.ws.Request("game.bag.list", &p.BagListRequest{BagType: o.kind}); status(e) != "40020" {
		t.Fatal("玩家端未观察到未决发奖")
	}
	o.reject(t, o.confirm(t), 409, 40082)
	o.reject(t, o.bagRequest(t, o.manager, "clear/preview", opsBody{"playerId": opsID(o.id), "bagType": o.kind}), 409, 40082)
	restore()
	o.rows(t, 1, "SELECT COUNT(*) FROM player_mails WHERE id=? AND player_id=? AND claimed_at IS NULL", mid, o.id)
}

// bagActor 覆盖 OPS-02。先证明真实脏包尚未入库，再验证部分合并、清空及再次刷盘不会复活旧槽。
func (g *opsGM) bagActor(t *testing.T) {
	b := g.bagOnline(t, 2)
	// 玩家单次只能添加一栈，分别填满首格和写入第二格。
	for _, n := range []int32{99, 4} {
		request(t, b.d.ws, "game.bag.add", &p.BagAddRequest{BagType: 2, ItemId: 1001, Count: n}, &p.BagListResponse{})
	}
	b.memoryBag(t, 2, bagSlot{0, 1001, 99, 0}, bagSlot{1, 1001, 4, 0})
	if len(b.storedBag(t, 2)) != 0 {
		t.Fatal("未观察到在线脏包，不能验证预览刷盘")
	}
	merge := b.preview(t, g.manager, 2, 0, 1)
	b.checkBag(t, 2, bagSlot{0, 1001, 99, 0}, bagSlot{1, 1001, 4, 0})
	merge.success(t, g.execute(t, merge.confirm(t)), "merge", 0, 0)
	b.checkBag(t, 2, bagSlot{0, 1001, 4, 0}, bagSlot{1, 1001, 99, 0})
	clear := b.preview(t, g.manager, 2)
	clear.unresolvedGrant(t)
	b.checkBag(t, 2, bagSlot{0, 1001, 4, 0}, bagSlot{1, 1001, 99, 0})
	clear.success(t, g.execute(t, clear.confirm(t)), "", 2, 103)
	b.checkBag(t, 2)
	empty := b.preview(t, g.manager, 2)
	empty.success(t, g.execute(t, empty.confirm(t)), "", 0, 0)
	request(t, b.d.ws, "game.bag.add", &p.BagAddRequest{BagType: 2, ItemId: 1001, Count: 2}, &p.BagListResponse{})
	b.preview(t, g.manager, 2)
	// 重放旧的清包单必须返回当时总数，不能再清掉后来取得的物品。
	clear.success(t, g.execute(t, clear.confirm(t)), "", 2, 103)
	b.checkBag(t, 2, bagSlot{0, 1001, 2, 0})

	// 独立的未登录角色，装备换槽后首次登录必须从库读到正确的强化等级和其他背包。
	cold := &bagPlayer{opsGM: g, id: 90071992547409221, uid: 90071992547409220, name: "o" + token(5)}
	nick := "u" + token(5)
	pw, err := bcrypt.GenerateFromPassword([]byte(g.password), bcrypt.MinCost)
	must(t, err)
	execSQL(t, g.p.DB, "INSERT INTO accounts(uid,nickname,password,created_at) VALUES(?,?,?,NOW(3))", cold.uid, nick, string(pw))
	execSQL(t, g.p.DB, "INSERT INTO players(player_id,uid,name,active_name,created_at) VALUES(?,?,?,?,NOW(3))", cold.id, cold.uid, cold.name, cold.name)
	cold.seedBag(t, 4, bagSlot{0, 2001, 1, 3}, bagSlot{31, 2002, 1, 7})
	cold.seedBag(t, 2, bagSlot{0, 1001, 2, 0})
	swap := cold.preview(t, g.manager, 4, 0, 31)
	swap.success(t, g.execute(t, swap.confirm(t)), "swap", 0, 0)
	cold.checkBag(t, 4, bagSlot{0, 2002, 1, 7}, bagSlot{31, 2001, 1, 3})
	clear = cold.preview(t, g.manager, 2)
	clear.success(t, g.execute(t, clear.confirm(t)), "", 1, 2)
	cold.checkBag(t, 2)
	cold.d = g.bind(t, opsGates["kick_old"], nick, "d"+token(5), cold.uid, false)
	enterPlayer(t, cold.d, cold.id)
	cold.checkBag(t, 4, bagSlot{0, 2002, 1, 7}, bagSlot{31, 2001, 1, 3})
	cold.checkBag(t, 2)
}

// sendConfirm 从主协程构造真实请求、核验响应。后台协程不调用 testing.T。
func (o bagOrder) sendConfirm(t *testing.T, req *http.Request) func() (*http.Response, error) {
	t.Helper()
	done := make(chan struct{})
	var resp *http.Response
	var err error
	go func() {
		defer close(done)
		resp, err = o.client.Do(req)
	}()
	t.Cleanup(func() {
		<-done
		if resp != nil {
			resp.Body.Close()
		}
	})
	return func() (*http.Response, error) {
		<-done
		return resp, err
	}
}

// lostReply 在本轮 miniredis 仅阻塞该角色该包的提交后 DEL，仍由真实 Redis 协议处理命令。
// 断开 HTTP 客户端和真实 Actor 超时分别测试。后者用行锁消耗部分 3 秒 Actor 时限，
// 使 2 秒 Redis 读等待跨过调用时限。
// 必须在释放 DEL 之前独立读到已提交的回执及库存，不能把提交前失败误作丢回包。
func (o bagOrder) lostReply(t *testing.T, timeout bool, want ...bagSlot) {
	t.Helper()
	hit, unblock := make(chan struct{}), make(chan struct{})
	notify := sync.OnceFunc(func() { close(hit) })
	key := o.prefix + ":bag:player:" + opsID(o.id) + ":" + strconv.Itoa(int(o.kind))
	o.redis.Server().SetPreHook(func(_ *server.Peer, cmd string, args ...string) bool {
		if strings.EqualFold(cmd, "srem") && len(args) == 2 {
			o.removed.Store(args[0]+"/"+args[1], true)
		}
		if strings.EqualFold(cmd, "del") && len(args) == 1 && args[0] == key {
			notify()
			select {
			case <-unblock:
			case <-time.After(10 * time.Second):
			}
		}
		return false
	})
	defer o.installFaults()
	defer close(unblock)
	release := o.lockPreview(t)
	defer release()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req := o.confirm(t).WithContext(ctx)
	read := o.sendConfirm(t, req)
	o.waitBagLock(t, "gm_ops_previews", o.pu["10001"].User)
	if timeout {
		time.Sleep(1400 * time.Millisecond)
	}
	release()
	select {
	case <-hit:
		o.committed(t)
		if !slices.Equal(o.storedBag(t, o.kind), want) {
			t.Fatal("等待回包时数据库未提交预期槽位")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("未命中提交后缓存失效，无法证明丢回包")
	}
	if !timeout {
		cancel()
		if resp, err := read(); resp != nil || !errors.Is(err, context.Canceled) {
			t.Fatal("未能在已提交且未返回时终止 HTTP 请求")
		}
		return
	}
	resp, err := read()
	o.decode(t, req, resp, err).expect(t, 409, 40083)
}

// doubleClick 两份同号请求都必须经 GM 转发到真实 game 后再放开第一笔，保证不是顺序重放。
func (o bagOrder) doubleClick(t *testing.T) {
	t.Helper()
	sub, err := o.nc.SubscribeSync(o.route)
	must(t, err)
	defer sub.Unsubscribe()
	must(t, o.nc.FlushTimeout(2*time.Second))
	release := o.lockPreview(t)
	defer release()
	r1, r2 := o.confirm(t), o.confirm(t)
	first := o.sendConfirm(t, r1)
	o.waitBagLock(t, "gm_ops_previews", o.pu["10001"].User)
	second := o.sendConfirm(t, r2)
	for range 2 {
		m, e := sub.NextMsg(time.Second)
		if e != nil || !bytes.Contains(m.Data, []byte(o.body["requestId"].(string))) {
			t.Fatal("未观察到两个同号并发转发")
		}
	}
	release()
	resp, err := first()
	o.success(t, o.decode(t, r1, resp, err), "move", 0, 0)
	resp, err = second()
	o.success(t, o.decode(t, r2, resp, err), "move", 0, 0)
}

// busyReceipt 用另一事务持有同号回执，真实锁读超时必须报告处理中，不能误报异参或重新执行。
func (o bagOrder) busyReceipt(t *testing.T) {
	t.Helper()
	before := o.unchanged(t)
	tx, err := o.p.Begin()
	must(t, err)
	defer tx.Rollback()
	var id string
	must(t, tx.QueryRow("SELECT request_id FROM gm_ops_receipts WHERE request_id=? FOR UPDATE", o.body["requestId"]).Scan(&id))
	req := o.confirm(t)
	read := o.sendConfirm(t, req)
	o.waitBagLock(t, "gm_ops_receipts", o.pu["10001"].User)
	resp, err := read()
	r := o.decode(t, req, resp, err)
	must(t, tx.Rollback())
	if r.status != 409 || r.code != 40084 {
		t.Errorf("同号回执锁等待预期 409/40084，实际 %d/%d", r.status, r.code)
	}
	compare(t, before, o.unchanged(t))
	o.success(t, o.execute(t, o.confirm(t)), "move", 0, 0)
}

// bagReplay 覆盖 OPS-03 及 OPS-04 背包部分。首次已提交的原单永远只读回执，
// 审计或回执插入失败必须保持原预览和玩家内存，解除故障后原号可以继续提交。
func (g *opsGM) bagReplay(t *testing.T) {
	b := g.bagOnline(t, 2, bagSlot{0, 1001, 6, 0})
	order := b.preview(t, g.manager, 2, 0, 1)
	order.doubleClick(t)
	b.checkBag(t, 2, bagSlot{1, 1001, 6, 0})
	lost := b.preview(t, g.manager, 2, 1, 2)
	lost.lostReply(t, false, bagSlot{2, 1001, 6, 0})
	b.checkBag(t, 2, bagSlot{2, 1001, 6, 0})
	before := b.unchanged(t)
	for _, o := range []bagOrder{lost, order} {
		o.success(t, g.execute(t, o.confirm(t)), "move", 0, 0)
		wrong := o
		wrong.body = maps.Clone(o.body)
		wrong.body["toSlot"] = int32(3)
		b.reject(t, wrong.confirm(t), 409, 40082)
		wrong.body = maps.Clone(o.body)
		wrong.body["requestId"] = g.requestID()
		b.reject(t, wrong.confirm(t), 410, 40080)
	}
	compare(t, before, b.unchanged(t))
	b.checkBag(t, 2, bagSlot{2, 1001, 6, 0})

	for i, table := range []string{"gm_ops_receipts", "gm_ops_logs"} {
		from := int32(2 + i)
		o := b.preview(t, g.manager, 2, from, from+1)
		drop := opsTrigger(t, g.p, table)
		mark := g.p.mark(t)
		b.reject(t, o.confirm(t), 503, 40090)
		var hits int
		must(t, g.p.admin.QueryRow("SELECT COUNT(*) FROM mysql.general_log WHERE event_time>=? AND user_host LIKE ? AND command_type IN ('Execute','Query') AND LOWER(REPLACE(CONVERT(argument USING utf8mb4),CHAR(96),'')) LIKE ?", mark, g.pu["10001"].User+"[%", "insert into "+table+"%").Scan(&hits))
		if hits == 0 {
			t.Fatal("game 未实际触发故障", table)
		}
		b.checkBag(t, 2, bagSlot{from, 1001, 6, 0})
		drop()
		o.success(t, g.execute(t, o.confirm(t)), "move", 0, 0)
		b.checkBag(t, 2, bagSlot{from + 1, 1001, 6, 0})
	}
	if !t.Failed() {
		t.Log("双击、提交后断开 HTTP、同异参重放、回执和审计回滚均已核对")
	}
	lost.busyReceipt(t)
	// 最后单独触发 Actor 超时。即使业务只提交一次，原单或玩家无法继续操作也要报错。
	timeout := b.preview(t, g.manager, 2, 4, 5)
	timeout.lostReply(t, true, bagSlot{5, 1001, 6, 0})
	before = b.unchanged(t)
	retry := g.execute(t, timeout.confirm(t))
	if retry.status != 200 || retry.code != 0 {
		t.Errorf("提交后 40083，原单重试预期 200/0，实际 %d/%d", retry.status, retry.code)
	} else {
		timeout.success(t, retry, "move", 0, 0)
	}
	compare(t, before, b.unchanged(t))
	b.checkBag(t, 2, bagSlot{5, 1001, 6, 0})
}
