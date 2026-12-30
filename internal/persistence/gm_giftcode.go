package persistence

import (
	"context"
	"crypto/rand"
	"encoding/base32"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/example/mmo-server/gameconfig/pkg/schema"
	"github.com/example/mmo-server/internal/code"
	"github.com/example/mmo-server/internal/gmauth"
	"github.com/example/mmo-server/internal/persistence/model"
	pb "github.com/example/mmo-server/internal/protocol"
	mailpb "github.com/example/mmo-server/internal/protocolpb/gen"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"gorm.io/gorm/logger"
)

// 业务操作用于回执和审计，权限点始终由服务端从固定操作推导。
const (
	GMGiftCreate  = "giftcode.batch.create"
	GMGiftDisable = "giftcode.batch.disable"
	GMGiftBatches = "giftcode.batch.list"
	GMGiftCodes   = "giftcode.list"
	GMGiftExport  = gmauth.PermGiftCodeExport
	giftLimit     = 10000
)

var (
	giftRequestPattern = regexp.MustCompile("^gm:[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$")
	giftEncoding       = base32.NewEncoding("0123456789ABCDEFGHJKMNPQRSTVWXYZ").WithPadding(base32.NoPadding)
	giftPattern        = regexp.MustCompile("^GC-[0-9A-HJKMNP-TV-Z]{16}$")
)

// ValidGMGiftID 仅允许小写、非零、全局操作号。
func ValidGMGiftID(id string) bool {
	return giftRequestPattern.MatchString(id) && id != "gm:00000000-0000-0000-0000-000000000000"
}

// giftReward 用确定的顺序和字段计算摘要，不使用客户端提供的编码或顺序。
type giftReward struct{ ItemID, Count int32 }
type giftPlan struct {
	Name       string
	Count, Max int32
	Start, End int64
	Items      []giftReward
}

// giftPlanFor 按种类合并，避免溢出。0 时间对应数据库 NULL，时间窗为左闭右开。
func giftPlanFor(r *pb.GmGiftCodeCreateRequest) (giftPlan, bool) {
	if r == nil {
		return giftPlan{}, false
	}
	p := giftPlan{Name: strings.TrimSpace(r.Name), Count: r.Count, Max: r.MaxRedemptions, Start: r.StartsAt, End: r.EndsAt}
	if !ValidGMGiftID(r.RequestId) || !validGMText(p.Name, 64) || p.Count < 1 || p.Count > giftLimit || p.Max < 0 ||
		p.Start < 0 || p.End < 0 || p.Start > 253402300799 || p.End > 253402300799 || p.End != 0 && p.End <= p.Start {
		return p, false
	}
	if p.Max == 0 {
		p.Max = 1
	}
	amounts := map[int32]int32{}
	for _, item := range r.Items {
		if item == nil || item.ItemId < 1 || item.Count < 1 || item.Count > math.MaxInt32-amounts[item.ItemId] {
			return p, false
		}
		amounts[item.ItemId] += item.Count
		if len(amounts) > 10 {
			return p, false
		}
	}
	for id, n := range amounts {
		p.Items = append(p.Items, giftReward{id, n})
	}
	slices.SortFunc(p.Items, func(a, b giftReward) int { return int(a.ItemID - b.ItemID) })
	return p, len(p.Items) > 0
}

// ValidGMGiftCreate 在 HTTP 转发前完成与游戏服相同的纯参数检查。
func ValidGMGiftCreate(r *pb.GmGiftCodeCreateRequest) bool {
	_, ok := giftPlanFor(r)
	return ok
}

// ValidGMGiftDisable 对停用原因只做校验和摘要绑定，不向日志写入自由文本。
func ValidGMGiftDisable(r *pb.GmGiftCodeDisableRequest) bool {
	return r != nil && r.BatchId > 0 && ValidGMGiftID(r.RequestId) && validGMText(strings.TrimSpace(r.Reason), 256)
}

// ValidGMGiftPage 约束分页大小和偏移，避免乘法溢出变成无界读取。
func ValidGMGiftPage(page, size int32) bool {
	return page > 0 && size > 0 && size <= 100 && int64(page-1)*int64(size) <= math.MaxInt32
}

