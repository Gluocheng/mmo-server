package protocol

import pb "github.com/example/mmo-server/internal/protocolpb/gen"

// 活动开关仅供 GM 与游戏服内部通信，单项读取直接返回视图。
type (
	GmOpsSwitchView         = pb.GmOpsSwitchView
	GmOpsSwitchListRequest  = pb.GmOpsSwitchListRequest
	GmOpsSwitchListResponse = pb.GmOpsSwitchListResponse
	GmOpsSwitchGetRequest   = pb.GmOpsSwitchGetRequest
	GmOpsSwitchSetRequest   = pb.GmOpsSwitchSetRequest
	GmOpsSwitchSetResponse  = pb.GmOpsSwitchSetResponse
)
