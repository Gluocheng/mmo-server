package main

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/go-sql-driver/mysql"
)

// 固定已核验的 MySQL 8.0.46 镜像，不读取本机数据库地址，也不自动拉镜像。
const image = "mysql@sha256:7dcddc01f13bab2f15cde676d44d01f61fc9f99fe7785e86196dfc07d358ae2b"
const label = "mmo.dbmigrate.run"
const collation = "utf8mb4_0900_ai_ci"

type sandbox struct {
	id, nonce, uuid, addr, password string
	admin                           *sql.DB
}
type database struct {
	*sandbox
	*sql.DB
	name, role, user, pass string
}

// token 为容器、数据库与每个角色的密码独立取样。
func token(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}

// docker 只允许本机 Docker Desktop Linux 命名管道或本机 Unix 套接字。
func docker(ctx context.Context, args ...string) *exec.Cmd {
	endpoint := "unix:///var/run/docker.sock"
	if runtime.GOOS == "windows" {
		endpoint = "npipe:////./pipe/dockerDesktopLinuxEngine"
	}
	cmd := exec.CommandContext(ctx, "docker", append([]string{"--host=" + endpoint}, args...)...)
	cmd.Env = cleanEnv(os.Environ())
	return cmd
}

// inspect 只读取容器所有权、挂载和端口，不输出含随机密码的环境配置。
func (s *sandbox) inspect(ctx context.Context, format string) (string, error) {
	b, err := docker(ctx, "inspect", "--type=container", "--format", format, s.id).Output()
	return strings.TrimSpace(string(b)), err
}

// owned 要求完整 ID 和本轮随机标签同时相符，避免通过容器名删除已有实例。
func (s *sandbox) owned(ctx context.Context) bool {
	if !regexp.MustCompile("^[0-9a-f]{64}$").MatchString(s.id) {
		return false
	}
	v, err := s.inspect(ctx, `{{.Id}} {{index .Config.Labels "mmo.dbmigrate.run"}}`)
	return err == nil && v == s.id+" "+s.nonce
}

// endpoint 必须只有一个端口映射、无已有挂载且使用独立的内存数据目录。
func endpoint(raw string) (string, error) {
	var host struct {
		Tmpfs  map[string]string
		Mounts []struct{ Type string }
		Ports  map[string][]struct{ HostIP, HostPort string }
	}
	if err := json.Unmarshal([]byte(raw), &host); err != nil {
		return "", err
	}
	for _, m := range host.Mounts {
		if m.Type != "tmpfs" {
			return "", fmt.Errorf("禁止挂载外部卷")
		}
	}
	ps := host.Ports["3306/tcp"]
	if host.Tmpfs["/var/lib/mysql"] == "" || len(ps) != 1 || ps[0].HostIP != "127.0.0.1" {
		return "", fmt.Errorf("非隔离的 MySQL 数据目录或端口")
	}
	for k, p := range host.Ports {
		if k != "3306/tcp" && len(p) > 0 {
			return "", fmt.Errorf("存在额外端口映射")
		}
	}
	n, err := strconv.Atoi(ps[0].HostPort)
	if err != nil || n <= 1024 || n > 65535 || n == 3306 {
		return "", fmt.Errorf("拒绝固定或非法端口")
	}
	return net.JoinHostPort("127.0.0.1", ps[0].HostPort), nil
}

// privateNetwork 每轮单独建桥接网络，不把临时 MySQL 接到已有容器所在的网络。
// 先注册网络清理，令后注册的容器清理先执行，且只删除本轮实际创建的网络。
func privateNetwork(t *testing.T, ctx context.Context, nonce string) string {
	t.Helper()
	out, err := docker(ctx, "network", "create", "--label", label+"="+nonce, "mmo-dbm-"+nonce).Output()
	must(t, err)
	id := strings.TrimSpace(string(out))
	if !regexp.MustCompile("^[0-9a-f]{64}$").MatchString(id) {
		t.Fatal("无法核实隔离网络 ID")
	}
	t.Cleanup(func() {
		clean, stop := context.WithTimeout(context.Background(), 15*time.Second)
		defer stop()
		info, err := docker(clean, "network", "inspect", "--format", `{{.Id}} {{index .Labels "mmo.dbmigrate.run"}}`, id).Output()
		if err != nil || strings.TrimSpace(string(info)) != id+" "+nonce {
			t.Errorf("隔离网络归属不符，拒绝清理 %s", id)
			return
		}
		if err := docker(clean, "network", "rm", id).Run(); err != nil {
			t.Errorf("清理隔离网络失败 %s: %v", id, err)
			return
		}
		t.Logf("已清理本轮网络 %.12s", id)
	})
	return id
}

