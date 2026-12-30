package main

import (
	"database/sql"
	"fmt"
	"maps"
	"strings"
	"testing"
)

// oldPlayer 保留已预领的高水位，最大 ID 属于已删除角色。两种背包都使用 0 号槽。
func oldPlayer(t *testing.T, db *sql.DB) {
	t.Helper()
	execSQL(t, db, "INSERT INTO accounts(uid,nickname,password) VALUES(77,'fixture','fixture')")
	execSQL(t, db, `INSERT INTO players(player_id,uid,name,active_name,deleted_at) VALUES
 (100009,77,'试验甲','试验甲',NULL),(120345,77,'试验甲',NULL,'2020-01-01')`)
	execSQL(t, db, "UPDATE id_sequences SET next_value=150001 WHERE name='player_id'")
	execSQL(t, db, `INSERT INTO inventory_items(id,player_id,bag_type,slot,item_id,count,enhance_level) VALUES
 (1,100009,1,0,1001,3,0),(2,100009,2,0,2001,1,4)`)
	execSQL(t, db, "INSERT INTO mail_delivery_jobs(id,mail_id,status,pause_version) VALUES(1,4,'paused',3),(2,5,'running',0)")
	// 三种合法映射分别是未领、已领且有保留期限、已领并软删。
	for i := 1; i <= 3; i++ {
		execSQL(t, db, `INSERT INTO player_reward_claims(id,player_id,item_id,count,reason,monster_id,created_at)
   VALUES(?,100009,1001,2,'kill',9,'2020-01-01')`, i)
		execSQL(t, db, `INSERT INTO mails(id,mail_type,sender,title,content,source,business_id,monster_id,reason,created_at)
   VALUES(?,'reward','系统','击杀奖励','测试','legacy_reward',?,9,'kill','2020-01-01')`, i, i)
		execSQL(t, db, "INSERT INTO mail_attachments(id,mail_id,item_id,count) VALUES(?,?,1001,2)", i, i)
		execSQL(t, db, `INSERT INTO player_mails(id,player_id,mail_id,delivered_at,has_attachments,legacy_claim_id)
   VALUES(?,100009,?,'2020-01-01',1,?)`, i, i, i)
		if i > 1 {
			claimLog(t, db, i)
		}
	}
	execSQL(t, db, "UPDATE player_mails SET claimed_at='2020-01-02',read_at='2020-01-02',expire_at='2020-01-09' WHERE id IN(2,3)")
	execSQL(t, db, "UPDATE player_mails SET deleted_at='2020-01-03' WHERE id=3")
}

// claimLog 采用领取逻辑序列化的 Go 字段名，包含附件编号和公共邮件编号。
func claimLog(t *testing.T, db *sql.DB, i int) {
	t.Helper()
	data := fmt.Sprintf(`[{"ID":%d,"MailID":%d,"ItemID":1001,"Count":2}]`, i, i)
	execSQL(t, db, "INSERT INTO mail_claim_logs(id,player_id,mail_id,player_mail_id,items,created_at) VALUES(?,100009,?,?,?,'2020-01-02')", i, i, i, data)
}

// oldConfig 用独立生成的旧行样本，内容版本固定为 7。
func oldConfig(t *testing.T, db *sql.DB) {
	t.Helper()
	execSQL(t, db, "INSERT INTO cfg_bag_type(id,name,slot_count) VALUES(1,'通用',32)")
	execSQL(t, db, "INSERT INTO cfg_item(id,name,type,max_stack,stackable,discardable,bind_type,bag_type,use_buff_id,equip_slot) VALUES(1001,'测试道具','material',99,1,0,'none',1,0,0)")
	execSQL(t, db, "INSERT INTO cfg_version(id,version) VALUES(1,7)")
}

