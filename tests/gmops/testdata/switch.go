package main

import (
	"bytes"
	"encoding/json"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
)

const switchRoot = "ops/switches"

// globalOrder 沿用夹具产生的标准 UUID，开关与批次使用 gm 前缀，兑换使用 UID。
func (g *opsGM) globalOrder(prefix string) string {
	_, id, _ := strings.Cut(g.requestID(), ":")
	return prefix + ":" + id
}

// switchBody 每次新建一张操作单，重试直接复用原始正文。
func (g *opsGM) switchBody(version int64, enabled bool, from, until int64) opsBody {
	return opsBody{"requestId": g.globalOrder("gm"), "reason": "隔离活动" + token(4), "enabled": enabled, "expectedVersion": opsID(version), "startsAt": opsID(from), "endsAt": opsID(until)}
}

// switchReply 保留 false 与字段缺失的区别，协议中的 int64 必须是十进制串。
type switchReply struct {
	Key, RequestID, Version, StartsAt, EndsAt, Reason, UpdatedBy, UpdatedAt string
	Enabled, Effective                                                      *bool
}

// readSwitch 同时查单条和两种列表；用独立连接和 game 账号 SQL 日志确认每次真正回源。
func (g *opsGM) readSwitch(t *testing.T, user opsUser, b opsBody, version int64, effective bool) {
	t.Helper()
	for _, path := range []string{switchRoot + "/" + g.switchKey, switchRoot + "?key=" + g.switchKey, switchRoot} {
		mark := g.p.mark(t)
		r := g.call(t, user, path, nil)
		r.expect(t, 200, 0)
		var row switchReply
		if strings.HasPrefix(path, switchRoot+"/") {
			must(t, json.Unmarshal(r.raw, &row))
		} else {
			var list []switchReply
			if json.Unmarshal(r.fields["list"], &list) != nil || len(list) != 1 {
				t.Fatal("开关列表未返回唯一已登记的活动")
			}
			row = list[0]
		}
		if row.Key != g.switchKey || row.Version != opsID(version) || row.Enabled == nil || row.Effective == nil || *row.Enabled != b["enabled"] || *row.Effective != effective ||
			row.StartsAt != b["startsAt"] || row.EndsAt != b["endsAt"] || row.Reason != b["reason"] || row.UpdatedBy != g.manager.name || row.UpdatedAt == "" || row.UpdatedAt == "0" {
			t.Fatal("开关权威读取内容或生效状态不符", path)
		}
		var hits int
		must(t, g.p.admin.QueryRow("SELECT COUNT(*) FROM mysql.general_log WHERE event_time>=? AND user_host LIKE ? AND command_type IN ('Execute','Query') AND LOWER(CONVERT(argument USING utf8mb4)) LIKE 'select%ops_switches%'", mark, g.pu["10001"].User+"[%").Scan(&hits))
		if hits == 0 {
			t.Fatal("未观察到 game 实际查询活动开关", path)
		}
	}
}

