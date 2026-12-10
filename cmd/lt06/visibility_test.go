package main

import (
	"testing"

	"github.com/example/mmo-server/internal/protocol"
)

// 同一批玩家换图后，即使人数相等，错看其他分线的玩家也必须报错。
func TestPlayerVisibility(t *testing.T) {
	players := []*slot{{uid: 10, sceneID: 2, line: 1}, {uid: 11, sceneID: 2, line: 1}, {uid: 12, sceneID: 2, line: 2}}
	players[0].visible = map[int64]bool{10: true, 12: true}
	missing, extra := players[0].diffPlayers(players)
	if missing != 1 || extra != 1 {
		t.Fatalf("缺失=%d 多出=%d", missing, extra)
	}
}

// 客户端等全量包重建漏序视野，旧代次抵达也不能污染新图。
func TestBatchRecovery(t *testing.T) {
	s := &slot{generation: 2, visible: map[int64]bool{}}
	full := &protocol.AOIBatch{Generation: 2, Sequence: 1, Full: true, Snapshots: []*protocol.CombatSnapshot{{Uid: 7}}}
	s.applyBatch(full)
	s.applyBatch(&protocol.AOIBatch{Generation: 2, Sequence: 3, LeftUids: []int64{7}})
	if !s.visible[7] || !s.waitFull {
		t.Fatal("漏序应等待全量校准")
	}
	full.Sequence = 4
	full.Snapshots = []*protocol.CombatSnapshot{{Uid: 8}}
	s.applyBatch(full)
	full.Generation = 1
	full.Sequence = 5
	full.Snapshots = nil
	s.applyBatch(full)
	if s.visible[7] || !s.visible[8] || s.waitFull {
		t.Fatal("新全量未恢复或旧代次污染")
	}
}
