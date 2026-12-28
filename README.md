# MMO 后端骨架（Cherry）

基于 [cherry-game/cherry](https://github.com/cherry-game/cherry) 的 Actor + 集群（NATS）示例：**Discovery Master → 网关 → 登录服 → 游戏服 → GM 管理进程**，覆盖帐号签发、Token 登录、选角/创角、进场景、移动/聊天广播、背包系统、策划配表热更。

本仓库通过 `go.mod` 的 `replace` 引用同级目录 `cherry-framework` 源码。

## 架构概览

玩家只连 `gate-entry`。入口按当前连接数把 WebSocket 分到 `gate-1` 或 `gate-2`。网关做 Pomelo 解码和登录态检查，再经 NATS 把请求交给登录节点或游戏节点。推送不另开连接，沿进场时记下的网关路径回到原来的客户端。

```mermaid
flowchart TB
  Player[游戏客户端]
  Console[GM 控制台]

  Entry["gate-entry :10100"]
  G1["gate-1 :10110"]
  G2["gate-2 :10111"]
  Player -->|WebSocket| Entry
  Entry -->|连接较少的网关| G1
  Entry -->|连接较少的网关| G2
  Console -->|HTTP :9080| GM

  NATS[(NATS)]
  Master[master-1 发现注册]
  Master --- NATS
  G1 -->|已登录的玩法请求| NATS
  G2 -->|已登录的玩法请求| NATS

  L1[login-1 签发与校验]
  L2[login-2 签发与校验]
  Game[game 10001]
  GM[gm-1]
  NATS -->|gate.user 转发| L1
  NATS -->|gate.user 转发| L2
  NATS -->|game.*| Game
  GM -->|管理指令| NATS

  MySQL[(MySQL)]
  Redis[(Redis)]
  L1 --> MySQL
  L1 --> Redis
  L2 --> MySQL
  L2 --> Redis
  Game --> MySQL
  Game --> Redis
  GM --> MySQL
  GM --> Redis
```

游戏节点里战斗和场景都在本进程内存。组队名册在 Redis。角色、背包、待领奖励和配表在 MySQL。

```mermaid
flowchart TB
  subgraph gameNode [游戏节点 10001]
    PlayerActor[player 选角进场移动切图]
    PartyActor[party 组队]
    ChatActor[chat 同线聊天]
    BagActor[bag 背包与喝药]
    CombatActor[combat 心跳结算]
    RewardActor[reward 击杀发奖]
    ConfigActor[config 配表热更]
    GmActor[gm 管理指令]
  end

  Scene[本进程场景与 15 格视野]
  Units[本进程战斗单位]
  PartyRedis[(Redis 队伍)]
  DB[(MySQL)]

  PlayerActor --> Scene
  PlayerActor --> DB
  ChatActor --> Scene
  CombatActor --> Scene
  CombatActor --> Units
  BagActor -->|喝药挂治疗| CombatActor
  BagActor --> DB
  CombatActor -->|死亡结算| RewardActor
  RewardActor --> DB
  PartyActor --> PartyRedis
  PartyActor -->|跨节点投递| NATS2[(NATS)]
  ConfigActor --> DB
  GmActor --> DB
  GmActor --> Scene
```

同一拍推给视野内玩家的顺序是：`onMove`，新进入视野的 `onCombatSnapshot`，再是有变化才发的 `onCombatFrame`。离开 15 格发 `onCombatGone`。

| 节点        | 进程            | 职责                                          |
| --------- | ------------- | ------------------------------------------- |
| `master`  | `cmd/master`  | NATS 模式集群注册发现（无业务路由）                        |
| `gateway` | `cmd/gateway` | WebSocket + Pomelo 协议、鉴权路由、转发至 login/game。profile 里每个启用的网关各起一个进程，端口用各自的 `address` |
| `login`   | `cmd/login`   | 帐号密码签发 Token、校验、刷新、登出。签发走 `pwd` 工人，刷新和登出走 `session` 工人。密码队列满了返回 `40036` |
| `game`    | `cmd/game`    | 选角进场、场景、聊天、背包、战斗、组队、击杀奖励、配表热更和 GM 指令。战斗与场景在本进程，组队在 Redis |
| `gm`      | `cmd/gm`      | **独立管理进程**：HTTP API，通过 NATS 向 game 节点下发管理指令 |


## 依赖

- Go 1.24+
- [Docker Desktop](https://www.docker.com/products/docker-desktop/)（本地 Docker CI/CD 可选）
- [NATS Server](https://github.com/nats-io/nats-server)（默认 `nats://127.0.0.1:4222`）
- MySQL 8+（玩家库 `mmo`，配置库 `mmo_cfg`，DSN 见 `configs/mmo-cluster.json`）
- Redis 7+（默认 `127.0.0.1:6379`）

## 快速启动

### 前置

1. 创建 MySQL 库：`mmo`（玩家表由服务 `AutoMigrate` 自动创建）和 `mmo_cfg`（配置表由导入工具和游戏节点自动创建）
2. 启动 Redis
3. 启动 NATS：`nats-server`，或使用脚本通过 Docker 拉起（见下）
4. 导入策划配表到 `mmo_cfg`（可选，game 节点启动时若配置库 `cfg_item` 为空会跳过配表加载但不影响启动）

```powershell
# 导入演示道具到配置库 mmo_cfg
go run ./gameconfig/cmd/import -profile configs/mmo-cluster.json
```

### 方式一：脚本（推荐，Windows）

在仓库根目录：

```powershell
# 编译并启动五节点（master → login → game → gateway → gm）
powershell -ExecutionPolicy Bypass -File scripts/start.ps1 -Build

# 停止
powershell -ExecutionPolicy Bypass -File scripts/stop.ps1

# 同时停止 Docker NATS 容器
powershell -ExecutionPolicy Bypass -File scripts/stop.ps1 -StopNats
```

登录和网关都按 profile 里 `enable=true` 的节点启动。

- 对外只连网关入口：`ws://127.0.0.1:10100`（`gate-entry` 按各网关当前连接数分配，满了返回 HTTP 503）
- 网关进程：`gate-1` 听 `:10110`，`gate-2` 听 `:10111`。不要让客户端直接连这两个端口
- GM 控制台：浏览器打开 `http://127.0.0.1:9080/`（默认账号 `admin` / `admin123`）
- GM HTTP API：`http://127.0.0.1:9080/gm/*`

#### 本机日志与清理

`configs/mmo-cluster.json` 中的日志模板为 `logs/<节点名>_YYYY-MM-DD.log`，例如 `logs/game_2026-12-28.log`、`logs/login-2_2026-12-28.log`。文件名前缀由 `ref_logger` 对应的配置决定，分别为 `master`、`gate`、`gate-2`、`login`、`login-2`、`game`、`gm`。**运行中的节点重启后读取新配置，无需重新编译。**

Cherry 文件日志按本机日期切分（`rotation_time=86400`），跨午夜后的第一条日志写入新文件。首次打开或切换文件时，框架按最后写入时间异步清理已满 7 天的匹配文件（`max_age=7`）。旧版无日期日志和 `.log.1` 等数字后缀文件不在自动清理范围内，可用下方脚本处理。

独立 GM 进程目前使用控制台日志，`start.ps1` 将其标准错误写入 `logs/gm.stderr.log`，不参与按天切分。Docker 默认仍只输出到控制台。

在仓库根目录执行以下命令。脚本默认只预览，确认列表后加 `-Apply` 才会删除文件。

```powershell
# 预览所有可清理日志（默认 -KeepDays 0）
powershell -NoProfile -ExecutionPolicy Bypass -File .\scripts\clean-logs.ps1
# 预览并核对满 7 天的日志，再执行同一条件的清理
powershell -NoProfile -ExecutionPolicy Bypass -File .\scripts\clean-logs.ps1 -KeepDays 7
powershell -NoProfile -ExecutionPolicy Bypass -File .\scripts\clean-logs.ps1 -KeepDays 7 -Apply
```

在 `scripts` 目录运行时将路径换成 `.\clean-logs.ps1`。脚本只检查仓库 `logs/` 顶层，兼容日期日志、旧版 `game.log`、`*.stderr.log` 和数字轮转后缀（如 `.log.1`）。`-KeepDays N` 按最后写入时间保留最近 N × 24 小时。占用、只读、链接和重解析点会跳过，其他文件和子目录保持原样。

### 方式二：手动 `go run`

在 `mmo-server` 根目录，**须先 master，再 login/game，最后 gateway/gm**：

```powershell
go run ./cmd/master  -path=configs/mmo-cluster.json -node=master-1
go run ./cmd/login   -path=configs/mmo-cluster.json -node=login-1
go run ./cmd/login   -path=configs/mmo-cluster.json -node=login-2
go run ./cmd/game    -path=configs/mmo-cluster.json -node=10001
go run ./cmd/gateway -path=configs/mmo-cluster.json -node=gate-1
go run ./cmd/gateway -path=configs/mmo-cluster.json -node=gate-2
go run ./cmd/gm      -http=:9080 -nats=nats://127.0.0.1:4222 -prefix=mmo -game=10001 -path=configs/mmo-cluster.json -token=dev-gm-token
```

`cluster.discovery.mode` 为 `**nats**`，`cluster.nats.master_node_id` 须与 master 的 `-node` 一致（默认 `master-1`）。

### 方式三：本地 Docker CI/CD（预发布模拟）

先阅读[数据库版本化迁移设计及操作边界](docs/plans/2026-12-25-db-migrations.md)。本地开发的 `mmo-dev` 显式使用 `mysql.schema_mode=auto`。受管库只用 `versioned`，四类数据库节点都要传入 `-release-file`，并独立注入与发布单、profile 一致的 `MMO_DEPLOY_ENV`。应用启动、换镜像、回退均不自动建表或导入。

**准备制品**。使用 Docker Desktop 和 PowerShell，先在独立构建作业运行 `scripts/cicd.ps1 -Stage package -Tag candidate01`。给每个候选使用新标签。审核镜像 ID、两库目标与应用读写兼容性，按 `go run -mod=readonly ./cmd/db-release -h` 制作文件。准备仓库外的只读发布目录和跨发布保留的独立状态目录。所有作业必须使用同一状态目录。

- 发布目录放 `release.json`、`artifact.json`、`player-check.json`、`config-check.json`。按[单库样例](migrations/examples/)分配独立凭据。部署变更另需 `player-write.json`、`config-write.json`，有导入才提供仅配置库的 `import.json`。备份完成后由操作员提供 `window.json`。不得把这些文件打进镜像。
- `nodes/` 下分别提供 `master.json`、`gate-entry.json`、`login.json`、`gateway.json`、`game.json`、`gm.json`。按原节点拓扑配置，禁用 include。前两个不携带数据库和 Redis 凭证。login、gateway 只带业务库，game、gm 还需配置库只读身份。显式提供 Redis 和 NATS 地址，集群 NATS 认证用独立 user/password 字段。Compose 内部服务名为 `nats:4222`。网关入口和 GM 只映射回环地址，分别为 10100、19080。
- **game 节点旧奖励权限**。MySQL 8.0.46 上，game 启动时对业务库 `player_reward_claims` 执行 `SELECT ... FOR UPDATE`。仅授 `SELECT` 会报 1142，需为 game 的专用账号在这一张表上授予 `SELECT` 和 `UPDATE`。这项追加授权仅限该节点和该表，禁止扩大到整个业务库或其他节点。[隔离验证](tests/dbmigrate/README.md)同时确认锁定读取期间未写入旧奖励表。
- 由受信作业注入 `MMO_DEPLOY_ENV`、`GM_HTTP_TOKEN`。空管理员表首次启动时另行注入 `GM_BOOTSTRAP_USER`、`GM_BOOTSTRAP_PASSWORD`。维护窗口保持对外关闭。以下是操作顺序，停写与备份需要人工核实，禁止整段无人值守运行。

```powershell
$job = @{Tag='candidate01'; BundleDir=$approvedBundle; StateDir=$persistentState}
./scripts/cicd.ps1 -Stage preflight @job
./scripts/cicd.ps1 -Stage begin @job
# 人工关流量、排空并停止全部写入。专用栈停机可用 ./scripts/cicd.ps1 -Stage down @job
# 确认停写后备份双库、记录日志位点，出具 window.json
./scripts/cicd.ps1 -Stage deploy @job
# 完成登录、双网关断连、背包、奖励和目录检查后再确认
./scripts/cicd.ps1 -Stage finish -BusinessSmokePassed @job
```

存量初次接管仅对已验真库在各步明确指定 `-Baseline player|config|both`。中断后先保持停写，核对日志及实际库状态，沿用同单同证据重试 deploy。成功启动但冒烟失败时保持隔离，修复后复验。**仅回退应用**需另批新单，兼容镜像必须支持版本化且与当前双库和配表精确匹配，`content.import=false`。各步带 `-Mode rollback`，将 deploy 换成 rollback，无变更凭据。禁止旧版自动迁移镜像。只有 finish 通过才原子更新状态日志中的 Current / Previous 和对应 Tag、Image。停写、备份还原和放量由操作员执行。

**启动和冒烟边界**。预先在发布机准备已签核的应用镜像及 [Compose](docker-compose.yml) 固定摘要的 NATS 镜像。标签用于核对制品，启动只用获批镜像 ID，不拉取镜像。脚本清除继承的 Compose profile 和环境文件设置，只启动 NATS 和指定应用，禁止带起压测服务。独立冒烟用 `./scripts/cicd.ps1 -Stage smoke @job` 或 `./scripts/docker-smoke.ps1 @job`。与启动、finish 内的冒烟相同，只有本环境当前占用单处于 ready、所有副本镜像和发布标签、使用数据库的节点挂载单摘要、GM 实际回环映射均匹配时才向 GM 发送令牌。改用其他 GM 端口时，各步须传相同的 `-GMPort`。

**启动或冒烟失败后的交接**。A 在双库升级完成后仍处于 Active 且 ready，需更换应用时，先保持关流量、排空其他写入者，用原单 `./scripts/cicd.ps1 -Stage down @job` 停止专用栈。另批兼容单 B，使用新发布号及独立制品签核。两库绑定与结构版本不变，B 的 `content.import=false`、`before=after=A.after`，`previous_release_id` 指实际末次导入单（A 做过导入则为 A）。不得带 `-Baseline`。由独立审批人按 `db-release -h` 在 B 目录提供 `handover.json`，绑定环境、A 的发布号和状态日志 `Runs[A].Fingerprint`、B 的发布号和原始发布单及镜像 SHA-256，确认停写并填写可追溯的恢复凭证编号。凭证真实性与恢复能力由审批人核验。

```powershell
$nextJob = @{Tag='compatible02'; BundleDir=$approvedBundleB; StateDir=$persistentState; Mode='rollback'}
./scripts/cicd.ps1 -Stage preflight @nextJob
./scripts/cicd.ps1 -Stage begin -Handover @nextJob
# 保持停写，核实双库备份和恢复日志，为 B 出具独立 window.json
./scripts/cicd.ps1 -Stage rollback @nextJob
# 完成业务冒烟后再确认
./scripts/cicd.ps1 -Stage finish -BusinessSmokePassed @nextJob
```

`begin -handover=<文件>` 在环境锁内复核双库、配表回执与背包后原子交接。A 保留为 `superseded`，不能重放。B 从 `stopped_pending` 开始，只读复核，直至 finish 才变更成功指针。交接不适用于半迁移、dirty、目标变化或缺失证据，失败时保持停写并按原单恢复流程处理，禁止删除状态目录解锁。

Docker 构建会利用层缓存与 BuildKit cache mount：Go SDK 基础镜像只在首次或镜像更新时拉取；`go.mod` / `go.sum` 不变时 module 下载层会复用；普通业务代码修改通常只重新执行最后的编译层。

### 联调客户端

```powershell
go run ./cmd/client-demo -ws 127.0.0.1:10100
```

默认执行：issueToken → login → select → enter → bag.add → bag.list → move 冒烟序列。

## GM 管理接口

GM 进程独立运行，通过 HTTP 接收管理请求，经 NATS 转发到 game 节点执行。

### Web 控制台

Vue 3 + Naive UI 单页应用由 GM 进程同源托管（构建产物嵌入 `internal/gmapp/ui`）。

| 环境 | 地址 | 默认账号 |
|------|------|----------|
| 本地 `scripts/start.ps1` | [http://127.0.0.1:9080/](http://127.0.0.1:9080/) | `admin` / `admin123` |
| Docker 预发布 | [http://127.0.0.1:19080/](http://127.0.0.1:19080/) | `admin` / `admin123` |

空表时用环境变量 `GM_BOOTSTRAP_USER` / `GM_BOOTSTRAP_PASSWORD` 种子管理员（脚本与 Docker 默认即上表）。**生产必须改掉默认密码。** 登录后可查账号/角色/背包、发道具、扣道具、封号、禁言、踢下线、看在线、发公告、调游戏时间、强制维护、配表热更、查操作记录；管理员可开运营号。源码在 `web/gm-console/`。`scripts/start.ps1 -Build` 会先 `npm run build`；Docker 镜像构建含 Node 阶段。本地热更新：`cd web/gm-console && npm install && npm run dev`（把 `/gm` 代理到本机 `:9080`）。

浏览器登录后使用 HttpOnly Cookie。`GET /gm/health` 与登录接口免鉴权。支持脚本调用的接口可单独使用 `X-GM-Token` 或 `Authorization: Bearer`，权限依接口而定。服务端确定操作者，不信任 `X-GM-Operator`。下方其他模块的令牌示例不能用于发信。

### GM 邮件管理 V1

登录控制台后打开「邮件管理」`/mail`。具名 `operator` 可查邮件、查领取、跟踪任务和核对角色后单发。`admin` 还可手输「确认全服发送」创建全服任务，或排障后恢复暂停任务。全服包含离线角色，发出不可撤回。

- 使用登录会话先取 `GET /gm/mail/context`。单发、全服、恢复均须带 `X-GM-Mail-User-Id`、`X-GM-Mail-Route`、`X-GM-Mail-Target`，分别取预览时的 userId、remoteSubject、targetId。请求号为 `<targetId>:<UUID>`。邮件接口拒绝混带 Cookie 和令牌，共享令牌只可 `GET /gm/mail/job?jobId=…` 查状态与计数。
- 结果不明时留存原号，同人同目标核对后按原参数重试。恢复后重新查任务。切换版本前暂停邮件写入，旧未决单先人工对账，不得换号或跨库重发。
- 详见[接口与示例](docs/plans/2026-12-14-mail.md#82-运营接口)及[操作与验收边界](docs/plans/2026-12-14-mail.md#十四gm-控制台-v1)。`ltmail` 仅供隔离压测，改用 `-gm-admin-file` 指定专用私有配置，见[邮箱设计](docs/plans/2026-12-14-mail.md)附录 A。

### 配置热更

```powershell
# 全量重载所有配表
curl.exe -X POST http://127.0.0.1:9080/gm/config/reload `
  -H "Content-Type: application/json" `
  -H "X-GM-Token: dev-gm-token" `
  -d '{"tableName":""}'

# 按表名重载特定表（如 item）
curl.exe -X POST http://127.0.0.1:9080/gm/config/reload `
  -H "Content-Type: application/json" `
  -H "X-GM-Token: dev-gm-token" `
  -d '{"tableName":"item"}'
```

响应示例：

```json
{"code":0,"message":"ok","version":"1640000000","tables":1}
```

前提：`configs/mmo-cluster.json` 中 `gameconfig.allow_reload` 设为 `true`。

### 查询 / 发奖 / 踢人 / 管控

```powershell
curl.exe -G http://127.0.0.1:9080/gm/account -H "X-GM-Token: dev-gm-token" --data-urlencode "nickname=alice"
curl.exe -G http://127.0.0.1:9080/gm/player -H "X-GM-Token: dev-gm-token" --data-urlencode "playerId=1"
curl.exe -G http://127.0.0.1:9080/gm/bag -H "X-GM-Token: dev-gm-token" -d "playerId=1" -d "bagType=2"
curl.exe -G http://127.0.0.1:9080/gm/config/catalog -H "X-GM-Token: dev-gm-token"

curl.exe -X POST http://127.0.0.1:9080/gm/bag/grant `
  -H "Content-Type: application/json" -H "X-GM-Token: dev-gm-token" `
  -d '{"playerId":1,"itemId":1001,"count":2}'

curl.exe -X POST http://127.0.0.1:9080/gm/bag/deduct `
  -H "Content-Type: application/json" -H "X-GM-Token: dev-gm-token" `
  -d '{"playerId":1,"itemId":1001,"count":1}'

curl.exe -X POST http://127.0.0.1:9080/gm/player/kick `
  -H "Content-Type: application/json" -H "X-GM-Token: dev-gm-token" `
  -d '{"uid":100}'

curl.exe -X POST http://127.0.0.1:9080/gm/account/ban `
  -H "Content-Type: application/json" -H "X-GM-Token: dev-gm-token" `
  -d '{"uid":100,"reason":"cheat","durationSeconds":3600}'

curl.exe -X POST http://127.0.0.1:9080/gm/account/unban `
  -H "Content-Type: application/json" -H "X-GM-Token: dev-gm-token" `
  -d '{"uid":100}'

curl.exe -X POST http://127.0.0.1:9080/gm/account/mute `
  -H "Content-Type: application/json" -H "X-GM-Token: dev-gm-token" `
  -d '{"uid":100,"reason":"spam","durationSeconds":600}'

curl.exe -X POST http://127.0.0.1:9080/gm/account/unmute `
  -H "Content-Type: application/json" -H "X-GM-Token: dev-gm-token" `
  -d '{"uid":100}'

curl.exe -G http://127.0.0.1:9080/gm/world/online -H "X-GM-Token: dev-gm-token"
curl.exe -X POST http://127.0.0.1:9080/gm/notice `
  -H "Content-Type: application/json" -H "X-GM-Token: dev-gm-token" `
  -d '{"sceneId":0,"text":"维护预告"}'

curl.exe -G http://127.0.0.1:9080/gm/time -H "X-GM-Token: dev-gm-token"
curl.exe -X POST http://127.0.0.1:9080/gm/time `
  -H "Content-Type: application/json" -H "X-GM-Token: dev-gm-token" `
  -d '{"biasSeconds":3600}'

curl.exe -G http://127.0.0.1:9080/gm/maintenance -H "X-GM-Token: dev-gm-token"
curl.exe -X POST http://127.0.0.1:9080/gm/maintenance `
  -H "Content-Type: application/json" -H "X-GM-Token: dev-gm-token" `
  -d '{"enabled":true,"reason":"patch"}'
```

Docker 预发布 GM 端口为 `19080`。发奖/扣道具不要求玩家在线；已进场则会 Push `onBagChange`。踢人只断连接；封号后无法签发或刷新 token（`40033`）并吊销该 uid 已签发 token。禁言后发聊天返回 `40034`。维护中登录/鉴权/刷新返回 `40035` 并踢全连接。公告 Push `onNotice`。调时间写入 Redis 并热更新 game 与 profile 里每一个登录节点。

### 通信链路

```
HTTP /gm/*  →  gm 进程（鉴权）  →  NATS Request (ClusterPacket)
  →  game 节点 ActorGM.{config|account|player|bag|world|time|mail}  →  NATS Response
  →  gm 进程  →  JSON 返回
```

GM 通过 `cherry-{prefix}.remote.game.{gameNodeID}` subject 向 game 节点发送 Cherry `ClusterPacket`。邮件管理统一调用 `gm.mail` 的 `manageV1` 方法。调时间额外请求 `cherry-{prefix}.remote.login.{loginNodeID}`（`{login}.session.setGameTime`）。运营发奖/扣道具走 persistence，不经过玩家 `game.bag.add`。

## 客户端协议（Pomelo + Protobuf）

- 包体：**Protobuf 二进制**（各节点 `SetSerializer(NewProtobuf())`）
- 路由：`nodeType.handlerName.method`
- 与旧 JSON 客户端 **不兼容**

`.proto`：`internal/protocolpb/proto/`（`common`、`auth`、`player`、`scene`、`chat`、`bag`、`gm`）  
Go 类型入口：`internal/protocol/types.go`（别名至 `internal/protocolpb/gen`）

### 网关鉴权


| 步骤       | Route                    | 请求                    | 响应                     |
| -------- | ------------------------ | --------------------- | ---------------------- |
| 签发 Token | `gate.user.issueToken`   | `IssueTokenRequest`   | `IssueTokenResponse`   |
| Token 登录 | `gate.user.login`        | `TokenLoginRequest`   | `TokenLoginResponse`   |
| 刷新 Token | `gate.user.refreshToken` | `RefreshTokenRequest` | `RefreshTokenResponse` |
| 登出       | `gate.user.logout`       | `LogoutRequest`       | `LogoutResponse`       |


说明：

- `issueToken`：`nickname`、`password`、`deviceId` 必填；`clientIp` 由网关注入；失败按「帐号+IP」限流（默认 5 次 / 5 分钟窗口，封禁 10 分钟，见 `redis.login_fail_`*）
- `login`：`accessToken`（或兼容字段 `token`）、`serverId`、`deviceId`
- `refreshToken`：单次使用，刷新后旧 refresh 立即失效；重放返回业务码 `40013`
- 会话策略 `auth.session_policy`：`kick_old`（默认）| `coexist` | `device_limit`（配合 `auth.max_devices_per_uid`）

未绑定 Uid 时仅允许 `issueToken` / `login` / `refreshToken`；其它路由需先登录。

### 游戏玩法


| 步骤   | Route                   | 请求                                         | 响应 / Push                                        |
| ---- | ----------------------- | ------------------------------------------ | ------------------------------------------------ |
| 查角   | `game.player.select`    | `google.protobuf.Empty`                    | `PlayerSelectResponse`                           |
| 创角   | `game.player.create`    | `PlayerCreateRequest`                      | `PlayerCreateResponse`                           |
| 进场   | `game.player.enter`     | `EnterGameRequest`                         | `EnterGameResponse`                              |
| 移动   | `game.player.move`      | `MoveRequest`                              | `Empty`；同场景 AOI 内 Push `onMove`（`MoveBroadcast`） |
| 聊天   | `game.chat.send`        | `ChatSendRequest`                          | `Empty`；同场景 Push `onChat`（`ChatBroadcast`）       |
| 放技能 | `game.combat.cast`      | `CombatCastRequest`（`skillId`，点名再填 `targetUid`） | `Empty`；下一心跳 AOI 内 Push `onCombatFrame`（每人每拍一条） |
| 地图列表 | `game.player.scenes` | `google.protobuf.Empty` | `SceneListResponse`（每张图的分线人数） |
| 切图 | `game.player.switchScene` | `SceneSwitchRequest`（`sceneId`） | `SceneSwitchResponse`；新旧线 AOI 内 Push `onScenePresence` |
| 公告   | `POST /gm/notice`       | JSON `{sceneId,text}`                      | 在线 Push `onNotice`（`GmNoticePush`）               |
| 背包列表 | `game.bag.list`         | `BagListRequest`（`bagType`）              | `BagListResponse`（`BagItem` 含 `slot`/`bagType`）    |
| 背包发放 | `game.bag.add`          | `BagAddRequest`（`bagType` 可选，缺省自动路由） | `BagListResponse` + Push `onBagChange`           |
| 背包扣除 | `game.bag.remove`       | `BagRemoveRequest`（`bagType`）            | `BagListResponse` + Push `onBagChange`           |
| 背包移动 | `game.bag.move`         | `BagMoveRequest`（`bagType`/`fromSlot`/`toSlot`） | `BagListResponse` + Push `onBagChange`           |
| 背包拆分 | `game.bag.split`        | `BagSplitRequest`（`bagType`/`fromSlot`/`count`） | `BagListResponse` + Push `onBagChange`           |
| 使用道具 | `game.bag.use`          | `BagUseRequest`（`bagType`/`slot`）            | `BagListResponse` + Push `onBagChange`；治疗在后续 `onCombatFrame` |
| 穿装备 | `game.equip.wear` | `EquipWearRequest`（`bagType`/`slot`/`targetSlot`） | `EquipState`；Push `onEquip` 和 `onBagChange`。属性变化在下一拍 `onCombatFrame` |
| 脱装备 | `game.equip.unwear` | `EquipUnwearRequest`（`slotId`） | `EquipState`；背包满返回 `40022` |
| 查看穿着 | `game.equip.equips` | `google.protobuf.Empty` | `EquipState`。十二个部位，空部位道具 id 为 0 |
| 强化装备 | `game.equip.enhance` | `EquipEnhanceRequest`（`slotId`/`useProtect`） | `EquipEnhanceResponse`。只强化身上的装备。Push `onEquip`、`onBagChange`，属性变化在下一拍 |
| 创建队伍 | `game.party.create` | `google.protobuf.Empty` | `PartyState`；本队 Push `onParty` |
| 邀请入队 | `game.party.invite` | `PartyInviteRequest`（`targetUid`） | `Empty`；目标 Push `onPartyInvite`。覆盖旧邀请时先推 `inviteId=0` |
| 应答邀请 | `game.party.answer` | `PartyAnswerRequest`（`inviteId`、`accept`） | `PartyState`。拒绝或邀请作废时给应答者 Push `onPartyInvite`（`inviteId=0`） |
| 离开队伍 | `game.party.leave` | `google.protobuf.Empty` | `Empty`；离开的人 Push 空 `onParty`，留下的人 Push 新 `onParty` |
| 踢出队伍 | `game.party.kick` | `PartyKickRequest`（`memberUid`） | `Empty`；被踢的人 Push 空 `onParty`，留下的人 Push 新 `onParty` |
| 队伍状态 | `game.party.state` | `google.protobuf.Empty` | `PartyState`（没有队伍时 `partyId=0`） |
| 待领取 | `game.reward.list` | `google.protobuf.Empty` | `RewardListResponse` |
| 领取奖励 | `game.reward.take` | `RewardTakeRequest`（`claimId`） | `RewardTakeResponse`（背包）+ Push `onBagChange`。背包仍满返回 `40022`，条目还在 |
| 配置热更 | `POST /gm/config/reload` | JSON `{tableName}` | `{code,version,tables}` | 需 GM token；内部 `GmReloadRequest` |


说明：

- 演示为 **每帐号单角色**（`players.uid` 唯一）
- 未完成 `enter` 时，除 `select` / `create` / `enter` 外请求会被网关拒绝
- 移动广播带简单 **AOI 半径过滤**（默认 15，见 `internal/gameapp/world/scene.go`）
- 聊天为同场景全员广播（无 AOI 裁剪）
- 战斗须已 `enter`。玩家基础生命、攻击、防御读 `cfg_combat_const`，怪物读模板。最终属性是 `(基础 + 固定加成) × (100 + 百分比) / 100`。暴击率、暴击伤害、穿透、伤害加成、受伤减免、吸血的基础是 0，配表点数加总后再套这个公式，并限制在各自上限内。技能出手值是附加伤害加攻击乘 `factor`。暴击率掷中时再乘 `(150 + 暴击伤害) / 100`。然后减去防御乘 `(100 - 穿透) / 100`，这一步大于 0 时至少为 1。再乘 `(100 + 伤害加成) / 100` 和 `(100 - 受伤减免) / 100`，第 1 步大于 0 时结果至少为 1。出手值大于 0 时先算有效躲闪率，等于躲闪减去命中，小于 0 按 0，再做 0 到 9999 的整数掷点。小于有效躲闪率则这次伤害为 0、不暴击、不吸血，技能附带的 Buff 仍挂上。命中和躲闪都是万分比，10000 表示 100%。高出躲闪的命中不改伤害。出手值为 0 时不掷躲闪，也不掉血。吸血按最终伤害回复攻击方，记在同一拍，不超过已损失生命。持续伤害的基数是配表数值乘层数，之后走同一套暴击、穿透、加减伤和吸血，不掷躲闪。持续治疗只被来源的暴击和伤害加成放大。`effect=attr` 的 Buff 可以加生命、攻击、防御和这六项，其它未结算属性返回 `40041`。`cast` 只入队，下一心跳结算；范围技能打自身圆心内除自己外的存活单位。进场或走进 15 格时推 `onCombatSnapshot`（当前生命、上限、攻击、防御、六项最终值和 Buff），走出视野推 `onCombatGone`。同一拍先 `onMove`，再快照，再 `onCombatFrame`。帧里带拍序号、命中（含是否暴击）、Buff 变化和属性变化；这六项没变时不为它们单独发包，序号仍递增。合包超限时 `truncated`，自己的生命、属性和 Buff 放在 `self`
- `game.bag.use` 按道具 `use_buff_id` 调用 `ApplyBuff`，成功才扣 1 个。`0` 返回 `40054`。死亡不扣。禁战地图仍可使用。治疗在下一心跳，不是当场加血
- 装备在 `game.equip`。十二个部位各穿一件，左戒指和右戒指共用戒指组。穿上后固定值和百分比进入现有属性公式。新手木剑攻击 +5，基础攻击 10 时变成 15。脱掉或换下后加成消失。装备背包满了脱不下，返回 `40022`。强化只针对身上的那一件，等级跟着装备走，最高 10 级。每一级追加 `max(1, 原数值 × 等级 / 10)`。升到 1 至 7 级必成。8 级起可能失败掉 1 级，勾选保护符则这次不掉级。强化石是 `1003`，保护符是 `1004`，都在材料背包。已经 10 级返回 `40068`，没穿上返回 `40069`
- 禁手是 Buff 效果 `stun`。效果还在时放技能和喝药返回 `40055`，不入队也不进冷却。已经进下一拍的技能若结算时施法者已禁手，这一拍不造成伤害，冷却不退回。移动不拦
- 组队按账号 uid，最多 4 人。邀请 30 秒。断线后席位保留 60 秒，时限内重新进场回到原位；切图不离队。推送按 `party:online` 所在游戏节点投递
- 地图 4「世界BOSS」可战斗，每线 30 人、5 条线，出生点 `(0,0,0)`。`cfg_spawn.line=0` 会在该图每一条线刷同样的怪；荒野野狼仍只写 1 线。击杀掉血按实际扣血记账，死亡时推 `onKillSettle`。单独击杀、同队至少两人出力、伤害前三和最后一击按 `cfg_kill_reward` 发奖，背包满了进 `player_reward_claims`
- 怪物模板在 `cfg_monster`，刷在哪张图由 `cfg_spawn` 的怪物 id 决定。实例不占分线人数。附近单位带 `actorType`（0 玩家，1 怪物）和 `configId`。打到怪物时技能伤害减去防御，至少为 1；伤害为 0 时仍是 0。狼出手记在 `onCombatFrame` 里，`skill_id=0`。禁手时它不追也不打。种子是荒野 `(18,0,10)` 的野狼，会追击、按攻击距离出手，死亡后按刷怪点时间回出生点复活
- 进场忽略请求里的 `sceneId`，出生在配表主城。`max_lines >= 2` 的图才会在满员后进入下一条线。主城每线 200 人、10 条线。演武场和荒野每线 50 人、各 4 条线。切图成功会满血，并按离开的那张图的 `switch_cd_ms` 冷却。主城默认不能放技能，以地图表 `allow_combat` 为准
- 背包须已 `enter`；**多背包**：按 `bag_type` 区分，每背包槽位数由配表 `slot_count` 决定（默认 32）；同 `item_id` 优先堆叠，单格上限由配表 `max_stack` 控制，满则占空槽
- `remove`：`bySlot=true` 按槽扣减；否则按 `itemId` 从多槽合计扣减
- `add` 缺省按 `item.bag_type` 自动路由；显式指定 `bag_type`（GM）时严格校验，不符返回 `40028`
- `add` / `remove` / `move` / `split` 成功后 RPC 返回最新背包，并 Push `onBagChange`（同 `BagListResponse`）
- 运营发奖请用 GM HTTP `POST /gm/bag/grant`，不要依赖玩家 Session 上的 `game.bag.add`

### 业务错误码

定义与注释见 `internal/code/code.go`（`40001`–`40069`，`0` 为成功）：


| 码     | 常量                    | 说明           |
| ----- | --------------------- | ------------ |
| 0     | `OK`                  | 成功           |
| 40001 | `LoginFail`           | 登录/鉴权通用失败    |
| 40002 | `NotLoggedIn`         | 未登录          |
| 40003 | `EnterSceneFail`      | 进场/移动无效      |
| 40004 | `InvalidServer`       | 区服 ID 无效     |
| 40005 | `LoginRPCFail`        | 网关调用登录服失败    |
| 40006 | `PlayerDenyLogin`     | 未登录踢下线       |
| 40007 | `PlayerCreateFail`    | 创角失败         |
| 40008 | `PlayerNotFound`      | 角色不存在        |
| 40009 | `PlayerNotEntered`    | 未进场          |
| 40010 | `InvalidPassword`     | 密码错误         |
| 40011 | `AccessTokenInvalid`  | 访问令牌无效       |
| 40012 | `RefreshTokenInvalid` | 刷新令牌无效       |
| 40013 | `RefreshTokenReplay`  | 刷新令牌重放       |
| 40014 | `LoginRateLimited`    | 登录限流         |
| 40015 | `DeviceIDRequired`    | 缺少设备 ID      |
| 40016 | `DeviceLimitReached`  | 设备数达上限       |
| 40017 | `DeviceMismatch`      | 设备 ID 不一致    |
| 40018 | `BagItemInvalid`      | 物品 ID/数量非法   |
| 40019 | `BagItemNotEnough`    | 物品数量不足       |
| 40020 | `BagLoadFail`         | 背包加载失败       |
| 40021 | `BagSlotInvalid`      | 槽位非法         |
| 40022 | `BagFull`             | 背包已满         |
| 40023 | `ItemNotFound`        | 道具不在配表       |
| 40024 | `ConfigReloadDenied`  | 未开启配表 reload |
| 40025 | `ConfigReloadFail`    | 配表 reload 失败 |
| 40026 | `PlayerLimitExceeded` | 账号角色数达上限    |
| 40027 | `PlayerDeleted`       | 角色已删除        |
| 40028 | `BagTypeMismatch`     | 道具类别与目标背包不符 |
| 40029 | `GmUnauthorized`      | GM 未登录或 token/密码错误 |
| 40030 | `GmBadRequest`        | GM 查询/踢人条件缺失或互斥 |
| 40031 | `GmTargetNotFound`    | GM 目标账号或角色不存在 |
| 40032 | `GmForbidden`         | GM 非管理员访问管号等接口 |
| 40033 | `AccountBanned`       | 账号已封禁（登录/刷新/鉴权） |
| 40034 | `ChatMuted`           | 账号禁言中（发聊天） |
| 40035 | `ServerMaintenance`   | 服务器维护中（登录/刷新/鉴权） |
| 40036 | `LoginBusy`           | 签发排队已满，客户端应退避重试（建议 200ms 起指数退避、上限 2s），不要显示成登录失败 |
| 40037 | `ChatBusy`            | 聊天广播队列已满，这次没有发出去 |
| 40040 | `CombatSkillInvalid`  | 技能不存在或目标方式非法 |
| 40041 | `CombatBuffInvalid`   | Buff 不存在或效果非法 |
| 40042 | `CombatTargetInvalid` | 目标不在同场景，或点名打到自己 |
| 40043 | `CombatOutOfRange`    | 超出技能距离 |
| 40044 | `CombatCooldown`      | 技能冷却中 |
| 40045 | `CombatSelfDead`      | 自己已死亡 |
| 40046 | `CombatTargetDead`    | 目标已死亡 |
| 40050 | `SceneInvalid`        | 地图不存在、没有主城，或该图不可进入 |
| 40051 | `SceneFull`           | 地图或每一条分线都已满 |
| 40052 | `SceneCombatDisabled` | 当前地图不允许战斗，或地图已不在配表 |
| 40053 | `SceneSwitchCooldown` | 切图冷却未到 |
| 40054 | `ItemNotUsable`       | 道具不能使用（`use_buff_id` 为 0） |
| 40055 | `CombatStunned`       | 禁手中，不能出手或喝药 |
| 40060 | `PartyAlreadyIn`      | 已经在队伍里（含 60 秒断线宽限未过） |
| 40061 | `PartyNotIn`          | 不在队伍中 |
| 40062 | `PartyNotLeader`      | 不是队长 |
| 40063 | `PartyInviteInvalid`  | 邀请无效、过期、拒绝，或邀请自己 |
| 40064 | `PartyFull`           | 队伍已满（最多 4 人，宽限中的人占名额） |
| 40065 | `PartyTargetOffline`  | 邀请目标未进场，或没有在线节点 |
| 40066 | `EquipInvalid`         | 该格不是装备，或道具没有合法部位 |
| 40067 | `EquipSlotInvalid`     | 部位不存在，或不属于这件道具的部位组 |
| 40068 | `EquipLevelMax`        | 装备已经是 10 级 |
| 40069 | `EquipNotWorn`         | 没有穿在身上，不能强化 |


### 重新生成 Protobuf Go 代码

需 [Docker](https://docs.docker.com/get-docker/)：

```powershell
powershell -ExecutionPolicy Bypass -File scripts/genproto.ps1
```

## 策划配表（gameconfig）

Excel/CSV 策划数据经 [Luban](https://github.com/focus-creative-games/luban) 导出 JSON 与 Go 结构体，import 工具写入 MySQL，game 节点启动时 Load 到内存，支持运行时热更。

### 目录结构


| 路径                         | 说明                                 |
| -------------------------- | ---------------------------------- |
| `gameconfig/datas/`        | 策划 Excel/CSV 源表                    |
| `gameconfig/defines/`      | Luban schema（`__root__.xml`）       |
| `gameconfig/tools/gen.ps1` | 一键导表脚本                             |
| `gameconfig/tools/luban/`  | Luban.ClientServer                 |
| `gameconfig/gen/cfg/`      | 生成的 Go 类型（表结构体 + tables 访问器）       |
| `gameconfig/gen/data/`     | 生成的 JSON（import 输入）                |
| `gameconfig/cmd/import/`   | JSON → MySQL 导入工具                  |
| `gameconfig/pkg/schema/`   | GORM 配置表模型（`CfgVersion`、`CfgItem`） |
| `gameconfig/pkg/runtime/`  | 运行时 Load / Reload / 查询 / 内存快照      |


### 工作流

```powershell
# 1. 导表（需 .NET 6+ 与 Luban，见 gameconfig/tools/luban/README.md）
.\gameconfig\tools\gen.ps1

# 2. 导入 MySQL
go run ./gameconfig/cmd/import -profile configs/mmo-cluster.json

# 3. 启动 game 节点（启动时自动 Load）
go run ./cmd/game -profile configs/mmo-cluster.json -node 10001
```

### 演示道具


| id   | name   | max_stack |
| ---- | ------ | --------- |
| 1001 | 小型生命药水 | 99        |
| 1002 | 铜币袋    | 9999      |
| 1003 | 强化石    | 9999      |
| 1004 | 保护符    | 9999      |
| 2001 | 新手木剑   | 1         |
| 3001 | 任务信件   | 1         |


### 热更

profile 中 `gameconfig.allow_reload` 设为 `true` 后：

- 通过 GM HTTP API：`POST /gm/config/reload`（需 `X-GM-Token`）

详见 [gameconfig/README.md](gameconfig/README.md)。

## 数据与持久化


| 存储                               | 内容                                                            |
| -------------------------------- | ------------------------------------------------------------- |
| MySQL `mmo.accounts`         | 昵称、`bcrypt` 密码哈希                                              |
| MySQL `mmo.players`          | 每 Uid 一条角色                                                    |
| MySQL `mmo.inventory_items`  | 每角色 `player_id + item_id` 堆叠数量                                |
| MySQL `mmo_cfg.cfg_*`        | 策划配置表（gameconfig）。与玩家库分开，导入只写这个库                          |
| Redis                            | 帐号昵称缓存、角色/背包 protojson 缓存、access/refresh Token、登录限流、设备会话、时间偏置 |


要点：

- 写路径经 `persistence.WithinTx`：MySQL 事务提交后通过 `AfterCommit` 刷新 Redis，避免脏缓存
- 帐号缓存值格式：`uid|passwordHash`；角色缓存为 **protojson**（与 Pomelo 包体编码独立）
- Token TTL：`redis.access_ttl_seconds`（默认 900）、`redis.refresh_ttl_seconds`（默认 86400）
- 首次 `persistence.Init()` 时在玩家库 `AutoMigrate` 建玩家表。配置表在 `mmo_cfg` 上单独迁移

## 时间（gtime）

业务逻辑请使用 `[internal/gtime](internal/gtime/)`，不要直接 `time.Now()`：

- `gtime.Now()` / `gtime.UnixNow()` — 游戏时间（支持 Cherry 偏移 + Redis `{prefix}:meta:time_bias` 偏置秒）
- `gtime.RealNow()` — 真实系统时间（日志/审计）
- `gtime.ZeroHourUnix`、`IsOverDay`、`DiffDay`、`IsInDayTimeRange` 等 — 日历/刷新点工具

`persistence.Init()` 启动时会从 Redis 加载时间偏置；GM/测试可通过 `gtime.SaveBiasToRedis` 写入。

## 构建与测试

```powershell
# 全量测试
go test ./...

# 编译各节点
go build -o bin/master.exe  ./cmd/master
go build -o bin/login.exe   ./cmd/login
go build -o bin/game.exe    ./cmd/game
go build -o bin/gateway.exe ./cmd/gateway
go build -o bin/gm.exe      ./cmd/gm

# 编译配表导入工具
go build -o bin/import-config.exe ./gameconfig/cmd/import
```

CI：`.github/workflows/go.yml`（`go test` + 五节点 `go build` + Docker 镜像构建校验）。

## 目录说明


| 路径                               | 说明                                              |
| -------------------------------- | ----------------------------------------------- |
| `cmd/master`                     | Discovery master                                |
| `cmd/gateway`                    | 网关节点                                            |
| `cmd/login`                      | 登录节点                                            |
| `cmd/game`                       | 游戏节点                                            |
| `cmd/gm`                         | **GM 管理进程（HTTP + NATS）**                        |
| `cmd/client-demo`                | Protobuf 联调冒烟客户端                                |
| `Dockerfile`                     | 多阶段构建应用镜像（六二进制）                                 |
| `docker-compose.yml`             | 本地预发布栈编排                                        |
| `configs/mmo-cluster.json`       | 本机开发集群配置                                        |
| `configs/mmo-docker.json`        | Docker Compose 容器内配置                            |
| `scripts/start.ps1` / `stop.ps1` | 五节点启停（Windows 本机）                               |
| `scripts/cicd.ps1`               | 本地 Docker CI/CD 流水线                             |
| `scripts/docker-smoke.ps1`       | Compose 栈冒烟检查                                   |
| `scripts/genproto.ps1`           | 生成 `internal/protocolpb/gen`                    |
| `internal/masterapp`             | Master 节点（集群发现）                                 |
| `internal/gatewayapp`            | 网关：连接 Agent、鉴权、集群转发                             |
| `internal/loginapp`              | 登录：Token 签发与校验 Actor                            |
| `internal/gameapp`               | 游戏：玩家、聊天、背包、场景世界、GM Actor                       |
| `internal/gmapp`                 | **GM 进程：HTTP 路由 + NATS 通信 + 嵌入 Web 控制台**     |
| `web/gm-console`                 | GM 控制台前端（Vue 3 + Naive UI → `internal/gmapp/ui`） |
| `internal/persistence`           | GORM + Redis + 全局事务与缓存                          |
| `internal/protocol`              | 协议类型别名                                          |
| `internal/protocolpb`            | `.proto` 与生成的 Go 代码                             |
| `internal/code`                  | 业务错误码                                           |
| `internal/gtime`                 | 统一游戏时间与日历工具                                     |
| `gameconfig/`                    | 策划配表：Excel/CSV → Luban → JSON → MySQL → runtime |
| `cherry-framework`               | Cherry 框架源码（`go.mod replace`）                   |
| `docs/plans/`                    | 功能设计与实施顺序、待规划事项和压测记录                        |


## 配置摘录

`configs/mmo-cluster.json` 常用项：

- `cluster.nats.address` / `master_node_id`
- `node.gate[].address` → `gate-1` 为 `:10110`，`gate-2` 为 `:10111`。对外 `10100` 由 `gate_entry.listen` 转发，按当前连接数选择网关
- `mysql.dsn`（玩家库 `mmo`）、`mysql.config_dsn`（配置库 `mmo_cfg`）。`mysql.max_open_conns` 给登录服，`mysql.game_max_open_conns` 给游戏服和 GM
- `auth.session_policy`（`kick_old` / `coexist` / `device_limit`）、`auth.max_devices_per_uid`
- `redis.`*（TTL、限流、`key_prefix`）
- `gameconfig.allow_reload`（是否允许热更）、`gameconfig.import_data_dir`
- `bag.offline_unload_seconds`（断线后背包内存保留秒数，默认 300）

## 功能计划与进度

见[功能计划与待规划事项](docs/plans/README.md)。每项功能用一份完整设计文档记录方案、验收标准与实施顺序，评审通过后再实施。
