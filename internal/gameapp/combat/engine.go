package combat

import (
	"crypto/rand"
	"math"
	"sort"
	"sync"

	gcruntime "github.com/example/mmo-server/gameconfig/pkg/runtime"
	"github.com/example/mmo-server/internal/code"
	"github.com/example/mmo-server/internal/gameapp/world"
	"github.com/example/mmo-server/internal/gtime"
)

// Hit 是一拍内的一次伤害、治疗或复活。
type Hit struct {
	SourceUID int64 // 造成这次变化的单位
	TargetUID int64 // 被命中的单位
	SkillID   int32 // 技能 id，怪物出手为 0
	BuffID    int32 // 持续效果 id，普通技能命中为 0
	Amount    int32 // 实际扣血或治疗量
	Heal      bool  // true 表示治疗或复活回血
	TargetHP  int32 // 结算后目标当前生命
	Dead      bool  // 这次结算后目标是否死亡
	Crit      bool  // 这一下已经按暴击乘数算过
	Dodge     bool  // 这一下被躲开，没有掉血也没有暴击
}

// BuffView 是快照里的一条 Buff。
type BuffView struct {
	ID       int32 // Buff id
	Stacks   int32 // 层数
	ExpireAt int64 // 到期毫秒
}

// BuffChange 是这一拍某单位的 Buff 变化。层数 0 表示卸下。
type BuffChange struct {
	UID      int64 // 单位
	ID       int32 // Buff id
	Stacks   int32 // 变化后的层数，0 表示卸下
	ExpireAt int64 // 到期毫秒，卸下时为 0
}

// StatChange 是三项属性或六项百分比相对上一拍变了的单位。
type StatChange struct {
	UID             int64 // 单位
	HP              int32 // 当前生命
	MaxHP           int32 // 最终生命上限
	Attack          int32 // 最终攻击
	Defense         int32 // 最终防御
	CritRate        int32 // 最终暴击率
	CritDamage      int32 // 最终暴击伤害
	Penetrate       int32 // 最终穿透
	DamageBonus     int32 // 最终伤害加成
	DamageReduction int32 // 最终受伤减免
	Lifesteal       int32 // 最终吸血
	DodgeRate       int32 // 最终躲闪率，万分比
	HitRate         int32 // 最终命中率，万分比
}

// SelfView 是截断时单独保留的观众自己的战斗外观。
type SelfView struct {
	HP              int32      // 当前生命
	MaxHP           int32      // 最终生命上限
	Attack          int32      // 最终攻击
	Defense         int32      // 最终防御
	CritRate        int32      // 最终暴击率
	CritDamage      int32      // 最终暴击伤害
	Penetrate       int32      // 最终穿透
	DamageBonus     int32      // 最终伤害加成
	DamageReduction int32      // 最终受伤减免
	Lifesteal       int32      // 最终吸血
	DodgeRate       int32      // 最终躲闪率，万分比
	HitRate         int32      // 最终命中率，万分比
	Buffs           []BuffView // 自己身上的全部 Buff
}

// Frame 是一名观众这一拍要收到的合并包。
type Frame struct {
	ViewerUID int64        // 接收这条战斗帧的玩家
	AgentPath string       // 该玩家的网关连接路径
	Tick      int64        // 本进程递增的拍序号，空拍会跳号
	Hits      []Hit        // 这一拍合并后的命中
	Buffs     []BuffChange // 这一拍看见的 Buff 变化
	Stats     []StatChange // 这一拍看见的三项属性变化
	Truncated bool         // 超过单包上限，多出来的变化被丢掉
	Self      *SelfView    // 仅截断时带上，自己的生命、属性和 Buff
}

// skillSnap 是入队时拷下的技能数值，热更不会改已经排队的这一下。
type skillSnap struct {
	id        int32  // 技能 id
	target    string // single 点名，aoe_self 自身圆心
	castRange int32  // 点名距离
	radius    int32  // 范围斩半径
	damage    int32  // 附加伤害，与攻击力系数相加
	factor    int32  // 攻击力百分比
	buffID    int32  // 命中后要挂的 Buff，0 表示不挂
}

// intent 是已经通过校验、等下一拍结算的一次出手。
type intent struct {
	uid    int64     // 施法者
	skill  skillSnap // 入队时的技能拷贝
	target int64     // 点名目标，范围技能不用
}

