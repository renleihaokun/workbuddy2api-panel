package upstream

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
)

// TestWebFetchRequestShape 断言抓取出站请求与官方 WebFetch 契约一致：路径
// /agenttool/v1/webfetch、精确请求体字段顺序，以及 WebFetch 特有的 X-Wb-Uid。
func TestWebFetchRequestShape(t *testing.T) {
	var gotPath, gotRawBody string
	var got http.Header
	c := searchTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		got = r.Header.Clone()
		raw, _ := io.ReadAll(r.Body)
		gotRawBody = string(raw)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"url":"https://example.com/a","title":"Example","content":"# Hello","content_type":"text/markdown"}`))
	})
	a := &auth.Auth{AccessToken: "at", UID: "u1"}
	out, err := c.WebFetch(context.Background(), a, "  https://example.com/a  ", ChatMeta{})
	if err != nil {
		t.Fatalf("web fetch: %v", err)
	}
	if gotPath != "/agenttool/v1/webfetch" {
		t.Errorf("path=%q want /agenttool/v1/webfetch", gotPath)
	}
	wantBody := `{"url":"https://example.com/a","format":"markdown","prompt":"","timeout":20,"max_length":100000}`
	if gotRawBody != wantBody {
		t.Errorf("body=%s\nwant=%s", gotRawBody, wantBody)
	}
	if out.URL != "https://example.com/a" || out.Title != "Example" || out.Content != "# Hello" || out.ContentType != "text/markdown" {
		t.Errorf("outcome=%+v", out)
	}
	for h, want := range map[string]string{
		"Accept":           "application/json",
		"Content-Type":     "application/json;charset=UTF-8",
		"Authorization":    "Bearer at",
		"X-User-Id":        "u1",
		"X-Wb-Uid":         "u1",
		"X-Agent-Intent":   "craft",
		"X-Agent-Runtime":  "other",
		"X-Requested-With": "XMLHttpRequest",
	} {
		if got := got.Get(h); got != want {
			t.Errorf("%s = %q, want %q", h, got, want)
		}
	}
	if got.Get("X-Conversation-Request-ID") == "" {
		t.Error("X-Conversation-Request-ID must be set")
	}
	if got.Get("X-Request-ID") == "" || got.Get("X-Conversation-Message-ID") != got.Get("X-Request-ID") {
		t.Error("X-Request-ID 必须与 X-Conversation-Message-ID 同值")
	}
}

// TestWebFetchBusinessErrorIsTyped 断言 2xx + code!=0 按 *Error 返回，保留
// 业务码与 Raw，而不是把错误当成功空结果。
func TestWebFetchBusinessErrorIsTyped(t *testing.T) {
	c := searchTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "9")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"code":15013,"msg":"url is required","requestId":"req-fetch-1"}`))
	})
	_, err := c.WebFetch(context.Background(), &auth.Auth{AccessToken: "at", UID: "u1"}, "https://example.com", ChatMeta{})
	var ue *Error
	if !errors.As(err, &ue) {
		t.Fatalf("err=%v want *Error", err)
	}
	if ue.Kind != ErrClient || ue.Code != 15013 {
		t.Errorf("kind=%v code=%d want ErrClient/15013", ue.Kind, ue.Code)
	}
	if ue.RetryAfter != 9*time.Second {
		t.Errorf("RetryAfter=%v want 9s", ue.RetryAfter)
	}
	if !strings.Contains(ue.Raw, "req-fetch-1") || !strings.Contains(ue.Msg, "15013") {
		t.Errorf("error lost upstream detail: %+v", ue)
	}
}

