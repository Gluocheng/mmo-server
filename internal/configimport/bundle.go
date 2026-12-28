// Package configimport 解析配表、生成独立发布证据并执行单库受控导入。
package configimport

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"sync"

	"github.com/example/mmo-server/gameconfig/pkg/importdata"
	"github.com/example/mmo-server/gameconfig/pkg/schema"
	"github.com/example/mmo-server/internal/dbmigrate"
	gschema "gorm.io/gorm/schema"
)

// Bundle 的数据行和摘要均在打开数据库前冻结，调用者只能取到摘要副本。
type Bundle struct {
	digest  string
	tables  []table
	summary map[string]dbmigrate.TableDigest
	rules   map[int32]BagRule
}

type table struct {
	name    string
	columns []string
	rows    [][]any
}

// BagRule 是发布核验所需的目标物品归属和容量。
type BagRule struct{ Bag, Slots, Stack int32 }

// BagRules 以副本提供尚未写库的计划数据。
func (b *Bundle) BagRules() map[int32]BagRule { return maps.Clone(b.rules) }

// PackageSHA256 返回按文件名排序的文件摘要映射的 SHA-256。
func (b *Bundle) PackageSHA256() string { return b.digest }

// Snapshot 返回指定内容版本下的预期行集，供独立发布作业生成 before 或 after。
func (b *Bundle) Snapshot(version int64) dbmigrate.Snapshot {
	return dbmigrate.Snapshot{Version: version, Tables: maps.Clone(b.summary)}
}

// Load 冻结 13 份实际消费的 JSON 原始字节。原有加载器按路径读文件，故从同一份隔离副本
// 解析并计算包摘要，避免摘要完成后源文件被替换，或写库后再取切片充当期望。
func Load(dir string) (*Bundle, error) {
	names := []string{
		importdata.ItemTableFile, importdata.BagTypeTableFile, importdata.SkillTableFile,
		importdata.BuffTableFile, importdata.CombatConstTableFile, importdata.SceneTableFile,
		importdata.MonsterTableFile, importdata.SpawnTableFile, importdata.KillRewardTableFile,
		importdata.StatTableFile, importdata.EquipSlotTableFile, importdata.EquipAttrTableFile, importdata.EnhanceTableFile,
	}
	tmp, err := os.MkdirTemp("", "mmo-import-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmp)
	hashes := map[string]string{}
	for _, name := range names {
		raw, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			return nil, err
		}
		hashes[name] = fmt.Sprintf("%x", sha256.Sum256(raw))
		if err = os.WriteFile(filepath.Join(tmp, name), raw, 0600); err != nil {
			return nil, err
		}
	}
	canonical, err := json.Marshal(hashes)
	if err != nil {
		return nil, err
	}
	b := &Bundle{digest: fmt.Sprintf("%x", sha256.Sum256(canonical)), summary: map[string]dbmigrate.TableDigest{}}
	if err = b.parse(tmp); err != nil {
		return nil, err
	}
	return b, nil
}