// GMGiftReadTarget 由 HTTP 从本机事务获取只读请求的目标。独立导出不要求管理权限或前置上下文请求。
func GMGiftReadTarget(ctx context.Context, sess GMSession, perm string) (string, int32) {
	if perm != gmauth.PermGiftCodeExport && perm != gmauth.PermGiftCodeManage {
		return "", code.GmForbidden
	}
	return resolveOpsTarget(ctx, sess, []string{perm})
}

// RecordGMGiftRejection 只记录可核实的账号和确定拒绝，不记录请求正文、错误原文或未决结果。
func RecordGMGiftRejection(ctx context.Context, a GMOpsAccess, op string, c int32) {
	if db == nil || a.Token || a.UserID < 1 || a.Username == "" {
		return
	}
	switch op {
	case GMGiftCreate, GMGiftDisable, GMGiftExport, GMGiftBatches, GMGiftCodes:
	default:
		return
	}
	switch c {
	case code.GmBadRequest, code.GmTargetNotFound, code.GmForbidden, code.GmOperationConflict:
	default:
		return
	}
	_ = WithinTx(ctx, func(tc context.Context) error {
		if _, err := transactionTarget(tc); err != nil {
			return errGMWriteFailed
		}
		tx := DBFromContext(tc)
		var user model.GMUser
		if tx.Select("username", "role").First(&user, a.UserID).Error != nil || user.Username != a.Username || user.Role != a.Role {
			return nil
		}
		return tx.Create(&model.GMOpLog{Operator: user.Username, Action: op + ".reject", ResultCode: c, Detail: fmt.Sprintf("userId=%d", a.UserID)}).Error
	})
}

// giftOperation 仅从内部协议取得身份。授权、业务读写及审计必须使用同一事务。
type giftOperation struct {
	*gmWrite
	version int64
	batchID int64
	count   int
}

// giftRequest 限定五个内部请求中由 HTTP 生成的身份字段。
type giftRequest interface {
	GetAccess() *pb.GmOpsAccess
	GetSessionVersion() int64
}

// newGiftOperation 区分本节点独立计算的路由和请求携带的路由。
func newGiftOperation(route, op, id string, r giftRequest) *giftOperation {
	a := r.GetAccess()
	w := newGMWrite(route, op, id, a)
	// 旧礼包请求只在顶层携带版本。新请求显式填写两处，任一处为 0 也必须一致。
	if a != nil && a.SessionVersion == nil {
		w.access.SessionVersion = r.GetSessionVersion()
	}
	return &giftOperation{gmWrite: w, version: r.GetSessionVersion()}
}

// runGift 在角色及账号共享锁内复核会话版本。事务边界只传播固定错误，防止 SQL 冲突错误携带明码。
func (o *giftOperation) runGift(ctx context.Context, work func(*gorm.DB) int32) int32 {
	if db == nil {
		return code.GmSessionUnavailable
	}
	var result int32
	prepared := false
	err := WithinTx(ctx, func(tc context.Context) error {
		target, err := transactionTarget(tc)
		if err != nil {
			return errGMWriteFailed
		}
		perm := gmauth.PermGiftCodeManage
		if o.op == GMGiftExport {
			perm = gmauth.PermGiftCodeExport
		}
		if err := VerifyGMOpsAccess(tc, o.access, perm, o.route, target.ID); err != nil {
			result = GMOpsAccessCode(err)
			return errGMWriteRejected
		}
		tx := DBFromContext(tc).Session(&gorm.Session{Logger: logger.Discard})
		if o.access.SessionVersion != o.version {
			result = code.GmForbidden
			return errGMWriteRejected
		}
		result = work(tx)
		if result != code.OK {
			return errGMWriteRejected
		}
		prepared = true
		return nil
	})
	if err == nil {
		return result
	}
	if errors.Is(err, errGMWriteRejected) {
		RecordGMGiftRejection(ctx, o.access, o.op, result)
		return result
	}
	if prepared && (o.op == GMGiftCreate || o.op == GMGiftDisable) {
		return code.GmOperationPending
	}
	return code.GmSessionUnavailable
}

