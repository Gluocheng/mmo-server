package persistence

import (
	"context"
	"time"
)

const defaultOpTimeout = 2 * time.Second

// burstOpTimeout 是创角和进场查角色的数据库时限。
// 2000 人同时写或读时，2 秒会在队尾被掐掉。
const burstOpTimeout = 5 * time.Second

func opContext(parent context.Context) (context.Context, context.CancelFunc) {
	if parent == nil {
		parent = context.Background()
	}

	timeout := cfg.opTimeout
	if timeout <= 0 {
		timeout = defaultOpTimeout
	}

	return context.WithTimeout(parent, timeout)
}

// burstContext 给出创角和进场查角色用的 5 秒时限。
func burstContext(parent context.Context) (context.Context, context.CancelFunc) {
	if parent == nil {
		parent = context.Background()
	}
	return context.WithTimeout(parent, burstOpTimeout)
}
