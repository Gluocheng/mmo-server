package schema

import "time"

// CfgVersion 全局配置版本元数据；固定 id=1。
type CfgVersion struct {
	ID        uint      `gorm:"primaryKey;comment:固定记录编号（1）"`
	Version   int64     `gorm:"not null;comment:当前配置版本号"`
	UpdatedAt time.Time `gorm:"autoUpdateTime;comment:版本更新时间"`
}

// TableComment 返回全局配置版本表的中文说明。
func (CfgVersion) TableComment() string { return "全局配置版本" }

// TableName 表名 cfg_version。
func (CfgVersion) TableName() string { return "cfg_version" }

// CfgItem 道具静态配置行（与 Luban Item / gen/cfg.Item 同构）。UseBuffID 为 0 表示不能使用。
type CfgItem struct {
	ID          int32  `gorm:"primaryKey;comment:道具编号"`
	Name        string `gorm:"size:64;not null;comment:道具名称"`
	Type        string `gorm:"size:32;not null;comment:道具类型"`
	MaxStack    int32  `gorm:"not null;comment:单格最大堆叠数量"`
	Stackable   bool   `gorm:"not null;comment:是否可堆叠"`
	Discardable bool   `gorm:"not null;default:true;comment:是否允许丢弃"`
	BindType    string `gorm:"size:16;not null;default:none;comment:绑定方式"`
	BagType     int32  `gorm:"not null;default:1;comment:所属背包类型编号"`
	UseBuffID   int32  `gorm:"column:use_buff_id;not null;default:0;comment:使用时触发的效果编号（0表示不可使用）"`
	EquipSlot   int32  `gorm:"column:equip_slot;not null;default:0;comment:装备部位编号（0表示非装备）"`
}

// TableComment 返回道具基础配置表的中文说明。
func (CfgItem) TableComment() string { return "道具基础配置" }

// CfgEquipSlot 装备部位。group_id 相同的部位可以穿同一组装备。
type CfgEquipSlot struct {
	ID      int32  `gorm:"primaryKey;comment:部位编号"`
	Name    string `gorm:"size:32;not null;comment:部位名称"`
	GroupID int32  `gorm:"column:group_id;not null;comment:兼容部位分组编号"`
}

// TableComment 返回装备部位配置表的中文说明。
func (CfgEquipSlot) TableComment() string { return "装备部位配置" }

// TableName 表名 cfg_equip_slot。
func (CfgEquipSlot) TableName() string { return "cfg_equip_slot" }

// CfgEquipAttr 一件装备提供的一条属性。
type CfgEquipAttr struct {
	ID     int32  `gorm:"primaryKey;comment:属性配置编号"`
	ItemID int32  `gorm:"column:item_id;not null;index;comment:装备道具编号"`
	Stat   string `gorm:"size:32;not null;comment:属性标识"`
	Mode   string `gorm:"size:16;not null;comment:加成计算方式"`
	Value  int32  `gorm:"not null;comment:属性加成值"`
}

// TableComment 返回装备属性加成配置表的中文说明。
func (CfgEquipAttr) TableComment() string { return "装备属性加成配置" }

// TableName 表名 cfg_equip_attr。
func (CfgEquipAttr) TableName() string { return "cfg_equip_attr" }

// CfgEnhance 强化到某一级的消耗和概率。level 是要升到的等级。
type CfgEnhance struct {
	Level          int32 `gorm:"primaryKey;comment:目标强化等级"`
	StoneCount     int32 `gorm:"column:stone_count;not null;comment:消耗的强化石数量"`
	SuccessPercent int32 `gorm:"column:success_percent;not null;comment:强化成功概率（百分比）"`
	DropPercent    int32 `gorm:"column:drop_percent;not null;comment:失败后降级概率（百分比）"`
}

// TableComment 返回装备强化规则表的中文说明。
func (CfgEnhance) TableComment() string { return "装备强化规则" }

// TableName 表名 cfg_enhance。
func (CfgEnhance) TableName() string { return "cfg_enhance" }

// TableName 表名 cfg_item。
func (CfgItem) TableName() string { return "cfg_item" }

// CfgBagType 背包类型静态配置行（与 Luban BagType / gen/cfg.BagType 同构）。
type CfgBagType struct {
	ID        int32  `gorm:"primaryKey;comment:背包类型编号"`
	Name      string `gorm:"size:64;not null;comment:背包名称"`
	SlotCount int32  `gorm:"not null;comment:格子数量"`
}

// TableComment 返回背包类型配置表的中文说明。
func (CfgBagType) TableComment() string { return "背包类型配置" }

