package gm

import (
	"context"

	"github.com/cherry-game/cherry/net/parser/pomelo"
	"github.com/example/mmo-server/internal/persistence"
	"github.com/example/mmo-server/internal/protocol"
)

// actorGMGiftCode 仅注册 GM 内部 RPC。玩家兑换走独立入口。
type actorGMGiftCode struct {
	pomelo.ActorBase
	route string
}

// OnInit 固定业务方法，节点路由由本机计算，禁止从请求推断目标。
func (p *actorGMGiftCode) OnInit() {
	p.route = playerOpsSubject(p)
	p.Remote().Register("create", p.create)
	p.Remote().Register("batches", p.batches)
	p.Remote().Register("codes", p.codes)
	p.Remote().Register("export", p.export)
	p.Remote().Register("disable", p.disable)
}

// create 成功提交后才返回完整码。
func (p *actorGMGiftCode) create(r *protocol.GmGiftCodeCreateRequest) (*protocol.GmGiftCodeCreateResponse, int32) {
	return persistence.GMCreateGiftCodes(context.Background(), p.route, r)
}

// batches 查询批次分页。
func (p *actorGMGiftCode) batches(r *protocol.GmGiftCodeBatchListRequest) (*protocol.GmGiftCodeBatchListResponse, int32) {
	return persistence.GMListGiftBatches(context.Background(), p.route, r)
}

// codes 只允许返回脱敏列表。
func (p *actorGMGiftCode) codes(r *protocol.GmGiftCodeListRequest) (*protocol.GmGiftCodeListResponse, int32) {
	return persistence.GMListGiftCodes(context.Background(), p.route, r)
}

// export 独立复核导出权限并审计。
func (p *actorGMGiftCode) export(r *protocol.GmGiftCodeExportRequest) (*protocol.GmGiftCodeExportResponse, int32) {
	return persistence.GMExportGiftCodes(context.Background(), p.route, r)
}

// disable 仅停用，不删除批次或历史记录。
func (p *actorGMGiftCode) disable(r *protocol.GmGiftCodeDisableRequest) (*protocol.GmGiftCodeDisableResponse, int32) {
	return persistence.GMDisableGiftBatch(context.Background(), p.route, r)
}