// start 先在全新容器内验证最终 TCP 实例的 UUID，才建立首条宿主机回环连接。
func start(t *testing.T) *sandbox {
	t.Helper()
	s := &sandbox{nonce: token(6), password: token(24)}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	// 仅发布恢复演练启用本轮 tmpfs 内的二进制日志，记录实际共同停写点。
	logMode := "--skip-log-bin"
	if *mode == "release" {
		logMode = "--log-bin=mysql-bin"
	}
	network := privateNetwork(t, ctx, s.nonce)
	cmd := docker(ctx, "run", "--pull=never", "--rm", "--detach", "--network", network, "--label", label+"="+s.nonce,
		"--name", "mmo-dbm-"+s.nonce, "--tmpfs=/var/lib/mysql:rw,nosuid,size=768m", "-p", "127.0.0.1::3306",
		"-e", "MYSQL_ROOT_PASSWORD", "-e", "MYSQL_ROOT_HOST=%", image,
		"--character-set-server=utf8mb4", "--collation-server="+collation, "--innodb-buffer-pool-size=64M", logMode)
	cmd.Env = append(cmd.Env, "MYSQL_ROOT_PASSWORD="+s.password)
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("启动本地隔离 MySQL 失败，请确认已缓存 %s：%v", image, err)
	}
	s.id = strings.TrimSpace(string(out))
	t.Cleanup(func() {
		if s.admin != nil {
			_ = s.admin.Close()
		}
		clean, stop := context.WithTimeout(context.Background(), 25*time.Second)
		defer stop()
		if !s.owned(clean) {
			t.Errorf("容器所有权校验失败，拒绝清理 %q", s.id)
			return
		}
		if err := docker(clean, "rm", "--force", s.id).Run(); err != nil {
			t.Errorf("清理容器失败 %s: %v", s.id, err)
			return
		}
		t.Logf("已清理本轮容器 %.12s", s.id)
	})
	if !s.owned(ctx) {
		t.Fatal("无法核实容器归属")
	}
	attached, err := s.inspect(ctx, `{{range .NetworkSettings.Networks}}{{.NetworkID}}{{end}}`)
	if err != nil || attached != network {
		t.Fatal("MySQL 未独占本轮隔离网络")
	}
	raw, err := s.inspect(ctx, `{"Tmpfs":{{json .HostConfig.Tmpfs}},"Mounts":{{json .Mounts}},"Ports":{{json .NetworkSettings.Ports}}}`)
	must(t, err)
	s.addr, err = endpoint(raw)
	must(t, err)
	out, err = docker(ctx, "exec", s.id, "sh", "-c", `export MYSQL_PWD="$MYSQL_ROOT_PASSWORD"; until mysql --protocol=tcp -h127.0.0.1 -uroot -NBe "SELECT @@server_uuid" 2>/dev/null; do sleep 1; done`).Output()
	must(t, err)
	s.uuid = strings.TrimSpace(string(out))
	if !regexp.MustCompile("^[a-f0-9-]{36}$").MatchString(s.uuid) || !s.owned(ctx) {
		t.Fatal("容器身份校验失败")
	}
	s.admin = s.connect(t, "root", s.password, "")
	var version, chr, coll, mode string
	must(t, s.admin.QueryRow("SELECT VERSION(),@@character_set_server,@@collation_server,@@sql_mode").Scan(&version, &chr, &coll, &mode))
	if version != "8.0.46" || chr != "utf8mb4" || coll != collation {
		t.Fatal("MySQL 版本或排序规则不符")
	}
	t.Logf("临时容器 %.12s，%s，MySQL %s %s %s，SQL 模式 %s", s.id, s.addr, version, chr, coll, mode)
	return s
}

