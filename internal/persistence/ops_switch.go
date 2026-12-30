package persistence

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"
	"unicode"

	cfacade "github.com/cherry-game/cherry/facade"
	cprofile "github.com/cherry-game/cherry/profile"
	"github.com/example/mmo-server/internal/code"
	"github.com/example/mmo-server/internal/gmauth"
	"github.com/example/mmo-server/internal/gtime"
	"github.com/example/mmo-server/internal/persistence/model"
	pb "github.com/example/mmo-server/internal/protocolpb/gen"
	"gorm.io/gorm"
)

// OpsSwitch 是活动开关的一次权威读取结果。时间为 Unix 秒，0 表示不限制该侧边界。
type OpsSwitch struct {
	Key                       string
	Enabled, Effective        bool
	Version, StartsAt, EndsAt int64
	Reason, UpdatedBy         string
	UpdatedAt                 int64
}

// ErrOpsSwitchUnknown 表示开关键未登记。已登记但未创建的记录返回 gorm.ErrRecordNotFound。
var ErrOpsSwitchUnknown = errors.New("unknown ops switch")

// switchKeys 仅识别 profile 中的字符串数组。缺失或配置格式错误时不开放任何键。
func switchKeys() []string {
	var gm cfacade.ProfileJSON
	if memoryTest && switchTestProfile != nil {
		gm = switchTestProfile
	} else if cprofile.Name() != "" {
		gm = cprofile.GetConfig("gm")
	}
	var section struct {
		Keys []string `json:"switch_keys"`
	}
	// Cherry 包装 map 后多段 GetConfig 只命中首层，必须逐层取 gm.ops。
	if gm == nil || gm.GetConfig("ops").Unmarshal(&section) != nil {
		return nil
	}
	return slices.DeleteFunc(section.Keys, func(key string) bool {
		return !validGMText(key, 64) || key == "." || key == ".." || strings.ContainsAny(key, "/\\?#%") ||
			strings.IndexFunc(key, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) >= 0
	})
}

// IsOpsSwitchKey 按原始大小写校验登记键，拒绝路径别名和未登记的值。
func IsOpsSwitchKey(key string) bool {
	return slices.Contains(switchKeys(), key)
}

// switchTime 将零值映射为 SQL NULL，清除时间限制时不能继续沿用旧值。
func switchTime(sec int64) *time.Time {
	if sec == 0 {
		return nil
	}
	t := time.Unix(sec, 0)
	return &t
}

// switchView 在一次读取内使用同一游戏时刻，生效范围为左闭右开。
func switchView(row model.OpsSwitch, now time.Time) OpsSwitch {
	view := OpsSwitch{Key: row.SwitchKey, Enabled: row.Enabled, Version: row.Version, Reason: row.Reason,
		UpdatedBy: row.UpdatedBy, UpdatedAt: row.UpdatedAt.Unix()}
	if row.StartsAt != nil {
		view.StartsAt = row.StartsAt.Unix()
	}
	if row.EndsAt != nil {
		view.EndsAt = row.EndsAt.Unix()
	}
	view.Effective = row.Enabled && (view.StartsAt == 0 || now.Unix() >= view.StartsAt) &&
		(view.EndsAt == 0 || now.Unix() < view.EndsAt)
	return view
}

// GetOpsSwitch 每次从当前玩家库或调用者事务读取指定开关，不缓存配置或推送到游戏节点。
func GetOpsSwitch(ctx context.Context, key string) (OpsSwitch, error) {
	if !IsOpsSwitchKey(key) {
		return OpsSwitch{}, ErrOpsSwitchUnknown
	}
	if err := ensureDB(); err != nil {
		return OpsSwitch{}, err
	}
	var row model.OpsSwitch
	err := DBFromContext(ctx).WithContext(ctx).Where("switch_key = ?", key).Take(&row).Error
	if err != nil {
		return OpsSwitch{}, err
	}
	// MySQL 的大小写不敏感排序规则不能让两个不同的登记键互相命中。
	if row.SwitchKey != key {
		return OpsSwitch{}, gorm.ErrRecordNotFound
	}
	return switchView(row, gtime.Now()), nil
}

