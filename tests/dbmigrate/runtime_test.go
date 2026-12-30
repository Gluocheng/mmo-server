package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/go-sql-driver/mysql"
)

// runtimeLab 只持有本轮验证过的 MySQL、临时目录和本轮编译的二进制。
type runtimeLab struct {
	*sandbox
	migrate, dir, importer string
}
type credential struct{ User, Pass string }

// saveJSON 生成单次测试的独立凭证与发布单，不复用工作区配置。
func saveJSON(t *testing.T, dir, name string, value any) string {
	t.Helper()
	data, err := json.Marshal(value)
	must(t, err)
	path := filepath.Join(dir, name)
	must(t, os.WriteFile(path, data, 0600))
	return path
}

// buildPrograms 禁止隐式下载或复用 bin 目录的旧产物。
func (l *runtimeLab) buildPrograms(t *testing.T, targets ...string) {
	t.Helper()
	args := []string{"build", "-mod=readonly", "-o", l.dir + string(os.PathSeparator)}
	cmd := exec.Command("go", append(args, targets...)...)
	cmd.Dir = "../.."
	cmd.Env = cleanEnv(os.Environ())
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("构建 %v 失败 %s", targets, out)
	}
}

// executable 只解析本轮临时构建目录。
func (l *runtimeLab) executable(name string) string {
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	return filepath.Join(l.dir, name)
}

// sqliteCases 精确选中原有内存库测试，不运行依赖宿主环境的故障注入套件。
func sqliteCases(t *testing.T) {
	for pkg, names := range map[string][]string{
		"persistence": {"TestAutoMigrateInitializesPlayerIDSequenceAboveHistory", "TestNextPlayerIDInTxRollsBackSequence", "TestMailResumeMigration", "TestMigrateRewardMails", "TestInjectedStores"},
		"gmapp":       {"TestConfigCatalogListsNames"},
	} {
		c := exec.Command("go", "test", "-mod=readonly", "-count=1", "-json", "-run", "^("+strings.Join(names, "|")+")$", "./internal/"+pkg)
		c.Dir = "../.."
		c.Env = cleanEnv(os.Environ())
		raw, err := c.Output()
		var log bytes.Buffer
		e := verifyEvents(bytes.NewReader(raw), &log, "github.com/example/mmo-server/internal/"+pkg, names)
		if err != nil || e != nil {
			t.Fatalf("SQLite %s 未通过 %v %v %s", pkg, err, e, log.String())
		}
		t.Log("SQLite 已执行", names)
	}
}

// restricted 为首次进入持久层的只读连接或独立导入器创建身份。
func (d *database) restricted(t *testing.T, importer bool) credential {
	t.Helper()
	role := "metadata"
	if d.role == "config" {
		role = "config"
	}
	if importer {
		role = "import"
	}
	return d.restrictedFor(t, role)
}

// playerRights 只列本轮业务操作实际需要的表，不给网关账号任何业务表权限。
var playerRights = map[string]map[string]string{
	"login": {"accounts": "SELECT,INSERT,UPDATE"},
	"gm":    {"gm_users": "SELECT,INSERT", "gm_roles": "SELECT"},
	"game": {
		"players": "SELECT,UPDATE", "player_equipment": "SELECT", "inventory_items": "SELECT,INSERT,UPDATE",
		"player_mails": "SELECT,UPDATE", "mail_claim_logs": "SELECT,INSERT", "mails": "SELECT",
		"mail_attachments": "SELECT", "gm_ops_logs": "INSERT", "player_reward_claims": "SELECT",
	},
}

// TestGMBootstrapRights 独立约束引导账号的业务表权限，避免授权和验收共用同一清单时误放宽。
func TestGMBootstrapRights(t *testing.T) {
	want := map[string]string{"gm_users": "SELECT,INSERT", "gm_roles": "SELECT"}
	if !maps.Equal(playerRights["gm"], want) {
		t.Fatalf("GM 引导权限不符，实际 %v，预期 %v", playerRights["gm"], want)
	}
}

