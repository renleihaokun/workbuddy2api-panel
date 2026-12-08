// Package loginsite 官方登录站点表与设备授权协议常量（登录与运行时的单一事实来源）。
//
// 为什么单独抽包：设备授权链路有两个调用方——面板内嵌流程（internal/panel/login.go）
// 与命令行工具（cmd/login），同时默认客户端/CLI 版本与出站身份（internal/upstream）同源。
// 把版本默认值、站点域表、端点头族和业务状态码集中在这里，避免两处各写一份产生分叉。
package loginsite

import (
	cryptorand "crypto/rand"
	"encoding/hex"
	"fmt"
	"net/url"
	"strings"
	"time"
)

// 官方客户端与内置 CLI 默认版本（对齐安装清单 install-manifest.json 与 cli/product.json）。
// CN 与国际版分属两个发行档，按 realm 各取各的。
const (
	DefaultClientVersionCN     = "5.11.3"
	DefaultClientVersionGlobal = "5.11.7"
	DefaultCliVersionCN        = "2.176.0"
	DefaultCliVersionGlobal    = "2.176.0"

	DefaultPlatformCN     = "workbuddy"
	DefaultPlatformGlobal = "workbuddy-ai"

	DefaultProductCN     = "WorkBuddy"
	DefaultProductGlobal = "workbuddy-ai"

	// ClientVersion / ClientUA 为未复核站点的 CodeBuddy CLI 兜底口径，CN/GL 桌面端站点不使用。
	ClientVersion = DefaultCliVersionCN
	ClientUA      = "CLI/" + ClientVersion + " CodeBuddy/" + ClientVersion
)

// 站点标识（对外 API / CLI `--site` 取值）。
const (
	SiteCN        = "cn"        // 国内站：登录 API 与官网/X-Domain 均为 www.workbuddy.cn
	SiteIntl      = "intl"      // 官方国际站：www.codebuddy.ai
	SiteWorkBuddy = "workbuddy" // 桌面端国际站：www.workbuddy.ai
)

// Realm 取值（与 internal/auth.Auth.Realm() 输出一致）。
const (
	RealmCN     = "cn"
	RealmGlobal = "global"
)

// 官方 global 域主机名（按账号 domain 路由，不按 realm 盲猜）。
const (
	BaseOfficial  = "https://www.codebuddy.ai"
	BaseWorkBuddy = "https://www.workbuddy.ai"
)

// 官方设备授权轮询业务码（CLI/桌面端 auth 模块枚举）。
const (
	CodeRetryFetchToken   = 11217 // 登录进行中，继续轮询 auth/token
	CodeRetryFetchAccount = 12151 // token 已签发但账号信息未落库，继续轮询
	CodeLicenseSeatLimit  = 12005 // 席位已满（终态）
	CodeLicenseExpired    = 11212 // 许可证过期（终态）
	CodeTrialExpired      = 11216 // 试用到期（终态）
)

// Site 描述一个官方登录站点的端点、身份与请求头参数。
type Site struct {
	ID         string
	Realm      string // "cn" / "global"
	API        string // 设备授权三端点 API 基址
	Origin     string // 对应 web 官网基础域（不随设备码 JSON 请求发送）
	Platform   string // ?platform= 参数（workbuddy / workbuddy-ai）
	Brand      string // UA 品牌段（WorkBuddy / workbuddy-ai）
	Version    string // 客户端版本号（同时用于 UA 与 authUrl ?version=）
	CLIVersion string // 内置 CLI 版本号（UA 的 CLI/<ver> 段）
	UserAgent  string // 设备码端点使用的 RPC 族 UA
	Domain     string // 设备码端点的 X-Domain 前端主机名
}

// BuildRPCUserAgent 按品牌、客户端版本与内置 CLI 版本构造桌面端 RPC 族 UA：
// `<brand>/<clientVer> <brand>/<clientVer> CLI/<cliVer>`。
func BuildRPCUserAgent(brand, clientVer, cliVer string) string {
	return brand + "/" + clientVer + " " + brand + "/" + clientVer + " CLI/" + cliVer
}

