package upstream

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
)

// searchTestClient 构造指向 httptest 假上游的 Client（CN 域，零值 GlobalEnabled）。
func searchTestClient(t *testing.T, h http.HandlerFunc) *Client {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return &Client{HTTP: srv.Client(), ChatBaseCN: srv.URL}
}

// TestSearchRequestShape 断言搜索出站请求的形状与官方契约一致：
// 路径 /agenttool/v1/search、请求体三字段、以及对齐官方 WebSearchTool 的请求头。
func TestSearchRequestShape(t *testing.T) {
	var gotPath string
	var gotBody map[string]any
	var gotRawBody string
	var got http.Header
	c := searchTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		got = r.Header.Clone()
		raw, _ := io.ReadAll(r.Body)
		gotRawBody = string(raw)
		if err := json.Unmarshal(raw, &gotBody); err != nil {
			t.Errorf("body must be JSON: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"query":"golang","type":"text2text","provider":"0","results":[],"total_results":0}`))
	})
	a := &auth.Auth{AccessToken: "at", UID: "u1"}
	// 前后空白必须被裁掉；maxResults=0 → 回落官方默认值 5。
	if _, err := c.Search(context.Background(), a, "  golang  ", 0, ChatMeta{}); err != nil {
		t.Fatalf("search: %v", err)
	}

	if gotPath != "/agenttool/v1/search" {
		t.Errorf("path=%q want /agenttool/v1/search", gotPath)
	}
	if gotBody["query"] != "golang" {
		t.Errorf("query=%v want golang (trimmed)", gotBody["query"])
	}
	if gotBody["type"] != "text2text" {
		t.Errorf("type=%v want text2text (官方硬编码)", gotBody["type"])
	}
	if gotBody["max_results"] != float64(SearchDefaultMaxResults) {
		t.Errorf("max_results=%v want %d", gotBody["max_results"], SearchDefaultMaxResults)
	}
	// 字段顺序逐字节对齐官方 buildRequestBody（query → type → max_results）。
	// JSON 语义上顺序无关，但对齐后抓包比对才是同形。
	if want := `{"query":"golang","type":"text2text","max_results":5}`; gotRawBody != want {
		t.Errorf("body=%s\n     want=%s（字段顺序须与官方一致）", gotRawBody, want)
	}

	// 官方 WebSearchTool 的关键头（本项目在 ChatHeaders 之上覆盖的三项 + 认证/身份）。
	if v := got.Get("Accept"); v != "application/json" {
		t.Errorf("Accept=%q want application/json（搜索非流式）", v)
	}
	// 官方搜索 Content-Type 带 charset（MediaType.APPLICATION_JSON_UTF8）。
	if v := got.Get("Content-Type"); v != "application/json;charset=UTF-8" {
		t.Errorf("Content-Type=%q want application/json;charset=UTF-8", v)
	}
	if v := got.Get("X-Agent-Intent"); v != "craft" {
		t.Errorf("X-Agent-Intent=%q want craft", v)
	}
	if v := got.Get("X-Agent-Runtime"); v != "other" {
		t.Errorf("X-Agent-Runtime=%q want other（2.166.0 起官方必发）", v)
	}
	if v := got.Get("Authorization"); v != "Bearer at" {
		t.Errorf("Authorization=%q want Bearer at", v)
	}
	if v := got.Get("X-User-Id"); v != "u1" {
		t.Errorf("X-User-Id=%q want u1", v)
	}
	// X-Wb-Uid 仅 WebFetch/knowledge-search 携带；普通搜索不得带该头。
	if v := got.Get("X-Wb-Uid"); v != "" {
		t.Errorf("X-Wb-Uid=%q want empty（仅 WebFetch 携带）", v)
	}
	// 会话头族（复用 ChatHeaders）：X-Conversation-Message-ID 与 X-Request-ID 同值。
	if got.Get("X-Conversation-Request-ID") == "" {
		t.Error("X-Conversation-Request-ID must be set (轮级聚合主键)")
	}
	if got.Get("X-Request-ID") == "" || got.Get("X-Conversation-Message-ID") != got.Get("X-Request-ID") {
		t.Error("X-Conversation-Message-ID 必须与 X-Request-ID 同值")
	}
}