// TestWebFetchTargetCodes 断言 15021/15022 无论 HTTP 200 还是 4xx 都归
// ErrFetchTarget（目标域级失败，不罚账号、同域不轮转）。
func TestWebFetchTargetCodes(t *testing.T) {
	cases := []struct {
		name   string
		status int
		body   string
		code   int
	}{
		{"policy_403", http.StatusForbidden, `{"code":15021,"msg":"domain rejected by via routing policy"}`, 15021},
		{"unreachable_200", http.StatusOK, `{"code":15022,"msg":"net::ERR_CONNECTION_REFUSED"}`, 15022},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := searchTestClient(t, func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			})
			_, err := c.WebFetch(context.Background(), &auth.Auth{AccessToken: "at", UID: "u1"}, "https://example.com", ChatMeta{})
			var ue *Error
			if !errors.As(err, &ue) {
				t.Fatalf("err=%v want *Error", err)
			}
			if ue.Kind != ErrFetchTarget || ue.Code != tc.code {
				t.Fatalf("kind=%v code=%d want ErrFetchTarget/%d", ue.Kind, ue.Code, tc.code)
			}
			if !strings.Contains(ue.Raw, "150") {
				t.Errorf("raw=%q want upstream body", ue.Raw)
			}
		})
	}
}

// TestWebFetchInvalidResponse 断言上游 2xx 但正文不可用时返回
// ErrInvalidFetchResponse，供 handler 直接 502 且不罚号。
func TestWebFetchInvalidResponse(t *testing.T) {
	cases := []struct {
		name string
		body string
	}{
		{"malformed_json", `{"url":"https://example.com","content":`},
		{"missing_content", `{"url":"https://example.com","title":"Example"}`},
		{"null_content", `{"url":"https://example.com","content":null}`},
		{"empty_content", `{"url":"https://example.com","content":""}`},
		{"whitespace_content", `{"url":"https://example.com","content":"  \n\t "}`},
		{"non_string_content", `{"url":"https://example.com","content":123}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := searchTestClient(t, func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write([]byte(tc.body))
			})
			_, err := c.WebFetch(context.Background(), &auth.Auth{AccessToken: "at", UID: "u1"}, "https://example.com", ChatMeta{})
			if !errors.Is(err, ErrInvalidFetchResponse) {
				t.Fatalf("err=%v want ErrInvalidFetchResponse", err)
			}
		})
	}
}

// TestWebFetchHTTPErrorClassifiedAndRetryAfter 断言 HTTP 错误分类与 Retry-After
// 解析和搜索同口径。
func TestWebFetchHTTPErrorClassifiedAndRetryAfter(t *testing.T) {
	c := searchTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "17")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"code":6004,"msg":"model rate limit"}`))
	})
	_, err := c.WebFetch(context.Background(), &auth.Auth{AccessToken: "at", UID: "u1"}, "https://example.com", ChatMeta{})
	var ue *Error
	if !errors.As(err, &ue) {
		t.Fatalf("err=%v want *Error", err)
	}
	if ue.Kind != ErrSoftRate || ue.Status != http.StatusTooManyRequests || ue.RetryAfter != 17*time.Second {
		t.Fatalf("error=%+v want ErrSoftRate/429/17s", ue)
	}
}

func TestWebFetchEmptyURLRejectedLocally(t *testing.T) {
	calls := 0
	c := searchTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		calls++
		_, _ = w.Write([]byte(`{"content":"ok"}`))
	})
	_, err := c.WebFetch(context.Background(), &auth.Auth{AccessToken: "at", UID: "u1"}, "   ", ChatMeta{})
	var ue *Error
	if !errors.As(err, &ue) || ue.Kind != ErrClient || ue.Status != http.StatusBadRequest {
		t.Fatalf("err=%v want ErrClient/400", err)
	}
	if calls != 0 {
		t.Fatalf("empty URL reached upstream %d times", calls)
	}
}

