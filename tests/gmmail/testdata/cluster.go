package main

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"
)

// mailLab 所有地址、用户、数据都由本轮创建。另保留独立观察连接，切库时仍能核对原库。
type mailLab struct {
	*cluster
	player                 *database
	game                   *process
	transport              *relay
	client                 *http.Client
	admin, other, operator mailUser
	route, target          string
}

const largePlayer = "9007199254740993"
const privateMarker = "fixture-private-error"
const mailBody = "fixture-body-no-audit"

// TestIsolatedGMMail 仅由专用入口编入。先验证身份和上下文，旧后端不允许继续发放。
func TestIsolatedGMMail(t *testing.T) {
	s := start(t)
	l := &runtimeLab{sandbox: s, dir: t.TempDir()}
	s.enableAudit(t)
	l.buildPrograms(t, "./cmd/db-migrate", "./gameconfig/cmd/import", "./cmd/master", "./cmd/login", "./cmd/game", "./cmd/gateway", "./cmd/gm", "./cmd/ltmail")
	l.migrate, l.importer = l.executable("db-migrate"), l.executable("import")
	p, c := l.migrated(t, "player", false), l.migrated(t, "config", false)
	j := l.newImport(t, c, c.restricted(t, true), nil, false)
	j.checkImport(t, 0, "", "", false)
	x := &cluster{owner: t, runtimeLab: l, services: newServices(t), p: p, c: c, pu: map[string]credential{}, cu: c.restricted(t, false),
		gmToken: token(20), gmUser: "root" + token(4), gmPass: token(16), addr: map[string]string{"gm-1": freeAddress(t)},
		release: j.release, env: j.env}
	x.pu["gm-1"], x.pu["10001"] = mailAccount(t, p), mailAccount(t, p)
	x.pu["login-1"], x.pu["gate-1"] = p.restrictedFor(t, "login"), p.restrictedFor(t, "gateway")
	x.addr["gate-1"] = freeAddress(t)
	dst, _ := json.Marshal([3]string{x.env, p.uuid, p.name})
	h := &mailLab{cluster: x, player: p, target: sumBytes(dst), route: "cherry-" + x.prefix + ".remote.game.10001",
		client: &http.Client{Timeout: 12 * time.Second, Transport: &http.Transport{Proxy: nil},
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
	t.Cleanup(h.client.CloseIdleConnections)
	// 实际服务仍使用独占 NATS，GM 的转发单独经过可断开的本轮回环连接。
	proxy := newRelay(t, &sandbox{addr: x.services.addr})
	h.transport = proxy
	x.ready(t, x.startNode(t, "master-1", ""))
	x.ready(t, x.startNode(t, "login-1", ""))
	h.game = x.startNode(t, "10001", "")
	x.ready(t, h.game)
	x.ready(t, x.startNode(t, "gate-1", ""))
	direct := x.services.addr
	x.services.addr = proxy.Addr().String()
	gm := x.startNode(t, "gm-1", "")
	x.services.addr = direct
	x.ready(t, gm)
	x.gmCall(t, "health")
	if !t.Run("bootstrap", h.bootstrap) {
		return
	}
	if !t.Run("context", h.context) {
		return
	}
	for _, tc := range []struct {
		name string
		fn   func(*testing.T)
	}{
		{"operatorAudit", h.operatorAudit}, {"logVisibility", h.logVisibility}, {"disabledAudit", h.disabledAudit},
		{"sessionFault", h.sessionFault}, {"permissions", h.permissions}, {"binding", h.binding}, {"personal", h.personal},
		{"audit", h.auditRollback}, {"retry", h.retry}, {"ltmail", h.ltmail}, {"pages", h.pages}, {"resume", h.resume},
		{"disconnect", h.disconnect}, {"switchDatabase", h.switchDatabase}, {"badReply", h.badReply},
	} {
		t.Run(tc.name, tc.fn)
	}
}

// mailAccount 仅授予本次独立玩家库数据操作权限，不能跨库或改表。
func mailAccount(t *testing.T, d *database) credential {
	user, pass := d.account(t, "SELECT,INSERT,UPDATE,DELETE", "*")
	return credential{user, pass}
}

// mailPlayer 插入离线的测试角色。删除状态单独构造，避免收件范围靠在线数推断。
func mailPlayer(t *testing.T, d *database, id int64, deleted bool) {
	name := "fake" + token(5)
	execSQL(t, d.DB, "INSERT INTO accounts(uid,nickname,password,created_at) VALUES(?,?,?,NOW(3))", id, name, "unused")
	execSQL(t, d.DB, "INSERT INTO players(player_id,uid,name,active_name,created_at,deleted_at) VALUES(?,?,?,?,NOW(3),IF(?,NOW(3),NULL))", id, id, name, name, deleted)
}

// bootstrap 使用真实 GM 登录接口和本轮生成的密码，种子管理员编号由独立会话核对。
func (h *mailLab) bootstrap(t *testing.T) {
	d := h.player
	mailPlayer(t, d, 9007199254740993, false)
	mailPlayer(t, d, 20002, true)
	mailPlayer(t, d, 20003, false)
	h.admin = h.login(t, h.gmUser, h.gmPass, "admin")
	for u, role := range map[*mailUser]string{&h.other: "admin", &h.operator: "operator"} {
		name, pw := "test"+token(5), token(15)
		digest, err := bcrypt.GenerateFromPassword([]byte(pw), bcrypt.MinCost)
		must(t, err)
		execSQL(t, d.DB, "INSERT INTO gm_users(username,password_hash,role,created_at) VALUES(?,?,?,NOW(3))", name, digest, role)
		*u = h.login(t, name, pw, role)
	}
	// 给所有拒绝用例一个可恢复但尚未推进的真实任务，避免因编号不存在而误通过。
	execSQL(t, d.DB, "INSERT INTO mails(id,mail_type,sender,title,content,source,business_id,created_at) VALUES(1,'gm_all','测试','暂停','通知','gm','initial',NOW(3))")
	execSQL(t, d.DB, "INSERT INTO mail_delivery_jobs(id,mail_id,status,pause_version,total,success,failed,retries,consecutive_failures,last_error,created_at,updated_at) VALUES(1,1,'paused',1,1,0,1,5,5,?,NOW(3),NOW(3))", privateMarker+"@tcp(fake)")
	execSQL(t, d.DB, "INSERT INTO mail_delivery_targets(job_id,player_id,uid) VALUES(1,20003,20003)")
	t.Log("真实 master、game、GM 启动，三个具名账号登录，本轮管理员与玩家库记录一致")
}

// context 使用本轮容器 UUID、临时库名和环境独立算出的预期值比对。
func (h *mailLab) context(t *testing.T) {
	for _, u := range []mailUser{h.admin, h.other, h.operator} {
		ctx := h.call(t, u, "mail/context", nil).ok(t)
		if ctx.UserID != u.id || ctx.Username != u.name || ctx.Role != u.role || ctx.TargetID != h.target || ctx.Environment != h.env ||
			ctx.RemoteSubject != h.route || ctx.MaxItems <= 0 || ctx.MaxItems > 10 {
			t.Fatal("管理员或目标不符")
		}
	}
	player := h.call(t, h.operator, "player?playerId="+largePlayer, nil).ok(t)
	if player.TargetID != h.target || len(player.List) != 1 || player.List[0].PlayerID != largePlayer || player.List[0].Deleted == nil || *player.List[0].Deleted {
		t.Fatal("核对角色时目标或大整数错误")
	}
	job := h.call(t, h.admin, "mail/job?jobId=1", nil).ok(t)
	if job.TargetID != h.target || job.JobID != "1" || job.PauseVersion != "1" || job.Status != "paused" || strings.Contains(job.LastError, privateMarker) {
		t.Fatal("任务目标、状态、暂停版本或错误脱敏错误")
	}
}

// ltmail 真实运行被迁移的调用方。先拒绝同站点的错误预设，再用具名会话走网关、发信、推送、读删。
func (h *mailLab) ltmail(t *testing.T) {
	dir := t.TempDir()
	preset := map[string]string{"gm": "http://" + h.addr["gm-1"], "gateway": h.addr["gate-1"], "username": h.admin.name,
		"password": h.gmPass, "userId": h.admin.id, "remoteSubject": h.route, "environment": h.env, "targetId": token(32)}
	for _, valid := range []bool{false, true} {
		if valid {
			preset["targetId"] = h.target
		}
		path := saveJSON(t, dir, "admin.json", preset)
		cmd := limitedCommand(t, dir, h.env, h.executable("ltmail"), "-smoke", "-gm-admin-file="+path)
		raw, err := cmd.CombinedOutput()
		msg := string(raw)
		for _, s := range []string{h.gmPass, h.gmToken, h.admin.cookie, "@tcp(", "gm_session="} {
			if strings.Contains(msg, s) {
				t.Fatal("ltmail 输出敏感信息")
			}
		}
		if !valid {
			if err == nil || !strings.Contains(msg, "GM 邮件账号或目标已变更") {
				t.Fatal("未拒绝错误预设目标")
			}
			count(t, h.player.DB, "SELECT COUNT(*) FROM players WHERE name='ltmail900'", 0)
			continue
		}
		if err != nil || !strings.Contains(msg, "邮箱推送、角标、阅读和删除通过") {
			t.Fatalf("ltmail 冒烟失败，诊断摘要 %.12s", sumBytes(raw))
		}
		mailCount(t, h.player, 1, "SELECT COUNT(*) FROM player_mails pm JOIN players p ON p.player_id=pm.player_id JOIN mails m ON m.id=pm.mail_id JOIN gm_ops_logs g ON g.target_player_id=p.player_id WHERE p.name='ltmail900' AND pm.read_at IS NOT NULL AND pm.deleted_at IS NOT NULL AND m.source='gm' AND m.business_id LIKE ? AND g.operator=? AND g.action='mail.send' AND g.result_code=0", h.target+":%", h.admin.name)
	}
}
