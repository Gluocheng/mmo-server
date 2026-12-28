package main

import (
	"crypto/rand"
	"fmt"
	"strconv"
	"time"
)

// send 只允许已按完整角色号核对过的单发，零值绝不隐式切换到全服。
func (s *gmSession) send(id int64, title string, item int32) (int64, error) {
	if id <= 0 {
		return 0, fmt.Errorf("单发角色号无效")
	}
	r, err := s.deliver(id, title, item)
	if err != nil {
		return 0, err
	}
	v, _ := positiveID(r.PlayerMailID)
	return v, nil
}

// deliver 每次造数只提交一次。结果不明时保留原号供人工核对，禁止自动换号补发。
func (s *gmSession) deliver(id int64, title string, item int32) (response, error) {
	var empty response
	if err := s.verify(); err != nil {
		return empty, err
	}
	path := "/gm/mail/send-all"
	body := map[string]any{"title": title, "content": "压测", "sender": "GM", "days": 7}
	if id != 0 {
		path = "/gm/mail/send"
		player := strconv.FormatInt(id, 10)
		got, e := s.request("/gm/player?playerId="+player, nil)
		if e != nil {
			return empty, e
		}
		if got.TargetID != s.TargetID || len(got.List) != 1 || got.List[0].PlayerID != player || got.List[0].Name == "" || got.List[0].Deleted == nil || *got.List[0].Deleted {
			return empty, fmt.Errorf("角色身份或目标核对失败")
		}
		body["playerId"] = player
	}
	if item != 0 {
		body["items"] = []map[string]int32{{"itemId": item, "count": 1}}
	}
	// 标准随机 UUID v4，加上已独立确认的目标前缀。
	var b [16]byte
	rand.Read(b[:])
	b[6], b[8] = b[6]&0x0f|0x40, b[8]&0x3f|0x80
	key := fmt.Sprintf("%s:%x-%x-%x-%x-%x", s.TargetID, b[:4], b[4:6], b[6:8], b[8:10], b[10:])
	body["requestId"] = key
	out, err := s.request(path, body)
	if err != nil {
		return empty, fmt.Errorf("requestId=%s: %w", key, err)
	}
	_, mail := positiveID(out.MailID)
	_, personal := positiveID(out.PlayerMailID)
	_, all := positiveID(out.JobID)
	if !mail || id == 0 && (!all || out.PlayerMailID != "" && out.PlayerMailID != "0") || id != 0 && (!personal || out.JobID != "" && out.JobID != "0") {
		return empty, fmt.Errorf("requestId=%s 回执编号缺失或范围冲突，请核对", key)
	}
	return out, nil
}

// broadcast 等待任务终态，确保跟踪的是原目标、原邮件和原任务。
func (s *gmSession) broadcast(title string, item int32, minTotal int64) error {
	start := time.Now()
	sent, err := s.deliver(0, title, item)
	if err != nil {
		return err
	}
	for time.Since(start) < 10*time.Minute {
		r, err := s.request("/gm/mail/job?jobId="+sent.JobID, nil)
		if err != nil {
			return err
		}
		if r.TargetID != s.TargetID || r.JobID != sent.JobID || r.MailID != sent.MailID {
			return fmt.Errorf("任务目标或编号不匹配")
		}
		switch r.Status {
		case "pending", "running", "retrying":
			time.Sleep(500 * time.Millisecond)
			continue
		case "completed":
			total, a := strconv.ParseInt(r.Total, 10, 64)
			success, b := strconv.ParseInt(r.Success, 10, 64)
			if a == nil && b == nil && total >= minTotal && success == total && r.Failed == "0" {
				fmt.Printf("%s job=%s total=%d success=%d failed=0 wall=%v\n", title, sent.JobID, total, success, time.Since(start))
				return nil
			}
		}
		return fmt.Errorf("任务 %s 投递未达标，请核对", sent.JobID)
	}
	return fmt.Errorf("任务 %s 超时", sent.JobID)
}
