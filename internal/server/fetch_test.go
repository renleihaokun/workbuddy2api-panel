package server

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
	"github.com/linguo2625469/workbuddy2api-panel/internal/reqlog"
	"github.com/linguo2625469/workbuddy2api-panel/internal/upstream"
	"github.com/linguo2625469/workbuddy2api-panel/internal/usage"
)

const fetchOKBody = `{"url":"https://example.com/a","title":"Example","content":"# Hello","content_type":"text/markdown"}`

type deepSeekErrorBody struct {
	Error struct {
		Message     string  `json:"message"`
		Type        string  `json:"type"`
		Param       *string `json:"param"`
		Code        string  `json:"code"`
		GatewayCode string  `json:"gateway_code"`
	} `json:"error"`
}

func decodeDeepSeekError(t *testing.T, rec *httptest.ResponseRecorder) deepSeekErrorBody {
	t.Helper()
	var body deepSeekErrorBody
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode error body: %v (raw=%s)", err, rec.Body.String())
	}
	return body
}

// TestNormalizeFetchURL 覆盖本地 URL 格式约束：http/https、host、无凭据、长度边界。
func TestNormalizeFetchURL(t *testing.T) {
	base := "https://example.com/"
	valid8192 := base + strings.Repeat("a", 8192-len(base))
	validUnicode8192 := base + strings.Repeat("中", 8192-len(base))
	cases := []struct {
		name    string
		raw     string
		wantErr bool
	}{
		{"valid_http", "http://example.com/a?b=c", false},
		{"valid_https", "https://example.com", false},
		{"trimmed", "  https://example.com/a  ", false},
		{"exact_8192_runes", valid8192, false},
		{"unicode_8192_runes", validUnicode8192, false},
		{"too_long_8193", valid8192 + "a", true},
		{"missing_url", "", true},
		{"relative", "/path", true},
		{"ftp", "ftp://example.com", true},
		{"missing_host", "https:///path", true},
		{"bad_port", "https://example.com:bad", true},
		{"userinfo", "https://user:pass@example.com", true},
		{"username_only", "https://user@example.com", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := normalizeFetchURL(tc.raw)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("normalizeFetchURL(%q) = %q, nil; want error", tc.raw, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("normalizeFetchURL(%q): %v", tc.raw, err)
			}
			if want := strings.TrimSpace(tc.raw); got != want {
				t.Fatalf("normalizeFetchURL(%q) = %q want %q", tc.raw, got, want)
			}
		})
	}
}

