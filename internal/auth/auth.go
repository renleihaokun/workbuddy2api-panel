// Package auth 解析 WorkBuddy auth 文件（嵌套形/扁平形双形态），
// 提供 refresh 后的原子写回。
package auth

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/atomicfile"
	"github.com/linguo2625469/workbuddy2api-panel/internal/logfmt"
)

// Auth 是归一化后的账号凭证（来源可以是插件 OAuth 嵌套形或手写扁平形）。
type Auth struct {
	// mu 串行化 RefreshToken 写与 SaveAtomic 读，防止并发写回半更新 token。
	mu sync.Mutex

	AccessToken  string
	RefreshToken string
	ExpiresAt    int64 // Unix 秒
	Domain       string
	// realm 账号域（"cn" / "global"），落盘于 auth.realm（嵌套形）或顶层 realm（扁平形）。
	// 空 = 缺省：Realm() 按 domain 后缀回落，最终恒非空。
	//
	// 命名注记：Go 不允许字段与方法同名，持久化字段用未导出 realm，计算访问器用
	// 导出的 Realm()（跨包调用全部走方法）。Parse/SaveAtomic/login 在包内读写字段。
	realm        string
	UID          string
	EnterpriseID string
	Nickname     string
	FilePath     string // 来源文件；refresh 后原子写回此处

	// DeviceToken 设备风控 Token（X-Device-Token 头），来源 auth 文件的 device_token 键。
	// 缺省为空 = 不注入该头（容器内无桌面端 Turing SDK 的常见部署）。
	// 手写扁平形 auth 文件可直接写 "device_token": "..."；插件 OAuth 嵌套形
	// 顶层 device_token 也会被解析（与桌面端共用状态文件的部署方式）。
	DeviceToken string

	// baseHash 是本实例最近一次从磁盘读入/成功写出的文件内容摘要。SaveAtomic
	// 用它做 compare-and-swap：若另一个进程已改写同一文件，拒绝用旧内存快照覆盖。
	baseHash [sha256.Size]byte
	hasBase  bool
	// baseRefreshToken 是 baseHash 对应磁盘快照里的 RT。metadata-only 写入会让
	// 文件 hash 变化但 RT 不变；靠这个值区分“旧盘换了备注”和“别处换了新票”。
	baseRefreshToken string
	// expectedDiskRefreshToken 是登录/重登/导入开始时的磁盘 RT。force 合并写
	// 只允许覆盖这个 RT；若期间服务端已经 refresh 写回新 RT，则拒绝覆盖。
	expectedDiskRefreshToken string
	// requireExistingFile 表示登录/导入开始时已有一份账号文件；若它随后被
	// 面板删除，force 写不得把账号重新创建出来。
	requireExistingFile bool

	// removing 在面板发起删号、等待跨进程锁期间置位。refresh 在真正消费 RT 前
	// 检查它，避免删号请求等待锁时又被新一轮刷新抢回锁。
	removing atomic.Bool
}

// ErrAuthFileChanged 表示 auth 文件在本次保存前已被其他进程改写或删除。
// 调用方应重新加载凭证；不能忽略后重试旧内存快照。
var ErrAuthFileChanged = errors.New("auth file changed since it was loaded")

const authPendingSuffix = ".pending"

type authPending struct {
	BaseHash         string         `json:"base_hash,omitempty"`
	BaseRefreshToken string         `json:"base_refresh_token,omitempty"`
	Doc              map[string]any `json:"doc"`
}

// Lock 供同进程内其他包（upstream.RefreshToken）在改写 Auth 字段期间加锁。
func (a *Auth) Lock() { a.mu.Lock() }

// Unlock 释放 a.Lock 获取的锁。
func (a *Auth) Unlock() { a.mu.Unlock() }

