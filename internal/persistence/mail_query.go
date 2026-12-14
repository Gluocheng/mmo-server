package persistence

import (
	"context"
	"github.com/example/mmo-server/internal/gtime"
	"github.com/example/mmo-server/internal/persistence/model"
	"github.com/example/mmo-server/internal/protocol"
	"gorm.io/gorm"
	"time"
)

// mailMillis 将空时间转换为协议约定的零值。
func mailMillis(t *time.Time) int64 {
	if t == nil {
		return 0
	}
	return t.UnixMilli()
}

// mailView 使用联表查询，列表不读取长正文。
type mailView struct {
	model.PlayerMail
	MailType, Sender, Title, Content string
}

// mailViews 在同一页批量装配附件，避免逐封访问数据库。
func mailViews(q *gorm.DB, detail bool) ([]*protocol.MailInfo, error) {
	fields := "player_mails.*, m.mail_type, m.sender, m.title"
	if detail {
		fields += ", m.content"
	}
	var rows []mailView
	if err := q.Select(fields).Joins("JOIN mails m ON m.id = player_mails.mail_id").Scan(&rows).Error; err != nil {
		return nil, err
	}
	ids := make([]int64, 0, len(rows))
	for _, r := range rows {
		if r.HasAttachments {
			ids = append(ids, r.MailID)
		}
	}
	attachments := map[int64][]*protocol.MailItem{}
	if len(ids) > 0 {
		var items []model.MailAttachment
		if err := q.Session(&gorm.Session{NewDB: true}).Where("mail_id IN ?", ids).Order("id").Find(&items).Error; err != nil {
			return nil, err
		}
		for _, a := range items {
			attachments[a.MailID] = append(attachments[a.MailID], &protocol.MailItem{ItemId: a.ItemID, Count: a.Count})
		}
	}
	var result []*protocol.MailInfo
	for _, r := range rows {
		result = append(result, &protocol.MailInfo{Id: r.ID, MailType: r.MailType, Sender: r.Sender, Title: r.Title, Content: r.Content, DeliveredAt: r.DeliveredAt.UnixMilli(), ReadAt: mailMillis(r.ReadAt), ClaimedAt: mailMillis(r.ClaimedAt), ExpireAt: mailMillis(r.ExpireAt), Items: attachments[r.MailID]})
	}
	return result, nil
}

// ListMail 用时间和主键的复合游标分页，同毫秒收取的多封邮件也能完整翻页。
func ListMail(ctx context.Context, playerID, beforeTime, beforeID int64) (*protocol.MailListResponse, error) {
	if beforeTime < 0 || beforeID < 0 || (beforeTime == 0) != (beforeID == 0) {
		return nil, ErrMailInvalid
	}
	q := activeInbox(ctx, playerID)
	if beforeID > 0 {
		t := time.UnixMilli(beforeTime)
		q = q.Where("(delivered_at < ? OR (delivered_at = ? AND player_mails.id < ?))", t, t, beforeID)
	}
	limit := MailSettings().PageSize
	rows, err := mailViews(q.Order("delivered_at DESC, player_mails.id DESC").Limit(limit+1), false)
	if err != nil {
		return nil, err
	}
	more := len(rows) > limit
	if more {
		rows = rows[:limit]
	}
	return &protocol.MailListResponse{Mails: rows, HasMore: more}, nil
}

// PendingMailIDs 按最早投递优先领取，游标允许跳过暂时放不下的邮件。
func PendingMailIDs(ctx context.Context, playerID, afterID int64) ([]int64, bool, error) {
	limit := MailSettings().TakeBatch
	var ids []int64
	err := activeInbox(ctx, playerID).Where("has_attachments = ? AND claimed_at IS NULL AND id > ?", true, afterID).Order("id").Limit(limit+1).Pluck("id", &ids).Error
	more := len(ids) > limit
	if more {
		ids = ids[:limit]
	}
	return ids, more, err
}

// ReadMail 读正文和首次标记已读在同一事务完成。
func ReadMail(ctx context.Context, playerID, id int64) (*protocol.MailInfo, error) {
	var out *protocol.MailInfo
	err := WithinTx(ctx, func(txCtx context.Context) error {
		r, err := lockedMail(txCtx, playerID, id)
		if err != nil {
			return err
		}
		if r.ReadAt == nil {
			if err := DBFromContext(txCtx).Model(&r).Update("read_at", gtime.Now()).Error; err != nil {
				return err
			}
		}
		rows, err := mailViews(activeInbox(txCtx, playerID).Where("player_mails.id = ?", id), true)
		if err != nil {
			return err
		}
		if len(rows) == 0 {
			return ErrMailMissing
		}
		out = rows[0]
		return nil
	})
	return out, err
}

// MailPreview 用于轻量通知，避免读取正文或改变已读状态。
func MailPreview(ctx context.Context, playerID, id int64) (*protocol.MailInfo, error) {
	var r struct{ MailType, Sender, Title string }
	err := activeInbox(ctx, playerID).Select("m.mail_type,m.sender,m.title").Joins("JOIN mails m ON m.id = player_mails.mail_id").Where("player_mails.id = ?", id).Take(&r).Error
	return &protocol.MailInfo{Id: id, Title: r.Title, MailType: r.MailType, Sender: r.Sender}, err
}
