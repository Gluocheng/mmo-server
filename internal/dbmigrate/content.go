package dbmigrate

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"

	gcruntime "github.com/example/mmo-server/gameconfig/pkg/runtime"
	"gorm.io/driver/mysql"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// RowReader 同时支持专用连接和后续导入器写入事务内的读回。
type RowReader interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

// Hash 按表名有序计算非空表摘要集合的摘要，内容版本单独比对。
func (s Snapshot) Hash() string { return digestJSON(s.Tables) }

// tableDigest V1 配表首列均为主键。依模型列序生成逐行 JSON 数组及 LF，显式区分布尔、浮点和空值。
func tableDigest(ctx context.Context, q RowReader, name string) (TableDigest, error) {
	var d TableDigest
	// 显式传参让驱动使用预处理协议，将 FLOAT 原始精度交给 Go 统一编码。
	rows, err := q.QueryContext(ctx, "SELECT * FROM `"+name+"` WHERE ? ORDER BY 1", true)
	if err != nil {
		return d, err
	}
	defer rows.Close()
	cols, err := rows.ColumnTypes()
	if err != nil {
		return d, err
	}
	raw := make([]sql.RawBytes, len(cols))
	args := make([]any, len(cols))
	values := make([]any, len(cols))
	for i := range args {
		args[i] = &raw[i]
	}
	h := sha256.New()
	enc := json.NewEncoder(h)
	for rows.Next() {
		if err = rows.Scan(args...); err != nil {
			return d, err
		}
		for i, b := range raw {
			if b == nil {
				values[i] = nil
				continue
			}
			s := string(b)
			switch cols[i].DatabaseTypeName() {
			case "TINYINT":
				if s != "0" && s != "1" {
					return d, mismatch("content_boolean", name, name+" 布尔值异常")
				}
				values[i] = s == "1"
			case "INT", "BIGINT":
				values[i], err = strconv.ParseInt(s, 10, 64)
			case "FLOAT":
				var x float64
				x, err = strconv.ParseFloat(s, 32)
				values[i] = float32(x)
			case "VARCHAR", "TEXT":
				values[i] = s
			default:
				return d, mismatch("content_type", name, name+" 不支持的字段类型")
			}
			if err != nil {
				return d, mismatch("content_encoding", name, name+" 字段编码异常")
			}
		}
		if err = enc.Encode(values); err != nil {
			return d, err
		}
		d.Rows++
	}
	if err = rows.Err(); err != nil {
		return d, err
	}
	d.SHA256 = fmt.Sprintf("%x", h.Sum(nil))
	return d, nil
}

// ReadSnapshot 在已通过结构验证的配置库只读提取实际快照，不把读取结果当作本次发布期望。
func ReadSnapshot(ctx context.Context, q RowReader) (Snapshot, error) {
	s := Snapshot{Tables: map[string]TableDigest{}}
	var count, id int
	err := q.QueryRowContext(ctx, "SELECT COUNT(*),COALESCE(MAX(id),0),COALESCE(MAX(version),0) FROM cfg_version").Scan(&count, &id, &s.Version)
	if err != nil {
		return s, err
	}
	if count > 0 && (count != 1 || id != 1 || s.Version < 1) {
		return s, mismatch("content_version", "cfg_version", "cfg_version 行数、主键或版本异常")
	}
	list, err := Catalog("config")
	if err != nil {
		return s, err
	}
	for _, name := range slices.Sorted(maps.Keys(list[len(list)-1].Tables)) {
		if name == "cfg_version" {
			continue
		}
		d, err := tableDigest(ctx, q, name)
		if err != nil {
			return s, err
		}
		if d.Rows != 0 {
			s.Tables[name] = d
		}
	}
	if (s.Version == 0) != (len(s.Tables) == 0) {
		return s, mismatch("content_version", "cfg_version", "cfg_version 与内容不一致")
	}
	return s, nil
}

