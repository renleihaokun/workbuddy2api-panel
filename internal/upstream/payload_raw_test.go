package upstream

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
	"github.com/linguo2625469/workbuddy2api-panel/internal/jsonraw"
)

// referencePrepareBodyLegacy 用原 map[string]any 管线计算参考输出，校验零拷贝
// payload_raw 管线在复杂组合请求上语义 100% 等价。
func referencePrepareBodyLegacy(t *testing.T, src []byte, sanitize bool, efforts map[string][]string, defaultEfforts map[string]string) ([]byte, RewriteStats) {
	t.Helper()
	var stats RewriteStats
	var obj map[string]any
	if err := json.Unmarshal(src, &obj); err != nil {
		t.Fatalf("legacy unmarshal: %v", err)
	}
	obj["stream"] = true
	translateMaxCompletionTokens(obj)
	clampGPTMinMaxTokens(obj)
	if _, has := obj["stream_options"]; !has {
		obj["stream_options"] = map[string]any{"include_usage": true}
	}
	normalizeToolChoice(obj)
	normalizeToolPatterns(obj)
	stats.RoleNormalized = normalizeRoles(obj)
	normalizeImageURL(obj)
	dropReasoningContentParts(obj)
	if msgs, ok := obj["messages"].([]any); ok {
		msgs, _ = mergeAdjacentToolCalls(msgs)
		msgs, _ = repackToolResultBlocks(msgs)
		msgs, _ = cleanupOrphanToolCalls(msgs)
		obj["messages"] = msgs
	}
	modelName, _ := obj["model"].(string)
	injectThinking(obj, lookupDefaultEffort(defaultEfforts, modelName))
	normalizeReasoningEffort(obj, efforts)
	backfillReasoningContent(obj)
	if sanitize {
		if msgs, ok := obj["messages"].([]any); ok {
			stats.Sanitized = sanitizeMessagesCount(msgs)
		}
	}
	out, err := marshalBodyJSON(obj)
	if err != nil {
		t.Fatalf("legacy marshal: %v", err)
	}
	return out, stats
}

