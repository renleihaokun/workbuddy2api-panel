package server

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
	"github.com/linguo2625469/workbuddy2api-panel/internal/upstream"
	"github.com/linguo2625469/workbuddy2api-panel/internal/usage"
)

func TestSearchDirectSuccessAndUsage(t *testing.T) {
	var gotPath, gotQuery string
	up := newSearchUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		gotQuery, _ = body["query"].(string)
		_, _ = w.Write([]byte(`{"query":"golang","type":"text2text","provider":"0","results":[{"title":"Go","url":"https://go.dev","snippet":"s"}],"total_results":1,"response_time_ms":12}`))
	})
	us := usage.New("")
	h := NewHandler(Config{
		Pool:     testPoolWith(&auth.Auth{UID: "u1", AccessToken: "at1", ExpiresAt: 9999999999}),
		Upstream: up,
		Usage:    us,
	})
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/v1/search", bytes.NewReader([]byte(`{"query":"golang","max_results":2}`)))
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("code=%d body=%s", rec.Code, rec.Body)
	}
	if gotPath != "/agenttool/v1/search" || gotQuery != "golang" {
		t.Fatalf("upstream path/query=%q/%q", gotPath, gotQuery)
	}
	if rec.Header().Get("X-Request-Id") == "" {
		t.Fatal("missing X-Request-Id")
	}
	var out upstream.SearchOutcome
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out.Type != "text2text" || out.Provider != "0" || len(out.Results) != 1 {
		t.Fatalf("out=%+v", out)
	}
	s := us.Snapshot(24, nil)
	if s.Search.Requests != 1 || s.Search.Errors != 0 || s.Search.SuccessRate != 100 {
		t.Fatalf("search usage=%+v", s.Search)
	}
	for _, row := range s.ByModel {
		if row.Key == usage.SearchModel {
			t.Fatalf("search model leaked into by_model: %+v", s.ByModel)
		}
	}
}

func TestSearchDirectFallsBackToGlobal(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Header.Get("Authorization") {
		case "Bearer at-cn":
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"code":500,"msg":"cn down"}`))
		case "Bearer at-global":
			_, _ = w.Write([]byte(`{"query":"golang","type":"text2text","provider":"0","results":[{"title":"Go","url":"https://go.dev"}],"total_results":1}`))
		default:
			t.Errorf("unexpected auth=%q", r.Header.Get("Authorization"))
			w.WriteHeader(http.StatusUnauthorized)
		}
	}))
	t.Cleanup(srv.Close)
	up := &upstream.Client{HTTP: srv.Client(), ChatBaseCN: srv.URL, ChatBaseGlobal: srv.URL, BillingBaseCN: srv.URL, BillingBaseGlobal: srv.URL}
	us := usage.New("")
	h := NewHandler(Config{
		Pool: testPoolWith(
			&auth.Auth{UID: "cn1", Domain: "www.codebuddy.cn", AccessToken: "at-cn", ExpiresAt: 9999999999},
			&auth.Auth{UID: "g1", Domain: "www.workbuddy.ai", AccessToken: "at-global", ExpiresAt: 9999999999},
		),
		Upstream: up,
		Usage:    us,
	})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/search", strings.NewReader(`{"query":"golang"}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("code=%d body=%s", rec.Code, rec.Body)
	}
	s := us.Snapshot(24, nil)
	if s.Search.Requests != 1 {
		t.Fatalf("fallback must count one client request, got %+v", s.Search)
	}
	foundGlobal := false
	for _, row := range s.ByRealm {
		if row.Key == "global" && row.Requests == 1 {
			foundGlobal = true
		}
	}
	if !foundGlobal {
		t.Fatalf("search usage should record final global realm: %+v", s.ByRealm)
	}
}

