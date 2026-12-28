package main

import (
	"crypto/sha256"
	"database/sql"
	"fmt"
	"github.com/example/mmo-server/internal/configimport"
)

// actualRules 仅读取已在本会话核对过整份内容摘要的配置库。禁止跨库联表或复用业务库凭证。
func (j *job) actualRules(c *sql.Conn) error {
	rows, err := c.QueryContext(j.ctx, `SELECT i.id,i.bag_type,b.slot_count,i.max_stack FROM cfg_item i JOIN cfg_bag_type b ON b.id=i.bag_type`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id int32
		var rule configimport.BagRule
		if err = rows.Scan(&id, &rule.Bag, &rule.Slots, &rule.Stack); err != nil {
			return err
		}
		j.rules[id] = rule
	}
	return rows.Err()
}

// checkSlot 使用与 persistence.effectiveMaxStack 相同的单格硬顶，并检查角色、道具和所属包。
func checkSlot(player, owner int64, item, bag, slot, count int32, r configimport.BagRule) error {
	obj := fmt.Sprintf("inventory_items.player_id=%d.item_id=%d", player, item)
	switch {
	case player <= 0 || owner <= 0:
		return reject(3, "inventory_owner", obj)
	case item <= 0 || r.Bag <= 0:
		return reject(3, "inventory_item", obj)
	case r.Bag != bag:
		return reject(3, "inventory_bag", obj)
	case slot < 0 || slot >= r.Slots:
		return reject(3, "inventory_capacity", obj)
	case count <= 0 || count > min(r.Stack, 9999):
		return reject(3, "inventory_count", obj)
	}
	return nil
}

// inventory 按角色、物品顺序流式汇总，摘要独立于槽位排序。读取业务库账号、角色和库存，配置只使用已冻结副本。
func (j *job) inventory(c *sql.Conn) (string, error) {
	rows, e := c.QueryContext(j.ctx, `SELECT i.player_id,COALESCE(a.uid,0),i.item_id,i.bag_type,i.slot,i.count
 FROM inventory_items i LEFT JOIN players p ON p.player_id=i.player_id LEFT JOIN accounts a ON a.uid=p.uid
 ORDER BY i.player_id,i.item_id,i.id`)
	if e != nil {
		return "", e
	}
	defer rows.Close()
	h := sha256.New()
	var prev, total int64
	var last int32
	flush := func() {
		if total > 0 {
			fmt.Fprintf(h, "%d,%d,%d\n", prev, last, total)
		}
	}
	for rows.Next() {
		var player, owner int64
		var item, bag, slot, count int32
		if e = rows.Scan(&player, &owner, &item, &bag, &slot, &count); e != nil {
			return "", e
		}
		if e = checkSlot(player, owner, item, bag, slot, count, j.rules[item]); e != nil {
			return "", e
		}
		if player != prev || item != last {
			flush()
			prev, last, total = player, item, 0
		}
		total += int64(count)
	}
	if e = rows.Err(); e != nil {
		return "", e
	}
	flush()
	return fmt.Sprintf("%x", h.Sum(nil)), nil
}
