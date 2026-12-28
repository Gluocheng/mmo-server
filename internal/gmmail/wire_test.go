package gmmail

import (
	"encoding/json"
	"strings"
	"testing"

	pb "github.com/example/mmo-server/internal/protocolpb/gen"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/wrapperspb"
)

// TestMailWire 即使合法空表的 protobuf 是零字节，信封仍有显式动作、目标和成功标志。
func TestMailWire(t *testing.T) {
	a := Access{Username: "op", UserID: 9007199254740993, Role: "operator", TargetID: strings.Repeat("a", 64), Route: "route"}
	wire, e := Encode("list", a, new(pb.GmMailListResponse), 10)
	if e != nil {
		t.Fatal(e)
	}
	raw, _ := proto.Marshal(wire)
	if _, max, ok := DecodeReply(raw, "list", a); !ok || max != 10 {
		t.Fatal("拒绝合法空页")
	}
	if _, _, _, ok := DecodeCall(wire); ok {
		t.Fatal("把响应当作请求")
	}
	for _, mutate := range []func(*envelope){
		func(m *envelope) { m.Op = "claims" }, func(m *envelope) { m.Success = false }, func(m *envelope) { m.Digest = "" }, func(m *envelope) { m.Digest = "invalid" },
		func(m *envelope) { m.Access.UserID++ }, func(m *envelope) { m.Access.TargetID = "wrong" }, func(m *envelope) { m.MaxItems = 11 },
	} {
		m, _, ok := openEnvelope(wire)
		if !ok {
			t.Fatal("空页没有校验标记")
		}
		mutate(&m)
		data, _ := json.Marshal(m)
		raw, _ := proto.Marshal(wrapperspb.Bytes(append(data, '\n')))
		if _, _, ok := DecodeReply(raw, "list", a); ok {
			t.Fatal("损坏的回执被接受")
		}
	}
	if !ValidID(a.TargetID+":79bf69f4-6281-4512-95cd-11aa870208e6", a.TargetID) {
		t.Fatal("合法请求号被拒绝")
	}
	for _, id := range []string{"old", a.TargetID + ":x", a.TargetID + ":00000000-0000-0000-0000-000000000000"} {
		if ValidID(id, a.TargetID) {
			t.Error("错误单号被接受")
		}
	}
}
