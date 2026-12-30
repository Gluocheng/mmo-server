package gm

import (
	"slices"
	"testing"

	cfacade "github.com/cherry-game/cherry/facade"
	"github.com/example/mmo-server/internal/code"
	"github.com/example/mmo-server/internal/protocol"
)

// kickGate 只替换发现列表与 RPC 传输，不启动网络或读取集群配置。
type kickGate struct {
	cfacade.IMember
	node string
}

func (g kickGate) GetNodeID() string { return g.node }

type kickDiscovery struct {
	cfacade.IDiscovery
	gates []cfacade.IMember
}

func (d kickDiscovery) ListByType(kind string, _ ...string) []cfacade.IMember {
	if kind != gateNodeType {
		return nil
	}
	return d.gates
}

type kickApp struct {
	cfacade.IApplication
	nodes cfacade.IDiscovery
}

func (a kickApp) Discovery() cfacade.IDiscovery { return a.nodes }

type kickCaller struct {
	app    kickApp
	called []string
	invoke func(string, *protocol.GmKickRequest, *protocol.GmKickResponse) int32
}

func (c *kickCaller) App() cfacade.IApplication { return c.app }

func (c *kickCaller) CallWait(path, method string, arg, out any) int32 {
	c.called = append(c.called, path)
	if method != "kickUID" {
		return code.GmBadRequest
	}
	return c.invoke(path, arg.(*protocol.GmKickRequest), out.(*protocol.GmKickResponse))
}

// TestKickUIDOnGates 一个网关断联或回错 UID 时仍要通知余下网关，但全局清理不能报成功。
func TestKickUIDOnGates(t *testing.T) {
	first, last := cfacade.NewPath("gate-a", "ops"), cfacade.NewPath("gate-b", "ops")
	nodes := kickDiscovery{gates: []cfacade.IMember{kickGate{node: "gate-a"}, kickGate{node: "gate-b"}}}
	for _, mode := range []string{"timeout", "empty", "wrong", "offline", "online"} {
		t.Run(mode, func(t *testing.T) {
			caller := &kickCaller{app: kickApp{nodes: nodes}}
			caller.invoke = func(path string, req *protocol.GmKickRequest, ack *protocol.GmKickResponse) int32 {
				if req.Uid != 97 || req.PlayerId != 0 {
					t.Fatal("踢线请求目标错误")
				}
				if path == first {
					switch mode {
					case "timeout":
						return code.GmSessionUnavailable
					case "empty":
						return code.OK
					case "wrong":
						ack.Uid = 98
						return code.OK
					}
				}
				ack.Uid = 97
				ack.Kicked = path == last && mode != "offline"
				return code.OK
			}
			kicked, err := kickUIDOnGates(caller, 97)
			if (err == nil) != (mode == "offline" || mode == "online") || kicked != (mode != "offline") || !slices.Equal(caller.called, []string{first, last}) {
				t.Fatal(err, kicked, caller.called)
			}
		})
	}
	for _, nodes := range []cfacade.IDiscovery{nil, kickDiscovery{}, kickDiscovery{gates: []cfacade.IMember{nil, kickGate{}}}} {
		if _, err := kickUIDOnGates(&kickCaller{app: kickApp{nodes: nodes}}, 97); err == nil {
			t.Fatal("无网关回执误判为成功")
		}
	}
}