func TestSearchDeepSeekShapeAndValidation(t *testing.T) {
	up := newSearchUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"query":"foo","type":"text2text","provider":"0","results":[{"title":"","url":"","snippet":"卡片","site":"Example","favicon":"https://example.com/favicon.ico"}],"total_results":1}`))
	})
	us := usage.New("")
	h := NewHandler(Config{
		Pool:     testPoolWith(&auth.Auth{UID: "u1", AccessToken: "at1", ExpiresAt: 9999999999}),
		Upstream: up,
		Usage:    us,
	})
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/v1/tools/search", strings.NewReader(`{"query":"foo","count":3}`))
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("code=%d body=%s", rec.Code, rec.Body)
	}
	var out struct {
		Results []struct {
			RerankScore float64 `json:"rerank_score"`
			Title       string  `json:"title"`
			URL         string  `json:"url"`
			Snippet     string  `json:"snippet"`
			Summary     string  `json:"summary"`
			Content     string  `json:"content"`
			SiteName    *string `json:"site_name"`
			SiteIcon    *string `json:"site_icon"`
			Date        *string `json:"date"`
			Authority   int     `json:"authority"`
		} `json:"results"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if len(out.Results) != 1 {
		t.Fatalf("results=%d", len(out.Results))
	}
	row := out.Results[0]
	if row.URL == "" || !strings.Contains(row.URL, "foo") || row.Title == "" || row.Summary != "卡片" || row.Content != "" || row.SiteName == nil || row.SiteIcon == nil || row.Date != nil || row.Authority != -1 {
		t.Fatalf("deepseek row=%+v", row)
	}

	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/v1/tools/search", strings.NewReader(`{"query":"foo","need_content":true}`))
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "unsupported_parameter") {
		t.Fatalf("need_content code=%d body=%s", rec.Code, rec.Body)
	}
	if got := us.Snapshot(24, nil).Search; got.Requests != 2 || got.Errors != 1 {
		t.Fatalf("validation failure should count one failed client request: %+v", got)
	}
}

func TestMessagesSearchAcceptsXAPIKeyAndRejectsFilters(t *testing.T) {
	up := newSearchUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(searchOKBody))
	})
	h := NewHandler(Config{
		Pool:     testPoolWith(&auth.Auth{UID: "u1", AccessToken: "at1", ExpiresAt: 9999999999}),
		Upstream: up,
		APIKey:   "secret",
	})
	body := messagesBody("Perform a web search for the query: golang", true)
	req := httptest.NewRequest(http.MethodPost, "/v1/search/messages", strings.NewReader(body))
	req.Header.Set("x-api-key", "secret")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("x-api-key code=%d body=%s", rec.Code, rec.Body)
	}

	body = `{"model":"m","tools":[{"type":"web_search_20250305","allowed_domains":["go.dev"]}],"messages":[{"role":"user","content":"foo"}]}`
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/v1/search/messages", strings.NewReader(body))
	req.Header.Set("x-api-key", "secret")
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "unsupported_parameter") {
		t.Fatalf("filter code=%d body=%s", rec.Code, rec.Body)
	}

	body = `{"model":"m","tools":[{"type":"web_search_20250305"},{"type":"web_search_20250305","blocked_domains":["bad.example"]}],"messages":[{"role":"user","content":"foo"}]}`
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/v1/search/messages", strings.NewReader(body))
	req.Header.Set("x-api-key", "secret")
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `"param":"blocked_domains"`) {
		t.Fatalf("second tool filter code=%d body=%s", rec.Code, rec.Body)
	}

	body = `{"model":"m","tools":[{"type":"web_search_20250305","max_uses":0}],"messages":[{"role":"user","content":"foo"}]}`
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/v1/search/messages", strings.NewReader(body))
	req.Header.Set("x-api-key", "secret")
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `"param":"max_uses"`) {
		t.Fatalf("max_uses code=%d body=%s", rec.Code, rec.Body)
	}

	body = `{"realm":"mars","tools":[{"type":"web_search_20250305"}],"messages":[{"role":"user","content":"foo"}]}`
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/v1/search/messages", strings.NewReader(body))
	req.Header.Set("x-api-key", "secret")
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `"param":"realm"`) {
		t.Fatalf("invalid realm code=%d body=%s", rec.Code, rec.Body)
	}
}

