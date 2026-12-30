package persistence

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/example/mmo-server/internal/code"
	"github.com/example/mmo-server/internal/gmauth"
	"github.com/example/mmo-server/internal/gtime"
	"github.com/example/mmo-server/internal/persistence/model"
	pb "github.com/example/mmo-server/internal/protocolpb/gen"
	"google.golang.org/protobuf/encoding/protojson"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const switchAction = "ops.switch.set"

var switchRequestID = regexp.MustCompile("^gm:[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$")

// ValidOpsSwitchSet 供 HTTP 和 game 独立校验。0 表示不限制时间，版本加一不能溢出。
func ValidOpsSwitchSet(req *pb.GmOpsSwitchSetRequest) bool {
	const latest = 253402300799 // Unix 秒，9999 年末
	return req != nil && IsOpsSwitchKey(req.Key) && switchRequestID.MatchString(req.RequestId) &&
		req.RequestId != "gm:00000000-0000-0000-0000-000000000000" &&
		validGMText(strings.TrimSpace(req.Reason), 256) && req.ExpectedVersion >= 0 && req.ExpectedVersion < math.MaxInt64 &&
		req.StartsAt >= 0 && req.StartsAt <= latest && req.EndsAt >= 0 && req.EndsAt <= latest &&
		(req.EndsAt == 0 || req.EndsAt > req.StartsAt)
}

// RecordOpsSwitchRejection 只记录明确拒绝。独立事务再验本库账号，不写入请求号、正文或伪造身份。
func RecordOpsSwitchRejection(ctx context.Context, a GMOpsAccess, result int32) {
	if db == nil || a.Token || a.UserID <= 0 || a.Username == "" {
		return
	}
	switch result {
	case code.GmBadRequest, code.GmForbidden, code.GmOperationConflict, code.GmSwitchVersionConflict:
	default:
		return
	}
	_ = WithinTx(ctx, func(tc context.Context) error {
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
		w := gmWrite{access: a}
		return tx.Create(w.gmAudit(switchAction+".reject", result)).Error
	})
}

// writeSwitchRow 新建依赖主键唯一性，更新在同一条 SQL 中比较并增加版本。
// 使用列映射显式写回 false 和 NULL；HEX 比较防止 MySQL 忽略键的大小写。
func writeSwitchRow(tx *gorm.DB, row *model.OpsSwitch, expected int64) int32 {
	if expected == 0 {
		if err := tx.Create(row).Error; err != nil {
			if isDuplicateEntry(err) || errors.Is(err, gorm.ErrDuplicatedKey) {
				return code.GmSwitchVersionConflict
			}
			return code.GmSessionUnavailable
		}
		return code.OK
	}
	update := tx.Model(&model.OpsSwitch{}).
		Where("switch_key = ? AND HEX(switch_key) = HEX(?) AND version = ?", row.SwitchKey, row.SwitchKey, expected).
		UpdateColumns(map[string]any{
			"version": row.Version, "enabled": row.Enabled, "starts_at": row.StartsAt, "ends_at": row.EndsAt,
			"reason": row.Reason, "updated_by": row.UpdatedBy, "updated_at": row.UpdatedAt,
		})
	if update.Error != nil {
		return code.GmSessionUnavailable
	}
	if update.RowsAffected != 1 {
		return code.GmSwitchVersionConflict
	}
	return code.OK
}

// replayOpsSwitch 锁定已提交的回执。即使游戏时间和开关版本已变，也必须原样返回提交时的有效状态。
func replayOpsSwitch(tx *gorm.DB, rec *model.GMOpsReceipt, out *pb.GmOpsSwitchSetResponse) int32 {
	var prior model.GMOpsReceipt
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("request_id = ?", rec.RequestID).Take(&prior).Error; err != nil {
		return code.GmSessionUnavailable
	}
	if prior.RequestID != rec.RequestID || prior.Op != rec.Op || prior.OperatorID != rec.OperatorID ||
		prior.TargetID != rec.TargetID || prior.ParamsHash != rec.ParamsHash {
		return code.GmOperationConflict
	}
	if protojson.Unmarshal([]byte(prior.Response), out) != nil || out.RequestId != rec.RequestID || out.Key == "" || out.Version < 1 {
		return code.GmSessionUnavailable
	}
	return prior.ResultCode
}

