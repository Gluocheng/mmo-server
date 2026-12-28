package dbmigrate

import (
	"context"
	"database/sql"
	"encoding/json"
	"maps"
	"os"
)

// ReadImportPolicy 开发模式兼容原有 cluster 文件。版本化导入必须使用独立的配置库 profile，
// 禁止附带业务库连接或从应用配置猜测连接；不加载节点、Redis、NATS。
func ReadImportPolicy(path, releaseFile, deploy string) (Policy, string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return Policy{}, "", invalid("file_unreadable", "profile", "无法读取配表 profile")
	}
	var profile struct {
		Env   string `json:"env"`
		MySQL struct {
			Mode string `json:"schema_mode"`
			DSN  string `json:"config_dsn"`
		} `json:"mysql"`
	}
	if json.Unmarshal(raw, &profile) != nil || !uniqueFields(raw) || profile.MySQL.DSN == "" {
		return Policy{}, "", invalid("invalid_json", "profile", "配置库 profile 缺失或不完整")
	}
	p, err := ResolvePolicy(profile.Env, profile.MySQL.Mode, deploy, releaseFile)
	if err != nil {
		return Policy{}, "", err
	}
	if !p.Auto() {
		// 只允许 env、mysql.schema_mode、mysql.config_dsn，拒绝集群 profile 或多余凭证。
		if err = decodeJSON(raw, &profile); err != nil {
			return Policy{}, "", err
		}
	}
	return p, profile.MySQL.DSN, nil
}

// CheckPackage 在打开任何连接前校验包字节和独立生成的写后预期，拒绝无导入计划的发布。
func (p Policy) CheckPackage(digest string, expected Snapshot) error {
	if p.auto {
		return nil
	}
	plan := p.release.Content
	if !plan.Import {
		return invalid("import_disabled", "content.import", "发布单未授权导入")
	}
	if digest != plan.PackageSHA256 {
		return mismatch("package_digest", "content.package_sha256", "输入包摘要不匹配")
	}
	if expected.Version != plan.After.Version || !maps.Equal(expected.Tables, plan.After.Tables) {
		return mismatch("content_plan", "content.after", "输入行集与核准快照不匹配")
	}
	return nil
}

// OpenImportDB 只返回配置库专用池。版本化调用方只借用一次连接并立即核实绑定，
// 不得在锁内换用连接池或为导入器开启多语句执行。
func (p Policy) OpenImportDB(ctx context.Context, dsn string) (*sql.DB, error) {
	if p.auto {
		return p.OpenNodePool(ctx, "config", dsn)
	}
	if p.release.Env == "" {
		return nil, invalid("release_identity", "release", "缺少发布单")
	}
	return openSingle(dsn, p.release.Config.Database, false)
}

// CheckImportSchema 在配置库锁内按精确目标检查版本、成功历史与所需表定义。
// 导入身份不要求看全库级对象，仅使用已授权表的 SELECT 能力。
func CheckImportSchema(ctx context.Context, c *sql.Conn) error {
	if err := VerifyHead(ctx, c, "config"); err != nil {
		return err
	}
	versions, err := Catalog("config")
	if err != nil {
		return err
	}
	want, err := metadata("config")
	if err != nil {
		return err
	}
	maps.Copy(want, versions[len(versions)-1].Tables)
	names := make(map[string]bool, len(want))
	rows, err := c.QueryContext(ctx, "SELECT table_name FROM information_schema.tables WHERE BINARY table_schema=BINARY DATABASE() AND table_type='BASE TABLE'")
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		if err = rows.Scan(&name); err != nil {
			return err
		}
		names[name] = true
	}
	if err = rows.Err(); err != nil {
		return err
	}
	return checkDefinitions(ctx, c, names, want)
}

// ImportState 在同一事务内按发布号确定唯一允许的状态。存在回执只能验证后态，不再执行写入。
// 即使其他发布产生相同行集，最新回执也必须属于本单或核准的前一单。
func ImportState(ctx context.Context, tx *sql.Tx, r Release) (bool, error) {
	var exists bool
	if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM mmo_config_imports WHERE release_id=?)", r.ID).Scan(&exists); err != nil {
		return false, err
	}
	if err := verifyContent(ctx, tx, r, true, exists); err != nil {
		return false, err
	}
	return exists, nil
}

// RecordImport 在替换行、提升版本的同一事务内追加回执，提交前按原发布单从数据库读回验真。
func RecordImport(ctx context.Context, tx *sql.Tx, r Release) error {
	p := r.Content
	_, err := tx.ExecContext(ctx, `INSERT INTO mmo_config_imports
 (release_id,previous_release_id,package_sha256,before_version,after_version,before_sha256,after_sha256)
 VALUES (?,?,?,?,?,?,?)`, r.ID, p.PreviousReleaseID, p.PackageSHA256, p.Before.Version, p.After.Version, p.Before.Hash(), p.After.Hash())
	if err != nil {
		return err
	}
	return verifyContent(ctx, tx, r, true, true)
}
