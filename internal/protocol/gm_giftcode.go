package protocol

import pb "github.com/example/mmo-server/internal/protocolpb/gen"

// GM 礼包码管理协议仅用于内部 RPC，不注册为玩家入口。
type (
	GmGiftCodeItem              = pb.GmGiftCodeItem
	GmGiftCodeCreateRequest     = pb.GmGiftCodeCreateRequest
	GmGiftCodeCreated           = pb.GmGiftCodeCreated
	GmGiftCodeCreateResponse    = pb.GmGiftCodeCreateResponse
	GmGiftCodeBatchView         = pb.GmGiftCodeBatchView
	GmGiftCodeBatchListRequest  = pb.GmGiftCodeBatchListRequest
	GmGiftCodeBatchListResponse = pb.GmGiftCodeBatchListResponse
	GmGiftCodeView              = pb.GmGiftCodeView
	GmGiftCodeListRequest       = pb.GmGiftCodeListRequest
	GmGiftCodeListResponse      = pb.GmGiftCodeListResponse
	GmGiftCodeExportRequest     = pb.GmGiftCodeExportRequest
	GmGiftCodeExportItem        = pb.GmGiftCodeExportItem
	GmGiftCodeExportResponse    = pb.GmGiftCodeExportResponse
	GmGiftCodeDisableRequest    = pb.GmGiftCodeDisableRequest
	GmGiftCodeDisableResponse   = pb.GmGiftCodeDisableResponse
)