// GMSetOpsSwitch 事务内按写权限复核具名账号、路由和真实库。开关的操作号为 gm:UUID，
// 与写权限不同的审计动作和当前目标仍一并绑定到 gmWrite 计算的回执摘要中。
func GMSetOpsSwitch(ctx context.Context, route string, req *pb.GmOpsSwitchSetRequest) (*pb.GmOpsSwitchSetResponse, int32) {
	if db == nil {
		return nil, code.GmSessionUnavailable
	}
	w := newGMWrite(route, switchAction, req.GetRequestId(), req.GetAccess())
	w.reason = strings.TrimSpace(req.GetReason())
	out := new(pb.GmOpsSwitchSetResponse)
	var result int32
	prepared := false
	err := WithinTx(ctx, func(tc context.Context) error {
		target, err := transactionTarget(tc)
		if err != nil {
			return errGMWriteFailed
		}
		if err := VerifyGMOpsAccess(tc, w.access, gmauth.PermSwitchWrite, route, target.ID); err != nil {
			result = GMOpsAccessCode(err)
			return errGMWriteRejected
		}
		if !ValidOpsSwitchSet(req) {
			result = code.GmBadRequest
			return errGMWriteRejected
		}
		extra, _ := json.Marshal([]any{req.Key, req.Enabled, req.StartsAt, req.EndsAt, req.ExpectedVersion})
		rec := w.receipt(string(extra))
		tx := DBFromContext(tc)
		if err := tx.Create(&rec).Error; err != nil {
			if !isDuplicateEntry(err) && !errors.Is(err, gorm.ErrDuplicatedKey) {
				return errGMWriteFailed
			}
			if result = replayOpsSwitch(tx, &rec, out); result != code.OK {
				return errGMWriteRejected
			}
			return nil
		}
		now := gtime.Now().Truncate(time.Second)
		row := model.OpsSwitch{SwitchKey: req.Key, Enabled: req.Enabled, Version: req.ExpectedVersion + 1,
			StartsAt: switchTime(req.StartsAt), EndsAt: switchTime(req.EndsAt), Reason: w.reason,
			UpdatedBy: w.access.Username, UpdatedAt: now}
		if result = writeSwitchRow(tx, &row, req.ExpectedVersion); result != code.OK {
			return errGMWriteRejected
		}
		view := switchView(row, now)
		out = &pb.GmOpsSwitchSetResponse{Key: view.Key, Enabled: view.Enabled, Effective: view.Effective,
			Version: view.Version, UpdatedAt: view.UpdatedAt, RequestId: req.RequestId}
		// 关闭开关时两个布尔值都可能为 false，回执也要保留完整字段。
		response, err := (protojson.MarshalOptions{EmitUnpopulated: true}).Marshal(out)
		if err != nil {
			return errGMWriteFailed
		}
		audit := w.gmAudit(switchAction, code.OK)
		audit.Detail += fmt.Sprintf(" key=%q version=%d enabled=%t startsAt=%d endsAt=%d reason=%q",
			view.Key, view.Version, view.Enabled, view.StartsAt, view.EndsAt, w.reason)
		if len(audit.Detail) > 1024 {
			audit.Detail = audit.Detail[:1024]
			for !utf8.ValidString(audit.Detail) {
				audit.Detail = audit.Detail[:len(audit.Detail)-1]
			}
		}
		if err := tx.Create(audit).Error; err != nil {
			return errGMWriteFailed
		}
		update := tx.Model(&rec).Updates(map[string]any{"audit_id": audit.ID, "result_code": code.OK, "response": string(response)})
		if update.Error != nil || update.RowsAffected != 1 {
			return errGMWriteFailed
		}
		prepared = true
		return nil
	})
	switch {
	case err == nil:
		return out, code.OK
	case errors.Is(err, errGMWriteRejected):
		RecordOpsSwitchRejection(ctx, w.access, result)
		return nil, result
	case prepared:
		// 已完成全部写入但提交结果不明，调用方只能使用原单核对。
		return nil, code.GmOperationPending
	default:
		return nil, code.GmSessionUnavailable
	}
}