// 新直连入口也遵守 DeepSeek 查询上限；按 rune 而不是字节计数，中文/emoji 不应
// 被错误当成超长。超限在本地拒绝，不浪费账号轮转。
func TestSearchDirectQueryRuneLimit(t *testing.T) {
	h := NewHandler(Config{Pool: testPoolWith(&auth.Auth{UID: "u1", AccessToken: "at1", ExpiresAt: 9999999999}), Upstream: upstreamForSearchTests()})
	query := strings.Repeat("中", upstream.SearchMaxQueryRunes+1)
	body := `{"query":` + quoteJSON(query) + `}`
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/search", strings.NewReader(body)))
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "at most") {
		t.Fatalf("code=%d body=%s", rec.Code, rec.Body)
	}

	// /v1/search 仍是 WorkBuddy 原生 2-rune 下限；单字符必须在本地拒绝。
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/search", strings.NewReader(`{"query":"a"}`)))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("single-rune direct query code=%d body=%s", rec.Code, rec.Body)
	}
}

// 搜索上游错误必须保留原始 body（尤其是 requestId），而不是只回 200 字截断串。
func TestSearchDirectPreservesRawUpstreamError(t *testing.T) {
	const raw = `{"code":15003,"msg":"unsupported search type","requestId":"req-search-raw"}`
	up := newSearchUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(raw))
	})
	h := NewHandler(Config{Pool: testPoolWith(&auth.Auth{UID: "u1", AccessToken: "at1", ExpiresAt: 9999999999}), Upstream: up})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/search", strings.NewReader(`{"query":"golang"}`)))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("code=%d body=%s", rec.Code, rec.Body)
	}
	if !strings.Contains(rec.Body.String(), "req-search-raw") {
		t.Fatalf("raw upstream body lost: %s", rec.Body)
	}
}

// 协议入口的鉴权失败也要保持各自错误信封：DeepSeek 客户端按 error.type/code
// 解析，不应收到 OpenAI 形状。
func TestSearchDeepSeekAuthErrorEnvelope(t *testing.T) {
	h := NewHandler(Config{
		Pool:     testPoolWith(&auth.Auth{UID: "u1", AccessToken: "at1", ExpiresAt: 9999999999}),
		Upstream: upstreamForSearchTests(),
		APIKey:   "secret",
	})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/tools/search", strings.NewReader(`{"query":"golang"}`)))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("code=%d body=%s", rec.Code, rec.Body)
	}
	var body struct {
		Error struct {
			Type        string `json:"type"`
			Code        string `json:"code"`
			Param       string `json:"param"`
			GatewayCode string `json:"gateway_code"`
		} `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Error.Type != "authentication_error" || body.Error.Code != "authentication_error" ||
		body.Error.Param != "api_key" || body.Error.GatewayCode != "invalid_api_key" {
		t.Fatalf("deepseek auth error=%+v", body.Error)
	}
	if rec.Header().Get("X-Request-Id") == "" {
		t.Fatal("auth error missing X-Request-Id")
	}
}

// 上游 2xx + 业务 code!=0 是确定性的请求级拒绝，不能进入账号轮转并最终变成 502。
func TestSearchDirectBusinessErrorReturns400(t *testing.T) {
	calls := 0
	up := newSearchUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		calls++
		_, _ = w.Write([]byte(`{"code":15003,"msg":"unsupported search type: text2search"}`))
	})
	h := NewHandler(Config{Pool: testPoolWith(&auth.Auth{UID: "u1", AccessToken: "at1", ExpiresAt: 9999999999}), Upstream: up})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/search", strings.NewReader(`{"query":"golang"}`)))
	if rec.Code != http.StatusBadRequest || calls != 1 {
		t.Fatalf("code=%d calls=%d body=%s", rec.Code, calls, rec.Body)
	}
}

// DeepSeek Search 标准允许 1 个 Unicode 字符；该入口不能套用 WorkBuddy 原生的
// 2 字符下限。上游客户端通过 MinQueryLen 参数区分两种协议。
func TestSearchDeepSeekAcceptsSingleRuneQuery(t *testing.T) {
	up := newSearchUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(searchOKBody))
	})
	h := NewHandler(Config{Pool: testPoolWith(&auth.Auth{UID: "u1", AccessToken: "at1", ExpiresAt: 9999999999}), Upstream: up})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/tools/search", strings.NewReader(`{"query":"中"}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("single-rune query code=%d body=%s", rec.Code, rec.Body)
	}
}

