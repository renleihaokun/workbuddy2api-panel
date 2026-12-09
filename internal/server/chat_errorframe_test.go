package server

// chat_errorframe_test.go 收拢「上游 200 + error 帧 / 断流 / 客户端断连」在 chat
// 路径上的端到端回归。
//
// 这些用例原本住在 responses_test.go 里（当时 Responses API 兼容层还在，chat 与
// responses 共用同一条 StreamHint 管线）。兼容层移除后，chat 路径本身仍然是这些
// 行为的唯一承载者：200 + error 帧不能被聚合成空成功、上游断流不能伪装成正常收尾、
// 客户端断连必须把错误回灌给 StreamHint（否则上游继续跑、账号还会被记成功）。
// 所以把它们搬到这里独立成文，避免随 responses_test.go 一起消失。

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
	"github.com/linguo2625469/workbuddy2api-panel/internal/reqlog"
	"github.com/linguo2625469/workbuddy2api-panel/internal/upstream"
)

// doChatRequest 发起一次 /v1/chat/completions 请求（预置模型目录缓存，避免联网拉取）。
func doChatRequest(t *testing.T, h *Handler, body string) *httptest.ResponseRecorder {
	t.Helper()
	presetDynamicModels(t, []upstream.ModelInfo{{ID: "glm-5.2"}, {ID: "deepseek-v3"}})
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// errAfterReader 首次返回一帧 SSE，第二次 Read 返回传输错误（模拟上游中途断流）。
type errAfterReader struct {
	frame []byte
	read  bool
}

func (r *errAfterReader) Read(p []byte) (int, error) {
	if !r.read {
		r.read = true
		return copy(p, r.frame), nil
	}
	return 0, errors.New("connection reset by peer")
}
func (r *errAfterReader) Close() error { return nil }

// errorReader 首次 Read 即返回错误（上游 200 响应头后、首帧前断流）。
type errorReader struct{}

func (errorReader) Read([]byte) (int, error) { return 0, errors.New("connection reset") }
func (errorReader) Close() error             { return nil }

// sseErrorFrame 上游 200 + error 帧（可重试的 6004 限流）。
const sseErrorFrame = `data: {"id":"c1","choices":[{"index":0,"delta":{}}],"error":{"code":6004,"message":"rate limited"}}` + "\n\n" + "data: [DONE]\n\n"

// sseErrorFrameHardCredit 上游 200 + 余额不足错误帧。
const sseErrorFrameHardCredit = `data: {"id":"c1","choices":[{"index":0,"delta":{}}],"error":{"code":14018,"message":"credits exhausted"}}` + "\n\n" + "data: [DONE]\n\n"

// TestChatNonStreamUpstreamErrorFrame chat 非流式同样受益于 Aggregate 的 error 帧
// 识别：200 + error 不能变成空成功，必须映射成可重试错误。
func TestChatNonStreamUpstreamErrorFrame(t *testing.T) {
	up := newFakeUpstream(t, func(string) (int, string, bool) { return 200, sseErrorFrame, true })
	h := NewHandler(Config{
		Pool:     testPoolWith(&auth.Auth{UID: "u1", AccessToken: "at1", ExpiresAt: 9999999999}),
		Upstream: up,
	})
	rec := doChatRequest(t, h, `{"model":"glm-5.2","messages":[{"role":"user","content":"hi"}],"stream":false}`)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("code=%d body=%s", rec.Code, rec.Body)
	}
	if !strings.Contains(rec.Body.String(), "rate limited") {
		t.Errorf("message=%s", rec.Body)
	}
}

// TestChatNonStreamHardCreditErrorFrame 200 + 余额不足错误帧：全池耗尽统一 503，
// 但上游 message 必须保留（与既有 HTTP 402 路径同一契约）。
func TestChatNonStreamHardCreditErrorFrame(t *testing.T) {
	up := newFakeUpstream(t, func(string) (int, string, bool) { return 200, sseErrorFrameHardCredit, true })
	h := NewHandler(Config{
		Pool:     testPoolWith(&auth.Auth{UID: "u1", AccessToken: "at1", ExpiresAt: 9999999999}),
		Upstream: up,
	})
	rec := doChatRequest(t, h, `{"model":"glm-5.2","messages":[{"role":"user","content":"hi"}],"stream":false}`)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("code=%d body=%s want 503 (既有 no_healthy_account 契约)", rec.Code, rec.Body)
	}
	if !strings.Contains(rec.Body.String(), "credits exhausted") {
		t.Errorf("upstream message lost: %s", rec.Body)
	}
}

