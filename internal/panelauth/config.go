// Package panelauth 控制台登录的密码哈希、会话与防爆破原语。
//
// 与网关 api_key 完全分离：api_key 只负责 /v1/* 与 /status；控制台用独立
// 密码 + 服务端会话。这样轮换 API key 不会把控制台踢下线，持有 API key 的
// 客户端也不能借它改配置、删账号。
package panelauth

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
	"time"
)

// Mode 控制台鉴权模式。
type Mode string

const (
	// ModeLegacyAPIKey 旧版兼容：控制台仍接受 api_key（Bearer 或登录时输入）。
	// 只作为迁移窗口/逃生门，不能作为长期形态。
	ModeLegacyAPIKey Mode = "legacy_api_key"
	// ModePassword 独立控制台密码 + 会话 Cookie；不再接受 api_key。
	ModePassword Mode = "password"
	// ModeNone 显式关闭控制台鉴权（只适合完全隔离的本机环境）。
	ModeNone Mode = "none"
)

// 默认值：控制台会话绝对 30 天（720h）、默认关闭空闲踢出；登录失败 5 次锁 15 分钟。
const (
	DefaultSessionTTL                   = 30 * 24 * time.Hour
	DefaultSessionIdle    time.Duration = 0
	DefaultLoginMaxFails                = 5
	DefaultLoginLockout                 = 15 * time.Minute
	MaxLoginMaxFails                    = 20
	MinSessionTTL                       = time.Minute
	minSessionTTL                       = MinSessionTTL
	minLoginLockout                     = time.Minute
	CookieSecureAuto                    = "auto"
	CookieSecureAlways                  = "true"
	CookieSecureNever                   = "false"
	defaultSessionBacklog               = 128
)

// Config 控制台鉴权运行期配置（已解析成 duration）。
type Config struct {
	Mode          Mode
	PasswordHash  string
	SessionTTL    time.Duration
	SessionIdle   time.Duration
	CookieSecure  string
	LoginMaxFails int
	LoginLockout  time.Duration
}

// ParseMode 解析显式配置的模式；空串表示“按 api_key 自动推导”。
func ParseMode(s string) (Mode, error) {
	switch Mode(strings.TrimSpace(s)) {
	case "":
		return "", nil
	case ModeLegacyAPIKey:
		return ModeLegacyAPIKey, nil
	case ModePassword:
		return ModePassword, nil
	case ModeNone:
		return ModeNone, nil
	default:
		return "", fmt.Errorf("panel.auth.mode: %q 不是合法值（空 / legacy_api_key / password / none）", s)
	}
}

// ResolveMode 把“空模式”按旧配置推导：有 api_key 就沿用旧行为，否则不鉴权。
// 显式值原样返回；非法值返回空串（调用方必须按配置错误处理，不能 fail-open 成 none）。
func ResolveMode(configured string, apiKey string) Mode {
	m, err := ParseMode(configured)
	if err != nil {
		return ""
	}
	if m != "" {
		return m
	}
	if apiKey != "" {
		return ModeLegacyAPIKey
	}
	return ModeNone
}

// NormalizeConfig 补齐默认值并做无害钳制；非法枚举/格式仍由 Validate 报错。
func NormalizeConfig(c Config) Config {
	if c.SessionTTL <= 0 {
		c.SessionTTL = DefaultSessionTTL
	}
	if c.SessionIdle < 0 {
		c.SessionIdle = DefaultSessionIdle
	}
	if c.SessionIdle > c.SessionTTL {
		c.SessionIdle = c.SessionTTL
	}
	if c.SessionTTL < minSessionTTL {
		c.SessionTTL = minSessionTTL
	}
	if c.LoginMaxFails <= 0 {
		c.LoginMaxFails = DefaultLoginMaxFails
	}
	if c.LoginMaxFails > MaxLoginMaxFails {
		c.LoginMaxFails = MaxLoginMaxFails
	}
	if c.LoginLockout <= 0 {
		c.LoginLockout = DefaultLoginLockout
	}
	if c.LoginLockout < minLoginLockout {
		c.LoginLockout = minLoginLockout
	}
	if c.CookieSecure == "" {
		c.CookieSecure = CookieSecureAuto
	}
	return c
}

// Validate 校验模式、Cookie 策略与已配置的密码哈希格式。
//
// 注意：mode=password 且 PasswordHash 为空不在这里报错——那表示“控制台尚未
// 配置密码，应锁定并提示恢复方式”，不能因此让整个网关启动失败。
func (c Config) Validate() error {
	switch c.Mode {
	case ModeLegacyAPIKey, ModePassword, ModeNone:
	default:
		return fmt.Errorf("panel.auth.mode: %q 不是合法值", c.Mode)
	}
	switch c.CookieSecure {
	case "", CookieSecureAuto, CookieSecureAlways, CookieSecureNever:
	default:
		return fmt.Errorf("panel.auth.cookie_secure: %q 不是合法值（auto / true / false）", c.CookieSecure)
	}
	if c.SessionTTL < minSessionTTL {
		return fmt.Errorf("panel.auth.session_ttl: 不能小于 %s", minSessionTTL)
	}
	if c.SessionIdle < 0 {
		return fmt.Errorf("panel.auth.session_idle: 不能为负时长")
	}
	if c.LoginLockout < minLoginLockout {
		return fmt.Errorf("panel.auth.login_lockout: 不能小于 %s", minLoginLockout)
	}
	if c.LoginMaxFails <= 0 || c.LoginMaxFails > MaxLoginMaxFails {
		return fmt.Errorf("panel.auth.login_max_fails: 必须在 1-%d 之间", MaxLoginMaxFails)
	}
	if c.PasswordHash != "" {
		if err := ValidateHash(c.PasswordHash); err != nil {
			return fmt.Errorf("panel.auth.password_hash: %w", err)
		}
	}
	return nil
}

// CredentialID 派生“当前控制台凭据”的摘要。
//
// 会话会记住签发时的 CredentialID；改密码、切模式或 legacy 模式下改 api_key
// 都会让它变化，从而一次性清空所有旧会话。使用 SHA-256 即可：输入本身是
// 高熵密钥或已经过 PBKDF2 的哈希，不需要再做慢哈希。
func CredentialID(mode Mode, passwordHash, apiKey string) string {
	h := sha256.New()
	h.Write([]byte(mode))
	h.Write([]byte{0})
	h.Write([]byte(passwordHash))
	h.Write([]byte{0})
	if mode == ModeLegacyAPIKey {
		h.Write([]byte(apiKey))
	}
	return hex.EncodeToString(h.Sum(nil))
}