// audit 成功日志只记录编号和数量，禁止把批次名称、原因、明码及响应带入审计。
func (o *giftOperation) audit(tx *gorm.DB) (int64, error) {
	row := o.gmAudit(o.op, code.OK)
	row.Detail += fmt.Sprintf(" batchId=%d count=%d", o.batchID, o.count)
	err := tx.Create(row).Error
	return row.ID, err
}

// giftReceipt 仅存原批次和数量。合法重试从权威表按编号重建，不在回执保存完整码。
type giftReceipt struct {
	BatchID int64
	Count   int
}

// writeGift 用唯一回执先占号。并发重复插入后用共享当前读，避免多个重试同时升级排他锁。
func (o *giftOperation) writeGift(tx *gorm.DB, params any, apply func() int32) int32 {
	raw, err := json.Marshal(params)
	if err != nil {
		return code.GmSessionUnavailable
	}
	rec := o.receipt(string(raw))
	if err = tx.Create(&rec).Error; err != nil {
		if !isDuplicateEntry(err) && !errors.Is(err, gorm.ErrDuplicatedKey) {
			return code.GmSessionUnavailable
		}
		var old model.GMOpsReceipt
		if tx.Clauses(clause.Locking{Strength: gmauth.ShareLockStrength()}).Where("request_id = ?", rec.RequestID).Take(&old).Error != nil {
			return code.GmSessionUnavailable
		}
		if old.RequestID != rec.RequestID || old.Op != rec.Op || old.OperatorID != rec.OperatorID ||
			old.OperatorUsername != rec.OperatorUsername || old.TargetID != rec.TargetID ||
			old.NodeID != rec.NodeID || old.ParamsHash != rec.ParamsHash {
			return code.GmOperationConflict
		}
		var prior giftReceipt
		if old.ResultCode != code.OK || old.AuditID <= 0 || json.Unmarshal([]byte(old.Response), &prior) != nil || prior.BatchID <= 0 ||
			(o.batchID != 0 && prior.BatchID != o.batchID) || prior.Count != o.count {
			return code.GmSessionUnavailable
		}
		o.batchID = prior.BatchID
		return code.OK
	}
	if c := apply(); c != code.OK {
		return c
	}
	auditID, err := o.audit(tx)
	if err != nil {
		return code.GmSessionUnavailable
	}
	data, _ := json.Marshal(giftReceipt{o.batchID, o.count})
	update := tx.Model(&rec).Updates(map[string]any{"audit_id": auditID, "response": string(data), "result_code": code.OK})
	if update.Error != nil || update.RowsAffected != 1 {
		return code.GmSessionUnavailable
	}
	return code.OK
}

// giftDate 保留 Unix 秒，不以管理节点时间判定是否可兑。
func giftDate(sec int64) *time.Time {
	if sec == 0 {
		return nil
	}
	t := time.Unix(sec, 0).UTC()
	return &t
}

// giftUnix 将未设时间窗转换成控制台约定的 0。
func giftUnix(t *time.Time) int64 {
	if t == nil {
		return 0
	}
	return t.Unix()
}

// randomGiftCode 使用 10 个随机字节，Crockford 字母表不包含 I/L/O/U。
func randomGiftCode() (string, error) {
	var b [10]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return "GC-" + giftEncoding.EncodeToString(b[:]), nil
}

// generateGiftCodes 每个分块是一条原子 INSERT。唯一键冲突只重新生成该块，初次加最多五次重试。
func generateGiftCodes(tx *gorm.DB, batchID int64, p giftPlan, generate func() (string, error)) error {
	for offset := 0; offset < int(p.Count); offset += 250 {
		rows := make([]model.GiftCode, min(250, int(p.Count)-offset))
		for attempt := 0; ; attempt++ {
			for i := range rows {
				value, err := generate()
				if err != nil || !giftPattern.MatchString(value) {
					return errGMWriteFailed
				}
				rows[i] = model.GiftCode{BatchID: batchID, Status: "active", Code: value, MaxRedemptions: p.Max}
			}
			err := tx.Create(&rows).Error
			if err == nil {
				break
			}
			if attempt >= 5 || (!isDuplicateEntry(err) && !errors.Is(err, gorm.ErrDuplicatedKey)) {
				return errGMWriteFailed
			}
		}
	}
	return nil
}