// checkSwitchWrite 逐版核对 HTTP、同单回执、审计及真实落库状态，防止冲突覆盖获胜者。
func (g *opsGM) checkSwitchWrite(t *testing.T, r opsHTTP, b opsBody, version int64, effective bool) {
	t.Helper()
	r.expect(t, 200, 0)
	var detail, raw string
	must(t, g.p.QueryRow("SELECT l.detail,r.response FROM gm_ops_receipts r JOIN gm_ops_logs l ON l.id=r.audit_id WHERE r.op='ops.switch.set' AND l.action=r.op AND r.result_code=0 AND l.result_code=0 AND r.request_id=? AND r.operator_id=? AND l.operator=? AND r.target_id=? AND r.node_id='10001'", b["requestId"], g.manager.id, g.manager.name, g.target).Scan(&detail, &raw))
	if !strings.Contains(detail, g.switchKey) || !strings.Contains(detail, "version="+opsID(version)) || !strings.Contains(detail, b["reason"].(string)) {
		t.Fatal("活动审计缺少键、版本或原因")
	}
	var updated string
	for _, data := range [][]byte{r.raw, []byte(raw)} {
		var row switchReply
		if json.Unmarshal(data, &row) != nil || row.Key != g.switchKey || row.RequestID != b["requestId"] || row.Version != opsID(version) || row.Enabled == nil || *row.Enabled != b["enabled"] || row.Effective == nil || *row.Effective != effective || row.UpdatedAt == "" || row.UpdatedAt == "0" || updated != "" && updated != row.UpdatedAt {
			t.Fatal("开关写入回执与原单不符")
		}
		updated = row.UpdatedAt
	}
	g.rows(t, 1, "SELECT COUNT(*) FROM ops_switches WHERE switch_key=? AND enabled=? AND version=? AND reason=? AND updated_by=? AND (starts_at IS NULL)=? AND (ends_at IS NULL)=?", g.switchKey, b["enabled"], version, b["reason"], g.manager.name, b["startsAt"] == "0", b["endsAt"] == "0")
	g.rows(t, int(version), "SELECT COUNT(*) FROM gm_ops_logs WHERE action='ops.switch.set' AND result_code=0")
	g.rows(t, int(version), "SELECT COUNT(*) FROM gm_ops_receipts WHERE op='ops.switch.set' AND result_code=0")
}

// raceSwitch 首先锁住已存在的行，在本轮 NATS 实际观察到两张不同操作单后放行。
// 两次请求都用同一个旧版本，但写入不同原因，必须只有获胜者留下新版本与成功回执。
func (g *opsGM) raceSwitch(t *testing.T, path string, version int64) opsBody {
	t.Helper()
	tx, err := g.p.Begin()
	must(t, err)
	defer tx.Rollback()
	var v int64
	must(t, tx.QueryRow("SELECT version FROM ops_switches WHERE switch_key=? FOR UPDATE", g.switchKey).Scan(&v))
	if v != version {
		t.Fatal("并发前的开关版本不符")
	}
	sub, err := g.nc.SubscribeSync(g.route)
	must(t, err)
	defer sub.Unsubscribe()
	must(t, g.nc.FlushTimeout(time.Second))
	type reply struct {
		idx      int
		response *http.Response
		err      error
	}
	ch := make(chan reply, 2)
	orders := []opsBody{g.switchBody(v, false, 0, 0), g.switchBody(v, false, 0, 0)}
	var reqs []*http.Request
	seen := map[string]bool{}
	for i, b := range orders {
		req := g.prepare(t, g.manager, path, b)
		reqs = append(reqs, req)
		go func() { r, e := g.client.Do(req); ch <- reply{i, r, e} }()
	}
	for range orders {
		msg, e := sub.NextMsg(2 * time.Second)
		if e != nil {
			break
		}
		for _, b := range orders {
			id := b["requestId"].(string)
			if bytes.Contains(msg.Data, []byte(id)) {
				seen[id] = true
			}
		}
	}
	must(t, tx.Rollback())
	responses := []reply{<-ch, <-ch}
	for _, a := range responses {
		if a.response != nil {
			defer a.response.Body.Close()
		}
	}
	if len(seen) != 2 {
		t.Fatal("行锁释放前未观察到两张并发操作单转发")
	}
	winner := -1
	for _, a := range responses {
		r := g.decode(t, reqs[a.idx], a.response, a.err)
		b := orders[a.idx]
		if r.status == 200 {
			if winner >= 0 {
				t.Fatal("两个同版本请求均成功")
			}
			g.checkSwitchWrite(t, r, b, v+1, false)
			winner = a.idx
		} else {
			r.expect(t, 409, 40088)
			g.rows(t, 0, "SELECT COUNT(*) FROM gm_ops_receipts WHERE request_id=?", b["requestId"])
		}
	}
	if winner < 0 {
		t.Fatal("没有操作单成功更新版本")
	}
	return orders[winner]
}