// TestFetchDeepSeekSuccessBothPaths 断言两条兼容路径都能抓取并返回 DeepSeek
// Fetch API 的固定形状 {title, content}；上游落点与 WebFetch 头一致。
func TestFetchDeepSeekSuccessBothPaths(t *testing.T) {
	for _, path := range []string{"/v1/tools/fetch", "/v1/fetch"} {
		t.Run(path, func(t *testing.T) {
			var gotPath, gotRawBody, gotWbUID string
			up := newSearchUpstream(t, func(w http.ResponseWriter, r *http.Request) {
				gotPath = r.URL.Path
				gotWbUID = r.Header.Get("X-Wb-Uid")
				b, _ := io.ReadAll(r.Body)
				gotRawBody = string(b)
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(fetchOKBody))
			})
			h := NewHandler(Config{
				Pool:     testPoolWith(&auth.Auth{UID: "u1", AccessToken: "at1", ExpiresAt: 9999999999}),
				Upstream: up,
			})
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{"url":"https://example.com/a"}`))
			h.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("code=%d body=%s", rec.Code, rec.Body)
			}
			if gotPath != "/agenttool/v1/webfetch" {
				t.Fatalf("upstream path=%q", gotPath)
			}
			if gotRawBody != `{"url":"https://example.com/a","format":"markdown","prompt":"","timeout":20,"max_length":100000}` {
				t.Fatalf("upstream body=%s", gotRawBody)
			}
			if gotWbUID != "u1" {
				t.Fatalf("X-Wb-Uid=%q want u1", gotWbUID)
			}
			if rec.Header().Get("X-Request-Id") == "" {
				t.Fatal("missing X-Request-Id")
			}
			var out map[string]any
			if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
				t.Fatal(err)
			}
			if len(out) != 2 || out["title"] != "Example" || out["content"] != "# Hello" {
				t.Fatalf("response=%v want only title/content", out)
			}
		})
	}
}

// TestFetchDeepSeekNoInboundProxyOrClientHeaderLeak 验证抓取端点不会把入站反代头、
// 客户端身份/会话/链路头、网关密钥或客户端伪造 UID 带到上游；上游只能看到账号
// 自己的凭证与网关生成/派生的会话头族。
func TestFetchDeepSeekNoInboundProxyOrClientHeaderLeak(t *testing.T) {
	const (
		accountUID = "account-uid-1"
		accountAT  = "account-access-token"
		gatewayKey = "gateway-api-key"
		sentinel   = "inbound-client-secret"
	)
	var got http.Header
	up := newSearchUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Clone()
		_, _ = w.Write([]byte(fetchOKBody))
	})
	h := NewHandler(Config{
		Pool:     testPoolWith(&auth.Auth{UID: accountUID, AccessToken: accountAT, ExpiresAt: 9999999999}),
		Upstream: up,
		APIKey:   gatewayKey,
	})
	req := httptest.NewRequest(http.MethodPost, "/v1/tools/fetch", strings.NewReader(`{"url":"https://example.com/a"}`))
	req.Header.Set("Authorization", "Bearer "+gatewayKey)
	for k, v := range map[string]string{
		"Forwarded":                 "for=203.0.113.77;proto=https",
		"X-Forwarded-For":           "203.0.113.77",
		"X-Forwarded-Host":          "proxy.internal",
		"X-Forwarded-Proto":         "https",
		"X-Real-IP":                 "203.0.113.77",
		"X-Client-IP":               "203.0.113.77",
		"True-Client-IP":            "203.0.113.77",
		"CF-Connecting-IP":          "203.0.113.77",
		"X-Envoy-External-Address":  "203.0.113.77",
		"Via":                       "1.1 edge-proxy",
		"Proxy-Connection":          "keep-alive",
		"Proxy-Authorization":       "Basic cHJveHk6c2VjcmV0",
		"X-API-Key":                 sentinel,
		"X-User-Id":                 sentinel,
		"X-Wb-Uid":                  sentinel,
		"X-Client-Version":          sentinel,
		"X-Device-Token":            sentinel,
		"X-Refresh-Token":           sentinel,
		"X-Trace-ID":                sentinel,
		"X-Conversation-ID":         sentinel,
		"X-Conversation-Request-ID": sentinel,
		"X-Request-ID":              sentinel,
		"Origin":                    "https://proxy.example",
		"Referer":                   "https://proxy.example/console",
		"Accept-Language":           "fr-FR",
		"User-Agent":                "reverse-proxy-agent/1.0",
		"X-Custom-Client":           sentinel,
	} {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("code=%d body=%s", rec.Code, rec.Body)
	}
	if got == nil {
		t.Fatal("upstream was not called")
	}

	// 反代/边缘代理头不得到达上游。
	for _, k := range []string{
		"Forwarded", "X-Forwarded-For", "X-Forwarded-Host", "X-Forwarded-Proto",
		"X-Real-IP", "X-Client-IP", "True-Client-IP", "CF-Connecting-IP",
		"X-Envoy-External-Address", "Via", "Proxy-Connection", "Proxy-Authorization",
	} {
		if v := got.Get(k); v != "" {
			t.Errorf("upstream received proxy header %s=%q", k, v)
		}
	}
	// 上游鉴权与账号标识只能来自账号，不能来自入站客户端或网关密钥。
	if v := got.Get("Authorization"); v != "Bearer "+accountAT {
		t.Errorf("Authorization=%q want account token", v)
	}
	if v := got.Get("X-User-Id"); v != accountUID {
		t.Errorf("X-User-Id=%q want %q", v, accountUID)
	}
	if v := got.Get("X-Wb-Uid"); v != accountUID {
		t.Errorf("X-Wb-Uid=%q want %q", v, accountUID)
	}
	// 会话/链路头必须由网关生成或加盐派生，不能原样透传入站值。
	for _, k := range []string{"X-Trace-ID", "X-Conversation-ID", "X-Conversation-Request-ID", "X-Request-ID", "X-Root-Request-ID"} {
		if v := got.Get(k); v == "" || v == sentinel {
			t.Errorf("%s=%q want generated/derived non-empty value", k, v)
		}
	}
	// 非官方 WebFetch 头与入站客户端扩展头不得被复制。
	for _, k := range []string{"X-API-Key", "X-Device-Token", "X-Refresh-Token", "X-Custom-Client"} {
		if v := got.Get(k); v != "" {
			t.Errorf("upstream received forbidden header %s=%q", k, v)
		}
	}
	if v := got.Get("Origin"); v == "https://proxy.example" {
		t.Errorf("Origin leaked inbound proxy origin: %q", v)
	}
	if v := got.Get("Referer"); v == "https://proxy.example/console" {
		t.Errorf("Referer leaked inbound proxy referer: %q", v)
	}
	if v := got.Get("Accept-Language"); v == "fr-FR" {
		t.Errorf("Accept-Language leaked inbound value: %q", v)
	}
	if v := got.Get("User-Agent"); strings.Contains(v, "reverse-proxy-agent") {
		t.Errorf("User-Agent leaked inbound value: %q", v)
	}
	if v := got.Get("X-Client-Version"); v == sentinel {
		t.Errorf("X-Client-Version leaked inbound value: %q", v)
	}
	if v := got.Get("X-Domain"); strings.Contains(v, "127.0.0.1") || strings.Contains(strings.ToLower(v), "localhost") {
		t.Errorf("X-Domain leaked local proxy host: %q", v)
	}
}

// TestFetchDeepSeekMissingTitleDefaultsEmpty 断言上游缺 title 时对外仍输出固定形状，
// title 补空串且响应只含 title/content 两个字段。
func TestFetchDeepSeekMissingTitleDefaultsEmpty(t *testing.T) {
	up := newSearchUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"content":"# Body"}`))
	})
	h := NewHandler(Config{
		Pool:     testPoolWith(&auth.Auth{UID: "u1", AccessToken: "at1", ExpiresAt: 9999999999}),
		Upstream: up,
	})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/tools/fetch", strings.NewReader(`{"url":"https://example.com"}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("code=%d body=%s", rec.Code, rec.Body)
	}
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if len(out) != 2 || out["title"] != "" || out["content"] != "# Body" {
		t.Fatalf("response=%v want exactly {title:\"\", content:\"# Body\"}", out)
	}
}