// restrictedFor 逐表授权，显式验证无全局或库级权限，逐项核对表授权。
func (d *database) restrictedFor(t *testing.T, role string) credential {
	t.Helper()
	importer := role == "import"
	user, pass := d.account(t, "SELECT", "schema_migrations")
	principal := "'" + user + "'@'%'"
	grants := map[string]bool{"schema_migrations.SELECT": true}
	for _, name := range tableNames(t, d.DB) {
		if name == "schema_migrations" || name == "mmo_config_imports" && !importer {
			continue
		}
		rights := "SELECT"
		if name != "mmo_schema_history" {
			switch {
			case importer && name == "mmo_config_imports":
				rights += ",INSERT"
			case importer && name == "cfg_version":
				rights += ",INSERT,UPDATE"
			case importer:
				rights += ",INSERT,DELETE"
			case role == "game" && name == "player_reward_claims":
				// 正式 game 启动要对旧奖励 SELECT ... FOR UPDATE。仅当该受限账号
				// 实测被 MySQL 拒绝时补该表 UPDATE，无权修改结构或迁移记录。
				execSQL(t, d.admin, "GRANT SELECT ON "+d.name+"."+name+" TO "+principal)
				db := d.connect(t, user, pass, d.name)
				defer db.Close()
				const query = "SELECT * FROM player_reward_claims LIMIT 0 FOR UPDATE"
				if _, err := db.Exec(query); err != nil {
					var server *mysql.MySQLError
					if !errors.As(err, &server) || server.Number != 1142 {
						t.Fatal("旧奖励锁定读诊断不符")
					}
					rights += ",UPDATE"
					t.Log("MySQL 拒绝仅 SELECT 的旧奖励锁定读 (1142)，核验增加该业务表 UPDATE 后可执行")
					execSQL(t, d.admin, "GRANT UPDATE ON "+d.name+"."+name+" TO "+principal)
					execSQL(t, db, query)
				}
			case d.role == "player":
				rights = playerRights[role][name]
				if rights == "" {
					continue
				}
			}
		}
		execSQL(t, d.admin, "GRANT "+rights+" ON "+d.name+"."+name+" TO "+principal)
		for _, p := range strings.Split(rights, ",") {
			grants[name+"."+p] = true
		}
	}
	count(t, d.admin, "SELECT COUNT(*) FROM information_schema.USER_PRIVILEGES WHERE GRANTEE="+fmt.Sprintf("%q", principal)+" AND PRIVILEGE_TYPE<>'USAGE'", 0)
	count(t, d.admin, "SELECT COUNT(*) FROM information_schema.SCHEMA_PRIVILEGES WHERE GRANTEE="+fmt.Sprintf("%q", principal), 0)
	rs, err := d.admin.Query("SELECT TABLE_SCHEMA,TABLE_NAME,PRIVILEGE_TYPE FROM information_schema.TABLE_PRIVILEGES WHERE GRANTEE=?", principal)
	must(t, err)
	defer rs.Close()
	actual := map[string]bool{}
	for rs.Next() {
		var db, name, priv string
		must(t, rs.Scan(&db, &name, &priv))
		if db != d.name {
			t.Fatal("越库授权")
		}
		actual[name+"."+priv] = true
	}
	must(t, rs.Err())
	if !maps.Equal(grants, actual) {
		t.Fatal("表权限与预期不符")
	}
	return credential{user, pass}
}

// migrated 使用正式工具创建空库或接管带旧奖励样本的业务库。
func (l *runtimeLab) migrated(t *testing.T, role string, legacy bool) *database {
	t.Helper()
	d := l.newDB(t, role)
	r := newRun(t, d, l.migrate, legacy)
	if legacy {
		d.applyVersion(t, 1)
		oldPlayer(t, d.DB)
		execSQL(t, d.DB, "DELETE FROM inventory_items")
		execSQL(t, d.DB, "DELETE FROM mail_delivery_jobs")
		r.check(t, 0, false, "baseline", "-version=1")
	}
	r.check(t, 0, false, "up")
	return d
}

// runRuntime 不依赖节点已就绪才运行 SQLite、延迟入口或导入器，缺任一必需路径都不能过关。
func runRuntime(t *testing.T, s *sandbox, cli string) {
	l := &runtimeLab{sandbox: s, migrate: cli, dir: t.TempDir()}
	t.Run("DB-10/sqlite", sqliteCases)
	t.Run("buildImport", func(t *testing.T) { l.buildPrograms(t, "./gameconfig/cmd/import"); l.importer = l.executable("import") })
	t.Run("buildNodes", func(t *testing.T) {
		l.buildPrograms(t, "./cmd/master", "./cmd/login", "./cmd/game", "./cmd/gateway", "./cmd/gm")
	})
	if l.importer != "" {
		l.importTests(t)
	}
	l.entryTests(t)
	if l.importer != "" {
		l.nodeTests(t)
	}
}

// limitedCommand 只给子进程环境白名单及独立部署标识，拒绝隐式加载工作区文件。
func limitedCommand(t *testing.T, dir, env, binary string, args ...string) *exec.Cmd {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	t.Cleanup(cancel)
	c := exec.CommandContext(ctx, binary, args...)
	c.Dir = dir
	c.Env = append(cleanEnv(os.Environ()), "MMO_DEPLOY_ENV="+env)
	return c
}
