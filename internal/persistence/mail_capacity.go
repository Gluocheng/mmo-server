package persistence

import (
	clog "github.com/cherry-game/cherry/logger"
	gcruntime "github.com/example/mmo-server/gameconfig/pkg/runtime"
	pb "github.com/example/mmo-server/internal/protocolpb/gen"
)

// mailAttachmentsFit 按归并后的附件模拟空包入包，不读取角色当前占用。
// 当前所有角色共用固定槽位规则，无扩容或职业差异，全服只需校验一次。
func mailAttachmentsFit(source string, r *pb.GmMailSendRequest) bool {
	required := make(map[int32]int64)
	for _, it := range r.Items {
		bt, err := resolvedBagType(it.ItemId)
		if err != nil {
			return false
		}
		stack := int64(effectiveMaxStack(it.ItemId))
		if stack <= 0 {
			clog.Warnf("邮件堆叠配置无效，请人工核查 source=%s request_id=%q item_id=%d bag_type=%d", source, r.RequestId, it.ItemId, bt)
			return false
		}
		// 不同道具不能共用尾栈。先转 int64，避免向上取整和跨道具累加时溢出。
		required[bt] += (int64(it.Count) + stack - 1) / stack
	}
	fits := true
	for bt, slots := range required {
		capacity := slotCountFor(bt)
		if r.PlayerId == 0 && gcruntime.SlotCount(bt) <= 0 {
			clog.Warnf("全服邮件使用背包默认容量，请人工核查 source=%s request_id=%q bag_type=%d required_slots=%d capacity=%d", source, r.RequestId, bt, slots, capacity)
		}
		if slots > int64(capacity) {
			clog.Warnf("邮件附件超出空包容量 source=%s request_id=%q player_id=%d bag_type=%d required_slots=%d capacity=%d", source, r.RequestId, r.PlayerId, bt, slots, capacity)
			fits = false
		}
	}
	return fits
}