func TestPrepareBodyOptStatsEquivalenceWithReference(t *testing.T) {
	payload := []byte(`{
		"model": "deepseek-v4.1-flash",
		"stream": false,
		"max_completion_tokens": 4096,
		"reasoning_effort": "max",
		"tool_choice": {"type": "function", "function": {"name": "search_tool"}},
		"tools": [
			{
				"type": "function",
				"function": {
					"name": "search_tool",
					"parameters": {
						"type": "object",
						"properties": {
							"runId": {"type": "string", "pattern": "^agent\\_run\\_[0-9]+$"}
						},
						"patternProperties": {
							"^key\\_prefix": {"type": "string"}
						}
					}
				}
			}
		],
		"messages": [
			{"role": "developer", "content": "You are an AI agent powered by DeepSeek Harness. Discuss 11128."},
			{"role": "user", "content": [
				{"type": "text", "text": "Keep 11128 and DeepSeek Harness untouched in user msg"},
				{"type": "image_url", "image_url": "data:image/png;base64,AAAA"},
				{"type": "image_url", "image_url": {"url": "data:image/jpeg;base64,BBBB", "detail": "high"}}
			]},
			{"role": "assistant", "content": [{"type": "reasoning_text", "text": "drop me"}]},
			{"role": "assistant", "content": []},
			{"role": "assistant", "content": null, "reasoning_content": "plan A 11128", "tool_calls": [
				{"id": "c1", "type": "function", "function": {"name": "search_tool", "arguments": "{\"q\":\"11128\"}"}}
			]},
			{"role": "assistant", "content": "", "reasoning_content": "plan B", "tool_calls": [
				{"id": "c2", "type": "function", "function": {"name": "search_tool", "arguments": "{}"}},
				{"id": "c_orphan", "type": "function", "function": {"name": "search_tool", "arguments": "{}"}},
				{"id": "c_empty", "type": "function", "function": {"name": "   ", "arguments": "{}"}}
			]},
			{"role": "tool", "tool_call_id": "c1", "content": "user/tool 11128 preserved"},
			{"role": "system", "content": "<image_resize_notice>resized</image_resize_notice>"},
			{"role": "tool", "tool_call_id": "c2", "content": "result 2"},
			{"role": "tool", "tool_call_id": "c_empty", "content": "should drop with empty name"},
			{"role": "tool", "tool_call_id": "c_dangling", "content": "orphan result"},
			{"role": "assistant", "content": "", "tool_calls": [
				{"id": "c3", "type": "function", "function": {"name": "search_tool", "arguments": "{}"}}
			]},
			{"role": "assistant", "content": "Calling tool c3 now"},
			{"role": "tool", "tool_call_id": "c3", "content": "result 3"}
		]
	}`)

	efforts := map[string][]string{"deepseek-v4.1-flash": {"low", "high"}}
	defaults := map[string]string{"deepseek-v4.1-flash": "high"}

	wantBytes, wantStats := referencePrepareBodyLegacy(t, payload, true, efforts, defaults)
	gotBytes, gotStats := PrepareBodyOptStats(payload, true, efforts, defaults)

	if gotStats != wantStats {
		t.Fatalf("stats mismatch: got=%+v want=%+v", gotStats, wantStats)
	}
	var wantVal, gotVal any
	if err := json.Unmarshal(wantBytes, &wantVal); err != nil {
		t.Fatalf("unmarshal want: %v", err)
	}
	if err := json.Unmarshal(gotBytes, &gotVal); err != nil {
		t.Fatalf("unmarshal got: %v (%s)", err, gotBytes)
	}
	if !reflect.DeepEqual(gotVal, wantVal) {
		t.Fatalf("prepared body mismatch:\ngot =%s\nwant=%s", gotBytes, wantBytes)
	}
	// HTML literals must remain unescaped.
	if !strings.Contains(string(gotBytes), "<image_resize_notice>resized</image_resize_notice>") {
		t.Fatalf("HTML literals escaped unexpectedly: %s", gotBytes)
	}
}

func TestPrepareBodyBytesMatchesSeparateCallsAndStripsIdentity(t *testing.T) {
	src := []byte(`{
		"model": "gpt-6-sol",
		"max_tokens": 8,
		"conversation_id": "secret-conv-1",
		"trace_id": "secret-trace-1",
		"client_ip": "198.51.100.7",
		"metadata": {"conversation_id": "secret-meta-conv", "proxy": "edge"},
		"messages": [
			{"role": "user", "content": [{"type": "image_url", "image_url": {"url": "data:image/png;base64,QUJD"}}]}
		]
	}`)
	c := New()
	c.SanitizeFingerprints.Store(true)

	// Reference: PrepareBodyOptStats -> InjectPromptCacheKey -> ensureConsoleSystem
	ref, _ := PrepareBodyOptStats(src, true, nil, nil)
	ref, err := InjectPromptCacheKey(ref, "uid-123456789", "fallback-conv")
	if err != nil {
		t.Fatal(err)
	}
	ref = ensureConsoleSystem(ref)

	got, err := c.prepareBodyBytes(src, "global", "uid-123456789", "fallback-conv", true)
	if err != nil {
		t.Fatal(err)
	}

	for _, secret := range []string{"secret-conv-1", "secret-trace-1", "198.51.100.7", "secret-meta-conv", "edge"} {
		if strings.Contains(string(got), secret) {
			t.Fatalf("identity secret %q leaked: %s", secret, got)
		}
	}
	var wantVal, gotVal any
	_ = json.Unmarshal(ref, &wantVal)
	if err := json.Unmarshal(got, &gotVal); err != nil {
		t.Fatalf("unmarshal got: %v", err)
	}
	if !reflect.DeepEqual(gotVal, wantVal) {
		t.Fatalf("merged prepareBodyBytes mismatch:\ngot =%s\nwant=%s", got, ref)
	}
}

