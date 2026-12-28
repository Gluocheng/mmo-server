package main

import (
	"fmt"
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
