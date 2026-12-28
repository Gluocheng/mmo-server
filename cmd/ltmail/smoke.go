package main

import (
	"fmt"
	"time"

	msg "github.com/cherry-game/cherry/net/parser/pomelo/message"
	p "github.com/example/mmo-server/internal/protocol"
)

// checkInbox 仅使用专属测试角色，避免干扰批量压测的收件数量。
func checkInbox() error {
	s := player{index: 900}
	defer s.close()
	if err := s.login(); err != nil {
		return err
	}
	summary := func() (*p.MailSummary, error) {
		var out p.MailSummary
		err := s.call("game.mail.summary", &p.None{}, &out)
		return &out, err
	}
	before, err := summary()
	if err != nil {
		return err
	}
	title := "smoke-" + runID
	arrived := make(chan int64, 1)
	changed := make(chan int64, 4)
	s.c.On("onMailNew", func(m *msg.Message) {
		var info p.MailInfo
		if s.c.Serializer().Unmarshal(m.Data, &info) == nil && info.Title == title {
			select {
			case arrived <- info.Id:
			default:
			}
		}
	})
	s.c.On("onMailChange", func(m *msg.Message) {
		var info p.MailSummary
		if s.c.Serializer().Unmarshal(m.Data, &info) == nil {
			select {
			case changed <- info.Unread:
			default:
			}
		}
	})
	id, err := mailer.send(s.id, title, 0)
	if err != nil {
		return err
	}
	// 分别检查新信与角标，允许两种推送顺序不同。
	for _, check := range []struct {
		ch   chan int64
		want int64
		name string
	}{{arrived, id, "新邮件"}, {changed, before.Unread + 1, "角标"}} {
		select {
		case got := <-check.ch:
			if got != check.want {
				return fmt.Errorf("%s=%d 期望 %d", check.name, got, check.want)
			}
		case <-time.After(5 * time.Second):
			return fmt.Errorf("%s推送超时", check.name)
		}
	}
	req := &p.MailRequest{Id: id}
	var detail p.MailInfo
	if err := s.call("game.mail.detail", req, &detail); err != nil {
		return err
	}
	if detail.ReadAt == 0 || detail.Content != "压测" || detail.Id != id {
		return fmt.Errorf("正文或已读状态错误")
	}
	var removed p.MailDeleteResponse
	if err := s.call("game.mail.delete", req, &removed); err != nil {
		return err
	}
	after, err := summary()
	if err != nil {
		return err
	}
	if removed.Deleted != 1 || after.Unread != before.Unread || after.Pending != before.Pending {
		return fmt.Errorf("删除后角标未恢复")
	}
	fmt.Println("邮箱推送、角标、阅读和删除通过")
	return nil
}
