package main

import (
	"encoding/json"
	"math"
	"slices"
	"strconv"
	"strings"
	"testing"

	p "github.com/example/mmo-server/internal/protocol"
)

type opsBody = map[string]any

// opsID 始终以原始十进制字符串发送新接口的 int64 编号。
func opsID(id int64) string { return strconv.FormatInt(id, 10) }

// rows 只查询本轮独立玩家库，失败时不打印查询参数或实际行内容。
func (g *opsGM) rows(t *testing.T, want int, query string, args ...any) {
	t.Helper()
	var got int
	must(t, g.p.QueryRow(query, args...).Scan(&got))
	if got != want {
		t.Fatalf("行数 %d，预期 %d，检查 %s", got, want, query)
	}
}

// newPlayer 经过实际游戏服创建角色，联测不直接假定领号器下一个编号。
func newPlayer(t *testing.T, d *opsDevice, name string) int64 {
	t.Helper()
	var r p.PlayerCreateResponse
	request(t, d.ws, "game.player.create", &p.PlayerCreateRequest{Name: name}, &r)
	if r.Player == nil || r.Player.PlayerId < 1 || r.Player.Name != name {
		t.Fatal("创角返回的角色信息错误")
	}
	return r.Player.PlayerId
}

// selectPlayer 通过角色列表核实客户端可见的编号和名字，不能只看管理端响应。
func selectPlayer(t *testing.T, d *opsDevice, id int64, name string) {
	t.Helper()
	var r p.PlayerSelectResponse
	request(t, d.ws, "game.player.select", &p.None{}, &r)
	hits := 0
	for _, v := range r.List {
		if v.PlayerId == id && v.Name == name {
			hits++
		}
	}
	if hits != 1 {
		t.Fatal("角色列表未返回唯一的预期编号和名称")
	}
}

// enterPlayer 确保角色真实进场，只有进场后才能核验改名的主动踢线。
func enterPlayer(t *testing.T, d *opsDevice, id int64) {
	t.Helper()
	var r p.EnterGameResponse
	request(t, d.ws, "game.player.enter", &p.EnterGameRequest{PlayerId: id, SceneId: 1}, &r)
	if r.SceneId != 1 {
		t.Fatal("角色进场失败")
	}
}

// playerWrite 为每个操作生成独立单号。空名字仅用于恢复时省略 newName。
func (g *opsGM) playerWrite(id int64, name string) opsBody {
	b := opsBody{"requestId": g.requestID(), "playerId": opsID(id), "reason": "隔离角色验收"}
	if name != "" {
		b["newName"] = name
	}
	return b
}

// playerSuccess 同时验证顶层 JSON、原始编号、真实行状态和关联审计。
func (g *opsGM) playerSuccess(t *testing.T, u opsUser, op string, b opsBody, uid int64, name string) {
	t.Helper()
	r := g.call(t, u, "player/"+op, b)
	r.expect(t, 200, 0)
	var got struct{ PlayerID, UID, RequestID, Name string }
	if json.Unmarshal(r.raw, &got) != nil || got.Name != name || got.PlayerID != b["playerId"] || got.RequestID != b["requestId"] || op == "restore" && got.UID != opsID(uid) {
		t.Fatal("角色变更未原样返回身份、单号或新名称", op)
	}
	g.rows(t, 1, "SELECT COUNT(*) FROM players WHERE player_id=? AND uid=? AND BINARY name=? AND BINARY active_name=? AND deleted_at IS NULL", got.PlayerID, uid, name, name)
	g.rows(t, 1, "SELECT COUNT(*) FROM gm_ops_receipts r JOIN gm_ops_logs l ON r.audit_id=l.id WHERE r.op=? AND l.action=r.op AND r.request_id=? AND r.target_id=? AND r.operator_id=? AND l.operator=? AND r.result_code=0 AND l.result_code=0 AND l.target_player_id=r.target_player_id AND l.target_uid=? AND r.target_player_id=? AND LOCATE(?,l.detail)>0", "player."+op, got.RequestID, g.target, u.id, u.name, uid, got.PlayerID, strings.TrimSpace(b["reason"].(string)))
}