// buffInst 是单位身上的一条 Buff，数值在挂上时拷贝。
type buffInst struct {
	id         int32      // 配表 Buff id
	source     int64      // 施加者，持续伤害记在这个人头上
	effect     buffEffect // dot、hot、stun 或 attr
	value      int32      // 一层的跳伤、治疗或属性加成
	intervalMs int64      // 跳伤或治疗间隔
	expireAt   int64      // 到期毫秒，到点不再计入
	nextTick   int64      // 下一跳的毫秒时间
	stacks     int32      // 当前层数
	maxStack   int32      // 层数上限
	stat       statKind   // attr 加成的属性
	mode       attrMode   // flat 固定值，percent 百分比
}

// unit 是战斗里的一名玩家或一只怪物。离场即删，不落库。
type unit struct {
	hp                int32       // 当前生命
	maxHP             int32       // 最终生命上限，含属性 Buff
	attack            int32       // 最终攻击
	defense           int32       // 最终防御
	eqHPFlat          int32       // 穿着提供的生命固定值
	eqAtkFlat         int32       // 穿着提供的攻击固定值
	eqDefFlat         int32       // 穿着提供的防御固定值
	eqHPPct           int32       // 穿着提供的生命百分比
	eqAtkPct          int32       // 穿着提供的攻击百分比
	eqDefPct          int32       // 穿着提供的防御百分比
	eqCritRate        int32       // 穿着提供的暴击率百分点
	eqCritDamage      int32       // 穿着提供的暴击伤害百分点
	eqPenetrate       int32       // 穿着提供的穿透百分点
	eqDamageBonus     int32       // 穿着提供的伤害加成百分点
	eqDamageReduction int32       // 穿着提供的受伤减免百分点
	eqLifesteal       int32       // 穿着提供的吸血百分点
	critRate          int32       // 最终暴击率，0 到 100
	critDamage        int32       // 最终暴击伤害，最低 0
	penetrate         int32       // 最终穿透，0 到 100
	damageBonus       int32       // 最终伤害加成，最低 0
	damageReduction   int32       // 最终受伤减免，0 到 75
	lifesteal         int32       // 最终吸血，0 到 100
	dodge             int32       // 最终躲闪率，万分比，0 到 10000
	eqDodge           int32       // 穿着提供的躲闪率万分比
	hit               int32       // 最终命中率，万分比，0 到 10000
	eqHit             int32       // 穿着提供的命中率万分比
	baseMaxHP         int32       // 进场或刷出时拷下的生命上限
	baseAttack        int32       // 进场或刷出时拷下的攻击
	baseDefense       int32       // 进场或刷出时拷下的防御
	dead              bool        // 是否已死亡
	deadAt            int64       // 死亡时的毫秒时间
	buffs             []*buffInst // 身上还没到期的 Buff

	monster        bool               // true 表示怪物，不走玩家进场
	templateID     int32              // 怪物模板 id
	spawnID        int32              // 刷怪点 id
	slot           int32              // 同一刷怪点上的第几只
	moveSpeed      float32            // 每秒位移
	attackRange    float32            // 可以出手的距离
	attackInterval int64              // 怪物出手间隔毫秒
	aggroRange     float32            // 开始追击的距离
	leashRange     float32            // 超过则回家的距离
	respawnMs      int64              // 死亡后复活毫秒
	homeX          float32            // 出生点 X
	homeY          float32            // 出生点 Y
	homeZ          float32            // 出生点 Z
	sceneID        int32              // 所在地图
	line           int32              // 所在分线
	target         int64              // 怪物当前追击的玩家
	nextAttack     int64              // 怪物下一击的毫秒时间
	playerID       int64              // 玩家角色 id，击杀奖励发给这个角色
	lastHit        int64              // 把这只怪物打到 0 的单位
	damage         map[int64]*hurtRec // 这一条命里每个玩家的实际扣血
}

// hurtRec 是一名玩家对这只怪物这一条命造成的实际扣血。
type hurtRec struct {
	total    int32 // 这一条命的伤害合计
	at       int64 // 达到当前合计的毫秒时间
	playerID int64 // 出手时的角色 id
}

// Hurt 是结算时抄出来的一条伤害。
type Hurt struct {
	UID      int64 // 造成伤害的玩家
	PlayerID int64 // 发奖用的角色 id
	Damage   int32 // 实际扣血合计
	At       int64 // 达到该伤害的毫秒时间
}

// KillSnap 是一只怪物死亡时的伤害榜。复活前已经从单位上清掉。
type KillSnap struct {
	EventID    string // 死亡时生成，重放沿用，复活后再次死亡重新生成。
	MonsterUID int64  // 死亡的怪物实例
	TemplateID int32  // 怪物模板，用来查击杀奖励
	SceneID    int32  // 死亡时所在地图
	Line       int32  // 死亡时所在分线
	LastHit    int64  // 最后一击的单位
	Hits       []Hurt // 这一条命的伤害榜
}