// ListOpsSwitches 按键返回当前库中已创建且仍登记的开关。空清单不会转换为无条件查询。
func ListOpsSwitches(ctx context.Context) ([]OpsSwitch, error) {
	keys := switchKeys()
	if len(keys) == 0 {
		return []OpsSwitch{}, nil
	}
	if err := ensureDB(); err != nil {
		return nil, err
	}
	var rows []model.OpsSwitch
	if err := DBFromContext(ctx).WithContext(ctx).Where("switch_key IN ?", keys).Order("switch_key ASC").Find(&rows).Error; err != nil {
		return nil, err
	}
	now := gtime.Now()
	slices.Sort(keys)
	out := make([]OpsSwitch, 0, len(rows))
	for _, row := range rows {
		if _, ok := slices.BinarySearch(keys, row.SwitchKey); ok {
			out = append(out, switchView(row, now))
		}
	}
	return out, nil
}

// protoView 只输出开关管理字段，绝不携带内部调用身份。
func (s OpsSwitch) protoView() *pb.GmOpsSwitchView {
	return &pb.GmOpsSwitchView{Key: s.Key, Enabled: s.Enabled, Effective: s.Effective, Version: s.Version,
		StartsAt: s.StartsAt, EndsAt: s.EndsAt, Reason: s.Reason, UpdatedBy: s.UpdatedBy, UpdatedAt: s.UpdatedAt}
}

// readGMSwitches 在读事务中比对 GM 实测的目标与 game 当前连接，复核签发版本和读权限后才可查数据。
func readGMSwitches(ctx context.Context, route string, access *pb.GmOpsAccess, key string) ([]OpsSwitch, int32) {
	if access.GetUserId() <= 0 {
		return nil, code.GmForbidden
	}
	if db == nil {
		return nil, code.GmSessionUnavailable
	}
	var list []OpsSwitch
	err := WithinTx(ctx, func(tc context.Context) error {
		target, err := transactionTarget(tc)
		if err != nil {
			return errGMOpsUnverified
		}
		if err := VerifyGMOpsAccess(tc, opsAccessFromProto(access), gmauth.PermSwitchRead, route, target.ID); err != nil {
			return err
		}
		if key == "" {
			list, err = ListOpsSwitches(tc)
			return err
		}
		row, err := GetOpsSwitch(tc, key)
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		list = []OpsSwitch{row}
		return nil
	})
	if errors.Is(err, ErrOpsSwitchUnknown) {
		return nil, code.GmBadRequest
	}
	return list, GMOpsAccessCode(err)
}

// GMListOpsSwitches 按可选键筛选，已登记但尚未创建的键返回空列表。
func GMListOpsSwitches(ctx context.Context, route string, req *pb.GmOpsSwitchListRequest) (*pb.GmOpsSwitchListResponse, int32) {
	rows, c := readGMSwitches(ctx, route, req.GetAccess(), req.GetKey())
	if c != code.OK {
		return nil, c
	}
	out := new(pb.GmOpsSwitchListResponse)
	for _, row := range rows {
		out.List = append(out.List, row.protoView())
	}
	return out, code.OK
}

// GMGetOpsSwitch 是具名 GM 单项读取。尚未创建返回 404，不能伪造版本 0 的配置。
func GMGetOpsSwitch(ctx context.Context, route string, req *pb.GmOpsSwitchGetRequest) (*pb.GmOpsSwitchView, int32) {
	if req.GetKey() == "" {
		return nil, code.GmBadRequest
	}
	rows, c := readGMSwitches(ctx, route, req.GetAccess(), req.Key)
	if c != code.OK {
		return nil, c
	}
	if len(rows) == 0 {
		return nil, code.GmTargetNotFound
	}
	return rows[0].protoView(), code.OK
}
