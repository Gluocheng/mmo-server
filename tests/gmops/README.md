# GM 运营工具 V1.0 隔离验收

在仓库根目录和已清除外部凭据、代理、测试开关的环境中运行。Go 工具链、模块以及 [dbmigrate](../dbmigrate/README.md) 使用的 MySQL 8.0 与 NATS 镜像须预先在本机可用。所有命令均不接受 URL、DSN、profile、凭据或自选测试名。

```powershell
go test -mod=readonly -count=1 ./tests/gmops
go run -mod=readonly ./tests/gmops fixtures
go run -mod=readonly ./tests/gmops sqlite
go run -mod=readonly ./tests/gmops mysql
go run -mod=readonly ./tests/gmops sessions
go run -mod=readonly ./tests/gmops gameplay
go run -mod=readonly ./tests/gmops full
go run -mod=readonly ./tests/gmops browser
```

- 普通单测仅验证参数、环境白名单和事件判定。专用命令用 Go overlay 在本次构建加入 `testdata`，不会把测试钩子写到产品或其他测试包。
- `fixtures` 跑正式迁移、配表导入、master、login、单 game 和两个 gateway，分别经真实 WS 检查 kick_old 和 device_limit。此项不启动 GM，不代表新设备接口通过。
- `sqlite` 使用进程内 SQLite 检查权限模板、真实事务内复核、回执唯一约束与审计回滚。
- `mysql` 检查 000002 新库、000001 升级、开发建表与 SQL/清单一致性、唯一键和种子。启动含 GM 的节点，在独立库用触发器分别拒绝改名的审计和回执 INSERT，用日志、行集、同单重试与异参冲突检查事务边界。
- `sessions` 专项只启动一个 login，要求 storage、nodes、gm 三个前置项和下面的 10 个会话用例全部通过。它与 `full` 共用这些用例和必跑清单。可单独复测，无需先跑邮件或前端。
- `gameplay` 用一个 login 和两个 gateway，只复测 OPS-01～03、10、11。三个前置项和九个业务子项均须通过。它与 `full` 使用同一份业务用例、临时 profile 和必跑清单。
- `full` 启动 master、两个 login、一个 game、两个 gateway 和 GM。真实 HTTP、WS、NATS、独立数据库会话与 Redis 记录相互核对。合计 50 个必跑子项。先跑原邮件和旧接口，再执行背包、礼包和开关，最后测试管理员并发保护。
- `browser` 通过 overlay 加载 `testdata/browser.go`，要求 `TestOpsBrowser` 的 confirm、errors、devices、permissions 子项全部通过。使用已安装的 Node、playwright-core、Chromium 与前端依赖，临时快照构建控制台，拦截所有 HTTP 和 WS。4 组 34 项仅验收页面与模拟接口的交互。Node 使用仓库外已核验的空临时目录和脚本绝对路径，Windows 系统盘符从 SystemRoot 推导。缺文件、离线环境、必跑事件或出现未展开的系统盘缓存目录均失败。

## sessions 专项

| 验收项 | 独立观测 |
|---|---|
| OPS-07 / allReset、allRevoke | 在同一 device_limit 网关为目标账号建立两台设备，并保留另一账号的第三条连接。补偿场景先用旧连接触发 pending，再用新密码建连。重置或原号补偿须同时关闭两条目标 WS、清理设备和令牌，无关账号原 SID 仍能查角。 |
| OPS-07 / revokeAudit | 在本轮库拒绝显式补偿审计 INSERT，确认 game 实际发起对应语句。要求 503/40090，原回执仍为 pending，审计行集、账号缓存、三对令牌及其索引不变，三条现有 WS 仍能查角。 |
| OPS-09 / sameUID、otherUID | 在同一 SID 上用另一设备或账号再次登录。成功切换须清掉原 Hash、查询索引、设备限额，明确拒绝则只能保留原绑定。关闭后两组绑定均须消失。 |
| OPS-12 / version、roundTrip、permissionsOnly | 核对正式迁移的 session_version。旧 Cookie 在 admin 降级再改回期间保持静默，改回后仍须失效，重新登录才恢复访问。仅增删角色权限时版本不变，原 Cookie 下一请求立即体现变化。 |
| OPS-12 / createReason、passwordReason | 后台新建用户、改密时把新密码夹在原因中。要求 400/40030、账号行集不变、脱敏拒绝审计，HTTP、审计和进程输出不得出现明文。 |