// TestFetchDeepSeekValidation 断言 url 约束与最小兼容参数校验都在本地完成，
// 不消耗账号、不调用上游。
func TestFetchDeepSeekValidation(t *testing.T) {
	h := NewHandler(Config{
		Pool:     testPoolWith(&auth.Auth{UID: "u1", AccessToken: "at1", ExpiresAt: 9999999999}),
		Upstream: upstreamForSearchTests(),
	})
	longURL := "https://example.com/" + strings.Repeat("a", 8192)
	cases := []struct {
		name    string
		body    string
		gateway string
		param   string
	}{
		{"missing_url", `{}`, "invalid_request", "url"},
		{"blank_url", `{"url":"   "}`, "invalid_request", "url"},
		{"bad_scheme", `{"url":"ftp://example.com/a"}`, "invalid_request", "url"},
		{"missing_host", `{"url":"https:///path"}`, "invalid_request", "url"},
		{"userinfo", `{"url":"https://user:pass@example.com/a"}`, "invalid_request", "url"},
		{"too_long", `{"url":"` + longURL + `"}`, "invalid_request", "url"},
		{"prompt", `{"url":"https://example.com","prompt":"extract"}`, "unsupported_parameter", "prompt"},
		{"max_length", `{"url":"https://example.com","max_length":1000}`, "unsupported_parameter", "max_length"},
		{"timeout", `{"url":"https://example.com","timeout":10}`, "unsupported_parameter", "timeout"},
		{"format", `{"url":"https://example.com","format":"html"}`, "unsupported_parameter", "format"},
		{"model_name", `{"url":"https://example.com","model_name":"m"}`, "unsupported_parameter", "model_name"},
		{"prompt_null", `{"url":"https://example.com","prompt":null}`, "unsupported_parameter", "prompt"},
		{"max_length_null", `{"url":"https://example.com","max_length":null}`, "unsupported_parameter", "max_length"},
		{"timeout_null", `{"url":"https://example.com","timeout":null}`, "unsupported_parameter", "timeout"},
		{"format_null", `{"url":"https://example.com","format":null}`, "unsupported_parameter", "format"},
		{"model_name_null", `{"url":"https://example.com","model_name":null}`, "unsupported_parameter", "model_name"},
		{"prompt_wrong_type", `{"url":"https://example.com","prompt":123}`, "unsupported_parameter", "prompt"},
		{"bad_realm", `{"url":"https://example.com","realm":"mars"}`, "invalid_request", "realm"},
		{"malformed_json", `{`, "invalid_request", "body"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/tools/fetch", strings.NewReader(tc.body)))
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("code=%d body=%s", rec.Code, rec.Body)
			}
			e := decodeDeepSeekError(t, rec)
			if e.Error.GatewayCode != tc.gateway {
				t.Errorf("gateway_code=%q want %q", e.Error.GatewayCode, tc.gateway)
			}
			if e.Error.Param == nil || *e.Error.Param != tc.param {
				t.Errorf("param=%v want %q", e.Error.Param, tc.param)
			}
		})
	}
}

func TestFetchDeepSeekBodyLimit(t *testing.T) {
	for _, path := range []string{"/v1/tools/fetch", "/v1/fetch"} {
		t.Run(path, func(t *testing.T) {
			h := newBareHandler()
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(strings.Repeat("x", fetchBodyLimit+1024)))
			h.ServeHTTP(rec, req)
			if rec.Code != http.StatusRequestEntityTooLarge {
				t.Fatalf("code=%d body=%s", rec.Code, rec.Body)
			}
			if e := decodeDeepSeekError(t, rec); e.Error.GatewayCode != "request_too_large" {
				t.Fatalf("gateway_code=%q", e.Error.GatewayCode)
			}
		})
	}
}

