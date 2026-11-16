# MMO Server 功能计划与进度

本目录存放**策划文档**与**实施计划**。新功能须**先生成策划、评审通过后再写代码**（双文件流程）。

## 如何使用

| 阶段 | 动作 |
|------|------|
| 策划 | 复制 [`_template-design.md`](_template-design.md) → `YYYY-MM-DD-<feature>-design.md`，填齐章节；`Status: draft` → `review` |
| 评审 | 用户确认范围/协议/数据；策划改为 `approved` |
| 实施 | 复制 [`_template.md`](_template.md) → `YYYY-MM-DD-<feature>.md`，文首链策划；`planned` → `in_progress` |
| 开发 | 按实施 plan 勾选 `- [ ]` → `- [x]`；会话 `@` 实施 plan |
| 完成 | 实施 plan `done`、策划可保持 `approved`；更新下表 |
| 搁置 | 实施或策划标 `paused` / `superseded`，注明原因 |

**策划状态：** `draft` · `review` · `approved` · `superseded`  
**实施状态：** `planned` · `in_progress` · `done` · `paused`

## 总览（Roadmap）

| 状态 | 功能 | 计划文档 | 说明 |
|------|------|----------|------|
| done | Protobuf 三节点 + 集群 NATS | — | 基线已合入主干 |
| done | 帐号/角色持久化 + 全局事务 | — | `WithinTx` / `AfterCommit` |
| done | 场景分房 + 简单 AOI 移动广播 | — | `internal/gameapp/world` |
| done | 最小聊天 | — | `game.chat.send` |
| done | 背包系统（v1+v2） | [2026-05-28-bag-system-design.md](2026-05-28-bag-system-design.md) | 策划归档；实施 [v1](2026-05-28-bag-system.md) · [v2](2026-05-28-bag-v2.md) |
| done | 统一游戏时间 gtime | [2026-05-28-gtime.md](2026-05-28-gtime.md) | `internal/gtime` + Redis 偏置 |
| done | 持久化 GORM 模型拆分 | [2026-05-28-persistence-models-split.md](2026-05-28-persistence-models-split.md) | `model_*.go` + `migrate.go` |
| done | persistence 日志统一 clog | — | 业务码 `40001–40022` |
| done | 策划配表（Excel→MySQL→runtime） | [2026-06-01-gameconfig-design.md](2026-06-01-gameconfig-design.md) | 实施 [2026-06-01-gameconfig.md](2026-06-01-gameconfig.md) |
| done | GM 独立管理进程（HTTP + NATS） | [2026-06-01-gm-process-design.md](2026-06-01-gm-process-design.md) | 实施 [2026-06-01-gm-process.md](2026-06-01-gm-process.md) |
| done | 本地 Docker CI/CD 一条龙 | [2026-06-25-local-docker-cicd-design.md](2026-06-25-local-docker-cicd-design.md) | 实施 [2026-06-25-local-docker-cicd.md](2026-06-25-local-docker-cicd.md) |
| superseded | 道具系统（JSON 文件方案） | [2026-05-28-item-system-design.md](2026-05-28-item-system-design.md) | 已由 gameconfig 策划替代 |
| done | 全局 ID 生成策略 | [2026-06-25-global-id-design.md](2026-06-25-global-id-design.md) | 实施 [2026-06-25-global-id.md](2026-06-25-global-id.md) |
| done | 战斗骨架 | [2026-09-22-combat-skeleton-design.md](2026-09-22-combat-skeleton-design.md) | 实施 [2026-09-22-combat-skeleton.md](2026-09-22-combat-skeleton.md)；配表技能/Buff、50 人合包广播 |
| done | 战斗药水 | [2026-10-08-combat-potion-design.md](2026-10-08-combat-potion-design.md) | 实施 [2026-10-08-combat-potion.md](2026-10-08-combat-potion.md)；使用只调用 ApplyBuff，成功才扣 1 个 |
| done | 战斗禁手 | [2026-10-08-combat-control-design.md](2026-10-08-combat-control-design.md) | 实施 [2026-10-08-combat-control.md](2026-10-08-combat-control.md)；stun 禁止出手和喝药，已入队技能结算时作废 |
| done | 怪物生成 | [2026-10-08-combat-monster-design.md](2026-10-08-combat-monster-design.md) | 实施 [2026-10-08-combat-monster.md](2026-10-08-combat-monster.md)；模板加刷怪点，荒野野狼会追击、出手并回出生点复活 |
| done | 登录服集群 | [2026-10-08-login-cluster-design.md](2026-10-08-login-cluster-design.md) | 实施 [2026-10-08-login-cluster.md](2026-10-08-login-cluster.md)；多登录节点，每节点一组 session 工人并行签发 |
| done | 网关按配置集群 | [2026-10-08-gate-cluster-design.md](2026-10-08-gate-cluster-design.md) | 实施 [2026-10-08-gate-cluster.md](2026-10-08-gate-cluster.md)；启用几个 gate 就起几个进程，各自端口 |
| done | 多地图与分线 | [2026-09-23-multi-scene-design.md](2026-09-23-multi-scene-design.md) | 实施 [2026-09-23-multi-scene.md](2026-09-23-multi-scene.md)；主城分线、切图冷却、按图决定能否战斗 |
| done | 一账号多角 | [2026-06-25-multi-character-design.md](2026-06-25-multi-character-design.md) | 实施 [2026-06-25-multi-character.md](2026-06-25-multi-character.md) |
| done | 多背包（bag_type 维度） | [2026-09-09-multi-bag-design.md](2026-09-09-multi-bag-design.md) | 实施 [2026-09-09-multi-bag.md](2026-09-09-multi-bag.md) |
| done | GM 运营后台 P0 | [2026-09-14-gm-ops-p0-design.md](2026-09-14-gm-ops-p0-design.md) | 实施 [2026-09-14-gm-ops-p0.md](2026-09-14-gm-ops-p0.md) |
| done | GM Web 控制台 | [2026-09-14-gm-web-ui-design.md](2026-09-14-gm-web-ui-design.md) | 实施 [2026-09-14-gm-web-ui.md](2026-09-14-gm-web-ui.md) |
| done | GM 上线鉴权与 Naive UI | [2026-09-14-gm-prod-console-design.md](2026-09-14-gm-prod-console-design.md) | 实施 [2026-09-14-gm-prod-console.md](2026-09-14-gm-prod-console.md) |
| done | GM 运营后台 P1 | [2026-09-21-gm-ops-p1-design.md](2026-09-21-gm-ops-p1-design.md) | 实施 [2026-09-21-gm-ops-p1.md](2026-09-21-gm-ops-p1.md)；扣道具/封号/在线/公告/调时间 |
| done | GM 运营后台 P2 管控核 | [2026-09-21-gm-ops-p2-design.md](2026-09-21-gm-ops-p2-design.md) | 实施 [2026-09-21-gm-ops-p2.md](2026-09-21-gm-ops-p2.md)；禁言/限时封号/吊销 token/强制维护 |
| done | 组队 | [2026-10-09-party-design.md](2026-10-09-party-design.md) | 实施 [2026-10-09-party.md](2026-10-09-party.md)；上限 4 人；断线保留席位 60 秒；名单在 Redis，可跨游戏节点 |
| done | 世界 BOSS | [2026-10-09-world-boss-design.md](2026-10-09-world-boss-design.md) | 实施 [2026-10-09-world-boss.md](2026-10-09-world-boss.md)。分线地图、单独/组队奖励、伤害前三和最后一击 |
| done | 战斗属性 | [2026-10-09-combat-attr-design.md](2026-10-09-combat-attr-design.md) | 实施 [2026-10-09-combat-attr.md](2026-10-09-combat-attr.md)。生命、攻击、防御的固定与百分比加成；其余市面属性只登记 |
| done | 战斗同步 | [2026-10-12-combat-sync-design.md](2026-10-12-combat-sync-design.md) | 实施 [2026-10-12-combat-sync.md](2026-10-12-combat-sync.md)。留在游戏节点内。进视野发快照，心跳只推变化，离开视野发消失 |
| done | 装备 | [2026-10-29-equipment-design.md](2026-10-29-equipment-design.md) | 实施 [2026-10-29-equipment.md](2026-10-29-equipment.md)。独立 `gameapp/equip`。十二个部位各一件，戒指两格 |
| done | 装备强化 | [2026-10-30-equip-enhance-design.md](2026-10-30-equip-enhance-design.md) | 实施 [2026-10-30-equip-enhance.md](2026-10-30-equip-enhance.md)。只强化身上的装备，最高 10 级 |
| done | 装备属性扩充 | [2026-11-03-equip-stats-design.md](2026-11-03-equip-stats-design.md) | 实施 [2026-11-03-equip-stats.md](2026-11-03-equip-stats.md)。结算暴击率、暴击伤害、穿透、伤害加成、受伤减免、吸血 |
| done | 登录过载与广播回包 | [2026-11-03-auth-shed-broadcast-design.md](2026-11-03-auth-shed-broadcast-design.md) | 实施 [2026-11-03-auth-shed-broadcast.md](2026-11-03-auth-shed-broadcast.md)。签发和刷新拆开。密码队列满了立刻 `40036`。移动、聊天先回包再广播 |
| done | 登录签发吞吐提升 | [2026-11-09-login-issue-throughput-design.md](2026-11-09-login-issue-throughput-design.md) | 实施 [2026-11-09-login-issue-throughput.md](2026-11-09-login-issue-throughput.md)。哈希移出事务、工人数与连接池重配，目标 20 秒内吃下 2000 个全新建号 |
| done | 躲闪 | [2026-11-11-dodge-design.md](2026-11-11-dodge-design.md) | 实施 [2026-11-11-dodge.md](2026-11-11-dodge.md)。万分比整数。出手前掷点，持续伤害不躲 |
| done | 配置库与玩家库分开 | [2026-11-12-split-db-design.md](2026-11-12-split-db-design.md) | 实施 [2026-11-12-split-db.md](2026-11-12-split-db.md)。同一台 MySQL 上 `mmo` 存玩家，`mmo_cfg` 存配置。不另起数据库进程 |
| done | 命中 | [2026-11-16-hit-design.md](2026-11-16-hit-design.md) | 实施 [2026-11-16-hit.md](2026-11-16-hit.md)。有效躲闪率 = max(0, 躲闪 − 命中)，万分比 |
| planned | GM 运营后台其余 P2 | [backlog-gm-ops.md](backlog-gm-ops.md) | 清背包、改名、邮件/礼包码、细权限等 |
| planned | DB 版本化迁移 | [backlog-db-migrate.md](backlog-db-migrate.md) | 替代仅 AutoMigrate |
| done | 背包内存化 | [2026-10-26-bag-inmemory-design.md](2026-10-26-bag-inmemory-design.md) | 实施 [2026-10-26-bag-inmemory.md](2026-10-26-bag-inmemory.md)。进场加载内存，定时与断线落库，离线卸载秒数读 `bag.offline_unload_seconds`，默认 300 |

> 无 `*-design.md` 的 done 项为历史基线；**新迭代**须策划 + 实施双文件，并更新本表。

## 目录约定

```
docs/plans/
├── README.md                    # 本文件：总览与进度
├── _template-design.md          # 策划文档模板（先写）
├── _template.md                 # 实施计划模板（策划 approved 后）
├── YYYY-MM-DD-<feature>-design.md  # 策划：范围、协议、验收
├── YYYY-MM-DD-<feature>.md         # 实施：任务勾选、验证
├── backlog-<topic>.md           # 远期 backlog（立项时升级为 *-design.md）
└── load-test.md                 # 功能压测记录：哪些压过、哪些还没有
```

## Agent / 协作者

- **新功能：** 先生成 `*-design.md`，待用户确认后再建实施 plan 与写代码（[`.cursor/rules/feature-plans.mdc`](../../.cursor/rules/feature-plans.mdc)）。
- **评审：** `@YYYY-MM-DD-<feature>-design.md`
- **开发：** `@YYYY-MM-DD-<feature>.md`
- 提交说明：可用 `/git-staged-commit-draft` 根据暂存区生成 commit message。