// 确认 fetch 解析只取需要的字段，忽略上游附带的 context 等扩展。
func TestWebFetchIgnoresExtraResponseFields(t *testing.T) {
	c := searchTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"url":"https://example.com","title":"T","content":"# C","content_type":"text/markdown","context":{"postprocess_context":{"extract_applied":true}}}`))
	})
	out, err := c.WebFetch(context.Background(), &auth.Auth{AccessToken: "at", UID: "u1"}, "https://example.com", ChatMeta{})
	if err != nil {
		t.Fatalf("fetch: %v", err)
	}
	if out.Title != "T" || out.Content != "# C" {
		t.Fatalf("out=%+v", out)
	}
	raw, _ := json.Marshal(out)
	if strings.Contains(string(raw), "postprocess") {
		t.Fatalf("outcome leaked extra fields: %s", raw)
	}
}

// TestWebFetchHeadersOmitEmptyUID 断言 UID 为空时不发送 WebFetch 专属头。
func TestWebFetchHeadersOmitEmptyUID(t *testing.T) {
	var got http.Header
	c := searchTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Clone()
		_, _ = w.Write([]byte(`{"content":"ok"}`))
	})
	_, err := c.WebFetch(context.Background(), &auth.Auth{AccessToken: "at"}, "https://example.com", ChatMeta{})
	if err != nil {
		t.Fatalf("web fetch: %v", err)
	}
	if v := got.Get("X-Wb-Uid"); v != "" {
		t.Errorf("X-Wb-Uid=%q want empty when UID is empty", v)
	}
}

// TestWebFetchMissingTitleDefaultsEmpty 断言上游缺 title 时结果标题为空串。
func TestWebFetchMissingTitleDefaultsEmpty(t *testing.T) {
	c := searchTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"content":"# Only content"}`))
	})
	out, err := c.WebFetch(context.Background(), &auth.Auth{AccessToken: "at", UID: "u1"}, "https://example.com", ChatMeta{})
	if err != nil {
		t.Fatalf("web fetch: %v", err)
	}
	if out.Title != "" || out.Content != "# Only content" {
		t.Fatalf("out=%+v want empty title and content preserved", out)
	}
}

// TestWebFetchResponseSizeLimit 断言响应超过 4 MiB 时按不可用响应拒绝，
// 不会静默截断成半截 JSON。
func TestWebFetchResponseSizeLimit(t *testing.T) {
	body := `{"content":"` + strings.Repeat("a", webFetchMaxResponseBytes) + `"}`
	c := searchTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(body))
	})
	_, err := c.WebFetch(context.Background(), &auth.Auth{AccessToken: "at", UID: "u1"}, "https://example.com", ChatMeta{})
	if !errors.Is(err, ErrInvalidFetchResponse) {
		t.Fatalf("err=%v want ErrInvalidFetchResponse", err)
	}
}

// TestWebFetchBusinessErrorWinsOverInvalidContentShape 断言 2xx 业务错误帧即使
// 附带非字符串 content，也先按业务码分类，而不是误报成正文不可用。
func TestWebFetchBusinessErrorWinsOverInvalidContentShape(t *testing.T) {
	c := searchTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"code":15021,"msg":"blocked","content":{"unexpected":true}}`))
	})
	_, err := c.WebFetch(context.Background(), &auth.Auth{AccessToken: "at", UID: "u1"}, "https://example.com", ChatMeta{})
	var ue *Error
	if !errors.As(err, &ue) || ue.Kind != ErrFetchTarget || ue.Code != 15021 {
		t.Fatalf("err=%v want ErrFetchTarget/15021", err)
	}
}

// TestWebFetchHTTPTimeoutDeadline 断言 WebFetch 为单次上游调用设置约 30s 的总超时。
func TestWebFetchHTTPTimeoutDeadline(t *testing.T) {
	var deadline time.Time
	c := &Client{
		HTTP: &http.Client{Transport: rtFunc(func(req *http.Request) (*http.Response, error) {
			deadline, _ = req.Context().Deadline()
			return jsonResp(http.StatusOK, `{"content":"ok"}`), nil
		})},
		ChatBaseCN: "https://fake.example",
	}
	start := time.Now()
	_, err := c.WebFetch(context.Background(), &auth.Auth{AccessToken: "at", UID: "u1"}, "https://example.com", ChatMeta{})
	if err != nil {
		t.Fatalf("web fetch: %v", err)
	}
	if deadline.IsZero() {
		t.Fatal("request context has no deadline")
	}
	if d := deadline.Sub(start); d < 29*time.Second || d > 31*time.Second {
		t.Fatalf("deadline offset=%v want ~30s", d)
	}
}
