package gmapp

import (
	"net"
	"net/http"
	"sort"
	"strconv"
	"strings"

	"github.com/example/mmo-server/internal/code"
	"github.com/example/mmo-server/internal/gtime"
	"github.com/example/mmo-server/internal/persistence"
)

type accountDevicesReq struct {
	UID      int64
	Page     int
	PageSize int
}

type accountDeviceItem struct {
	DeviceID   string `json:"deviceId"`
	LoginAt    int64  `json:"loginAt"`
	LastSeenAt int64  `json:"lastSeenAt"`
	ExpireAt   int64  `json:"expireAt"`
	IPMasked   string `json:"ipMasked"`
	ClientIP   string `json:"clientIp,omitempty"`
	GateNodeID string `json:"gateNodeId"`
	Active     bool   `json:"active"`
}

type accountDevicesRsp struct {
	Code     int32               `json:"code"`
	Message  string              `json:"message"`
	Uid      string              `json:"uid"`
	List     []accountDeviceItem `json:"list"`
	Total    int64               `json:"total"`
	Page     int                 `json:"page"`
	PageSize int                 `json:"pageSize"`
}

// parseAccountDevicesQuery 解析并校验查询参数：uid 必填正数，page 默认 1，pageSize 默认 20、上限 100。
// 非法数字、重复参数或越界均返回 false（由调用方映射 40030）。
func parseAccountDevicesQuery(r *http.Request) (accountDevicesReq, bool) {
	q := r.URL.Query()
	single := func(key string) (string, bool) {
		values := q[key]
		if len(values) != 1 {
			return "", false
		}
		return strings.TrimSpace(values[0]), true
	}
	uidRaw, ok := single("uid")
	if !ok || uidRaw == "" {
		return accountDevicesReq{}, false
	}
	uid, err := strconv.ParseInt(uidRaw, 10, 64)
	if err != nil || uid < 1 {
		return accountDevicesReq{}, false
	}
	req := accountDevicesReq{UID: uid, Page: 1, PageSize: 20}
	if _, present := q["page"]; present {
		raw, ok := single("page")
		if !ok {
			return accountDevicesReq{}, false
		}
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 {
			return accountDevicesReq{}, false
		}
		req.Page = n
	}
	if _, present := q["pageSize"]; present {
		raw, ok := single("pageSize")
		if !ok {
			return accountDevicesReq{}, false
		}
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > 100 {
			return accountDevicesReq{}, false
		}
		req.PageSize = n
	}
	return req, true
}

// MaskClientIP 按固定规则掩码客户端 IP：IPv4 保留前两段 a.b.*.*；IPv6 保留前两组 xxxx:xxxx:*。
// 非法或空 IP 返回空串，不泄露原值。
func MaskClientIP(rawIP string) string {
	ip := strings.TrimSpace(rawIP)
	if ip == "" {
		return ""
	}
	// 兼容 host:port 或 [IPv6]:port 形式，无法解析时按纯 IP 处理。
	if host, _, err := net.SplitHostPort(ip); err == nil {
		ip = host
	}
	parsed := net.ParseIP(ip)
	if parsed == nil {
		return ""
	}
	if v4 := parsed.To4(); v4 != nil {
		return strconv.Itoa(int(v4[0])) + "." + strconv.Itoa(int(v4[1])) + ".*.*"
	}
	v6 := parsed.To16()
	groups := make([]string, 0, 8)
	for i := 0; i < 16; i += 2 {
		groups = append(groups, strconv.FormatUint(uint64(v6[i])<<8|uint64(v6[i+1]), 16))
	}
	return groups[0] + ":" + groups[1] + ":*"
}

// handleAccountDevices 查询账号的设备会话记录（唯一数据源为 Redis 设备记录，不返回 token）。
func (a *App) handleAccountDevices(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, errorRsp{Code: code.GmBadRequest, Message: "method not allowed, use GET"})
		return
	}
	req, ok := parseAccountDevicesQuery(r)
	if !ok {
		writeJSON(w, http.StatusBadRequest, errorRsp{Code: code.GmBadRequest, Message: "invalid uid/page/pageSize"})
		return
	}
	records, err := persistence.ListDeviceRecordsContext(r.Context(), req.UID)
	if err != nil {
		// Redis 读取失败按基础设施故障脱敏返回 503，禁止伪装成空列表。
		writeJSON(w, http.StatusServiceUnavailable, errorRsp{Code: code.GmSessionUnavailable, Message: "device records unavailable"})
		return
	}
	id, _ := identityFrom(r)
	canSeeIP := id.has(PermAccountDevicesIP)
	nowUnix := gtime.UnixNow()

	sort.SliceStable(records, func(i, j int) bool {
		if records[i].LastSeenAt != records[j].LastSeenAt {
			return records[i].LastSeenAt > records[j].LastSeenAt
		}
		return records[i].DeviceID < records[j].DeviceID
	})
	total := int64(len(records))
	// 先用除法判断起点上界，再计算偏移量，避免极大页码乘法溢出后回到首页。
	start := len(records)
	if req.Page-1 <= len(records)/req.PageSize {
		start = (req.Page - 1) * req.PageSize
	}
	end := start + min(req.PageSize, len(records)-start)
	list := make([]accountDeviceItem, 0, end-start)
	for _, rec := range records[start:end] {
		item := accountDeviceItem{
			DeviceID:   rec.DeviceID,
			LoginAt:    rec.LoginAt,
			LastSeenAt: rec.LastSeenAt,
			ExpireAt:   rec.ExpireAt,
			IPMasked:   MaskClientIP(rec.ClientIP),
			GateNodeID: rec.GateNodeID,
			// 缺失、解析失败或未来的登录时间均不能证明当前会话活跃。
			Active: rec.LoginAt > 0 && rec.LoginAt <= nowUnix && rec.ExpireAt > nowUnix,
		}
		if canSeeIP {
			item.ClientIP = rec.ClientIP
		}
		list = append(list, item)
	}
	writeJSON(w, http.StatusOK, accountDevicesRsp{
		Code:     0,
		Message:  "ok",
		Uid:      strconv.FormatInt(req.UID, 10),
		List:     list,
		Total:    total,
		Page:     req.Page,
		PageSize: req.PageSize,
	})
}

// registerAccountDevicesRoutes 注册设备会话查询路由：权限点 account.devices.read，
// 完整 IP 额外校验 account.devices.ip；共享令牌权限集不含该权限点，天然拒绝。
func (a *App) registerAccountDevicesRoutes(mux *http.ServeMux) {
	mux.HandleFunc("/gm/account/devices", a.requirePermission(PermAccountDevices, a.handleAccountDevices))
}
