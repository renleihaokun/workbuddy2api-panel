// Package httpauth 网关与面板共用的常量时间密钥比较原语。
//
// 单独成包的原因：server（/v1/*、/status）与 panel（legacy_api_key 登录、
// 当前凭据复核）都需要"字符串比较不泄露计时信息"。统一到这里后，口径只有
// 一份，且天然常量时间比较；password 模式的控制台主路径走会话，不再用它。
package httpauth

import (
	"crypto/sha256"
	"crypto/subtle"
	"net/http"
	"strings"
)

// bearerPrefix 认证方案前缀（大小写敏感，与 HTTP 规范及既有实现一致）。
const bearerPrefix = "Bearer "

// ExtractBearer 从 Authorization 请求头提取 Bearer 令牌（大小写敏感前缀）。
// 空令牌或非 Bearer 前缀一律返回 false。
func ExtractBearer(r *http.Request) (string, bool) {
	if r == nil {
		return "", false
	}
	authz := r.Header.Get("Authorization")
	if !strings.HasPrefix(authz, bearerPrefix) {
		return "", false
	}
	tok := authz[len(bearerPrefix):]
	if tok == "" {
		return "", false
	}
	return tok, true
}

// ExtractAPIKey 提取 Anthropic 风格 x-api-key；没有时回落到 Bearer。
// Anthropic 客户端通常只发 x-api-key，搜索端点需要与官方协议兼容；
// 其他端点仍使用 ExtractBearer，不扩大认证头的适用范围。
func ExtractAPIKey(r *http.Request) (string, bool) {
	if r != nil {
		if tok := strings.TrimSpace(r.Header.Get("x-api-key")); tok != "" {
			return tok, true
		}
	}
	return ExtractBearer(r)
}

// VerifyBearer 校验请求头是否携带正确的 Bearer 密钥。
//
// key 为空表示"未启用鉴权"，恒返回 true（调用方据此放行）。
// 比较用 SHA-256 摘要 + subtle.ConstantTimeCompare：
//   - 常量时间，不因前缀匹配长度而泄露信息；
//   - 先摘要再比较，长度差异被吸收进摘要（不会因长度不同提前返回）；
//   - 摘要本身不可逆，即便有侧信道也拿不到密钥原文。
func VerifyBearer(r *http.Request, key string) bool {
	if key == "" {
		return true
	}
	tok, ok := ExtractBearer(r)
	if !ok {
		// 缺头/方案不对：仍走一次摘要比较，保持耗时形状一致。
		_ = VerifySecret("", key)
		return false
	}
	return VerifySecret(tok, key)
}

// VerifySecret 常量时间比较“用户提供的秘密”和“期望密钥”。
//
// 与 VerifyBearer 共用同一套 SHA-256 摘要 + subtle.ConstantTimeCompare：
// 面板 legacy 登录、改密码时复核当前 api_key 都走这里，避免另写一份容易漂移的
// 字符串比较。key 为空时恒返回 false（legacy 登录不允许空 key 通过）。
func VerifySecret(provided, key string) bool {
	if key == "" {
		return false
	}
	return subtle.ConstantTimeCompare(digest(provided), digest(key)) == 1
}

// digest 返回 s 的 SHA-256（定长 32 字节，供常量时间比较）。
func digest(s string) []byte {
	sum := sha256.Sum256([]byte(s))
	return sum[:]
}