// TableName 表名 cfg_bag_type。
func (CfgBagType) TableName() string { return "cfg_bag_type" }

// CfgSkill 技能静态配置。target 为 single（点名）或 aoe_self（自身圆心）。
type CfgSkill struct {
	ID         int32  `gorm:"primaryKey;comment:技能编号"`
	Name       string `gorm:"size:64;not null;comment:技能名称"`
	Target     string `gorm:"size:16;not null;comment:目标类型（single单体，aoe_self自身范围）"`
	CastRange  int32  `gorm:"column:cast_range;not null;comment:施放距离"`
	Radius     int32  `gorm:"not null;comment:作用半径"`
	CooldownMs int32  `gorm:"not null;comment:冷却时间（毫秒）"`
	Damage     int32  `gorm:"not null;comment:基础伤害"`
	Factor     int32  `gorm:"not null;default:0;comment:攻击力系数（百分比）"`
	BuffID     int32  `gorm:"not null;comment:附加效果编号"`
}

// TableComment 返回技能配置表的中文说明。
func (CfgSkill) TableComment() string { return "技能配置" }

// TableName 表名 cfg_skill。
func (CfgSkill) TableName() string { return "cfg_skill" }

// CfgBuff 持续效果。effect 为 dot（伤害）或 hot（治疗）。
type CfgBuff struct {
	ID         int32  `gorm:"primaryKey;comment:效果编号"`
	Name       string `gorm:"size:64;not null;comment:效果名称"`
	DurationMs int32  `gorm:"not null;comment:持续时间（毫秒）"`
	IntervalMs int32  `gorm:"not null;comment:生效间隔（毫秒）"`
	Effect     string `gorm:"size:16;not null;comment:效果类型（dot持续伤害，hot持续治疗等）"`
	Value      int32  `gorm:"not null;comment:效果数值"`
	MaxStack   int32  `gorm:"not null;comment:最大叠加层数"`
	Stat       string `gorm:"size:32;not null;default:'';comment:作用属性标识"`
	Mode       string `gorm:"size:16;not null;default:'';comment:属性计算方式"`
}

// TableComment 返回持续效果配置表的中文说明。
func (CfgBuff) TableComment() string { return "持续效果配置" }

// TableName 表名 cfg_buff。
func (CfgBuff) TableName() string { return "cfg_buff" }

// CfgCombatConst 战斗常量，固定 id=1。
type CfgCombatConst struct {
	ID            int32 `gorm:"primaryKey;comment:固定配置编号（1）"`
	MaxHP         int32 `gorm:"column:max_hp;not null;comment:角色生命值上限"`
	TickMs        int32 `gorm:"not null;comment:战斗更新间隔（毫秒）"`
	RespawnMs     int32 `gorm:"not null;comment:角色复活等待时间（毫秒）"`
	FrameEventCap int32 `gorm:"not null;comment:每帧事件数量上限"`
	Attack        int32 `gorm:"not null;default:0;comment:基础攻击力"`
	Defense       int32 `gorm:"not null;default:0;comment:基础防御力"`
}

// TableComment 返回战斗全局参数表的中文说明。
func (CfgCombatConst) TableComment() string { return "战斗全局参数" }

// TableName 表名 cfg_combat_const。
func (CfgCombatConst) TableName() string { return "cfg_combat_const" }

// CfgScene 地图静态配置。main 全表只能有一行 true。max_lines 小于 2 表示不能分线。
type CfgScene struct {
	ID          int32   `gorm:"primaryKey;comment:地图编号"`
	Name        string  `gorm:"size:64;not null;comment:地图名称"`
	Main        bool    `gorm:"not null;comment:是否为主地图"`
	AllowCombat bool    `gorm:"not null;comment:是否允许战斗"`
	MaxOnline   int32   `gorm:"not null;comment:在线人数上限"`
	MaxLines    int32   `gorm:"not null;comment:最大分线数（小于2表示不分线）"`
	SpawnX      float32 `gorm:"not null;comment:出生点X坐标"`
	SpawnY      float32 `gorm:"not null;comment:出生点Y坐标"`
	SpawnZ      float32 `gorm:"not null;comment:出生点Z坐标"`
	SwitchCdMs  int32   `gorm:"not null;comment:切换冷却时间（毫秒）"`
}

// TableComment 返回地图与分线配置表的中文说明。
func (CfgScene) TableComment() string { return "地图与分线配置" }

// TableName 表名 cfg_scene。
func (CfgScene) TableName() string { return "cfg_scene" }

