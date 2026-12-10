package main

import (
	"fmt"
	"sort"
	"time"

	"github.com/example/mmo-server/internal/protocol"
)

// batchProbe 只记录压测连接实际收到的服务端推送，所有字段由 slot.mu 保护。
type batchProbe struct {
	generation, sequence uint64
	visible              map[int64]bool
	seenSnapshots        map[int64]bool // 保留本代次所有出现事件，后续全量不能掩盖短暂串线
	lastFull             time.Time
	watchUID             int64
	wantEnter            bool
	started              time.Time
	latency              time.Duration
	dropWolf             int64
	dropped, recovered   uint64
}

// acceptGeneration 允许新代次首包先于 RPC 返回，清除上一张地图的观测。
func (s *slot) acceptGeneration(gen uint64) bool {
	if !batchMode {
		return true
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if gen == 0 || gen < s.generation {
		return false
	}
	if gen > s.generation {
		s.resetGeneration(gen)
	}
	return true
}

// resetGeneration 在持锁状态下切换测试观测窗口。
func (s *slot) resetGeneration(gen uint64) {
	s.generation = gen
	s.sequence = 0
	s.lastFull = time.Time{}
	s.seenSnapshots = map[int64]bool{}
	s.snaps = map[int64]*protocol.CombatSnapshot{}
	s.visible = map[int64]bool{}
	s.gones = nil
}

// observeBatch 按服务端代次和序号解析。故障注入只跳过指定狼的离场增量。
func (s *slot) observeBatch(b *protocol.AOIBatch) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if b.Generation < s.generation || b.Generation == 0 {
		return
	}
	if b.Generation > s.generation {
		s.resetGeneration(b.Generation)
	}
	if b.Sequence <= s.sequence {
		return
	}
	if !b.Full {
		for _, id := range b.LeftUids {
			if id == s.dropWolf && s.dropped == 0 {
				s.dropped = b.Sequence
				return
			}
		}
		if s.sequence == 0 || b.Sequence != s.sequence+1 {
			return
		}
	}
	next := s.visible
	if b.Full {
		s.lastFull = time.Now()
		next = map[int64]bool{}
		s.snaps = map[int64]*protocol.CombatSnapshot{}
	}
	for _, snap := range b.Snapshots {
		next[snap.Uid] = true
		s.seenSnapshots[snap.Uid] = true
		s.snaps[snap.Uid] = snap
		s.recordPush(snap.Uid, true)
	}
	if b.Full {
		for id := range s.visible {
			if !next[id] {
				s.gones = append(s.gones, id)
				s.recordPush(id, false)
			}
		}
		if s.dropped > 0 && !next[s.dropWolf] {
			s.recovered = b.Sequence
		}
	}
	for _, id := range b.LeftUids {
		delete(next, id)
		delete(s.snaps, id)
		s.gones = append(s.gones, id)
		s.recordPush(id, false)
	}
	s.visible = next
	s.sequence = b.Sequence
}

// watchPush 从发起移动前开始计时，只取指定实体对应的第一条通知。
func (s *slot) watchPush(id int64, enter bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.watchUID = id
	s.wantEnter = enter
	s.started = time.Now()
	s.latency = 0
}

// recordPush 在回调持锁期间记录到达时间，不把等待轮询间隔计入。
func (s *slot) recordPush(id int64, enter bool) {
	if s.watchUID == id && enter == s.wantEnter && s.latency == 0 {
		s.latency = time.Since(s.started)
	}
}

// pushStats 按观察者输出移动请求到视野通知的延迟，缺样或超时均判失败。
func pushStats(label string, slots []*slot) bool {
	var lats []time.Duration
	for _, s := range slots {
		s.mu.Lock()
		d := s.latency
		s.mu.Unlock()
		if d > 0 {
			lats = append(lats, d)
		}
	}
	if len(lats) == 0 {
		return false
	}
	sort.Slice(lats, func(i, j int) bool { return lats[i] < lats[j] })
	fmt.Printf("%s推送 样本=%d p95=%s max=%s\n", label, len(lats), pct(lats, 95), pct(lats, 100))
	return len(lats) == len(slots) && lats[len(lats)-1] <= 2*time.Second
}

// waitOwnHit 仅接受自己对本次目标的普攻，避免其他玩家的命中误计为成功。
func (s *slot) waitOwnHit(limit time.Duration) bool {
	deadline := time.Now().Add(limit)
	for time.Now().Before(deadline) {
		s.mu.Lock()
		for _, f := range s.frames {
			for _, h := range f.Hits {
				if h.SourceUid == s.uid && h.TargetUid == s.wolf && h.SkillId == 1 && h.Amount > 0 && h.Dead == (h.TargetHp == 0) {
					s.mu.Unlock()
					return true
				}
			}
		}
		s.mu.Unlock()
		time.Sleep(10 * time.Millisecond)
	}
	return false
}

// checkFullRecovery 主动丢弃一份离场增量，验证下一次真实全量能清除旧实体。
func checkFullRecovery(s *slot) bool {
	// 在移动请求前开启一次性丢包观测，要求确实跳过离场增量才算通过。
	deadline := time.Now().Add(4 * time.Second)
	for {
		s.mu.Lock()
		ready := time.Since(s.lastFull) < time.Second && s.visible[s.wolf]
		if ready {
			s.dropWolf = s.wolf
		}
		s.mu.Unlock()
		if ready {
			break
		}
		if time.Now().After(deadline) {
			fmt.Println("未收到含狼的全量快照")
			return false
		}
		time.Sleep(10 * time.Millisecond)
	}
	start := time.Now()
	if code, _ := moveTo(s, 80, 0, 10); code != 0 {
		return false
	}
	for time.Since(start) < 4*time.Second {
		s.mu.Lock()
		lost, full := s.dropped, s.recovered
		s.mu.Unlock()
		if full > lost && lost > 0 {
			fmt.Printf("漏包恢复 丢弃序号=%d 全量序号=%d 用时=%s\n", lost, full, time.Since(start).Round(time.Millisecond))
			return true
		}
		time.Sleep(10 * time.Millisecond)
	}
	fmt.Println("指定离场增量未丢弃或全量未恢复")
	return false
}
