package persistence

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/example/mmo-server/internal/code"
	"github.com/example/mmo-server/internal/gmmail"
	"github.com/example/mmo-server/internal/gtime"
	"github.com/example/mmo-server/internal/persistence/model"
	pb "github.com/example/mmo-server/internal/protocolpb/gen"
	"google.golang.org/protobuf/proto"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const (
	GMActionMailSend    = "mail.send"
	GMActionMailSendAll = "mail.send-all"
)

var errGMPlayerMissing = errors.New("GM 邮件收件角色不存在")

// GMMailNotification 仅在投递事务提交后交给游戏服推送。
type GMMailNotification struct{ UID, PlayerID, PlayerMailID int64 }

// normalizeGMMail 合并重复附件并固定顺序，保证等价请求具有相同摘要。
func normalizeGMMail(req *pb.GmMailSendRequest, all bool) (*pb.GmMailSendRequest, bool) {
	if req == nil || all && req.PlayerId != 0 || !all && req.PlayerId <= 0 {
		return nil, false
	}
	r := proto.Clone(req).(*pb.GmMailSendRequest)
	r.Operator = ""
	r.RequestId = strings.TrimSpace(r.RequestId)
	r.Sender = strings.TrimSpace(r.Sender)
	if r.Sender == "" {
		r.Sender = "系统"
	}
	if r.RequestId == "" || utf8.RuneCountInString(r.RequestId) > 128 || utf8.RuneCountInString(r.Sender) > 64 || strings.TrimSpace(r.Title) == "" || utf8.RuneCountInString(r.Title) > 64 || strings.TrimSpace(r.Content) == "" || utf8.RuneCountInString(r.Content) > 2000 {
		return nil, false
	}
	cfg := MailSettings()
	if r.Days == 0 {
		r.Days = int32(cfg.DefaultDays)
	}
	if r.Days <= 0 || int64(r.Days) > math.MaxInt64/int64(24*time.Hour) {
		return nil, false
	}
	counts := map[int32]int32{}
	var ids []int32
	for _, it := range r.Items {
		if it == nil || it.ItemId <= 0 || it.Count <= 0 || it.Count > math.MaxInt32-counts[it.ItemId] {
			return nil, false
		}
		if counts[it.ItemId] == 0 {
			if len(ids) >= 10 {
				return nil, false
			}
			ids = append(ids, it.ItemId)
		}
		counts[it.ItemId] += it.Count
	}
	slices.Sort(ids)
	r.Items = nil
	for _, id := range ids {
		r.Items = append(r.Items, &pb.MailItem{ItemId: id, Count: counts[id]})
	}
	return r, true
}

// replayGMMail 按同一业务号复用投递结果，个人和全服共享唯一键。
func replayGMMail(tx *gorm.DB, r *pb.GmMailSendRequest, hash, source string) (*pb.GmMailSendResponse, int32) {
	var m model.Mail
	err := tx.Where("source = ? AND business_id = ?", source, r.RequestId).Take(&m).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, code.OK
	}
	if err != nil {
		return nil, code.MailFailed
	}
	if m.RequestHash != hash {
		return nil, code.MailConflict
	}
	out := &pb.GmMailSendResponse{MailId: m.ID}
	if r.PlayerId == 0 {
		var job model.MailDeliveryJob
		err = tx.Where("mail_id = ?", m.ID).Take(&job).Error
		out.JobId = job.ID
	} else {
		var pm model.PlayerMail
		err = tx.Where("mail_id = ? AND player_id = ?", m.ID, r.PlayerId).Take(&pm).Error
		out.PlayerMailId = pm.ID
	}
	if err != nil {
		return nil, code.MailFailed
	}
	return out, code.OK
}

// SendSystemMail 仅供服务端系统和活动调用，按来源隔离业务号，禁止冒用 GM 或击杀奖励来源。
func SendSystemMail(ctx context.Context, source string, req *pb.GmMailSendRequest, all bool, notify func(GMMailNotification)) (*pb.GmMailSendResponse, int32) {
	if source != "system" && source != "activity" {
		return nil, code.MailInvalid
	}
	return sendMail(ctx, source, req, all, notify, nil)
}

