package main

import (
	"fmt"
	"github.com/example/mmo-server/internal/code"
	p "github.com/example/mmo-server/internal/protocol"
	"strings"
	"time"
)

const material = 1002

// scenario 将造数、并发请求和事后校验分开，避免背包查询污染领取延迟。
func scenario(k int, ps []player) error {
	label := fmt.Sprintf("LT%d", k)
	prefix := label + "-" + runID + "-"
	n := len(ps)
	switch k {
	case 25, 28:
		if k == 25 {
			if err := parallel("LT25 造数", n, 0, func(i int) error {
				_, err := mailer.send(ps[i].id, fmt.Sprintf("%s%d", prefix, i), 0)
				return err
			}); err != nil {
				return err
			}
		} else {
			if err := parallel("LT28 全服任务", 1, 0, func(int) error { return mailer.broadcast(prefix, 0, 10000) }); err != nil {
				return err
			}
		}
		return parallel(label+" 查询", n, 0, func(i int) error {
			var list p.MailListResponse
			if err := ps[i].call("game.mail.list", &p.MailListRequest{}, &list); err != nil {
				return err
			}
			title := prefix
			if k == 25 {
				title += fmt.Sprint(i)
			}
			for _, m := range list.Mails {
				if m.Title == title && m.Id > 0 {
					return nil
				}
			}
			return fmt.Errorf("首屏缺少 %s", title)
		})
	case 30, 31:
		return reconnect(k, &ps[0], prefix)
	}
	expected := 1
	if k == 29 {
		expected = 50
		if *seed != "" {
			prefix = *seed
		} else {
			for i := range expected {
				if err := mailer.broadcast(fmt.Sprintf("%s%02d", prefix, i), material, int64(n)); err != nil {
					return err
				}
			}
		}
	}
	before := make([]int, n)
	ids := make([]int64, n)
	sets := make([]map[int64]bool, n)
	if err := parallel(label+" 准备", n, 0, func(i int) error {
		s := &ps[i]
		count, err := s.balance()
		if err != nil {
			return err
		}
		before[i] = count
		if k == 29 {
			sets[i], err = s.pending(prefix)
			if err == nil && len(sets[i]) != expected {
				return fmt.Errorf("待领 %d，预期 %d", len(sets[i]), expected)
			}
		} else {
			ids[i], err = mailer.send(s.id, fmt.Sprintf("%s%d", prefix, i), material)
		}
		return err
	}); err != nil {
		return err
	}
	var err error
	switch k {
	case 26:
		err = parallel(label, n, 0, func(i int) error { return ps[i].claim(ids[i]) })
	case 27:
		err = parallel(label, 100, code.MailClaimed, func(int) error { return ps[0].claim(ids[0]) })
	case 29:
		err = parallel(label, n, 0, func(i int) error {
			var rsp p.MailBatchResponse
			if err := ps[i].call(*batch, &p.MailRequest{Id: 0}, &rsp); err != nil {
				return err
			}
			return verifyBatch(sets[i], &rsp)
		})
	}
	if err != nil {
		return err
	}
	return parallel(label+" 背包复核", n, 0, func(i int) error { return ps[i].checkBalance(before[i] + expected) })
}

// pending 按双字段游标翻页，拒绝重复记录和不前进的游标。
func (s *player) pending(prefix string) (map[int64]bool, error) {
	ids := map[int64]bool{}
	req := &p.MailListRequest{}
	for {
		var list p.MailListResponse
		if err := s.call("game.mail.list", req, &list); err != nil {
			return nil, err
		}
		for _, m := range list.Mails {
			if strings.HasPrefix(m.Title, prefix) && m.ClaimedAt == 0 {
				if m.Id <= 0 || ids[m.Id] {
					return nil, fmt.Errorf("无效或重复收件编号 %d", m.Id)
				}
				ids[m.Id] = true
			}
		}
		if !list.HasMore {
			return ids, nil
		}
		if len(list.Mails) == 0 {
			return nil, fmt.Errorf("空页仍有后续")
		}
		last := list.Mails[len(list.Mails)-1]
		if req.BeforeId != 0 && (last.DeliveredAt > req.BeforeTime || last.DeliveredAt == req.BeforeTime && last.Id >= req.BeforeId) {
			return nil, fmt.Errorf("游标未前进")
		}
		req.BeforeTime, req.BeforeId = last.DeliveredAt, last.Id
	}
}

