package persistence

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/example/mmo-server/internal/code"
	"github.com/example/mmo-server/internal/gtime"
	"github.com/example/mmo-server/internal/persistence/model"
	pb "github.com/example/mmo-server/internal/protocolpb/gen"
	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
	"google.golang.org/protobuf/proto"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"gorm.io/gorm/logger"
)

// 格式严格匹配管理端生成的 Crockford Base32，禁止依赖 MySQL 不区分大小写的比较。
var redeemCodeFormat = regexp.MustCompile(`^GC-[0-9A-HJKMNP-TV-Z]{16}$`)

// 首次尝试起计的一分钟内，同 UID 所有角色共用十次机会。原子设置过期，避免故障后永久限流。
var redeemRateScript = redis.NewScript(`
local count = redis.call("INCR", KEYS[1])
if count == 1 then redis.call("EXPIRE", KEYS[1], 60) end
return count
`)

var errRedeemRace = errors.New("礼包兑换流水冲突")
var errRedeemFailed = errors.New("礼包兑换事务失败")

// validRedeemID 只接受绑定当前 UID 的标准小写非零 UUID，拒绝缩写、大写及额外空白。
func validRedeemID(uid int64, id string) bool {
	suffix, ok := strings.CutPrefix(id, strconv.FormatInt(uid, 10)+":")
	if !ok || len(suffix) != 36 {
		return false
	}
	u, err := uuid.Parse(suffix)
	return err == nil && u != uuid.Nil && suffix == u.String()
}

// RedeemGiftCode 仅供已核验在线会话的玩家 Actor 调用。格式错误也计入限流，Redis 故障时拒绝发放。
// 原操作号成功重试复用已投递邮件，不依赖当前配表、库存或批次状态，不重复推送。
func RedeemGiftCode(parent context.Context, uid int64, r *pb.GiftCodeRedeemRequest, notify func(GMMailNotification)) (*pb.GiftCodeRedeemResponse, int32) {
	if uid < 1 || r.GetPlayerId() < 1 {
		return nil, code.PlayerNotFound
	}
	if db == nil || rdb == nil {
		return nil, code.GmSessionUnavailable
	}
	ctx, cancel := opContext(parent)
	defer cancel()
	key := fmt.Sprintf("%s:giftcode:redeem:%d", KeyPrefix(), uid)
	n, err := redeemRateScript.Run(ctx, rdb, []string{key}).Int64()
	if err != nil {
		return nil, code.GmSessionUnavailable
	}
	if n > 10 {
		return nil, code.LoginRateLimited
	}
	if !validRedeemID(uid, r.RequestId) {
		return nil, code.GmBadRequest
	}
	if !redeemCodeFormat.MatchString(r.Code) {
		return nil, code.GmGiftCodeInvalid
	}

	// 同号同时请求不同码时会锁住不同码行，流水唯一键失利方需在全新事务读获胜方。
	for range 2 {
		var out *pb.GiftCodeRedeemResponse
		var c int32
		err = WithinTx(ctx, func(tc context.Context) error {
			var e error
			out, c, e = redeemGiftInTx(tc, uid, r, notify)
			return e
		})
		if err == nil {
			return out, c
		}
		if !errors.Is(err, errRedeemRace) {
			break
		}
	}
	return nil, code.MailFailed
}