// switches 从未知键、仅查询身份、版本 0、重放和并发，到 game 时间偏移与库外变更逐步检查。
func (g *opsGM) switches(t *testing.T) {
	key := g.switchKey
	if key == "" {
		t.Fatal("本轮 profile 未登记活动键")
	}
	path := switchRoot + "/" + key
	reader := g.seed(t, g.role(t, "ops.switch.read"))
	g.contextFor(t, reader, false)
	g.contextFor(t, g.manager, true)
	g.call(t, reader, path, nil).expect(t, 404, 40031)
	g.call(t, reader, path+"unknown", nil).expect(t, 400, 40030)
	g.call(t, reader, switchRoot+"?key="+key+"unknown", nil).expect(t, 400, 40030)
	start := time.Now().Unix() + 600
	order := g.switchBody(0, true, start, start+600)
	deny := func(u opsUser, p string, b opsBody, httpCode, code int) {
		t.Helper()
		before := rowsOf(t, g.p.DB, "SELECT * FROM ops_switches")
		g.call(t, u, p, b).expect(t, httpCode, code)
		if !slices.Equal(before, rowsOf(t, g.p.DB, "SELECT * FROM ops_switches")) {
			t.Fatal("拒绝请求修改了开关")
		}
		g.rows(t, 0, "SELECT COUNT(*) FROM gm_ops_receipts WHERE request_id=?", b["requestId"])
	}
	deny(g.manager, path+"unknown", g.switchBody(0, true, 0, 0), 400, 40030)
	deny(g.manager, path, g.switchBody(0, true, start, start), 400, 40030)
	for _, u := range []opsUser{reader, g.operator, {extra: "token"}} {
		deny(u, path, order, 403, 40032)
	}
	invalid := g.prepare(t, g.manager, path, order)
	invalid.Header.Set("X-GM-Target", strings.Repeat("0", 64))
	g.execute(t, invalid).expect(t, 409, 40082)
	g.rows(t, 0, "SELECT COUNT(*) FROM ops_switches")
	g.rows(t, 0, "SELECT COUNT(*) FROM gm_ops_receipts WHERE request_id=?", order["requestId"])
	for range 2 {
		g.checkSwitchWrite(t, g.call(t, g.manager, path, order), order, 1, false)
	}
	bad := maps.Clone(order)
	bad["reason"] = "异参重放"
	g.call(t, g.manager, path, bad).expect(t, 409, 40082)
	deny(g.manager, path, g.switchBody(0, false, 0, 0), 409, 40088)
	deny(g.manager, path, g.switchBody(2, false, 0, 0), 409, 40088)
	g.readSwitch(t, g.operator, order, 1, false)

	// 用本轮真实时间接口跨越同一行的起止时间，无需等待挂钟或修改宿主时钟。
	setBias := func(delta int64) {
		t.Helper()
		r := g.call(t, g.manager, "time", opsBody{"biasSeconds": delta})
		r.expect(t, 200, 0)
		var view struct {
			BiasSeconds int64
			GameUpdated bool
		}
		if json.Unmarshal(r.raw, &view) != nil || !view.GameUpdated || view.BiasSeconds != delta {
			t.Fatal("隔离游戏时钟未同步")
		}
	}
	func() {
		defer setBias(0)
		setBias(900)
		g.readSwitch(t, reader, order, 1, true)
		setBias(1500)
		g.readSwitch(t, reader, order, 1, false)
	}()
	winner := g.raceSwitch(t, path, 1)
	g.readSwitch(t, reader, winner, 2, false)
	// 独立连接改本轮行，值不经过 GM 写入口；下一次查询必须直接反映变化。
	override := maps.Clone(winner)
	override["reason"] = "独立库观察"
	override["enabled"] = true
	execSQL(t, g.p.DB, "UPDATE ops_switches SET reason=?, enabled=1 WHERE switch_key=? AND version=2", override["reason"], key)
	defer execSQL(t, g.p.DB, "UPDATE ops_switches SET reason=?, enabled=0 WHERE switch_key=? AND version=2", winner["reason"], key)
	g.readSwitch(t, reader, override, 2, true)
}