func TestFetchDeepSeekAuthErrorEnvelope(t *testing.T) {
	h := NewHandler(Config{
		Pool:     testPoolWith(&auth.Auth{UID: "u1", AccessToken: "at1", ExpiresAt: 9999999999}),
		Upstream: upstreamForSearchTests(),
		APIKey:   "secret",
	})
	for _, path := range []string{"/v1/tools/fetch", "/v1/fetch"} {
		for _, tc := range []struct {
			name  string
			authz string
		}{
			{"missing", ""},
			{"wrong", "Bearer wrong"},
		} {
			t.Run(path+"/"+tc.name, func(t *testing.T) {
				rec := httptest.NewRecorder()
				req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{"url":"https://example.com"}`))
				if tc.authz != "" {
					req.Header.Set("Authorization", tc.authz)
				}
				h.ServeHTTP(rec, req)
				if rec.Code != http.StatusUnauthorized {
					t.Fatalf("code=%d body=%s", rec.Code, rec.Body)
				}
				e := decodeDeepSeekError(t, rec)
				if e.Error.GatewayCode != "invalid_api_key" || e.Error.Param == nil || *e.Error.Param != "api_key" {
					t.Fatalf("error=%+v", e.Error)
				}
			})
		}
	}
}

func TestFetchDeepSeekFallsBackToGlobal(t *testing.T) {
	var cnCalls, globalCalls int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Header.Get("Authorization") {
		case "Bearer at-cn":
			cnCalls++
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"code":500,"msg":"cn down"}`))
		case "Bearer at-global":
			globalCalls++
			_, _ = w.Write([]byte(`{"url":"https://example.com","title":"G","content":"# G"}`))
		default:
			t.Errorf("unexpected auth=%q", r.Header.Get("Authorization"))
			w.WriteHeader(http.StatusUnauthorized)
		}
	}))
	t.Cleanup(srv.Close)
	up := &upstream.Client{HTTP: srv.Client(), ChatBaseCN: srv.URL, ChatBaseGlobal: srv.URL, BillingBaseCN: srv.URL, BillingBaseGlobal: srv.URL, GlobalEnabled: true}
	h := NewHandler(Config{
		Pool: testPoolWith(
			&auth.Auth{UID: "cn1", Domain: "www.codebuddy.cn", AccessToken: "at-cn", ExpiresAt: 9999999999},
			&auth.Auth{UID: "g1", Domain: "www.workbuddy.ai", AccessToken: "at-global", ExpiresAt: 9999999999},
		),
		Upstream: up,
	})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/tools/fetch", strings.NewReader(`{"url":"https://example.com"}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("code=%d body=%s", rec.Code, rec.Body)
	}
	if cnCalls != 1 || globalCalls != 1 {
		t.Fatalf("cnCalls=%d globalCalls=%d want 1/1", cnCalls, globalCalls)
	}
	if !strings.Contains(rec.Body.String(), `"content":"# G"`) {
		t.Fatalf("body=%s", rec.Body)
	}
}

func TestFetchDeepSeekExplicitRealmDisablesFallback(t *testing.T) {
	for _, body := range []string{
		`{"url":"https://example.com","realm":"cn"}`,
		`{"url":"https://example.com","model":"cn:deepseek-v4-flash"}`,
	} {
		t.Run(body, func(t *testing.T) {
			var cnCalls, globalCalls int
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.Header.Get("Authorization") {
				case "Bearer at-cn":
					cnCalls++
					w.WriteHeader(http.StatusServiceUnavailable)
					_, _ = w.Write([]byte(`{"code":500,"msg":"cn down"}`))
				case "Bearer at-global":
					globalCalls++
					_, _ = w.Write([]byte(`{"title":"G","content":"# G"}`))
				default:
					w.WriteHeader(http.StatusUnauthorized)
				}
			}))
			t.Cleanup(srv.Close)
			up := &upstream.Client{HTTP: srv.Client(), ChatBaseCN: srv.URL, ChatBaseGlobal: srv.URL, BillingBaseCN: srv.URL, BillingBaseGlobal: srv.URL, GlobalEnabled: true}
			h := NewHandler(Config{
				Pool: testPoolWith(
					&auth.Auth{UID: "cn1", Domain: "www.codebuddy.cn", AccessToken: "at-cn", ExpiresAt: 9999999999},
					&auth.Auth{UID: "g1", Domain: "www.workbuddy.ai", AccessToken: "at-global", ExpiresAt: 9999999999},
				),
				Upstream: up,
			})
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/tools/fetch", strings.NewReader(body)))
			if rec.Code != http.StatusBadGateway || globalCalls != 0 || cnCalls != 1 {
				t.Fatalf("code=%d cnCalls=%d globalCalls=%d body=%s", rec.Code, cnCalls, globalCalls, rec.Body)
			}
		})
	}
}