// checkReceipt 只读确认最新导入归属，不能以同版本同内容替代本发布的事务回执。
func checkReceipt(ctx context.Context, c RowReader, r Release, after bool) error {
	p := r.Content
	expected := p.PreviousReleaseID
	want := p.Before
	if after && p.Import {
		expected = r.ID
		want = p.After
	}
	var id, prev, pack, oldHash, newHash string
	var oldV, newV int64
	err := c.QueryRowContext(ctx, `SELECT release_id,previous_release_id,package_sha256,before_version,after_version,
 before_sha256,after_sha256 FROM mmo_config_imports ORDER BY after_version DESC LIMIT 1`).Scan(&id, &prev, &pack, &oldV, &newV, &oldHash, &newHash)
	if err == sql.ErrNoRows {
		if expected == "" {
			return nil
		}
		return mismatch("receipt_missing", "mmo_config_imports", "缺少配置导入回执")
	}
	if err != nil {
		return err
	}
	if id == "" || id != expected || newV != want.Version || newHash != want.Hash() || oldV != newV-1 {
		return mismatch("receipt_mismatch", "mmo_config_imports", "最新配置导入回执与快照不符")
	}
	if after && p.Import && (prev != p.PreviousReleaseID || pack != p.PackageSHA256 || oldV != p.Before.Version || oldHash != p.Before.Hash()) {
		return mismatch("receipt_plan", "mmo_config_imports", "配置导入回执的前态或包摘要不符")
	}
	return nil
}

// verifyData 对配置库使用独占连接只读加载，并验证引用完整性；不经过服务初始化和自动建表。
func verifyData(ctx context.Context, c *sql.Conn, r Release, role string, managed, after bool) error {
	if role == "player" {
		return checkPlayer(ctx, c)
	}
	if err := verifyContent(ctx, c, r, managed, after); err != nil {
		return err
	}
	if (after && r.Content.After.Version == 0) || (!after && r.Content.Before.Version == 0) {
		return nil
	}
	return loadRuntime(ctx, c)
}

// verifyContent 迁移命令和导入事务共用内容、最新回执、引用校验，不修改运行时缓存。
func verifyContent(ctx context.Context, c RowReader, r Release, managed, after bool) error {
	actual, err := ReadSnapshot(ctx, c)
	if err != nil {
		return err
	}
	want := r.Content.Before
	if after {
		want = r.Content.After
	}
	if actual.Version != want.Version {
		return mismatch("content_version", "cfg_version.version", "cfg_version.version 与核准快照不符")
	}
	if !maps.Equal(actual.Tables, want.Tables) {
		all := maps.Clone(actual.Tables)
		maps.Copy(all, want.Tables)
		for _, name := range slices.Sorted(maps.Keys(all)) {
			if actual.Tables[name] != want.Tables[name] {
				return mismatch("content_digest", name, fmt.Sprintf("%s 行数或摘要不符，实际 %d 行，预期 %d 行", name, actual.Tables[name].Rows, want.Tables[name].Rows))
			}
		}
	}
	if managed {
		if err = checkReceipt(ctx, c, r, after); err != nil {
			return err
		}
	} else if r.Content.PreviousReleaseID != "" {
		return mismatch("receipt_missing", "mmo_config_imports", "存量库缺少前次导入证据")
	}
	if actual.Version == 0 {
		return nil
	}
	if err = checkRows(ctx, c, []rowCheck{
		{"cfg_item.bag_type", `SELECT COUNT(*) FROM cfg_item i LEFT JOIN cfg_bag_type b ON b.id=i.bag_type
 WHERE b.id IS NULL OR b.slot_count<=0 OR i.bag_type<=0 OR i.max_stack<=0`},
		{"cfg_equip_attr.stat", `SELECT COUNT(*) FROM cfg_equip_attr a LEFT JOIN cfg_stat s ON BINARY s.name=BINARY a.stat
 LEFT JOIN cfg_item i ON i.id=a.item_id WHERE s.id IS NULL OR i.id IS NULL OR s.settle<>1 OR
 NOT ((BINARY a.mode='flat' AND s.allow_flat=1) OR (BINARY a.mode='percent' AND s.allow_percent=1))`},
	}); err != nil {
		return err
	}
	return nil
}

// loadRuntime 复用配置加载器做最后的读取检查。查询或连接失败不能证明数据错误，
// 必须以执行故障返回，让 status 也保持非零。已确认的行集和引用差异由 verifyData 报告。
func loadRuntime(ctx context.Context, c *sql.Conn) error {
	db, err := gorm.Open(mysql.New(mysql.Config{Conn: c, SkipInitializeWithVersion: true}), &gorm.Config{DisableAutomaticPing: true, Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		return err
	}
	if err = gcruntime.Load(ctx, db); err != nil {
		return refused(5, "config_load", "config", "配表运行时查询失败，请核对连接与访问权限")
	}
	return nil
}
