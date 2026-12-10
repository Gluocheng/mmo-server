package broadcast

import (
	"time"

	cfacade "github.com/cherry-game/cherry/facade"
	"github.com/cherry-game/cherry/net/parser/pomelo"
	"github.com/example/mmo-server/internal/gameapp/combat"
	"github.com/example/mmo-server/internal/gameapp/world"
	"github.com/example/mmo-server/internal/protocol"
)

// loopAOI 每 100 毫秒按观察者打包视野变化，降低大量单位同时移动时的推送峰值。
func loopAOI(actor cfacade.IActor) {
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for range ticker.C {
		// 每拍按单位复用只读快照，避免密集出生点重复读取相同属性。
		snapshots := map[int64]*protocol.CombatSnapshot{}
		for _, batch := range world.CollectAOIBatches() {
			msg := &protocol.AOIBatch{
				Full: batch.Full, Sequence: batch.Sequence, SceneId: batch.SceneID, Line: batch.Line, Generation: batch.Generation,
				Upserts: make([]*protocol.SceneActor, 0, len(batch.Upserts)), LeftUids: batch.LeftUIDs,
			}
			for _, uid := range batch.SnapUIDs {
				snap, ok := snapshots[uid]
				if !ok {
					snap = combat.SnapshotOf(uid)
					snapshots[uid] = snap
				}
				if snap != nil {
					msg.Snapshots = append(msg.Snapshots, snap)
				}
			}
			for _, unit := range batch.Upserts {
				msg.Upserts = append(msg.Upserts, &protocol.SceneActor{
					Uid: unit.UID, X: unit.X, Y: unit.Y, Z: unit.Z, ActorType: unit.ActorType, ConfigId: unit.ConfigID,
				})
			}
			pomelo.PushWithUID(actor, batch.AgentPath, batch.UID, "onAOIBatch", msg)
		}
	}
}