// redeemGiftInTx 先锁码和角色，再读取流水。首个普通读在锁之后，避免可重复读快照遗漏刚提交的同码兑换。
func redeemGiftInTx(ctx context.Context, uid int64, r *pb.GiftCodeRedeemRequest, notify func(GMMailNotification)) (*pb.GiftCodeRedeemResponse, int32, error) {
	tx := DBFromContext(ctx)
	lock := clause.Locking{Strength: "UPDATE"}
	var gift model.GiftCode
	// 仅此查询需要完整码；禁用该语句的 SQL 日志，并用固定错误替代驱动原文。
	if err := tx.Session(&gorm.Session{Logger: logger.Discard}).Clauses(lock).Where("code = ?", r.Code).Limit(1).Find(&gift).Error; err != nil {
		return nil, 0, errRedeemFailed
	}
	var owner model.Player
	err := tx.Clauses(lock).Select("player_id").Where("player_id = ? AND uid = ? AND deleted_at IS NULL", r.PlayerId, uid).Take(&owner).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, code.PlayerNotFound, nil
	}
	if err != nil {
		return nil, 0, errRedeemFailed
	}
	var prior model.GiftCodeRedemption
	if err := tx.Where("request_id = ?", r.RequestId).Limit(1).Find(&prior).Error; err != nil {
		return nil, 0, errRedeemFailed
	}
	if prior.ID != 0 {
		if prior.UID != uid || prior.PlayerID != r.PlayerId || prior.CodeID != gift.ID || gift.Code != r.Code {
			return nil, code.GmOperationConflict, nil
		}
		return replayRedeemedMail(tx, prior)
	}
	if gift.ID < 1 || gift.Code != r.Code {
		return nil, code.GmGiftCodeInvalid, nil
	}
	var used int64
	if err := tx.Model(&model.GiftCodeRedemption{}).Where("code_id = ? AND uid = ?", gift.ID, uid).Count(&used).Error; err != nil {
		return nil, 0, errRedeemFailed
	}
	if used != 0 {
		return nil, code.GmGiftCodeUsed, nil
	}
	var batch model.GiftCodeBatch
	if err := tx.Clauses(clause.Locking{Strength: "SHARE"}).Where("id = ?", gift.BatchID).Limit(1).Find(&batch).Error; err != nil {
		return nil, 0, errRedeemFailed
	}
	now := gtime.Now()
	if !redeemWindowOpen(now, batch, gift) {
		return nil, code.GmGiftCodeExhausted, nil
	}
	var items []model.GiftCodeItem
	if err := tx.Where("code_id = ?", gift.ID).Order("item_id").Find(&items).Error; err != nil {
		return nil, 0, errRedeemFailed
	}
	cfg := MailSettings()
	if len(items) == 0 || len(items) > 10 || len(items) > cfg.MaxItems {
		return nil, code.GmGiftCodeExhausted, nil
	}
	mailReq := &pb.GmMailSendRequest{
		PlayerId: r.PlayerId, RequestId: fmt.Sprintf("giftcode:%d:%d", gift.ID, uid),
		Sender: "系统", Title: "礼包兑换奖励", Content: "礼包兑换成功，请在背包有足够空间时领取附件。", Days: int32(cfg.DefaultDays),
	}
	out := &pb.GiftCodeRedeemResponse{}
	for _, it := range items {
		if it.ItemID <= 0 || it.Count <= 0 {
			return nil, code.GmGiftCodeExhausted, nil
		}
		mailReq.Items = append(mailReq.Items, &pb.MailItem{ItemId: it.ItemID, Count: it.Count})
		out.Items = append(out.Items, &pb.GiftCodeRedeemItem{ItemId: it.ItemID, Count: it.Count})
	}
	// 复用邮件的实时道具和空包容量检查。当前背包即使已满也可以收到邮件。
	if !mailAttachmentsFit("system", mailReq) {
		return nil, code.GmGiftCodeExhausted, nil
	}
	record := model.GiftCodeRedemption{UID: uid, PlayerID: r.PlayerId, CodeID: gift.ID, RequestID: r.RequestId, CreatedAt: now}
	if err := tx.Create(&record).Error; err != nil {
		if isDuplicateEntry(err) || errors.Is(err, gorm.ErrDuplicatedKey) {
			return nil, 0, errRedeemRace
		}
		return nil, 0, errRedeemFailed
	}
	raw, err := proto.Marshal(mailReq)
	if err != nil {
		return nil, 0, errRedeemFailed
	}
	var sent pb.GmMailSendResponse
	// createMail 在当前事务写邮件、附件、收件记录，并且只在最外层提交成功后通知。
	if err := createMail(ctx, "system", mailReq, false, notify, fmt.Sprintf("%x", sha256.Sum256(raw)), &sent); err != nil {
		return nil, 0, errRedeemFailed
	}
	res := tx.Model(&record).Updates(map[string]any{"mail_id": sent.MailId, "player_mail_id": sent.PlayerMailId})
	if res.Error != nil || res.RowsAffected != 1 {
		return nil, 0, errRedeemFailed
	}
	res = tx.Model(&gift).Where("redeemed_count < max_redemptions").UpdateColumn("redeemed_count", gorm.Expr("redeemed_count + 1"))
	if res.Error != nil || res.RowsAffected != 1 {
		return nil, 0, errRedeemFailed
	}
	out.MailId, out.PlayerMailId = sent.MailId, sent.PlayerMailId
	return out, code.OK, nil
}

// redeemWindowOpen 起始时刻含、结束时刻不含；单码和批次截止时间取较早者。
func redeemWindowOpen(now time.Time, b model.GiftCodeBatch, g model.GiftCode) bool {
	return b.Status == "active" && g.Status == "active" && g.RedeemedCount < g.MaxRedemptions &&
		(b.StartsAt == nil || !now.Before(*b.StartsAt)) && (b.EndsAt == nil || now.Before(*b.EndsAt)) &&
		(g.ExpiresAt == nil || now.Before(*g.ExpiresAt))
}

// replayRedeemedMail 附件内容不可变，邮件已读、领取或软删后也按原发放结果返回。
func replayRedeemedMail(tx *gorm.DB, record model.GiftCodeRedemption) (*pb.GiftCodeRedeemResponse, int32, error) {
	var items []model.MailAttachment
	if err := tx.Where("mail_id = ?", record.MailID).Order("item_id").Find(&items).Error; err != nil || len(items) == 0 {
		return nil, 0, errRedeemFailed
	}
	out := &pb.GiftCodeRedeemResponse{MailId: record.MailID, PlayerMailId: record.PlayerMailID}
	for _, it := range items {
		out.Items = append(out.Items, &pb.GiftCodeRedeemItem{ItemId: it.ItemID, Count: it.Count})
	}
	return out, code.OK, nil
}
