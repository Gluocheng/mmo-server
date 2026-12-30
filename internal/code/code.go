package code

// 业务错误码从 40000 起，与框架码区分；0 表示成功。
const (
	OK int32 = 0 // 成功

	LoginFail           int32 = 40001 // 登录/鉴权通用失败（参数无效、持久化异常、绑定失败等）
	NotLoggedIn         int32 = 40002 // 未登录或 Session 无有效 Uid（如进场前未完成 gate 登录）
	EnterSceneFail      int32 = 40003 // 进场/移动请求无效（如 move 请求体为空）
	InvalidServer       int32 = 40004 // 区服 ID 无效（authToken 时 ServerId < 1）
	LoginRPCFail        int32 = 40005 // 网关调用登录服失败（无 login 节点或 RPC 调用异常）
	PlayerDenyLogin     int32 = 40006 // 未登录访问需登录路由，被踢下线
	PlayerCreateFail    int32 = 40007 // 创角失败（名称为空、持久化错误或角色已存在）
	PlayerNotFound      int32 = 40008 // 角色不存在或与请求 PlayerId 不匹配
	PlayerNotEntered    int32 = 40009 // 未进场（Session 无 PlayerID，无法移动等 gameplay 操作）
	InvalidPassword     int32 = 40010 // 帐号密码错误（issueToken）
	AccessTokenInvalid  int32 = 40011 // 访问令牌无效或已过期
	RefreshTokenInvalid int32 = 40012 // 刷新令牌无效或已过期
	RefreshTokenReplay  int32 = 40013 // 刷新令牌重放（已使用过的 refresh token 再次提交）
	LoginRateLimited    int32 = 40014 // 登录失败次数过多，IP/昵称被临时封禁
	DeviceIDRequired    int32 = 40015 // 缺少设备 ID（issueToken/login 必填）
	DeviceLimitReached  int32 = 40016 // 同帐号在线设备数达上限（device_limit 策略）
	DeviceMismatch      int32 = 40017 // 设备 ID 与签发令牌时不一致
	BagItemInvalid      int32 = 40018 // 物品 ID 或数量非法
	BagItemNotEnough    int32 = 40019 // 背包物品数量不足
	BagLoadFail         int32 = 40020 // 背包加载失败
	BagSlotInvalid      int32 = 40021 // 槽位非法或源槽为空
	BagFull             int32 = 40022 // 背包槽位已满
	ItemNotFound        int32 = 40023 // 道具 id 不在配置表
	ConfigReloadDenied  int32 = 40024 // 未开启配置 reload
	ConfigReloadFail    int32 = 40025 // 配置 reload 失败
	PlayerLimitExceeded int32 = 40026 // 账号角色数已达上限（create 时触发）
	PlayerDeleted       int32 = 40027 // 角色已删除（enter/delete 命中已删除角色）
	BagTypeMismatch     int32 = 40028 // 道具类别与目标背包不符
	GmUnauthorized      int32 = 40029 // GM HTTP 未登录或 token/密码错误
	GmBadRequest        int32 = 40030 // GM 查询/踢人条件缺失或互斥
	GmTargetNotFound    int32 = 40031 // GM 目标账号或角色不存在
	GmForbidden         int32 = 40032 // GM 非管理员访问管理接口
	AccountBanned       int32 = 40033 // 账号已封禁（登录/刷新/鉴权）
	ChatMuted           int32 = 40034 // 账号禁言中（发聊天）
	ServerMaintenance   int32 = 40035 // 服务器维护中（登录/刷新/鉴权）
	LoginBusy           int32 = 40036 // 签发排队已满，客户端应退避后再试
	ChatBusy            int32 = 40037 // 聊天广播队列已满，这次没有发出去
	CombatSkillInvalid  int32 = 40040 // 技能不存在或目标方式非法
	CombatBuffInvalid   int32 = 40041 // Buff 不存在或效果非法
	CombatTargetInvalid int32 = 40042 // 目标不在同场景，或点名打到自己
	CombatOutOfRange    int32 = 40043 // 超出技能距离
	CombatCooldown      int32 = 40044 // 技能冷却中
	CombatSelfDead      int32 = 40045 // 自己已死亡
	CombatTargetDead    int32 = 40046 // 目标已死亡
	SceneInvalid        int32 = 40050 // 地图不存在、没有主城，或该图不可进入
	SceneFull           int32 = 40051 // 地图或每一条分线都已满
	SceneCombatDisabled int32 = 40052 // 当前地图不允许战斗，或地图已不在配表
	SceneSwitchCooldown int32 = 40053 // 切图冷却未到
	ItemNotUsable       int32 = 40054 // 道具 use_buff_id 为 0，不能使用
	CombatStunned       int32 = 40055 // 身上有未到期的禁手，不能出手或喝药
	PartyAlreadyIn      int32 = 40060 // 自己或邀请目标已在队伍中（含断线宽限仍占名额）
	PartyNotIn          int32 = 40061 // 自己不在队伍中
	PartyNotLeader      int32 = 40062 // 不是队长，不能邀请或踢人
	PartyInviteInvalid  int32 = 40063 // 邀请无效、已处理或过期，或踢人目标不是本队成员
	PartyFull           int32 = 40064 // 接受邀请时队伍已满（4 人）
	PartyTargetOffline  int32 = 40065 // 邀请目标未进场（无 party:online）
	EquipInvalid        int32 = 40066 // 该格不是装备，或道具没有合法部位
	EquipSlotInvalid    int32 = 40067 // 部位不存在，或不属于这件道具的部位组
	EquipLevelMax       int32 = 40068 // 装备已经是 10 级
	EquipNotWorn        int32 = 40069 // 没有穿在身上，不能强化
	MailInvalid         int32 = 40070 // 参数或附件无效
	MailMissing         int32 = 40071 // 邮件不存在、已删除或归属错误
	MailExpired         int32 = 40072 // 已过期
	MailClaimed         int32 = 40073 // 已领取
	MailPending         int32 = 40074 // 附件待领取，禁止删除
	MailConflict        int32 = 40075 // 同一业务号对应不同请求
	MailFailed          int32 = 40076 // 邮件操作失败

	GmPreviewExpired           int32 = 40080 // GM 预览不存在、已过期或已使用
	GmPreviewMismatch          int32 = 40081 // GM 预览后目标或快照已变化
	GmOperationConflict        int32 = 40082 // GM 操作号同号异参或状态冲突
	GmOperationPending         int32 = 40083 // GM 操作结果待核对，禁止换号重发
	GmOperationInProgress      int32 = 40084 // GM 同一操作正在处理中
	GmGiftCodeInvalid          int32 = 40085 // 礼包码无效或格式错误
	GmGiftCodeUsed             int32 = 40086 // 礼包码已被该账号兑换
	GmGiftCodeExhausted        int32 = 40087 // 礼包码过期、停用或库存耗尽
	GmSwitchVersionConflict    int32 = 40088 // 活动开关版本冲突
	GmTokenRevokePending       int32 = 40089 // 密码已更新，会话吊销待重试
	GmSessionUnavailable       int32 = 40090 // GM 会话/账号存储暂时故障
)

func IsFail(c int32) bool {
	return c != OK
}