// createGiftBatch 新建时才读配置库，原单重试不受配表后续调整影响。测试共用连接时直接复用事务。
func (o *giftOperation) createGiftBatch(tx *gorm.DB, p giftPlan, generate func() (string, error)) int32 {
	catalog, err := ConfigDB()
	if err != nil {
		return code.GmSessionUnavailable
	}
	if catalog == db {
		catalog = tx
	}
	ids := make([]int32, len(p.Items))
	for i, it := range p.Items {
		ids[i] = it.ItemID
	}
	var total int64
	if catalog.WithContext(tx.Statement.Context).Model(&schema.CfgItem{}).Where("id IN ?", ids).Count(&total).Error != nil {
		return code.GmSessionUnavailable
	}
	if total != int64(len(ids)) || len(ids) > MailSettings().MaxItems {
		return code.GmBadRequest
	}
	// 按一次兑换的合并奖励检查空包容量，不乘批次数量或可兑次数。
	// 只校验新单，避免配表变更阻断已提交批次的同号重放。
	mailReq := &mailpb.GmMailSendRequest{RequestId: o.requestID}
	for _, it := range p.Items {
		mailReq.Items = append(mailReq.Items, &mailpb.MailItem{ItemId: it.ItemID, Count: it.Count})
	}
	if !mailAttachmentsFit("system", mailReq) {
		return code.GmBadRequest
	}
	batch := model.GiftCodeBatch{Name: p.Name, Status: "active", StartsAt: giftDate(p.Start), EndsAt: giftDate(p.End), CreatedBy: o.access.Username}
	if tx.Create(&batch).Error != nil {
		return code.GmSessionUnavailable
	}
	o.batchID = batch.ID
	if generateGiftCodes(tx, batch.ID, p, generate) != nil {
		return code.GmSessionUnavailable
	}
	// 按库内实际自增编号分块插入奖励，避免假定 MySQL 自增步长或连续性。
	var codeIDs []int64
	if tx.Model(&model.GiftCode{}).Where("batch_id = ?", batch.ID).Order("id").Pluck("id", &codeIDs).Error != nil || len(codeIDs) != o.count {
		return code.GmSessionUnavailable
	}
	for part := range slices.Chunk(codeIDs, 250) {
		items := make([]model.GiftCodeItem, 0, len(part)*len(p.Items))
		for _, id := range part {
			for _, item := range p.Items {
				items = append(items, model.GiftCodeItem{CodeID: id, ItemID: item.ItemID, Count: item.Count})
			}
		}
		if tx.Create(&items).Error != nil {
			return code.GmSessionUnavailable
		}
	}
	return code.OK
}

// giftRows 明码只允许从原批次读取。锁定读可见同号并发先提交的码，禁止越过批次上限。
func (o *giftOperation) giftRows(tx *gorm.DB) ([]model.GiftCode, int32) {
	var rows []model.GiftCode
	err := tx.Clauses(clause.Locking{Strength: gmauth.ShareLockStrength()}).Select("id", "code", "status").Where("batch_id = ?", o.batchID).Order("id").Limit(giftLimit + 1).Find(&rows).Error
	if err != nil || len(rows) > giftLimit {
		return nil, code.GmSessionUnavailable
	}
	if len(rows) == 0 {
		return nil, code.GmTargetNotFound
	}
	// 和兑换保持先码后批次的锁序。拒绝孤儿码；创建重放还要核对权威批次的实际创建人。
	var batch model.GiftCodeBatch
	if tx.Clauses(clause.Locking{Strength: gmauth.ShareLockStrength()}).Select("created_by").First(&batch, o.batchID).Error != nil ||
		o.op == GMGiftCreate && batch.CreatedBy != o.access.Username {
		return nil, code.GmSessionUnavailable
	}
	for _, row := range rows {
		if !giftPattern.MatchString(row.Code) {
			return nil, code.GmSessionUnavailable
		}
	}
	return rows, code.OK
}

