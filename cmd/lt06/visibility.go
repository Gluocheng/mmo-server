package main

import (
	"fmt"
	"sync"
	"time"

	pomeloMessage "github.com/cherry-game/cherry/net/parser/pomelo/message"
	"github.com/example/mmo-server/internal/protocol"
)

// observeCombat 在登录前绑定，按客户端实际收到的顺序维护战斗单位集合。
func (s *slot) observeCombat() {
	s.visible = make(map[int64]bool)
	s.c.On("onAOIBatch", func(msg *pomeloMessage.Message) {
		var batch protocol.AOIBatch
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.c.Serializer().Unmarshal(msg.Data, &batch) != nil {
			s.invalid++
			return
		}
		s.applyBatch(&batch)
	})
	s.c.On("onCombatSnapshot", func(msg *pomeloMessage.Message) {
		var snap protocol.CombatSnapshot
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.c.Serializer().Unmarshal(msg.Data, &snap) != nil || snap.Uid == 0 {
			s.invalid++
			return
		}
		s.visible[snap.Uid] = true
	})
	s.c.On("onCombatGone", func(msg *pomeloMessage.Message) {
		var gone protocol.CombatGone
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.c.Serializer().Unmarshal(msg.Data, &gone) != nil || gone.Uid == 0 {
			s.invalid++
			return
		}
		delete(s.visible, gone.Uid)
	})
}

// beginView 以成功回包为准切换代次，早到的推送由周期全量校准补齐。
func (s *slot) beginView(gen uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if gen == 0 || gen == s.generation {
		return
	}
	s.generation = gen
	s.sequence = 0
	s.waitFull = true
	s.visible = make(map[int64]bool)
}

// applyBatch 在接收锁内执行，漏序后等待全量，丢失最后一包也能在周期校准时恢复。
func (s *slot) applyBatch(b *protocol.AOIBatch) {
	if b.Generation != s.generation || b.Sequence <= s.sequence {
		return
	}
	if !b.Full && (s.waitFull || b.Sequence != s.sequence+1) {
		s.waitFull = true
		return
	}
	if b.Full {
		s.visible = make(map[int64]bool)
		s.positions = make(map[int64]bool)
		s.waitFull = false
	}
	s.sequence = b.Sequence
	for _, unit := range b.Upserts {
		s.positions[unit.Uid] = true
	}
	for _, snap := range b.Snapshots {
		s.visible[snap.Uid] = true
	}
	for _, uid := range b.LeftUids {
		delete(s.positions, uid)
		delete(s.visible, uid)
	}
}

// diffPlayers 使用切图回包确定归属。所有玩家静止于出生点，同图同线应互相可见（含自己）。
func (s *slot) diffPlayers(group []*slot) (missing, extra int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, peer := range group {
		expected := peer.sceneID == s.sceneID && peer.line == s.line
		if expected && !s.visible[peer.uid] {
			missing++
		}
		if !expected && s.visible[peer.uid] {
			extra++
		}
	}
	return
}

// verifyPlayers 给客户端留出处理在途推送的时间，在断连前统计最终集合的差异。
func verifyPlayers(group []*slot) bool {
	time.Sleep(4 * time.Second)
	// 同图切换返回服务端即时 AOI，不改变位置或战斗状态。独立核对怪物和玩家。
	var wg sync.WaitGroup
	failures := make([]int, len(group))
	for i, s := range group {
		wg.Add(1)
		go func(i int, s *slot) {
			defer wg.Done()
			var view protocol.SceneSwitchResponse
			code, err := call(s.c, "game.player.switchScene", &protocol.SceneSwitchRequest{SceneId: s.sceneID}, &view)
			if err != nil || code != 0 || view.Line != s.line || view.SceneId != s.sceneID {
				failures[i] = 1
				return
			}
			expected := map[int64]bool{s.uid: true}
			for _, unit := range view.Nearby {
				expected[unit.Uid] = true
			}
			s.mu.Lock()
			defer s.mu.Unlock()
			if combatBatch && (s.generation == 0 || s.generation != view.AoiGeneration || s.waitFull) {
				failures[i] = 1
				return
			}
			// 战斗快照包含自己，位置集合只包含邻居，两个集合分别核对。
			if combatBatch && len(s.positions) != len(view.Nearby) {
				failures[i] = 1
				return
			}
			if len(expected) != len(s.visible) {
				failures[i] = 1
				return
			}
			for uid := range expected {
				if !s.visible[uid] || (combatBatch && uid != s.uid && !s.positions[uid]) {
					failures[i] = 1
					return
				}
			}
		}(i, s)
	}
	wg.Wait()
	fmt.Printf("服务端全实体视野不一致或查询失败=%d\n", count(failures, 1))
	missing, extra, affected, invalid := 0, 0, 0, 0
	for _, s := range group {
		m, e := s.diffPlayers(group)
		s.mu.Lock()
		bad := s.invalid
		s.mu.Unlock()
		if m+e+bad > 0 {
			affected++
		}
		missing += m
		extra += e
		invalid += bad
	}
	fmt.Printf("视野校验 客户端=%d 异常客户端=%d 缺失玩家=%d 多出玩家=%d 无效推送=%d\n", len(group), affected, missing, extra, invalid)
	return affected == 0 && count(failures, 1) == 0
}