// parse 复用导入器原有的类型映射和装备规则，在任何删除发生前完成全部输入验证。
func (b *Bundle) parse(dir string) error {
	file := func(name string) string { return filepath.Join(dir, name) }
	items, raw, err := importdata.LoadItemsFromJSONFile(file(importdata.ItemTableFile))
	if err != nil {
		return err
	}
	itemRows := importdata.ItemsToSchema(items.GetDataList())
	importdata.ApplyItemEquipSlot(itemRows, raw)
	bags, _, err := importdata.LoadBagTypesFromJSONFile(file(importdata.BagTypeTableFile))
	if err != nil {
		return err
	}
	bagRows := importdata.BagTypesToSchema(bags.GetDataList())
	bagIDs := map[int32]int32{}
	b.rules = map[int32]BagRule{}
	for _, v := range bagRows {
		if v.ID <= 0 || v.SlotCount <= 0 {
			return fmt.Errorf("非法背包容量")
		}
		bagIDs[v.ID] = v.SlotCount
	}
	ids := map[int32]bool{}
	for _, v := range itemRows {
		if bagIDs[v.BagType] <= 0 || v.MaxStack < 1 {
			return fmt.Errorf("cfg_item 背包或堆叠规则错误")
		}
		ids[v.ID] = true
		b.rules[v.ID] = BagRule{Bag: v.BagType, Slots: bagIDs[v.BagType], Stack: v.MaxStack}
	}
	skills, err := importdata.LoadSkillsFromJSONFile(file(importdata.SkillTableFile))
	if err != nil {
		return err
	}
	buffs, err := importdata.LoadBuffsFromJSONFile(file(importdata.BuffTableFile))
	if err != nil {
		return err
	}
	constants, err := importdata.LoadCombatConstFromJSONFile(file(importdata.CombatConstTableFile))
	if err != nil {
		return err
	}
	scenes, err := importdata.LoadScenesFromJSONFile(file(importdata.SceneTableFile))
	if err != nil {
		return err
	}
	monsters, err := importdata.LoadMonstersFromJSONFile(file(importdata.MonsterTableFile))
	if err != nil {
		return err
	}
	spawns, err := importdata.LoadSpawnsFromJSONFile(file(importdata.SpawnTableFile))
	if err != nil {
		return err
	}
	rewards, err := importdata.LoadKillRewardsFromJSONFile(file(importdata.KillRewardTableFile))
	if err != nil {
		return err
	}
	stats, err := importdata.LoadStatsFromJSONFile(file(importdata.StatTableFile))
	if err != nil {
		return err
	}
	slots, err := importdata.LoadEquipSlotsFromJSONFile(file(importdata.EquipSlotTableFile))
	if err != nil {
		return err
	}
	rules := map[string]importdata.StatRule{}
	for _, st := range stats {
		rules[st.Name] = importdata.StatRule{AllowFlat: st.AllowFlat, AllowPercent: st.AllowPercent, Settle: st.Settle}
	}
	attrs, err := importdata.LoadEquipAttrsFromJSONFile(file(importdata.EquipAttrTableFile), rules)
	if err != nil {
		return err
	}
	for _, a := range attrs {
		if !ids[a.ItemID] {
			return fmt.Errorf("cfg_equip_attr 引用未知装备")
		}
	}
	enhance, err := importdata.LoadEnhanceFromJSONFile(file(importdata.EnhanceTableFile))
	if err != nil {
		return err
	}
	for _, batch := range []any{itemRows, bagRows, skills, buffs, []schema.CfgCombatConst{constants}, scenes, monsters, spawns, rewards, stats, slots, attrs, enhance} {
		if err = b.freeze(batch); err != nil {
			return err
		}
	}
	return nil
}

// freeze 仅从编译期模型取可信表名及列序，所有 V1 配表均以首列 int32 为主键。
// 显式保存全部字段，包括 bool 的 false，杜绝 GORM 默认值替换。
func (b *Bundle) freeze(batch any) error {
	v := reflect.ValueOf(batch)
	model, err := gschema.Parse(reflect.New(v.Type().Elem()).Interface(), &sync.Map{}, gschema.NamingStrategy{})
	if err != nil {
		return err
	}
	if len(model.PrimaryFields) != 1 || model.PrimaryFields[0].DBName != model.DBNames[0] || model.PrimaryFields[0].FieldType.Kind() != reflect.Int32 {
		return fmt.Errorf("配表主键与快照协议不匹配")
	}
	t := table{name: model.Table, columns: model.DBNames}
	seen := map[int32]bool{}
	for i := 0; i < v.Len(); i++ {
		row := make([]any, len(model.DBNames))
		for j, col := range model.DBNames {
			row[j], _ = model.FieldsByDBName[col].ValueOf(context.Background(), v.Index(i))
		}
		id := row[0].(int32)
		if id <= 0 || seen[id] {
			return fmt.Errorf("%s 主键必须为正且唯一", t.name)
		}
		seen[id] = true
		t.rows = append(t.rows, row)
	}
	sort.Slice(t.rows, func(i, j int) bool { return t.rows[i][0].(int32) < t.rows[j][0].(int32) })
	h := sha256.New()
	enc := json.NewEncoder(h)
	for _, row := range t.rows {
		if err = enc.Encode(row); err != nil {
			return err
		}
	}
	if len(t.rows) > 0 {
		b.summary[t.name] = dbmigrate.TableDigest{Rows: int64(len(t.rows)), SHA256: fmt.Sprintf("%x", h.Sum(nil))}
	}
	b.tables = append(b.tables, t)
	return nil
}