var (
	siteCN = Site{
		ID:    SiteCN,
		Realm: RealmCN,
		// copilot.tencent.com/login 会 302 重定向到 www.codebuddy.cn，改走 www.workbuddy.cn 原生 OAuth 端点
		API:        "https://www.workbuddy.cn",
		Origin:     "https://www.workbuddy.cn",
		Platform:   DefaultPlatformCN,
		Brand:      DefaultProductCN,
		Version:    DefaultClientVersionCN,
		CLIVersion: DefaultCliVersionCN,
		UserAgent:  BuildRPCUserAgent(DefaultProductCN, DefaultClientVersionCN, DefaultCliVersionCN),
		Domain:     "www.workbuddy.cn",
	}
	siteIntl = Site{
		ID:         SiteIntl,
		Realm:      RealmGlobal,
		API:        BaseOfficial,
		Origin:     BaseOfficial,
		Platform:   DefaultPlatformGlobal,
		Brand:      DefaultProductGlobal,
		Version:    DefaultClientVersionGlobal,
		CLIVersion: DefaultCliVersionGlobal,
		UserAgent:  BuildRPCUserAgent(DefaultProductGlobal, DefaultClientVersionGlobal, DefaultCliVersionGlobal),
		Domain:     "www.codebuddy.ai",
	}
	siteWorkBuddy = Site{
		ID:         SiteWorkBuddy,
		Realm:      RealmGlobal,
		API:        BaseWorkBuddy,
		Origin:     BaseWorkBuddy,
		Platform:   DefaultPlatformGlobal,
		Brand:      DefaultProductGlobal,
		Version:    DefaultClientVersionGlobal,
		CLIVersion: DefaultCliVersionGlobal,
		UserAgent:  BuildRPCUserAgent(DefaultProductGlobal, DefaultClientVersionGlobal, DefaultCliVersionGlobal),
		Domain:     "www.workbuddy.ai",
	}
)

// For 按站点标识返回站点定义；空或未知值回落国内站（零回归）。
func For(id string) Site {
	switch strings.ToLower(strings.TrimSpace(id)) {
	case SiteIntl:
		return siteIntl
	case SiteWorkBuddy:
		return siteWorkBuddy
	}
	return siteCN
}

// Default 返回缺省国内站点。
func Default() Site { return siteCN }

// ForRealm 按 realm 映射站点：global → www.workbuddy.ai，其余 → 国内站。
func ForRealm(realm string) Site {
	if strings.TrimSpace(realm) == RealmGlobal {
		return siteWorkBuddy
	}
	return siteCN
}

// ForDomain 按既有账号的 domain 与 realm 推导站点（供单号重登按账号原站发起）。
func ForDomain(domain, realm string) Site {
	switch BaseForDomain(domain) {
	case BaseOfficial:
		return siteIntl
	case BaseWorkBuddy:
		return siteWorkBuddy
	}
	return ForRealm(realm)
}

// ValidID 报告 id 是否为已知站点标识。
func ValidID(id string) bool {
	switch strings.ToLower(strings.TrimSpace(id)) {
	case SiteCN, SiteIntl, SiteWorkBuddy:
		return true
	}
	return false
}

// WithVersions 返回应用了运行时 client_version / cli_version 覆盖的站点副本，
// 保持登录请求 UA 与 authUrl version 参数与运行时出站配置同源。
func (s Site) WithVersions(clientVer, cliVer string) Site {
	clientVer = strings.TrimSpace(clientVer)
	cliVer = strings.TrimSpace(cliVer)
	if clientVer == "" && cliVer == "" {
		return s
	}
	if clientVer != "" {
		s.Version = clientVer
	}
	if cliVer != "" {
		s.CLIVersion = cliVer
	}
	if s.Brand != "" && s.Version != "" && s.CLIVersion != "" {
		s.UserAgent = BuildRPCUserAgent(s.Brand, s.Version, s.CLIVersion)
	}
	return s
}

// Endpoints 返回设备授权三端点（auth/state、auth/token、login/account）与 Origin。
func (s Site) Endpoints() (state, token, account, origin string) {
	platform := s.Platform
	if platform == "" {
		platform = DefaultPlatformCN
	}
	return s.API + "/v2/plugin/auth/state?platform=" + platform,
		s.API + "/v2/plugin/auth/token?state=",
		s.API + "/v2/plugin/login/account?state=",
		s.Origin
}

// EndpointHeaders 返回设备码三端点公共请求头（对齐桌面端 node fetch：无 Origin/Referer/X-Requested-With）。
func (s Site) EndpointHeaders() map[string]string {
	return map[string]string{
		"Accept":       "application/json, text/plain, */*",
		"User-Agent":   s.userAgent(),
		"X-Product":    "SaaS",
		"X-Request-ID": newTraceID(),
	}
}

