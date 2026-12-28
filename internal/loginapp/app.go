package loginapp

import (
	cserializer "github.com/cherry-game/cherry/net/serializer"
	"github.com/example/mmo-server/internal/loginapp/actor"
	"github.com/example/mmo-server/internal/nodecfg"
	"github.com/example/mmo-server/internal/persistence"
)

// Run 启动登录节点，并用 nodeID 初始化账号 UID 生成器。
func Run(profileFilePath, nodeID, releaseFile string) {
	if err := persistence.ConfigureIDNodeFromString(nodeID); err != nil {
		panic("login: configure id node: " + err.Error())
	}

	app := nodecfg.Configure(profileFilePath, nodeID, false)
	if err := persistence.ConfigureSchema(releaseFile); err != nil {
		panic("login schema: " + err.Error())
	}
	// 在注册服务和接收请求前完成业务库与 Redis 检查。
	if err := persistence.Init(); err != nil {
		panic("login persistence: " + err.Error())
	}
	nodecfg.ApplyCallTimeout(app)
	app.SetSerializer(cserializer.NewProtobuf())
	app.AddActors(&actor.ActorSession{})
	app.AddActors(&actor.ActorPwd{})
	app.Startup()
}
