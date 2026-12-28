package gmapp

import (
	"fmt"
	"net/http"
	"strings"

	clog "github.com/cherry-game/cherry/logger"
	"github.com/example/mmo-server/internal/nodecfg"
	"github.com/example/mmo-server/internal/persistence"
	"github.com/nats-io/nats.go"
)

// GM 节点信息（硬编码，后续可从配置读取）。
const (
	gmNodeID   = "gm-1"
	gmNodeType = "gm"
)

// App GM 独立进程：HTTP 管理接口，通过 NATS 与 game 节点通信。
type App struct {
	releaseFile   string
	natsConn      *nats.Conn
	httpAddr      string
	natsAddr      string
	natsPrefix    string
	gameNodeID    string
	loginNodeID   string
	token         string
	profilePath   string
	bootstrapUser string
	bootstrapPass string
	remoteSubject string // NATS subject: cherry-{prefix}.remote.game.{gameNodeID}
	sourcePath    string // ClusterPacket: {gmNodeID}.gm.config（health 展示）
	targetPath    string // ClusterPacket: {gameNodeID}.gm.config（health 展示）
}

// New 创建 GM 应用实例。token 为空时除公开接口外须登录会话。
func New(httpAddr, natsAddr, natsPrefix, gameNodeID, token string) *App {
	return &App{
		httpAddr:    httpAddr,
		natsAddr:    natsAddr,
		natsPrefix:  natsPrefix,
		gameNodeID:  gameNodeID,
		loginNodeID: "login-1",
		token:       token,
	}
}

// SetProfile 设置 cluster profile 路径与空表种子管理员。
func (a *App) SetProfile(path, bootstrapUser, bootstrapPass string) {
	a.profilePath = path
	a.bootstrapUser = bootstrapUser
	a.bootstrapPass = bootstrapPass
}

// SetReleaseFile 指定版本化模式独立挂载的发布单。
func (a *App) SetReleaseFile(path string) { a.releaseFile = path }

// SetLoginNode 设置热更新游戏时间时通知的 login 节点 ID。
func (a *App) SetLoginNode(id string) {
	id = strings.TrimSpace(id)
	if id != "" {
		a.loginNodeID = id
	}
}

// Run 启动 GM 进程：加载 profile、连接 MySQL/Redis 与 NATS，再启动 HTTP。
func (a *App) Run() error {
	if a.profilePath == "" {
		a.profilePath = "configs/mmo-cluster.json"
	}
	if _, err := nodecfg.LoadProfile(a.profilePath, gmNodeID); err != nil {
		return fmt.Errorf("gm profile: %w", err)
	}
	if err := persistence.ConfigureSchema(a.releaseFile); err != nil {
		return fmt.Errorf("gm schema: %w", err)
	}
	persistence.UseGamePool()
	if err := persistence.Init(); err != nil {
		return fmt.Errorf("gm persistence: %w", err)
	}
	// 配置目录同样依赖数据库，必须在写入种子管理员和监听端口之前完成双库检查。
	if _, err := persistence.ConfigDB(); err != nil {
		return fmt.Errorf("gm config: %w", err)
	}
	if err := persistence.CheckCatalogAccess(); err != nil {
		return err
	}
	if a.natsAddr == "" {
		if a.releaseFile != "" {
			return fmt.Errorf("gm nats 地址缺失")
		}
		a.natsAddr = "nats://127.0.0.1:4222"
	}
	if !nodecfg.ValidNATS(a.natsAddr) {
		return fmt.Errorf("gm nats 地址无效")
	}
	if err := persistence.EnsureGMBootstrap(a.bootstrapUser, a.bootstrapPass); err != nil {
		return fmt.Errorf("gm bootstrap 失败")
	}

	nc, err := connectNATS(a.natsAddr)
	if err != nil {
		return err
	}
	a.natsConn = nc
	defer nc.Close()
	clog.Info("gm: nats connected")

	a.remoteSubject = fmt.Sprintf("cherry-%s.remote.game.%s", a.natsPrefix, a.gameNodeID)
	a.sourcePath = fmt.Sprintf("%s.gm.config", gmNodeID)
	a.targetPath = fmt.Sprintf("%s.gm.config", a.gameNodeID)

	mux := http.NewServeMux()
	a.registerRoutes(mux)

	clog.Info("gm: http starting")
	if err := http.ListenAndServe(a.httpAddr, mux); err != nil {
		return fmt.Errorf("gm HTTP 服务退出")
	}
	return nil
}

// connectNATS 禁止将 URL 中的认证信息或原始连接错误写入日志。
func connectNATS(address string) (*nats.Conn, error) {
	// GM 请求一旦断连便立即拒绝，禁止重连后补发已超时的管理指令。
	nc, err := nats.Connect(address, nats.ReconnectBufSize(-1), nats.ErrorHandler(func(*nats.Conn, *nats.Subscription, error) { clog.Warn("gm: NATS 异步错误") }))
	if err != nil {
		return nil, fmt.Errorf("gm nats connect 失败")
	}
	return nc, nil
}