func TestGPTClampMinMaxTokensWithNullUntouched(t *testing.T) {
	src := []byte(`{"model":"gpt-6-sol","max_tokens":null,"messages":[{"role":"user","content":"hi"}]}`)
	out, _ := PrepareBodyOptStats(src, false, nil, nil)
	var obj map[string]any
	if err := json.Unmarshal(out, &obj); err != nil {
		t.Fatal(err)
	}
	if obj["max_tokens"] != nil {
		t.Fatalf("max_tokens=null must not be clamped, got %#v", obj["max_tokens"])
	}
}

func TestChatStreamContextCanceledSkipsUpstream(t *testing.T) {
	var hits atomic.Int32
	c := &Client{
		HTTP: &http.Client{Transport: rawTestRTFunc(func(r *http.Request) (*http.Response, error) {
			hits.Add(1)
			t.Errorf("upstream HTTP must not be called when ctx is already canceled")
			return nil, context.Canceled
		})},
		ChatBaseCN: "https://fake.example",
	}
	acct := &auth.Auth{UID: "u-cancel", AccessToken: "tok"}
	body := []byte(`{"model":"deepseek-v4.1-flash","messages":[{"role":"user","content":"hi"}]}`)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	if _, _, _, err := c.ChatStreamContext(ctx, acct, body, ChatMeta{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("ChatStreamContext err = %v, want context.Canceled", err)
	}
	rawObj, err := jsonraw.SplitObject(body)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := c.ChatStreamContextObject(ctx, acct, rawObj, nil, false, ChatMeta{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("ChatStreamContextObject err = %v, want context.Canceled", err)
	}
	if hits.Load() != 0 {
		t.Fatalf("expected 0 upstream hits, got %d", hits.Load())
	}
}

type rawTestRTFunc func(*http.Request) (*http.Response, error)

func (f rawTestRTFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestDoChatStreamUsesReleasableBodyWithoutGetBody(t *testing.T) {
	var seenGetBodyNil bool
	var seenContentLength int64
	var seenBody []byte
	var rb *releasableBytesBody

	c := &Client{
		HTTP: &http.Client{Transport: rawTestRTFunc(func(r *http.Request) (*http.Response, error) {
			seenGetBodyNil = r.GetBody == nil
			seenContentLength = r.ContentLength
			rb, _ = r.Body.(*releasableBytesBody)
			var err error
			seenBody, err = io.ReadAll(r.Body)
			if err != nil {
				return nil, err
			}
			_ = r.Body.Close()
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
				Body:       io.NopCloser(strings.NewReader("data: [DONE]\n\n")),
			}, nil
		})},
		ChatBaseCN: "https://fake.example",
	}
	acct := &auth.Auth{UID: "u-rel", AccessToken: "tok"}
	in := []byte(`{"model":"deepseek-v4.1-flash","messages":[{"role":"user","content":"hello"}]}`)
	rc, status, _, err := c.ChatStreamContext(context.Background(), acct, in, ChatMeta{})
	if err != nil || status != http.StatusOK {
		t.Fatalf("ChatStreamContext status=%d err=%v", status, err)
	}
	_ = rc.Close()

	if !seenGetBodyNil {
		t.Fatalf("req.GetBody must be nil so prepared buffer is not pinned during SSE streaming")
	}
	if seenContentLength != int64(len(seenBody)) || len(seenBody) == 0 {
		t.Fatalf("ContentLength=%d len(seenBody)=%d", seenContentLength, len(seenBody))
	}
	if rb == nil {
		t.Fatalf("expected *releasableBytesBody")
	}
	rb.mu.Lock()
	bufNil := rb.buf == nil
	rb.mu.Unlock()
	if !bufNil {
		t.Fatalf("releasableBytesBody.Close must clear underlying buf reference")
	}
}