// rejectPlayer 除确认拒绝码，还逐行核实所有角色和回执不变，拒绝审计只追加一次。
func (g *opsGM) rejectPlayer(t *testing.T, op string, b opsBody) {
	t.Helper()
	q := "SELECT COUNT(*) FROM gm_ops_logs WHERE operator=? AND action=? AND result_code=40030"
	var n int
	must(t, g.p.QueryRow(q, g.manager.name, "player."+op+".reject").Scan(&n))
	before := rowsOf(t, g.p.DB, "SELECT * FROM players")
	receipts := rowsOf(t, g.p.DB, "SELECT * FROM gm_ops_receipts")
	g.call(t, g.manager, "player/"+op, b).expect(t, 400, 40030)
	if !slices.Equal(before, rowsOf(t, g.p.DB, "SELECT * FROM players")) || !slices.Equal(receipts, rowsOf(t, g.p.DB, "SELECT * FROM gm_ops_receipts")) {
		t.Fatal("拒绝操作仍改写角色或回执", op)
	}
	g.rows(t, n+1, q, g.manager.name, "player."+op+".reject")
}

// renameOffline 在最大有符号编号上实际改名，同时覆盖冲突、空值及 Unicode 长度边界。
func (g *opsGM) renameOffline(t *testing.T) {
	const id int64 = math.MaxInt64
	old, used := "r"+token(5), "r"+token(5)
	execSQL(t, g.p.DB, "INSERT INTO players(player_id,uid,name,active_name,created_at) VALUES(?,?,?,?,NOW(3)),(?,?,?,?,NOW(3))", id, g.uid, old, old, id-1, g.uid, used, used)
	for _, pair := range [][2]string{{" " + old + " ", "同名"}, {used, "被占用"}, {"  ", "空名字"}, {"测试", "  "}, {strings.Repeat("测", 33), "超长"}, {"新名", strings.Repeat("因", 257)}} {
		b := g.playerWrite(id, pair[0])
		b["reason"] = pair[1]
		g.rejectPlayer(t, "rename", b)
	}
	b := g.playerWrite(id, "溢出")
	b["playerId"] = "9223372036854775808"
	g.rejectPlayer(t, "rename", b)
	name := strings.Repeat("新", 32)
	b = g.playerWrite(id, " "+name+" ")
	b["reason"] = strings.Repeat("因", 256)
	g.playerSuccess(t, g.manager, "rename", b, g.uid, name)
}

// renameOnline 凭服务端主动移除会话证明踢线；原单重放后新连接仍能查询真实角色。
func (g *opsGM) renameOnline(t *testing.T) {
	nick, old, next := "p"+token(5), "a"+token(5), "b"+token(5)
	d := g.bind(t, opsGates["kick_old"], nick, "d"+token(5), 0, false)
	id := newPlayer(t, d, old)
	selectPlayer(t, d, id, old)
	enterPlayer(t, d, id)
	b := g.playerWrite(id, next)
	g.playerSuccess(t, g.manager, "rename", b, d.uid, next)
	g.checkRemoval(t, d.uid, d.id)
	g.records(t, d.uid)
	fresh := g.bind(t, d.gate, nick, "d"+token(5), d.uid, false)
	selectPlayer(t, fresh, id, next)
	enterPlayer(t, fresh, id)
	g.playerSuccess(t, g.manager, "rename", b, d.uid, next)
	selectPlayer(t, fresh, id, next)
	g.records(t, fresh.uid, fresh)
	g.rows(t, 1, "SELECT COUNT(*) FROM gm_ops_logs WHERE target_player_id=? AND action='player.rename' AND result_code=0", id)
}