// appearance 记下上一拍同步出去的属性和 Buff，用来算这一拍的变化。
type appearance struct {
	maxHP           int32
	attack          int32
	defense         int32
	critRate        int32
	critDamage      int32
	penetrate       int32
	damageBonus     int32
	damageReduction int32
	lifesteal       int32
	dodge           int32
	hit             int32
	buffs           map[int32]BuffView
}

var (
	mu           sync.Mutex
	units        = map[int64]*unit{}
	cds          = map[int64]map[int32]int64{}
	queue        []intent
	pendingKills []KillSnap
	published    = map[int64]appearance{}
	tickSeq      int64
	nowFn        = func() int64 { return gtime.Now().UnixMilli() }
)

// ResetForTest 清空战斗内存状态并恢复时钟。仅测试调用。
func ResetForTest() {
	mu.Lock()
	defer mu.Unlock()
	units = map[int64]*unit{}
	cds = map[int64]map[int32]int64{}
	queue = nil
	pendingKills = nil
	published = map[int64]appearance{}
	tickSeq = 0
	nowFn = func() int64 { return gtime.Now().UnixMilli() }
	storeMonsterSteps(nil)
	resetCritRoll()
	resetDodgeRoll()
}

// SetClockForTest 固定当前毫秒，便于步进心跳。仅测试调用。
func SetClockForTest(now int64) {
	mu.Lock()
	defer mu.Unlock()
	nowFn = func() int64 { return now }
}

// Enter 进场满血，并清掉该单位的冷却与 Buff。最大生命读配表。
func Enter(uid int64) {
	if uid < 1 {
		return
	}
	c, ok := gcruntime.CombatConstRow()
	if !ok || c.MaxHP < 1 {
		return
	}
	mu.Lock()
	defer mu.Unlock()
	units[uid] = &unit{
		hp: c.MaxHP, maxHP: c.MaxHP, baseMaxHP: c.MaxHP,
		attack: c.Attack, baseAttack: c.Attack,
		defense: c.Defense, baseDefense: c.Defense,
	}
	delete(cds, uid)
	commitAppearance(uid)
}

// SetPlayer 记下这个 uid 当前进场的角色。击杀奖励发给这个角色。
func SetPlayer(uid, playerID int64) {
	if uid < 1 || playerID < 1 {
		return
	}
	mu.Lock()
	defer mu.Unlock()
	if u := units[uid]; u != nil && !u.monster {
		u.playerID = playerID
	}
}

// TakeKills 取出上一拍死亡怪物的伤害榜。
func TakeKills() []KillSnap {
	mu.Lock()
	defer mu.Unlock()
	out := pendingKills
	pendingKills = nil
	return out
}

// Leave 离场时丢掉生命、冷却、Buff 和尚未结算的技能。
func Leave(uid int64) {
	mu.Lock()
	defer mu.Unlock()
	delete(units, uid)
	delete(cds, uid)
	delete(published, uid)
	kept := make([]intent, 0, len(queue))
	for _, it := range queue {
		if it.uid != uid {
			kept = append(kept, it)
		}
	}
	queue = kept
}

// Snapshot 只读当前生命。未进战斗时 ok 为 false。
func Snapshot(uid int64) (hp, maxHP int32, alive, ok bool) {
	mu.Lock()
	defer mu.Unlock()
	u, found := units[uid]
	if !found {
		return 0, 0, false, false
	}
	return u.hp, u.maxHP, !u.dead, true
}

// Cast 接受技能意图。非法技能、禁手、冷却、距离和死亡立刻返回；扣血在下一拍。
func Cast(uid int64, skillID int32, targetUID int64) int32 {
	sk, ok := gcruntime.Skill(skillID)
	if !ok || (sk.Target != "single" && sk.Target != "aoe_self") {
		return code.CombatSkillInvalid
	}
	mu.Lock()
	defer mu.Unlock()
	u := units[uid]
	if u == nil {
		return code.PlayerNotEntered
	}
	if u.dead {
		return code.CombatSelfDead
	}
	now := nowFn()
	if stunned(u, now) {
		return code.CombatStunned
	}
	if !sceneAllowsCombat(uid) {
		return code.SceneCombatDisabled
	}
	if ready, exists := cds[uid][skillID]; exists && now < ready {
		return code.CombatCooldown
	}
	if sk.Target == "single" {
		if targetUID < 1 || targetUID == uid {
			return code.CombatTargetInvalid
		}
		tgt := units[targetUID]
		if tgt == nil {
			return code.CombatTargetInvalid
		}
		if tgt.dead {
			return code.CombatTargetDead
		}
		if !inRange(uid, targetUID, sk.CastRange) {
			return code.CombatOutOfRange
		}
	}
	if cds[uid] == nil {
		cds[uid] = map[int32]int64{}
	}
	cds[uid][skillID] = now + int64(sk.CooldownMs)
	queue = append(queue, intent{
		uid: uid,
		skill: skillSnap{
			id: sk.ID, target: sk.Target, castRange: sk.CastRange,
			radius: sk.Radius, damage: sk.Damage, factor: sk.Factor, buffID: sk.BuffID,
		},
		target: targetUID,
	})
	return code.OK
}