// CfgMonster 怪物模板。生成实例时拷贝这些数值。
type CfgMonster struct {
	ID               int32   `gorm:"primaryKey;comment:怪物模板编号"`
	Name             string  `gorm:"size:64;not null;comment:怪物名称"`
	HP               int32   `gorm:"column:hp;not null;comment:生命值"`
	Attack           int32   `gorm:"not null;comment:攻击力"`
	Defense          int32   `gorm:"not null;comment:防御力"`
	MoveSpeed        float32 `gorm:"column:move_speed;not null;comment:移动速度"`
	AttackRange      float32 `gorm:"column:attack_range;not null;comment:攻击距离"`
	AttackIntervalMs int32   `gorm:"column:attack_interval_ms;not null;comment:攻击间隔（毫秒）"`
	AggroRange       float32 `gorm:"column:aggro_range;not null;comment:仇恨感知范围"`
	LeashRange       float32 `gorm:"column:leash_range;not null;comment:脱离追击范围"`
	Kind             string  `gorm:"size:16;not null;default:'';comment:怪物类别"`
}

// TableComment 返回怪物模板配置表的中文说明。
func (CfgMonster) TableComment() string { return "怪物模板配置" }

// TableName 表名 cfg_monster。
func (CfgMonster) TableName() string { return "cfg_monster" }

// CfgSpawn 刷怪点。一条点按数量生成多只，每只有自己的出生点。
type CfgSpawn struct {
	ID        int32   `gorm:"primaryKey;comment:刷新点编号"`
	Feature   string  `gorm:"size:32;not null;comment:功能标识"`
	SceneID   int32   `gorm:"column:scene_id;not null;comment:所属地图编号"`
	Line      int32   `gorm:"not null;comment:分线编号"`
	MonsterID int32   `gorm:"column:monster_id;not null;comment:怪物模板编号"`
	X         float32 `gorm:"not null;comment:刷新点X坐标"`
	Y         float32 `gorm:"not null;comment:刷新点Y坐标"`
	Z         float32 `gorm:"not null;comment:刷新点Z坐标"`
	Count     int32   `gorm:"not null;comment:刷新数量"`
	RespawnMs int32   `gorm:"column:respawn_ms;not null;comment:重生间隔（毫秒）"`
}

// TableComment 返回怪物刷新点配置表的中文说明。
func (CfgSpawn) TableComment() string { return "怪物刷新点配置" }

// TableName 表名 cfg_spawn。
func (CfgSpawn) TableName() string { return "cfg_spawn" }

// CfgKillReward 击杀奖励。monster_id + kind 唯一。kind 为 solo、party、rank1、rank2、rank3、last。
type CfgKillReward struct {
	ID        int32  `gorm:"primaryKey;comment:奖励配置编号"`
	MonsterID int32  `gorm:"column:monster_id;not null;uniqueIndex:uk_kill_reward;comment:怪物模板编号"`
	Kind      string `gorm:"size:16;not null;uniqueIndex:uk_kill_reward;comment:奖励类别（个人、队伍、排名或最后一击）"`
	ItemID    int32  `gorm:"column:item_id;not null;comment:奖励道具编号"`
	Count     int32  `gorm:"not null;comment:奖励数量"`
}

// TableComment 返回怪物击杀奖励配置表的中文说明。
func (CfgKillReward) TableComment() string { return "怪物击杀奖励配置" }

// TableName 表名 cfg_kill_reward。
func (CfgKillReward) TableName() string { return "cfg_kill_reward" }

// CfgStat 属性名单。settle 为 false 的行只登记，挂到 Buff 上时无效。
type CfgStat struct {
	ID           int32  `gorm:"primaryKey;comment:属性编号"`
	Name         string `gorm:"size:32;not null;uniqueIndex;comment:属性标识"`
	Desc         string `gorm:"size:64;not null;default:'';comment:属性说明"`
	AllowFlat    bool   `gorm:"not null;comment:是否允许固定值加成"`
	AllowPercent bool   `gorm:"not null;comment:是否允许百分比加成"`
	Settle       bool   `gorm:"not null;comment:是否参与战斗结算"`
}

// TableComment 返回战斗属性定义表的中文说明。
func (CfgStat) TableComment() string { return "战斗属性定义" }

// TableName 表名 cfg_stat。
func (CfgStat) TableName() string { return "cfg_stat" }

// Models 参与 AutoMigrate 的配置表模型列表。
func Models() []any {
	return []any{&CfgVersion{}, &CfgItem{}, &CfgBagType{}, &CfgSkill{}, &CfgBuff{}, &CfgCombatConst{}, &CfgScene{}, &CfgMonster{}, &CfgSpawn{}, &CfgKillReward{}, &CfgStat{}, &CfgEquipSlot{}, &CfgEquipAttr{}, &CfgEnhance{}}
}
