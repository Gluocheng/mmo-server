package dbmigrate

import (
	"context"
	"database/sql"
	"encoding/json"
	"math"
)

// validSequence 使用大小比较避免 MAX(player_id)+1 溢出，同时保留下一次 256 个编号的预留空间。
func validSequence(next, maxID int64) bool {
	return next >= 100001 && next > maxID && next <= math.MaxInt64-256
}

// validClaimItems 对齐 MailClaimBatch.Claim 实际保存的 []model.MailAttachment JSON。
func validClaimItems(raw string, id, mail, item, count int64) bool {
	var rows []map[string]int64
	if json.Unmarshal([]byte(raw), &rows) != nil || len(rows) != 1 || len(rows[0]) != 4 || !uniqueFields([]byte(raw)) {
		return false
	}
	row := rows[0]
	return id > 0 && mail > 0 && item > 0 && count > 0 && row["ID"] == id && row["MailID"] == mail && row["ItemID"] == item && row["Count"] == count
}

// rowCheck 只回报固定检查名和异常行数，禁止把业务数据写到日志。
type rowCheck struct{ path, query string }

// checkRows 所有查询都只读并且只返回异常行数。
func checkRows(ctx context.Context, c RowReader, checks []rowCheck) error {
	for _, check := range checks {
		var n int64
		if err := c.QueryRowContext(ctx, check.query).Scan(&n); err != nil {
			return err
		}
		if n > 0 {
			return invalidRows(check.path, n)
		}
	}
	return nil
}

// checkPlayer 检查旧自动迁移的结果，严禁补写、重排槽位或提高序列。
func checkPlayer(ctx context.Context, c *sql.Conn) error {
	var next, maxID, count int64
	if err := c.QueryRowContext(ctx, `SELECT COUNT(*),COALESCE(MAX(next_value),0),
 (SELECT COALESCE(MAX(player_id),0) FROM players) FROM id_sequences WHERE BINARY name='player_id'`).Scan(&count, &next, &maxID); err != nil {
		return err
	}
	if count != 1 || !validSequence(next, maxID) {
		return mismatch("sequence_invalid", "id_sequences.player_id", "id_sequences.player_id 缺失、滞后或无法预留 256 个编号")
	}
	err := checkRows(ctx, c, []rowCheck{
		{"players.active_name", `SELECT COUNT(*) FROM players WHERE
  (deleted_at IS NULL AND (active_name IS NULL OR BINARY active_name<>BINARY name)) OR
  (deleted_at IS NOT NULL AND active_name IS NOT NULL)`},
		{"mail_delivery_jobs.pause_version", "SELECT COUNT(*) FROM mail_delivery_jobs WHERE status='paused' AND pause_version<1"},
		// 经结构校验的两个唯一索引已保证有效名字及三列槽位没有重复。
		{"inventory_items.bag_type/slot", "SELECT COUNT(*) FROM inventory_items WHERE bag_type<1 OR slot<0"},
		{"player_mails.legacy_claim_id", `SELECT COUNT(*) FROM player_mails p
 LEFT JOIN player_reward_claims r ON p.legacy_claim_id=r.id
 WHERE p.legacy_claim_id IS NOT NULL AND r.id IS NULL`},
		{"mails.legacy_reward", `SELECT COUNT(*) FROM mails m LEFT JOIN player_mails p ON p.mail_id=m.id
 WHERE m.source='legacy_reward' AND p.legacy_claim_id IS NULL`},
		// 流水也要从公共信反查，避免错填收件编号的孤立流水使未领记录被再次领取。
		{"mail_claim_logs.player_mail_id", `SELECT COUNT(*) FROM mail_claim_logs l JOIN mails m ON m.id=l.mail_id
 LEFT JOIN player_mails p ON p.id=l.player_mail_id AND p.mail_id=m.id
 WHERE m.source='legacy_reward' AND (p.id IS NULL OR p.claimed_at IS NULL OR NOT(l.player_id<=>p.player_id))`},
		{"player_reward_claims", `SELECT COUNT(*) FROM player_reward_claims r
 LEFT JOIN player_mails p ON p.legacy_claim_id=r.id
 LEFT JOIN mails m ON m.id=p.mail_id
 LEFT JOIN mail_attachments a ON a.mail_id=m.id
 LEFT JOIN mail_claim_logs l ON l.player_mail_id=p.id
 WHERE r.id<1 OR r.id>=4503599627370496 OR r.player_id<1 OR r.item_id<1 OR r.count<1
 OR p.id IS NULL OR p.player_id<>r.player_id OR p.id<1 OR p.id>=4503599627370496
 OR NOT(p.has_attachments<=>1) OR m.id IS NULL OR BINARY m.mail_type<>'reward'
 OR BINARY m.source<>'legacy_reward' OR BINARY m.business_id<>BINARY CAST(r.id AS CHAR)
 OR m.expire_at IS NOT NULL OR NOT(m.monster_id<=>r.monster_id) OR NOT(BINARY m.reason<=>BINARY r.reason)
 OR (SELECT COUNT(*) FROM mail_attachments x WHERE x.mail_id=m.id)<>1
 OR NOT(a.item_id<=>r.item_id) OR NOT(a.count<=>r.count)
 OR (p.claimed_at IS NULL AND (p.deleted_at IS NOT NULL OR p.expire_at IS NOT NULL OR l.id IS NOT NULL))
 OR (p.claimed_at IS NOT NULL AND (l.id IS NULL OR NOT(l.player_id<=>p.player_id)
 OR NOT(l.mail_id<=>p.mail_id) OR l.items IS NULL OR p.expire_at<=p.claimed_at))`},
	})
	if err != nil {
		return err
	}
	// 逐行核对已领快照；软删除或收件保留期已过也不能忽略领取流水。
	rows, err := c.QueryContext(ctx, `SELECT l.items,a.id,a.mail_id,a.item_id,a.count FROM player_mails p
 JOIN mail_claim_logs l ON l.player_mail_id=p.id JOIN mail_attachments a ON a.mail_id=p.mail_id
 WHERE p.legacy_claim_id IS NOT NULL AND p.claimed_at IS NOT NULL`)
	if err != nil {
		return err
	}
	defer rows.Close()
	var bad int
	for rows.Next() {
		var raw string
		var id, mail, item, n int64
		if err = rows.Scan(&raw, &id, &mail, &item, &n); err != nil {
			return err
		}
		if !validClaimItems(raw, id, mail, item, n) {
			bad++
		}
	}
	if err = rows.Err(); err != nil {
		return err
	}
	if bad > 0 {
		return invalidRows("mail_claim_logs.items", int64(bad))
	}
	return nil
}
