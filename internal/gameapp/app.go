package gameapp

import (
	"context"

	cherrySnowflake "github.com/cherry-game/cherry/extend/snowflake"
	cstring "github.com/cherry-game/cherry/extend/string"
	cherryUtils "github.com/cherry-game/cherry/extend/utils"
	cserializer "github.com/cherry-game/cherry/net/serializer"
	gcruntime "github.com/example/mmo-server/gameconfig/pkg/runtime"
	"github.com/example/mmo-server/internal/gameapp/bag"
	"github.com/example/mmo-server/internal/gameapp/chat"
	"github.com/example/mmo-server/internal/gameapp/combat"
	"github.com/example/mmo-server/internal/gameapp/config"
	"github.com/example/mmo-server/internal/gameapp/equip"
	"github.com/example/mmo-server/internal/gameapp/giftcode"
	"github.com/example/mmo-server/internal/gameapp/gm"
	"github.com/example/mmo-server/internal/gameapp/mail"
	"github.com/example/mmo-server/internal/gameapp/party"
	"github.com/example/mmo-server/internal/gameapp/player"
	"github.com/example/mmo-server/internal/gameapp/reward"
	"github.com/example/mmo-server/internal/nodecfg"
	"github.com/example/mmo-server/internal/persistence"
)

// Run 启动游戏节点
func Run(profileFilePath, nodeID, releaseFile string) {
	if !cherryUtils.IsNumeric(nodeID) {
		panic("game node id must be numeric, e.g. 10001")
	}
	serverID, _ := cstring.ToInt64(nodeID)
	cherrySnowflake.SetDefaultNode(serverID)

	app := nodecfg.Configure(profileFilePath, nodeID, false)
	if err := persistence.ConfigureSchema(releaseFile); err != nil {
		panic("game schema: " + err.Error())
	}
	nodecfg.ApplyCallTimeout(app)
	app.SetSerializer(cserializer.NewProtobuf())
	mustLoadGameConfig()
	// 开放路由前完成旧待领记录迁移，校验失败时阻止新旧入口并行发奖。
	if err := persistence.MigrateRewardMails(context.Background()); err != nil {
		panic("迁移待领奖励失败")
	}
	app.AddActors(&mail.ActorMails{})
	app.AddActors(&giftcode.ActorGiftCodes{})
	app.AddActors(&player.ActorPlayers{})
	app.AddActors(&party.ActorParties{})
	app.AddActors(&chat.ActorChats{})
	app.AddActors(&combat.ActorCombats{})
	app.AddActors(&bag.ActorBags{})
	app.AddActors(&equip.ActorEquips{})
	app.AddActors(&reward.ActorRewards{})
	app.AddActors(&config.ActorConfig{})
	app.AddActors(&gm.ActorGM{})
	app.Startup()
}

// mustLoadGameConfig 初始化玩家库，再从配置库加载策划配置。
func mustLoadGameConfig() {
	persistence.UseGamePool()
	if err := persistence.Init(); err != nil {
		panic("gameconfig: persistence init: " + err.Error())
	}
	db, err := persistence.ConfigDB()
	if err != nil {
		panic("gameconfig: get config db: " + err.Error())
	}
	if err := gcruntime.Load(context.Background(), db); err != nil {
		panic("gameconfig: 加载配表失败")
	}
}
