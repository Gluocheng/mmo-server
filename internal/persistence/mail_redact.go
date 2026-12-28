package persistence

import (
	"encoding/json"
	"github.com/example/mmo-server/internal/dbmigrate"
)

// SafeJobError 白名单覆盖历史原始错误以及旧恢复凭证，禁止透传底层错误描述。
func SafeJobError(detail string) string {
	switch detail {
	case "", "投递暂时失败", "投递暂停，请核查目标与任务记录":
		return detail
	default:
		return "投递失败，请核查任务记录"
	}
}

// SafeClaimItems 旧快照还存了数据库行主键。只重建公开字段，坏行统一返回不可用标记。
func SafeClaimItems(raw string, mailID int64) string {
	var items []struct {
		ID, MailID    int64
		ItemID, Count int32
	}
	if dbmigrate.DecodeStrict([]byte(raw), &items) != nil || len(items) == 0 {
		return ""
	}
	type item struct{ ItemID, Count int32 }
	safe := make([]item, len(items))
	for i, v := range items {
		if v.ItemID <= 0 || v.Count <= 0 || v.ID < 0 || v.MailID != 0 && v.MailID != mailID {
			return ""
		}
		safe[i] = item{v.ItemID, v.Count}
	}
	result, _ := json.Marshal(safe)
	return string(result)
}