// 显式 count=0 / 空 ori_question 是 DeepSeek 标准里的非法值，不能静默当成省略。
func TestSearchDeepSeekRejectsExplicitZeroCountAndEmptyQuestion(t *testing.T) {
	h := NewHandler(Config{Pool: testPoolWith(&auth.Auth{UID: "u1", AccessToken: "at1", ExpiresAt: 9999999999}), Upstream: upstreamForSearchTests()})
	for _, body := range []string{
		`{"query":"golang","count":0}`,
		`{"query":"golang","ori_question":""}`,
	} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/tools/search", strings.NewReader(body)))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("body=%s code=%d response=%s", body, rec.Code, rec.Body)
		}
	}
}

// 上游搜索没有原始问题重排和地域参数；非空字段必须明确返回 unsupported_parameter，
// 不能接受后静默忽略。校验失败应在本地完成，不消耗账号。
func TestSearchDeepSeekRejectsUnsupportedRerankFields(t *testing.T) {
	calls := 0
	up := newSearchUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		calls++
		_, _ = w.Write([]byte(searchOKBody))
	})
	h := NewHandler(Config{Pool: testPoolWith(&auth.Auth{UID: "u1", AccessToken: "at1", ExpiresAt: 9999999999}), Upstream: up})
	for _, tc := range []struct {
		body  string
		param string
	}{
		{`{"query":"golang","ori_question":"原始问题"}`, "ori_question"},
		{`{"query":"golang","localization":"zh-CN"}`, "localization"},
	} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/tools/search", strings.NewReader(tc.body)))
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `"gateway_code":"unsupported_parameter"`) || !strings.Contains(rec.Body.String(), `"param":"`+tc.param+`"`) {
			t.Fatalf("body=%s code=%d response=%s", tc.body, rec.Code, rec.Body)
		}
	}
	if calls != 0 {
		t.Fatalf("unsupported fields reached upstream %d times", calls)
	}
}

// Anthropic 搜索的网关扩展 realm 必须和 model 前缀一样禁用自动回退。
func TestMessagesSearchExplicitRealmDisablesFallback(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.Header.Get("Authorization") == "Bearer at-global" {
			t.Errorf("explicit realm=cn must not call global")
			_, _ = w.Write([]byte(searchOKBody))
			return
		}
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"code":500,"msg":"cn down"}`))
	}))
	t.Cleanup(srv.Close)
	up := &upstream.Client{
		HTTP:              srv.Client(),
		ChatBaseCN:        srv.URL,
		ChatBaseGlobal:    srv.URL,
		BillingBaseCN:     srv.URL,
		BillingBaseGlobal: srv.URL,
		GlobalEnabled:     true,
	}
	h := NewHandler(Config{
		Pool: testPoolWith(
			&auth.Auth{UID: "cn1", Domain: "www.codebuddy.cn", AccessToken: "at-cn", ExpiresAt: 9999999999},
			&auth.Auth{UID: "g1", Domain: "www.workbuddy.ai", AccessToken: "at-global", ExpiresAt: 9999999999},
		),
		Upstream: up,
	})
	body := strings.Replace(messagesBody("Perform a web search for the query: golang", true), `{"model":`, `{"realm":"cn","model":`, 1)
	rec := doMessages(t, h, "", body)
	if rec.Code != http.StatusBadGateway || calls != 1 {
		t.Fatalf("code=%d calls=%d body=%s", rec.Code, calls, rec.Body)
	}
}

// 客户端主动取消搜索时，上游调用失败不能计入账号连败/降权。
func TestSearchClientCancelDoesNotPenalizeAccount(t *testing.T) {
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
	req := httptest.NewRequest(http.MethodPost, "/v1/search", strings.NewReader(`{"query":"golang"}`)).WithContext(ctx)
	h.ServeHTTP(rec, req)
	st, ok := p.Status("u1")
	if !ok {
		t.Fatal("account missing")
	}
	if st.ConsecutiveFails != 0 || st.ErrTotal != 0 || st.Cooling || st.Disabled {
		t.Fatalf("client cancel penalized account: %+v", st)
	}
}