// TestChatStreamUpstreamErrorFrame 流式路径同样不能把 error 帧当正常正文收尾。
//
// 真正的契约不在状态码上（200 已开流，HTTP 头改不了），而在账本与账号处置：
// 上游以 error 帧报错时必须 **不记成功、不绑粘性**，归档归 stream_error。
// 否则一个正在限流的号会被当成健康号，粘性还会把整个会话钉在它身上。
func TestChatStreamUpstreamErrorFrame(t *testing.T) {
	reqLog := reqlog.New(reqlog.Config{})
	up := newFakeUpstream(t, func(string) (int, string, bool) { return 200, sseErrorFrame, true })
	p := testPoolWith(&auth.Auth{UID: "u1", AccessToken: "at1", ExpiresAt: 9999999999})
	h := NewHandler(Config{Pool: p, Upstream: up, RequestLog: reqLog})
	rec := doChatRequest(t, h, `{"model":"glm-5.2","messages":[{"role":"user","content":"hi"}],"stream":true}`)

	// error 帧原样透传（sse.go 的 writeRaw），客户端要能读到上游原文。
	if !strings.Contains(rec.Body.String(), "rate limited") {
		t.Fatalf("error 帧没有透传给客户端：code=%d body=%s", rec.Code, rec.Body)
	}
	snap := reqLog.Snapshot()
	if snap.Completed != 1 {
		t.Fatalf("completed=%d want 1", snap.Completed)
	}
	e := snap.Recent[0]
	if e.OK {
		t.Fatalf("200+error 帧被记成成功（会绑粘性、把限流号当健康号）：%+v", e)
	}
	if e.Outcome != reqlog.OutcomeStreamError {
		t.Errorf("outcome=%q want %q", e.Outcome, reqlog.OutcomeStreamError)
	}
	if e.ErrKind != "soft_rate" {
		t.Errorf("err_kind=%q want soft_rate（6004 限流帧应分类处置）", e.ErrKind)
	}
}

// TestChatMidStreamReadError 上游中途断流（StreamHint 提前返回、不写 [DONE]）：
// 已收到的正文必须照常透出（绝不吞字节），且账本必须记失败而不是成功——
// 否则面板显示成功、账号还会绑上粘性。
//
// 注意 chat 端**没有**「读到一半断流就补一帧 error」的兜底：sse.go 只在
// validFrames == 0（首帧之前）才补 error 帧 + [DONE]，中途断流直接返回
// upstreamReadError。HTTP 头已发出，只能由 handler 把状态收敛成 502 stream_read_error。
func TestChatMidStreamReadError(t *testing.T) {
	frame := `data: {"id":"c1","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"content":"半截"}}]}` + "\n\n"
	reqLog := reqlog.New(reqlog.Config{})
	up := &upstream.Client{
		HTTP: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: 200,
				Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
				Body:       &errAfterReader{frame: []byte(frame)},
			}, nil
		})},
		ChatBaseCN:    "https://fake.example",
		BillingBaseCN: "https://fake.example",
	}
	h := NewHandler(Config{
		Pool:       testPoolWith(&auth.Auth{UID: "u1", AccessToken: "at1", ExpiresAt: 9999999999}),
		Upstream:   up,
		RequestLog: reqLog,
	})
	rec := doChatRequest(t, h, `{"model":"glm-5.2","messages":[{"role":"user","content":"hi"}],"stream":true}`)
	if !strings.Contains(rec.Body.String(), "半截") {
		t.Fatalf("已收到的正文被吞：%s", rec.Body)
	}
	snap := reqLog.Snapshot()
	if snap.Completed != 1 {
		t.Fatalf("completed=%d want 1", snap.Completed)
	}
	e := snap.Recent[0]
	if e.OK {
		t.Fatalf("上游读错误被记成成功：%+v", e)
	}
	if e.ErrKind != "stream_read_error" {
		t.Fatalf("err_kind=%q want stream_read_error", e.ErrKind)
	}
}

