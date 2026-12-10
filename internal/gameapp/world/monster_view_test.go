package world

import "testing"

// 两名观察者在不同分线的同一位置。只移动怪物，验证服务端为哪条线生成出现和消失。
func TestMonsterCrossesCombatView(t *testing.T) {
	const viewer, other, wolf int64 = 97601, 97602, 97603
	rule := LineRule{SceneID: 976, MaxOnline: 1, MaxLines: 2}
	for _, uid := range []int64{viewer, other} {
		defer Leave(uid)
		if _, rc := ArriveWithCapabilities(nil, uid, "gate.viewer", rule, false, true); rc != 0 {
			t.Fatal(rc)
		}
	}
	defer Leave(wolf)
	PlaceMonster(wolf, rule.SceneID, 1, 80, 0, 0, 1)
	if batches := CollectAOIBatches(); len(batches) != 2 {
		t.Fatalf("两线全量批次=%d", len(batches))
	}
	for _, x := range []float32{1, 80, 1} {
		if !SetPosition(wolf, x, 0, 0) {
			t.Fatal("怪物移动失败")
		}
		got := CollectAOIBatches()
		if len(got) != 1 || got[0].UID != viewer || got[0].Line != 1 {
			t.Fatalf("观察者或分线错误 %+v", got)
		}
		b := got[0]
		if x == 80 {
			if len(b.LeftUIDs) != 1 || b.LeftUIDs[0] != wolf || len(b.Upserts) != 0 {
				t.Fatalf("离场事件错误 %+v", b)
			}
		} else if len(b.Upserts) != 1 || b.Upserts[0].UID != wolf || b.Upserts[0].ActorType != ActorMonster || len(b.SnapUIDs) != 1 || b.SnapUIDs[0] != wolf {
			t.Fatalf("进场事件错误 %+v", b)
		}
	}
}
