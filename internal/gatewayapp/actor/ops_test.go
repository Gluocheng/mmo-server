package actor

import (
	"errors"
	"io"
	"net"
	"testing"
	"time"

	cfacade "github.com/cherry-game/cherry/facade"
	cactor "github.com/cherry-game/cherry/net/actor"
	"github.com/cherry-game/cherry/net/parser/pomelo"
	cproto "github.com/cherry-game/cherry/net/proto"
	cserializer "github.com/cherry-game/cherry/net/serializer"
	"github.com/example/mmo-server/internal/code"
	"github.com/example/mmo-server/internal/protocol"
	"github.com/example/mmo-server/internal/sessionkey"
)

// pipeApp 只提供与正式节点相同的序列化器。连接、绑定表和关闭路径均使用框架真实实现。
type pipeApp struct{ cfacade.IApplication }

func (pipeApp) Serializer() cfacade.ISerializer { return cserializer.NewProtobuf() }
func (pipeApp) NodeID() string                  { return "gate-test" }

// boundPipe 不监听端口。保留对端以证实底层连接关闭，而不是只删了索引。
func boundPipe(t *testing.T, uid int64, device string) (*pomelo.Agent, net.Conn) {
	t.Helper()
	server, client := net.Pipe()
	s := &cproto.Session{Sid: t.Name() + "-" + device, Data: make(map[string]string)}
	a := pomelo.NewAgent(pipeApp{}, server, s)
	pomelo.BindSID(a)
	t.Cleanup(func() { a.Close(); _ = client.Close() })
	if uid > 0 {
		if _, err := a.Bind(uid); err != nil {
			t.Fatal(err)
		}
		s.Set(sessionkey.DeviceID, device)
	}
	a.SetState(pomelo.AgentWorking)
	return a, client
}

// TestKickUIDAllConnections 同网关双设备共存，UID 快捷索引只指向后者，两个 SID 的连接均须实际断开。
func TestKickUIDAllConnections(t *testing.T) {
	const uid = int64(912345678901234567)
	first, firstPeer := boundPipe(t, uid, "one")
	last, lastPeer := boundPipe(t, uid, "two")
	other, otherPeer := boundPipe(t, uid+1, "other")
	guest, _ := boundPipe(t, 0, "guest")
	if a, ok := pomelo.GetAgentWithUID(uid); !ok || a != last {
		t.Fatal("未形成同网关双设备")
	}
	p := new(ActorOps)
	for _, req := range []*protocol.GmKickRequest{nil, {}, {Uid: -1}, {Uid: uid, PlayerId: 1}} {
		if _, rc := p.kickUID(req); rc != code.GmBadRequest {
			t.Fatal(rc)
		}
	}
	if first.State() != pomelo.AgentWorking || last.State() != pomelo.AgentWorking {
		t.Fatal("错误参数断开连接")
	}
	// 通过真实 Actor 远程方法注册、邮箱和 Protobuf 回包，验证方法名及无连接时的确认。
	system := cactor.NewSystem()
	system.SetApp(pipeApp{})
	t.Cleanup(system.Stop)
	actor, err := system.CreateActor(p.AliasID(), p)
	if err != nil {
		t.Fatal(err)
	}
	// CreateActor 异步初始化，System 在 WorkerState 前会丢弃投递。先直接排入本机邮箱，
	// 收到空目标查询的响应才说明 OnInit 与远程方法注册已经完成。
	source, target := cfacade.NewPath("gate-test", "gm"), cfacade.NewPath("gate-test", "ops")
	ready := make(chan any, 1)
	actor.PostRemote(&cfacade.Message{Source: source, Target: target, FuncName: "kickUID", Args: &protocol.GmKickRequest{Uid: uid + 2}, ChanResult: ready})
	select {
	case reply := <-ready:
		if rsp, ok := reply.(*cproto.Response); !ok || rsp.Code != code.OK {
			t.Fatal("首次远程调用未成功")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("网关运营 Actor 未就绪")
	}
	for _, want := range []bool{true, false} {
		var ack protocol.GmKickResponse
		rc := system.CallWait(source, target, "kickUID", &protocol.GmKickRequest{Uid: uid}, &ack)
		if rc != code.OK || ack.Uid != uid || ack.Kicked != want {
			t.Fatal("错误踢线回执", rc)
		}
	}
	for a, peer := range map[*pomelo.Agent]net.Conn{first: firstPeer, last: lastPeer} {
		if _, ok := pomelo.GetAgentWithSID(a.SID()); ok || a.State() != pomelo.AgentClosed {
			t.Fatal("被踢连接仍绑定")
		}
		_ = peer.SetReadDeadline(time.Now().Add(time.Second))
		if _, err := peer.Read(make([]byte, 1)); !errors.Is(err, io.EOF) {
			t.Fatal("对端未收到关闭", err)
		}
	}
	for _, a := range []*pomelo.Agent{other, guest} {
		if got, ok := pomelo.GetAgentWithSID(a.SID()); !ok || got != a || a.State() != pomelo.AgentWorking {
			t.Fatal("误踢其他连接")
		}
	}
	if err := otherPeer.SetDeadline(time.Now().Add(time.Second)); err != nil {
		t.Fatal("无关连接被关闭", err)
	}
}
