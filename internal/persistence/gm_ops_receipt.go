package persistence

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/example/mmo-server/internal/code"
	"github.com/example/mmo-server/internal/gmauth"
	"github.com/example/mmo-server/internal/persistence/model"
	pb "github.com/example/mmo-server/internal/protocolpb/gen"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

var gmTargetRequestID = regexp.MustCompile("^[0-9a-f]{64}:[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$")
var errGMWriteRejected = errors.New("GM 操作已拒绝")
var errGMWriteFailed = errors.New("GM 操作保存失败")

// ValidGMTargetRequestID 校验本次实测目标和非零、小写的标准 UUID，不接受额外空白。
func ValidGMTargetRequestID(id, target string) bool {
	return gmTargetRequestID.MatchString(id) && id[:64] == target && id[65:] != "00000000-0000-0000-0000-000000000000"
}

// gmWrite 只传递已规范化的业务字段，密码和令牌不得进入审计结构。
type gmWrite struct {
	access               GMOpsAccess
	route, op, requestID string
	playerID, uid        int64
	reason               string
}

// opsAccessFromProto 保留 HTTP 签发快照，旧协议缺省版本也必须按 0 比较。
func opsAccessFromProto(a *pb.GmOpsAccess) GMOpsAccess {
	return GMOpsAccess{
		UserID: a.GetUserId(), Username: a.GetUsername(), Role: a.GetRole(),
		Route: a.GetRoute(), TargetID: a.GetTargetId(), SessionVersion: a.GetSessionVersion(),
	}
}

// newGMWrite 将内部协议与服务端独立计算的路由分开保存，事务内再核对。
func newGMWrite(route, op, id string, a *pb.GmOpsAccess) *gmWrite {
	return &gmWrite{
		access: opsAccessFromProto(a),
		route:  route, op: op, requestID: id,
	}
}

// verify 在业务事务的真实连接上核对目标、身份及权限。吊销补偿与重置共用权限点。
func (w *gmWrite) verify(ctx context.Context, perm string) int32 {
	target, err := transactionTarget(ctx)
	if err != nil {
		return code.GmSessionUnavailable
	}
	if err := VerifyGMOpsAccess(ctx, w.access, perm, w.route, target.ID); err != nil {
		return GMOpsAccessCode(err)
	}
	if !ValidGMTargetRequestID(w.requestID, target.ID) {
		return code.GmBadRequest
	}
	return code.OK
}

// gmAudit 仅写入受限字段。密码操作不保留自由文本，避免误将密码填入原因后入库。
func (w *gmWrite) gmAudit(action string, result int32) *model.GMOpLog {
	detail := fmt.Sprintf("userId=%d", w.access.UserID)
	if (action == gmauth.PermPlayerRename || action == gmauth.PermPlayerRestore) && result == code.OK {
		detail += " reason=" + w.reason
	}
	if len(detail) > 1024 {
		detail = detail[:1024]
		for !utf8.ValidString(detail) {
			detail = detail[:len(detail)-1]
		}
	}
	return &model.GMOpLog{Operator: w.access.Username, Action: action, TargetUID: w.uid, TargetPlayerID: w.playerID, Detail: detail, ResultCode: result}
}

// RecordPlayerOpsRejection 只为明确拒绝的具名操作留痕。拒绝与已回滚的业务事务分开，拒绝原因不包含请求正文。
func RecordPlayerOpsRejection(ctx context.Context, a GMOpsAccess, action string, uid, playerID int64, result int32) {
	if db == nil || a.Token || a.UserID < 1 || a.Username == "" {
		return
	}
	switch action {
	case gmauth.PermPlayerRename, gmauth.PermPlayerRestore, gmauth.PermAccountPassword, "account.password.revoke":
	default:
		return
	}
	switch result {
	case code.GmBadRequest, code.GmTargetNotFound, code.GmForbidden, code.GmOperationConflict, code.GmPreviewMismatch:
	default:
		return
	}
	// 内部请求的用户名也必须与本库一致，不能让伪造的身份进入审计。
	_ = WithinTx(ctx, func(tc context.Context) error {
		// 拒绝审计会另借一条连接，仍须确保该连接属于本节点锁定的玩家库。
		if _, err := transactionTarget(tc); err != nil {
			return err
		}
		tx := DBFromContext(tc)
		var user model.GMUser
		if err := tx.Select("username", "role", "disabled").First(&user, a.UserID).Error; err != nil {
			return err
		}
		if user.Username != a.Username || user.Role != a.Role || user.Disabled {
			return nil
		}
		w := gmWrite{access: a, uid: max(uid, 0), playerID: max(playerID, 0)}
		return tx.Create(w.gmAudit(action+".reject", result)).Error
	})
}

