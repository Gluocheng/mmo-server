package world

import "time"

// AOIBatchView 记录一名观察者相对上一批的视野变化。
type AOIBatchView struct {
	UID        int64
	AgentPath  string
	SceneID    int32
	Line       int32
	Generation uint64
	Upserts    []Nearby
	LeftUIDs   []int64
	Sequence   uint64
	Full       bool
	SnapUIDs   []int64
}

// aoiGeneration 由 mu 保护。重连或切图后使用新代次，客户端据此过滤旧批次。
var aoiGeneration uint64

// startAOI 在持有 mu 时初始化协议能力，并用进场或切图回包里的视野作为首批比较基准。
func (st *playerState) startAOI(capable, enabled bool, view *RoomView) {
	st.aoiCapable = capable
	if !capable {
		return
	}
	aoiGeneration++
	st.aoiGeneration = aoiGeneration
	view.AOIGeneration = aoiGeneration
	st.aoiBatch = enabled
	if enabled {
		st.aoiSeen = make(map[int64]Nearby, len(view.Nearby))
		for _, unit := range view.Nearby {
			st.aoiSeen[unit.UID] = unit
		}
	}
}

// UsesAOIBatch 判断当前观察者是否使用合批，供旧推送路径按接收者过滤。
func UsesAOIBatch(uid int64) bool {
	mu.RLock()
	defer mu.RUnlock()
	return inRoom[uid].aoiBatch
}

// CollectAOIBatches 由单个广播循环调用。先截取同一时刻的位置，再在锁外计算各观察者的视野变化。
func CollectAOIBatches() []AOIBatchView {
	type roomKey struct{ scene, line int32 }
	mu.RLock()
	rooms := make(map[roomKey]map[int64]playerState)
	// 只拷贝有批量观察者的分线，同时保留线上所有单位的位置。
	for _, st := range inRoom {
		if st.aoiBatch {
			rooms[roomKey{st.sceneID, st.line}] = nil
		}
	}
	if len(rooms) == 0 {
		mu.RUnlock()
		return nil
	}
	for uid, st := range inRoom {
		key := roomKey{st.sceneID, st.line}
		if room, ok := rooms[key]; ok {
			if room == nil {
				room = make(map[int64]playerState)
				rooms[key] = room
			}
			room[uid] = st
		}
	}
	mu.RUnlock()

	now := time.Now()
	var batches []AOIBatchView
	for _, room := range rooms {
		for uid, observer := range room {
			if !observer.aoiBatch {
				continue
			}
			batch := AOIBatchView{
				UID: uid, AgentPath: observer.agentPath, SceneID: observer.sceneID,
				Line: observer.line, Generation: observer.aoiGeneration,
			}
			// 全量校准覆盖末包丢失，其余心跳只发送实际变化。
			batch.Full = observer.combatAOI && !now.Before(observer.nextFull)
			if batch.Full {
				batch.SnapUIDs = append(batch.SnapUIDs, uid)
			}
			next := make(map[int64]Nearby, len(observer.aoiSeen))
			for otherUID, other := range room {
				if otherUID == uid || !withinAOI(observer.x, observer.z, other.x, other.z) {
					continue
				}
				unit := Nearby{UID: otherUID, X: other.x, Y: other.y, Z: other.z, ActorType: other.actorType, ConfigID: other.configID}
				next[otherUID] = unit
				if _, seen := observer.aoiSeen[otherUID]; observer.combatAOI && (batch.Full || !seen) {
					batch.SnapUIDs = append(batch.SnapUIDs, otherUID)
				}
				if prev, ok := observer.aoiSeen[otherUID]; batch.Full || !ok || prev != unit {
					batch.Upserts = append(batch.Upserts, unit)
				}
			}
			for otherUID := range observer.aoiSeen {
				if _, ok := next[otherUID]; !ok {
					batch.LeftUIDs = append(batch.LeftUIDs, otherUID)
				}
			}
			if !batch.Full && len(batch.Upserts)+len(batch.LeftUIDs) == 0 {
				continue
			}
			mu.Lock()
			// 计算期间玩家可能切图或断线。只有代次仍匹配才推进视野基准。
			current, ok := inRoom[uid]
			if ok && current.aoiGeneration == batch.Generation {
				if current.combatAOI {
					current.aoiSeq++
					batch.Sequence = current.aoiSeq
				}
				if batch.Full {
					current.nextFull = now.Add(3 * time.Second)
				}
				current.aoiSeen = next
				inRoom[uid] = current
				batches = append(batches, batch)
			}
			mu.Unlock()
		}
	}
	return batches
}
