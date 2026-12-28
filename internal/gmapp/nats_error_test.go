package gmapp

import (
	"strings"
	"testing"
)

// TestNATSErrorRedaction 非法 URL 在解析阶段失败，不能输出其中的标记。
func TestNATSErrorRedaction(t *testing.T) {
	if _, err := connectNATS("nats://bad%GGsecret_MARKER@[invalid"); err == nil || strings.Contains(err.Error(), "secret_MARKER") {
		t.Fatal("NATS 错误未脱敏")
	}
}
