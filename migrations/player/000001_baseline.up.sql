CREATE TABLE `accounts` (
  `uid` bigint NOT NULL COMMENT '账号编号',
  `nickname` varchar(64) NOT NULL COMMENT '登录账号名',
  `password` varchar(128) NOT NULL COMMENT '登录密码哈希',
  `banned` tinyint(1) NOT NULL DEFAULT '0' COMMENT '是否封禁',
  `ban_reason` varchar(256) DEFAULT NULL COMMENT '封禁原因',
  `banned_until` bigint NOT NULL DEFAULT '0' COMMENT '封禁截止时间（Unix秒，封禁时0表示永久）',
  `muted` tinyint(1) NOT NULL DEFAULT '0' COMMENT '是否禁言',
  `mute_reason` varchar(256) DEFAULT NULL COMMENT '禁言原因',
  `muted_until` bigint NOT NULL DEFAULT '0' COMMENT '禁言截止时间（Unix秒，禁言时0表示永久）',
  `created_at` datetime(3) DEFAULT NULL COMMENT '账号创建时间',
  PRIMARY KEY (`uid`),
  UNIQUE KEY `idx_accounts_nickname` (`nickname`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci COMMENT='游戏账号与封禁禁言状态';

CREATE TABLE `gm_ops_logs` (
  `id` bigint NOT NULL AUTO_INCREMENT COMMENT '审计记录编号',
  `operator` varchar(64) NOT NULL COMMENT '操作人',
  `action` varchar(32) NOT NULL COMMENT '操作类型',
  `target_uid` bigint DEFAULT NULL COMMENT '目标账号编号',
  `target_player_id` bigint DEFAULT NULL COMMENT '目标角色编号',
  `detail` varchar(1024) DEFAULT NULL COMMENT '操作详情',
  `result_code` int DEFAULT NULL COMMENT '业务结果码（0表示成功）',
  `created_at` datetime(3) DEFAULT NULL COMMENT '操作时间',
  KEY `idx_gm_ops_created_at` (`created_at`),
  KEY `idx_gm_ops_operator` (`operator`),
  KEY `idx_gm_ops_player` (`target_player_id`),
  PRIMARY KEY (`id`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci COMMENT='GM操作审计日志';

CREATE TABLE `gm_users` (
  `id` bigint NOT NULL AUTO_INCREMENT COMMENT '用户编号',
  `username` varchar(64) NOT NULL COMMENT '登录用户名',
  `password_hash` varchar(128) NOT NULL COMMENT '登录密码哈希',
  `display_name` varchar(64) DEFAULT NULL COMMENT '显示名称',
  `role` varchar(16) NOT NULL COMMENT '权限角色（admin管理员，operator运营）',
  `disabled` tinyint(1) NOT NULL DEFAULT '0' COMMENT '是否禁用',
  `created_at` datetime(3) DEFAULT NULL COMMENT '创建时间',
  PRIMARY KEY (`id`),
  UNIQUE KEY `idx_gm_users_username` (`username`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci COMMENT='GM后台用户';

CREATE TABLE `id_sequences` (
  `name` varchar(64) NOT NULL COMMENT '序列名称',
  `next_value` bigint NOT NULL COMMENT '下一个可分配的编号',
  `updated_at` datetime(3) DEFAULT NULL COMMENT '上次更新时间',
  PRIMARY KEY (`name`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci COMMENT='全局编号分配序列';

CREATE TABLE `inventory_items` (
  `id` bigint NOT NULL AUTO_INCREMENT COMMENT '物品记录编号',
  `player_id` bigint NOT NULL COMMENT '角色编号',
  `bag_type` int NOT NULL DEFAULT '1' COMMENT '背包类型编号（1为通用背包）',
  `slot` int NOT NULL COMMENT '格子序号（从0开始）',
  `item_id` int NOT NULL COMMENT '道具配置编号',
  `count` int NOT NULL COMMENT '格内物品数量',
  `enhance_level` int NOT NULL DEFAULT '0' COMMENT '装备强化等级（非装备为0）',
  PRIMARY KEY (`id`),
  UNIQUE KEY `idx_player_bag_slot` (`player_id`,`bag_type`,`slot`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci COMMENT='角色背包格子与物品';

CREATE TABLE `kill_deliveries` (
  `business_id` varchar(128) NOT NULL COMMENT '击杀奖励业务号（用于防止重复发放）',
  `player_id` bigint DEFAULT NULL COMMENT '获奖角色编号',
  `item_id` int DEFAULT NULL COMMENT '道具配置编号',
  `count` int DEFAULT NULL COMMENT '奖励数量',
  `monster_id` int DEFAULT NULL COMMENT '怪物模板编号',
  `placed` tinyint(1) DEFAULT NULL COMMENT '是否已直接放入背包',
  `bag_type` int DEFAULT NULL COMMENT '入包的背包类型编号',
  `player_mail_id` bigint DEFAULT NULL COMMENT '邮件发放时的收件记录编号',
  `created_at` datetime(3) DEFAULT NULL COMMENT '发放时间',
  PRIMARY KEY (`business_id`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci COMMENT='击杀奖励发放去向';

CREATE TABLE `mail_archive_cursors` (
  `id` bigint NOT NULL COMMENT '归档任务编号',
  `last_id` bigint DEFAULT NULL COMMENT '上次扫描到的收件记录编号',
  `upper_id` bigint DEFAULT NULL COMMENT '本轮扫描的收件编号上限',
  `copied` bigint DEFAULT NULL COMMENT '已复制记录数',
  `updated_at` datetime(3) DEFAULT NULL COMMENT '进度更新时间',
  PRIMARY KEY (`id`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci COMMENT='邮件归档扫描进度';

CREATE TABLE `mail_archives` (
  `player_mail_id` bigint NOT NULL COMMENT '原收件记录编号',
  `payload` longtext NOT NULL COMMENT '邮件完整快照',
  `digest` varchar(64) NOT NULL COMMENT '快照校验摘要',
  `created_at` datetime(3) DEFAULT NULL COMMENT '归档时间',
  PRIMARY KEY (`player_mail_id`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci COMMENT='邮件归档副本';

CREATE TABLE `mail_attachments` (
  `id` bigint NOT NULL AUTO_INCREMENT COMMENT '附件编号',
  `mail_id` bigint NOT NULL COMMENT '公共邮件编号',
  `item_id` int DEFAULT NULL COMMENT '道具配置编号',
  `count` int DEFAULT NULL COMMENT '附件道具数量',
  KEY `idx_mail_attachments_mail_id` (`mail_id`),
  PRIMARY KEY (`id`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci COMMENT='邮件共享附件';

CREATE TABLE `mail_claim_logs` (
  `id` bigint NOT NULL AUTO_INCREMENT COMMENT '领取流水编号',
  `player_id` bigint DEFAULT NULL COMMENT '领取角色编号',
  `mail_id` bigint DEFAULT NULL COMMENT '公共邮件编号',
  `player_mail_id` bigint NOT NULL COMMENT '收件记录编号（防止重复领取）',
  `items` text COMMENT '实际领取的道具清单',
  `created_at` datetime(3) DEFAULT NULL COMMENT '领取时间',
  KEY `idx_mail_claim_logs_mail_id` (`mail_id`),
  KEY `idx_mail_claim_logs_player_id` (`player_id`),
  PRIMARY KEY (`id`),
  UNIQUE KEY `idx_mail_claim_logs_player_mail_id` (`player_mail_id`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci COMMENT='邮件附件领取流水';

CREATE TABLE `mail_delivery_jobs` (
  `pause_version` bigint NOT NULL DEFAULT '0' COMMENT '暂停版本号（每次暂停递增，恢复后保留）',
  `id` bigint NOT NULL AUTO_INCREMENT COMMENT '投递任务编号',
  `mail_id` bigint DEFAULT NULL COMMENT '公共邮件编号',
  `total` bigint DEFAULT NULL COMMENT '目标角色总数',
  `success` bigint DEFAULT NULL COMMENT '已成功投递人数',
  `failed` bigint DEFAULT NULL COMMENT '最近失败批次的目标数',
  `status` varchar(24) DEFAULT NULL COMMENT '任务状态（待投递、运行、重试、暂停、完成或过期）',
  `last_error` varchar(512) DEFAULT NULL COMMENT '最近一次投递错误',
  `retries` bigint DEFAULT NULL COMMENT '累计重试次数',
  `consecutive_failures` bigint NOT NULL DEFAULT '0' COMMENT '连续失败次数',
  `created_at` datetime(3) DEFAULT NULL COMMENT '任务创建时间',
  `updated_at` datetime(3) DEFAULT NULL COMMENT '任务更新时间',
  KEY `idx_mail_delivery_jobs_status` (`status`),
  PRIMARY KEY (`id`),
  UNIQUE KEY `idx_mail_delivery_jobs_mail_id` (`mail_id`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci COMMENT='全服邮件投递任务';

CREATE TABLE `mail_delivery_targets` (
  `job_id` bigint NOT NULL COMMENT '投递任务编号',
  `player_id` bigint NOT NULL COMMENT '目标角色编号',
  `uid` bigint DEFAULT NULL COMMENT '目标账号编号',
  PRIMARY KEY (`job_id`,`player_id`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci COMMENT='全服邮件待投递名单';

CREATE TABLE `mail_resume_receipts` (
  `request_id` varchar(128) NOT NULL COMMENT '恢复请求唯一操作号',
  `request_hash` varchar(64) NOT NULL COMMENT '请求参数与操作人摘要',
  `result_code` int NOT NULL COMMENT '恢复结果码（0表示成功）',
  `response` longblob COMMENT '成功时的任务响应快照（Protobuf）',
  `audit_id` bigint NOT NULL COMMENT '关联的GM审计记录编号',
  `created_at` datetime(3) DEFAULT NULL COMMENT '凭证创建时间',
  PRIMARY KEY (`request_id`),
  UNIQUE KEY `idx_mail_resume_receipts_audit_id` (`audit_id`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci COMMENT='GM邮件任务恢复操作凭证';

CREATE TABLE `mail_storage_samples` (
  `day` varchar(10) NOT NULL COMMENT '采样日期（UTC）',
  `data_bytes` bigint DEFAULT NULL COMMENT '数据占用字节数',
  `index_bytes` bigint DEFAULT NULL COMMENT '索引占用字节数',
  `created_at` datetime(3) DEFAULT NULL COMMENT '采样时间',
  PRIMARY KEY (`day`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci COMMENT='邮箱存储容量每日采样';

CREATE TABLE `mails` (
  `id` bigint NOT NULL AUTO_INCREMENT COMMENT '邮件编号',
  `mail_type` varchar(24) NOT NULL COMMENT '邮件类型',
  `sender` varchar(64) NOT NULL COMMENT '发件人名称',
  `title` varchar(255) NOT NULL COMMENT '邮件标题',
  `content` text NOT NULL COMMENT '邮件正文',
  `source` varchar(32) NOT NULL COMMENT '发放来源',
  `business_id` varchar(128) NOT NULL COMMENT '来源内唯一业务号',
  `request_hash` varchar(64) DEFAULT NULL COMMENT '发放请求参数摘要',
  `created_at` datetime(3) DEFAULT NULL COMMENT '邮件创建时间',
  `expire_at` datetime(3) DEFAULT NULL COMMENT '公共截止时间（空表示永久有效）',
  `monster_id` int DEFAULT NULL COMMENT '关联怪物模板编号',
  `reason` varchar(64) DEFAULT NULL COMMENT '发放原因',
  PRIMARY KEY (`id`),
  UNIQUE KEY `idx_mail_business` (`source`,`business_id`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci COMMENT='公共邮件内容';

CREATE TABLE `player_equipment` (
  `id` bigint NOT NULL AUTO_INCREMENT COMMENT '穿戴记录编号',
  `player_id` bigint NOT NULL COMMENT '角色编号',
  `slot_id` int NOT NULL COMMENT '装备部位编号',
  `item_id` int NOT NULL COMMENT '装备道具编号',
  `enhance_level` int NOT NULL DEFAULT '0' COMMENT '装备强化等级',
  PRIMARY KEY (`id`),
  UNIQUE KEY `idx_player_equip` (`player_id`,`slot_id`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci COMMENT='角色已穿戴装备';

CREATE TABLE `player_mails` (
  `id` bigint NOT NULL AUTO_INCREMENT COMMENT '收件记录编号',
  `player_id` bigint NOT NULL COMMENT '收件角色编号',
  `mail_id` bigint NOT NULL COMMENT '公共邮件编号',
  `delivered_at` datetime(3) NOT NULL COMMENT '投递时间',
  `read_at` datetime(3) DEFAULT NULL COMMENT '阅读时间（空表示未读）',
  `claimed_at` datetime(3) DEFAULT NULL COMMENT '附件领取时间',
  `deleted_at` datetime(3) DEFAULT NULL COMMENT '删除时间（空表示未删除）',
  `expire_at` datetime(3) DEFAULT NULL COMMENT '收件到期时间（空表示永久有效）',
  `has_attachments` tinyint(1) DEFAULT NULL COMMENT '是否包含附件',
  `legacy_claim_id` bigint DEFAULT NULL COMMENT '迁移前的待领奖励记录编号',
  KEY `idx_mail_cleanup` (`deleted_at`,`expire_at`,`id`),
  KEY `idx_mail_page` (`player_id`,`deleted_at`,`delivered_at`,`id`),
  KEY `idx_player_mails_expire_at` (`expire_at`),
  KEY `idx_player_mails_mail_id` (`mail_id`),
  PRIMARY KEY (`id`),
  UNIQUE KEY `idx_player_mail` (`player_id`,`mail_id`),
  UNIQUE KEY `idx_player_mails_legacy_claim_id` (`legacy_claim_id`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci COMMENT='角色收件记录';

CREATE TABLE `player_reward_claims` (
  `id` bigint NOT NULL AUTO_INCREMENT COMMENT '待领奖励编号',
  `player_id` bigint NOT NULL COMMENT '角色编号',
  `item_id` int NOT NULL COMMENT '道具配置编号',
  `count` int NOT NULL COMMENT '奖励数量',
  `reason` varchar(16) NOT NULL COMMENT '发放原因',
  `monster_id` int NOT NULL COMMENT '怪物模板编号',
  `created_at` datetime(3) DEFAULT NULL COMMENT '记录创建时间',
  KEY `idx_player_reward_claims_player_id` (`player_id`),
  PRIMARY KEY (`id`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci COMMENT='旧版背包溢出待领奖励';

CREATE TABLE `players` (
  `player_id` bigint NOT NULL COMMENT '角色编号',
  `uid` bigint NOT NULL COMMENT '所属账号编号',
  `name` varchar(32) NOT NULL COMMENT '角色名称',
  `active_name` varchar(32) DEFAULT NULL COMMENT '未删除角色的唯一名称（删除后置空）',
  `deleted_at` datetime(3) DEFAULT NULL COMMENT '删除时间（空表示未删除）',
  `created_at` datetime(3) DEFAULT NULL COMMENT '创建时间',
  KEY `idx_players_deleted_at` (`deleted_at`),
  KEY `idx_players_uid` (`uid`),
  PRIMARY KEY (`player_id`),
  UNIQUE KEY `idx_players_active_name` (`active_name`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci COMMENT='游戏角色';

INSERT INTO id_sequences (name,next_value,updated_at) VALUES ('player_id',100001,CURRENT_TIMESTAMP(3));
