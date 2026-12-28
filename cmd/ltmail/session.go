package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// gmTarget 由压测环境创建者独立提供，不能用当前服务的响应自动填充预期值。
type gmTarget struct {
	GM, Gateway, Username, UserID, Environment, RemoteSubject, TargetID string
}

type gmSession struct {
	gmTarget
	client *http.Client
	cookie *http.Cookie
}

// response 仅解码核验所需字段。所有 int64 使用 ProtoJSON 十进制字符串。
type response struct {
	Code                                                         *int32
	NATSConnected                                                bool
	UserID, Username, Role, Environment, RemoteSubject, TargetID string
	MaxItems                                                     int
	Status, MailID, JobID, PlayerMailID, Total, Success, Failed  string
	List                                                         []struct {
		PlayerID, Name string
		Deleted        *bool
	}
}

// positiveID 拒绝超出有符号 64 位、零、带符号或非标准十进制的编号。
func positiveID(s string) (int64, bool) {
	n, err := strconv.ParseInt(s, 10, 64)
	return n, err == nil && n > 0 && strconv.FormatInt(n, 10) == s
}

// openGM 从显式指定的私有文件读取本轮测试身份。没有默认凭证、地址或令牌降级。
func openGM(path, gmURL, gateway string) (*gmSession, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, errors.New("请用 -gm-admin-file 指定独立压测管理员和预设目标")
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > 16384 {
		return nil, errors.New("压测身份文件异常")
	}
	var cfg struct {
		gmTarget
		Password string
	}
	dec := json.NewDecoder(io.LimitReader(f, 16385))
	dec.DisallowUnknownFields()
	if dec.Decode(&cfg) != nil || dec.Decode(new(any)) != io.EOF {
		return nil, errors.New("压测身份文件字段或格式有误")
	}
	u, e := url.Parse(cfg.GM)
	host, port, pe := net.SplitHostPort(cfg.Gateway)
	n, ne := strconv.ParseUint(port, 10, 16)
	_, valid := positiveID(cfg.UserID)
	if e != nil || u.Scheme != "http" && u.Scheme != "https" || u.Hostname() == "" || u.User != nil || cfg.GM != u.Scheme+"://"+u.Host ||
		pe != nil || host == "" || ne != nil || n == 0 || strings.ContainsAny(host, "/@?#\\") ||
		gmURL != "" && gmURL != cfg.GM || gateway != "" && gateway != cfg.Gateway ||
		strings.TrimSpace(cfg.Username) == "" || cfg.Password == "" || !valid || strings.TrimSpace(cfg.Environment) == "" ||
		!regexp.MustCompile(`^cherry-[^\s]+\.remote\.game\.[^\s]+$`).MatchString(cfg.RemoteSubject) ||
		!regexp.MustCompile(`^[0-9a-f]{64}$`).MatchString(cfg.TargetID) {
		return nil, errors.New("压测地址、具名账号或预设目标无效")
	}
	// 不继承代理，不跟随跳转，避免跨站转交密码或会话。
	s := &gmSession{gmTarget: cfg.gmTarget, client: &http.Client{
		Timeout: 30 * time.Second, Transport: &http.Transport{MaxIdleConnsPerHost: 32},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
	ok := false
	defer func() {
		if !ok {
			_ = s.logout()
		}
	}()
	health, err := s.request("/gm/health", nil)
	if err != nil || !health.NATSConnected || health.RemoteSubject != cfg.RemoteSubject {
		return nil, errors.New("GM 路由或集群连接核对失败")
	}
	login, err := s.request("/gm/auth/login", map[string]string{"username": cfg.Username, "password": cfg.Password})
	if err != nil || s.cookie == nil || login.Username != cfg.Username || login.Role != "admin" {
		return nil, errors.New("专用 GM 管理员登录失败")
	}
	if err = s.verify(); err != nil {
		return nil, err
	}
	ok = true
	return s, nil
}

// logout 只销毁本轮登录产生的 Cookie，回收压测连接。
func (s *gmSession) logout() error {
	defer s.client.CloseIdleConnections()
	if s.cookie == nil {
		return nil
	}
	_, err := s.request("/gm/auth/logout", struct{}{})
	s.cookie = nil
	return err
}

// verify 要求游戏服与 GM 对目标的核验结果和预先给定的值一致。
func (s *gmSession) verify() error {
	got, e := s.request("/gm/mail/context", nil)
	if e != nil {
		return e
	}
	if got.Username != s.Username || got.UserID != s.UserID || got.Role != "admin" || got.Environment != s.Environment ||
		got.RemoteSubject != s.RemoteSubject || got.TargetID != s.TargetID || got.MaxItems < 1 || got.MaxItems > 10 {
		return errors.New("GM 邮件账号或目标已变更，停止压测")
	}
	return nil
}

// request 仅向预设站点发送请求。错误不拼入响应体、连接错误原文或任何凭证。
func (s *gmSession) request(path string, body any) (response, error) {
	var out response
	method := http.MethodGet
	var buf bytes.Buffer
	if body != nil {
		method = http.MethodPost
		if json.NewEncoder(&buf).Encode(body) != nil {
			return out, errors.New("GM 请求编码失败")
		}
	}
	req, err := http.NewRequest(method, s.GM+path, &buf)
	if err != nil {
		return out, errors.New("GM 请求地址无效")
	}
	if s.cookie != nil {
		req.AddCookie(s.cookie)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if strings.HasPrefix(path, "/gm/mail/") && body != nil {
		req.Header.Set("X-GM-Mail-User-Id", s.UserID)
		req.Header.Set("X-GM-Mail-Route", s.RemoteSubject)
		req.Header.Set("X-GM-Mail-Target", s.TargetID)
	}
	r, err := s.client.Do(req)
	if err != nil {
		return out, fmt.Errorf("%s 请求未确认", path)
	}
	defer r.Body.Close()
	if r.StatusCode != http.StatusOK {
		return out, fmt.Errorf("%s HTTP %d", path, r.StatusCode)
	}
	if path == "/gm/auth/login" {
		for _, c := range r.Cookies() {
			if c.Name == "gm_session" && c.Value != "" && c.HttpOnly && c.MaxAge >= 0 {
				if s.cookie != nil {
					return out, errors.New("重复的 GM 会话")
				}
				s.cookie = c
			}
		}
	}
	raw, e := io.ReadAll(io.LimitReader(r.Body, 1<<20+1))
	if e != nil || len(raw) > 1<<20 || json.Unmarshal(raw, &out) != nil || out.Code == nil {
		return response{}, fmt.Errorf("%s 无效回执", path)
	}
	if *out.Code != 0 {
		return out, fmt.Errorf("%s statusCode = %d", path, *out.Code)
	}
	return out, nil
}
