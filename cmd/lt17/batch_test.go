package main

import (
	"testing"

	"github.com/example/mmo-server/internal/protocol"
)

// 故障注入后普通增量不能修复视野；全量须清掉旧狼，同时保留本代次曾收到的快照用于查串线。
func TestDroppedRemovalRequiresFull(t *testing.T) {
	const wolf = 7
	s := &slot{}
	s.observeBatch(&protocol.AOIBatch{Generation: 2, Sequence: 1, Full: true, Snapshots: []*protocol.CombatSnapshot{{Uid: wolf}}})
	s.dropWolf = wolf
	s.observeBatch(&protocol.AOIBatch{Generation: 2, Sequence: 2, LeftUids: []int64{wolf}})
	s.observeBatch(&protocol.AOIBatch{Generation: 2, Sequence: 3, LeftUids: []int64{wolf}})
	if s.dropped != 2 || !s.visible[wolf] || s.recovered != 0 {
		t.Fatal("漏序后错误地推进了观测状态")
	}
	s.observeBatch(&protocol.AOIBatch{Generation: 2, Sequence: 4, Full: true})
	s.observeBatch(&protocol.AOIBatch{Generation: 1, Sequence: 5, Full: true, Snapshots: []*protocol.CombatSnapshot{{Uid: wolf}}})
	if s.recovered != 4 || s.visible[wolf] || !s.seenSnapshots[wolf] {
		t.Fatal("全量校准或历史快照记录错误")
	}
}