// dsn 每个连接仅使用本轮容器现场验证的端点和本轮账号。
func (s *sandbox) dsn(user, pass, name string) string {
	cfg := mysql.NewConfig()
	cfg.Net, cfg.Addr, cfg.User, cfg.Passwd, cfg.DBName = "tcp", s.addr, user, pass, name
	cfg.ParseTime = true
	cfg.Timeout = 3 * time.Second
	cfg.ReadTimeout = 30 * time.Second
	cfg.WriteTimeout = 10 * time.Second
	return cfg.FormatDSN()
}

// connect 凭证和实际 UUID、库名都匹配后，方可执行任何写操作。
func (s *sandbox) connect(t *testing.T, user, pass, name string) *sql.DB {
	t.Helper()
	db, err := sql.Open("mysql", s.dsn(user, pass, name))
	must(t, err)
	db.SetMaxOpenConns(3)
	var uuid, actual string
	err = db.QueryRow("SELECT @@server_uuid, COALESCE(DATABASE(),'')").Scan(&uuid, &actual)
	if err != nil || uuid != s.uuid || actual != name {
		_ = db.Close()
		t.Fatalf("临时 MySQL 身份不符或不可访问：%v", err)
	}
	return db
}

// newDB 库名只含字母和数字，避免数据库 GRANT 中下划线的通配语义。
func (s *sandbox) newDB(t *testing.T, role string) *database {
	t.Helper()
	name := "dbm" + s.nonce + role + token(4)
	if role != "player" && role != "config" {
		t.Fatal("未授权的测试角色")
	}
	execSQL(t, s.admin, "CREATE DATABASE "+name+" CHARACTER SET utf8mb4 COLLATE "+collation)
	d := &database{sandbox: s, DB: s.connect(t, "root", s.password, name), name: name, role: role}
	t.Cleanup(func() { _ = d.Close() })
	d.user, d.pass = d.account(t, "ALL PRIVILEGES", "*")
	return d
}

// account 仅对本次新库或指定表授权，建账号时不打印潜在的敏感错误文本。
func (d *database) account(t *testing.T, privileges, table string) (string, string) {
	t.Helper()
	user, pass := "u"+token(8), token(24)
	if _, err := d.admin.Exec("CREATE USER '" + user + "'@'%' IDENTIFIED BY '" + pass + "'"); err != nil {
		t.Fatal("创建专属账号失败")
	}
	execSQL(t, d.admin, "GRANT "+privileges+" ON "+d.name+"."+table+" TO '"+user+"'@'%'")
	return user, pass
}

// must 给所有夹具准备与检查失败保留准确文件行号。
func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// execSQL 只接收本地固定样本或本轮生成的标识符。
func execSQL(t *testing.T, db *sql.DB, q string, args ...any) {
	t.Helper()
	_, err := db.Exec(q, args...)
	must(t, err)
}

// TestIsolationGuards 普通单测只验证本地防误连条件，不调用 Docker。
func TestIsolationGuards(t *testing.T) {
	good := `{"Tmpfs":{"/var/lib/mysql":"rw"},"Mounts":[],"Ports":{"3306/tcp":[{"HostIP":"127.0.0.1","HostPort":"47988"}]}}`
	if _, err := endpoint(good); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"{}", strings.ReplaceAll(good, "127.0.0.1", "0.0.0.0"), strings.ReplaceAll(good, "47988", "3306"), strings.ReplaceAll(good, "/var/lib/mysql", "/data"), strings.ReplaceAll(good, "[]", `[{"Type":"volume"}]`)} {
		if _, err := endpoint(bad); err == nil {
			t.Fatal("未拒绝错误端点")
		}
	}
	env := cleanEnv([]string{"MMO_MAIL_FAULT_PORT=1", "MMO_TEST_CHILD_INBOX=1", "MYSQL_HOST=1", "DOCKER_HOST=1", "NATS_URL=1", "REDIS_URL=1", "mmo_deploy_env=1"})
	if strings.Contains(strings.Join(env, "\n"), "=1") {
		t.Fatal("继承了外部连接参数")
	}
	for _, mode := range []string{"accept", "runtime", "fixtures", "release"} {
		if run([]string{mode, "-profile=other"}) == nil {
			t.Fatal("未拒绝命令行注入")
		}
	}
}