// ApplyBuff 按当前配表给单位挂 Buff，并拷贝当时的数值。
func ApplyBuff(uid int64, buffID int32) int32 {
	def, ok := gcruntime.Buff(buffID)
	if !ok || !validBuff(def) {
		return code.CombatBuffInvalid
	}
	mu.Lock()
	defer mu.Unlock()
	u := units[uid]
	if u == nil {
		return code.PlayerNotEntered
	}
	if u.dead {
		return code.CombatSelfDead
	}
	now := nowFn()
	if stunned(u, now) {
		return code.CombatStunned
	}
	applyBuff(u, uid, def, now)
	return code.OK
}

// Tick 结算队列、Buff、怪物行动和复活，并按观众合成广播包。
// 怪物位移在放开战斗锁之后才写入房间。
func Tick() []Frame {
	mu.Lock()
	now := nowFn()
	pending := queue
	queue = nil
	var hits []Hit
	for _, it := range pending {
		hits = append(hits, resolveIntent(it, now)...)
	}
	hits = append(hits, tickBuffs(now)...)
	hits = append(hits, tickRespawn(now)...)
	steps, attacks := tickMonsters(now)
	hits = append(hits, attacks...)
	capN := 64
	if c, ok := gcruntime.CombatConstRow(); ok && c.FrameEventCap > 0 {
		capN = int(c.FrameEventCap)
	}
	tickSeq++
	buffs, stats := collectDiffs()
	frames := buildFrames(hits, buffs, stats, capN, tickSeq)
	commitAll()
	mu.Unlock()
	seen := make([]seenBefore, 0, len(steps))
	for _, step := range steps {
		seen = append(seen, seenBefore{UID: step.UID, Before: world.NearbyUIDs(step.UID)})
		world.SetPosition(step.UID, step.X, step.Y, step.Z)
	}
	storeSeen(seen)
	storeMonsterSteps(steps)
	return frames
}

func validBuff(def gcruntime.BuffDef) bool {
	if def.DurationMs < 1 {
		return false
	}
	switch buffEffect(def.Effect) {
	case effectDot, effectHot:
		return def.Value > 0
	case effectStun:
		return true
	case effectAttr:
		st, ok := gcruntime.StatByName(def.Stat)
		if !ok || !st.Settle {
			return false
		}
		switch attrMode(def.Mode) {
		case modeFlat:
			return st.AllowFlat
		case modePercent:
			return st.AllowPercent
		default:
			return false
		}
	default:
		return false
	}
}

// stunned 表示身上还有未到期的禁手。now 由调用方在持锁时取。
func stunned(u *unit, now int64) bool {
	if u == nil {
		return false
	}
	for _, b := range u.buffs {
		if b != nil && b.effect == effectStun && now < b.expireAt {
			return true
		}
	}
	return false
}

func resolveIntent(it intent, now int64) []Hit {
	u := units[it.uid]
	if u == nil || u.dead || stunned(u, now) || !sceneAllowsCombat(it.uid) {
		return nil
	}
	switch it.skill.target {
	case "single":
		return hitOne(it.uid, it.target, it.skill, now)
	case "aoe_self":
		return hitAOE(it.uid, it.skill, now)
	default:
		return nil
	}
}

func hitOne(src, dst int64, sk skillSnap, now int64) []Hit {
	tgt := units[dst]
	if tgt == nil || tgt.dead {
		return nil
	}
	if !inRange(src, dst, sk.castRange) {
		return nil
	}
	return applyHit(src, dst, tgt, sk, now)
}

