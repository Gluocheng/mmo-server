package migrations

import (
	"os"
	"strings"
	"testing"
)

// TestV1Files 要求两份不依赖运行时模型的 SQL，同时保留手工索引和序列初值。
func TestV1Files(t *testing.T) {
	for role, n := range map[string]int{"player": 19, "config": 14} {
		data, err := os.ReadFile(role + "/000001_baseline.up.sql")
		if err != nil {
			t.Error(err)
			continue
		}
		s := string(data)
		if strings.Count(s, "CREATE TABLE ") != n || strings.Contains(s, "\r") {
			t.Errorf("%s 基线表数或换行不符", role)
		}
		if role == "player" {
			for _, required := range []string{"idx_mail_cleanup", "idx_player_bag_slot", "idx_players_uid", "100001"} {
				if !strings.Contains(s, required) {
					t.Error("缺少 " + required)
				}
			}
		} else if strings.Contains(s, "INSERT INTO") {
			t.Error("配置库基线不应写策划内容")
		}
	}
}
