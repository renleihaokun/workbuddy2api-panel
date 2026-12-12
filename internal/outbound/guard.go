// Package outbound 是所有上游 HTTP 请求的安全边界。
//
// 这里的约束不是“尽量少发代理头”，而是“任何入站反代信息都不得进入上游”：
// 即使某条新路径误把 X-Forwarded-* / X-Real-IP 等头带进了请求，GuardTransport
// 也会在真正发出前统一剥掉。官方客户端需要的 X-Client-Version / X-Trace-ID /
// X-Conversation-* / X-B3-* 等头不在此列。
package outbound

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"strings"
)

// proxyHeaderPrefixes 是常见的反代 / CDN / 边缘代理头族。按前缀删除，
// 避免上游新增 X-Forwarded-* 变体后再次漏出。
var proxyHeaderPrefixes = []string{
	"x-forwarded-",
	"x-proxy-",
	"x-envoy-",
	"x-haproxy-",
	"x-amzn-",
	"x-azure-",
	"x-original-",
	"x-originating-",
	"x-cdn-",
	"x-edge-",
	"x-akamai-",
	"cf-",
	"cdn-",
	"akamai-",
}

// proxyHeaderExact 是不带统一前缀、但语义上属于反代或边缘层的头。
// 不包含 X-Client-Version / X-Client-Platform / X-Client-Product：它们是
// 官方客户端身份头，必须保留。
var proxyHeaderExact = map[string]struct{}{
	"forwarded":                {},
	"via":                      {},
	"x-real-ip":                {},
	"x-client-ip":              {},
	"true-client-ip":           {},
	"cf-connecting-ip":         {},
	"fastly-client-ip":         {},
	"x-cluster-client-ip":      {},
	"x-original-forwarded-for": {},
	"x-original-url":           {},
	"x-rewrite-url":            {},
	"proxy-connection":         {},
	"proxy-authorization":      {},
	"proxy-authenticate":       {},
	"x-request-start":          {},
	"x-queue-start":            {},
	"x-served-by":              {},
	"x-cache":                  {},
	"x-cache-hits":             {},
	"x-timer":                  {},
	"x-varnish":                {},
	"x-backend":                {},
	"cf-ray":                   {},
	"cf-ipcountry":             {},
	"cf-visitor":               {},
	"cdn-loop":                 {},
	"x-true-client-ip":         {},
	"x-akamai-true-client-ip":  {},
	"x-cloud-trace-context":    {},
}

// StripProxyHeaders 删除 h 中所有反代/边缘代理头，返回删除的数量。
// 只读值不记录，避免把代理链或客户端 IP 写进日志。
func StripProxyHeaders(h http.Header) int {
	if h == nil {
		return 0
	}
	removed := 0
	for key := range h {
		lower := strings.ToLower(strings.TrimSpace(key))
		if lower == "" {
			continue
		}
		if _, ok := proxyHeaderExact[lower]; ok || hasProxyPrefix(lower) {
			delete(h, key)
			removed++
		}
	}
	return removed
}

func hasProxyPrefix(lower string) bool {
	for _, prefix := range proxyHeaderPrefixes {
		if strings.HasPrefix(lower, prefix) {
			return true
		}
	}
	return false
}

// GuardTransport 在每次 RoundTrip 前复制请求头并剥离反代头。
// 复制而不是原地修改，避免调用方复用一个 Request 时看到被意外改写的 Header。
type GuardTransport struct {
	Next http.RoundTripper
}

// NewGuardTransport 包装 next；nil 时使用 http.DefaultTransport。
func NewGuardTransport(next http.RoundTripper) *GuardTransport {
	if next == nil {
		next = http.DefaultTransport
	}
	return &GuardTransport{Next: next}
}

// Base 返回被包装的 Transport，供 DNS 拨号器等基础设施更新底层连接参数。
func (t *GuardTransport) Base() http.RoundTripper {
	if t == nil {
		return nil
	}
	return t.Next
}

// RoundTrip 实现 http.RoundTripper。
func (t *GuardTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req == nil {
		return nil, http.ErrNotSupported
	}
	ctx := req.Context()
	if ctx == nil {
		ctx = context.Background()
	}
	clone := req.Clone(ctx)
	clone.Header = req.Header.Clone()
	StripProxyHeaders(clone.Header)
	next := http.DefaultTransport
	if t != nil && t.Next != nil {
		next = t.Next
	}
	return next.RoundTrip(clone)
}

// CloseIdleConnections 透传到底层 Transport，保持失败清池能力。
func (t *GuardTransport) CloseIdleConnections() {
	if t == nil || t.Next == nil {
		return
	}
	if ci, ok := t.Next.(interface{ CloseIdleConnections() }); ok {
		ci.CloseIdleConnections()
	}
}

// CheckRedirect 是带凭证出站请求的安全重定向策略：只允许 HTTPS 同源，或
// 官方域名族之间的跳转，并限制次数。第三方/本机/明文跳转一律终止；否则 Go
// 默认会复制 X-Refresh-Token、X-Device-Token、X-Userinfo、X-Conversation-*
// 等自定义身份头到新目标。
func CheckRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= 5 {
		return fmt.Errorf("stopped after 5 redirects")
	}
	if len(via) == 0 {
		return nil
	}
	prev := via[len(via)-1]
	if prev == nil || prev.URL == nil || req == nil || req.URL == nil {
		return http.ErrUseLastResponse
	}
	if prev.URL.Scheme != req.URL.Scheme || req.URL.Scheme != "https" {
		return http.ErrUseLastResponse
	}
	if prev.URL.Host != req.URL.Host && !(officialRedirectHost(prev.URL.Host) && officialRedirectHost(req.URL.Host)) {
		return http.ErrUseLastResponse
	}
	return nil
}

func officialRedirectHost(hostport string) bool {
	host := strings.ToLower(strings.TrimSuffix(hostport, "."))
	if h, _, err := net.SplitHostPort(hostport); err == nil {
		host = strings.ToLower(h)
	}
	if host == "localhost" || net.ParseIP(host) != nil {
		return false
	}
	for _, suffix := range []string{"workbuddy.cn", "workbuddy.ai", "codebuddy.cn", "codebuddy.ai", "tencent.com"} {
		if host == suffix || strings.HasSuffix(host, "."+suffix) {
			return true
		}
	}
	return false
}