func TestFetchDeepSeekExplicitGlobalRealm(t *testing.T) {
	for _, body := range []string{
		`{"url":"https://example.com","realm":"global"}`,
		`{"url":"https://example.com","model":"global:deepseek-v4-flash"}`,
	} {
		t.Run(body, func(t *testing.T) {
			var cnCalls, globalCalls int
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.Header.Get("Authorization") {
				case "Bearer at-cn":
					cnCalls++
					_, _ = w.Write([]byte(`{"title":"CN","content":"# CN"}`))
				case "Bearer at-global":
					globalCalls++
					_, _ = w.Write([]byte(`{"title":"G","content":"# G"}`))
				default:
					w.WriteHeader(http.StatusUnauthorized)
				}
			}))
			t.Cleanup(srv.Close)
			up := &upstream.Client{HTTP: srv.Client(), ChatBaseCN: srv.URL, ChatBaseGlobal: srv.URL, BillingBaseCN: srv.URL, BillingBaseGlobal: srv.URL, GlobalEnabled: true}
			p := testPoolWith(
				&auth.Auth{UID: "cn1", Domain: "www.codebuddy.cn", AccessToken: "at-cn", ExpiresAt: 9999999999},
				&auth.Auth{UID: "g1", Domain: "www.workbuddy.ai", AccessToken: "at-global", ExpiresAt: 9999999999},
			)
			h := NewHandler(Config{Pool: p, Upstream: up})
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/tools/fetch", strings.NewReader(body)))
			if rec.Code != http.StatusOK || cnCalls != 0 || globalCalls != 1 {
				t.Fatalf("code=%d cnCalls=%d globalCalls=%d body=%s", rec.Code, cnCalls, globalCalls, rec.Body)
			}
			if !strings.Contains(rec.Body.String(), `"content":"# G"`) {
				t.Fatalf("body=%s", rec.Body)
			}
		})
	}
}

// TestFetchDeepSeekTargetErrorFallsBackWithoutPenalty 断言 15021/15022 不罚号、
// 不继续轮转同域账号，并在未显式选域时换域重试。
func TestFetchDeepSeekTargetErrorFallsBackWithoutPenalty(t *testing.T) {
	cases := []struct {
		name string
		body string
	}{
		{"15021_policy", `{"code":15021,"msg":"domain rejected by via routing policy"}`},
		{"15022_unreachable", `{"code":15022,"msg":"net::ERR_CONNECTION_REFUSED"}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var cn1Calls, cn2Calls, globalCalls int
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.Header.Get("Authorization") {
				case "Bearer at-cn1":
					cn1Calls++
					w.WriteHeader(http.StatusForbidden)
					_, _ = w.Write([]byte(tc.body))
				case "Bearer at-cn2":
					cn2Calls++
					_, _ = w.Write([]byte(`{"title":"CN2","content":"# CN2"}`))
				case "Bearer at-global":
					globalCalls++
					_, _ = w.Write([]byte(`{"title":"G","content":"# G"}`))
				default:
					w.WriteHeader(http.StatusUnauthorized)
				}
			}))
			t.Cleanup(srv.Close)
			up := &upstream.Client{HTTP: srv.Client(), ChatBaseCN: srv.URL, ChatBaseGlobal: srv.URL, BillingBaseCN: srv.URL, BillingBaseGlobal: srv.URL, GlobalEnabled: true}
			p := testPoolWith(
				&auth.Auth{UID: "cn1", Domain: "www.codebuddy.cn", AccessToken: "at-cn1", ExpiresAt: 9999999999},
				&auth.Auth{UID: "cn2", Domain: "www.codebuddy.cn", AccessToken: "at-cn2", ExpiresAt: 9999999999},
				&auth.Auth{UID: "g1", Domain: "www.workbuddy.ai", AccessToken: "at-global", ExpiresAt: 9999999999},
			)
			h := NewHandler(Config{Pool: p, Upstream: up})
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/tools/fetch", strings.NewReader(`{"url":"https://example.com"}`)))
			if rec.Code != http.StatusOK {
				t.Fatalf("code=%d body=%s", rec.Code, rec.Body)
			}
			if cn1Calls != 1 || cn2Calls != 0 || globalCalls != 1 {
				t.Fatalf("calls cn1=%d cn2=%d global=%d want 1/0/1", cn1Calls, cn2Calls, globalCalls)
			}
			if st, ok := p.Status("cn1"); !ok || st.ConsecutiveFails != 0 || st.ErrTotal != 0 || st.Cooling || st.Disabled {
				t.Fatalf("cn1 penalized on target error: %+v ok=%v", st, ok)
			}
			if st, ok := p.Status("cn2"); !ok || st.ConsecutiveFails != 0 || st.ErrTotal != 0 || st.Cooling || st.Disabled {
				t.Fatalf("cn2 unexpectedly touched: %+v ok=%v", st, ok)
			}
		})
	}
}

func TestFetchDeepSeekTargetErrorExplicitRealmNoFallback(t *testing.T) {
	var cnCalls, globalCalls int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Header.Get("Authorization") {
		case "Bearer at-cn":
			cnCalls++
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"code":15021,"msg":"domain rejected by via routing policy"}`))
		case "Bearer at-global":
			globalCalls++
			_, _ = w.Write([]byte(`{"title":"G","content":"# G"}`))
		default:
			w.WriteHeader(http.StatusUnauthorized)
		}
	}))
	t.Cleanup(srv.Close)
	up := &upstream.Client{HTTP: srv.Client(), ChatBaseCN: srv.URL, ChatBaseGlobal: srv.URL, BillingBaseCN: srv.URL, BillingBaseGlobal: srv.URL, GlobalEnabled: true}
	p := testPoolWith(
		&auth.Auth{UID: "cn1", Domain: "www.codebuddy.cn", AccessToken: "at-cn", ExpiresAt: 9999999999},
		&auth.Auth{UID: "g1", Domain: "www.workbuddy.ai", AccessToken: "at-global", ExpiresAt: 9999999999},
	)
	h := NewHandler(Config{Pool: p, Upstream: up})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/tools/fetch", strings.NewReader(`{"url":"https://example.com","realm":"cn"}`)))
	if rec.Code != http.StatusBadGateway || !strings.Contains(rec.Body.String(), "15021") {
		t.Fatalf("code=%d body=%s", rec.Code, rec.Body)
	}
	if cnCalls != 1 || globalCalls != 0 {
		t.Fatalf("cnCalls=%d globalCalls=%d want 1/0", cnCalls, globalCalls)
	}
	if st, ok := p.Status("cn1"); !ok || st.ConsecutiveFails != 0 || st.ErrTotal != 0 || st.Cooling || st.Disabled {
		t.Fatalf("cn1 penalized on target error: %+v ok=%v", st, ok)
	}
}