// GMCreateGiftCodes 在同一事务内创建批次、全部码、奖励、审计和回执；提交成功后才返回明码。
func GMCreateGiftCodes(ctx context.Context, route string, r *pb.GmGiftCodeCreateRequest) (*pb.GmGiftCodeCreateResponse, int32) {
	return createGMGiftCodes(ctx, route, r, randomGiftCode)
}

// createGMGiftCodes 允许隔离测试注入冲突序列，生产始终使用系统随机源。
func createGMGiftCodes(ctx context.Context, route string, r *pb.GmGiftCodeCreateRequest, generate func() (string, error)) (*pb.GmGiftCodeCreateResponse, int32) {
	if r == nil {
		return nil, code.GmBadRequest
	}
	o := newGiftOperation(route, GMGiftCreate, r.RequestId, r)
	var out *pb.GmGiftCodeCreateResponse
	c := o.runGift(ctx, func(tx *gorm.DB) int32 {
		p, ok := giftPlanFor(r)
		if !ok {
			return code.GmBadRequest
		}
		o.count = int(p.Count)
		if c := o.writeGift(tx, p, func() int32 { return o.createGiftBatch(tx, p, generate) }); c != code.OK {
			return c
		}
		rows, c := o.giftRows(tx)
		if c != code.OK || len(rows) != o.count {
			return code.GmSessionUnavailable
		}
		out = &pb.GmGiftCodeCreateResponse{BatchId: o.batchID, Count: p.Count, RequestId: r.RequestId}
		for _, row := range rows {
			out.Codes = append(out.Codes, &pb.GmGiftCodeCreated{CodeId: row.ID, Code: row.Code})
		}
		return code.OK
	})
	if c != code.OK {
		return nil, c
	}
	return out, c
}

// GMDisableGiftBatch 只排他锁定批次；兑换按码再批次加锁，禁止反向锁码。不同号再次停用也返回成功。
func GMDisableGiftBatch(ctx context.Context, route string, r *pb.GmGiftCodeDisableRequest) (*pb.GmGiftCodeDisableResponse, int32) {
	if r == nil {
		return nil, code.GmBadRequest
	}
	o := newGiftOperation(route, GMGiftDisable, r.RequestId, r)
	o.batchID = r.BatchId
	c := o.runGift(ctx, func(tx *gorm.DB) int32 {
		if !ValidGMGiftDisable(r) {
			return code.GmBadRequest
		}
		return o.writeGift(tx, []any{r.BatchId, strings.TrimSpace(r.Reason)}, func() int32 {
			var b model.GiftCodeBatch
			err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&b, r.BatchId).Error
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return code.GmTargetNotFound
			}
			if err != nil {
				return code.GmSessionUnavailable
			}
			if b.Status == "disabled" {
				return code.OK
			}
			if b.Status != "active" {
				return code.GmOperationConflict
			}
			updated := tx.Model(&b).Update("status", "disabled")
			if updated.Error != nil || updated.RowsAffected != 1 {
				return code.GmSessionUnavailable
			}
			return code.OK
		})
	})
	if c != code.OK {
		return nil, c
	}
	return &pb.GmGiftCodeDisableResponse{BatchId: o.batchID, Status: "disabled", RequestId: r.RequestId}, code.OK
}

// GMExportGiftCodes 独立复核导出权限，审计未提交不得发出完整码。
func GMExportGiftCodes(ctx context.Context, route string, r *pb.GmGiftCodeExportRequest) (*pb.GmGiftCodeExportResponse, int32) {
	if r == nil {
		return nil, code.GmBadRequest
	}
	o := newGiftOperation(route, GMGiftExport, "", r)
	o.batchID = r.BatchId
	out := &pb.GmGiftCodeExportResponse{BatchId: o.batchID}
	c := o.runGift(ctx, func(tx *gorm.DB) int32 {
		if r.BatchId < 1 {
			return code.GmBadRequest
		}
		rows, c := o.giftRows(tx)
		if c != code.OK {
			return c
		}
		for _, row := range rows {
			out.Codes = append(out.Codes, &pb.GmGiftCodeExportItem{CodeId: row.ID, Code: row.Code, Status: row.Status})
		}
		o.count = len(rows)
		if _, err := o.audit(tx); err != nil {
			return code.GmSessionUnavailable
		}
		return code.OK
	})
	if c != code.OK {
		return nil, c
	}
	return out, c
}