// TestSearchParsesFlatResponse 断言扁平响应（非 {code,msg,data} 信封）能完整解析，
// 包括官方会读的 site / favicon 可选字段。
func TestSearchParsesFlatResponse(t *testing.T) {
	c := searchTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"query":"OpenAI 最新模型",
			"type":"text2text",
			"provider":"0",
			"results":[
				{"title":"模型发布说明","url":"https://help.openai.com/x","snippet":"摘要","site":"help.openai.com","favicon":"https://help.openai.com/f.ico"},
				{"title":"无 favicon","url":"https://example.com/y","snippet":"s2"}
			],
			"total_results":2,
			"response_time_ms":625
		}`))
	})
	out, err := c.Search(context.Background(), &auth.Auth{AccessToken: "at", UID: "u"}, "OpenAI 最新模型", 5, ChatMeta{})
	if err != nil {
		t.Fatalf("search: %v", err)
	}
	if out.Query != "OpenAI 最新模型" || out.Provider != "0" || out.TotalResults != 2 || out.ResponseTimeMs != 625 {
		t.Fatalf("outcome=%+v", out)
	}
	if len(out.Results) != 2 {
		t.Fatalf("results=%d want 2", len(out.Results))
	}
	first := out.Results[0]
	if first.Title != "模型发布说明" || first.URL != "https://help.openai.com/x" || first.Site != "help.openai.com" || first.Favicon == "" {
		t.Errorf("results[0]=%+v", first)
	}
	if out.Results[1].Favicon != "" {
		t.Errorf("results[1].Favicon=%q want empty", out.Results[1].Favicon)
	}
}

// TestSearchResultsNeverNull 断言空结果输出为空数组而非 null（JSON 消费方无需判空）。
func TestSearchResultsNeverNull(t *testing.T) {
	c := searchTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"query":"x","type":"text2text","provider":"0","total_results":0}`))
	})
	out, err := c.Search(context.Background(), &auth.Auth{AccessToken: "at", UID: "u"}, "xy", 5, ChatMeta{})
	if err != nil {
		t.Fatalf("search: %v", err)
	}
	if out.Results == nil {
		t.Fatal("Results must be non-nil empty slice")
	}
	raw, _ := json.Marshal(out)
	if got := string(raw); got == "" || !strings.Contains(got, `"results":[]`) {
		t.Errorf("marshalled=%s want results:[]", got)
	}
}

// TestSearchClampsMaxResults 断言条数在入口收敛：0 → 官方默认 5；超上限 → 10；
// 合法值原样。服务端实际上限约 10（实测 15/30/50 均只回 9–10 条）。
func TestSearchClampsMaxResults(t *testing.T) {
	cases := []struct{ in, want int }{
		{0, SearchDefaultMaxResults},
		{-3, SearchDefaultMaxResults},
		{1, 1},
		{5, 5},
		{10, 10},
		{11, SearchMaxResultsCap},
		{50, SearchMaxResultsCap},
	}
	for _, tc := range cases {
		var got int
		c := searchTestClient(t, func(w http.ResponseWriter, r *http.Request) {
			var body map[string]any
			raw, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(raw, &body)
			if v, ok := body["max_results"].(float64); ok {
				got = int(v)
			}
			_, _ = w.Write([]byte(`{"query":"x","results":[],"total_results":0}`))
		})
		if _, err := c.Search(context.Background(), &auth.Auth{AccessToken: "at", UID: "u"}, "xy", tc.in, ChatMeta{}); err != nil {
			t.Fatalf("in=%d: %v", tc.in, err)
		}
		if got != tc.want {
			t.Errorf("max_results in=%d got=%d want=%d", tc.in, got, tc.want)
		}
	}
}

// TestSearchRejectsShortQuery 断言短 query 在本地就被拒（不浪费一次上游调用），
// 与官方 zod schema 的 query.min(2) 同口径。
func TestSearchRejectsShortQuery(t *testing.T) {
	called := false
	c := searchTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		called = true
		_, _ = w.Write([]byte(`{}`))
	})
	for _, q := range []string{"", " ", "a", "  a  "} {
		_, err := c.Search(context.Background(), &auth.Auth{AccessToken: "at", UID: "u"}, q, 5, ChatMeta{})
		var ue *Error
		if !errors.As(err, &ue) {
			t.Fatalf("query=%q err=%v want *Error", q, err)
		}
		if ue.Kind != ErrClient {
			t.Errorf("query=%q kind=%v want ErrClient", q, ue.Kind)
		}
	}
	if called {
		t.Error("短 query 不应触发上游调用")
	}
}