// reject 在业务事务外记录确定的失败，不把超时或存储错误误报为拒绝。
func (w *gmWrite) reject(ctx context.Context, result int32) int32 {
	RecordPlayerOpsRejection(ctx, w.access, w.op, w.uid, w.playerID, result)
	return result
}

// receipt 只对规范化参数摘要和身份做幂等绑定，密码由调用方先做慢哈希。
// audit_id 唯一且非空，预占期间用请求号派生的负值，避免不同请求共用 0 导致全表串行。
func (w *gmWrite) receipt(extra string) model.GMOpsReceipt {
	raw, _ := json.Marshal([]any{w.op, w.playerID, w.uid, w.reason, extra, w.access.UserID, w.access.Username, w.access.Route, w.access.TargetID})
	sum := sha256.Sum256(raw)
	id := sha256.Sum256([]byte(w.requestID))
	node := w.route[strings.LastIndexByte(w.route, '.')+1:]
	return model.GMOpsReceipt{
		RequestID: w.requestID, OperatorID: w.access.UserID, OperatorUsername: w.access.Username, Op: w.op, TargetID: w.access.TargetID,
		NodeID: node, TargetPlayerID: w.playerID, ParamsHash: hex.EncodeToString(sum[:]), AuditID: -1 - int64(binary.BigEndian.Uint64(id[:8])>>1),
	}
}

// run 先插入唯一回执，再做业务写入。重复单使用锁定读取得已经提交的结果，不重复执行提交后回调。
func (w *gmWrite) run(ctx context.Context, extra string, out proto.Message, apply func(context.Context) int32) int32 {
	rec := w.receipt(extra)
	var result int32
	prepared := false
	err := WithinTx(ctx, func(tc context.Context) error {
		if result = w.verify(tc, w.op); result != code.OK {
			return errGMWriteRejected
		}
		tx := DBFromContext(tc)
		if err := tx.Create(&rec).Error; err != nil {
			if !isDuplicateEntry(err) && !errors.Is(err, gorm.ErrDuplicatedKey) {
				return errGMWriteFailed
			}
			var prior model.GMOpsReceipt
			if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("request_id = ?", w.requestID).Take(&prior).Error; err != nil {
				return errGMWriteFailed
			}
			if prior.Op != rec.Op || prior.OperatorID != rec.OperatorID || prior.TargetID != rec.TargetID || prior.ParamsHash != rec.ParamsHash {
				result = code.GmOperationConflict
				return errGMWriteRejected
			}
			if err := protojson.Unmarshal([]byte(prior.Response), out); err != nil {
				return errGMWriteFailed
			}
			result = prior.ResultCode
			return nil
		}
		result = apply(tc)
		if result != code.OK && !(w.op == gmauth.PermAccountPassword && result == code.GmTokenRevokePending) {
			return errGMWriteRejected
		}
		response, err := protojson.Marshal(out)
		if err != nil {
			return errGMWriteFailed
		}
		audit := w.gmAudit(w.op, code.OK)
		if err := tx.Create(audit).Error; err != nil {
			return errGMWriteFailed
		}
		update := tx.Model(&rec).Updates(map[string]any{"audit_id": audit.ID, "result_code": result, "response": string(response)})
		if update.Error != nil || update.RowsAffected != 1 {
			return errGMWriteFailed
		}
		prepared = true
		return nil
	})
	switch {
	case err == nil:
		return result
	case errors.Is(err, errGMWriteRejected):
		return w.reject(ctx, result)
	case prepared:
		return code.GmOperationPending
	default:
		return code.GmSessionUnavailable
	}
}

// validGMText 按 Unicode 字符计数；调用方在进入校验和计算摘要前统一去除首尾空白。
func validGMText(s string, limit int) bool {
	return s != "" && utf8.ValidString(s) && utf8.RuneCountInString(s) <= limit
}
