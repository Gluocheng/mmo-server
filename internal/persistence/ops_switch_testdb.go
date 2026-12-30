package persistence

import (
	"testing"

	cprofile "github.com/cherry-game/cherry/profile"
)

// 仅配合内存库使用，避免测试初始化 Cherry 全局 profile 后污染其他用例。
var switchTestProfile *cprofile.Config

// UseOpsSwitchKeysForTest 为当前内存库提供临时 gm 段，仍经真实配置解析和登记校验。
func UseOpsSwitchKeysForTest(t *testing.T, keys ...string) {
	t.Helper()
	if !memoryTest || db == nil || db.Dialector.Name() != "sqlite" {
		t.Fatal("请先初始化隔离内存库")
	}
	old := switchTestProfile
	switchTestProfile = cprofile.Wrap(map[string]any{"ops": map[string]any{"switch_keys": keys}})
	t.Cleanup(func() { switchTestProfile = old })
}