// TestSearchBusinessErrorIsTyped 断言 2xx + code!=0 也按 *Error 返回（上游业务错误约定），
// 且 Kind 落到 ErrClient 兜底——不能让业务错误被当成成功空结果。
func TestSearchBusinessErrorIsTyped(t *testing.T) {
	c := searchTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"code":15003,"msg":"unsupported search type: text2search"}`))
	})
	_, err := c.Search(context.Background(), &auth.Auth{AccessToken: "at", UID: "u"}, "xy", 5, ChatMeta{})
	var ue *Error
	if !errors.As(err, &ue) {
		t.Fatalf("err=%v want *Error", err)
	}
	if ue.Kind != ErrClient {
		t.Errorf("kind=%v want ErrClient", ue.Kind)
	}
	if !strings.Contains(ue.Msg, "15003") {
		t.Errorf("msg=%q want 含 code 15003", ue.Msg)
	}
}

// TestSearchHTTPErrorClassified 断言 HTTP 4xx/5xx 走 Classify，供 handler 决定罚不罚号。
func TestSearchHTTPErrorClassified(t *testing.T) {
	cases := []struct {
		status int
		body   string
		want   ErrKind
	}{
		{http.StatusUnauthorized, `<html>401 Authorization Required</html>`, ErrClient},
		{http.StatusTooManyRequests, `{"code":429,"msg":"rate limit exceeded, will reset in 60s"}`, ErrSoftRate},
		{http.StatusInternalServerError, `{"code":500,"msg":"internal error"}`, ErrServer},
	}
	for _, tc := range cases {
		c := searchTestClient(t, func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(tc.status)
			_, _ = w.Write([]byte(tc.body))
		})
		_, err := c.Search(context.Background(), &auth.Auth{AccessToken: "at", UID: "u"}, "xy", 5, ChatMeta{})
		var ue *Error
		if !errors.As(err, &ue) {
			t.Fatalf("status=%d err=%v want *Error", tc.status, err)
		}
		if ue.Status != tc.status {
			t.Errorf("status=%d got=%d", tc.status, ue.Status)
		}
		if ue.Kind != tc.want {
			t.Errorf("status=%d kind=%v want %v", tc.status, ue.Kind, tc.want)
		}
	}
}

// 搜索错误与 chat 同口径解析 Retry-After：模型级限流给客户端可执行的等待时间。
func TestSearchErrorParsesRetryAfter(t *testing.T) {
	cases := []struct {
		name   string
		status int
		header string
		body   string
		want   time.Duration
	}{
		{"header", http.StatusTooManyRequests, "17", `{"code":6004,"msg":"model rate limit"}`, 17 * time.Second},
		{"body", http.StatusTooManyRequests, "", `{"code":6004,"msg":"model rate limit","retry_after":23}`, 23 * time.Second},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := searchTestClient(t, func(w http.ResponseWriter, r *http.Request) {
				if tc.header != "" {
					w.Header().Set("Retry-After", tc.header)
				}
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			})
			_, err := c.Search(context.Background(), &auth.Auth{AccessToken: "at", UID: "u"}, "xy", 5, ChatMeta{})
			var ue *Error
			if !errors.As(err, &ue) {
				t.Fatalf("err=%v want *Error", err)
			}
			if ue.RetryAfter != tc.want {
				t.Fatalf("RetryAfter=%v want %v", ue.RetryAfter, tc.want)
			}
		})
	}
}

// 搜索的 6004/6000 文案可能只给“将在 … 重置”墙钟而没有 retry_after 数值；
// 也必须转换成 Retry-After，避免客户端在模型级限流时只能盲目重试。
func TestSearchErrorParsesRateResetText(t *testing.T) {
	reset := time.Now().In(softRateResetLoc).Add(30 * time.Second).Format(softRateTimeLayout)
	body := fmt.Sprintf(`{"code":6004,"msg":"model rate limit; will reset at %s UTC+8"}`, reset)
	c := searchTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(body))
	})
	_, err := c.Search(context.Background(), &auth.Auth{AccessToken: "at", UID: "u"}, "xy", 5, ChatMeta{})
	var ue *Error
	if !errors.As(err, &ue) {
		t.Fatalf("err=%v want *Error", err)
	}
	if ue.RetryAfter < 20*time.Second || ue.RetryAfter > 40*time.Second {
		t.Fatalf("RetryAfter=%v want roughly 30s", ue.RetryAfter)
	}
}

// 2xx + 业务码也必须保留结构化分类：6004/14003/11102 不能因为状态码是 200
// 被降级成普通客户端错误。
func TestSearchBusinessErrorFrameKinds(t *testing.T) {
	cases := []struct {
		body string
		kind ErrKind
	}{
		{`{"code":15003,"msg":"unsupported search type"}`, ErrClient},
		{`{"code":6004,"msg":"model rate limit"}`, ErrSoftRate},
		{`{"code":14003,"msg":"model busy"}`, ErrModelBusy},
		{`{"code":11102,"msg":"model service info not found"}`, ErrModelBlocked},
	}
	for _, tc := range cases {
		t.Run(fmt.Sprint(tc.kind), func(t *testing.T) {
			c := searchTestClient(t, func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write([]byte(tc.body))
			})
			_, err := c.Search(context.Background(), &auth.Auth{AccessToken: "at", UID: "u"}, "xy", 5, ChatMeta{})
			var ue *Error
			if !errors.As(err, &ue) {
				t.Fatalf("err=%v want *Error", err)
			}
			if ue.Kind != tc.kind {
				t.Fatalf("kind=%v want %v", ue.Kind, tc.kind)
			}
		})
	}
}
