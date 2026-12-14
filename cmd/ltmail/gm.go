package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"
)

var httpClient = &http.Client{Timeout: 30 * time.Second}

// GM 使用 protojson，int64 可能表示为带引号的数字。
type response struct {
	Code                                        *int32
	Message, Status, LastError                  string
	JobID, PlayerMailID, Total, Success, Failed json.Number
}

// request 同时校验 HTTP 状态和 GM 业务码。
func request(path string, body any) (response, error) {
	var out response
	method := http.MethodGet
	var buf bytes.Buffer
	if body != nil {
		method = http.MethodPost
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			return out, err
		}
	}
	req, err := http.NewRequest(method, strings.TrimRight(*gm, "/")+"/gm/mail/"+path, &buf)
	if err != nil {
		return out, err
	}
	req.Header.Set("X-GM-Token", *token)
	req.Header.Set("Content-Type", "application/json")
	r, err := httpClient.Do(req)
	if err != nil {
		return out, err
	}
	defer r.Body.Close()
	if err = json.NewDecoder(r.Body).Decode(&out); err != nil {
		return out, fmt.Errorf("%s HTTP %d: %w", path, r.StatusCode, err)
	}
	if r.StatusCode != 200 || out.Code == nil {
		return out, fmt.Errorf("%s HTTP %d: %s", path, r.StatusCode, out.Message)
	}
	if *out.Code != 0 {
		return out, fmt.Errorf("%s statusCode = %d, %s", path, *out.Code, out.Message)
	}
	return out, nil
}

// send 单发返回收件编号，全服返回任务编号。标题在本轮内唯一。
func send(id int64, title string, item int32) (int64, error) {
	path := "send"
	if id == 0 {
		path = "send-all"
	}
	body := map[string]any{"requestId": title, "playerId": id, "title": title, "content": "压测", "sender": "GM", "days": 7}
	if item != 0 {
		body["items"] = []map[string]int32{{"itemId": item, "count": 1}}
	}
	out, err := request(path, body)
	if err != nil {
		return 0, err
	}
	key := out.PlayerMailID
	if id == 0 {
		key = out.JobID
	}
	v, err := key.Int64()
	if err != nil || v <= 0 {
		return 0, fmt.Errorf("%s 无效编号 %q", path, key)
	}
	return v, nil
}

// broadcast 等待任务终态，避免把入队成功当作投递成功。
func broadcast(title string, item int32, minTotal int64) error {
	start := time.Now()
	id, err := send(0, title, item)
	if err != nil {
		return err
	}
	for time.Since(start) < 10*time.Minute {
		r, err := request(fmt.Sprintf("job?jobId=%d", id), nil)
		if err != nil {
			return err
		}
		job, e := r.JobID.Int64()
		if e != nil || job != id {
			return fmt.Errorf("任务编号不匹配 %s != %d", r.JobID, id)
		}
		switch strings.ToLower(r.Status) {
		case "pending", "running", "queued", "processing", "retrying":
			time.Sleep(500 * time.Millisecond)
			continue
		case "done", "success", "completed", "finished", "succeeded":
			total, a := r.Total.Int64()
			success, b := r.Success.Int64()
			failed, c := r.Failed.Int64()
			fmt.Printf("%s job=%d total=%d success=%d failed=%d wall=%v\n", title, id, total, success, failed, time.Since(start))
			if a == nil && b == nil && c == nil && total >= minTotal && success == total && failed == 0 {
				return nil
			}
		}
		return fmt.Errorf("任务 %d 未达标 status=%s total=%s success=%s failed=%s %s", id, r.Status, r.Total, r.Success, r.Failed, r.LastError)
	}
	return fmt.Errorf("任务 %d 超时", id)
}
