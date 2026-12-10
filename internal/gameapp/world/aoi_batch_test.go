package world

import (
	"testing"

	"github.com/example/mmo-server/internal/code"
)

// 验证同一拍只保留最终坐标，离开视野和切图都会清理旧状态。
func TestAOIBatchTracksFinalView(t *testing.T) {
	const viewer, mover, otherLine = 981001, 981002, 981003
	for _, uid := range []int64{viewer, mover, otherLine} {
		defer Leave(uid)
	}
	Place(mover, "gate.user.mover", 981, 1, 0, 0, 0)
	Place(otherLine, "gate.user.other", 981, 2, 0, 0, 0)
	rule := LineRule{SceneID: 981, MaxOnline: 200, BatchAOI: true}
	view, rc := ArriveMainWithAOI(nil, viewer, "gate.user.viewer", rule, true)
	if rc != code.OK || view.AOIGeneration == 0 || len(view.Nearby) != 1 || view.Nearby[0].UID != mover {
		t.Fatalf("initial view: %+v, code %d", view, rc)
	}
	if got := CollectAOIBatches(); len(got) != 0 {
		t.Fatalf("initial view already returned: %v", got)
	}
	SetPosition(mover, 1, 0, 0)
	SetPosition(mover, 2, 0, 0)
	got := CollectAOIBatches()
	if len(got) != 1 || len(got[0].Upserts) != 1 || got[0].Upserts[0].UID != mover || got[0].Upserts[0].X != 2 {
		t.Fatalf("final position batch: %v", got)
	}
	SetPosition(mover, 0, 0, 80)
	got = CollectAOIBatches()
	if len(got) != 1 || len(got[0].LeftUIDs) != 1 || got[0].LeftUIDs[0] != mover {
		t.Fatalf("AOI exit: %v", got)
	}
	next, rc := SwitchMap(nil, viewer, LineRule{SceneID: 982, MaxOnline: 200}, 0, 1)
	if rc != code.OK || next.AOIGeneration <= view.AOIGeneration || UsesAOIBatch(viewer) || len(CollectAOIBatches()) != 0 {
		t.Fatalf("old batch invalidated on switch: %+v, code %d", next, rc)
	}
}

// 验证全图协议在战斗地图合并快照和消失，并在新的场景代次重新发全量。
func TestCombatBatchAcrossScenes(t *testing.T) {
	const viewer, peer = 987001, 987002
	defer Leave(viewer)
	defer Leave(peer)
	rule := LineRule{SceneID: 987, MaxOnline: 3}
	view, rc := ArriveWithCapabilities(nil, viewer, "gate.viewer", rule, false, true)
	if rc != 0 {
		t.Fatal(rc)
	}
	batches := CollectAOIBatches()
	if len(batches) != 1 || !batches[0].Full || batches[0].Sequence != 1 || len(batches[0].SnapUIDs) != 1 || batches[0].SnapUIDs[0] != viewer {
		t.Fatalf("首包错误 %+v", batches)
	}
	Place(peer, "gate.peer", 987, 1, 0, 0, 0)
	batches = CollectAOIBatches()
	if len(batches) != 1 || batches[0].Full || batches[0].Sequence != 2 || len(batches[0].SnapUIDs) != 1 || batches[0].SnapUIDs[0] != peer {
		t.Fatalf("出现错误 %+v", batches)
	}
	Leave(peer)
	batches = CollectAOIBatches()
	if len(batches) != 1 || batches[0].Sequence != 3 || len(batches[0].LeftUIDs) != 1 || batches[0].LeftUIDs[0] != peer {
		t.Fatalf("消失错误 %+v", batches)
	}
	next, rc := SwitchMap(nil, viewer, LineRule{SceneID: 988, MaxOnline: 3}, 0, 1)
	batches = CollectAOIBatches()
	if rc != 0 || next.AOIGeneration <= view.AOIGeneration || len(batches) != 1 || !batches[0].Full || batches[0].Sequence != 1 || batches[0].Generation != next.AOIGeneration {
		t.Fatalf("切图首包错误 %+v", batches)
	}
}
