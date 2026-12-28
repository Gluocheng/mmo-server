// Package dbmigrate 负责核对单库身份、迁移历史、实际结构和关键数据。
// 不初始化节点或迁移驱动；仅核验非空配表时复用既有只读加载器。
package dbmigrate

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"os"
	"reflect"
	"regexp"
	"strings"

	"github.com/example/mmo-server/migrations"
)

// Binding 是发布系统独立提供的单库目标，禁止从待检查连接反推。
type Binding struct {
	ServerUUID   string `json:"server_uuid"`
	Database     string `json:"database"`
	Version      int    `json:"version"`
	SQLSHA256    string `json:"sql_sha256"`
	SchemaSHA256 string `json:"schema_sha256"`
}

// TableDigest 保存非空配表的行数和主键顺序下的业务字段摘要。
type TableDigest struct {
	Rows   int64  `json:"rows"`
	SHA256 string `json:"sha256"`
}

// Snapshot 的零版本专指未导入且没有 cfg_version 行的空库。
type Snapshot struct {
	Version int64                  `json:"version"`
	Tables  map[string]TableDigest `json:"tables"`
}

// ContentPlan 固定导入前后预期，重试不得覆盖其他发布。
type ContentPlan struct {
	Import            bool     `json:"import"`
	PreviousReleaseID string   `json:"previous_release_id"`
	PackageSHA256     string   `json:"package_sha256"`
	Before            Snapshot `json:"before"`
	After             Snapshot `json:"after"`
}

// Release 是 CLI、节点和导入器共用的不可变发布单。
type Release struct {
	Env     string      `json:"env"`
	ID      string      `json:"release_id"`
	Player  Binding     `json:"player"`
	Config  Binding     `json:"config"`
	Content ContentPlan `json:"content"`
}

// Manifest 记录受版本管理的模型表快照。元数据表独立于模型表。
type Manifest struct {
	Role         string            `json:"role"`
	Version      int               `json:"version"`
	MySQL        string            `json:"mysql"`
	Collation    string            `json:"collation"`
	Tables       map[string]string `json:"tables"`
	SQLSHA256    string            `json:"sql_sha256"`
	SchemaSHA256 string            `json:"schema_sha256"`
	File         string            `json:"-"`
}

var (
	safeName     = regexp.MustCompile("^[A-Za-z0-9_-]{1,64}$")
	releaseID    = regexp.MustCompile("^[a-zA-Z0-9_.-]{1,128}$")
	uuidFormat   = regexp.MustCompile("^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$")
	digestFormat = regexp.MustCompile("^[0-9a-f]{64}$")
	sqlName      = regexp.MustCompile("^[0-9]{6}_[a-z_]+[.]up[.]sql$")
)

// digest 按原始字节计算，禁止隐式换行转换。
func digest(b []byte) string { return fmt.Sprintf("%x", sha256.Sum256(b)) }

// digestJSON 用 Go JSON 对字符串键的稳定排序固定摘要输入。
func digestJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return digest(b)
}

// uniqueFields 编码库遇到同名键默认使用最后一个值。拒绝这种有歧义的发布单和领取流水。
func uniqueFields(b []byte) bool {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	var value func() bool
	value = func() bool {
		t, err := dec.Token()
		if err != nil {
			return false
		}
		if t != json.Delim('{') && t != json.Delim('[') {
			return true
		}
		seen := map[string]bool{}
		for dec.More() {
			if t == json.Delim('{') {
				k, err := dec.Token()
				name, ok := k.(string)
				name = strings.ToLower(name)
				if err != nil || !ok || seen[name] {
					return false
				}
				seen[name] = true
			}
			if !value() {
				return false
			}
		}
		_, err = dec.Token()
		return err == nil
	}
	return value() && dec.Decode(new(any)) == io.EOF
}

// readJSON 严格限制独立发布文件，避免漏填和误读集群配置，不输出文件内容。
func readJSON(path string, v any) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return invalid("file_unreadable", "input", "无法读取指定文件")
	}
	return decodeJSON(b, v)
}

// decodeJSON 严格检查已经一次性读取的配置字节，拒绝未知字段和歧义键。
func decodeJSON(b []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if dec.Decode(v) != nil || !uniqueFields(b) {
		return invalid("invalid_json", "input", "配置 JSON 不符合约定")
	}
	return nil
}

// ReadRelease 在尝试连接前核验完整发布单和两个嵌入版本。
func ReadRelease(path, env string) (Release, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return Release{}, invalid("file_unreadable", "release", "无法读取发布单")
	}
	return ParseRelease(raw, env)
}

// DecodeStrict 校验制品及窗口证据，拒绝未知字段和重复键。
func DecodeStrict(raw []byte, v any) error { return decodeJSON(raw, v) }

// ParseRelease 在散列和执行之间使用同一份字节，禁止二次打开导致发布单漂移。
func ParseRelease(raw []byte, env string) (Release, error) {
	var r Release
	if err := decodeJSON(raw, &r); err != nil {
		return r, err
	}
	if r.Content.Import {
		// 空字符串是明确的首单，不能让 null 或省略字段被折叠成首单。
		var presence struct {
			Content struct {
				Previous *string `json:"previous_release_id"`
			} `json:"content"`
		}
		if json.Unmarshal(raw, &presence) != nil || presence.Content.Previous == nil {
			return r, invalid("content_plan", "content.previous_release_id", "导入必须显式提供字符串，首次填空字符串")
		}
	}
	return r, r.Validate(env)
}