// sendMail 复用个人投递和全服快照事务，来源由调用方固定。
func sendMail(ctx context.Context, source string, req *pb.GmMailSendRequest, all bool, notify func(GMMailNotification), a *gmmail.Access) (*pb.GmMailSendResponse, int32) {
	r, ok := normalizeGMMail(req, all)
	if !ok {
		return nil, code.MailInvalid
	}
	raw, err := proto.Marshal(r)
	if err != nil {
		return nil, code.MailInvalid
	}
	hash := fmt.Sprintf("%x", sha256.Sum256(raw))
	if err := ensureDB(); err != nil {
		return nil, code.MailFailed
	}
	op := "send"
	if all {
		op = "send-all"
	}
	out := new(pb.GmMailSendResponse)
	var c int32
	var replay bool
	err = mailOperationTx(ctx, op, a, func(tc context.Context) error {
		tx := DBFromContext(tc)
		old, result := replayGMMail(tx, r, hash, source)
		if result != code.OK {
			c = result
			return nil
		}
		if old != nil {
			out, replay = old, true
			return recordSend(tx, a, op, r, out, true)
		}
		// 动态种类上限、道具定义和容量只对新建生效，配置缩容不能导致已提交的原单查不到。
		if len(r.Items) > MailSettings().MaxItems || !mailAttachmentsFit(source, r) {
			return ErrMailInvalid
		}
		if e := createMail(tc, source, r, all, notify, hash, out); e != nil {
			return e
		}
		return recordSend(tx, a, op, r, out, false)
	})
	if err == nil {
		if c != code.OK {
			return nil, c
		}
		return out, code.OK
	}
	if errors.Is(err, errGMPlayerMissing) {
		return nil, code.PlayerNotFound
	}
	if errors.Is(err, errMailAccess) || errors.Is(err, errMailTarget) || errors.Is(err, errMailUnverified) || IsGMOpsUnverified(err) {
		return nil, mailAccessCode(err)
	}
	if replay || errors.Is(err, ErrMailInvalid) {
		return nil, MailErrorCode(err)
	}
	// 唯一键竞争或提交回执丢失时，另开已核验的事务。自己的首次提交已有创建审计。
	var confirmed *pb.GmMailSendResponse
	check := mailOperationTx(ctx, op, a, func(tc context.Context) error {
		tx := DBFromContext(tc)
		confirmed, c = replayGMMail(tx, r, hash, source)
		if c == code.OK && confirmed != nil && confirmed.MailId != out.MailId {
			return recordSend(tx, a, op, r, confirmed, true)
		}
		return nil
	})
	if check != nil {
		return nil, code.MailFailed
	}
	if confirmed != nil || c != code.OK {
		return confirmed, c
	}
	return nil, MailErrorCode(err)
}

// recordSend 原子写创建或重放审计。账号和目标来自校验上下文，摘要不依赖操作人。
func recordSend(tx *gorm.DB, a *gmmail.Access, op string, r *pb.GmMailSendRequest, out *pb.GmMailSendResponse, replay bool) error {
	if a == nil {
		return nil
	}
	action := "mail." + op
	if replay {
		action += ".replay"
	}
	detail := fmt.Sprintf("userId=%d targetId=%s requestId=%s mailId=%d playerMailId=%d jobId=%d", a.UserID, a.TargetID, r.RequestId, out.MailId, out.PlayerMailId, out.JobId)
	return tx.Create(&model.GMOpLog{Operator: a.Username, Action: action, TargetPlayerID: r.PlayerId, Detail: detail, ResultCode: code.OK}).Error
}

// createMail 在已完成目标、身份和幂等校验的事务中创建共享内容与投递记录。
func createMail(tc context.Context, source string, r *pb.GmMailSendRequest, all bool, notify func(GMMailNotification), hash string, out *pb.GmMailSendResponse) error {
	tx := DBFromContext(tc)
	now := gtime.Now()
	expiry := now.Add(time.Duration(r.Days) * 24 * time.Hour)
	m := model.Mail{Source: source, MailType: source, BusinessID: r.RequestId, RequestHash: hash, Title: r.Title, Content: r.Content, Sender: r.Sender, CreatedAt: now, ExpireAt: &expiry}
	if all {
		m.MailType = source + "_all"
	}
	if err := tx.Create(&m).Error; err != nil {
		return err
	}
	out.MailId = m.ID
	var items []model.MailAttachment
	for _, it := range r.Items {
		items = append(items, model.MailAttachment{MailID: m.ID, ItemID: it.ItemId, Count: it.Count})
	}
	if len(items) > 0 {
		if err := tx.Create(&items).Error; err != nil {
			return err
		}
	}
	if all {
		job := model.MailDeliveryJob{MailID: m.ID, Status: "pending"}
		if err := tx.Create(&job).Error; err != nil {
			return err
		}
		// 一次写入所有未删除角色，后续批次不再扫描实时角色表。
		result := tx.Exec("INSERT INTO mail_delivery_targets (job_id, player_id, uid) SELECT ?, player_id, uid FROM players WHERE deleted_at IS NULL", job.ID)
		if result.Error != nil {
			return result.Error
		}
		job.Total = result.RowsAffected
		if job.Total == 0 {
			job.Status = "completed"
		}
		out.JobId = job.ID
		return tx.Save(&job).Error
	}
	var player model.Player
	err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("player_id = ? AND deleted_at IS NULL", r.PlayerId).Take(&player).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return errGMPlayerMissing
	}
	if err != nil {
		return err
	}
	pm, err := DeliverMail(tc, player.PlayerID, m.ID, nil)
	if err != nil {
		return err
	}
	out.PlayerMailId = pm.ID
	if notify != nil {
		AfterCommit(tc, func(context.Context) { notify(GMMailNotification{player.UID, player.PlayerID, pm.ID}) })
	}
	return nil
}
