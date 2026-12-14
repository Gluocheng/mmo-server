package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/example/mmo-server/internal/code"
	p "github.com/example/mmo-server/internal/protocol"
)

// TestDuplicate 只有一次成功且其余全为已领取才算通过。
func TestDuplicate(t *testing.T) {
	for _, success := range []int{0, 1, 2} {
		err := parallel("重复领取", 100, code.MailClaimed, func(i int) error {
			if i < success {
				return nil
			}
			return fmt.Errorf("[route = game.mail.take, statusCode = 40073, req = id:1]")
		})
		if (err == nil) != (success == 1) {
			t.Fatalf("成功数 %d: %v", success, err)
		}
	}
}

// TestBatch 防止数量相同却重复、串号或部分失败。
func TestBatch(t *testing.T) {
	ids := map[int64]bool{1: true, 2: true}
	r := &p.MailBatchResponse{Results: []*p.MailTakeResult{{Id: 2}, {Id: 1}}}
	if err := verifyBatch(ids, r); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []*p.MailTakeResult{{Id: 2}, {Id: 3}, {Id: 1, Code: code.BagFull}} {
		r.Results[1] = bad
		if verifyBatch(ids, r) == nil {
			t.Fatal(bad)
		}
	}
}

// TestGM 模拟真实路径和混合整数格式，拒绝投递不足及部分失败。
func TestGM(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-GM-Token") != *token {
			t.Error("令牌错误")
		}
		switch r.Method + " " + r.RequestURI {
		case "POST /gm/mail/send":
			fmt.Fprint(w, `{"code":0,"mailId":2,"playerMailId":"42"}`)
		case "POST /gm/mail/send-all":
			fmt.Fprint(w, `{"code":0,"jobId":"6"}`)
		case "GET /gm/mail/job?jobId=6":
			fmt.Fprint(w, `{"code":0,"jobId":6,"status":"completed","success":"10000","total":10000,"failed":"0"}`)
		default:
			http.Error(w, "路径错误", 404)
		}
	}))
	defer server.Close()
	old := *gm
	*gm = server.URL
	defer func() { *gm = old }()
	if id, err := send(10, "test", material); err != nil || id != 42 {
		t.Fatalf("id=%d err=%v", id, err)
	}
	if err := broadcast("test", 0, 10000); err != nil {
		t.Fatal(err)
	}
	if err := broadcast("test", 0, 10001); err == nil {
		t.Fatal("未拒绝目标不足")
	}
}
