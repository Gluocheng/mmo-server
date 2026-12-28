package main

import (
	"fmt"
	"time"

	message "github.com/cherry-game/cherry/net/parser/pomelo/message"
	"github.com/example/mmo-server/internal/code"
	p "github.com/example/mmo-server/internal/protocol"
)

// checkSkip 首封装备放不下，第二封材料仍须到账。原装备信留给满包测试腾格后重试。
func (s *player) checkSkip(first int64, title string) error {
	second, err := mailer.send(s.id, title+"-material", material)
	if err != nil {
		return err
	}
	var out p.MailBatchResponse
	if err := s.call(*batch, &p.MailRequest{}, &out); err != nil {
		return err
	}
	if len(out.Results) != 2 || out.Results[0].Id != first || out.Results[0].Code != code.BagFull || out.Results[1].Id != second || out.Results[1].Code != 0 || len(out.Bags) != 1 {
		return fmt.Errorf("满包后未正确跳过并领取下一封 %v", &out)
	}
	return nil
}

// checkEdges 使用独立角色，发出领取请求后主动断线，重连仅重试仍未领取的编号。
func checkEdges() error {
	s := player{index: 901}
	defer s.close()
	if err := s.login(); err != nil {
		return err
	}
	before, err := s.balance()
	if err != nil {
		return err
	}
	if err = s.fullBag("edge-" + runID); err != nil {
		return err
	}
	if err = s.checkBalance(before + 1); err != nil {
		return err
	}
	prefix := "resume-" + runID + "-"
	ids := map[int64]bool{}
	// 发送超过一批，确保即使服务端已提交整批，仍有尾页需要处理。
	for i := range 51 {
		id, err := mailer.send(s.id, fmt.Sprintf("%s%d", prefix, i), material)
		if err != nil {
			return err
		}
		ids[id] = true
	}
	if _, err := s.c.Send(message.Request, *batch, &p.MailRequest{}); err != nil {
		return err
	}
	time.Sleep(5 * time.Millisecond)
	s.close()
	time.Sleep(2 * time.Second)
	if err = s.login(); err != nil {
		return err
	}
	pending, err := s.pending(prefix)
	if err != nil {
		return err
	}
	if len(pending) == 0 || len(pending) >= len(ids) {
		return fmt.Errorf("中断后待领取数量异常 %d", len(pending))
	}
	for id := range pending {
		if !ids[id] {
			return fmt.Errorf("出现额外收件编号 %d", id)
		}
	}
	if err = s.checkBalance(before + 52 - len(pending)); err != nil {
		return err
	}
	var out p.MailBatchResponse
	if err = s.call(*batch, &p.MailRequest{}, &out); err != nil {
		return err
	}
	if err = verifyBatch(pending, &out); err != nil {
		return err
	}
	if err = s.checkBalance(before + 52); err != nil {
		return err
	}
	for id := range ids {
		var info p.MailInfo
		if err = s.call("game.mail.detail", &p.MailRequest{Id: id}, &info); err != nil {
			return err
		}
		if info.Id != id || info.ClaimedAt == 0 {
			return fmt.Errorf("收件编号 %d 缺少领取时间", id)
		}
	}
	fmt.Printf("满包跳过与断线续领通过 player=%d prefix=%s 已提交=%d 续领=%d\n", s.id, prefix, 51-len(pending), len(pending))
	return nil
}
