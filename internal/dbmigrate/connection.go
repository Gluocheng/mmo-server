package dbmigrate

import (
	"context"
	"database/sql"
	"net"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/go-sql-driver/mysql"
)

// OpenProfile 仅解析独立单库 profile。两个 DSN 同时配置时直接拒绝，避免误读应用 profile。
func OpenProfile(path, role string, r Release, write bool) (*sql.DB, error) {
	var p struct {
		Env   string `json:"env"`
		MySQL struct {
			Mode      string `json:"schema_mode"`
			DSN       string `json:"dsn"`
			ConfigDSN string `json:"config_dsn"`
		} `json:"mysql"`
	}
	if err := readJSON(path, &p); err != nil {
		return nil, err
	}
	if p.Env != r.Env || (p.MySQL.Mode != "" && p.MySQL.Mode != "versioned") {
		return nil, invalid("profile_binding", "profile.env", "profile 环境或模式错误")
	}
	b, err := r.Target(role)
	if err != nil {
		return nil, err
	}
	dsn, other := p.MySQL.DSN, p.MySQL.ConfigDSN
	if role == "config" {
		dsn, other = other, dsn
	}
	if dsn == "" || other != "" {
		return nil, invalid("profile_binding", "mysql.dsn", "profile 只允许指定目标角色的 DSN")
	}
	return openSingle(dsn, b.Database, write)
}

// openSingle 不保留空闲会话。只有迁移执行驱动需要一次发送多条语句。
func openSingle(dsn, database string, multi bool) (*sql.DB, error) {
	cfg, err := mysqlConfig(dsn, database, multi)
	if err != nil {
		return nil, err
	}
	connector, err := mysql.NewConnector(cfg)
	if err != nil {
		return nil, invalid("dsn", "mysql.dsn", "无法解析 MySQL 连接配置")
	}
	db := sql.OpenDB(connector)
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(0)
	return db, nil
}

// explicitEndpoint 与驱动一样按最后一个斜线及其前最后一个 @ 定位端点，密码可含这两个符号。
// 驱动会补全省略的协议、地址或端口，必须与原始写法比对以阻止回落到默认实例。
func explicitEndpoint(dsn string, cfg *mysql.Config) bool {
	slash := strings.LastIndexByte(dsn, '/')
	if slash < 0 {
		return false
	}
	at := strings.LastIndexByte(dsn[:slash], '@')
	if at < 0 || dsn[at+1:slash] != cfg.Net+"("+cfg.Addr+")" {
		return false
	}
	switch cfg.Net {
	case "tcp", "tcp4", "tcp6":
		host, port, err := net.SplitHostPort(cfg.Addr)
		if err != nil || strings.TrimSpace(host) == "" || net.ParseIP(host).IsUnspecified() {
			return false
		}
		n, err := strconv.ParseUint(port, 10, 16)
		return err == nil && n > 0
	case "unix":
		return path.IsAbs(cfg.Addr) && cfg.Addr != "/" && path.Clean(cfg.Addr) == cfg.Addr
	}
	return false
}

// mysqlConfig 在创建连接器前检查显式端点与库名，并统一读回使用的时间和浮点格式。
func mysqlConfig(dsn, database string, write bool) (*mysql.Config, error) {
	cfg, err := mysql.ParseDSN(dsn)
	if err != nil {
		return nil, invalid("dsn", "mysql.dsn", "无法解析 MySQL 连接配置")
	}
	if !explicitEndpoint(dsn, cfg) {
		return nil, invalid("endpoint", "mysql.endpoint", "必须显式指定主机和端口或 Unix 套接字绝对路径")
	}
	if cfg.DBName != database {
		return nil, invalid("database_mismatch", "database", "连接库名与发布单不符")
	}
	if cfg.User == "" || cfg.MultiStatements || cfg.AllowAllFiles {
		return nil, invalid("dsn", "mysql.dsn", "缺少账号或包含禁止选项")
	}
	// MySQL 驱动会在建连时执行 DSN 附带的会话参数。不得让其先于身份检查执行任意命令。
	for k, v := range cfg.Params {
		if k != "charset" || v != "utf8mb4" {
			return nil, invalid("dsn", "mysql.dsn", "DSN 含未批准的会话参数")
		}
	}
	cfg.Params = map[string]string{"charset": "utf8mb4"}
	cfg.ParseTime = true
	// 配表浮点值须走二进制预处理协议，不能由文本协议提前截断有效位。
	cfg.InterpolateParams = false
	cfg.MultiStatements = write
	cfg.Timeout = 5 * time.Second
	cfg.Logger = &mysql.NopLogger{}
	return cfg, nil
}

