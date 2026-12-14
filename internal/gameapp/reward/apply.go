package reward

import (
	"context"
	"fmt"

	cfacade "github.com/cherry-game/cherry/facade"
	clog "github.com/cherry-game/cherry/logger"
	"github.com/cherry-game/cherry/net/parser/pomelo"
	gcruntime "github.com/example/mmo-server/gameconfig/pkg/runtime"
	"github.com/example/mmo-server/internal/code"
	"github.com/example/mmo-server/internal/gameapp/mail"
	"github.com/example/mmo-server/internal/gameapp/world"
	"github.com/example/mmo-server/internal/gtime"
	"github.com/example/mmo-server/internal/persistence"
	"github.com/example/mmo-server/internal/protocol"
)

// Hurt 是一名玩家对死掉的这只怪造成的实际伤害。
type Hurt struct {
	UID      int64
	PlayerID int64
	Damage   int32
	At       int64
}

// Kill 是一只怪物死亡时抄下的伤害榜。
type Kill struct {
	EventID    string // 同一死亡快照的所有投递重试复用。
	MonsterUID int64
	TemplateID int32
	SceneID    int32
	Line       int32
	LastHit    int64
	Hits       []Hurt
}

// Apply 按队伍名单和是否还在本线发奖，并推 onKillSettle。推送失败不回滚已经进包或待领取的记录。
func Apply(sender cfacade.IActor, kill Kill) {
	if kill.EventID == "" || kill.MonsterUID < 1 || len(kill.Hits) == 0 {
		return
	}
	now := gtime.Now().UnixMilli()
	fighters := make([]Fighter, 0, len(kill.Hits))
	for _, h := range kill.Hits {
		pose, on := world.PoseOf(h.UID)
		onLine := on && pose.SceneID == kill.SceneID && pose.Line == kill.Line
		partyID := int64(0)
		st, c := persistence.PartyStateOf(context.Background(), h.UID, now)
		if c == 0 {
			partyID = st.PartyID
		}
		fighters = append(fighters, Fighter{
			UID: h.UID, PlayerID: h.PlayerID, Damage: h.Damage, At: h.At,
			OnLine: onLine, PartyID: partyID,
		})
	}
	out := Classify(kill.LastHit, fighters)
	for _, f := range fighters {
		if !f.OnLine {
			continue
		}
		items := grantKinds(sender, f, kill.EventID, kill.TemplateID, out)
		pushSettle(sender, f.UID, kill, out, items)
	}
}

// grantKinds 按参与奖、名次和最后一击查奖励表并发放。
// 配表没有这一行就跳过。放不下的整份进永久奖励邮件。
// 在线改经 bag Actor 内存（含容量判断），离线直写 DB。
func grantKinds(sender cfacade.IActor, f Fighter, eventID string, monsterID int32, out Outcome) []*protocol.KillRewardItem {
	var kinds []string
	if out.Solo[f.UID] {
		kinds = append(kinds, "solo")
	}
	if out.Party[f.UID] {
		kinds = append(kinds, "party")
	}
	switch out.Rank[f.UID] {
	case 1:
		kinds = append(kinds, "rank1")
	case 2:
		kinds = append(kinds, "rank2")
	case 3:
		kinds = append(kinds, "rank3")
	}
	if out.Last == f.UID {
		kinds = append(kinds, "last")
	}
	var items []*protocol.KillRewardItem
	online := sender != nil
	if _, ok := world.AgentPath(f.UID); !ok {
		online = false
	}
	for _, kind := range kinds {
		def, ok := gcruntime.KillReward(monsterID, kind)
		if !ok {
			continue
		}
		if f.PlayerID < 1 {
			continue
		}
		// 同一死亡事件可能为同一角色发放多种相同道具，按奖励种类区分。
		key := fmt.Sprintf("%s:%d:%s", eventID, f.PlayerID, kind)
		if online {
			if item := deliverOnline(sender, f, key, def.ItemID, def.Count, monsterID); item != nil {
				items = append(items, item)
			}
			continue
		}
		got, err := persistence.DeliverKillItem(context.Background(), key, f.PlayerID, def.ItemID, def.Count, monsterID)
		if err != nil {
			clog.Warnf("kill reward uid=%d player=%d kind=%s err=%v", f.UID, f.PlayerID, kind, err)
			continue
		}
		items = append(items, &protocol.KillRewardItem{
			ItemId: def.ItemID, Count: def.Count, Pending: !got.Placed,
		})
	}
	return items
}

// deliverOnline 超时后以同一业务号尝试投信，避免绕过在线背包写库。迟到的请求会读到已提交的去向。
func deliverOnline(sender cfacade.IActor, f Fighter, key string, itemID, count, monsterID int32) *protocol.KillRewardItem {
	req := &protocol.RewardDeliverRequest{BusinessId: key, PlayerId: f.PlayerID, ItemId: itemID, Count: count, MonsterId: monsterID}
	var rsp protocol.RewardDeliverResponse
	rc := sender.CallWait(cfacade.NewChildPath(sender.App().NodeID(), "bag", f.UID), "rewardDeliver", req, &rsp)
	if rc != code.OK {
		if rc >= 40000 {
			clog.Warnf("kill reward key=%s rc=%d", key, rc)
			return nil
		}
		got, err := persistence.DeliverKillOnce(context.Background(), key, f.PlayerID, itemID, count, monsterID, func(context.Context) (int32, error) {
			return 0, persistence.ErrBagFull
		})
		if err != nil {
			clog.Warnf("kill reward fallback key=%s rc=%d err=%v", key, rc, err)
			return nil
		}
		rsp.Placed, rsp.ClaimId = got.Placed, got.ClaimID
	}
	if rsp.Bag != nil {
		if path, ok := world.AgentPath(f.UID); ok {
			pomelo.PushWithUID(sender, path, f.UID, "onBagChange", rsp.Bag)
		}
	}
	if !rsp.Placed && rsp.ClaimId > 0 {
		mail.Notify(sender, f.UID, f.PlayerID, rsp.ClaimId)
	}
	return &protocol.KillRewardItem{ItemId: itemID, Count: count, Pending: !rsp.Placed}
}

// pushSettle 把这次击杀的归类、名次和自己拿到的道具推给该玩家。没有网关路径时不推。
func pushSettle(sender cfacade.IActor, uid int64, kill Kill, out Outcome, items []*protocol.KillRewardItem) {
	if sender == nil {
		return
	}
	path, ok := world.AgentPath(uid)
	if !ok {
		return
	}
	pomelo.PushWithUID(sender, path, uid, "onKillSettle", &protocol.KillSettle{
		MonsterUid: kill.MonsterUID,
		MonsterId:  kill.TemplateID,
		Class:      out.Class,
		Rank:       out.Rank[uid],
		LastHitUid: kill.LastHit,
		Items:      items,
	})
}