## gameplay 专项

| 必跑项 | 核验内容 |
|---|---|
| OPS-01 / preview | 实际预览与确认，核对槽位变化、身份或目标失效后的拒绝和无副作用 |
| OPS-02 / actor | 真 WS 脏包、预览刷盘、邮件待核对时拒绝、离线角色装备换槽后首次进场 |
| OPS-03 / replay | 行锁及本轮 Redis DEL 屏障下的并发双击、提交后 HTTP 断开及 Actor 超时，核对重试、审计、回执和后续玩家操作 |
| OPS-10 / gift、collision | 分开验证 manage 和 export，检查原始驼峰字段、十进制字符串 ID、分页掩码、显式零库存计数、停用和明码泄漏。在本轮库用触发器制造首次唯一码冲突并核实重试 |
| OPS-10 / redeem | 真创建码、满包兑换、投递事务失败回滚、原单重试与异参、邮件唯一、重连腾格及领取防重 |
| OPS-10 / invalid、stock | 独立预置未兑库存。通过真实 WS 验证归属、过期、配置失效、限流，以及 100 个 UID 抢最后一次库存。先核实路由返回指定业务码，未收到响应直接失败。并发须观察到至少两个 game 数据库连接在等待库存行，最终只有一封奖励邮件 |
| OPS-11 / switch | GM、game 的临时 profile 登记同一随机键。用 NATS 和行锁核对同版本竞争，真实游戏时间偏置跨越起止时间，用独立连接及 game 查询日志验证直读 |

`gameplay` 不执行 `sessions`，不能代替 `full`。礼包码创建与兑换缺一不可。独立库存仅供反例和并发准备，真实兑换流水、邮件及附件均由 game 写入。路由未注册、HTTP 返回非业务响应或 WS 超时时均保留失败。

## full 其余复测范围

| 验收项 | 现场证据 |
|---|---|
| OPS-04 | 改名回执与审计故障，核对真实 INSERT、角色及审计行集，原单重试和重放 |
| OPS-05 | 占用、同名、空原因、字符边界和最大 int64，在线踢线后 WS 重选、进场及重放 |
| OPS-06 | WS 软删和重占名、上限、封禁前后登录拒绝，核对原主键、创建时间和背包、装备、邮件、奖励 |
| OPS-07 | 只阻断指定 UID 的令牌索引，验证 503/40089、旧令牌键存在但鉴权失败、双 login 使用同一缓存、原单补偿以及重放不影响新令牌 |
| OPS-08、09 | 失效及混带身份、依赖故障与恢复，两种网关策略的真实设备记录、分页和动态 IP 权限 |
| OPS-12 | 逐项核对七个目标写权限、只读及导出拒绝、真实管理接口、游戏服事务复核、管理审计回滚。独立连接锁住本轮 admin 行，在 MySQL 观测两个管理事务同时等待后释放 |
| OPS-13 | GM 单发和重放、玩家 WS 收取和领取、暂停任务恢复、全服名单与进度、机器令牌可见性。对 admin、operator、令牌、自定义角色逐一跑旧接口读写和审计 |

OPS-13 只验证这里列出的邮件链路。邮件专门作业和前端控制台回归需另行执行。

fixtures、mysql、sessions、gameplay、full 每轮新建 tmpfs MySQL、无卷 NATS 容器和进程内 miniredis。凭据、库名、服务标识和回环端口独立生成。节点读取本轮临时配置，HTTP 禁代理和跳转。Redis 故障仅在本进程按键注入，表故障和触发器仅影响当轮临时库。用例结束按进程句柄和容器归属清理。

以命令退出码和完整必跑事件为准。只有指定包、套件、分组及每个子项均启动并通过才会成功。空跑、文本 PASS、重复、跳过、未完成、缺项、清理错误和任何子进程失败都会阻断验收。
