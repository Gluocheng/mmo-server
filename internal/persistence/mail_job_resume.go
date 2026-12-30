package persistence

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	clog "github.com/cherry-game/cherry/logger"
	"github.com/example/mmo-server/internal/code"
	"github.com/example/mmo-server/internal/gmmail"
	"github.com/example/mmo-server/internal/persistence/model"
	pb "github.com/example/mmo-server/internal/protocolpb/gen"
	"google.golang.org/protobuf/proto"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// GMActionMailResume 标识人工恢复全服邮件任务的审计记录。
const GMActionMailResume = "mail.resume"

// resumeResult 只返回本次操作的结果。即使任务再次暂停，也不能根据最新状态推断上一次是否成功。
func resumeResult(receipt model.MailResumeReceipt, hash string) (*pb.GmMailJobResponse, int32) {
	if receipt.RequestHash != hash {
		return nil, code.MailConflict
	}
	if receipt.ResultCode != code.OK {
		return nil, receipt.ResultCode
	}
	out := new(pb.GmMailJobResponse)
	if len(receipt.Response) == 0 || proto.Unmarshal(receipt.Response, out) != nil {
		return nil, code.MailFailed
	}
	out.LastError = SafeJobError(out.LastError)
	return out, code.OK
}

// resumeGMMailJob 按暂停轮次恢复任务，状态、审计与操作凭证必须一起提交。
func resumeGMMailJob(r *pb.GmMailResumeRequest, a *gmmail.Access) (*pb.GmMailJobResponse, int32) {
	operator, reason := strings.TrimSpace(r.GetOperator()), strings.TrimSpace(r.GetReason())
	requestID := strings.TrimSpace(r.GetRequestId())
	if r.GetJobId() <= 0 || r.PauseVersion <= 0 || requestID == "" || utf8.RuneCountInString(r.RequestId) > 128 ||
		operator == "" || utf8.RuneCountInString(operator) > 64 || reason == "" || utf8.RuneCountInString(r.Reason) > 256 {
		return nil, code.MailInvalid
	}
	// 使用带引号的字符串区分字段边界，防止操作号被换人、换任务或换参数复用。
	hash := fmt.Sprintf("%x", sha256.Sum256([]byte(fmt.Sprintf("%d/%d/%q/%q/%q", r.JobId, r.PauseVersion, requestID, operator, reason))))
	// 新操作号同时绑定具名账号 ID；旧内部单测仍使用原有摘要格式。
	if a != nil {
		hash = fmt.Sprintf("%x", sha256.Sum256([]byte(fmt.Sprintf("%d/%s/%s", a.UserID, a.TargetID, hash))))
	}
	var receipt model.MailResumeReceipt
	var job model.MailDeliveryJob
	result := code.OK
	err := mailOperationTx(context.Background(), "resume", a, func(tc context.Context) error {
		tx := DBFromContext(tc)
		err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&job, r.JobId).Error
		if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
		// 同一任务先锁后查，等待先发请求结束。不同任务争用同一操作号时由凭证主键兜底。
		found := tx.Where("request_id = ?", requestID).Limit(1).Find(&receipt)
		if found.Error != nil {
			return found.Error
		}
		if found.RowsAffected != 0 {
			return nil
		}
		// 先保存锁内快照，避免恢复后后台立即推进使审计进度失真。
		detail := fmt.Sprintf("jobId=%d mailId=%d status=%s success=%d total=%d failed=%d retries=%d consecutiveFailures=%d pauseVersion=%d requestedVersion=%d requestId=%s reason=%s",
			r.JobId, job.MailID, job.Status, job.Success, job.Total, job.Failed, job.Retries, job.ConsecutiveFailures, job.PauseVersion, r.PauseVersion, requestID, reason)
		if a != nil {
			detail = fmt.Sprintf("userId=%d targetId=%s %s", a.UserID, a.TargetID, detail)
		}
		switch {
		case errors.Is(err, gorm.ErrRecordNotFound):
			result = code.MailMissing
		case job.Status == "expired":
			result = code.MailExpired
		case job.Status != "paused" || job.PauseVersion != r.PauseVersion:
			result = code.MailConflict
		default:
			var m model.Mail
			if err := tx.Select("id", "expire_at").First(&m, job.MailID).Error; err != nil {
				return err
			}
			if mailJobExpired(m) {
				result = code.MailExpired
				job.Status = "expired"
			} else {
				job.Status = "pending"
				job.ConsecutiveFailures = 0
			}
			if err := tx.Model(&job).Select("Status", "ConsecutiveFailures", "UpdatedAt").Updates(&job).Error; err != nil {
				return err
			}
		}
		audit := model.GMOpLog{Operator: operator, Action: GMActionMailResume, Detail: detail, ResultCode: result}
		if err := tx.Create(&audit).Error; err != nil {
			return err
		}
		receipt = model.MailResumeReceipt{RequestID: requestID, RequestHash: hash, ResultCode: result, AuditID: audit.ID}
		if result == code.OK {
			data, err := proto.Marshal(mailJobResponse(job))
			if err != nil {
				return err
			}
			receipt.Response = data
		}
		return tx.Create(&receipt).Error
	})
	if err != nil {
		if errors.Is(err, errMailAccess) || errors.Is(err, errMailTarget) || errors.Is(err, errMailUnverified) || IsGMOpsUnverified(err) {
			return nil, mailAccessCode(err)
		}
		// 提交回执可能丢失。丢弃本地快照，从主库新事务锁读已提交凭证。
		// 无法确认时仅记运行日志，允许以原请求重试，绝不追加相反的业务审计。
		receipt = model.MailResumeReceipt{}
		checkErr := mailOperationTx(context.Background(), "resume", a, func(tc context.Context) error {
			return DBFromContext(tc).Clauses(clause.Locking{Strength: "UPDATE"}).Where("request_id = ?", requestID).Take(&receipt).Error
		})
		if checkErr != nil {
			clog.Warnf("mail resume unconfirmed jobId=%d", r.JobId)
			return nil, code.MailFailed
		}
	}
	// 凭证号已存在但身份或参数不同，属于另一笔拒绝，不覆盖原恢复审计。
	if a != nil && receipt.RequestHash != hash {
		RecordMailRejection(*a, "resume", requestID, 0, r.JobId, code.MailConflict)
	}
	out, result := resumeResult(receipt, hash)
	if result == code.OK && (out.JobId != r.JobId || out.PauseVersion != r.PauseVersion || out.Status != "pending" || out.MailId <= 0) {
		return nil, code.MailFailed
	}
	return out, result
}
