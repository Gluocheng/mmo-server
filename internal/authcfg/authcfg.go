package authcfg

import (
	"sort"
	"strings"

	cprofile "github.com/cherry-game/cherry/profile"
)

// maxPasswordWorkers 不再单独封顶。工人数由连接池减去 session 工人和余量决定，
// 避免 16 路哈希把 2000 个签发排到 20 秒网关超时。
const reservedConns = 4

// SessionWorkers 返回每个登录节点的 session 工人数。未配置时为 8，上限 16，以免超过单进程 MySQL 连接池。
func SessionWorkers() int {
	n := 8
	if cfg := cprofile.GetConfig("auth"); cfg != nil {
		if v := cfg.GetInt("session_workers", 8); v > 0 {
			n = v
		}
	}
	if n < 1 {
		n = 1
	}
	if n > 16 {
		n = 16
	}
	return n
}

// PasswordWorkersFrom 计算每个登录进程的密码工人数。
// 按可用数据库连接数决定，留给 session 工人和其余数据库调用 4 条连接。
// bcrypt 在事务外，工人平时不占着连接；写账号那一下才从池里取。
// 不再按核数平分，也不再把工人数卡在 16。
func PasswordWorkersFrom(openConns, sessionWorkers int) int {
	if openConns < 1 {
		openConns = 20
	}
	if sessionWorkers < 1 {
		sessionWorkers = 8
	}
	n := openConns - sessionWorkers - reservedConns
	if n < 2 {
		n = 2
	}
	return n
}

// PasswordWorkers 返回本进程应启动的密码工人数。
// 只读 mysql.max_open_conns。游戏服的 game_max_open_conns 不参与，避免登录进程把 bcrypt 工人开到上百。
func PasswordWorkers() int {
	openConns := 20
	if cfg := cprofile.GetConfig("mysql"); cfg != nil {
		if v := cfg.GetInt("max_open_conns", 20); v > 0 {
			openConns = v
		}
	}
	return PasswordWorkersFrom(openConns, SessionWorkers())
}

// EnabledLoginNodeIDs 返回 profile 里启用的登录节点，按 node id 升序。读不到时退回 login-1。
func EnabledLoginNodeIDs() []string {
	raw := cprofile.GetConfig("node").GetConfig("login")
	if raw == nil || raw.LastError() != nil || raw.Size() < 1 {
		return []string{"login-1"}
	}
	ids := make([]string, 0, raw.Size())
	for i := 0; i < raw.Size(); i++ {
		item := raw.GetConfig(i)
		if item == nil || item.LastError() != nil || !item.GetBool("enable") {
			continue
		}
		id := strings.TrimSpace(item.GetString("node_id"))
		if id != "" {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return []string{"login-1"}
	}
	sort.Strings(ids)
	return ids
}