func TestFetchDeepSeekInvalidResponseNoPenaltyNoRotation(t *testing.T) {
	calls := 0
	up := newSearchUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		calls++
		_, _ = w.Write([]byte(`{"title":"Example"}`)) // 缺 content
	})
	p := testPoolWith(
		&auth.Auth{UID: "u1", AccessToken: "at1", ExpiresAt: 9999999999},
		&auth.Auth{UID: "u2", AccessToken: "at2", ExpiresAt: 9999999999},
	)
	h := NewHandler(Config{Pool: p, Upstream: up})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/tools/fetch", strings.NewReader(`{"url":"https://example.com"}`)))
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("code=%d body=%s", rec.Code, rec.Body)
	}
	if e := decodeDeepSeekError(t, rec); e.Error.GatewayCode != "upstream_error" {
		t.Fatalf("gateway_code=%q", e.Error.GatewayCode)
	}
	if calls != 1 {
		t.Fatalf("invalid response rotated upstream calls=%d want 1", calls)
	}
	for _, uid := range []string{"u1", "u2"} {
		if st, ok := p.Status(uid); !ok || st.ConsecutiveFails != 0 || st.ErrTotal != 0 || st.Cooling || st.Disabled {
			t.Fatalf("%s penalized on invalid response: %+v ok=%v", uid, st, ok)
		}
	}
}

func TestFetchDeepSeekRateLimitAndRetryAfter(t *testing.T) {
	up := newSearchUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "17")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"code":429,"msg":"rate limit exceeded"}`))
	})
	p := testPoolWith(&auth.Auth{UID: "u1", AccessToken: "at1", ExpiresAt: 9999999999})
	h := NewHandler(Config{Pool: p, Upstream: up})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/tools/fetch", strings.NewReader(`{"url":"https://example.com"}`)))
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("code=%d body=%s", rec.Code, rec.Body)
	}
	if got := rec.Header().Get("Retry-After"); got != "17" {
		t.Fatalf("Retry-After=%q want 17", got)
	}
	if e := decodeDeepSeekError(t, rec); e.Error.GatewayCode != "rate_limit_exceeded" {
		t.Fatalf("gateway_code=%q", e.Error.GatewayCode)
	}
	if st, _ := p.Status("u1"); !st.Cooling {
		t.Fatalf("429 account should be cooled: %+v", st)
	}
}

func TestFetchDeepSeekRateLimitRotates(t *testing.T) {
	calls := 0
	up := newSearchUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		calls++
		if calls == 1 {
			w.Header().Set("Retry-After", "17")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"code":429,"msg":"rate limit exceeded"}`))
			return
		}
		_, _ = w.Write([]byte(fetchOKBody))
	})
	p := testPoolWith(
		&auth.Auth{UID: "u1", AccessToken: "at1", ExpiresAt: 9999999999},
		&auth.Auth{UID: "u2", AccessToken: "at2", ExpiresAt: 9999999999},
	)
	h := NewHandler(Config{Pool: p, Upstream: up})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/tools/fetch", strings.NewReader(`{"url":"https://example.com"}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("code=%d body=%s", rec.Code, rec.Body)
	}
	if calls != 2 {
		t.Fatalf("calls=%d want 2 (rotate on 429)", calls)
	}
	if st, _ := p.Status("u1"); !st.Cooling {
		t.Fatalf("429 account should be cooled: %+v", st)
	}
	if st, _ := p.Status("u2"); st.Cooling {
		t.Fatalf("second account should remain healthy after success: %+v", st)
	}
}