// HeadersForState 返回 POST /v2/plugin/auth/state 的完整出站头（仅在 deviceToken 非空时附带 X-Device-Token）。
func (s Site) HeadersForState(deviceToken string) map[string]string {
	h := s.EndpointHeaders()
	h["Content-Type"] = "application/json"
	h["X-Domain"] = s.host()
	h["X-Custom-Channel-Id"] = "unknown"
	for k, v := range sentinelNo(true) {
		h[k] = v
	}
	if tok := strings.TrimSpace(deviceToken); tok != "" {
		h["X-Device-Token"] = tok
	}
	return h
}

// HeadersForToken 返回 GET /v2/plugin/auth/token 的出站头（唯一不带 Content-Type 与 X-Domain 的端点）。
func (s Site) HeadersForToken() map[string]string {
	h := s.EndpointHeaders()
	for k, v := range sentinelNo(true) {
		h[k] = v
	}
	return h
}

// HeadersForAccount 返回 GET /v2/plugin/login/account 的出站头（携带 Bearer，保留三个未落库哨兵）。
func (s Site) HeadersForAccount(accessToken string) map[string]string {
	h := s.EndpointHeaders()
	h["X-Domain"] = s.host()
	for k, v := range sentinelNo(false) {
		h[k] = v
	}
	if accessToken != "" {
		h["Authorization"] = "Bearer " + accessToken
	}
	return h
}

// BaseForDomain 按账号文件 domain 返回对应的 global 上游基础 URL；不匹配返回空串。
func BaseForDomain(domain string) string {
	d := strings.ToLower(strings.TrimSpace(domain))
	switch {
	case d == "codebuddy.ai" || strings.HasSuffix(d, ".codebuddy.ai"):
		return BaseOfficial
	case d == "workbuddy.ai" || strings.HasSuffix(d, ".workbuddy.ai"):
		return BaseWorkBuddy
	}
	return ""
}

// CodePending 报告上游业务码是否表示登录仍在进行中（应继续轮询）。
func CodePending(code int) bool {
	return code == CodeRetryFetchToken || code == CodeRetryFetchAccount
}

// CodeFatal 报告上游业务码是否为官方定义的终态许可错误（应立即终止轮询）。
func CodeFatal(code int) bool {
	switch code {
	case CodeLicenseSeatLimit, CodeLicenseExpired, CodeTrialExpired:
		return true
	}
	return false
}

// DecorateAuthURL 为授权链接补充桌面端版本与（CN 专属的）登录会话参数；缺失 nonce 时不伪造。
func DecorateAuthURL(raw string, s Site, nonce, sessionID string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	q := u.Query()
	if s.Version != "" && q.Get("version") == "" {
		q.Set("version", s.Version)
	}
	if s.Platform == DefaultPlatformCN {
		if sessionID != "" && q.Get("loginSessionId") == "" {
			q.Set("loginSessionId", sessionID)
		}
		if nonce != "" && q.Get("ww_device_nonce") == "" {
			q.Set("ww_device_nonce", nonce)
		}
	}
	u.RawQuery = q.Encode()
	return u.String()
}

// NewLoginSessionID 生成 UUID v4 形态的登录会话标识。
func NewLoginSessionID() string {
	var b [16]byte
	if _, err := cryptorand.Read(b[:]); err != nil {
		return ""
	}
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

func (s Site) userAgent() string {
	if s.UserAgent != "" {
		return s.UserAgent
	}
	return BuildRPCUserAgent(DefaultProductCN, DefaultClientVersionCN, DefaultCliVersionCN)
}

func (s Site) host() string {
	if s.Domain != "" {
		return s.Domain
	}
	h := strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(s.Origin), "https://"), "http://")
	if i := strings.IndexByte(h, '/'); i >= 0 {
		h = h[:i]
	}
	return strings.TrimSuffix(h, "/")
}

func sentinelNo(noAuth bool) map[string]string {
	out := map[string]string{
		"X-No-User-Id":         "true",
		"X-No-Enterprise-Id":   "true",
		"X-No-Department-Info": "true",
	}
	if noAuth {
		out["X-No-Authorization"] = "true"
	}
	return out
}

func newTraceID() string {
	var b [16]byte
	if _, err := cryptorand.Read(b[:]); err != nil {
		ms := time.Now().UnixMilli()
		return fmt.Sprintf("%012x%020x", ms, uint64(ms))
	}
	return hex.EncodeToString(b[:])
}
