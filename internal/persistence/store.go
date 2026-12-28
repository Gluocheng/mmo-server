package persistence

import (
	"context"
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	clog "github.com/cherry-game/cherry/logger"
	cprofile "github.com/cherry-game/cherry/profile"
	"github.com/example/mmo-server/internal/dbmigrate"
	"github.com/example/mmo-server/internal/gtime"
	"github.com/redis/go-redis/v9"
	"gorm.io/driver/mysql"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

type config struct {
	mysqlDSN         string
	maxOpenConn      int
	maxIdleConn      int
	gameMaxOpenConn  int
	cacheTTL         time.Duration
	opTimeout        time.Duration
	accessTTL        time.Duration
	refreshTTL       time.Duration
	loginFailLimit   int
	loginFailWindow  time.Duration
	loginBlockTTL    time.Duration
	deviceSessionTTL time.Duration
	keyPrefix        string
	maxCharacters    int
}

// defaultMaxCharacters 是单账号最大未删除角色数的默认值。
const defaultMaxCharacters = 3

var (
	memoryTest bool
	schemaOnce sync.Once
	policy     dbmigrate.Policy
	schemaErr  error
	schemaFile string
	once       sync.Once
	initErr    error
	db         *gorm.DB
	cfgOnce    sync.Once
	cfgInitErr error
	cfgDB      *gorm.DB
	rdb        *redis.Client
	cfg        config
	// useGamePool 为真时，玩家库连接池用 game_max_open_conns。游戏服和 GM 在 Init 前打开。
	useGamePool bool
)

// ConfigureSchema 在加载节点 profile 后冻结数据库模式。只配置策略，不访问外部服务。
// 延迟入口也会走相同的检查，版本化模式缺少发布单时失败关闭。
func ConfigureSchema(releaseFile string) error {
	schemaOnce.Do(func() {
		if cprofile.Env() == "" {
			schemaErr = fmt.Errorf("未加载数据库 profile")
			return
		}
		schemaFile = releaseFile
		mode := cprofile.GetConfig("mysql").GetString("schema_mode", "")
		policy, schemaErr = dbmigrate.ResolvePolicy(cprofile.Env(), mode, os.Getenv("MMO_DEPLOY_ENV"), releaseFile)
	})
	if releaseFile != "" && releaseFile != schemaFile {
		return fmt.Errorf("进程内禁止切换发布单")
	}
	return schemaErr
}

// Init 对业务库和 Redis 一次性初始化，仅开发模式执行自动迁移。
func Init() error {
	// 测试库由测试助手显式标记。即使未注入 Redis 也不能尝试真实服务或缓存一次失败。
	if memoryTest {
		if db == nil || rdb == nil {
			return fmt.Errorf("内存测试库未注入 Redis")
		}
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		if rdb.Ping(ctx).Err() != nil {
			return fmt.Errorf("测试 Redis 不可用")
		}
		return nil
	}
	once.Do(func() {
		if initErr = ConfigureSchema(""); initErr != nil {
			return
		}
		cfg = loadConfig()
		if cfg.mysqlDSN == "" {
			initErr = fmt.Errorf("mysql.dsn is empty in profile")
			return
		}

		rcfg := cprofile.GetConfig("redis")
		address := strings.TrimSpace(rcfg.GetString("address", ""))
		if policy.Auto() && address == "" {
			address = "127.0.0.1:6379"
		}
		host, port, e := net.SplitHostPort(address)
		number, badPort := strconv.ParseUint(port, 10, 16)
		if e != nil || badPort != nil || number == 0 || strings.TrimSpace(host) == "" || net.ParseIP(host).IsUnspecified() {
			initErr = fmt.Errorf("redis.address 必须指定主机和端口")
			return
		}
		openN, idleN := cfg.maxOpenConn, cfg.maxIdleConn
		if useGamePool {
			// 游戏服突发查角色要同时握住这些连接，空闲数跟打开数对齐，避免队尾把连接还回去再等。
			openN = cfg.gameMaxOpenConn
			idleN = openN
		}
		gdb, err := openMySQL("player", cfg.mysqlDSN, openN, idleN)
		if err != nil {
			initErr = err
			return
		}
		sqlDB, err := gdb.DB()
		if err != nil {
			initErr = err
			return
		}

		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()

		rdb = redis.NewClient(&redis.Options{
			Addr:         address,
			Password:     rcfg.GetString("password", ""),
			DB:           rcfg.GetInt("db", 0),
			PoolSize:     rcfg.GetInt("pool_size", 16),
			DialTimeout:  time.Duration(rcfg.GetInt("dial_timeout", 3)) * time.Second,
			ReadTimeout:  time.Duration(rcfg.GetInt("read_timeout", 2)) * time.Second,
			WriteTimeout: time.Duration(rcfg.GetInt("write_timeout", 2)) * time.Second,
		})
		if err = rdb.Ping(ctx).Err(); err != nil {
			_ = rdb.Close()
			rdb = nil
			_ = sqlDB.Close()
			initErr = fmt.Errorf("Redis 连接失败")
			return
		}
		if policy.Auto() {
			err = autoMigrateModels(gdb.WithContext(ctx))
		}
		if err != nil {
			_ = rdb.Close()
			rdb = nil
			_ = sqlDB.Close()
			initErr = fmt.Errorf("业务库开发迁移失败")
			return
		}
		gtime.LoadBiasFromRedis(ctx, rdb, cfg.keyPrefix)
		db = gdb
		clog.Infof("persistence: player pool open=%d idle=%d game_pool=%v", openN, idleN, useGamePool)
	})
	return initErr
}

func loadConfig() config {
	my := cprofile.GetConfig("mysql")
	rd := cprofile.GetConfig("redis")
	player := cprofile.GetConfig("player")
	maxCharacters := player.GetInt("max_characters", 3)
	if maxCharacters < 1 {
		maxCharacters = 1
	}
	gameOpen := my.GetInt("game_max_open_conns", 100)
	if gameOpen < 1 {
		gameOpen = 100
	}
	return config{
		mysqlDSN:         my.GetString("dsn", ""),
		maxOpenConn:      my.GetInt("max_open_conns", 20),
		maxIdleConn:      my.GetInt("max_idle_conns", 10),
		gameMaxOpenConn:  gameOpen,
		cacheTTL:         time.Duration(rd.GetInt("cache_ttl_seconds", 600)) * time.Second,
		opTimeout:        time.Duration(rd.GetInt("op_timeout_seconds", 2)) * time.Second,
		accessTTL:        time.Duration(rd.GetInt("access_ttl_seconds", 900)) * time.Second,
		refreshTTL:       time.Duration(rd.GetInt("refresh_ttl_seconds", rd.GetInt("token_ttl_seconds", 86400))) * time.Second,
		loginFailLimit:   rd.GetInt("login_fail_limit", 5),
		loginFailWindow:  time.Duration(rd.GetInt("login_fail_window_seconds", 300)) * time.Second,
		loginBlockTTL:    time.Duration(rd.GetInt("login_block_seconds", 600)) * time.Second,
		deviceSessionTTL: time.Duration(rd.GetInt("device_session_ttl_seconds", 7200)) * time.Second,
		keyPrefix:        rd.GetString("key_prefix", "mmo"),
		maxCharacters:    maxCharacters,
	}
}

func CacheTTL() time.Duration {
	return cfg.cacheTTL
}

// UseGamePool 让随后的 Init 使用 mysql.game_max_open_conns。
// 游戏服和 GM 在 Init 之前调用。登录服不调用，继续用 max_open_conns，避免密码工人跟着变多。
func UseGamePool() {
	useGamePool = true
}

func KeyPrefix() string {
	return cfg.keyPrefix
}

func AccessTTL() time.Duration {
	return cfg.accessTTL
}

func RefreshTTL() time.Duration {
	return cfg.refreshTTL
}

func LoginFailLimit() int {
	return cfg.loginFailLimit
}

func LoginFailWindow() time.Duration {
	return cfg.loginFailWindow
}

func LoginBlockTTL() time.Duration {
	return cfg.loginBlockTTL
}

func DeviceSessionTTL() time.Duration {
	return cfg.deviceSessionTTL
}

// MaxCharacters 返回单账号可持有的最大未删除角色数，默认 3，最少 1。
// 未通过 Init 加载配置时（如单测）返回默认值，避免零值导致上限误拦截。
func MaxCharacters() int {
	if cfg.maxCharacters < 1 {
		return defaultMaxCharacters
	}
	return cfg.maxCharacters
}

// DB 返回玩家库 GORM 实例（会先 Init）。
func DB() (*gorm.DB, error) {
	if err := ensureDB(); err != nil {
		return nil, err
	}
	return db, nil
}

// ConfigDB 首次调用时独立校验配置库，仅在开发模式迁移 cfg_*。
// 登录节点不要调用。单测里两个句柄指向同一个 sqlite。
func ConfigDB() (*gorm.DB, error) {
	cfgOnce.Do(func() {
		if cfgDB != nil {
			return
		}
		if cfgInitErr = ConfigureSchema(""); cfgInitErr != nil {
			return
		}
		// 目录可能独立或与 Init 并发首次访问，不能读取业务库初始化时才写入的 cfg。
		my := cprofile.GetConfig("mysql")
		dsn := my.GetString("config_dsn", "")
		maxOpen := my.GetInt("config_max_open_conns", 4)
		maxIdle := my.GetInt("config_max_idle_conns", 2)
		if dsn == "" {
			cfgInitErr = fmt.Errorf("mysql.config_dsn is empty in profile")
			return
		}
		if maxOpen < 1 {
			maxOpen = 4
		}
		if maxIdle < 1 || maxIdle > maxOpen {
			maxIdle = maxOpen
		}
		gdb, err := openMySQL("config", dsn, maxOpen, maxIdle)
		if err != nil {
			cfgInitErr = err
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if policy.Auto() {
			err = autoMigrateConfig(gdb.WithContext(ctx))
		}
		if err != nil {
			if sqlDB, dbErr := gdb.DB(); dbErr == nil {
				_ = sqlDB.Close()
			}
			cfgInitErr = fmt.Errorf("配置库开发迁移失败")
			return
		}
		cfgDB = gdb
	})
	if cfgInitErr != nil {
		return nil, cfgInitErr
	}
	if cfgDB == nil {
		return nil, fmt.Errorf("config db unavailable")
	}
	return cfgDB, nil
}

// openMySQL 打开一个 MySQL 连接并套上连接池上限。
func openMySQL(role, dsn string, maxOpen, maxIdle int) (*gorm.DB, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	sqlDB, err := policy.OpenNodePool(ctx, role, dsn)
	if err != nil {
		return nil, err
	}
	sqlDB.SetMaxOpenConns(maxOpen)
	sqlDB.SetMaxIdleConns(maxIdle)
	sqlDB.SetConnMaxLifetime(time.Hour)
	gdb, err := gorm.Open(mysql.New(mysql.Config{Conn: sqlDB, SkipInitializeWithVersion: !policy.Auto()}), &gorm.Config{
		DisableAutomaticPing: true, Logger: logger.Default.LogMode(logger.Silent),
	})
	if err != nil {
		sqlDB.Close()
		return nil, fmt.Errorf("初始化数据库句柄失败")
	}
	return gdb, nil
}

// SaveTimeBias 将游戏时间偏置写入 Redis 并更新本进程；Redis 不可用则失败。
func SaveTimeBias(ctx context.Context, sec int64) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if sec < 0 {
		sec = 0
	}
	if rdb == nil {
		return fmt.Errorf("redis unavailable")
	}
	return gtime.SaveBiasToRedis(ctx, rdb, KeyPrefix(), sec)
}