// AccessTokenValue 加锁读取 AccessToken（出站请求头一律经此取值，勿直读字段）。
//
// 为什么必须加锁：RefreshToken 在 a.mu 内改写 AccessToken/RefreshToken/Domain/ExpiresAt
// （client.go「第 2 段（锁内）：校验快照一致后写回」），而所有出站请求头构造
// （ChatHeaders / BillingHeaders / fetchEnterpriseModels / fetchV3Models /
// global_models）与调度器的 token 检查都在锁外直读这些字段。生产上两侧真会并发：
// Scheduler.RunKeepaliveNow 定时对**每个**非禁用账号刷新（与是否有在途请求无关），
// 而 handler 正基于**同一个** *auth.Auth 指针构造请求头（Pool.AuthByUID/List 返回的
// 就是池内同一个对象）。无同步直读构成数据竞争（go test -race 实证）。
func (a *Auth) AccessTokenValue() string {
	if a == nil {
		return ""
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.AccessToken
}

// DomainValue 加锁读取 Domain（同 AccessTokenValue：RefreshToken 在锁内改写它）。
func (a *Auth) DomainValue() string {
	if a == nil {
		return ""
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.Domain
}

// ExpiresAtValue 加锁读取 ExpiresAt（Unix 秒）。同 AccessTokenValue：RefreshToken
// 在锁内改写它，而面板/状态快照会在锁外读——直读即数据竞争。
func (a *Auth) ExpiresAtValue() int64 {
	if a == nil {
		return 0
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.ExpiresAt
}

// RefreshTokenValue 加锁读取 RefreshToken（同 AccessTokenValue：RefreshToken 在锁内
// 改写它）。调度器的「有无凭证」前置守卫（checkin/keepalive/travel 的
// `a.RefreshToken == ""`）必须经此取值，勿直读字段。
func (a *Auth) RefreshTokenValue() string {
	if a == nil {
		return ""
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.RefreshToken
}

// SetRemoving 标记该账号正在被删除。刷新路径在消费 RT 前会检查此标记；
// 删除失败时调用方必须清除它，恢复账号正常刷新。
func (a *Auth) SetRemoving(v bool) {
	if a != nil {
		a.removing.Store(v)
	}
}

// Removing 报告该账号是否正在删除。
func (a *Auth) Removing() bool {
	return a != nil && a.removing.Load()
}

// FileBaselineMatches 判断 raw 是否仍是本实例最近一次读入/写出的磁盘快照。
// 刷新落盘失败时，内存里的新 RT 已领先于旧盘；下一次刷新不能把旧盘无条件
// 采纳回来，否则有效的新票会被覆盖。
func (a *Auth) FileBaselineMatches(raw []byte) bool {
	if a == nil {
		return false
	}
	sum := sha256.Sum256(raw)
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.hasBase && a.baseHash == sum
}

// globalEnabled 全局开关：global realm 是否路由（D5 双保险）。
// 默认开启（与 config global.enabled 缺省 true 一致）：Realm() 正常按显式 realm/
// domain 判定 global/cn。显式 SetGlobalEnabled(false)（config "enabled": false）关闭
// → 逃生门：纯 CN 部署，即便 auth 文件写了 realm=global 或 domain 为 .workbuddy.ai
// 也恒判 cn——「关了才锁死」的单一闸口集中收敛在 Realm()/IsGlobal() 里。
var globalEnabled atomic.Bool

func init() { globalEnabled.Store(true) }

// SetGlobalEnabled 注入 global realm 路由开关（false = 锁死纯 CN，逃生门）。
func SetGlobalEnabled(enabled bool) { globalEnabled.Store(enabled) }

// GlobalEnabled 报告 global realm 路由开关当前状态（测试/运维观测）。
func GlobalEnabled() bool { return globalEnabled.Load() }

// Realm 返回账号的归一化域：显式 Realm=="global" 或 domain 后缀 .workbuddy.ai → "global"，
// 否则 "cn"。显式 global 优先于 domain 回落（D1）。
// 全局开关 SetGlobalEnabled(false) 时恒 "cn"（逃生门：纯 CN 锁定，不影响默认行为）。
// 空 realm + 空 domain → "cn"（老 CN 凭证零回归）。
func (a *Auth) Realm() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.realmLocked()
}

// realmLocked Realm 的无锁内部实现：仅限**已持 a.mu** 的调用方使用（sync.Mutex 不可重入，
// 锁内再调 Realm() 会自锁）。realm 由 BackfillRealm 改写、Domain 由 RefreshToken 在锁内
// 改写，故读取必须与写方同锁（理由见 AccessTokenValue 注释）。
func (a *Auth) realmLocked() string {
	if !globalEnabled.Load() {
		return "cn"
	}
	if strings.TrimSpace(a.realm) == "global" || isGlobalDomain(a.Domain) {
		return "global"
	}
	return "cn"
}

// ResolveRealm 归一化 realm（cn/global）：显式非空优先，否则按原始 domain 推断
// （isGlobalDomain）。不受逃生门影响（逃生门是路由锁，不应影响标识判定）；
// domain 也为空 → "cn"（老 CN 凭证零回归）。
func ResolveRealm(explicit, domain string) string {
	if r := strings.TrimSpace(explicit); r != "" {
		return r
	}
	if isGlobalDomain(domain) {
		return "global"
	}
	return "cn"
}

// BackfillRealm 为缺省 realm 标识的账号持久化补标识：a.realm 为空时按「原始 domain 推断」
// 写回（cn/global），返回 (是否有变更, 归一化后的 realm)。已有标识不动（幂等）。
//
// 注意用 isGlobalDomain(a.Domain) 直接推断，而非 Realm()——Realm() 在逃生门
// （SetGlobalEnabled(false)）下恒降级 cn，把 global 账号写死成 cn 会永久污染凭证
// （逃生门是纯 CN 部署的临时锁，不应改写落盘数据）。domain 也为空时写 "cn"（老 CN 凭证）。
func (a *Auth) BackfillRealm() (bool, string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if strings.TrimSpace(a.realm) != "" {
		return false, a.realm
	}
	r := ResolveRealm("", a.Domain)
	a.realm = r
	return true, r
}

// RealmStored 直读持久化的 realm 标识（可能为空 = 未 backfill 的旧文件，Realm() 会 fallback）。
func (a *Auth) RealmStored() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.realm
}

// BackfillRealmFor 显式写入 realm 标识（包外登录路径使用：panel login 已知用户选了
// global，直接落盘 realm=global，不依赖 domain 后缀推断）。realm 需为 cn/global，
// 非法值报错（防写脏）。返回是否发生变更。
func BackfillRealmFor(a *Auth, realm string) (bool, error) {
	if a == nil {
		return false, fmt.Errorf("nil auth")
	}
	switch strings.TrimSpace(realm) {
	case "cn", "global":
	default:
		return false, fmt.Errorf("realm must be cn/global, got %q", realm)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.realm == realm {
		return false, nil
	}
	a.realm = realm
	return true, nil
}

// IsGlobal 报告账号是否属于 global realm（= Realm() == "global"）。
func (a *Auth) IsGlobal() bool { return a.Realm() == "global" }

// IsEnterprise 报告账号是否为企业版（auth 文件带非空 enterpriseId）。
//
// 企业版**没有个人成长体系**：签到 / 成长任务 / 连登管家 / 猫猫旅行 / 夜猫子
// 在上游一律被拒——实测（2026-10-07，同一时刻 A/B 对照）：
//   - POST /v2/billing/meter/daily-checkin                → 400 code 10001「企业账号不支持该操作」
//   - POST /billing/meter/claim-gift / claim-compensation → 400 code 10001 同上
//   - GET  /activity/growth/{streak,buddy/info,heatmap,lottery/summary}
//     与 GET /v2/activity/growth/tasks                    → 403「growth system is only available for personal users」
//
// 因此引用处（scheduler 五类任务 + panel 成长任务/签到入口）必须与 IsGlobal 门控
// 并列跳过，避免每日对注定失败的端点空发请求、面板按钮必然报错。
//
// 不受影响的能力：选号派发、保活（token 刷新）、额度查询（企业额度改走
// /v2/billing/meter/get-enterprise-user-usage，见 upstream.enterpriseResource）。
//
// 直读字段（EnterpriseID 自 Parse 后不再改写，与 upstream 读取方式一致），
// 无需加锁——Realm() 加锁是因为 realm/Domain 会被 RefreshToken 在锁内改写。
func (a *Auth) IsEnterprise() bool { return strings.TrimSpace(a.EnterpriseID) != "" }

// IsEnterpriseSession 报告当前凭证是否处于「企业上下文」：
// 账号本身是企业版（IsEnterprise），或 AccessToken 的 JWT payload **显式声明了
// 非空 enterprise_id**（真企业空间签发的凭证）。
//
// 判据沿革（重要，勿回退）：
//   - 旧实现把 token_source=enterprise_switch 直接当企业上下文（依据 2026-10-12
//     的 A/B：那种凭证发 /v2/report 返回 200 但进度不动）。
//   - 2026-11 起 CN 侧 CLI 设备登录（platform=CLI）会给**个人号**也打上
//     enterprise_switch，同时 JWT 内 enterprise_id 为空。2026-11-06 实测
//     578****3（enterprise_switch + enterprise_id=""）：发一条 chat_request_send
//     后 streak 0→1、first_buddy 从 not_accepted 0/0 直接 completed 1/1，
//     /v2/report 返回 code:0——计分完全正常，旧判据已过期。
//   - 因此只认非空 enterprise_id；否则会把个人号误判成企业号，整批跳过成长任务 /
//     旅行 / 连登 / 夜猫子（2026-11-06 前的线上症状）。
//
// 行为类任务（活跃上报 / 连登 / 旅行 / 夜猫子 / 成长任务执行）的门控使用本方法；
// 签到与任务列表扫描不在此列。额度查询 / 选号 / 保活照常（按 IsEnterprise 口径）。
//
// 每次现解码 JWT 而非 Parse 时缓存：RefreshToken 会整体换发 token，
// 企业身份可能随重新授权翻转，缓存会读到过期形态。解码成本仅一次
// base64 + 小 JSON（每调度轮每账号数次），可忽略。
func (a *Auth) IsEnterpriseSession() bool {
	if a.IsEnterprise() {
		return true
	}
	return jwtEnterpriseID(a.AccessTokenValue()) != ""
}

// jwtEnterpriseID 解出 JWT payload 中的 enterprise_id 声明；非 JWT / 解码失败
// 一律返回 ""（老 token 与非标准形态按无此声明处理，零回归）。先按无填充
// base64url 解（JWT 标准），失败再试带填充形态（兼容非标准签发方）。
func jwtEnterpriseID(token string) string {
	return jwtClaim(token, "enterprise_id")
}

// jwtClaim 解出 JWT payload 里的单个字符串声明；非 JWT / 解码失败 / 非字符串一律 ""。
// 先按无填充 base64url 解（JWT 标准），失败再试带填充形态（兼容非标准签发方）。
func jwtClaim(token, name string) string {
	parts := strings.Split(token, ".")
	if len(parts) < 2 {
		return ""
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		if raw, err = base64.URLEncoding.DecodeString(parts[1]); err != nil {
			return ""
		}
	}
	var payload map[string]any
	if err := json.Unmarshal(raw, &payload); err != nil {
		return ""
	}
	s, _ := payload[name].(string)
	return strings.TrimSpace(s)
}

// TokenSource 当前凭证 JWT 里的 token_source 声明（token 的来路，如
// enterprise_switch）。用于出站 X-Auth-Method / X-Userinfo。
//
// 每次现解码而不是 Parse 时缓存：RefreshToken 会整体换发 token，来路可能翻转。
// 缺声明返回 ""（调用方据此不发该头——官方个人号本来就不发）。
func (a *Auth) TokenSource() string {
	return jwtClaim(a.AccessTokenValue(), "token_source")
}

// IdSource 当前凭证 JWT 里的 id_source 声明（独立于企业态的身份维度）。
// 缺声明返回 ""。
func (a *Auth) IdSource() string {
	return jwtClaim(a.AccessTokenValue(), "id_source")
}

// isGlobalDomain 判定 domain 是否指向国际站域名（workbuddy.ai 或 codebuddy.ai 家族）。
// 同时接受裸域与任意子域（www.workbuddy.ai / www.codebuddy.ai）。
func isGlobalDomain(d string) bool {
	d = strings.ToLower(strings.TrimSpace(d))
	return d == "workbuddy.ai" || strings.HasSuffix(d, ".workbuddy.ai") ||
		d == "codebuddy.ai" || strings.HasSuffix(d, ".codebuddy.ai")
}

// NeedsRefresh 报告 token 是否将在 within 内过期（或已过期/无 expiry）。
func (a *Auth) NeedsRefresh(within time.Duration) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.ExpiresAt <= 0 {
		return true
	}
	return time.Now().Add(within).Unix() >= a.ExpiresAt
}

// Parse 兼容两种磁盘形态：
//
//	嵌套形 {"auth":{...},"account":{...}}  （插件 OAuth 输出）
//	扁平形 {"accessToken":...,"uid":...}   （手写/旧版）
func Parse(raw []byte) (*Auth, error) {
	if len(raw) == 0 {
		return nil, fmt.Errorf("empty auth storage")
	}
	var probe map[string]json.RawMessage
	if err := json.Unmarshal(raw, &probe); err != nil {
		return nil, fmt.Errorf("storage_parse_error: %w", err)
	}
	var a Auth
	if _, nested := probe["auth"]; nested {
		var n struct {
			Auth struct {
				AccessToken  string `json:"accessToken"`
				RefreshToken string `json:"refreshToken"`
				ExpiresAt    int64  `json:"expiresAt"`
				Domain       string `json:"domain"`
				Realm        string `json:"realm"`
			} `json:"auth"`
			Account struct {
				UID          string `json:"uid"`
				EnterpriseID string `json:"enterpriseId"`
				Nickname     string `json:"nickname"`
			} `json:"account"`
			// DeviceToken 顶层 device_token（嵌套形与扁平形共用；手写时无需嵌进 auth 对象）。
			DeviceToken string `json:"device_token"`
		}
		if err := json.Unmarshal(raw, &n); err != nil {
			return nil, fmt.Errorf("storage_parse_error: %w", err)
		}
		a = Auth{
			AccessToken:  n.Auth.AccessToken,
			RefreshToken: n.Auth.RefreshToken,
			ExpiresAt:    n.Auth.ExpiresAt,
			Domain:       n.Auth.Domain,
			realm:        n.Auth.Realm,
			UID:          n.Account.UID,
			EnterpriseID: n.Account.EnterpriseID,
			Nickname:     n.Account.Nickname,
			DeviceToken:  n.DeviceToken,
		}
	} else {
		var f struct {
			AccessToken  string `json:"accessToken"`
			RefreshToken string `json:"refreshToken"`
			ExpiresAt    int64  `json:"expiresAt"`
			Domain       string `json:"domain"`
			Realm        string `json:"realm"`
			UID          string `json:"uid"`
			EnterpriseID string `json:"enterpriseId"`
			Nickname     string `json:"nickname"`
			DeviceToken  string `json:"device_token"`
		}
		if err := json.Unmarshal(raw, &f); err != nil {
			return nil, fmt.Errorf("storage_parse_error: %w", err)
		}
		a = Auth{
			AccessToken:  f.AccessToken,
			RefreshToken: f.RefreshToken,
			ExpiresAt:    f.ExpiresAt,
			Domain:       f.Domain,
			realm:        f.Realm,
			UID:          f.UID,
			EnterpriseID: f.EnterpriseID,
			Nickname:     f.Nickname,
			DeviceToken:  f.DeviceToken,
		}
	}
	if strings.TrimSpace(a.AccessToken) == "" {
		return nil, fmt.Errorf("parse_error: missing accessToken")
	}
	a.baseHash = sha256.Sum256(raw)
	a.hasBase = true
	a.baseRefreshToken = a.RefreshToken
	return &a, nil
}

// SaveAtomic 以合并语义原子写回 FilePath（tmp + rename）：只覆盖 auth/account，
// 保留未知顶层键与段内手写键；扁平形文件继续保持扁平形。
// 全程持 a.mu：防止与 RefreshToken 修改 token 字段并发，杜绝写回半更新。
// 防御：accessToken 为空时拒绝写回，避免误用空凭证覆盖有效文件。
func (a *Auth) SaveAtomic() error {
	// 刷新成功后上游已经轮换 RT；写盘失败不能只报错一次。给磁盘抖动、短时
	// 文件锁占用和容器卷瞬时不可用一个约 16s 的恢复窗口，再向上层返回错误。
	// 持久磁盘满/只读仍需上层告警并人工修复，但不会因为几百毫秒抖动直接丢新票。
	return a.saveMergedWithRetry(false)
}

func (a *Auth) saveMergedWithRetry(force bool) error {
	delays := []time.Duration{0, 100 * time.Millisecond, 250 * time.Millisecond, 500 * time.Millisecond, time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second}
	var err error
	for i, delay := range delays {
		if delay > 0 {
			time.Sleep(delay)
		}
		err = a.saveMergedLocked(force)
		if err == nil || !shouldRetryAuthSave(err) {
			return err
		}
		if i == len(delays)-1 {
			break
		}
	}
	return err
}

// SaveAtomicMerged 是 SaveAtomic 的兼容别名：两条路径现在都使用合并写。
// 保留这个名字是因为登录/导入/重登代码已经按“合并写”的语义调用它。
func (a *Auth) SaveAtomicMerged() error {
	// 登录/导入拿到的新 RT 同样不能因 5s 锁等待或一次写盘抖动而丢失。
	return a.saveMergedWithRetry(true)
}

// SaveAtomicLocked 在调用方已持有 AcquireFileLockWait 的锁时执行保存。
// 仅用于 refresh 将“网络轮换 + 落盘”放在同一跨进程临界区内的路径。
func (a *Auth) SaveAtomicLocked() error {
	delays := []time.Duration{0, 100 * time.Millisecond, 250 * time.Millisecond, 500 * time.Millisecond, time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second}
	var err error
	for _, delay := range delays {
		if delay > 0 {
			time.Sleep(delay)
		}
		err = a.saveMergedDocLocked(false)
		if err == nil || !shouldRetryAuthSave(err) {
			return err
		}
	}
	return err
}

func shouldRetryAuthSave(err error) bool {
	if err == nil || errors.Is(err, ErrAuthFileChanged) {
		return false
	}
	msg := strings.ToLower(err.Error())
	for _, permanent := range []string{
		"not valid json", "not a json object", "permission denied", "read-only file system",
		"empty accesstoken", "no filepath", "no loaded baseline",
	} {
		if strings.Contains(msg, permanent) {
			return false
		}
	}
	return true
}

// saveMergedLocked 读取现有文件，只覆盖 auth/account 两段，保留未知键。
// 读取失败或 JSON 损坏时拒绝覆盖，避免把用户手写的 proxy/weight/备注洗掉。
func (a *Auth) saveMergedLocked(force bool) error {
	unlock, err := acquireAuthFileLock(a.FilePath, authLockWait)
	if err != nil {
		return authWriteError(a.FilePath, fmt.Errorf("save refused: %w", err))
	}
	defer unlock()
	return a.saveMergedDocLocked(force)
}

func (a *Auth) saveMergedDocLocked(force bool) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if strings.TrimSpace(a.AccessToken) == "" {
		return fmt.Errorf("save refused: empty accessToken (uid=%s)", a.UID)
	}
	if a.FilePath == "" {
		return fmt.Errorf("no FilePath set")
	}
	doc := map[string]any{}
	pendingBaseHash := ""
	pendingBaseRefreshToken := ""
	existingRaw, readErr := os.ReadFile(a.FilePath)
	if readErr == nil {
		// pending 的基线必须取“本次实际读取到的磁盘内容”，不能只信内存
		// baseHash。显式登录/导入走 force 合并时，内存对象可能还没有基线；
		// 若 journal 写完后进程崩溃，RecoverPending 仍应能正确恢复新凭证。
		existingSum := sha256.Sum256(existingRaw)
		pendingBaseHash = hex.EncodeToString(existingSum[:])
		if !force {
			if !a.hasBase {
				return fmt.Errorf("save refused: %w (no loaded baseline)", ErrAuthFileChanged)
			}
			if got := sha256.Sum256(existingRaw); got != a.baseHash {
				return ErrAuthFileChanged
			}
		}
		var existing map[string]any
		if err := json.Unmarshal(existingRaw, &existing); err != nil {
			return fmt.Errorf("save refused: existing auth file is not valid JSON: %w", err)
		}
		if existing == nil {
			return errors.New("save refused: existing auth file is not a JSON object")
		}
		doc = existing
		pendingBaseRefreshToken = refreshTokenFromDoc(existing)
		if a.expectedDiskRefreshToken != "" {
			existingRT := pendingBaseRefreshToken
			if existingRT != "" && existingRT != a.expectedDiskRefreshToken && existingRT != a.RefreshToken {
				return fmt.Errorf("%w: refresh token changed during login/import", ErrAuthFileChanged)
			}
		}
	} else if !errors.Is(readErr, fs.ErrNotExist) {
		return fmt.Errorf("save refused: read existing auth file: %w", readErr)
	} else if a.requireExistingFile {
		// 登录/导入开始时文件存在，期间被删除：这不是“新建账号”，不得 force 复活。
		return fmt.Errorf("%w: auth file was removed during login/import", ErrAuthFileChanged)
	} else if a.hasBase && !force {
		// 已知文件被删除：旧实例不得把它重新创建（典型场景：面板删号后，
		// 正在途的昵称同步/refresh 返回）。显式登录/导入走 SaveAtomicMerged。
		return ErrAuthFileChanged
	}
	_, nested := doc["auth"]
	flat := !nested && doc["accessToken"] != nil
	if flat {
		doc["accessToken"] = a.AccessToken
		doc["refreshToken"] = a.RefreshToken
		doc["expiresAt"] = a.ExpiresAt
		doc["domain"] = a.Domain
		doc["realm"] = a.realm
		doc["uid"] = a.UID
		doc["enterpriseId"] = a.EnterpriseID
		doc["nickname"] = a.Nickname
	} else {
		authObj, ok := doc["auth"].(map[string]any)
		if !ok {
			authObj = map[string]any{}
			doc["auth"] = authObj
		}
		authObj["accessToken"] = a.AccessToken
		authObj["refreshToken"] = a.RefreshToken
		authObj["expiresAt"] = a.ExpiresAt
		authObj["domain"] = a.Domain
		authObj["realm"] = a.realm

		acctObj, ok := doc["account"].(map[string]any)
		if !ok {
			acctObj = map[string]any{}
			doc["account"] = acctObj
		}
		acctObj["uid"] = a.UID
		acctObj["enterpriseId"] = a.EnterpriseID
		acctObj["nickname"] = a.Nickname
	}
	if a.DeviceToken != "" {
		doc["device_token"] = a.DeviceToken
	} else if dt, ok := doc["device_token"].(string); ok {
		// 文件里有、内存里没有 → 同步回内存，供后续 refresh 的 SaveAtomic 保留。
		a.DeviceToken = dt
	}
	// write-ahead journal：主文件写失败/进程在中途被杀时，下次 LoadDir 可以
	// 在摘要仍匹配的前提下恢复这份新凭证。日志权限同为 0600。
	pending := authPending{Doc: doc, BaseRefreshToken: pendingBaseRefreshToken}
	pending.BaseHash = pendingBaseHash
	if pendingRaw, err := json.MarshalIndent(pending, "", "  "); err == nil {
		if err := atomicfile.Write(a.FilePath+authPendingSuffix, pendingRaw, 0o600); err != nil {
			log.Printf("auth: 写恢复日志 %s 失败（继续尝试主文件）: %v", a.FilePath+authPendingSuffix, err)
		}
	}
	raw, err := a.writeDocLocked(doc)
	if err != nil {
		return err
	}
	_ = os.Remove(a.FilePath + authPendingSuffix)
	a.baseHash = sha256.Sum256(raw)
	a.hasBase = true
	a.baseRefreshToken = a.RefreshToken
	a.expectedDiskRefreshToken = ""
	a.requireExistingFile = false
	return nil
}

// MarkFileBaseline 在调用方刚刚从磁盘采纳了较新的凭证后更新 CAS 基线。
// raw 必须是实际读到并已同步到 a 的文件内容。
func (a *Auth) MarkFileBaseline(raw []byte) {
	if a == nil {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.baseHash = sha256.Sum256(raw)
	a.hasBase = true
	a.expectedDiskRefreshToken = ""
	a.requireExistingFile = false
	if disk, err := Parse(raw); err == nil {
		a.baseRefreshToken = disk.RefreshToken
	} else {
		a.baseRefreshToken = a.RefreshToken
	}
}

// BaselineRefreshToken 返回最近一次确认的磁盘快照 RT。metadata-only 并发写时
// 文件 hash 会变，但 RT 仍是这个值，刷新路径据此拒绝把内存新票回滚。
func (a *Auth) BaselineRefreshToken() string {
	if a == nil {
		return ""
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.baseRefreshToken
}

// SetExpectedDiskRefreshToken 记录登录/导入开始时的磁盘 RT，供 force 合并写
// 做“只覆盖我看到的旧票”保护。空值表示不设限（仅保留给测试/新建文件）。
func (a *Auth) SetExpectedDiskRefreshToken(rt string) {
	if a == nil {
		return
	}
	a.mu.Lock()
	a.expectedDiskRefreshToken = rt
	a.mu.Unlock()
}

// SetRequireExistingFile 标记本次写盘必须覆盖已有文件，不能把删号后的文件重建。
func (a *Auth) SetRequireExistingFile(v bool) {
	if a == nil {
		return
	}
	a.mu.Lock()
	a.requireExistingFile = v
	a.mu.Unlock()
}

// writeDocLocked 把 doc 原子写到 FilePath（tmp + rename，0600）。
// 调用方必须已持 a.mu。
func (a *Auth) writeDocLocked(doc map[string]any) ([]byte, error) {
	raw, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return nil, err
	}
	if err := atomicfile.Write(a.FilePath, raw, 0o600); err != nil {
		return nil, authWriteError(a.FilePath, err)
	}
	return raw, nil
}

// authWriteError 把 Docker bind-mount 权限问题转成可操作提示。锁文件创建和
// 主文件 atomic write 都可能先报 EACCES，两条路径都要给同样的 chown 指引。
func authWriteError(path string, err error) error {
	msg := fmt.Sprintf("写入 %s 失败: %v", path, err)
	if errors.Is(err, fs.ErrPermission) {
		msg += "\n（Docker 部署：容器内用户对宿主机挂载目录无写权限。解法任选：" +
			"1) 以本机 uid 运行容器：PUID=$(id -u) PGID=$(id -g) docker compose up -d；" +
			"2) sudo chown -R 10001:10001 ./auths ./data ./config.json；" +
			"3) compose 设 user: \"0:0\" 以 root 运行）"
	}
	return errors.New(msg)
}

// RecoverPendingLocked 在调用方已持有 path 的跨进程锁时恢复写前日志。
// 仅供 refresh 在同一次临界区内先恢复上次落盘失败的新 RT，再决定是否采纳磁盘。
func RecoverPendingLocked(path string) error {
	return recoverPendingLocked(path)
}

// RecoverPending 在 LoadDir/CLI 读取 auth 前恢复写前日志。只有当前文件仍是日志
// 记录的基线时才应用，避免旧 pending 覆盖另一个进程后来写入的新凭证。
//
// 若崩溃时同时残留 .pending 与 .lock，必须等锁过了 stale 窗口再清理；否则启动
// 会只打一条 WARN 然后读取旧 RT。这里只在存在 pending 时走长等待，正常启动
// 不受影响。
func RecoverPending(path string) error {
	pendingPath := path + authPendingSuffix
	_, err := os.Stat(pendingPath)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	unlock, err := acquireAuthFileLockWithStale(path, authRecoveryLockWait, authRecoveryStale)
	if err != nil {
		return err
	}
	defer unlock()
	return recoverPendingLocked(path)
}

func recoverPendingLocked(path string) error {
	pendingPath := path + authPendingSuffix
	pendingRaw, err := os.ReadFile(pendingPath)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var p authPending
	if err := json.Unmarshal(pendingRaw, &p); err != nil {
		return fmt.Errorf("invalid auth pending journal: %w", err)
	}
	if p.Doc == nil {
		return errors.New("invalid auth pending journal: missing doc")
	}
	current, readErr := os.ReadFile(path)
	docToWrite := p.Doc
	if readErr == nil {
		sum := sha256.Sum256(current)
		if p.BaseHash == "" {
			_ = os.Remove(pendingPath)
			return nil
		}
		if hex.EncodeToString(sum[:]) != p.BaseHash {
			// 文件被别的进程改过。若只是 nickname/proxy/device_token 等
			// metadata 变化，磁盘 RT 仍等于 journal 的旧 RT，就把 journal
			// 里的凭证字段合并进当前文档；否则视为外部已经换了新 RT，丢弃。
			var currentDoc map[string]any
			if err := json.Unmarshal(current, &currentDoc); err != nil || currentDoc == nil {
				_ = os.Remove(pendingPath)
				return nil
			}
			if p.BaseRefreshToken == "" || refreshTokenFromDoc(currentDoc) != p.BaseRefreshToken {
				_ = os.Remove(pendingPath)
				return nil
			}
			docToWrite = mergePendingCredentials(currentDoc, p.Doc)
		}
	} else if !errors.Is(readErr, fs.ErrNotExist) {
		return readErr
	} else if p.BaseHash != "" {
		// 文件已被显式删除，不能借 pending 把旧账号复活。
		_ = os.Remove(pendingPath)
		return nil
	}
	raw, err := json.MarshalIndent(docToWrite, "", "  ")
	if err != nil {
		return err
	}
	if err := atomicfile.Write(path, raw, 0o600); err != nil {
		return err
	}
	return os.Remove(pendingPath)
}

func refreshTokenFromDoc(doc map[string]any) string {
	if doc == nil {
		return ""
	}
	if authObj, ok := doc["auth"].(map[string]any); ok {
		if rt, ok := authObj["refreshToken"].(string); ok {
			return rt
		}
	}
	if rt, ok := doc["refreshToken"].(string); ok {
		return rt
	}
	return ""
}

// mergePendingCredentials 只覆盖凭证字段，保留当前文档里并发写入的 metadata。
func mergePendingCredentials(current, pending map[string]any) map[string]any {
	if current == nil {
		current = map[string]any{}
	}
	if pending == nil {
		return current
	}
	keys := []string{"accessToken", "refreshToken", "expiresAt", "domain", "realm"}
	pendingAuth, hasPendingAuth := pending["auth"].(map[string]any)
	// 保持当前文件的嵌套/扁平形态，不因 journal 与当前文件形态不同而写错层级。
	if currentAuth, ok := current["auth"].(map[string]any); ok {
		source := pending
		if hasPendingAuth {
			source = pendingAuth
		}
		for _, k := range keys {
			if v, ok := source[k]; ok {
				currentAuth[k] = v
			}
		}
		return current
	}
	source := pending
	if hasPendingAuth {
		source = pendingAuth
	}
	for _, k := range keys {
		if v, ok := source[k]; ok {
			current[k] = v
		}
	}
	return current
}

// SnapshotRefreshTokens 在登录/导入开始时快照每个 UID 的磁盘 RT。调用方随后
// 只能用这个旧值做 force 写保护；若期间 refresh 已换票，保存会冲突而不是覆盖。
func SnapshotRefreshTokens(dir string) (map[string]string, error) {
	out := map[string]string{}
	if dir == "" {
		return out, nil
	}
	files, err := filepath.Glob(filepath.Join(dir, "workbuddy*.json"))
	if err != nil {
		return nil, err
	}
	for _, f := range files {
		if err := RecoverPending(f); err != nil {
			return nil, fmt.Errorf("recover auth %s: %w", f, err)
		}
		raw, err := os.ReadFile(f)
		if err != nil {
			return nil, fmt.Errorf("read auth %s: %w", f, err)
		}
		a, err := Parse(raw)
		if err != nil {
			return nil, fmt.Errorf("parse auth %s: %w", f, err)
		}
		if _, exists := out[a.UID]; exists {
			return nil, fmt.Errorf("duplicate auth uid %s in %s", a.UID, dir)
		}
		out[a.UID] = a.RefreshToken
	}
	return out, nil
}

// FindFilesByUID 找出目录下所有属于 uid 的 auth 文件。登录/导入用第一个
// 就地合并；删号用全部，避免同 UID 的第二份文件在重启后把账号带回来。
func FindFilesByUID(dir, uid string) ([]string, error) {
	uid = strings.TrimSpace(uid)
	if dir == "" || uid == "" {
		return nil, nil
	}
	files, err := filepath.Glob(filepath.Join(dir, "workbuddy*.json"))
	if err != nil {
		return nil, err
	}
	sort.Strings(files)
	out := make([]string, 0, 1)
	for _, f := range files {
		// 有 pending 时先恢复，否则可能拿旧 RT 判断 UID/版本。
		if err := RecoverPending(f); err != nil {
			return nil, fmt.Errorf("recover auth %s: %w", f, err)
		}
		raw, err := os.ReadFile(f)
		if err != nil {
			return nil, fmt.Errorf("read auth %s: %w", f, err)
		}
		a, err := Parse(raw)
		if err != nil {
			return nil, fmt.Errorf("parse auth %s: %w", f, err)
		}
		if a.UID == uid {
			out = append(out, f)
		}
	}
	return out, nil
}

// RemoveFilesByUID 删除某 uid 的全部 auth 文件；任一删除失败即返回错误，
// 让面板保留账号并允许重试，而不是只删一份、重启后从另一份复活。
func RemoveFilesByUID(dir, uid string) error {
	files, err := FindFilesByUID(dir, uid)
	if err != nil {
		return err
	}
	return RemoveFilesWithLock(files)
}

// RemoveFilesWithLock 并行删除多份独立 auth 文件，避免同 UID 重复文件串行
// 等锁把删号请求拖出停机预算。
func RemoveFilesWithLock(files []string) error {
	var wg sync.WaitGroup
	errCh := make(chan error, len(files))
	for _, f := range files {
		wg.Add(1)
		go func(path string) {
			defer wg.Done()
			if err := RemoveFileWithLock(path); err != nil {
				errCh <- err
			}
		}(f)
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		if err != nil {
			return err
		}
	}
	return nil
}

// LoadDir 扫描并解析 dir 下 workbuddy*.json；解析失败的文件静默跳过（启动日志由调用方统计）。
// 顺带做 realm 标识存量迁移：对空 realm 的 auth 自动 backfill（原始 domain 推断）并 SaveAtomic
// 落盘，一次性把旧文件补上 realm 键。单个文件写失败不阻断启动（log WARN 继续），
// 避免历史 auth 目录个别文件不可写时整个服务起不来。
func LoadDir(dir string) ([]*Auth, error) {
	files, err := filepath.Glob(filepath.Join(dir, "workbuddy*.json"))
	if err != nil {
		return nil, err
	}
	// pending 恢复按文件并行：每个文件独立锁；即使多个账号同时崩溃，也不会
	// 串行等待 N×恢复超时把启动/部署健康检查拖死。
	recoveryFailed := make(map[string]bool)
	var recoveryWG sync.WaitGroup
	var recoveryMu sync.Mutex
	for _, f := range files {
		if _, err := os.Stat(f + authPendingSuffix); err != nil {
			continue
		}
		recoveryWG.Add(1)
		go func(path string) {
			defer recoveryWG.Done()
			if err := RecoverPending(path); err != nil {
				log.Printf("WARN: auth pending recover %s: %v", path, err)
				recoveryMu.Lock()
				recoveryFailed[path] = true
				recoveryMu.Unlock()
			}
		}(f)
	}
	recoveryWG.Wait()
	byUID := make(map[string][]*Auth, len(files))
	uidFiles := make(map[string][]string, len(files))
	uidOrder := make([]string, 0, len(files))
	for _, f := range files {
		if recoveryFailed[f] {
			// 不加载旧 RT：pending 里可能已是上游唯一有效的新票，宁可让该账号
			// 暂时缺席并留下错误日志，也不要用旧票继续刷新。
			continue
		}
		raw, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		a, err := Parse(raw)
		if err != nil {
			continue
		}
		a.FilePath = f
		if _, ok := byUID[a.UID]; !ok {
			uidOrder = append(uidOrder, a.UID)
		}
		byUID[a.UID] = append(byUID[a.UID], a)
		uidFiles[a.UID] = append(uidFiles[a.UID], f)
	}
	var out []*Auth
	for _, uid := range uidOrder {
		accounts := byUID[uid]
		if len(accounts) > 1 {
			// 同 UID 多文件无法判断哪份 RT 更新；全部不加载，避免启动后由
			// 文件名排序随机选中旧票，也避免 signin 连续消费两份 RT。
			log.Printf("WARN: uid %s duplicated across %s — 全部跳过，请清理重复 auth 文件",
				logfmt.Label(uid, accounts[0].Nickname), strings.Join(uidFiles[uid], ", "))
			continue
		}
		a := accounts[0]
		if a.RealmStored() == "" {
			if changed, r := a.BackfillRealm(); changed {
				if err := a.SaveAtomic(); err != nil {
					log.Printf("WARN: auth %s realm backfill save: %v", logfmt.Label(a.UID, a.Nickname), err)
				} else if r == "global" {
					log.Printf("auth %s 存量迁移: 补 realm=global（domain=%s）", logfmt.Label(a.UID, a.Nickname), a.Domain)
				}
			}
		}
		out = append(out, a)
	}
	return out, nil
}
