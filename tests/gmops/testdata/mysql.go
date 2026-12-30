package main

import (
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"testing"

	"github.com/go-sql-driver/mysql"
)

// TestOpsMySQL 用不同空库分别检查新建、旧库升级、开发建表及触发器，最后用真实节点验证写失败。
func TestOpsMySQL(t *testing.T) {
	l := opsRuntime(t, false, false)
	t.Run("empty", func(t *testing.T) {
		d := l.newDB(t, "player")
		checkNew(t, d, l.migrate)
		checkMetadata(t, d, 2, "up")
		checkGMSeeds(t, d)
		checkGMUniqueKeys(t, d)
	})
	t.Run("upgrade", func(t *testing.T) { existing(t, l.newDB(t, "player"), l.migrate) })
	t.Run("model", func(t *testing.T) {
		ref := l.newDB(t, "player")
		if develop == nil {
			t.Fatal("缺少开发建表桥接")
		}
		ref.reference(t)
		checkInitial(t, ref, l.newDB(t, "player"), "")
	})
	t.Run("triggers", func(t *testing.T) {
		d := l.migrated(t, "player", false)
		for _, table := range []string{"gm_ops_logs", "gm_ops_receipts"} {
			drop := opsTrigger(t, d, table)
			drop()
		}
	})
	t.Run("OPS-04", func(t *testing.T) {
		l.buildPrograms(t, "./gameconfig/cmd/import", "./cmd/master", "./cmd/login", "./cmd/game", "./cmd/gateway", "./cmd/gm")
		g := startGM(t, opsCluster(t, l, true))
		g.writeFailures(t)
	})
}

// opsTrigger 每个测试只在自己的库安装，先用合法 INSERT 确认错误来自指定触发器。
// 单独核验触发器不代表真实 HTTP 业务事务已验证。
func opsTrigger(t *testing.T, d *database, table string) func() {
	t.Helper()
	probe := map[string]string{
		"gm_ops_logs":     "INSERT INTO gm_ops_logs(operator,action,detail) VALUES('fixture','player.rename','x')",
		"gm_ops_receipts": "INSERT INTO gm_ops_receipts(request_id,operator_username,op,params_hash,response,audit_id) VALUES('fixture','admin','player.rename','x','{}',99)",
	}[table]
	if probe == "" {
		t.Fatal("不允许的触发器目标")
	}
	name := "deny" + token(5)
	execSQL(t, d.DB, "CREATE TRIGGER "+name+" BEFORE INSERT ON "+table+" FOR EACH ROW SIGNAL SQLSTATE '45000' SET MESSAGE_TEXT='"+faultText+"'")
	active := true
	drop := func() {
		if active {
			execSQL(t, d.DB, "DROP TRIGGER "+name)
			active = false
		}
	}
	t.Cleanup(drop)
	_, err := d.Exec(probe)
	var sqlErr *mysql.MySQLError
	if !errors.As(err, &sqlErr) || sqlErr.Number != 1644 || sqlErr.Message != faultText {
		t.Fatal("未能验证触发器拒绝写入", table)
	}
	return drop
}

// requestID 生成与本轮独立目标绑定的规范 UUID v4，明确重放时沿用原值。
func (g *opsGM) requestID() string {
	return g.target + ":" + token(4) + "-" + token(2) + "-4" + token(2)[1:] + "-8" + token(2)[1:] + "-" + token(6)
}