// TestChatImmediateReadError 上游 200 响应头后、首帧之前就断流：不能返回
// 「200 + 空 body」，sse.go 会补一帧 error + [DONE]，且账本记 502 stream_read_error。
func TestChatImmediateReadError(t *testing.T) {
	reqLog := reqlog.New(reqlog.Config{})
	up := &upstream.Client{
		HTTP: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: 200,
				Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
				Body:       errorReader{},
			}, nil
		})},
		ChatBaseCN:    "https://fake.example",
		BillingBaseCN: "https://fake.example",
	}
	h := NewHandler(Config{
		Pool:       testPoolWith(&auth.Auth{UID: "u1", AccessToken: "at1", ExpiresAt: 9999999999}),
		Upstream:   up,
		RequestLog: reqLog,
	})
	rec := doChatRequest(t, h, `{"model":"glm-5.2","messages":[{"role":"user","content":"hi"}],"stream":true}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d want 200 (SSE 已开流)", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "upstream read error") {
		t.Fatalf("首字节前失败必须补 error 帧：%s", body)
	}
	if !strings.Contains(body, "data: [DONE]") {
		t.Fatalf("必须补 [DONE] 让客户端正常收尾：%s", body)
	}
	snap := reqLog.Snapshot()
	if snap.Completed != 1 || snap.Recent[0].OK {
		t.Fatalf("首帧前失败被记成成功：%+v", snap.Recent)
	}
}

// TestChatNonSSEUpstreamBody 上游 200 但 body 不是 chat SSE：整条流没有有效 chat 帧，
// 必须由末端空流兜底 error 帧 + 账本记失败，不能聚合成空成功。
//
// 两个子形态都要覆盖，它们走的是 sse.go 里**不同的分支**：
//   - 裸 HTML（非 data: 行）：按设计原样透传（不吞字节），validFrames 仍为 0；
//   - data: {"message":"bad gateway"}（JSON 但不是 chat 帧形状）：writeFrame 里的
//     !chatFrameShape 分支必须直接 return 0, nil——既不能被 normalizeFrame 放大成
//     object=chat.completion.chunk（客户端会把它当正常正文），也不能计入有效帧。
func TestChatNonSSEUpstreamBody(t *testing.T) {
	cases := []struct {
		name string
		body string
		// mustNotContain 断言「没有被放大成正常 chat 帧」
		mustNotContain string
	}{
		{"裸 HTML 代理错误页", "<html>502 Bad Gateway</html>", "chat.completion.chunk"},
		{"非 chat 形状的 JSON 帧", `data: {"message":"bad gateway"}` + "\n\n" + "data: [DONE]\n\n", "chat.completion.chunk"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			reqLog := reqlog.New(reqlog.Config{})
			up := newFakeUpstream(t, func(string) (int, string, bool) { return 200, c.body, true })
			h := NewHandler(Config{
				Pool:       testPoolWith(&auth.Auth{UID: "u1", AccessToken: "at1", ExpiresAt: 9999999999}),
				Upstream:   up,
				RequestLog: reqLog,
			})
			rec := doChatRequest(t, h, `{"model":"glm-5.2","messages":[{"role":"user","content":"hi"}],"stream":true}`)
			body := rec.Body.String()
			if !strings.Contains(body, "empty upstream stream") {
				t.Fatalf("非 SSE body 必须走末端空流兜底 error：%s", body)
			}
			if strings.Contains(body, c.mustNotContain) {
				t.Fatalf("非 chat 帧被放大成了 %s（客户端会当正常正文）：%s", c.mustNotContain, body)
			}
			snap := reqLog.Snapshot()
			if snap.Completed != 1 || snap.Recent[0].OK {
				t.Fatalf("空流被记成成功：%+v", snap.Recent)
			}
		})
	}
}

// TestChatNonStreamErrorFrameRotates 200+error 帧属于可重试类时，必须换号重试而不是
// 直接失败：两个账号 → 两次上游调用 → 最终 429。少一次就说明第一个号被当成终结错误，
// 白白浪费一个可用账号。
func TestChatNonStreamErrorFrameRotates(t *testing.T) {
	calls := 0
	up := newFakeUpstream(t, func(string) (int, string, bool) {
		calls++
		return 200, sseErrorFrame, true
	})
	h := NewHandler(Config{
		Pool: testPoolWith(
			&auth.Auth{UID: "u1", AccessToken: "at1", ExpiresAt: 9999999999},
			&auth.Auth{UID: "u2", AccessToken: "at2", ExpiresAt: 9999999999},
		),
		Upstream: up,
	})
	rec := doChatRequest(t, h, `{"model":"glm-5.2","messages":[{"role":"user","content":"hi"}],"stream":false}`)
	if calls != 2 {
		t.Fatalf("upstream calls=%d want 2（可重试 error 帧必须换号重试）", calls)
	}
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("code=%d body=%s want 429", rec.Code, rec.Body)
	}
}

// TestChatStreamErrorFramePreservesGatewayHint 流式 error 帧上附加的 gateway_hint 必须
// 原样透出（11133 这类「原始 payload 才有诊断价值」的 code，丢了 hint 运维就只能猜）。
func TestChatStreamErrorFramePreservesGatewayHint(t *testing.T) {
	raw := `data: {"id":"c1","choices":[{"index":0,"delta":{}}],"error":{"code":11133,"message":"model does not support image input"}}` + "\n\n" + "data: [DONE]\n\n"
	up := newFakeUpstream(t, func(string) (int, string, bool) { return 200, raw, true })
	h := NewHandler(Config{
		Pool:     testPoolWith(&auth.Auth{UID: "u1", AccessToken: "at1", ExpiresAt: 9999999999}),
		Upstream: up,
	})
	rec := doChatRequest(t, h, `{"model":"glm-5.2","messages":[{"role":"user","content":"hi"}],"stream":true}`)
	body := rec.Body.String()
	if !strings.Contains(body, "model does not support image input") {
		t.Fatalf("上游 error.message 被吞：%s", body)
	}
	if !strings.Contains(body, "gateway_hint") {
		t.Fatalf("error 帧没有附加 gateway_hint：%s", body)
	}
}

// TestChatMarkupRepairToToolCalls 上游把工具调用吐成模型原生标记文本（请求没带上
// tools 声明时是链路常态）时，StreamHint 的修复层应还原成结构化 delta.tool_calls。
// 只执行结构化条目的客户端（Codex 等）否则会把标记当普通助手正文写进会话历史。
func TestChatMarkupRepairToToolCalls(t *testing.T) {
	pipe := "\uFF5C\uFF5C"
	markup := "<" + pipe + "DSML" + pipe + " calls>\n" +
		"<" + pipe + "DSML" + pipe + " invoke name=\"shell\">\n" +
		"<" + pipe + "DSML" + pipe + " parameter name=\"command\" string=\"true\">[\"ls\"]</" + pipe + "DSML" + pipe + " parameter>\n" +
		"</" + pipe + "DSML" + pipe + " invoke>\n" +
		"</" + pipe + "DSML" + pipe + " calls>"
	sse := `data: {"id":"c1","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"content":` + jsonQuote(markup) + `}}]}` + "\n\n" +
		`data: {"id":"c1","object":"chat.completion.chunk","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}` + "\n\n" +
		"data: [DONE]\n\n"
	up := newFakeUpstream(t, func(string) (int, string, bool) { return 200, sse, true })
	h := NewHandler(Config{
		Pool:     testPoolWith(&auth.Auth{UID: "u1", AccessToken: "at1", ExpiresAt: 9999999999}),
		Upstream: up,
	})
	rec := doChatRequest(t, h, `{"model":"glm-5.2","messages":[{"role":"user","content":"list"}],"stream":true,"tools":[{"type":"function","function":{"name":"shell","parameters":{"type":"object"}}}]}`)
	body := rec.Body.String()
	if !strings.Contains(body, "tool_calls") {
		t.Fatalf("标记文本没有被还原成结构化 tool_calls：%s", body)
	}
	if strings.Contains(body, "DSML") {
		t.Errorf("原生标记泄漏到出站正文：%s", body)
	}
	if !strings.Contains(body, `"finish_reason":"tool_calls"`) {
		t.Errorf("finish_reason 未改写为 tool_calls：%s", body)
	}
}

// jsonQuote 把字符串编码成 JSON 字符串字面量（含外层引号），供手写 SSE 帧使用。
func jsonQuote(s string) string {
	raw, err := json.Marshal(s)
	if err != nil {
		panic(err)
	}
	return string(raw)
}

// failingWriter 模拟客户端断连：任何 Write 都失败。
type failingWriter struct{ h http.Header }

func (f *failingWriter) Header() http.Header {
	if f.h == nil {
		f.h = http.Header{}
	}
	return f.h
}
func (f *failingWriter) Write([]byte) (int, error) { return 0, errors.New("client gone") }
func (f *failingWriter) WriteHeader(int)           {}

// TestChatClientDisconnectStopsUpstream 客户端断连必须让 StreamHint 立刻停止读上游
// （否则上游 token 继续计费），且账号侧照常记成功——上游帧无恙，人走了不是账号故障。
//
// 断言三件事：
//  1. 归档归 Interrupted（不是 success 也不是 stream_error）——断连必须留在账本里，
//     否则面板完全看不见这次请求。注意 OK 必然是 false：logging.go 的
//     `e.OK = status 2xx && outcome == success`，interrupted 不算成功；
//  2. 账号仍健康（不罚号、不禁用）——上游帧无恙，人走了不是账号故障；
//  3. 上游只被调用一次（写失败回灌后不再继续读上游）。
//
// 必须走 ServeHTTP 而不是直接调 chatCompletions：归档（Begin/Record）挂在 ServeHTTP 上，
// 绕过它就什么都记不到。
func TestChatClientDisconnectStopsUpstream(t *testing.T) {
	reqLog := reqlog.New(reqlog.Config{})
	calls := 0
	up := newFakeUpstream(t, func(string) (int, string, bool) {
		calls++
		return 200, sseOK, true
	})
	p := testPoolWith(&auth.Auth{UID: "u1", AccessToken: "at1", ExpiresAt: 9999999999})
	h := NewHandler(Config{Pool: p, Upstream: up, RequestLog: reqLog})
	presetDynamicModels(t, []upstream.ModelInfo{{ID: "glm-5.2"}, {ID: "deepseek-v3"}})
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions",
		strings.NewReader(`{"model":"glm-5.2","messages":[{"role":"user","content":"hi"}],"stream":true}`))
	req.Header.Set("Content-Type", "application/json")
	h.ServeHTTP(&failingWriter{}, req)

	snap := reqLog.Snapshot()
	if snap.Completed != 1 {
		t.Fatalf("completed=%d want 1（断连也必须归档，否则面板看不见这次请求）", snap.Completed)
	}
	e := snap.Recent[0]
	if e.Outcome != reqlog.OutcomeInterrupted {
		t.Fatalf("outcome=%q want %q（客户端断连不是上游故障，也不是成功）", e.Outcome, reqlog.OutcomeInterrupted)
	}
	// interrupted 归类下 OK 必为 false（见 logging.go 的 e.OK 判定）；这里钉住它，
	// 防止有人把断连改成 success 让面板显示"成功"。
	if e.OK {
		t.Errorf("断连被记成 OK（面板会显示成功）：%+v", e)
	}
	if e.ErrKind != "" {
		t.Errorf("客户端断连不应带失败分类（上游无恙）：err_kind=%q", e.ErrKind)
	}
	if st, ok := p.Status("u1"); ok && st.Disabled {
		t.Errorf("客户端断连不得禁用账号：%+v", st)
	}
	if calls != 1 {
		t.Errorf("upstream calls=%d want 1（写失败必须回灌，不能继续读上游白烧 token）", calls)
	}
}

