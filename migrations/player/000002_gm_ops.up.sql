ALTER TABLE `accounts`
  ADD COLUMN `password_changed_at` bigint NOT NULL DEFAULT '0' COMMENT '密码最近修改时间（Unix秒，0表示从未重置）';

ALTER TABLE `gm_users`
  MODIFY COLUMN `role` varchar(32) NOT NULL COMMENT '权限角色编码（对应gm_roles.code，admin为内置全量角色）',
  ADD COLUMN `session_version` bigint NOT NULL DEFAULT '0' COMMENT '后台账号会话版本（变更后旧会话失效）';

CREATE TABLE `gm_roles` (
  `id` bigint NOT NULL AUTO_INCREMENT COMMENT '角色编号',
  `code` varchar(32) NOT NULL COMMENT '角色编码',
  `name` varchar(64) NOT NULL COMMENT '角色名称',
  `is_builtin` tinyint(1) NOT NULL DEFAULT '0' COMMENT '是否内置角色（不可删除）',
  `created_at` datetime(3) DEFAULT NULL COMMENT '创建时间',
  `updated_at` datetime(3) DEFAULT NULL COMMENT '更新时间',
  `updated_by` varchar(64) NOT NULL DEFAULT '' COMMENT '最近修改人用户名',
  PRIMARY KEY (`id`),
  UNIQUE KEY `idx_gm_roles_code` (`code`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci COMMENT='GM角色';

CREATE TABLE `gm_role_permissions` (
  `role_code` varchar(32) NOT NULL COMMENT '角色编码',
  `perm` varchar(64) NOT NULL COMMENT '权限点',
  `created_at` datetime(3) DEFAULT NULL COMMENT '创建时间',
  PRIMARY KEY (`role_code`,`perm`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci COMMENT='GM角色权限点';

CREATE TABLE `gm_ops_previews` (
  `preview_id` varchar(128) NOT NULL COMMENT '预览编号',
  `operator_id` bigint NOT NULL COMMENT '操作者账号编号',
  `operator_username` varchar(64) NOT NULL COMMENT '操作者用户名',
  `op` varchar(32) NOT NULL COMMENT '操作类型',
  `target_id` char(64) NOT NULL DEFAULT '' COMMENT '玩家库目标标识',
  `node_id` varchar(64) NOT NULL COMMENT '处理节点编号',
  `target_player_id` bigint NOT NULL DEFAULT '0' COMMENT '目标角色编号',
  `target_uid` bigint NOT NULL DEFAULT '0' COMMENT '目标账号编号',
  `bag_type` int NOT NULL DEFAULT '0' COMMENT '背包类型编号',
  `params_hash` char(64) NOT NULL COMMENT '请求参数摘要',
  `snapshot_hash` char(64) NOT NULL COMMENT '预览快照摘要',
  `snapshot_json` text NOT NULL COMMENT '预览快照JSON',
  `status` varchar(16) NOT NULL DEFAULT 'pending' COMMENT '预览状态（pending待确认、used已使用、expired已过期）',
  `expires_at` datetime(3) NOT NULL COMMENT '过期时间',
  `created_at` datetime(3) DEFAULT NULL COMMENT '创建时间',
  `used_at` datetime(3) DEFAULT NULL COMMENT '确认使用时间（空表示未使用）',
  KEY `idx_gm_ops_previews_expires_at` (`expires_at`),
  KEY `idx_gm_ops_previews_operator_created` (`operator_id`,`created_at`),
  PRIMARY KEY (`preview_id`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci COMMENT='GM运营预览快照';

CREATE TABLE `gm_ops_receipts` (
  `request_id` varchar(128) NOT NULL COMMENT '请求唯一操作号',
  `operator_id` bigint NOT NULL DEFAULT '0' COMMENT '操作者账号编号',
  `operator_username` varchar(64) NOT NULL COMMENT '操作者用户名',
  `op` varchar(32) NOT NULL COMMENT '操作类型',
  `target_id` char(64) NOT NULL DEFAULT '' COMMENT '玩家库目标标识',
  `node_id` varchar(64) NOT NULL DEFAULT '' COMMENT '处理节点编号',
  `target_player_id` bigint NOT NULL DEFAULT '0' COMMENT '目标角色编号',
  `params_hash` char(64) NOT NULL COMMENT '请求参数摘要',
  `result_code` int NOT NULL DEFAULT '0' COMMENT '业务结果码（0表示成功）',
  `response` longtext NOT NULL COMMENT '提交时的响应快照JSON',
  `audit_id` bigint NOT NULL COMMENT '关联的GM审计记录编号',
  `created_at` datetime(3) DEFAULT NULL COMMENT '回执创建时间',
  PRIMARY KEY (`request_id`),
  UNIQUE KEY `idx_gm_ops_receipts_audit_id` (`audit_id`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci COMMENT='GM运营操作回执';

CREATE TABLE `gift_code_batches` (
  `id` bigint NOT NULL AUTO_INCREMENT COMMENT '批次编号',
  `name` varchar(64) NOT NULL COMMENT '批次名称',
  `status` varchar(16) NOT NULL COMMENT '批次状态（active可用、disabled停用）',
  `starts_at` datetime(3) DEFAULT NULL COMMENT '开始时间（空表示立即生效）',
  `ends_at` datetime(3) DEFAULT NULL COMMENT '结束时间（空表示长期有效）',
  `created_by` varchar(64) NOT NULL COMMENT '创建人用户名',
  `created_at` datetime(3) DEFAULT NULL COMMENT '创建时间',
  KEY `idx_gift_code_batches_status` (`status`),
  PRIMARY KEY (`id`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci COMMENT='礼包码批次';

CREATE TABLE `gift_codes` (
  `id` bigint NOT NULL AUTO_INCREMENT COMMENT '礼包码编号',
  `batch_id` bigint NOT NULL COMMENT '所属批次编号',
  `code` varchar(32) NOT NULL COMMENT '礼包码明文（仅创建响应与导出可见）',
  `status` varchar(16) NOT NULL COMMENT '礼包码状态（active可用、disabled停用）',
  `max_redemptions` int NOT NULL DEFAULT '1' COMMENT '最大可兑换次数',
  `redeemed_count` int NOT NULL DEFAULT '0' COMMENT '已兑换次数',
  `expires_at` datetime(3) DEFAULT NULL COMMENT '过期时间（空表示随批次结束）',
  `created_at` datetime(3) DEFAULT NULL COMMENT '创建时间',
  KEY `idx_gift_codes_batch_status` (`batch_id`,`status`),
  PRIMARY KEY (`id`),
  UNIQUE KEY `idx_gift_codes_code` (`code`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci COMMENT='礼包码';

CREATE TABLE `gift_code_items` (
  `code_id` bigint NOT NULL COMMENT '礼包码编号',
  `item_id` int NOT NULL COMMENT '道具配置编号',
  `count` int NOT NULL COMMENT '发放数量',
  PRIMARY KEY (`code_id`,`item_id`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci COMMENT='礼包码奖励道具';

CREATE TABLE `gift_code_redemptions` (
  `id` bigint NOT NULL AUTO_INCREMENT COMMENT '兑换流水编号',
  `code_id` bigint NOT NULL COMMENT '礼包码编号',
  `uid` bigint NOT NULL COMMENT '兑换账号编号',
  `player_id` bigint NOT NULL COMMENT '兑换角色编号',
  `request_id` varchar(128) NOT NULL COMMENT '兑换请求唯一操作号',
  `mail_id` bigint NOT NULL COMMENT '奖励邮件编号',
  `player_mail_id` bigint NOT NULL COMMENT '奖励收件记录编号',
  `created_at` datetime(3) DEFAULT NULL COMMENT '兑换时间',
  PRIMARY KEY (`id`),
  UNIQUE KEY `idx_gift_code_redemptions_code_uid` (`code_id`,`uid`),
  UNIQUE KEY `idx_gift_code_redemptions_request_id` (`request_id`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci COMMENT='礼包码兑换流水';

CREATE TABLE `ops_switches` (
  `switch_key` varchar(64) NOT NULL COMMENT '活动开关唯一键',
  `enabled` tinyint(1) NOT NULL DEFAULT '0' COMMENT '是否启用',
  `version` bigint NOT NULL DEFAULT '1' COMMENT '版本号（每次更新递增）',
  `starts_at` datetime(3) DEFAULT NULL COMMENT '生效开始时间（空表示不限制）',
  `ends_at` datetime(3) DEFAULT NULL COMMENT '生效结束时间（空表示不限制）',
  `reason` varchar(256) NOT NULL COMMENT '更新原因',
  `updated_by` varchar(64) NOT NULL COMMENT '更新人用户名',
  `updated_at` datetime(3) DEFAULT NULL COMMENT '更新时间',
  PRIMARY KEY (`switch_key`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci COMMENT='活动开关';

-- 仅在新建角色表后初始化一次。admin 使用代码中的全量权限，后续升级保留运营调整。
START TRANSACTION;
INSERT INTO `gm_roles` (`code`, `name`, `is_builtin`, `created_at`, `updated_at`, `updated_by`) VALUES
  ('admin', '管理员', 1, CURRENT_TIMESTAMP(3), CURRENT_TIMESTAMP(3), 'system'),
  ('operator', '运营', 1, CURRENT_TIMESTAMP(3), CURRENT_TIMESTAMP(3), 'system');

INSERT INTO `gm_role_permissions` (`role_code`, `perm`, `created_at`) VALUES
  ('operator', 'account.devices.read', CURRENT_TIMESTAMP(3)),
  ('operator', 'gm.account.ban', CURRENT_TIMESTAMP(3)),
  ('operator', 'gm.account.mute', CURRENT_TIMESTAMP(3)),
  ('operator', 'gm.account.read', CURRENT_TIMESTAMP(3)),
  ('operator', 'gm.account.unban', CURRENT_TIMESTAMP(3)),
  ('operator', 'gm.account.unmute', CURRENT_TIMESTAMP(3)),
  ('operator', 'gm.audit.read', CURRENT_TIMESTAMP(3)),
  ('operator', 'gm.bag.deduct', CURRENT_TIMESTAMP(3)),
  ('operator', 'gm.bag.grant', CURRENT_TIMESTAMP(3)),
  ('operator', 'gm.bag.read', CURRENT_TIMESTAMP(3)),
  ('operator', 'gm.config.read', CURRENT_TIMESTAMP(3)),
  ('operator', 'gm.config.reload', CURRENT_TIMESTAMP(3)),
  ('operator', 'gm.maintenance.read', CURRENT_TIMESTAMP(3)),
  ('operator', 'gm.maintenance.write', CURRENT_TIMESTAMP(3)),
  ('operator', 'gm.me', CURRENT_TIMESTAMP(3)),
  ('operator', 'gm.player.kick', CURRENT_TIMESTAMP(3)),
  ('operator', 'gm.player.read', CURRENT_TIMESTAMP(3)),
  ('operator', 'gm.time.read', CURRENT_TIMESTAMP(3)),
  ('operator', 'gm.time.write', CURRENT_TIMESTAMP(3)),
  ('operator', 'gm.world.notice', CURRENT_TIMESTAMP(3)),
  ('operator', 'gm.world.online', CURRENT_TIMESTAMP(3)),
  ('operator', 'mail.context', CURRENT_TIMESTAMP(3)),
  ('operator', 'mail.read', CURRENT_TIMESTAMP(3)),
  ('operator', 'mail.send', CURRENT_TIMESTAMP(3)),
  ('operator', 'ops.switch.read', CURRENT_TIMESTAMP(3));
COMMIT;
