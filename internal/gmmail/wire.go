// Package gmmail 定义 GM 与 game 之间的邮件专用内部信封，外部请求不能传入这些校验字段。
package gmmail

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"regexp"
	"strings"

	"github.com/example/mmo-server/internal/dbmigrate"
	pb "github.com/example/mmo-server/internal/protocolpb/gen"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/emptypb"
	"google.golang.org/protobuf/types/known/wrapperspb"
)

// Method 使用独立入口，禁止新旧服务混用旧的裸请求。
const Method = "manageV1"

// Access 仅传认证字段，不传 Cookie、令牌或数据库信息。仅进度查询允许匿名机器身份。
type Access struct {
	UserID                          int64
	Username, Role, Route, TargetID string
	Token                           bool
}

var targetPattern = regexp.MustCompile("^[0-9a-f]{64}$")
var uuidPattern = regexp.MustCompile("(?i)^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$")

// ValidID 要求当前目标和标准 UUID。不得让没有绑定的历史单号跨库重试。
func ValidID(id, target string) bool {
	suffix, ok := strings.CutPrefix(id, target+":")
	return ok && targetPattern.MatchString(target) && uuidPattern.MatchString(suffix) && suffix != "00000000-0000-0000-0000-000000000000"
}

// Write 判断是否需要验证写入权限及操作号。
func Write(op string) bool { return op == "send" || op == "send-all" || op == "resume" }

// Messages 在两端使用同一个动作表，避免把错误操作的载荷解成全零响应。
func Messages(op string) (proto.Message, proto.Message) {
	switch op {
	case "context":
		return new(emptypb.Empty), new(emptypb.Empty)
	case "player":
		return new(pb.GmPlayerQueryRequest), new(pb.GmPlayerQueryResponse)
	case "send", "send-all":
		return new(pb.GmMailSendRequest), new(pb.GmMailSendResponse)
	case "resume":
		return new(pb.GmMailResumeRequest), new(pb.GmMailJobResponse)
	case "job":
		return new(pb.GmMailQueryRequest), new(pb.GmMailJobResponse)
	case "list":
		return new(pb.GmMailQueryRequest), new(pb.GmMailListResponse)
	case "claims":
		return new(pb.GmMailQueryRequest), new(pb.GmMailClaimsResponse)
	}
	return nil, nil
}

// envelope 复用 Cherry 已支持的标准 protobuf BytesValue。内层是严格 JSON 元信息与原始二进制
// protobuf，不扩展玩家协议，也不把校验字段混入业务幂等摘要。空表仍须有成功标记和摘要。
type envelope struct {
	Op       string
	Access   Access
	Success  bool
	MaxItems int
	Digest   string
}

// Encode 只为成功响应携带有效附件上限。请求传零。
func Encode(op string, a Access, msg proto.Message, maxItems int) (*wrapperspb.BytesValue, error) {
	raw, err := proto.Marshal(msg)
	if err != nil {
		return nil, err
	}
	// 100 封长正文做 Base64 可能超过 NATS 默认单包限制。头和二进制正文用首个换行分隔。
	sum := sha256.Sum256(raw)
	header, err := json.Marshal(envelope{Op: op, Access: a, Success: maxItems > 0, MaxItems: maxItems, Digest: hex.EncodeToString(sum[:])})
	if err != nil {
		return nil, err
	}
	return wrapperspb.Bytes(append(append(header, '\n'), raw...)), nil
}

// openEnvelope 先核对载荷完整性，防止截断的二进制仍能解出部分字段或变成合法的空表。
func openEnvelope(w *wrapperspb.BytesValue) (e envelope, body []byte, ok bool) {
	if w == nil || len(w.ProtoReflect().GetUnknown()) != 0 {
		return
	}
	header, body, ok := bytes.Cut(w.Value, []byte{'\n'})
	if !ok || dbmigrate.DecodeStrict(header, &e) != nil {
		return e, nil, false
	}
	sum := sha256.Sum256(body)
	return e, body, e.Digest == hex.EncodeToString(sum[:])
}

// DecodeCall 拒绝不带账号目标校验的旧入口、畸形载荷和响应重投。
func DecodeCall(in *wrapperspb.BytesValue) (string, Access, proto.Message, bool) {
	e, body, ok := openEnvelope(in)
	if !ok || e.Success || e.MaxItems != 0 {
		return "", Access{}, nil, false
	}
	m, _ := Messages(e.Op)
	if m == nil || proto.Unmarshal(body, m) != nil || len(m.ProtoReflect().GetUnknown()) > 0 {
		return "", Access{}, nil, false
	}
	return e.Op, e.Access, m, true
}

// DecodeReply 先检查动作、目标、操作者和成功标记，再反序列化业务响应。
func DecodeReply(raw []byte, op string, a Access) (proto.Message, int, bool) {
	var w wrapperspb.BytesValue
	_, m := Messages(op)
	if m == nil || proto.Unmarshal(raw, &w) != nil {
		return nil, 0, false
	}
	e, body, ok := openEnvelope(&w)
	if !ok || !e.Success || e.Op != op || e.Access != a || e.MaxItems < 1 || e.MaxItems > 10 ||
		proto.Unmarshal(body, m) != nil || len(m.ProtoReflect().GetUnknown()) > 0 {
		return nil, 0, false
	}
	return m, e.MaxItems, true
}