// TestResponsesEndpointRemoved 移除 Responses API 兼容层后，POST /v1/responses
// 必须落到「未注册路由」——404，且不被请求日志记账。
//
// 记账这条最关键：reqlog.isUpstreamPath 仍然认 /v1/responses（为了读历史归档），
// 如果 tracedRequest 没有摘掉这个路径，每个打过来的旧客户端都会归档一条
// path=/v1/responses 的 4xx 事件，落进 Upstreams["unknown"]，把面板的「上游标注率」
// 分母和「未标注」桶悄悄撑大。
func TestResponsesEndpointRemoved(t *testing.T) {
	reqLog := reqlog.New(reqlog.Config{})
	h := NewHandler(Config{
		Pool:       testPoolWith(&auth.Auth{UID: "u1", AccessToken: "at1", ExpiresAt: 9999999999}),
		Upstream:   newFakeUpstream(t, func(string) (int, string, bool) { return 200, sseOK, true }),
		RequestLog: reqLog,
	})
	req := httptest.NewRequest(http.MethodPost, "/v1/responses",
		strings.NewReader(`{"model":"glm-5.2","input":"hi","stream":true}`))
	req.Header.Set("Content-Type", "application/json")
	res := httptest.NewRecorder()
	h.ServeHTTP(res, req)

	if res.Code != http.StatusNotFound {
		t.Fatalf("status=%d want 404（不再注册该路由）body=%s", res.Code, res.Body)
	}
	if got := reqLog.Snapshot().Completed; got != 0 {
		t.Fatalf("POST /v1/responses 被记进了请求日志 %d 次：会污染上游标注率分母", got)
	}
}