func hitAOE(src int64, sk skillSnap, now int64) []Hit {
	sp, ok := world.PoseOf(src)
	if !ok {
		return nil
	}
	ids := make([]int64, 0, len(units))
	for uid := range units {
		ids = append(ids, uid)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	var hits []Hit
	for _, uid := range ids {
		if uid == src {
			continue
		}
		tgt := units[uid]
		if tgt == nil || tgt.dead {
			continue
		}
		tp, ok := world.PoseOf(uid)
		if !ok || tp.SceneID != sp.SceneID || tp.Line != sp.Line {
			continue
		}
		if distance(sp.X, sp.Z, tp.X, tp.Z) > float32(sk.radius) {
			continue
		}
		hits = append(hits, applyHit(src, uid, tgt, sk, now)...)
	}
	return hits
}

func applyHit(src, dst int64, tgt *unit, sk skillSnap, now int64) []Hit {
	dmg, crit, dodged := resolveStrike(units[src], tgt, sk.damage, sk.factor, now)
	if !dodged {
		applyDamage(tgt, dst, src, dmg, now)
	}
	hits := []Hit{{
		SourceUID: src, TargetUID: dst, SkillID: sk.id, Amount: dmg,
		TargetHP: tgt.hp, Dead: tgt.dead, Crit: crit, Dodge: dodged,
	}}
	if !dodged {
		if amount, hp, ok := leech(units[src], dmg); ok {
			hits = append(hits, Hit{
				SourceUID: src, TargetUID: src, SkillID: sk.id,
				Amount: amount, Heal: true, TargetHP: hp,
			})
		}
	}
	if !tgt.dead && sk.buffID > 0 {
		if def, ok := gcruntime.Buff(sk.buffID); ok && validBuff(def) {
			applyBuff(tgt, src, def, now)
		}
	}
	return hits
}

// leech 按最终伤害回复攻击方。回复为 0 或攻击方已死亡时不产生治疗。
func leech(attacker *unit, damage int32) (int32, int32, bool) {
	if attacker == nil || attacker.dead || attacker.lifesteal < 1 || damage < 1 {
		return 0, 0, false
	}
	n := int32(int64(damage) * int64(attacker.lifesteal) / 100)
	missing := attacker.maxHP - attacker.hp
	if n > missing {
		n = missing
	}
	if n < 1 {
		return 0, attacker.hp, false
	}
	applyHeal(attacker, n)
	return n, attacker.hp, true
}

func applyBuff(u *unit, source int64, def gcruntime.BuffDef, now int64) {
	maxStack := def.MaxStack
	if maxStack < 1 {
		maxStack = 1
	}
	interval := int64(def.IntervalMs)
	if interval < 1 {
		interval = int64(def.DurationMs)
	}
	for _, b := range u.buffs {
		if b.id != def.ID {
			continue
		}
		if b.stacks < maxStack {
			b.stacks++
		}
		b.source = source
		b.effect = buffEffect(def.Effect)
		b.value = def.Value
		b.intervalMs = interval
		b.maxStack = maxStack
		b.expireAt = now + int64(def.DurationMs)
		b.stat = statKind(def.Stat)
		b.mode = attrMode(def.Mode)
		refreshAttrs(u, now)
		return
	}
	u.buffs = append(u.buffs, &buffInst{
		id: def.ID, source: source, effect: buffEffect(def.Effect), value: def.Value,
		intervalMs: interval, expireAt: now + int64(def.DurationMs),
		nextTick: now + interval, stacks: 1, maxStack: maxStack,
		stat: statKind(def.Stat), mode: attrMode(def.Mode),
	})
	refreshAttrs(u, now)
}

// applyDamage 扣血。实际扣掉的数量不超过剩余生命。怪物被玩家打到 0 时记下伤害榜。
func applyDamage(u *unit, uid, source int64, amount int32, now int64) {
	if u == nil || u.dead || amount < 1 {
		return
	}
	dealt := amount
	if dealt > u.hp {
		dealt = u.hp
	}
	u.hp -= dealt
	killed := false
	if u.hp <= 0 {
		u.hp = 0
		u.dead = true
		u.deadAt = now
		u.buffs = nil
		u.target = 0
		killed = true
		u.lastHit = source
		resetBaseStats(u)
	}
	if u.monster && dealt > 0 && playerSource(source) {
		addHurt(u, source, dealt, now)
	}
	if killed && u.monster {
		pendingKills = append(pendingKills, snapKill(uid, u))
		u.damage = nil
		u.lastHit = 0
	}
}

// playerSource 判断这次伤害算不算玩家。怪物打人、怪打怪不进击杀榜。
// 来源单位已经离场时仍算玩家，持续伤害记在施加 Buff 的人身上。
func playerSource(source int64) bool {
	if source < 1 {
		return false
	}
	src := units[source]
	return src == nil || !src.monster
}

// addHurt 累加这名玩家对这只怪这一条命的实际扣血。at 是达到当前伤害合计的时间。
func addHurt(u *unit, source int64, dealt int32, now int64) {
	if u.damage == nil {
		u.damage = map[int64]*hurtRec{}
	}
	rec := u.damage[source]
	if rec == nil {
		rec = &hurtRec{}
		u.damage[source] = rec
	}
	rec.total += dealt
	rec.at = now
	if src := units[source]; src != nil {
		rec.playerID = src.playerID
	}
}

// snapKill 抄下死亡瞬间的伤害榜。调用方随后清空单位上的记账，复活从零开始。
func snapKill(uid int64, u *unit) KillSnap {
	hits := make([]Hurt, 0, len(u.damage))
	for id, rec := range u.damage {
		if rec == nil || rec.total < 1 {
			continue
		}
		hits = append(hits, Hurt{UID: id, PlayerID: rec.playerID, Damage: rec.total, At: rec.at})
	}
	sort.Slice(hits, func(i, j int) bool { return hits[i].UID < hits[j].UID })
	return KillSnap{
		EventID:    rand.Text(),
		MonsterUID: uid, TemplateID: u.templateID, SceneID: u.sceneID, Line: u.line,
		LastHit: u.lastHit, Hits: hits,
	}
}

func applyHeal(u *unit, amount int32) {
	if u == nil || u.dead || amount < 1 {
		return
	}
	u.hp += amount
	if u.hp > u.maxHP {
		u.hp = u.maxHP
	}
}

func tickBuffs(now int64) []Hit {
	ids := make([]int64, 0, len(units))
	for uid := range units {
		ids = append(ids, uid)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	var hits []Hit
	for _, uid := range ids {
		u := units[uid]
		if u == nil || u.dead {
			continue
		}
		kept := make([]*buffInst, 0, len(u.buffs))
		for _, b := range u.buffs {
			if u.dead || now >= b.expireAt {
				continue
			}
			if now >= b.nextTick && b.effect != effectStun {
				amt := b.value * b.stacks
				if amt < 1 {
					amt = b.value
				}
				src := units[b.source]
				refreshAttrs(src, now)
				refreshAttrs(u, now)
				switch b.effect {
				case effectHot:
					// 治疗只被来源的暴击和伤害加成放大。穿透、减免和吸血不改这个数字。
					healed, crit := amplifyHeal(src, amt)
					before := u.hp
					applyHeal(u, healed)
					got := u.hp - before
					hits = append(hits, Hit{
						SourceUID: b.source, TargetUID: uid, BuffID: b.id,
						Amount: got, Heal: true, Crit: crit, TargetHP: u.hp,
					})
				case effectDot:
					// 跳伤基数是配表数值乘层数，之后与普攻同一套暴击、穿透、加减伤。
					dmg, crit := finishOutgoing(src, u, int64(amt))
					applyDamage(u, uid, b.source, dmg, now)
					hits = append(hits, Hit{
						SourceUID: b.source, TargetUID: uid, BuffID: b.id,
						Amount: dmg, Crit: crit, TargetHP: u.hp, Dead: u.dead,
					})
					if amount, hp, ok := leech(src, dmg); ok {
						hits = append(hits, Hit{
							SourceUID: b.source, TargetUID: b.source, BuffID: b.id,
							Amount: amount, Heal: true, TargetHP: hp,
						})
					}
				default:
					applyDamage(u, uid, b.source, amt, now)
					hits = append(hits, Hit{SourceUID: b.source, TargetUID: uid, BuffID: b.id, Amount: amt, TargetHP: u.hp, Dead: u.dead})
				}
				b.nextTick += b.intervalMs
			}
			if !u.dead {
				kept = append(kept, b)
			}
		}
		if u.dead {
			u.buffs = nil
			resetBaseStats(u)
		} else {
			u.buffs = kept
			refreshAttrs(u, now)
		}
	}
	return hits
}

func tickRespawn(now int64) []Hit {
	c, ok := gcruntime.CombatConstRow()
	if !ok || c.RespawnMs < 1 {
		return nil
	}
	ids := make([]int64, 0, len(units))
	for uid := range units {
		ids = append(ids, uid)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	var hits []Hit
	for _, uid := range ids {
		u := units[uid]
		if u == nil || !u.dead || u.monster {
			continue
		}
		if now-u.deadAt < int64(c.RespawnMs) {
			continue
		}
		u.dead = false
		u.buffs = nil
		resetBaseStats(u)
		refreshAttrs(u, now)
		u.hp = u.maxHP
		hits = append(hits, Hit{SourceUID: uid, TargetUID: uid, Amount: u.maxHP, Heal: true, TargetHP: u.hp})
	}
	return hits
}

func inRange(a, b int64, dist int32) bool {
	pa, oka := world.PoseOf(a)
	pb, okb := world.PoseOf(b)
	if !oka || !okb || pa.SceneID != pb.SceneID || pa.Line != pb.Line {
		return false
	}
	return distance(pa.X, pa.Z, pb.X, pb.Z) <= float32(dist)
}

func distance(x1, z1, x2, z2 float32) float32 {
	return float32(math.Hypot(float64(x1-x2), float64(z1-z2)))
}

// buildFrames 按观众合成这一拍的战斗帧。看不见的变化不放进去，三项都空则不发。
func buildFrames(hits []Hit, buffs []BuffChange, stats []StatChange, capN int, tick int64) []Frame {
	if capN < 1 {
		capN = 64
	}
	ids := make([]int64, 0, len(units))
	for uid := range units {
		ids = append(ids, uid)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	var frames []Frame
	for _, uid := range ids {
		if u := units[uid]; u == nil || u.monster {
			continue
		}
		viewer, ok := world.PoseOf(uid)
		if !ok {
			continue
		}
		mine := make([]Hit, 0)
		for _, h := range hits {
			if seeHit(viewer, h) {
				mine = append(mine, h)
			}
		}
		mineBuffs := make([]BuffChange, 0)
		for _, b := range buffs {
			if visible(viewer, b.UID) {
				mineBuffs = append(mineBuffs, b)
			}
		}
		mineStats := make([]StatChange, 0)
		for _, s := range stats {
			if visible(viewer, s.UID) {
				mineStats = append(mineStats, s)
			}
		}
		if len(mine) == 0 && len(mineBuffs) == 0 && len(mineStats) == 0 {
			continue
		}
		sort.SliceStable(mine, func(i, j int) bool {
			return hitRank(uid, mine[i]) < hitRank(uid, mine[j])
		})
		sort.SliceStable(mineBuffs, func(i, j int) bool {
			return changeRank(uid, mineBuffs[i].UID, mineBuffs[i].ID) < changeRank(uid, mineBuffs[j].UID, mineBuffs[j].ID)
		})
		sort.SliceStable(mineStats, func(i, j int) bool {
			if mineStats[i].UID == uid && mineStats[j].UID != uid {
				return true
			}
			return mineStats[i].UID < mineStats[j].UID
		})
		truncated := len(mine)+len(mineBuffs)+len(mineStats) > capN
		if truncated {
			mine, mineBuffs, mineStats = trimFrame(mine, mineBuffs, mineStats, capN)
		}
		frame := Frame{
			ViewerUID: uid, AgentPath: viewer.AgentPath, Tick: tick,
			Hits: mine, Buffs: mineBuffs, Stats: mineStats, Truncated: truncated,
		}
		if truncated {
			frame.Self = selfOf(units[uid])
		}
		frames = append(frames, frame)
	}
	return frames
}

// seeHit 判断观众能否看见这一下。同图同线，且能看见出手者或受击者。
func seeHit(viewer world.Pose, h Hit) bool {
	target, okT := world.PoseOf(h.TargetUID)
	if !okT || target.SceneID != viewer.SceneID || target.Line != viewer.Line {
		return false
	}
	if h.TargetUID == viewer.UID || h.SourceUID == viewer.UID {
		return true
	}
	see := world.InAOI(viewer.X, viewer.Z, target.X, target.Z)
	if source, okS := world.PoseOf(h.SourceUID); okS && source.SceneID == viewer.SceneID && source.Line == viewer.Line && world.InAOI(viewer.X, viewer.Z, source.X, source.Z) {
		see = true
	}
	return see
}

// visible 判断观众能否看见这个单位。自己始终可见，其余要在 15 格内。
func visible(viewer world.Pose, uid int64) bool {
	if uid == viewer.UID {
		return true
	}
	p, ok := world.PoseOf(uid)
	if !ok || p.SceneID != viewer.SceneID || p.Line != viewer.Line {
		return false
	}
	return world.InAOI(viewer.X, viewer.Z, p.X, p.Z)
}

// changeRank 截断时优先留下观众自己的变化，其余按 uid 和 Buff id 排序。
func changeRank(viewer, uid int64, id int32) int64 {
	rank := int64(1)
	if uid == viewer {
		rank = 0
	}
	return rank<<48 | uid<<16 | int64(id)
}

// trimFrame 按单包上限截断。先留命中，再留 Buff 变化，最后留属性变化。
func trimFrame(hits []Hit, buffs []BuffChange, stats []StatChange, capN int) ([]Hit, []BuffChange, []StatChange) {
	if len(hits) > capN {
		hits = hits[:capN]
	}
	remain := capN - len(hits)
	if len(buffs) > remain {
		buffs = buffs[:remain]
	}
	remain -= len(buffs)
	if len(stats) > remain {
		stats = stats[:remain]
	}
	return hits, buffs, stats
}

// selfOf 抄下截断时要单独保留的自己的生命、属性和全部 Buff。
func selfOf(u *unit) *SelfView {
	if u == nil {
		return &SelfView{}
	}
	return &SelfView{
		HP: u.hp, MaxHP: u.maxHP, Attack: u.attack, Defense: u.defense,
		CritRate: u.critRate, CritDamage: u.critDamage, Penetrate: u.penetrate,
		DamageBonus: u.damageBonus, DamageReduction: u.damageReduction, Lifesteal: u.lifesteal,
		DodgeRate: u.dodge, HitRate: u.hit,
		Buffs: buffViews(u),
	}
}

// buffViews 抄下单位身上还没卸下的 Buff，按 id 排序。
func buffViews(u *unit) []BuffView {
	if u == nil || len(u.buffs) == 0 {
		return nil
	}
	out := make([]BuffView, 0, len(u.buffs))
	for _, b := range u.buffs {
		if b == nil {
			continue
		}
		out = append(out, BuffView{ID: b.id, Stacks: b.stacks, ExpireAt: b.expireAt})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// collectDiffs 对比上一拍记下的外观。Buff 挂上、叠层、刷新或卸下各一条。
// 三项属性或六项百分比变了才记一条属性变化。
func collectDiffs() (buffs []BuffChange, stats []StatChange) {
	ids := make([]int64, 0, len(units))
	for uid := range units {
		ids = append(ids, uid)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	for _, uid := range ids {
		u := units[uid]
		prev, ok := published[uid]
		if u == nil || !ok {
			continue
		}
		nowBuffs := buffViews(u)
		have := map[int32]BuffView{}
		for _, b := range nowBuffs {
			have[b.ID] = b
			old, existed := prev.buffs[b.ID]
			if !existed || old.Stacks != b.Stacks || old.ExpireAt != b.ExpireAt {
				buffs = append(buffs, BuffChange{UID: uid, ID: b.ID, Stacks: b.Stacks, ExpireAt: b.ExpireAt})
			}
		}
		for id := range prev.buffs {
			if _, exists := have[id]; !exists {
				buffs = append(buffs, BuffChange{UID: uid, ID: id, Stacks: 0})
			}
		}
		if prev.maxHP != u.maxHP || prev.attack != u.attack || prev.defense != u.defense ||
			prev.critRate != u.critRate || prev.critDamage != u.critDamage || prev.penetrate != u.penetrate ||
			prev.damageBonus != u.damageBonus || prev.damageReduction != u.damageReduction || prev.lifesteal != u.lifesteal ||
			prev.dodge != u.dodge || prev.hit != u.hit {
			stats = append(stats, statChangeOf(uid, u))
		}
	}
	return buffs, stats
}

// commitAll 把这一拍结算后的外观记成下一拍的比较基准。
func commitAll() {
	for uid := range units {
		commitAppearance(uid)
	}
}

// commitAppearance 记下这个单位当前的属性和 Buff。调用方须已持有战斗锁。
func commitAppearance(uid int64) {
	u := units[uid]
	if u == nil {
		delete(published, uid)
		return
	}
	views := buffViews(u)
	buffs := make(map[int32]BuffView, len(views))
	for _, b := range views {
		buffs[b.ID] = b
	}
	published[uid] = appearance{
		maxHP: u.maxHP, attack: u.attack, defense: u.defense,
		critRate: u.critRate, critDamage: u.critDamage, penetrate: u.penetrate,
		damageBonus: u.damageBonus, damageReduction: u.damageReduction, lifesteal: u.lifesteal,
		dodge: u.dodge, hit: u.hit,
		buffs: buffs,
	}
}

func statChangeOf(uid int64, u *unit) StatChange {
	return StatChange{
		UID: uid, HP: u.hp, MaxHP: u.maxHP, Attack: u.attack, Defense: u.defense,
		CritRate: u.critRate, CritDamage: u.critDamage, Penetrate: u.penetrate,
		DamageBonus: u.damageBonus, DamageReduction: u.damageReduction, Lifesteal: u.lifesteal,
		DodgeRate: u.dodge, HitRate: u.hit,
	}
}

func sceneAllowsCombat(uid int64) bool {
	pose, ok := world.PoseOf(uid)
	if !ok {
		return false
	}
	return gcruntime.SceneAllowsCombat(pose.SceneID)
}

func hitRank(viewer int64, h Hit) int {
	if h.SourceUID == viewer || h.TargetUID == viewer {
		return 0
	}
	return 1
}