// frozenMySQL 规范化建表定义和授权语义均以该小版本冻结，扩展前需重新完成四库对照。
const frozenMySQL = "8.0.46"

// checkServer 将实际实例和清单的版本要求一并绑定，不返回错连目标的信息。
func checkServer(b Binding, uuid, name, version string) error {
	if uuid != b.ServerUUID {
		return invalid("instance_mismatch", "server_uuid", "实例身份与发布单不符")
	}
	if name != b.Database {
		return invalid("database_mismatch", "database", "当前库名与发布单不符")
	}
	if version != frozenMySQL {
		return invalid("mysql_version", "mysql.version", "仅接受已冻结验证的 MySQL "+frozenMySQL)
	}
	return nil
}

// CheckBinding 对真实会话核对数据库和服务端 UUID。调用者只能继续使用这条连接。
func CheckBinding(ctx context.Context, c *sql.Conn, b Binding, write bool) error {
	return checkSession(ctx, c, b, write, write)
}

// checkSession 只读实例也可服务查询，但节点池禁止隐式开启跨请求事务。
func checkSession(ctx context.Context, c *sql.Conn, b Binding, write, requireAuto bool) error {
	var uuid, name, version string
	var ro, super, autocommit bool
	// 历史追加依赖自动提交。首次绑定和锁内复查均读取当前会话，不能用全局默认值代替。
	err := c.QueryRowContext(ctx, "SELECT @@server_uuid,DATABASE(),@@version,@@global.read_only,@@global.super_read_only,@@session.autocommit").Scan(&uuid, &name, &version, &ro, &super, &autocommit)
	if err != nil {
		return err
	}
	if err = checkServer(b, uuid, name, version); err != nil {
		return err
	}
	if write && (ro || super) {
		return invalid("read_only", "mysql.read_only", "禁止向只读实例写入")
	}
	if requireAuto && !autocommit {
		return invalid("autocommit", "session.autocommit", "会话必须启用自动提交（autocommit=1）")
	}
	return nil
}

// LockName 在同一实例上按规范库名互斥，迁移与配表导入共享。名称不超过 64 字符。
func LockName(name string) string { return "mmo:schema:" + digest([]byte(strings.ToLower(name)))[:48] }

// CheckAvailable 只作快速冲突检测，不能替代写前获取同一会话锁。
func CheckAvailable(ctx context.Context, c *sql.Conn, name string) error {
	var busy bool
	if err := c.QueryRowContext(ctx, "SELECT IS_USED_LOCK(?) IS NOT NULL", LockName(name)).Scan(&busy); err != nil {
		return err
	}
	if busy {
		return refused(4, "lock_busy", "schema_lock", "目标库已有迁移或配表导入任务")
	}
	return nil
}

// Acquire 在独占会话上立即尝试获取外锁，NULL 和超时均不视为成功。
func Acquire(ctx context.Context, c *sql.Conn, name string) error {
	var ok int
	if err := c.QueryRowContext(ctx, "SELECT GET_LOCK(?,0)", LockName(name)).Scan(&ok); err != nil {
		return err
	}
	if ok != 1 {
		return refused(4, "lock_busy", "schema_lock", "目标库已有迁移或配表导入任务")
	}
	return nil
}

// Unlock 应在迁移驱动关闭连接前调用。若无法确认解锁，不允许复用原会话。
func Unlock(c *sql.Conn, name string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var ok int
	if err := c.QueryRowContext(ctx, "SELECT RELEASE_LOCK(?)", LockName(name)).Scan(&ok); err != nil || ok != 1 {
		return refused(5, "unlock_unknown", "schema_lock", "解锁结果不明，请复核原会话")
	}
	return nil
}