// Target 只接受明确的库角色，避免传错参数时回落到业务库。
func (r Release) Target(role string) (Binding, error) {
	switch role {
	case "player":
		return r.Player, nil
	case "config":
		return r.Config, nil
	}
	return Binding{}, invalid("db_role", "db", "库角色必须为 player 或 config")
}

// Validate 对同实例大小写不同的同名库也保守拒绝，避免跨平台别名。
func (r Release) Validate(env string) error {
	if !releaseID.MatchString(r.ID) || env == "" || r.Env != env || !releaseID.MatchString(env) {
		return invalid("release_identity", "release", "发布号或部署环境不匹配")
	}
	if strings.EqualFold(r.Player.ServerUUID, r.Config.ServerUUID) && strings.EqualFold(r.Player.Database, r.Config.Database) {
		return invalid("duplicate_binding", "release", "两库绑定重复")
	}
	for _, role := range []string{"player", "config"} {
		b, _ := r.Target(role)
		if !safeName.MatchString(b.Database) || !uuidFormat.MatchString(b.ServerUUID) || b.Version < 1 {
			return invalid("binding_invalid", role, "目标库身份缺失或非法")
		}
		list, err := Catalog(role)
		if err != nil {
			return err
		}
		if b.Version != len(list) || b.SQLSHA256 != list[len(list)-1].SQLSHA256 || b.SchemaSHA256 != list[len(list)-1].SchemaSHA256 {
			return invalid("target_mismatch", role, role+" 目标版本或摘要不匹配")
		}
		if role == "config" {
			if err = r.validateContent(list[len(list)-1]); err != nil {
				return err
			}
		}
	}
	_, err := metadata("config")
	return err
}

// validateContent 严格区分空快照、重复执行和主动的新导入。
func (r Release) validateContent(m Manifest) error {
	p := r.Content
	for _, s := range []Snapshot{p.Before, p.After} {
		if s.Version < 0 || s.Tables == nil || (s.Version == 0) != (len(s.Tables) == 0) {
			return invalid("content_plan", "content.version", "配表版本与行集不匹配")
		}
		for name, d := range s.Tables {
			if _, ok := m.Tables[name]; !ok || name == "cfg_version" || d.Rows < 1 || !digestFormat.MatchString(d.SHA256) {
				return invalid("content_plan", "content.tables", "配表行摘要非法")
			}
		}
	}
	if p.PreviousReleaseID != "" && (!releaseID.MatchString(p.PreviousReleaseID) || p.Before.Version == 0 || p.PreviousReleaseID == r.ID) {
		return invalid("content_plan", "content.previous_release_id", "前次导入号非法")
	}
	if p.Import {
		if !digestFormat.MatchString(p.PackageSHA256) || p.Before.Version == math.MaxInt64 || p.After.Version != p.Before.Version+1 {
			return invalid("content_plan", "content.import", "导入包或版本变化非法")
		}
	} else if !reflect.DeepEqual(p.Before, p.After) || (p.PackageSHA256 != "" && !digestFormat.MatchString(p.PackageSHA256)) {
		return invalid("content_plan", "content.after", "未导入时不能改变内容")
	}
	return nil
}

// loadManifest 结构校验包含完整建表定义，只有固定标识符能进入后续查询。
func loadManifest(file, role string, version int) (Manifest, error) {
	var m Manifest
	b, err := migrations.Files.ReadFile("manifest/" + file + ".json")
	if err != nil || json.Unmarshal(b, &m) != nil || m.Role != role || m.Version != version || len(m.Tables) == 0 || m.SchemaSHA256 != digestJSON(m.Tables) || bytes.Contains(b, []byte{13}) {
		return m, invalid("manifest_digest", file, "内嵌结构清单损坏")
	}
	if m.MySQL != frozenMySQL {
		return m, invalid("manifest_version", file, "清单与已验证 MySQL 小版本不符")
	}
	for name := range m.Tables {
		if !safeName.MatchString(name) {
			return m, invalid("manifest_object", file, "清单对象名非法")
		}
	}
	return m, nil
}

// Catalog 按文件名核对连续版本和原始 SQL 摘要，顺序与执行驱动一致。
func Catalog(role string) ([]Manifest, error) {
	if role != "player" && role != "config" {
		return nil, invalid("db_role", "db", "库角色错误")
	}
	files, err := migrations.Files.ReadDir(role)
	docs, e := migrations.Files.ReadDir("manifest/" + role)
	if err != nil || e != nil || len(files) == 0 || len(files) != len(docs) {
		return nil, invalid("manifest_count", role, "迁移文件与清单数量不一致")
	}
	list := make([]Manifest, 0, len(files))
	for i, f := range files {
		v := i + 1
		prefix := fmt.Sprintf("%06d", v)
		if !sqlName.MatchString(f.Name()) || !strings.HasPrefix(f.Name(), prefix+"_") {
			return nil, invalid("manifest_gap", role, "迁移版本必须从 1 连续递增")
		}
		m, err := loadManifest(role+"/"+prefix, role, v)
		if err != nil {
			return nil, err
		}
		m.File = f.Name()
		b, err := migrations.Files.ReadFile(role + "/" + m.File)
		if err != nil || bytes.Contains(b, []byte{13}) || digest(b) != m.SQLSHA256 {
			return nil, invalid("manifest_digest", role, "内嵌迁移 SQL 摘要不匹配")
		}
		list = append(list, m)
	}
	return list, nil
}
