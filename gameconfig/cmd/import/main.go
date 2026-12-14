package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"time"

	cprofile "github.com/cherry-game/cherry/profile"
	"github.com/example/mmo-server/gameconfig/pkg/importdata"
	"github.com/example/mmo-server/gameconfig/pkg/schema"
	"github.com/example/mmo-server/internal/dbschema"
	"gorm.io/driver/mysql"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func main() {
	profilePath := flag.String("profile", "configs/mmo-cluster.json", "cluster profile path")
	dataDir := flag.String("data-dir", "gameconfig/gen/data", "Luban JSON output directory")
	flag.Parse()

	cprofile.Init(*profilePath, "10001")
	dsn := cprofile.GetConfig("mysql").GetString("config_dsn", "")
	if dsn == "" {
		fmt.Fprintln(os.Stderr, "mysql.config_dsn is empty in profile")
		os.Exit(1)
	}

	itemPath := filepath.Join(*dataDir, importdata.ItemTableFile)
	itemTable, rawItems, err := importdata.LoadItemsFromJSONFile(itemPath)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	schemaRows := importdata.ItemsToSchema(itemTable.GetDataList())
	importdata.ApplyItemEquipSlot(schemaRows, rawItems)

	bagTypePath := filepath.Join(*dataDir, importdata.BagTypeTableFile)
	bagTypeTable, _, err := importdata.LoadBagTypesFromJSONFile(bagTypePath)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	bagTypeRows := importdata.BagTypesToSchema(bagTypeTable.GetDataList())

	skillRows, err := importdata.LoadSkillsFromJSONFile(filepath.Join(*dataDir, importdata.SkillTableFile))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	buffRows, err := importdata.LoadBuffsFromJSONFile(filepath.Join(*dataDir, importdata.BuffTableFile))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	constRow, err := importdata.LoadCombatConstFromJSONFile(filepath.Join(*dataDir, importdata.CombatConstTableFile))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	sceneRows, err := importdata.LoadScenesFromJSONFile(filepath.Join(*dataDir, importdata.SceneTableFile))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	monsterRows, err := importdata.LoadMonstersFromJSONFile(filepath.Join(*dataDir, importdata.MonsterTableFile))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	spawnRows, err := importdata.LoadSpawnsFromJSONFile(filepath.Join(*dataDir, importdata.SpawnTableFile))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	gdb, err := gorm.Open(mysql.Open(dsn), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		fmt.Fprintln(os.Stderr, "open mysql:", err)
		os.Exit(1)
	}
	if err := dbschema.AutoMigrate(gdb.WithContext(ctx), schema.Models()...); err != nil {
		fmt.Fprintln(os.Stderr, "migrate:", err)
		os.Exit(1)
	}

	var newVersion int64
	err = gdb.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("1 = 1").Delete(&schema.CfgItem{}).Error; err != nil {
			return err
		}
		if err := tx.Create(&schemaRows).Error; err != nil {
			return err
		}
		if err := tx.Where("1 = 1").Delete(&schema.CfgBagType{}).Error; err != nil {
			return err
		}
		if err := tx.Create(&bagTypeRows).Error; err != nil {
			return err
		}
		if err := tx.Where("1 = 1").Delete(&schema.CfgSkill{}).Error; err != nil {
			return err
		}
		if len(skillRows) > 0 {
			if err := tx.Create(&skillRows).Error; err != nil {
				return err
			}
		}
		if err := tx.Where("1 = 1").Delete(&schema.CfgBuff{}).Error; err != nil {
			return err
		}
		if len(buffRows) > 0 {
			if err := tx.Create(&buffRows).Error; err != nil {
				return err
			}
		}
		if err := tx.Where("1 = 1").Delete(&schema.CfgCombatConst{}).Error; err != nil {
			return err
		}
		if err := tx.Create(&constRow).Error; err != nil {
			return err
		}
		if err := tx.Where("1 = 1").Delete(&schema.CfgScene{}).Error; err != nil {
			return err
		}
		if len(sceneRows) > 0 {
			if err := tx.Create(&sceneRows).Error; err != nil {
				return err
			}
		}
		if err := tx.Where("1 = 1").Delete(&schema.CfgMonster{}).Error; err != nil {
			return err
		}
		if len(monsterRows) > 0 {
			if err := tx.Create(&monsterRows).Error; err != nil {
				return err
			}
		}
		if err := tx.Where("1 = 1").Delete(&schema.CfgSpawn{}).Error; err != nil {
			return err
		}
		if len(spawnRows) > 0 {
			if err := tx.Create(&spawnRows).Error; err != nil {
				return err
			}
		}
		rewardRows, err := importdata.LoadKillRewardsFromJSONFile(filepath.Join(*dataDir, importdata.KillRewardTableFile))
		if err != nil {
			return err
		}
		if err := tx.Where("1 = 1").Delete(&schema.CfgKillReward{}).Error; err != nil {
			return err
		}
		if len(rewardRows) > 0 {
			if err := tx.Create(&rewardRows).Error; err != nil {
				return err
			}
		}
		statRows, err := importdata.LoadStatsFromJSONFile(filepath.Join(*dataDir, importdata.StatTableFile))
		if err != nil {
			return err
		}
		if err := tx.Where("1 = 1").Delete(&schema.CfgStat{}).Error; err != nil {
			return err
		}
		if len(statRows) > 0 {
			if err := tx.Create(&statRows).Error; err != nil {
				return err
			}
		}
		equipSlots, err := importdata.LoadEquipSlotsFromJSONFile(filepath.Join(*dataDir, importdata.EquipSlotTableFile))
		if err != nil {
			return err
		}
		rules := map[string]importdata.StatRule{}
		for _, st := range statRows {
			rules[st.Name] = importdata.StatRule{AllowFlat: st.AllowFlat, AllowPercent: st.AllowPercent, Settle: st.Settle}
		}
		equipAttrs, err := importdata.LoadEquipAttrsFromJSONFile(filepath.Join(*dataDir, importdata.EquipAttrTableFile), rules)
		if err != nil {
			return err
		}
		if err := tx.Where("1 = 1").Delete(&schema.CfgEquipSlot{}).Error; err != nil {
			return err
		}
		if len(equipSlots) > 0 {
			if err := tx.Create(&equipSlots).Error; err != nil {
				return err
			}
		}
		if err := tx.Where("1 = 1").Delete(&schema.CfgEquipAttr{}).Error; err != nil {
			return err
		}
		if len(equipAttrs) > 0 {
			if err := tx.Create(&equipAttrs).Error; err != nil {
				return err
			}
		}
		enhanceRows, err := importdata.LoadEnhanceFromJSONFile(filepath.Join(*dataDir, importdata.EnhanceTableFile))
		if err != nil {
			return err
		}
		if err := tx.Where("1 = 1").Delete(&schema.CfgEnhance{}).Error; err != nil {
			return err
		}
		if len(enhanceRows) > 0 {
			if err := tx.Create(&enhanceRows).Error; err != nil {
				return err
			}
		}
		var ver schema.CfgVersion
		if err := tx.First(&ver, 1).Error; err != nil {
			if err == gorm.ErrRecordNotFound {
				ver = schema.CfgVersion{ID: 1, Version: 1}
				newVersion = ver.Version
				return tx.Create(&ver).Error
			}
			return err
		}
		newVersion = ver.Version + 1
		return tx.Model(&ver).Updates(map[string]interface{}{
			"version": newVersion,
		}).Error
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, "import:", err)
		os.Exit(1)
	}

	fmt.Printf("imported %d items, %d bag_types, %d skills, %d buffs, %d scenes, %d monsters, %d spawns, cfg_version=%d\n", len(schemaRows), len(bagTypeRows), len(skillRows), len(buffRows), len(sceneRows), len(monsterRows), len(spawnRows), newVersion)
}
