package gm

import (
	"context"

	cfacade "github.com/cherry-game/cherry/facade"
	clog "github.com/cherry-game/cherry/logger"
	"github.com/cherry-game/cherry/net/parser/pomelo"
)

// ActorGM GM 根 Actor（AliasID: gm），按 domain 创建子 Actor。
type ActorGM struct {
	pomelo.ActorBase
	stopMail context.CancelFunc
	mailDone chan struct{}
}

func (p *ActorGM) AliasID() string {
	return "gm"
}

// OnFindChild 按 domain 创建子 Actor；路由 game.gm.<domain>.<method>。
func (p *ActorGM) OnFindChild(msg *cfacade.Message) (cfacade.IActor, bool) {
	childID := msg.TargetPath().ChildID
	var childActor cfacade.IActor
	var err error
	switch childID {
	case "giftcode":
		childActor, err = p.Child().Create(childID, &actorGMGiftCode{})
	case "mail":
		childActor, err = p.Child().Create(childID, &actorGMMail{})
	case "config":
		childActor, err = p.Child().Create(childID, &actorGMConfig{})
	case "account":
		childActor, err = p.Child().Create(childID, &actorGMAccount{})
	case "player":
		childActor, err = p.Child().Create(childID, &actorGMPlayer{})
	case "bag":
		childActor, err = p.Child().Create(childID, &actorGMBag{})
	case "world":
		childActor, err = p.Child().Create(childID, &actorGMWorld{})
	case "time":
		childActor, err = p.Child().Create(childID, &actorGMTime{})
	case "ops":
		childActor, err = p.Child().Create(childID, &actorGMOpsSwitch{})
	default:
		clog.Warnf("gm: unknown domain %s", childID)
		return nil, false
	}
	if err != nil {
		clog.Warnf("create gm child fail: %v", err)
		return nil, false
	}
	return childActor, true
}
