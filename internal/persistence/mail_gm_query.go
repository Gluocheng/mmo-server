package persistence

import (
	"errors"

	"github.com/example/mmo-server/internal/code"
	"github.com/example/mmo-server/internal/persistence/model"
	pb "github.com/example/mmo-server/internal/protocolpb/gen"
	"gorm.io/gorm"
)

// GMMailJob 按任务编号查询已提交的投递进度。
func GMMailJob(q *pb.GmMailQueryRequest) (*pb.GmMailJobResponse, int32) {
	if ensureDB() != nil {
		return nil, code.MailFailed
	}
	return gmMailJob(db, q)
}

// gmMailJob 复用已核对目标的当前事务。
func gmMailJob(db *gorm.DB, q *pb.GmMailQueryRequest) (*pb.GmMailJobResponse, int32) {
	if q.GetJobId() <= 0 {
		return nil, code.MailInvalid
	}
	var j model.MailDeliveryJob
	err := db.First(&j, q.JobId).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, code.MailMissing
	}
	if err != nil {
		return nil, code.MailFailed
	}
	return mailJobResponse(j), code.OK
}

// mailJobResponse 从同一份进度快照构造查询和恢复响应。
func mailJobResponse(j model.MailDeliveryJob) *pb.GmMailJobResponse {
	return &pb.GmMailJobResponse{
		JobId: j.ID, MailId: j.MailID, Status: j.Status, PauseVersion: j.PauseVersion,
		Total: j.Total, Success: j.Success, Failed: j.Failed, LastError: SafeJobError(j.LastError),
		Retries: int32(j.Retries), ConsecutiveFailures: int32(j.ConsecutiveFailures),
		CreatedAt: j.CreatedAt.Unix(), UpdatedAt: j.UpdatedAt.Unix(),
	}
}

// gmMailPage 统一从第一页开始，默认每页 20 条。
func gmMailPage(q *pb.GmMailQueryRequest) (int, int, bool) {
	if q == nil || q.PlayerId < 0 || q.Page < 0 || q.PageSize < 0 || q.PageSize > 100 {
		return 0, 0, false
	}
	size := int(q.PageSize)
	if size == 0 {
		size = 20
	}
	return int(max(q.Page-1, 0)) * size, size, true
}

// GMMailList 默认每封共享信件只返回一次；按角色筛选时返回实际收件编号。
func GMMailList(q *pb.GmMailQueryRequest) (*pb.GmMailListResponse, int32) {
	if ensureDB() != nil {
		return nil, code.MailFailed
	}
	return gmMailList(db, q)
}

// gmMailList 复用已核对目标的当前事务。
func gmMailList(db *gorm.DB, q *pb.GmMailQueryRequest) (*pb.GmMailListResponse, int32) {
	offset, size, valid := gmMailPage(q)
	if !valid {
		return nil, code.MailInvalid
	}
	out := new(pb.GmMailListResponse)
	query := db.Model(&model.Mail{})
	fields := "mails.*, j.id AS job_id, p.player_id, p.id AS player_mail_id"
	if q.PlayerId > 0 {
		query = query.Joins("JOIN player_mails p ON p.mail_id = mails.id AND p.player_id = ?", q.PlayerId)
	} else {
		// 全服邮件关联任务，不展开收件人，避免分页重复。
		query = query.Joins("LEFT JOIN player_mails p ON p.mail_id = mails.id AND mails.mail_type NOT IN ?", []string{"gm_all", "system_all", "activity_all"})
	}
	if err := query.Count(&out.Total).Error; err != nil {
		return nil, code.MailFailed
	}
	var rows []struct {
		model.Mail
		JobID, PlayerID, PlayerMailID int64
	}
	err := query.Select(fields).Joins("LEFT JOIN mail_delivery_jobs j ON j.mail_id = mails.id").Order("mails.id DESC").Limit(size).Offset(offset).Scan(&rows).Error
	if err != nil {
		return nil, code.MailFailed
	}
	byID := make(map[int64]*pb.GmMailView, len(rows))
	ids := make([]int64, 0, len(rows))
	for _, r := range rows {
		v := &pb.GmMailView{MailId: r.ID, RequestId: r.BusinessID, MailType: r.MailType, Sender: r.Sender, Title: r.Title, Content: r.Content, CreatedAt: r.CreatedAt.Unix(), JobId: r.JobID, PlayerId: r.PlayerID, PlayerMailId: r.PlayerMailID, Source: r.Source}
		if r.ExpireAt != nil {
			v.ExpireAt = r.ExpireAt.Unix()
		}
		out.List = append(out.List, v)
		byID[r.ID] = v
		ids = append(ids, r.ID)
	}
	if len(ids) > 0 {
		var items []model.MailAttachment
		if err := db.Where("mail_id IN ?", ids).Order("id").Find(&items).Error; err != nil {
			return nil, code.MailFailed
		}
		for _, it := range items {
			v := byID[it.MailID]
			v.Items = append(v.Items, &pb.MailItem{ItemId: it.ItemID, Count: it.Count})
		}
	}
	return out, code.OK
}

// GMMailClaims 只公开领取凭证中可验证的道具编号及数量。
func GMMailClaims(q *pb.GmMailQueryRequest) (*pb.GmMailClaimsResponse, int32) {
	if ensureDB() != nil {
		return nil, code.MailFailed
	}
	return gmMailClaims(db, q)
}

// gmMailClaims 复用已核对目标的当前事务。
func gmMailClaims(db *gorm.DB, q *pb.GmMailQueryRequest) (*pb.GmMailClaimsResponse, int32) {
	offset, size, valid := gmMailPage(q)
	if !valid || q.PlayerId <= 0 {
		return nil, code.MailInvalid
	}
	out := new(pb.GmMailClaimsResponse)
	query := db.Model(&model.MailClaimLog{}).Where("player_id = ?", q.PlayerId)
	if err := query.Count(&out.Total).Error; err != nil {
		return nil, code.MailFailed
	}
	var rows []model.MailClaimLog
	if err := query.Order("id DESC").Limit(size).Offset(offset).Find(&rows).Error; err != nil {
		return nil, code.MailFailed
	}
	for _, r := range rows {
		out.List = append(out.List, &pb.GmMailClaimView{Id: r.ID, PlayerId: r.PlayerID, MailId: r.MailID, PlayerMailId: r.PlayerMailID, Items: SafeClaimItems(r.Items, r.MailID), CreatedAt: r.CreatedAt.Unix()})
	}
	return out, code.OK
}