// correctedSlots 独立制作修复后的合法存量样本。修复顺序和最终唯一性由样本本身证明。
func correctedSlots(t *testing.T, db *sql.DB) {
	t.Helper()
	execSQL(t, db, "ALTER TABLE inventory_items DROP INDEX idx_player_bag_slot")
	execSQL(t, db, "INSERT INTO inventory_items(id,player_id,bag_type,slot,item_id,count) VALUES(3,100009,1,0,1001,2)")
	const totals = "SELECT player_id,item_id,SUM(count) FROM inventory_items GROUP BY player_id,item_id"
	before := fmt.Sprint(rowsOf(t, db, totals))
	execSQL(t, db, "UPDATE inventory_items SET slot=2 WHERE id=3")
	execSQL(t, db, "CREATE UNIQUE INDEX idx_player_bag_slot ON inventory_items(player_id,bag_type,slot)")
	if before != fmt.Sprint(rowsOf(t, db, totals)) {
		t.Fatal("修复样本道具总量变化")
	}
	count(t, db, "SELECT count(*) FROM inventory_items WHERE slot=0 AND player_id=100009", 2)
}

// defects 每次只对一份完整样本造一种异常，避免靠另一个错误误判拒绝成功。
func defects(t *testing.T, s *sandbox, cli string) {
	cases := []struct {
		id, q string
		want  diagnostic
	}{
		{"DB-03/index", "DROP INDEX idx_mail_cleanup ON player_mails", diagnostic{"missing_index", "player_mails.idx_mail_cleanup"}},
		{"DB-03/indexOrder", "ALTER TABLE player_mails DROP INDEX idx_mail_cleanup, ADD INDEX idx_mail_cleanup(expire_at,deleted_at,id)", diagnostic{"changed_index", "player_mails.idx_mail_cleanup"}},
		{"DB-03/comment", "ALTER TABLE players COMMENT=''", diagnostic{"table_comment", "players.TABLE_COMMENT"}},
		{"DB-03/columnComment", "ALTER TABLE players MODIFY name varchar(32) NOT NULL COMMENT '错误'", diagnostic{"column_comment", "players.name"}},
		{"DB-03/table", "DROP TABLE player_equipment", diagnostic{"missing_table", "player_equipment"}},
		{"DB-03/name", "UPDATE players SET active_name=NULL WHERE player_id=100009", diagnostic{"invalid_rows", "players.active_name"}},
		{"DB-03/duplicate", "UPDATE players SET deleted_at=NULL WHERE player_id=120345", diagnostic{"invalid_rows", "players.active_name"}},
		{"DB-03/deleted", "UPDATE players SET active_name='不应占用' WHERE player_id=120345", diagnostic{"invalid_rows", "players.active_name"}},
		{"DB-03/mixed", "CREATE TABLE cfg_item(id INT PRIMARY KEY)", diagnostic{"extra_table", "cfg_item"}},
		{"DB-03/uid", "UPDATE players SET uid=78 WHERE player_id=120345;ALTER TABLE players DROP INDEX idx_players_uid, ADD UNIQUE INDEX idx_players_uid(uid)", diagnostic{"changed_index", "players.idx_players_uid"}},
		{"DB-03/paused", "UPDATE mail_delivery_jobs SET pause_version=0 WHERE status='paused'", diagnostic{"invalid_rows", "mail_delivery_jobs.pause_version"}},
		{"DB-03/sequence", "UPDATE id_sequences SET next_value=120345 WHERE name='player_id'", diagnostic{"sequence_invalid", "id_sequences.player_id"}},
		{"DB-03/overflow", "UPDATE id_sequences SET next_value=9223372036854775552 WHERE name='player_id'", diagnostic{"sequence_invalid", "id_sequences.player_id"}},
		{"DB-03/view", "CREATE VIEW stale_players AS SELECT player_id FROM players", diagnostic{"unexpected_object", "stale_players"}},
		{"DB-03/trigger", "CREATE TRIGGER stale_player BEFORE INSERT ON players FOR EACH ROW SET NEW.uid=NEW.uid", diagnostic{"unexpected_object", "stale_player"}},
		{"DB-04/duplicate", "DROP INDEX idx_player_bag_slot ON inventory_items;UPDATE inventory_items SET bag_type=1 WHERE id=2", diagnostic{"missing_index", "inventory_items.idx_player_bag_slot"}},
		{"DB-04/missingSlot", "ALTER TABLE inventory_items DROP INDEX idx_player_bag_slot, DROP COLUMN slot", diagnostic{"missing_column", "inventory_items.slot"}},
		{"DB-04/oldIndex", "UPDATE inventory_items SET slot=1 WHERE id=2;CREATE UNIQUE INDEX idx_player_slot ON inventory_items(player_id,slot)", diagnostic{"extra_index", "inventory_items.idx_player_slot"}},
		{"DB-04/order", "ALTER TABLE inventory_items DROP INDEX idx_player_bag_slot, ADD UNIQUE INDEX idx_player_bag_slot(player_id,slot,bag_type)", diagnostic{"changed_index", "inventory_items.idx_player_bag_slot"}},
		{"DB-04/notUnique", "ALTER TABLE inventory_items DROP INDEX idx_player_bag_slot, ADD INDEX idx_player_bag_slot(player_id,bag_type,slot)", diagnostic{"changed_index", "inventory_items.idx_player_bag_slot"}},
		{"DB-04/invalidBag", "UPDATE inventory_items SET bag_type=0 WHERE id=1", diagnostic{"invalid_rows", "inventory_items.bag_type/slot"}},
		{"DB-04/negativeSlot", "UPDATE inventory_items SET slot=-1 WHERE id=1", diagnostic{"invalid_rows", "inventory_items.bag_type/slot"}},
		{"DB-05A/noMapping", "UPDATE player_mails SET legacy_claim_id=NULL WHERE id=1", diagnostic{"invalid_rows", "mails.legacy_reward"}},
		{"DB-05A/wrongCount", "UPDATE mail_attachments SET count=5 WHERE id=1", diagnostic{"invalid_rows", "player_reward_claims"}},
		{"DB-05A/extraAttachment", "INSERT INTO mail_attachments(mail_id,item_id,count) VALUES(1,1001,2)", diagnostic{"invalid_rows", "player_reward_claims"}},
		{"DB-05A/expired", "UPDATE mails SET expire_at='2020-01-09' WHERE id=1", diagnostic{"invalid_rows", "player_reward_claims"}},
		{"DB-05A/deletedPending", "UPDATE player_mails SET deleted_at='2020-01-09' WHERE id=1", diagnostic{"invalid_rows", "player_reward_claims"}},
		{"DB-05A/claimedBadLog", "UPDATE mail_claim_logs SET items=REPLACE(items,'1001','1002') WHERE id=2", diagnostic{"invalid_rows", "mail_claim_logs.items"}},
		{"DB-05A/claimedMissingLog", "DELETE FROM mail_claim_logs WHERE id=3", diagnostic{"invalid_rows", "player_reward_claims"}},
		{"DB-05A/pendingWithLog", "", diagnostic{"invalid_rows", "mail_claim_logs.player_mail_id"}},
	}
	for _, c := range cases {
		t.Run(c.id, func(t *testing.T) {
			d := s.newDB(t, "player")
			d.applyVersion(t, 1)
			oldPlayer(t, d.DB)
			valid := snapshotOf(t, d, false, false)
			if c.q == "" {
				claimLog(t, d.DB, 1)
			} else {
				for _, stmt := range strings.Split(c.q, ";") {
					execSQL(t, d.DB, stmt)
				}
			}
			bad := snapshotOf(t, d, false, false)
			if maps.Equal(valid, bad) {
				t.Fatal("异常样本未改变目标对象或数据")
			}
			if cli != "" {
				run := newRun(t, d, cli, false)
				run.reject(t, 3, c.want, "verify", "-against=baseline")
				run.reject(t, 3, c.want, "baseline", "-version=1")
				compare(t, bad, snapshotOf(t, d, false, false))
			}
		})
	}
}
