package main

import (
	"fmt"
	"time"

	pomeloMessage "github.com/cherry-game/cherry/net/parser/pomelo/message"
	"github.com/example/mmo-server/internal/protocol"
)

// checkMixed 验证两种客户端对同一次移动各收各的协议，切图后旧视野能清除。
func checkMixed(slots []*slot) bool {
	mover, old, batch := slots[0], slots[1], slots[2]
	if !waitAOI(func() bool { return batch.saw(mover.uid) || hasVisible(batch, mover.uid, 0) }) {
		fmt.Println("混合客户端初始视野缺少移动者")
		return false
	}
	batch.reset()
	old.reset()
	if code, _ := moveTo(mover, 1, 0, 0); code != 0 {
		fmt.Printf("混合客户端移动失败 code=%d\n", code)
		return false
	}
	if !waitAOI(func() bool { return old.saw(mover.uid) && hasVisible(batch, mover.uid, 1) }) {
		fmt.Println("旧 onMove 或新 onAOIBatch 未收到位置")
		return false
	}
	var switched protocol.SceneSwitchResponse
	code, err := call(mover.c, "game.player.switchScene", &protocol.SceneSwitchRequest{SceneId: 2}, &switched)
	if err != nil || switched.SceneId != 2 || switched.AoiGeneration <= mover.generation {
		fmt.Printf("切图失败 code=%d err=%v\n", code, err)
		return false
	}
	if !waitAOI(func() bool {
		batch.mu.Lock()
		defer batch.mu.Unlock()
		return batch.visible[mover.uid] == nil && batch.visible[old.uid] != nil && batch.legacyMoves == 0
	}) {
		fmt.Println("切图后批量观察者的视野不正确")
		return false
	}
	fmt.Println("新旧客户端同线移动及切图通过")
	return true
}

// hasVisible 检查本地视野中是否已收到指定单位的横坐标。
func hasVisible(s *slot, uid int64, x float32) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	unit := s.visible[uid]
	return unit != nil && unit.X == x
}

// waitAOI 在有限时间内等待异步推送达到预期。
func waitAOI(done func() bool) bool {
	deadline := time.Now().Add(3 * time.Second)
	for {
		if done() {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// onAOIBatch 缓存先于进场回包处理的批次，等初始视野建立后再应用。
func (s *slot) onAOIBatch(msg *pomeloMessage.Message) {
	var batch protocol.AOIBatch
	if s.c.Serializer().Unmarshal(msg.Data, &batch) != nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.generation == 0 {
		s.early = append(s.early, &batch)
		return
	}
	s.applyBatch(&batch)
}

// initView 以进场回包为初始视野，再补上提前到达的批次。
func (s *slot) initView(rsp *protocol.EnterGameResponse) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.scene, s.line, s.generation = rsp.SceneId, rsp.Line, rsp.AoiGeneration
	s.visible = make(map[int64]*protocol.SceneActor, len(rsp.Nearby))
	for _, unit := range rsp.Nearby {
		s.visible[unit.Uid] = unit
	}
	for _, batch := range s.early {
		s.applyBatch(batch)
	}
	s.early = nil
}

// applyBatch 在持有 s.mu 时更新视野，只接受当前场景、分线和代次的推送。
func (s *slot) applyBatch(batch *protocol.AOIBatch) {
	if batch.Generation != s.generation || batch.SceneId != s.scene || batch.Line != s.line {
		return
	}
	s.batches++
	for _, uid := range batch.LeftUids {
		delete(s.visible, uid)
	}
	for _, unit := range batch.Upserts {
		s.visible[unit.Uid] = unit
		s.got[unit.Uid]++
	}
}

// waitView 等所有客户端的视野收敛，超时时打印实际符合预期的人数。
func waitView(label string, slots []*slot, nearby func(int, int) bool, position func(int, *protocol.SceneActor) bool) bool {
	deadline := time.Now().Add(3 * time.Second)
	for {
		ok := 0
		for i, s := range slots {
			if viewMatches(s, slots, i, nearby, position) {
				ok++
			}
		}
		if ok == len(slots) || time.Now().After(deadline) {
			fmt.Printf("%s=%d/%d\n", label, ok, len(slots))
			return ok == len(slots)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// viewMatches 核对视野内应有的成员和坐标，并用数量检查是否残留了视野外角色。
func viewMatches(s *slot, slots []*slot, i int, nearby func(int, int) bool, position func(int, *protocol.SceneActor) bool) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	want := 0
	for j, peer := range slots {
		if i == j || !nearby(i, j) {
			continue
		}
		want++
		unit := s.visible[peer.uid]
		if unit == nil || (position != nil && !position(j, unit)) {
			return false
		}
	}
	return len(s.visible) == want
}

// printBatches 汇总整轮收到的批次数和单连接最大值。
func printBatches(slots []*slot) {
	total, peak := 0, 0
	for _, s := range slots {
		s.mu.Lock()
		total += s.batches
		peak = max(peak, s.batches)
		s.mu.Unlock()
	}
	fmt.Printf("AOI 批次总数=%d 单连接整场最多=%d\n", total, peak)
}