// restore 先软删真实角色，再占用原名。保存四张关联表完整行集和原始创建时间。
func (g *opsGM) restore(t *testing.T) {
	d := g.bind(t, opsGates["device_limit"], "p"+token(5), "d"+token(5), 0, false)
	old, next := "r"+token(5), "r"+token(5)
	id := newPlayer(t, d, old)
	execSQL(t, g.p.DB, "INSERT INTO inventory_items(player_id,bag_type,slot,item_id,count) VALUES(?,1,1,1002,7)", id)
	execSQL(t, g.p.DB, "INSERT INTO player_equipment(player_id,slot_id,item_id,enhance_level) VALUES(?,1,3001,3)", id)
	execSQL(t, g.p.DB, "INSERT INTO player_reward_claims(player_id,item_id,count,reason,monster_id,created_at) VALUES(?,1002,3,'fixture',1,NOW(3))", id)
	execSQL(t, g.p.DB, "INSERT INTO mails(mail_type,sender,title,content,source,business_id,created_at) VALUES('personal','test','隔离','恢复','fixture',?,NOW(3))", opsID(id))
	execSQL(t, g.p.DB, "INSERT INTO player_mails(player_id,mail_id,delivered_at) SELECT ?,id,NOW(3) FROM mails WHERE source='fixture' AND business_id=?", id, opsID(id))
	linked := func() snapshot {
		t.Helper()
		s := snapshot{}
		for _, name := range []string{"inventory_items", "player_equipment", "player_reward_claims", "player_mails"} {
			rows := rowsOf(t, g.p.DB, "SELECT * FROM "+name+" WHERE player_id=?", id)
			if len(rows) == 0 {
				t.Fatal("关联样本缺失", name)
			}
			s[name] = strings.Join(rows, "\n")
		}
		s["identity"] = strings.Join(rowsOf(t, g.p.DB, "SELECT player_id,uid,created_at FROM players WHERE player_id=?", id), "\n")
		s["mail"] = strings.Join(rowsOf(t, g.p.DB, "SELECT * FROM mails WHERE source='fixture' AND business_id=?", opsID(id)), "\n")
		return s
	}
	before := linked()
	// 网关只允许选角、创角和进场在选角阶段执行。用同账号的另一角色进场，目标角色保持离线。
	enterPlayer(t, d, newPlayer(t, d, "h"+token(5)))
	request(t, d.ws, "game.player.delete", &p.PlayerDeleteRequest{PlayerId: id}, &p.None{})
	g.rows(t, 1, "SELECT COUNT(*) FROM players WHERE player_id=? AND active_name IS NULL AND deleted_at IS NOT NULL", id)
	g.rejectPlayer(t, "rename", g.playerWrite(id, next))
	replacement := newPlayer(t, d, old)
	g.rejectPlayer(t, "restore", g.playerWrite(id, ""))
	g.rejectPlayer(t, "restore", g.playerWrite(id, old))
	g.rejectPlayer(t, "restore", g.playerWrite(id, "   "))
	// 默认上限为 3。先用无冲突新名确认仅因名额不足而拒绝，再释放一个名额重试。
	third := newPlayer(t, d, "r"+token(5))
	g.rows(t, 3, "SELECT COUNT(*) FROM players WHERE uid=? AND deleted_at IS NULL", d.uid)
	g.rejectPlayer(t, "restore", g.playerWrite(id, next))
	request(t, d.ws, "game.player.delete", &p.PlayerDeleteRequest{PlayerId: third}, &p.None{})
	g.playerSuccess(t, g.manager, "restore", g.playerWrite(id, next), d.uid, next)
	g.rejectPlayer(t, "restore", g.playerWrite(id, ""))
	selectPlayer(t, d, id, next)
	selectPlayer(t, d, replacement, old)
	compare(t, before, linked())

	// 恢复后名额已再次用满，不能挤掉已有角色。
	g.rows(t, 3, "SELECT COUNT(*) FROM players WHERE uid=? AND deleted_at IS NULL", d.uid)
	g.rejectPlayer(t, "restore", g.playerWrite(third, ""))
	g.rows(t, 1, "SELECT COUNT(*) FROM players WHERE player_id=? AND deleted_at IS NOT NULL", third)
}

// restoreBanned 验证可恢复被封账号的角色，但恢复前后的登录都必须被拒。
func (g *opsGM) restoreBanned(t *testing.T) {
	nick, name := "p"+token(5), "r"+token(5)
	d := g.bind(t, opsGates["kick_old"], nick, "d"+token(5), 0, false)
	id := newPlayer(t, d, name)
	// 网关只允许选角、创角和进场在选角阶段执行。用同账号的另一角色进场，目标角色保持离线。
	enterPlayer(t, d, newPlayer(t, d, "h"+token(5)))
	request(t, d.ws, "game.player.delete", &p.PlayerDeleteRequest{PlayerId: id}, &p.None{})
	g.call(t, g.manager, "account/ban", opsBody{"uid": d.uid, "reason": "隔离封禁"}).expect(t, 200, 0)
	g.checkRemoval(t, d.uid, d.id)
	g.denyPassword(t, nick, g.password, "40033")
	before := rowsOf(t, g.p.DB, "SELECT * FROM accounts WHERE uid=?", d.uid)
	g.playerSuccess(t, g.manager, "restore", g.playerWrite(id, ""), d.uid, name)
	if !slices.Equal(before, rowsOf(t, g.p.DB, "SELECT * FROM accounts WHERE uid=?", d.uid)) {
		t.Fatal("恢复改变封禁账号信息")
	}
	g.denyPassword(t, nick, g.password, "40033")
}
