package server

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
	"github.com/linguo2625469/workbuddy2api-panel/internal/pool"
	"github.com/linguo2625469/workbuddy2api-panel/internal/reqlog"
	"github.com/linguo2625469/workbuddy2api-panel/internal/upstream"
)

// withChatBodyLimit 临时下调请求体上限（生产恒 64 MiB），测试结束自动还原。
// 包内测试没有 t.Parallel，改全局 var 不会与其他用例交叉。
func withChatBodyLimit(t *testing.T, n int64) {
	t.Helper()
	old := maxChatBodyBytes
	maxChatBodyBytes = n
	t.Cleanup(func() { maxChatBodyBytes = old })
}

// newBareHandler 空账号池的 handler：足以覆盖「读 body 阶段」的所有分支
// （越限在读之前就返回，限内则落到选号失败的 503）。
func newBareHandler() *Handler {
	return NewHandler(Config{Pool: pool.New(""), Upstream: upstream.New()})
}

// TestChatBodyLimitRejectsOversize 越限必须 413 + request_too_large，且不落到上游。
func TestChatBodyLimitRejectsOversize(t *testing.T) {
	withChatBodyLimit(t, 1024)
	h := newBareHandler()

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions",
		strings.NewReader(strings.Repeat("x", 4096)))
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("status = %d, want 413; body=%s", rec.Code, rec.Body.String())
	}
	var e struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &e); err != nil {
		t.Fatalf("decode error envelope: %v", err)
	}
	if e.Error.Code != "request_too_large" {
		t.Errorf("error.code = %q, want request_too_large", e.Error.Code)
	}
}

// TestChatBodyLimitAllowsUnderLimit 限内请求不受安全网影响（空池 → 503，不是 413）。
func TestChatBodyLimitAllowsUnderLimit(t *testing.T) {
	withChatBodyLimit(t, 1<<20)
	h := newBareHandler()

	body := `{"model":"glm-5.2","messages":[{"role":"user","content":"hi"}]}`
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body))
	h.ServeHTTP(rec, req)

	if rec.Code == http.StatusRequestEntityTooLarge {
		t.Fatalf("限内请求被 413：%s", rec.Body.String())
	}
}

// TestResponsesEndpointGone 移除 Responses API 兼容层后，POST /v1/responses 既不再
// 走 64 MiB 安全网（未注册路由，直接 404），也不会被请求日志记账——后者见
// chat_errorframe_test.go 的 TestResponsesEndpointRemoved 及其注释。
func TestResponsesEndpointGone(t *testing.T) {
	withChatBodyLimit(t, 512)
	h := newBareHandler()

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/v1/responses",
		strings.NewReader(strings.Repeat("x", 4096)))
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404; body=%s", rec.Code, rec.Body.String())
	}
}

// TestMessagesBodyLimitRejectsOversize 搜索端点超限回 413，而不是被 LimitReader
// 截断后再报「body must be a JSON object」那种误导性 400。
func TestMessagesBodyLimitRejectsOversize(t *testing.T) {
	h := newBareHandler()

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/v1/search/messages",
		strings.NewReader(strings.Repeat("x", messagesBodyLimit+1024)))
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("status = %d, want 413; body=%s", rec.Code, rec.Body.String())
	}
}

// TestMaxChatBodyBytesStays64MiB 明确守卫聊天请求体安全网保持 64 MiB（不靠下调上限掩盖内存放大）。
func TestMaxChatBodyBytesStays64MiB(t *testing.T) {
	if maxChatBodyBytes != 64<<20 {
		t.Fatalf("maxChatBodyBytes = %d, want %d (64 MiB)", maxChatBodyBytes, 64<<20)
	}
}

type panicOnReadBody struct{ reads atomic.Int32 }

func (b *panicOnReadBody) Read([]byte) (int, error) {
	b.reads.Add(1)
	return 0, io.EOF
}
func (b *panicOnReadBody) Close() error { return nil }

