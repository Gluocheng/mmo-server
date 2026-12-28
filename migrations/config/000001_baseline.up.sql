CREATE TABLE `cfg_bag_type` (
  `id` int NOT NULL AUTO_INCREMENT COMMENT '背包类型编号',
  `name` varchar(64) NOT NULL COMMENT '背包名称',
  `slot_count` int NOT NULL COMMENT '格子数量',
  PRIMARY KEY (`id`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci COMMENT='背包类型配置';

CREATE TABLE `cfg_buff` (
  `id` int NOT NULL AUTO_INCREMENT COMMENT '效果编号',
  `name` varchar(64) NOT NULL COMMENT '效果名称',
  `duration_ms` int NOT NULL COMMENT '持续时间（毫秒）',
  `interval_ms` int NOT NULL COMMENT '生效间隔（毫秒）',
  `effect` varchar(16) NOT NULL COMMENT '效果类型（dot持续伤害，hot持续治疗等）',
  `value` int NOT NULL COMMENT '效果数值',
  `max_stack` int NOT NULL COMMENT '最大叠加层数',
  `stat` varchar(32) NOT NULL DEFAULT '' COMMENT '作用属性标识',
  `mode` varchar(16) NOT NULL DEFAULT '' COMMENT '属性计算方式',
  PRIMARY KEY (`id`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci COMMENT='持续效果配置';

CREATE TABLE `cfg_combat_const` (
  `id` int NOT NULL AUTO_INCREMENT COMMENT '固定配置编号（1）',
  `max_hp` int NOT NULL COMMENT '角色生命值上限',
  `tick_ms` int NOT NULL COMMENT '战斗更新间隔（毫秒）',
  `respawn_ms` int NOT NULL COMMENT '角色复活等待时间（毫秒）',
  `frame_event_cap` int NOT NULL COMMENT '每帧事件数量上限',
  `attack` int NOT NULL DEFAULT '0' COMMENT '基础攻击力',
  `defense` int NOT NULL DEFAULT '0' COMMENT '基础防御力',
  PRIMARY KEY (`id`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci COMMENT='战斗全局参数';

CREATE TABLE `cfg_enhance` (
  `level` int NOT NULL AUTO_INCREMENT COMMENT '目标强化等级',
  `stone_count` int NOT NULL COMMENT '消耗的强化石数量',
  `success_percent` int NOT NULL COMMENT '强化成功概率（百分比）',
  `drop_percent` int NOT NULL COMMENT '失败后降级概率（百分比）',
  PRIMARY KEY (`level`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci COMMENT='装备强化规则';

CREATE TABLE `cfg_equip_attr` (
  `id` int NOT NULL AUTO_INCREMENT COMMENT '属性配置编号',
  `item_id` int NOT NULL COMMENT '装备道具编号',
  `stat` varchar(32) NOT NULL COMMENT '属性标识',
  `mode` varchar(16) NOT NULL COMMENT '加成计算方式',
  `value` int NOT NULL COMMENT '属性加成值',
  KEY `idx_cfg_equip_attr_item_id` (`item_id`),
  PRIMARY KEY (`id`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci COMMENT='装备属性加成配置';

CREATE TABLE `cfg_equip_slot` (
  `id` int NOT NULL AUTO_INCREMENT COMMENT '部位编号',
  `name` varchar(32) NOT NULL COMMENT '部位名称',
  `group_id` int NOT NULL COMMENT '兼容部位分组编号',
  PRIMARY KEY (`id`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci COMMENT='装备部位配置';

CREATE TABLE `cfg_item` (
  `id` int NOT NULL AUTO_INCREMENT COMMENT '道具编号',
  `name` varchar(64) NOT NULL COMMENT '道具名称',
  `type` varchar(32) NOT NULL COMMENT '道具类型',
  `max_stack` int NOT NULL COMMENT '单格最大堆叠数量',
  `stackable` tinyint(1) NOT NULL COMMENT '是否可堆叠',
  `discardable` tinyint(1) NOT NULL DEFAULT '1' COMMENT '是否允许丢弃',
  `bind_type` varchar(16) NOT NULL DEFAULT 'none' COMMENT '绑定方式',
  `bag_type` int NOT NULL DEFAULT '1' COMMENT '所属背包类型编号',
  `use_buff_id` int NOT NULL DEFAULT '0' COMMENT '使用时触发的效果编号（0表示不可使用）',
  `equip_slot` int NOT NULL DEFAULT '0' COMMENT '装备部位编号（0表示非装备）',
  PRIMARY KEY (`id`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci COMMENT='道具基础配置';

CREATE TABLE `cfg_kill_reward` (
  `id` int NOT NULL AUTO_INCREMENT COMMENT '奖励配置编号',
  `monster_id` int NOT NULL COMMENT '怪物模板编号',
  `kind` varchar(16) NOT NULL COMMENT '奖励类别（个人、队伍、排名或最后一击）',
  `item_id` int NOT NULL COMMENT '奖励道具编号',
  `count` int NOT NULL COMMENT '奖励数量',
  PRIMARY KEY (`id`),
  UNIQUE KEY `uk_kill_reward` (`monster_id`,`kind`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci COMMENT='怪物击杀奖励配置';

CREATE TABLE `cfg_monster` (
  `id` int NOT NULL AUTO_INCREMENT COMMENT '怪物模板编号',
  `name` varchar(64) NOT NULL COMMENT '怪物名称',
  `hp` int NOT NULL COMMENT '生命值',
  `attack` int NOT NULL COMMENT '攻击力',
  `defense` int NOT NULL COMMENT '防御力',
  `move_speed` float NOT NULL COMMENT '移动速度',
  `attack_range` float NOT NULL COMMENT '攻击距离',
  `attack_interval_ms` int NOT NULL COMMENT '攻击间隔（毫秒）',
  `aggro_range` float NOT NULL COMMENT '仇恨感知范围',
  `leash_range` float NOT NULL COMMENT '脱离追击范围',
  `kind` varchar(16) NOT NULL DEFAULT '' COMMENT '怪物类别',
  PRIMARY KEY (`id`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci COMMENT='怪物模板配置';

CREATE TABLE `cfg_scene` (
  `id` int NOT NULL AUTO_INCREMENT COMMENT '地图编号',
  `name` varchar(64) NOT NULL COMMENT '地图名称',
  `main` tinyint(1) NOT NULL COMMENT '是否为主地图',
  `allow_combat` tinyint(1) NOT NULL COMMENT '是否允许战斗',
  `max_online` int NOT NULL COMMENT '在线人数上限',
  `max_lines` int NOT NULL COMMENT '最大分线数（小于2表示不分线）',
  `spawn_x` float NOT NULL COMMENT '出生点X坐标',
  `spawn_y` float NOT NULL COMMENT '出生点Y坐标',
  `spawn_z` float NOT NULL COMMENT '出生点Z坐标',
  `switch_cd_ms` int NOT NULL COMMENT '切换冷却时间（毫秒）',
  PRIMARY KEY (`id`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci COMMENT='地图与分线配置';

CREATE TABLE `cfg_skill` (
  `id` int NOT NULL AUTO_INCREMENT COMMENT '技能编号',
  `name` varchar(64) NOT NULL COMMENT '技能名称',
  `target` varchar(16) NOT NULL COMMENT '目标类型（single单体，aoe_self自身范围）',
  `cast_range` int NOT NULL COMMENT '施放距离',
  `radius` int NOT NULL COMMENT '作用半径',
  `cooldown_ms` int NOT NULL COMMENT '冷却时间（毫秒）',
  `damage` int NOT NULL COMMENT '基础伤害',
  `factor` int NOT NULL DEFAULT '0' COMMENT '攻击力系数（百分比）',
  `buff_id` int NOT NULL COMMENT '附加效果编号',
  PRIMARY KEY (`id`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci COMMENT='技能配置';

CREATE TABLE `cfg_spawn` (
  `id` int NOT NULL AUTO_INCREMENT COMMENT '刷新点编号',
  `feature` varchar(32) NOT NULL COMMENT '功能标识',
  `scene_id` int NOT NULL COMMENT '所属地图编号',
  `line` int NOT NULL COMMENT '分线编号',
  `monster_id` int NOT NULL COMMENT '怪物模板编号',
  `x` float NOT NULL COMMENT '刷新点X坐标',
  `y` float NOT NULL COMMENT '刷新点Y坐标',
  `z` float NOT NULL COMMENT '刷新点Z坐标',
  `count` int NOT NULL COMMENT '刷新数量',
  `respawn_ms` int NOT NULL COMMENT '重生间隔（毫秒）',
  PRIMARY KEY (`id`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci COMMENT='怪物刷新点配置';

CREATE TABLE `cfg_stat` (
  `id` int NOT NULL AUTO_INCREMENT COMMENT '属性编号',
  `name` varchar(32) NOT NULL COMMENT '属性标识',
  `desc` varchar(64) NOT NULL DEFAULT '' COMMENT '属性说明',
  `allow_flat` tinyint(1) NOT NULL COMMENT '是否允许固定值加成',
  `allow_percent` tinyint(1) NOT NULL COMMENT '是否允许百分比加成',
  `settle` tinyint(1) NOT NULL COMMENT '是否参与战斗结算',
  PRIMARY KEY (`id`),
  UNIQUE KEY `idx_cfg_stat_name` (`name`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci COMMENT='战斗属性定义';

CREATE TABLE `cfg_version` (
  `id` bigint unsigned NOT NULL AUTO_INCREMENT COMMENT '固定记录编号（1）',
  `version` bigint NOT NULL COMMENT '当前配置版本号',
  `updated_at` datetime(3) DEFAULT NULL COMMENT '版本更新时间',
  PRIMARY KEY (`id`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci COMMENT='全局配置版本';
