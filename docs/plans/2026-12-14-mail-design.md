# 游戏内邮箱 V1

## 使用范围

支持 GM、系统、活动向单个角色或全服角色发信。击杀奖励放不下时，整份奖励转入个人邮箱。玩家之间不能发信。GM 使用 HTTP 接口，当前版本只交付服务端。

## 玩家协议

进场后使用 `game.mail.` 前缀。角色 ID 取自会话。所有玩家操作使用收件编号 `player_mail_id`，对应 `MailInfo.id`。时间为 Unix 毫秒，0 表示未发生或永久。协议见 [mail.proto](../../internal/protocolpb/proto/mail.proto)。

| 方法 | 请求 | 响应和规则 |
|---|---|---|
| list | MailListRequest | MailListResponse。首次传零，下一页使用上页最后一封的 delivered_at 和 id 作为 before_time 和 before_id。每页默认 20 封，含附件，省略正文 |
| detail | MailRequest | MailInfo。首次打开标记已读 |
| summary | None | MailSummary。unread 为未读数，pending 为有未领附件的邮件数。重连后主动查询 |
| take | MailRequest | MailTakeResult。成功同时标记已读并返回背包快照 |
| takeAll | MailRequest | MailBatchResponse。从 id=0 开始，按收件编号升序每次最多 50 封。逐封检查 results.code，失败保留。has_more 为真时传本批最后一个结果的 id 继续，重试失败项时从零开始 |
| delete | MailRequest | MailDeleteResponse。拒绝删除待领附件 |
| deleteAll | None | MailDeleteResponse。每批最多删除 100 封已读且没有待领附件的邮件 |

在线新信推送 `onMailNew`，包含编号、类型、发件人和标题。角标更新使用 `onMailChange`，附件入包后使用 `onBagChange`。推送仅作提示，断线或超时后以查询为准。

40070 参数或附件无效，40071 不存在或不属于当前角色，40072 已过期，40073 已领取，40074 有待领附件，40075 业务号冲突，40076 操作失败。背包已满沿用 40022。

## 运营接口

使用现有 GM 身份认证。发送请求的操作人由服务端注入。发送结果写入 GM 操作日志，领取凭证在领取事务内写入。参见 [gm_mail.proto](../../internal/protocolpb/proto/gm_mail.proto)。

| 方法与路径 | 参数 |
|---|---|
| POST /gm/mail/send | 必填 requestId、playerId、title、content。可选 sender、days、items。返回 mailId、playerMailId |
| POST /gm/mail/send-all | 省略 playerId。返回 mailId、jobId，收到任务号后继续查询 |
| GET /gm/mail/job | jobId。核对 status=completed、success=total、failed=0，失败时检查 retries 和 lastError |
| GET /gm/mail/list | 可选 playerId。默认按共享邮件分页，包含历史投递 |
| GET /gm/mail/claims | 必填 playerId。返回领取时的附件快照 |

列表和流水使用 page、pageSize，默认 1 和 20，每页上限 100。GM 查询时间使用 Unix 秒。个人投递示例：

```json
{"requestId":"event-42-player-123","playerId":"123","sender":"系统","title":"活动奖励","content":"感谢参与活动","days":30,"items":[{"itemId":1002,"count":3}]}
```

同一来源的个人与全服发送共用业务号。重试必须复用原请求，调整内容或收件人需换号。标题最多 64 字，正文最多 2000 字，同种道具合并，最多 10 种。每封附件必须一次全部放入背包，运营发放大量不可堆叠道具时应拆信。服务端系统和活动使用 `persistence.SendSystemMail`，来源为 `system` 或 `activity`，个人通知回调在事务提交后执行。

## 数据与发布

- 全服发信创建任务时保存未删除角色快照，包含离线角色。每批最多 500 人，收件记录、进度、消费名单一起提交。游戏服重启后继续处理。失败批次约 5 秒后重试。
- 领取由背包 Actor 串行处理，在副本上模拟全部附件。背包和装备脏数据、邮件状态、唯一领取流水在同一事务中提交，提交后替换内存。提交结果未知时先核对凭证。
- 两份节点配置的 `mail` 段控制有效期和批量上限。普通邮件默认 30 天，击杀奖励未领取永久有效，领取后默认保留 7 天。到期立即不可见且不可领，定时任务默认每 10 分钟软删除 500 条。保留历史收件凭证和流水，长期运行需评估归档容量。
- 发布前备份玩家库，停止旧版写入。启动时自动建表，game 开放路由前每批迁移并核对 200 条 `player_reward_claims`。保留旧表和旧编号，迁移可重跑。旧 `game.reward.list/take` 与邮箱共用领取状态，只能访问奖励类邮件。新发的奖励在旧协议中使用收件编号加 2⁵²。
- 上线后旧表不会同步新领取状态。回退前必须先停写并核对领取流水和新发奖励，直接启动旧程序可能重复发奖。

## 服务端复测

只在独立测试库中执行。使用双网关入口及 GM HTTP 地址，容器内默认地址为 `gate-entry:10100` 和 `http://gm:9080`。可用 `-addr`、`-gm` 和 `-token` 指定。程序会创建角色和发放真实道具。

1. 从空库按序执行 `go run ./cmd/ltmail -case=25`、`-case=26`、`-case=27`。复用 200 个压测角色。
2. LT-28 前补齐到 10,000 个有效角色，其中 9,800 个离线。执行 `-case=28`，核对全服任务进度和数据库中该 mail_id 的记录数与不同 player_id 数。
3. LT-29 前将上述 9,800 个离线测试角色移出有效名单。执行 `-case=29`，等待 50 个任务完成后，每人领取 50 封。造数耗时单列。使用 `-seed` 可复用已准备好的标题前缀。
4. 执行 `-case=30` 和 `-case=31`，要求首个测试角色的装备包为空。再运行 `go run ./cmd/ltmail -smoke` 验证推送、阅读和删除。
5. `go test ./internal/persistence -run TestMailProcessRecovery -count=3` 使用独立 SQLite 临时文件模拟进程异常退出。每轮集群复测需重建空测试库。