// writeFailures 使用实际改名协议，分别在预占回执和提交前写审计时失败。仅实际业务账号
// 发出的 INSERT 算作触发证据；拒绝后比对行集，再以原单号重试、重放并验证唯一的审计关联。
func (g *opsGM) writeFailures(t *testing.T) {
	// 真实创角从 100001 开始，每次预领 256 个编号。next_value 可能已跳过尚未
	// 发出的缓存段，不能拿当前游标减一或在首段内挑“暂时空闲”的编号。
	const firstGameID int64 = 100001
	const sequence = "SELECT next_value FROM id_sequences WHERE name='player_id'"
	var beforeSequence int64
	must(t, g.p.QueryRow(sequence).Scan(&beforeSequence))
	if beforeSequence < firstGameID {
		t.Fatal("隔离库角色发号起点不符")
	}
	for i, tc := range []struct{ name, table string }{{"audit", "gm_ops_logs"}, {"receipt", "gm_ops_receipts"}} {
		t.Run(tc.name, func(t *testing.T) {
			// 两个独立历史角色只用低位编号。主键已占用时由 INSERT 直接失败，不覆盖已有角色。
			id := int64(i + 1)
			if id < 1 || id >= firstGameID {
				t.Fatal("改名故障夹具侵入真实创角号段")
			}
			old, next := "o"+token(4), "n"+token(4)
			execSQL(t, g.p.DB, "INSERT INTO players(player_id,uid,name,active_name,created_at) VALUES(?,?,?,?,NOW(3))", id, g.uid, old, old)
			// 用独立连接核对实际落库编号和游标，防止夹具重新占用尚未发出的真实编号。
			var conflicts int
			must(t, g.p.QueryRow("SELECT COUNT(*) FROM players WHERE uid=? AND player_id>=?", g.uid, firstGameID).Scan(&conflicts))
			var afterSequence int64
			must(t, g.p.QueryRow(sequence).Scan(&afterSequence))
			if conflicts != 0 || afterSequence != beforeSequence {
				t.Fatal("改名故障夹具占用了游戏编号或改变了发号序列")
			}
			req := g.requestID()
			body := map[string]string{"requestId": req, "playerId": strconv.FormatInt(id, 10), "newName": next, "reason": "隔离事务回滚核验"}
			drop := opsTrigger(t, g.p, tc.table)
			before := g.opsSnapshot(t)
			player := rowsOf(t, g.p.DB, "SELECT * FROM players WHERE player_id=?", id)
			mark := g.p.mark(t)
			g.call(t, g.manager, "player/rename", body).expect(t, 503, 40090)
			var hits int
			must(t, g.p.admin.QueryRow("SELECT COUNT(*) FROM mysql.general_log WHERE event_time>=? AND user_host LIKE ? AND command_type IN ('Execute','Query') AND LOWER(REPLACE(CONVERT(argument USING utf8mb4),CHAR(96),'')) LIKE ?", mark, g.pu["10001"].User+"[%", "insert into "+tc.table+"%").Scan(&hits))
			if hits == 0 {
				t.Fatal("game 未实际执行被拒绝的 INSERT", tc.table)
			}
			if !slices.Equal(player, rowsOf(t, g.p.DB, "SELECT * FROM players WHERE player_id=?", id)) {
				t.Fatal("回滚未保留原角色数据")
			}
			compare(t, before, g.opsSnapshot(t))
			drop()
			for range 2 {
				r := g.call(t, g.manager, "player/rename", body)
				r.expect(t, 200, 0)
				var got struct{ RequestID, PlayerID, Name string }
				if json.Unmarshal(r.raw, &got) != nil || got.Name != next || got.RequestID != req || got.PlayerID != body["playerId"] {
					t.Fatal("同单重试或重放回执不一致")
				}
			}
			var count int
			must(t, g.p.QueryRow(`SELECT COUNT(*) FROM gm_ops_receipts r JOIN gm_ops_logs l ON l.id=r.audit_id JOIN players p ON p.player_id=r.target_player_id
    WHERE r.request_id=? AND r.operator_username=? AND r.target_id=? AND r.op='player.rename' AND r.result_code=0 AND
    l.action=r.op AND l.result_code=0 AND l.operator=r.operator_username AND l.target_player_id=p.player_id AND
    p.player_id=? AND p.name=? AND p.active_name=?`, req, g.manager.name, g.target, id, next, next).Scan(&count))
			if count != 1 {
				t.Fatal("业务、回执和成功审计未正确关联")
			}
			must(t, g.p.QueryRow("SELECT COUNT(*) FROM gm_ops_logs WHERE target_player_id=? AND action='player.rename' AND result_code=0", id).Scan(&count))
			if count != 1 {
				t.Fatal("同一请求重复执行了改名")
			}
			// 异参不能消费原回执或再次改名。
			body["newName"] = "x" + token(4)
			g.call(t, g.manager, "player/rename", body).expect(t, 409, 40082)
			var current, active string
			must(t, g.p.QueryRow("SELECT name,active_name FROM players WHERE player_id=?", id).Scan(&current, &active))
			if current != next || active != next {
				t.Fatal("同单异参改写了角色")
			}
		})
	}
}