// TestChatBodyLimitFastRejectsContentLengthWithoutReading 已知 Content-Length 超限时直接 413，
// 零读入、零大块内存分配。
func TestChatBodyLimitFastRejectsContentLengthWithoutReading(t *testing.T) {
	withChatBodyLimit(t, 1024)
	h := newBareHandler()

	pb := &panicOnReadBody{}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", pb)
	req.ContentLength = 2048
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("status = %d, want 413; body=%s", rec.Code, rec.Body.String())
	}
	if pb.reads.Load() != 0 {
		t.Fatalf("oversize Content-Length must reject before reading body, reads=%d", pb.reads.Load())
	}
	if got := rec.Header().Get("Connection"); got != "close" {
		t.Fatalf("oversize Content-Length fast-reject Connection=%q want close", got)
	}
}

// TestChatBodyLimitSpoofedContentLengthDoesNotPreallocate 伪造 64 MiB Content-Length 但发送
// 0 字节时，不得按声明值盲目预分配 64 MiB，实收 0 字节仅分配小块首 slab。
func TestChatBodyLimitSpoofedContentLengthDoesNotPreallocate(t *testing.T) {
	h := newBareHandler()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", io.NopCloser(strings.NewReader("")))
	req.ContentLength = maxChatBodyBytes // 64 MiB spoofed header, 0 body bytes
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400; body=%s", rec.Code, rec.Body.String())
	}
	// Verify readBodyLimited directly allocates far below maxChatBodyBytes on spoofed header.
	req2 := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", io.NopCloser(strings.NewReader("")))
	req2.ContentLength = maxChatBodyBytes
	b, err := readBodyLimited(httptest.NewRecorder(), req2)
	if err != nil {
		t.Fatalf("readBodyLimited err: %v", err)
	}
	if cap(b) > 256*1024 {
		t.Fatalf("spoofed 64 MiB Content-Length pre-allocated cap=%d bytes", cap(b))
	}
}

// TestChatBodyLimitChunkedReadsAndEnforcesLimit 覆盖 ContentLength=-1（chunked）的小包、
// 跨多 slab 大包（>512 KiB）与超限 413 三种路径。
func TestChatBodyLimitChunkedReadsAndEnforcesLimit(t *testing.T) {
	// 1. 跨 slab 大包（~1.1 MiB）：限内正常进入下游（空池→503，非 413/400）。
	bigMsg := strings.Repeat("A", 1100*1024)
	bigBody := `{"model":"deepseek-v4.1-flash","messages":[{"role":"user","content":"` + bigMsg + `"}]}`
	h := newBareHandler()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", io.NopCloser(strings.NewReader(bigBody)))
	req.ContentLength = -1
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("chunked large valid body: status=%d want 503; body=%s", rec.Code, rec.Body.String())
	}

	// 2. 超限 chunked 包：回 413 request_too_large。
	withChatBodyLimit(t, 600*1024)
	rec2 := httptest.NewRecorder()
	req2 := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", io.NopCloser(strings.NewReader(bigBody)))
	req2.ContentLength = -1
	h.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("chunked oversize body: status=%d want 413; body=%s", rec2.Code, rec2.Body.String())
	}
}

// TestChatCompletionsCanceledContextSkipsUpstream 客户端已断连时，handler 必须短路，
// 不解析巨型 JSON、不打上游，并按 OutcomeInterrupted 记账。
func TestChatCompletionsCanceledContextSkipsUpstream(t *testing.T) {
	var upstreamHits atomic.Int32
	acct := &auth.Auth{UID: "u-cancel-1", AccessToken: "tok", ExpiresAt: time.Now().Add(time.Hour).Unix()}
	p := testPoolWith(acct)
	u := newFakeUpstream(t, func(string) (int, string, bool) {
		upstreamHits.Add(1)
		return http.StatusOK, sseOK, true
	})
	rl := reqlog.New(reqlog.Config{})
	h := NewHandler(Config{Pool: p, Upstream: u, RequestLog: rl})

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	pb := &panicOnReadBody{}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", pb).WithContext(ctx)
	req.ContentLength = 32 << 20
	h.ServeHTTP(rec, req)

	if pb.reads.Load() != 0 {
		t.Fatalf("canceled request must short-circuit before reading body, reads=%d", pb.reads.Load())
	}
	if upstreamHits.Load() != 0 {
		t.Fatalf("canceled request hit upstream %d times", upstreamHits.Load())
	}
	events := rl.Snapshot().Recent
	if len(events) != 1 || events[0].Outcome != reqlog.OutcomeInterrupted {
		t.Fatalf("expected 1 interrupted event, got %+v", events)
	}
}

