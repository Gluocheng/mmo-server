package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"testing"
	"time"

	client "github.com/cherry-game/cherry/net/parser/pomelo/client"
	"github.com/example/mmo-server/internal/protocol"
)

type gmResult struct {
	Code                   *int
	NATSConnected          bool
	RemoteSubject, Version string
	Tables                 int
	Items                  []struct {
		ID   int
		Name string
	}
}

// gmCall 禁用环境代理和重定向，只在确认随机集群标识后才向该 GM 发送本轮凭证。
func (x *cluster) gmCall(t *testing.T, path string) gmResult {
	t.Helper()
	tr := &http.Transport{Proxy: nil, DisableKeepAlives: true}
	h := http.Client{Timeout: 8 * time.Second, Transport: tr, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	method := "GET"
	if path == "config/reload" {
		method = "POST"
	}
	deadline := time.Now().Add(4 * time.Second)
	for {
		req, e := http.NewRequest(method, "http://"+x.addr["gm-1"]+"/gm/"+path, strings.NewReader("{}"))
		must(t, e)
		if path != "health" {
			req.Header.Set("X-GM-Token", x.gmToken)
		}
		resp, e := h.Do(req)
		if e != nil && path == "health" && time.Now().Before(deadline) {
			time.Sleep(20 * time.Millisecond)
			continue
		}
		if e != nil {
			t.Fatal("GM 请求失败 " + path)
		}
		defer resp.Body.Close()
		var r gmResult
		if resp.StatusCode != 200 || json.NewDecoder(resp.Body).Decode(&r) != nil || r.Code == nil || *r.Code != 0 {
			t.Fatalf("GM %s 响应错误 HTTP=%d", path, resp.StatusCode)
		}
		if path == "health" && (!r.NATSConnected || r.RemoteSubject != "cherry-"+x.prefix+".remote.game.10001") {
			t.Fatal("GM 集群归属错误")
		}
		return r
	}
}

// status 只提取协议错误码，客户端错误对象本身包含完整请求。
func status(err error) string {
	if err == nil {
		return "OK"
	}
	if m := regexp.MustCompile(`statusCode = ([0-9]+)`).FindStringSubmatch(err.Error()); len(m) == 2 {
		return m[1]
	}
	return "未收到业务响应"
}

// request 走实际 WS 和 Pomelo 处理链；合法结果须能按对应响应类型解码。
func request(t *testing.T, c *client.Client, route string, in, out any) {
	t.Helper()
	msg, e := c.Request(route, in)
	if e != nil {
		t.Fatalf("%s 失败 %s", route, status(e))
	}
	must(t, c.Serializer().Unmarshal(msg.Data, out))
}

// login 验证真实签发、绑定、限设备注册、断连回调；旧账号用同一连接继续奖励请求。
func (x *cluster) login(t *testing.T, gate string, legacy bool) {
	t.Helper()
	c := client.New(client.WithRequestTimeout(8*time.Second), client.WithErrorBreak(false))
	if err := c.ConnectToWS(x.addr[gate], ""); err != nil {
		t.Fatalf("无法连接 %s", gate)
	}
	defer c.Disconnect()
	nick, device := "acct"+token(4), "dev"+token(6)
	if legacy {
		nick = "fixture"
	}
	var issue protocol.IssueTokenResponse
	request(t, c, "gate.user.issueToken", &protocol.IssueTokenRequest{Nickname: nick, Password: x.password, DeviceId: device}, &issue)
	if issue.Uid < 1 || issue.AccessToken == "" || legacy && issue.Uid != 77 {
		t.Fatal("签发身份不符")
	}
	var bound protocol.TokenLoginResponse
	request(t, c, "gate.user.login", &protocol.TokenLoginRequest{AccessToken: issue.AccessToken, ServerId: 10001, DeviceId: device}, &bound)
	if bound.Uid != issue.Uid {
		t.Fatal("绑定身份不符")
	}
	key := fmt.Sprintf("%s:session:uid:%d:devices", x.prefix, bound.Uid)
	present, _ := x.redis.IsMember(key, device)
	if present != (gate == "gate-2") {
		t.Fatal("设备注册状态不符合策略 " + gate)
	}
	if legacy {
		x.take(t, c)
	}
	c.Disconnect()
	x.checkRemoval(t, bound.Uid, device)
	t.Logf("%s 签发及绑定成功，设备集合成员=%v，断连收到 SREM", gate, present)
}

// take 同一个会话同时发出旧奖励及邮件请求，只有一个成功，另一个必须是对应重复领取错误。
func (x *cluster) take(t *testing.T, c *client.Client) {
	t.Helper()
	request(t, c, "game.player.enter", &protocol.EnterGameRequest{PlayerId: 100009, SceneId: 1}, &protocol.EnterGameResponse{})
	var r protocol.RewardListResponse
	request(t, c, "game.reward.list", &protocol.None{}, &r)
	if len(r.Claims) != 1 || r.Claims[0].Id != 1 || r.Claims[0].Count != 2 {
		t.Fatal("待领列表未隔离已领、已删项")
	}
	start := make(chan struct{})
	reward, mail := make(chan string, 1), make(chan string, 1)
	go func() {
		<-start
		_, err := c.Request("game.reward.take", &protocol.RewardTakeRequest{ClaimId: 1})
		reward <- status(err)
	}()
	go func() {
		<-start
		_, err := c.Request("game.mail.take", &protocol.MailRequest{Id: 1})
		mail <- status(err)
	}()
	close(start)
	a, b := <-reward, <-mail
	if !(a == "OK" && b == "40073" || a == "40023" && b == "OK") {
		t.Fatalf("竞争领取结果 %s %s", a, b)
	}
	t.Logf("旧奖励与邮件竞争结果 %s / %s", a, b)
}

// rewards 独立新会话核验在库物品、映射和流水数，保留已领已删的原始状态。
func (x *cluster) rewards(t *testing.T, claimed bool) {
	t.Helper()
	db := x.connect(t, "root", x.sandbox.password, x.p.name)
	defer db.Close()
	count(t, db, "SELECT COUNT(*) FROM player_mails WHERE player_id=100009 AND legacy_claim_id=id AND mail_id=id AND id IN(1,2,3)", 3)
	count(t, db, "SELECT COUNT(*) FROM player_mails", 3)
	count(t, db, "SELECT COUNT(*) FROM player_mails WHERE id IN(2,3) AND claimed_at='2020-01-02' AND ((id=2 AND deleted_at IS NULL) OR (id=3 AND deleted_at='2020-01-03'))", 2)
	n := 0
	if claimed {
		n = 1
	}
	count(t, db, "SELECT COUNT(*) FROM player_mails WHERE id=1 AND claimed_at IS NOT NULL", n)
	count(t, db, "SELECT COUNT(*) FROM mail_claim_logs WHERE player_mail_id=1 AND player_id=100009 AND mail_id=1", n)
	count(t, db, "SELECT COUNT(*) FROM mail_claim_logs", 2+n)
	count(t, db, "SELECT COUNT(*) FROM inventory_items WHERE player_id=100009 AND item_id=1001 AND count=2", n)
	count(t, db, "SELECT COUNT(*) FROM inventory_items", n)
}

// liveAudit 正例允许正常账号、GM、背包等业务 DML，拒绝 DDL、元数据写入和建表阶段的自动回填。
func (x *cluster) liveAudit(t *testing.T, start string) {
	t.Helper()
	identities := map[string]string{"config": x.cu.User}
	for node, credential := range x.pu {
		identities[node] = credential.User
	}
	for node, user := range identities {
		rows, e := x.admin.Query(`SELECT argument FROM mysql.general_log WHERE event_time>=? AND user_host LIKE ? AND command_type IN ('Query','Prepare','Execute')`, start, user+"[%")
		must(t, e)
		bindings := 0
		deniedWrite := regexp.MustCompile(`schema_migrations|mmo_schema_history|player_reward_claims|id_sequences|active_name|pause_version`)
		for rows.Next() {
			var sql string
			must(t, rows.Scan(&sql))
			q := strings.ToLower(strings.ReplaceAll(compact(sql), "`", ""))
			if strings.HasPrefix(q, "select @@server_uuid,") {
				bindings++
			}
			if q == "" || strings.Contains(q, ";") {
				t.Errorf("%s 存在空命令或多语句", node)
				continue
			}
			switch strings.Fields(q)[0] {
			case "select", "start", "commit", "rollback", "set", "show", "begin":
			case "insert", "update", "delete":
				if user == x.cu.User || deniedWrite.MatchString(q) {
					t.Errorf("节点存在未授权的写入或自动回填")
				}
			default:
				t.Errorf("节点执行了非预期命令")
			}
		}
		must(t, rows.Err())
		must(t, rows.Close())
		min := 2
		if node == "gm-1" {
			min = 1
		} else if node == "10001" {
			min = 4
		} else if node == "config" {
			min = 5
		}
		if bindings < min {
			t.Errorf("%s 绑定检查数偏少 %d < %d", node, bindings, min)
		}
		t.Logf("%s 执行绑定校验 %d 次", node, bindings)
	}
}

// live 用各自的受限凭证启动真实节点。子用例之间只有父级拥有的进程可继续存活。
func (x *cluster) live(t *testing.T) {
	t.Helper()
	start := x.p.mark(t)
	before := snapshotOf(t, x.c, false, false)
	player := snapshotOf(t, x.p, false, false)
	boot := func(id string) *process { p := x.startNode(t, id, ""); x.ready(t, p); return p }
	boot("master-1")
	pair := []*process{boot("login-1"), boot("login-2")}
	game := []*process{boot("10001")}
	pair = append(pair, boot("gate-1"), boot("gate-2"))
	count(t, x.p.DB, "SELECT COUNT(*) FROM gm_users", 0)
	boot("gm-1")
	t.Run("DB-06B/bootstrap", func(t *testing.T) {
		x.gmCall(t, "health")
		count(t, x.p.DB, "SELECT COUNT(*) FROM gm_users", 1)
		var admins int
		must(t, x.p.QueryRow("SELECT COUNT(*) FROM gm_users WHERE role='admin' AND disabled=0 AND username=?", x.gmUser).Scan(&admins))
		if admins != 1 {
			t.Fatal("种子管理员账号或状态不符")
		}
		for _, item := range x.gmCall(t, "config/catalog").Items {
			if item.ID == 3001 && item.Name != "" {
				return
			}
		}
		t.Fatal("GM 目录未返回 3001")
	})
	t.Run("DB-06A/cluster", func(t *testing.T) {
		for i := 0; i < 2; i++ {
			if i == 1 {
				x.restart(t, pair)
			}
			for _, gate := range []string{"gate-1", "gate-2"} {
				x.login(t, gate, false)
			}
			x.gmCall(t, "health")
			r := x.gmCall(t, "config/reload")
			// 生产响应的 tables 是实际加载的道具行数，不能以配置表种数代替。
			var items int
			must(t, x.c.QueryRow("SELECT COUNT(*) FROM cfg_item").Scan(&items))
			if r.Version != "1" || r.Tables != items || items < 2 {
				t.Fatalf("热更版本或道具行数不符，实际 %d 行", r.Tables)
			}
		}
	})
	t.Run("DB-05B/reward", func(t *testing.T) {
		x.rewards(t, false)
		for i := 0; i < 2; i++ {
			x.restart(t, game)
			x.rewards(t, false)
		}
		x.login(t, "gate-1", true)
		x.rewards(t, true)
		x.restart(t, game)
		x.rewards(t, true)
	})
	t.Run("DB-06A/nodeAudit", func(t *testing.T) {
		x.liveAudit(t, start)
		compare(t, before, snapshotOf(t, x.c, false, false))
		// 仅排除已由业务断言独立检查的正常写入表。版本、历史、序列和旧奖励保持原样。
		after := snapshotOf(t, x.p, false, false)
		for _, k := range []string{"accounts", "gm_users", "gm_ops_logs", "inventory_items", "mail_claim_logs", "player_mails"} {
			delete(player, k)
			delete(after, k)
		}
		compare(t, player, after)
	})
}
