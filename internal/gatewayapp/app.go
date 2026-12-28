package gatewayapp

import (
	cconnector "github.com/cherry-game/cherry/net/connector"
	"github.com/cherry-game/cherry/net/parser/pomelo"
	cserializer "github.com/cherry-game/cherry/net/serializer"
	"github.com/example/mmo-server/internal/gatewayapp/actor"
	"github.com/example/mmo-server/internal/nodecfg"
	"github.com/example/mmo-server/internal/persistence"
)

// Run 启动网关节点（WebSocket + Pomelo 协议）
func Run(profileFilePath, nodeID, releaseFile string) {
	app := nodecfg.Configure(profileFilePath, nodeID, true)
	if err := persistence.ConfigureSchema(releaseFile); err != nil {
		panic("gateway schema: " + err.Error())
	}
	// 在注册服务和接收请求前完成业务库与 Redis 检查。
	if err := persistence.Init(); err != nil {
		panic("gateway persistence: " + err.Error())
	}
	nodecfg.ApplyCallTimeout(app)
	app.SetSerializer(cserializer.NewProtobuf())
	app.AddActors(&actor.ActorOps{})

	agentActor := pomelo.NewActor("user")
	// 同线集中进场会同时发场景通知和战斗快照。给每条连接预留有限的突发缓冲，
	// 降低快照和切图响应争用默认 64 格队列时被丢弃的概率。
	agentActor.SetWriteBacklog(256)
	agentActor.AddConnector(cconnector.NewWS(app.Address()))
	agentActor.SetOnNewAgent(func(newAgent *pomelo.Agent) {
		child := &actor.AgentActor{}
		newAgent.AddOnClose(child.OnSessionClose)
		agentActor.Child().Create(newAgent.SID(), child)
	})
	agentActor.SetOnDataRoute(actor.OnPomeloDataRoute)
	app.SetNetParser(agentActor)

	app.Startup()
}