// TestChatCompletionsLargeMultimodalEndToEndSemantics 验证零拷贝改造后：
//   - cn/ 前缀剥离 + custom prompt 改写 + 身份字段清洗 + prompt_cache_key 注入；
//   - 11-128 触发 SystemAsUser 搬移重试时，<instructions> 未被 HTML 转义且全部图片字节完整保留；
//   - global 域缺首条 system 时正确补兜底 system。
func TestChatCompletionsLargeMultimodalEndToEndSemantics(t *testing.T) {
	imgA := "data:image/jpeg;base64," + strings.Repeat("QUJD", 2000)
	imgB := "data:image/png;base64," + strings.Repeat("WXYZ", 2000)
	inBody := `{
		"model": "cn/deepseek-v4.1-flash",
		"stream": true,
		"conversation_id": "conv-secret-xyz",
		"metadata": {"trace_id": "edge-trace-secret"},
		"messages": [
			{"role": "system", "content": "Client system prompt with <tag> & detail"},
			{"role": "user", "content": [
				{"type": "text", "text": "Photo 1"},
				{"type": "image_url", "image_url": {"url": "` + imgA + `"}}
			]},
			{"role": "user", "content": [
				{"type": "text", "text": "Photo 2"},
				{"type": "image_url", "image_url": {"url": "` + imgB + `"}}
			]}
		]
	}`

	var seenBodies [][]byte
	acct := &auth.Auth{UID: "u-mm-1", AccessToken: "tok", ExpiresAt: time.Now().Add(time.Hour).Unix()}
	p := testPoolWith(acct)
	u := &upstream.Client{
		HTTP: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			raw, _ := io.ReadAll(r.Body)
			seenBodies = append(seenBodies, raw)
			if len(seenBodies) == 1 {
				return &http.Response{
					StatusCode: http.StatusBadRequest,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(strings.NewReader(`{"code":11128,"msg":"Illegal API invocation from an unapproved channel"}`)),
				}, nil
			}
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
				Body:       io.NopCloser(strings.NewReader(sseOK)),
			}, nil
		})},
		ChatBaseCN:    "https://fake.example",
		BillingBaseCN: "https://fake.example",
	}
	u.SanitizeFingerprints.Store(true)

	h := NewHandler(Config{
		Pool:                 p,
		Upstream:             u,
		PromptMode:           "passthrough",
		SystemAsUserFallback: true,
	})

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader([]byte(inBody)))
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	if len(seenBodies) != 2 {
		t.Fatalf("expected 2 upstream attempts (initial + systemAsUser retry), got %d", len(seenBodies))
	}
	for idx, raw := range seenBodies {
		s := string(raw)
		for _, secret := range []string{"conv-secret-xyz", "edge-trace-secret", `"metadata"`} {
			if strings.Contains(s, secret) {
				t.Fatalf("attempt %d leaked %s", idx+1, secret)
			}
		}
		if !strings.Contains(s, imgA) || !strings.Contains(s, imgB) {
			t.Fatalf("attempt %d corrupted base64 image payload", idx+1)
		}
		var obj map[string]any
		if err := json.Unmarshal(raw, &obj); err != nil {
			t.Fatalf("attempt %d invalid json: %v", idx+1, err)
		}
		if obj["model"] != "deepseek-v4.1-flash" {
			t.Fatalf("attempt %d model=%v want bare deepseek-v4.1-flash", idx+1, obj["model"])
		}
		if ck, _ := obj["prompt_cache_key"].(string); !strings.HasPrefix(ck, "wb2a-u-mm-1-") {
			t.Fatalf("attempt %d prompt_cache_key=%q", idx+1, ck)
		}
	}
	// Attempt 2 must have moved system into first user with unescaped <instructions> and neutral system at index 0.
	wantSnippet := `<instructions>\nClient system prompt with <tag> & detail\n</instructions>`
	if !strings.Contains(string(seenBodies[1]), wantSnippet) {
		t.Fatalf("attempt 2 missing unescaped <instructions> block: %s", seenBodies[1][:min(len(seenBodies[1]), 600)])
	}
	if strings.Contains(string(seenBodies[1]), `\u003cinstructions\u003e`) {
		t.Fatalf("attempt 2 unexpectedly HTML-escaped <instructions>")
	}
}