func TestFetchDeepSeekServerErrorRotates(t *testing.T) {
	calls := 0
	up := newSearchUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		calls++
		if calls == 1 {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"code":500,"msg":"internal error"}`))
			return
		}
		_, _ = w.Write([]byte(`{"title":"OK","content":"# OK"}`))
	})
	p := testPoolWith(
		&auth.Auth{UID: "u1", AccessToken: "at1", ExpiresAt: 9999999999},
		&auth.Auth{UID: "u2", AccessToken: "at2", ExpiresAt: 9999999999},
	)
	h := NewHandler(Config{Pool: p, Upstream: up})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/tools/fetch", strings.NewReader(`{"url":"https://example.com"}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("code=%d body=%s", rec.Code, rec.Body)
	}
	if calls != 2 {
		t.Fatalf("calls=%d want 2 (rotate on 5xx)", calls)
	}
}

func TestFetchDeepSeekTimeoutReturns504(t *testing.T) {
	p := testPoolWith(&auth.Auth{UID: "u1", AccessToken: "at1", ExpiresAt: 9999999999})
	up := &upstream.Client{
		HTTP: &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			return nil, context.DeadlineExceeded
		})},
		ChatBaseCN: "https://fake.example",
	}
	h := NewHandler(Config{Pool: p, Upstream: up})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/tools/fetch", strings.NewReader(`{"url":"https://example.com"}`)))
	if rec.Code != http.StatusGatewayTimeout {
		t.Fatalf("code=%d body=%s", rec.Code, rec.Body)
	}
	if e := decodeDeepSeekError(t, rec); e.Error.GatewayCode != "upstream_timeout" {
		t.Fatalf("gateway_code=%q", e.Error.GatewayCode)
	}
	if st, ok := p.Status("u1"); !ok || st.ConsecutiveFails != 0 || st.ErrTotal != 0 || st.Cooling || st.Disabled {
		t.Fatalf("timeout penalized account: %+v ok=%v", st, ok)
	}
}
func TestFetchDeepSeekTimeoutStopsRotation(t *testing.T) {
	calls := 0
	up := &upstream.Client{
		HTTP: &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			calls++
			return nil, context.DeadlineExceeded
		})},
		ChatBaseCN:     "https://fake.example",
		ChatBaseGlobal: "https://fake.example",
		GlobalEnabled:  true,
	}
	p := testPoolWith(
		&auth.Auth{UID: "cn1", Domain: "www.codebuddy.cn", AccessToken: "at-cn1", ExpiresAt: 9999999999},
		&auth.Auth{UID: "cn2", Domain: "www.codebuddy.cn", AccessToken: "at-cn2", ExpiresAt: 9999999999},
		&auth.Auth{UID: "g1", Domain: "www.workbuddy.ai", AccessToken: "at-global", ExpiresAt: 9999999999},
	)
	h := NewHandler(Config{Pool: p, Upstream: up})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/tools/fetch", strings.NewReader(`{"url":"https://example.com"}`)))
	if rec.Code != http.StatusGatewayTimeout {
		t.Fatalf("code=%d body=%s", rec.Code, rec.Body)
	}
	if e := decodeDeepSeekError(t, rec); e.Error.GatewayCode != "upstream_timeout" {
		t.Fatalf("gateway_code=%q", e.Error.GatewayCode)
	}
	if calls != 1 {
		t.Fatalf("calls=%d want 1 (timeout must stop same-domain and cross-domain rotation)", calls)
	}
	for _, uid := range []string{"cn1", "cn2", "g1"} {
		if st, ok := p.Status(uid); !ok || st.ConsecutiveFails != 0 || st.ErrTotal != 0 || st.Cooling || st.Disabled {
			t.Fatalf("%s penalized on timeout: %+v ok=%v", uid, st, ok)
		}
	}
}

