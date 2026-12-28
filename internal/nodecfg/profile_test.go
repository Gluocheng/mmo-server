package nodecfg

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestBrokenProfileRedaction 故意在语法错误位置放置假凭据，原始解析错误不可外传。
func TestBrokenProfileRedaction(t *testing.T) {
	path := filepath.Join(t.TempDir(), "profile.json")
	if err := os.WriteFile(path, []byte(`{"mysql":{"dsn":"secret_MARKER" bad}`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadProfile(path, "test"); err == nil || strings.Contains(err.Error(), "secret_MARKER") {
		t.Fatal("配置解析未安全失败")
	}
}
