package dbmigrate

import (
	"context"
	"database/sql"
	"encoding/json"
)

// PlayerTarget 仅公开环境和不可逆标识，避免把真实库名、实例信息透传给控制台。
type PlayerTarget struct{ Environment, ID string }

// pinPlayer 在任何开发表访问前锁定首条玩家库连接，重连不得漂移。
func (p Policy) pinPlayer(ctx context.Context, c *sql.Conn, name string) error {
	var uuid, actual string
	var auto bool
	if err := c.QueryRowContext(ctx, "SELECT @@server_uuid,DATABASE(),@@session.autocommit").Scan(&uuid, &actual, &auto); err != nil {
		return err
	}
	if !auto {
		return invalid("autocommit", "session.autocommit", "开发连接必须启用自动提交")
	}
	if p.player == nil || name == "" || actual != name || !uuidFormat.MatchString(uuid) {
		return wrongPlayer()
	}
	b := Binding{ServerUUID: uuid, Database: name}
	p.player.CompareAndSwap(nil, &b)
	if *p.player.Load() != b {
		return wrongPlayer()
	}
	return nil
}

// wrongPlayer 不区分库名与实例差异，避免从外部反推绑定信息。
func wrongPlayer() error {
	return invalid("player_target", "mysql", "无法核实玩家库身份或写入状态")
}

// PlayerTargetOn 必须传入实际执行业务的事务，不能在池上另借一条连接核验。
func (p Policy) PlayerTargetOn(ctx context.Context, tx interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}) (PlayerTarget, error) {
	env, b := p.release.Env, p.release.Player
	if p.auto {
		if p.player == nil || p.player.Load() == nil {
			return PlayerTarget{}, wrongPlayer()
		}
		env, b = "mmo-dev", *p.player.Load()
	}
	var uuid, name, version string
	var ro, super, auto, sessionRO bool
	if env == "" || tx == nil || tx.QueryRowContext(ctx, "SELECT @@server_uuid,DATABASE(),@@version,@@global.read_only,@@global.super_read_only,@@session.autocommit,@@session.transaction_read_only").Scan(&uuid, &name, &version, &ro, &super, &auto, &sessionRO) != nil ||
		!auto || ro || super || sessionRO || !uuidFormat.MatchString(uuid) || name == "" || uuid != b.ServerUUID || name != b.Database || (!p.auto && checkServer(b, uuid, name, version) != nil) {
		return PlayerTarget{}, wrongPlayer()
	}
	// 固定顺序的 UTF-8 JSON 数组提供无歧义的字段边界。标识不依赖路由和配置库。
	raw, _ := json.Marshal([3]string{env, uuid, name})
	return PlayerTarget{Environment: env, ID: digest(raw)}, nil
}