func TestFetchDeepSeekRefreshTimeoutStopsWithoutPenalty(t *testing.T) {
	calls := 0
	up := &upstream.Client{
		HTTP: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			calls++
			if !strings.HasSuffix(r.URL.Path, "/v2/plugin/auth/token/refresh") {
				t.Errorf("unexpected upstream path %q (refresh timeout must stop before WebFetch)", r.URL.Path)
			}
			return nil, context.DeadlineExceeded
		})},
		ChatBaseCN: "https://fake.example",
	}
	p := testPoolWith(&auth.Auth{
		UID:          "u1",
		AccessToken:  "at1",
		RefreshToken: "rt1",
		ExpiresAt:    time.Now().Add(time.Minute).Unix(),
	})
	h := NewHandler(Config{Pool: p, Upstream: up})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/tools/fetch", strings.NewReader(`{"url":"https://example.com"}`)))
	if rec.Code != http.StatusGatewayTimeout {
		t.Fatalf("code=%d body=%s", rec.Code, rec.Body)
	}
	if e := decodeDeepSeekError(t, rec); e.Error.GatewayCode != "upstream_timeout" {
		t.Fatalf("gateway_code=%q", e.Error.GatewayCode)
	}
	if calls != 1 {
		t.Fatalf("calls=%d want 1 refresh attempt and no WebFetch", calls)
	}
	if st, ok := p.Status("u1"); !ok || st.ConsecutiveFails != 0 || st.ErrTotal != 0 || st.Cooling || st.Disabled {
		t.Fatalf("u1 penalized on refresh timeout: %+v ok=%v", st, ok)
	}
}

func TestFetchDeepSeekClientCancelDoesNotPenalizeAccount(t *testing.T) {
	p := testPoolWith(&auth.Auth{UID: "u1", AccessToken: "at1", ExpiresAt: 9999999999})
	up := &upstream.Client{
		HTTP: &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			return nil, context.Canceled
		})},
		ChatBaseCN: "https://fake.example",
	}
	h := NewHandler(Config{Pool: p, Upstream: up})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/v1/tools/fetch", strings.NewReader(`{"url":"https://example.com"}`)).WithContext(ctx)
	h.ServeHTTP(rec, req)
	if st, ok := p.Status("u1"); !ok || st.ConsecutiveFails != 0 || st.ErrTotal != 0 || st.Cooling || st.Disabled {
		t.Fatalf("client cancel penalized account: %+v ok=%v", st, ok)
	}
}

func TestFetchDeepSeekRequestLogPathAndLabel(t *testing.T) {
	up := newSearchUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(fetchOKBody))
	})
	reqLog := reqlog.New(reqlog.Config{})
	h := NewHandler(Config{
		Pool:       testPoolWith(&auth.Auth{UID: "u1", AccessToken: "at1", ExpiresAt: 9999999999}),
		Upstream:   up,
		RequestLog: reqLog,
	})
	for _, path := range []string{"/v1/tools/fetch", "/v1/fetch"} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{"url":"https://example.com/a"}`)))
		if rec.Code != http.StatusOK {
			t.Fatalf("%s code=%d body=%s", path, rec.Code, rec.Body)
		}
	}
	s := reqLog.Snapshot()
	if s.Completed != 2 || s.Succeeded != 2 || s.Failed != 0 {
		t.Fatalf("metrics completed=%d succeeded=%d failed=%d want 2/2/0", s.Completed, s.Succeeded, s.Failed)
	}
	if len(s.Recent) != 2 {
		t.Fatalf("recent=%d want 2", len(s.Recent))
	}
	paths := map[string]bool{}
	for _, e := range s.Recent {
		paths[e.Path] = true
		if e.Model != fetchToolLabel {
			t.Errorf("path=%s model=%q want %q", e.Path, e.Model, fetchToolLabel)
		}
		if e.Account == "" {
			t.Errorf("path=%s missing account label", e.Path)
		}
	}
	if !paths["/v1/tools/fetch"] || !paths["/v1/fetch"] {
		t.Fatalf("recorded paths=%v", paths)
	}
}

func TestFetchDeepSeekDoesNotPolluteSearchUsage(t *testing.T) {
	up := newSearchUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(fetchOKBody))
	})
	us := usage.New("")
	h := NewHandler(Config{
		Pool:     testPoolWith(&auth.Auth{UID: "u1", AccessToken: "at1", ExpiresAt: 9999999999}),
		Upstream: up,
		Usage:    us,
	})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/tools/fetch", strings.NewReader(`{"url":"https://example.com/a"}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("code=%d body=%s", rec.Code, rec.Body)
	}
	if got := us.Snapshot(24, nil).Search; got.Requests != 0 || got.Errors != 0 {
		t.Fatalf("fetch polluted search usage: %+v", got)
	}
}
