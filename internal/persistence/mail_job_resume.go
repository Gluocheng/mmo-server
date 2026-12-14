package persistence

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/example/mmo-server/internal/code"
	"github.com/example/mmo-server/internal/persistence/model"
	pb "github.com/example/mmo-server/internal/protocolpb/gen"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// GMActionMailResume 标识人工恢复全服邮件任务的审计记录。
const GMActionMailResume = "mail.resume"

// ResumeGMMailJob 只恢复仍有效的暂停任务，保留累计重试、上次错误和未投名单。
func ResumeGMMailJob(r *pb.GmMailResumeRequest) (*pb.GmMailJobResponse, int32) {
	operator, reason := strings.TrimSpace(r.GetOperator()), strings.TrimSpace(r.GetReason())
	if r.GetJobId() <= 0 || operator == "" || utf8.RuneCountInString(operator) > 64 || reason == "" || utf8.RuneCountInString(r.Reason) > 256 {
		return nil, code.MailInvalid
	}
	var job model.MailDeliveryJob
	result := code.OK
	err := WithinTx(context.Background(), func(tc context.Context) error {
		tx := DBFromContext(tc)
		err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&job, r.JobId).Error
		if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
		// 先保存锁内快照，避免恢复后后台立即推进使审计进度失真。
		detail := fmt.Sprintf("jobId=%d mailId=%d status=%s success=%d total=%d failed=%d retries=%d consecutiveFailures=%d reason=%s",
			r.JobId, job.MailID, job.Status, job.Success, job.Total, job.Failed, job.Retries, job.ConsecutiveFailures, reason)
		switch {
		case errors.Is(err, gorm.ErrRecordNotFound):
			result = code.MailMissing
		case job.Status == "expired":
			result = code.MailExpired
		case job.Status != "paused":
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
		// 恢复和审计必须一同提交；并发重复请求记录冲突，不重复放行。
		return tx.Create(&model.GMOpLog{Operator: operator, Action: GMActionMailResume, Detail: detail, ResultCode: result}).Error
	})
	if err != nil {
		result = MailErrorCode(err)
		WriteGMOpLog(operator, GMActionMailResume, 0, 0, fmt.Sprintf("jobId=%d reason=%s", r.JobId, reason), result)
	}
	if result != code.OK {
		return nil, result
	}
	return mailJobResponse(job), code.OK
}
