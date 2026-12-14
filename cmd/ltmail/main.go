// ltmail 通过真实网关和 GM 验证邮箱，仅用于隔离的压测库。
package main

import (
	"flag"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	client "github.com/cherry-game/cherry/net/parser/pomelo/client"
	p "github.com/example/mmo-server/internal/protocol"
)

var (
	edges = flag.Bool("edges", false, "在独立测试角色上验证满包跳过和批量领取中断续领")
	smoke = flag.Bool("smoke", false, "单独验证新信推送、红点和读删操作")
	addr  = flag.String("addr", "gate-entry:10100", "网关地址")
	gm    = flag.String("gm", "http://gm:9080", "GM 地址")
	token = flag.String("token", "dev-gm-token", "GM 令牌")
	which = flag.Int("case", 0, "25 至 31，0 按序执行全部")
	seed  = flag.String("seed", "", "LT29 已预填的邮件标题前缀，每人恰好 50 封，每封 1 个 1002")
	take  = flag.String("take", "game.mail.take", "单封领取路由")
	batch = flag.String("batch", "game.mail.takeAll", "一键领取路由")
	runID = fmt.Sprintf("%x", time.Now().UnixNano())
)

type player struct {
	c     *client.Client
	index int
	id    int64
}

// main 用非零退出码通知 Docker 任一阶段失败。
func main() {
	flag.Parse()
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

// run 固定账号，分开执行各用例也能复用同一组角色。
func run() error {
	if *edges {
		return checkEdges()
	}
	if *smoke {
		return checkInbox()
	}
	if *which != 0 && (*which < 25 || *which > 31) {
		return fmt.Errorf("无效 case %d", *which)
	}
	n := 200
	if *which == 27 || *which >= 30 {
		n = 1
	}
	ps := make([]player, n)
	defer func() {
		for i := range ps {
			ps[i].close()
		}
	}()
	// 限制密码哈希并发，登录时间不计入邮箱请求。
	limit := make(chan struct{}, 16)
	if err := parallel("登录", n, 0, func(i int) error {
		limit <- struct{}{}
		defer func() { <-limit }()
		ps[i].index = i
		return ps[i].login()
	}); err != nil {
		return err
	}
	for k := 25; k <= 31; k++ {
		if *which != 0 && *which != k {
			continue
		}
		start := time.Now()
		if err := scenario(k, ps); err != nil {
			return fmt.Errorf("LT%d 失败: %w", k, err)
		}
		fmt.Printf("LT%d 客户端检查完成 总耗时=%v\n", k, time.Since(start))
	}
	return nil
}

// close 允许离线场景关闭后再登录。
func (s *player) close() {
	if s.c != nil {
		s.c.Disconnect()
		s.c = nil
	}
}

// login 首次创建，重连时必须进入原角色。
func (s *player) login() error {
	s.c = client.New(client.WithRequestTimeout(60 * time.Second))
	if err := s.c.ConnectToWS(*addr, ""); err != nil {
		return err
	}
	name := fmt.Sprintf("ltmail%03d", s.index)
	var issue p.IssueTokenResponse
	if err := s.call("gate.user.issueToken", &p.IssueTokenRequest{Nickname: name, Password: "123456", DeviceId: "ltmail"}, &issue); err != nil {
		return err
	}
	var login p.TokenLoginResponse
	if err := s.call("gate.user.login", &p.TokenLoginRequest{AccessToken: issue.AccessToken, ServerId: 10001, DeviceId: "ltmail"}, &login); err != nil {
		return err
	}
	var sel p.PlayerSelectResponse
	if err := s.call("game.player.select", &p.None{}, &sel); err != nil {
		return err
	}
	if len(sel.List) == 0 && s.id == 0 {
		var created p.PlayerCreateResponse
		if err := s.call("game.player.create", &p.PlayerCreateRequest{Name: name}, &created); err != nil {
			return err
		}
		sel.List = append(sel.List, created.Player)
	}
	for _, v := range sel.List {
		if v.GetName() == name && v.PlayerId > 0 && (s.id == 0 || s.id == v.PlayerId) {
			s.id = v.PlayerId
			return s.call("game.player.enter", &p.EnterGameRequest{PlayerId: s.id}, &p.EnterGameResponse{})
		}
	}
	return fmt.Errorf("找不到角色 %s", name)
}

// call 空包也按 protobuf 默认值解码，保留网关业务码。
func (s *player) call(route string, in, out any) error {
	m, err := s.c.Request(route, in)
	if err != nil {
		return err
	}
	if out == nil {
		return nil
	}
	return s.c.Serializer().Unmarshal(m.Data, out)
}

// status 区分业务拒绝和网络、校验失败。
func status(err error) int32 {
	if err == nil {
		return 0
	}
	var v int32
	if _, tail, ok := strings.Cut(err.Error(), "statusCode = "); ok {
		if _, e := fmt.Sscanf(tail, "%d", &v); e == nil && v != 0 {
			return v
		}
	}
	return -1
}

// parallel 用屏障同时起跑，LT27 仅允许一次成功和指定的重复领取码。
func parallel(label string, n int, duplicate int32, fn func(int) error) error {
	errs := make([]error, n)
	lat := make([]time.Duration, n)
	start := make(chan struct{})
	var ready, done sync.WaitGroup
	ready.Add(n)
	done.Add(n)
	for i := range n {
		go func() {
			defer done.Done()
			ready.Done()
			<-start
			t := time.Now()
			errs[i] = fn(i)
			lat[i] = time.Since(t)
		}()
	}
	ready.Wait()
	t := time.Now()
	close(start)
	done.Wait()
	wall := time.Since(t)
	slices.Sort(lat)
	counts := map[int32]int{}
	var first error
	for i, err := range errs {
		c := status(err)
		counts[c]++
		if c != 0 && c != duplicate && first == nil {
			first = fmt.Errorf("%s[%d]: %w", label, i, err)
		}
	}
	fmt.Printf("%s n=%d wall=%v p95=%v p99=%v 码分布=%v\n", label, n, wall, lat[(95*n-1)/100], lat[(99*n-1)/100], counts)
	if first != nil {
		return first
	}
	if duplicate != 0 && counts[0] != 1 {
		return fmt.Errorf("期望成功 1 次，实际 %d", counts[0])
	}
	return nil
}
