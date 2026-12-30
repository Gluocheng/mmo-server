package main

import (
	"encoding/json"
	"maps"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

const giftRoot = "giftcode/batches"

var giftPattern = regexp.MustCompile("GC-[0-9A-HJKMNP-TV-Z]{16}")

type giftEntry struct{ CodeID, Code, Status string }
type giftBatch struct {
	BatchID string
	Count   int
	Codes   []giftEntry
}

// giftKeys 前端按原始驼峰字段取值。拒绝下划线标签、缺失零值以及错误大小写。
func giftKeys(t *testing.T, r opsHTTP, list string, fields ...string) {
	t.Helper()
	rows := []map[string]json.RawMessage{r.fields}
	if list != "" {
		if json.Unmarshal(r.fields[list], &rows) != nil || len(rows) == 0 {
			t.Fatal("缺少非空礼包列表", list)
		}
	}
	for _, row := range rows {
		for key := range row {
			if strings.Contains(key, "_") {
				t.Fatal("礼包响应使用了非控制台协议字段")
			}
		}
		for _, name := range fields {
			raw := row[name]
			if len(raw) == 0 || string(raw) == "null" {
				t.Fatal("礼包响应缺少必填字段", name)
			}
			if (name == "codeId" || name == "batchId" || name == "id") && raw[0] != '"' {
				t.Fatal("礼包编号必须是十进制字符串", name)
			}
		}
	}
}

// giftOrder 同一物品输入两次，预期只落一份五件奖励。操作号与真实写入上下文分别核验。
func (g *opsGM) giftOrder(n int) opsBody {
	return opsBody{"requestId": g.globalOrder("gm"), "name": "隔离礼包" + token(5), "count": n, "maxRedemptions": 1, "items": []opsBody{{"itemId": 1002, "count": 2}, {"itemId": 1002, "count": 3}}}
}

// giftState 不把拒绝审计算作业务写入。另比较所有批次、码、库存、流水、附件及收件记录。
func (g *opsGM) giftState(t *testing.T) snapshot {
	t.Helper()
	out := snapshot{}
	for _, table := range []string{"gift_code_batches", "gift_codes", "gift_code_items", "gift_code_redemptions", "gm_ops_receipts", "mails", "mail_attachments", "player_mails", "mail_claim_logs"} {
		out[table] = strings.Join(rowsOf(t, g.p.DB, "SELECT * FROM "+table), "\n")
	}
	out["success"] = strings.Join(rowsOf(t, g.p.DB, "SELECT * FROM gm_ops_logs WHERE action LIKE 'gift%' AND result_code=0"), "\n")
	return out
}

// giftPrivacy 不打印原始错误、码、请求或进程输出。只在本轮隔离库及自建进程内检查。
func (g *opsGM) giftPrivacy(t *testing.T) {
	t.Helper()
	g.rows(t, 0, "SELECT COUNT(*) FROM gm_ops_logs WHERE REGEXP_LIKE(CONCAT_WS('/',operator,action,detail),'GC-[0-9A-HJKMNP-TV-Z]{16}')")
	g.rows(t, 0, "SELECT COUNT(*) FROM mails WHERE REGEXP_LIKE(CONCAT_WS('/',title,content,business_id),'GC-[0-9A-HJKMNP-TV-Z]{16}')")
	for _, p := range g.processes {
		if giftPattern.MatchString(p.output()) {
			t.Error("进程输出出现完整礼包码", p.id)
		}
	}
}

// giftReceipt 核对真实操作者、路由和单号，禁止列表、冲突或重放产生额外成功审计。
func (g *opsGM) giftReceipt(t *testing.T, u opsUser, b opsBody) {
	t.Helper()
	g.rows(t, 1, "SELECT COUNT(*) FROM gm_ops_receipts r JOIN gm_ops_logs l ON l.id=r.audit_id WHERE r.request_id=? AND r.target_id=? AND r.node_id='10001' AND r.operator_id=? AND r.operator_username=? AND r.result_code=0 AND l.operator=r.operator_username AND l.action LIKE 'gift%' AND l.result_code=0", b["requestId"], g.target, u.id, u.name)
}

// createGifts 真实调用批次创建并逐条对照独立查询结果，避免只校验格式或总数。
func (g *opsGM) createGifts(t *testing.T, u opsUser, b opsBody) giftBatch {
	t.Helper()
	r := g.call(t, u, giftRoot, b)
	r.expect(t, 200, 0)
	giftKeys(t, r, "", "batchId", "count", "codes")
	giftKeys(t, r, "codes", "codeId", "code")
	var batch giftBatch
	if json.Unmarshal(r.raw, &batch) != nil || batch.Count != b["count"] || len(batch.Codes) != batch.Count || batch.Count < 1 {
		t.Fatal("创建回执的码数或字段不符")
	}
	id, err := strconv.ParseInt(batch.BatchID, 10, 64)
	if err != nil || id <= 0 || opsID(id) != batch.BatchID {
		t.Fatal("批次编号不是正十进制串")
	}
	g.rows(t, 1, "SELECT COUNT(*) FROM gift_code_batches WHERE id=? AND name=? AND status='active' AND created_by=?", id, b["name"], u.name)
	g.rows(t, batch.Count, "SELECT COUNT(*) FROM gift_codes WHERE batch_id=?", id)
	seen := map[string]bool{}
	for _, c := range batch.Codes {
		if len(c.Code) != 19 || !giftPattern.MatchString(c.Code) || seen[c.Code] {
			t.Fatal("完整码重复或格式错误")
		}
		seen[c.Code] = true
		codeID, e := strconv.ParseInt(c.CodeID, 10, 64)
		if e != nil || codeID <= 0 || opsID(codeID) != c.CodeID {
			t.Fatal("码编号格式错误")
		}
		g.rows(t, 1, "SELECT COUNT(*) FROM gift_codes WHERE id=? AND batch_id=? AND BINARY code=? AND status='active' AND redeemed_count=0 AND max_redemptions=?", codeID, id, c.Code, b["maxRedemptions"])
		g.rows(t, 1, "SELECT COUNT(*) FROM gift_code_items WHERE code_id=?", codeID)
		g.rows(t, 1, "SELECT COUNT(*) FROM gift_code_items WHERE code_id=? AND item_id=1002 AND count=5", codeID)
	}
	g.giftReceipt(t, u, b)
	return batch
}

// giftList 按每页一码跨页检查全部掩码，不依赖后端默认排序。独立导出身份只持有 export 权限。
func (g *opsGM) giftList(t *testing.T, u, exporter opsUser, b giftBatch, name string) {
	t.Helper()
	r := g.call(t, u, giftRoot+"?page=1&pageSize=20", nil)
	r.expect(t, 200, 0)
	giftKeys(t, r, "", "list", "total", "page", "pageSize")
	giftKeys(t, r, "list", "id", "name", "count", "startsAt", "endsAt", "status", "createdBy")
	var batches struct {
		Total          string
		Page, PageSize int
		List           []struct {
			ID, Name, Status, CreatedBy string
			Count                       int
		}
	}
	if giftPattern.Match(r.raw) || json.Unmarshal(r.raw, &batches) != nil || batches.Total != "1" || batches.Page != 1 || batches.PageSize != 20 || len(batches.List) != 1 {
		t.Fatal("批次列表分页或敏感字段错误")
	}
	row := batches.List[0]
	if row.ID != b.BatchID || row.Name != name || row.CreatedBy != u.name || row.Count != b.Count || row.Status != "active" {
		t.Fatal("批次列表与实际创建不一致")
	}
	want := map[string]string{}
	for _, c := range b.Codes {
		want[c.CodeID] = c.Code
	}
	remaining := maps.Clone(want)
	for page := 1; page <= b.Count; page++ {
		r = g.call(t, u, "giftcode/codes?batchId="+b.BatchID+"&pageSize=1&page="+strconv.Itoa(page), nil)
		r.expect(t, 200, 0)
		giftKeys(t, r, "", "list", "total", "page", "pageSize")
		giftKeys(t, r, "list", "codeId", "codeMasked", "redeemedCount", "maxRedemptions", "status")
		var codes struct {
			Total          string
			Page, PageSize int
			List           []struct {
				CodeID, CodeMasked, Status    string
				RedeemedCount, MaxRedemptions *int
			}
		}
		if giftPattern.Match(r.raw) || json.Unmarshal(r.raw, &codes) != nil || codes.Total != strconv.Itoa(b.Count) || codes.Page != page || codes.PageSize != 1 || len(codes.List) != 1 {
			t.Fatal("码列表明文泄漏或分页错误")
		}
		v := codes.List[0]
		code, ok := remaining[v.CodeID]
		if !ok || v.CodeMasked != code[:3]+"****"+code[len(code)-3:] || v.Status != "active" || v.RedeemedCount == nil || *v.RedeemedCount != 0 || v.MaxRedemptions == nil || *v.MaxRedemptions != 1 {
			t.Fatal("列表掩码、库存或唯一性错误")
		}
		delete(remaining, v.CodeID)
	}
	path := giftRoot + "/" + b.BatchID + "/export"
	for _, who := range []opsUser{u, g.operator, {extra: "token"}} {
		denied := g.call(t, who, path, nil)
		denied.expect(t, 403, 40032)
		if giftPattern.Match(denied.raw) {
			t.Fatal("未授权导出泄漏完整码")
		}
	}
	r = g.call(t, exporter, path, nil)
	r.expect(t, 200, 0)
	giftKeys(t, r, "", "batchId", "codes")
	giftKeys(t, r, "codes", "codeId", "code", "status")
	var out giftBatch
	if json.Unmarshal(r.raw, &out) != nil || out.BatchID != b.BatchID || len(out.Codes) != b.Count {
		t.Fatal("导出批次或数量不符")
	}
	for _, c := range out.Codes {
		if code, ok := want[c.CodeID]; !ok || code != c.Code || c.Status != "active" {
			t.Fatal("导出包含错误批次、重复或不符的码")
		}
		delete(want, c.CodeID)
	}
}

// gift 使用两个仅有单项权限的具名用户，覆盖超限、错误道具、换目标、导出隔离和停用后拒绝兑换。
func (g *opsGM) gift(t *testing.T) {
	defer g.giftPrivacy(t)
	manage := g.seed(t, g.role(t, "giftcode.manage"))
	exporter := g.seed(t, g.role(t, "giftcode.export"))
	g.contextFor(t, manage, true)
	g.contextFor(t, exporter, false)
	before := g.giftState(t)
	order := g.giftOrder(3)
	for _, u := range []opsUser{g.operator, exporter, {extra: "token"}} {
		g.call(t, u, giftRoot, nil).expect(t, 403, 40032)
		g.call(t, u, giftRoot, order).expect(t, 403, 40032)
	}
	wrong := g.prepare(t, manage, giftRoot, order)
	wrong.Header.Set("X-GM-Target", strings.Repeat("0", 64))
	g.execute(t, wrong).expect(t, 409, 40082)
	invalid := g.giftOrder(1)
	invalid["items"] = []opsBody{{"itemId": 2147483647, "count": 1}}
	for _, bad := range []opsBody{g.giftOrder(10001), g.giftOrder(0), invalid} {
		g.call(t, manage, giftRoot, bad).expect(t, 400, 40030)
	}
	compare(t, before, g.giftState(t))
	batch := g.createGifts(t, manage, order)
	created := g.giftState(t)
	retry := g.call(t, manage, giftRoot, order)
	retry.expect(t, 200, 0)
	var same giftBatch
	if json.Unmarshal(retry.raw, &same) != nil || same.BatchID != batch.BatchID || same.Count != batch.Count {
		t.Fatal("重试丢失原批次")
	}
	other := maps.Clone(order)
	other["name"] = "同号不同批次"
	g.call(t, manage, giftRoot, other).expect(t, 409, 40082)
	compare(t, created, g.giftState(t))
	g.giftList(t, manage, exporter, batch, order["name"].(string))
	path := giftRoot + "/" + batch.BatchID + "/disable"
	stop := opsBody{"requestId": g.globalOrder("gm"), "reason": "验收停用"}
	g.call(t, exporter, path, stop).expect(t, 403, 40032)
	g.rows(t, 1, "SELECT COUNT(*) FROM gift_code_batches WHERE id=? AND status='active'", batch.BatchID)
	var frozen snapshot
	for i := range 2 {
		r := g.call(t, manage, path, stop)
		r.expect(t, 200, 0)
		giftKeys(t, r, "", "batchId", "status")
		var v struct{ Status, BatchID string }
		if giftPattern.Match(r.raw) || json.Unmarshal(r.raw, &v) != nil || v.Status != "disabled" || v.BatchID != batch.BatchID {
			t.Fatal("停用回执错误")
		}
		g.giftReceipt(t, manage, stop)
		g.rows(t, 1, "SELECT COUNT(*) FROM gift_code_batches WHERE id=? AND status='disabled'", batch.BatchID)
		if i == 0 {
			frozen = g.giftState(t)
		} else {
			compare(t, frozen, g.giftState(t))
		}
	}
	player := g.giftPlayer(t, false)
	frozen = g.giftState(t)
	player.send(batch.Codes[0].Code, player.order(), player.id).expect(t, "40087")
	compare(t, frozen, g.giftState(t))
}

// giftCollision 在本轮 MySQL 仅第一次 INSERT 强制重复既有唯一码。MEMORY 计数独立于
// 业务事务回滚，第二次必须由真实创建逻辑重试，拒绝把一次普通创建当成碰撞重试证据。
func (g *opsGM) giftCollision(t *testing.T) {
	defer g.giftPrivacy(t)
	g.contextFor(t, g.manager, true)
	first := g.createGifts(t, g.manager, g.giftOrder(1))
	counter, trigger := "hit"+token(5), "dup"+token(5)
	execSQL(t, g.p.DB, "CREATE TABLE "+counter+"(n INT NOT NULL, original VARCHAR(32) NOT NULL) ENGINE=MEMORY")
	defer execSQL(t, g.p.DB, "DROP TABLE "+counter)
	execSQL(t, g.p.DB, "INSERT INTO "+counter+" SELECT 0,code FROM gift_codes WHERE id=?", first.Codes[0].CodeID)
	execSQL(t, g.p.DB, "CREATE TRIGGER "+trigger+" BEFORE INSERT ON gift_codes FOR EACH ROW BEGIN UPDATE "+counter+" SET n=n+1; IF (SELECT n FROM "+counter+")=1 THEN SET NEW.code=(SELECT original FROM "+counter+"); END IF; END")
	defer execSQL(t, g.p.DB, "DROP TRIGGER "+trigger)
	order := g.giftOrder(1)
	second := g.createGifts(t, g.manager, order)
	if first.Codes[0].Code == second.Codes[0].Code {
		t.Fatal("碰撞未生成新的码")
	}
	g.rows(t, 1, "SELECT COUNT(*) FROM "+counter+" WHERE n=2")
	g.rows(t, 1, "SELECT COUNT(*) FROM gift_code_batches WHERE name=?", order["name"])
}
