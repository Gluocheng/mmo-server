package dbmigrate

import (
	"testing"
)

// TestExplicitEndpoint 覆盖驱动会自动补足的网络、地址或端口，只解析配置不拨号。
func TestExplicitEndpoint(t *testing.T) {
	for _, tc := range []struct {
		address string
		valid   bool
	}{
		{"", false}, {"tcp", false}, {"tcp()", false}, {"tcp(:3306)", false}, {"tcp(mysql)", false},
		{"tcp(mysql:0)", false}, {"tcp(mysql:3306)", true}, {"tcp([::1]:3306)", true}, {"tcp(0.0.0.0:1234)", false},
		{"unix", false}, {"unix()", false}, {"unix(relative.sock)", false}, {"unix(/run/test.sock)", true},
		{"(mysql:3306)", false}, {"custom(host:3306)", false},
	} {
		cfg, err := mysqlConfig("user:p@ss/w@"+tc.address+"/target?parseTime=false", "target", false)
		if (err == nil) != tc.valid {
			t.Errorf("端点 %q 通过=%v", tc.address, err == nil)
			continue
		}
		if tc.valid && (!cfg.ParseTime || cfg.MultiStatements) {
			t.Fatal("连接选项异常")
		}
		if !tc.valid && Diagnose(err).Category != "endpoint" {
			t.Fatalf("端点 %q 分类错误 %v", tc.address, err)
		}
	}
}

// TestServerIdentity 实例、版本和库名逐个变更，禁止依靠版本前缀接管别的小版本。
func TestServerIdentity(t *testing.T) {
	b := Binding{ServerUUID: "instance", Database: "target"}
	for _, tc := range []struct{ uuid, name, version, object string }{
		{"instance", "target", "8.0.46", ""},
		{"other", "target", "8.0.46", "server_uuid"},
		{"instance", "other", "8.0.46", "database"},
		{"instance", "target", "8.0.45", "mysql.version"},
		{"instance", "target", "8.0.46-other", "mysql.version"},
	} {
		err := checkServer(b, tc.uuid, tc.name, tc.version)
		if (err == nil) != (tc.object == "") || Diagnose(err).Object != tc.object {
			t.Error(tc, err)
		}
	}
}

// TestGrantScope 使用带下划线的库名；部分撤权开启后反斜线是实际库名的一部分。
func TestGrantScope(t *testing.T) {
	for _, tc := range []struct {
		partial bool
		scope   string
		ok      bool
	}{
		{false, "my_db", true}, {false, `my\_db`, true}, {false, `my\\_db`, false},
		{true, "my_db", true}, {true, `my\_db`, false}, {true, "MY_DB", false},
		{false, "my%", false}, {false, "xyz", false},
	} {
		if exactGrant(tc.scope, "my_db", tc.partial) != tc.ok {
			t.Error(tc)
		}
	}
}