// verifyBatch 校验每个收件编号恰好成功一次。
func verifyBatch(ids map[int64]bool, r *p.MailBatchResponse) error {
	if r.HasMore || len(r.Results) != len(ids) {
		return fmt.Errorf("一键领取返回 %d 条 hasMore=%t", len(r.Results), r.HasMore)
	}
	seen := map[int64]bool{}
	for _, v := range r.Results {
		if v.Code != 0 || !ids[v.Id] || seen[v.Id] {
			return fmt.Errorf("一键领取异常 id=%d code=%d", v.Id, v.Code)
		}
		seen[v.Id] = true
	}
	return nil
}

// claim 同时处理网关错误和包内业务码。
func (s *player) claim(id int64) error {
	var r p.MailTakeResult
	if err := s.call(*take, &p.MailRequest{Id: id}, &r); err != nil {
		return err
	}
	if r.Code != 0 {
		return fmt.Errorf("statusCode = %d, id=%d", r.Code, id)
	}
	if r.Id != id {
		return fmt.Errorf("领取响应 id=%d 期望 %d", r.Id, id)
	}
	return nil
}

// balance 合计材料背包内所有同类堆叠。
func (s *player) balance() (int, error) {
	var bag p.BagListResponse
	if err := s.call("game.bag.list", &p.BagListRequest{BagType: 3}, &bag); err != nil {
		return 0, err
	}
	count := 0
	for _, v := range bag.Items {
		if v.ItemId == material {
			count += int(v.Count)
		}
	}
	return count, nil
}

// checkBalance 用实物增量识别重复发放或漏发。
func (s *player) checkBalance(want int) error {
	got, err := s.balance()
	if err != nil {
		return err
	}
	if got != want {
		return fmt.Errorf("角色 %d 道具 %d，期望 %d", s.id, got, want)
	}
	return nil
}

// reconnect 离线收信或领取后立即断线，重登检查持久化；故障注入由服务端测试负责。
func reconnect(k int, s *player, title string) error {
	before, err := s.balance()
	if err != nil {
		return err
	}
	if k == 30 {
		if err := parallel("LT30 满包重试", 1, 0, func(int) error { return s.fullBag(title + "full") }); err != nil {
			return err
		}
		s.close()
		time.Sleep(2 * time.Second)
	}
	id, err := mailer.send(s.id, title, material)
	if err != nil {
		return err
	}
	if k == 31 {
		if err = parallel("LT31 断线前领取", 1, 0, func(int) error { return s.claim(id) }); err != nil {
			return err
		}
		s.close()
		time.Sleep(2 * time.Second)
	}
	if err = s.login(); err != nil {
		return err
	}
	if k == 30 {
		if err = parallel("LT30 离线投递后领取", 1, 0, func(int) error { return s.claim(id) }); err != nil {
			return err
		}
	} else if err = s.claim(id); status(err) != code.MailClaimed {
		return fmt.Errorf("重登重复领取未被拒绝: %v", err)
	}
	return s.checkBalance(before + 1)
}

// fullBag 用不可堆叠的装备占满空格，失败后腾出一格重领同一封邮件。
func (s *player) fullBag(title string) error {
	const item = 2001
	var bag p.BagListResponse
	if err := s.call("game.bag.list", &p.BagListRequest{BagType: 4}, &bag); err != nil {
		return err
	}
	// 仅在专用空装备包造数，防止按物品编号清理到原有装备。
	if len(bag.Items) != 0 {
		return fmt.Errorf("LT30 需要空装备包")
	}
	// 普通背包接口单次最多操作一栈，装备只能逐件增删。
	for range 32 {
		if err := s.call("game.bag.add", &p.BagAddRequest{ItemId: item, Count: 1, BagType: 4}, nil); err != nil {
			return err
		}
	}
	id, err := mailer.send(s.id, title, item)
	if err != nil {
		return err
	}
	if err = s.claim(id); status(err) != code.BagFull {
		return fmt.Errorf("满包未返回 BagFull: %v", err)
	}
	if *edges {
		if err := s.checkSkip(id, title); err != nil {
			return err
		}
	}
	remove := func(n int32) error {
		return s.call("game.bag.remove", &p.BagRemoveRequest{ItemId: item, Count: n, BagType: 4}, nil)
	}
	if err = remove(1); err != nil {
		return err
	}
	if err = s.claim(id); err != nil {
		return err
	}
	for range 32 {
		if err := remove(1); err != nil {
			return err
		}
	}
	return nil
}