// GMListGiftBatches 分页读取批次及其实际码数，不查询明码字段。
func GMListGiftBatches(ctx context.Context, route string, r *pb.GmGiftCodeBatchListRequest) (*pb.GmGiftCodeBatchListResponse, int32) {
	if r == nil {
		return nil, code.GmBadRequest
	}
	o := newGiftOperation(route, GMGiftBatches, "", r)
	out := &pb.GmGiftCodeBatchListResponse{Page: r.Page, PageSize: r.PageSize}
	c := o.runGift(ctx, func(tx *gorm.DB) int32 {
		if !ValidGMGiftPage(r.Page, r.PageSize) {
			return code.GmBadRequest
		}
		if tx.Model(&model.GiftCodeBatch{}).Count(&out.Total).Error != nil {
			return code.GmSessionUnavailable
		}
		var rows []struct {
			model.GiftCodeBatch
			Num int32
		}
		err := tx.Model(&model.GiftCodeBatch{}).Select("gift_code_batches.*, (SELECT COUNT(*) FROM gift_codes WHERE batch_id = gift_code_batches.id) AS num").Order("id DESC").Offset(int((r.Page - 1) * r.PageSize)).Limit(int(r.PageSize)).Find(&rows).Error
		if err != nil {
			return code.GmSessionUnavailable
		}
		for _, b := range rows {
			out.List = append(out.List, &pb.GmGiftCodeBatchView{Id: b.ID, Name: b.Name, Status: b.Status, StartsAt: giftUnix(b.StartsAt), EndsAt: giftUnix(b.EndsAt), CreatedBy: b.CreatedBy, CreatedAt: b.CreatedAt.Unix(), Count: b.Num})
		}
		o.count = len(rows)
		if _, err := o.audit(tx); err != nil {
			return code.GmSessionUnavailable
		}
		return code.OK
	})
	if c != code.OK {
		return nil, c
	}
	return out, c
}

// GMListGiftCodes 在 SQL 层仅取末三位，完整码不进入列表协议。
func GMListGiftCodes(ctx context.Context, route string, r *pb.GmGiftCodeListRequest) (*pb.GmGiftCodeListResponse, int32) {
	if r == nil {
		return nil, code.GmBadRequest
	}
	o := newGiftOperation(route, GMGiftCodes, "", r)
	o.batchID = r.BatchId
	out := &pb.GmGiftCodeListResponse{Page: r.Page, PageSize: r.PageSize}
	c := o.runGift(ctx, func(tx *gorm.DB) int32 {
		if r.BatchId <= 0 || !ValidGMGiftPage(r.Page, r.PageSize) {
			return code.GmBadRequest
		}
		if tx.Model(&model.GiftCode{}).Where("batch_id = ?", r.BatchId).Count(&out.Total).Error != nil {
			return code.GmSessionUnavailable
		}
		if out.Total == 0 {
			return code.GmTargetNotFound
		}
		var rows []model.GiftCode
		err := tx.Select("id, SUBSTR(code,-3) AS code, status, redeemed_count, max_redemptions").Where("batch_id = ?", r.BatchId).Order("id").Offset(int((r.Page - 1) * r.PageSize)).Limit(int(r.PageSize)).Find(&rows).Error
		if err != nil {
			return code.GmSessionUnavailable
		}
		for _, row := range rows {
			out.List = append(out.List, &pb.GmGiftCodeView{CodeId: row.ID, CodeMasked: "GC-****" + row.Code, Status: row.Status, RedeemedCount: row.RedeemedCount, MaxRedemptions: row.MaxRedemptions})
		}
		o.count = len(rows)
		if _, err := o.audit(tx); err != nil {
			return code.GmSessionUnavailable
		}
		return code.OK
	})
	if c != code.OK {
		return nil, c
	}
	return out, c
}
