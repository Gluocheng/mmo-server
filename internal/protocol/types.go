package protocol

import (
	pb "github.com/example/mmo-server/internal/protocolpb/gen"
	"google.golang.org/protobuf/types/known/emptypb"
)

// 以下为生成类型别名，业务仍从 internal/protocol 引用，便于与架构约定对齐。

type (
	MailItem              = pb.MailItem
	MailInfo              = pb.MailInfo
	MailListRequest       = pb.MailListRequest
	MailListResponse      = pb.MailListResponse
	MailRequest           = pb.MailRequest
	MailSummary           = pb.MailSummary
	MailTakeInternal      = pb.MailTakeInternal
	MailBatchInternal     = pb.MailBatchInternal
	MailTakeResult        = pb.MailTakeResult
	MailBatchResponse     = pb.MailBatchResponse
	MailDeleteResponse    = pb.MailDeleteResponse
	StringKeyValue        = pb.StringKeyValue
	CodeOnly              = pb.CodeOnly
	EnterGameRequest      = pb.EnterGameRequest
	EnterGameResponse     = pb.EnterGameResponse
	SceneActor            = pb.SceneActor
	SceneSwitchRequest    = pb.SceneSwitchRequest
	SceneSwitchResponse   = pb.SceneSwitchResponse
	ScenePresence         = pb.ScenePresence
	SceneListResponse     = pb.SceneListResponse
	SceneInfo             = pb.SceneInfo
	SceneLineCount        = pb.SceneLineCount
	MoveRequest           = pb.MoveRequest
	MoveBroadcast         = pb.MoveBroadcast
	AOIBatch              = pb.AOIBatch
	PlayerInfo            = pb.PlayerInfo
	PlayerSelectResponse  = pb.PlayerSelectResponse
	PlayerCreateRequest   = pb.PlayerCreateRequest
	PlayerCreateResponse  = pb.PlayerCreateResponse
	PlayerDeleteRequest   = pb.PlayerDeleteRequest
	IssueTokenRequest     = pb.IssueTokenRequest
	IssueTokenResponse    = pb.IssueTokenResponse
	TokenLoginRequest     = pb.TokenLoginRequest
	TokenLoginResponse    = pb.TokenLoginResponse
	LogoutRequest         = pb.LogoutRequest
	LogoutResponse        = pb.LogoutResponse
	RefreshTokenRequest   = pb.RefreshTokenRequest
	RefreshTokenResponse  = pb.RefreshTokenResponse
	ChatSendRequest       = pb.ChatSendRequest
	ChatBroadcast         = pb.ChatBroadcast
	BagItem               = pb.BagItem
	BagListResponse       = pb.BagListResponse
	BagListRequest        = pb.BagListRequest
	BagLoadRequest        = pb.BagLoadRequest
	BagAddRequest         = pb.BagAddRequest
	BagRemoveRequest      = pb.BagRemoveRequest
	BagMoveRequest        = pb.BagMoveRequest
	BagSplitRequest       = pb.BagSplitRequest
	BagUseRequest         = pb.BagUseRequest
	GmReloadRequest       = pb.GmReloadRequest
	GmReloadResponse      = pb.GmReloadResponse
	GmAccountQueryRequest = pb.GmAccountQueryRequest
	GmAccountView         = pb.GmAccountView
	GmPlayerQueryRequest  = pb.GmPlayerQueryRequest
	GmPlayerRecord        = pb.GmPlayerRecord
	GmPlayerQueryResponse = pb.GmPlayerQueryResponse
	GmBagQueryRequest     = pb.GmBagQueryRequest
	GmGrantRequest        = pb.GmGrantRequest
	GmGrantResponse       = pb.GmGrantResponse
	GmKickRequest         = pb.GmKickRequest
	GmKickResponse        = pb.GmKickResponse
	GmDeductRequest       = pb.GmDeductRequest
	GmBanRequest          = pb.GmBanRequest
	GmBanResponse         = pb.GmBanResponse
	GmMuteResponse        = pb.GmMuteResponse
	GmMaintenanceRequest  = pb.GmMaintenanceRequest
	GmMaintenanceResponse = pb.GmMaintenanceResponse
	GmKickAllRequest      = pb.GmKickAllRequest
	GmKickAllResponse     = pb.GmKickAllResponse
	GmOnlineRequest       = pb.GmOnlineRequest
	GmOnlinePlayer        = pb.GmOnlinePlayer
	GmOnlineResponse      = pb.GmOnlineResponse
	GmNoticeRequest       = pb.GmNoticeRequest
	GmNoticeResponse      = pb.GmNoticeResponse
	GmNoticePush          = pb.GmNoticePush
	GmTimeSetRequest      = pb.GmTimeSetRequest
	GmTimeGetResponse     = pb.GmTimeGetResponse
	CombatCastRequest     = pb.CombatCastRequest
	CombatHit             = pb.CombatHit
	CombatFrame           = pb.CombatFrame
	CombatBuff            = pb.CombatBuff
	CombatSnapshot        = pb.CombatSnapshot
	CombatBuffChange      = pb.CombatBuffChange
	CombatStat            = pb.CombatStat
	CombatSelf            = pb.CombatSelf
	CombatGone            = pb.CombatGone
	PartyInviteRequest    = pb.PartyInviteRequest
	PartyAnswerRequest    = pb.PartyAnswerRequest
	PartyKickRequest      = pb.PartyKickRequest
	PartyState            = pb.PartyState
	PartyInvite           = pb.PartyInvite
	PartyDeliver          = pb.PartyDeliver
	KillRewardItem        = pb.KillRewardItem
	KillSettle            = pb.KillSettle
	RewardClaim           = pb.RewardClaim
	RewardListResponse    = pb.RewardListResponse
	RewardTakeRequest     = pb.RewardTakeRequest
	RewardTakeResponse    = pb.RewardTakeResponse
	RewardDeliverRequest  = pb.RewardDeliverRequest
	RewardDeliverResponse = pb.RewardDeliverResponse
	RewardClaimRequest    = pb.RewardClaimRequest
	RewardClaimResponse   = pb.RewardClaimResponse
	EquipAttr             = pb.EquipAttr
	EquipSlotState        = pb.EquipSlotState
	EquipState            = pb.EquipState
	EquipWearRequest      = pb.EquipWearRequest
	EquipUnwearRequest    = pb.EquipUnwearRequest
	EquipEnhanceRequest   = pb.EquipEnhanceRequest
	EquipEnhanceResponse  = pb.EquipEnhanceResponse
	EquipEnhanceApply     = pb.EquipEnhanceApply
	EquipEnhanceResult    = pb.EquipEnhanceResult
	EquipApply            = pb.EquipApply
	EquipApplyResult      = pb.EquipApplyResult
	EquipStateRequest     = pb.EquipStateRequest
)

// None 表示无请求体（如 select），与 google.protobuf.Empty 兼容。
type None = emptypb.Empty
