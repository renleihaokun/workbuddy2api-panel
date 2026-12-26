package server

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
	"github.com/linguo2625469/workbuddy2api-panel/internal/session"
	"github.com/linguo2625469/workbuddy2api-panel/internal/upstream"
)

// buildLargeMultimodalChatBody 构造贴近线上事故形态的多模态长对话请求体：
// 26 张内联 base64 图片（~600 KiB/张，总计 ~16 MiB）+ 40 个工具定义 + 多轮
// assistant.tool_calls / tool 结果历史 + reasoning_content。
func buildLargeMultimodalChatBody(model string, imageCount, imageBytes int) []byte {
	imgPayload := "data:image/jpeg;base64," + strings.Repeat("QUJDREVGR0hJSktMTU5PUFFSU1RVVldYWVo0NTY3ODkw", imageBytes/44+1)[:imageBytes]

	msgs := make([]map[string]any, 0, imageCount*3+2)
	msgs = append(msgs, map[string]any{
		"role":    "system",
		"content": "You are a helpful vision assistant. Inspect images carefully and use tools when needed.",
	})
	for i := 0; i < imageCount; i++ {
		callID := fmt.Sprintf("call_%03d", i)
		msgs = append(msgs,
			map[string]any{
				"role": "user",
				"content": []any{
					map[string]any{"type": "text", "text": fmt.Sprintf("Turn %d: analyze this photo and locate clues.", i)},
					map[string]any{"type": "image_url", "image_url": map[string]any{"url": imgPayload, "detail": "high"}},
				},
			},
			map[string]any{
				"role":              "assistant",
				"content":           "",
				"reasoning_content": fmt.Sprintf("Inspecting visual cues for turn %d.", i),
				"tool_calls": []any{
					map[string]any{
						"id":   callID,
						"type": "function",
						"function": map[string]any{
							"name":      "web_search",
							"arguments": fmt.Sprintf(`{"query":"landmark clue %d"}`, i),
						},
					},
				},
			},
			map[string]any{
				"role":         "tool",
				"tool_call_id": callID,
				"content":      fmt.Sprintf(`{"results":["candidate %d"]}`, i),
			},
		)
	}
	msgs = append(msgs, map[string]any{
		"role":    "user",
		"content": "Summarize the final location deduction.",
	})

	tools := make([]map[string]any, 0, 40)
	for i := 0; i < 40; i++ {
		name := fmt.Sprintf("tool_%02d", i)
		if i == 0 {
			name = "web_search"
		}
		tools = append(tools, map[string]any{
			"type": "function",
			"function": map[string]any{
				"name":        name,
				"description": "Search external knowledge and inspect coordinates.",
				"parameters": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"query": map[string]any{"type": "string", "pattern": "^[a-zA-Z0-9_ -]+$"},
					},
					"required": []string{"query"},
				},
			},
		})
	}

	req := map[string]any{
		"model":    model,
		"stream":   true,
		"messages": msgs,
		"tools":    tools,
		"metadata": map[string]any{"trace_id": "proxy-internal-trace"},
	}
	raw, err := json.Marshal(req)
	if err != nil {
		panic(err)
	}
	return raw
}

func BenchmarkChatCompletionsLargeMultimodal(b *testing.B) {
	payload := buildLargeMultimodalChatBody("cn/deepseek-v4.1-flash", 26, 600*1024)
	b.Logf("payload size = %.2f MiB", float64(len(payload))/(1024*1024))

	acct := &auth.Auth{UID: "u-bench-1", AccessToken: "tok-bench", Nickname: "bench", ExpiresAt: time.Now().Add(time.Hour).Unix()}
	p := testPoolWith(acct)
	u := newFakeUpstream(b, func(authz string) (int, string, bool) {
		return http.StatusOK, sseOK, true
	})
	u.SanitizeFingerprints.Store(true)
	sess := session.New(session.Config{
		Available:         p.AvailableUIDs,
		AvailableForModel: p.AvailableUIDsForModel,
	})
	h := NewHandler(Config{
		Pool:       p,
		Upstream:   u,
		Session:    sess,
		PromptMode: "passthrough",
	})

	b.ReportAllocs()
	b.SetBytes(int64(len(payload)))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(payload))
		req.ContentLength = int64(len(payload))
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			b.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
		}
	}
}

func BenchmarkChatCompletionsLargeMultimodalCustomPrompt(b *testing.B) {
	payload := buildLargeMultimodalChatBody("cn/deepseek-v4.1-flash", 26, 600*1024)

	acct := &auth.Auth{UID: "u-bench-2", AccessToken: "tok-bench", Nickname: "bench", ExpiresAt: time.Now().Add(time.Hour).Unix()}
	p := testPoolWith(acct)
	u := newFakeUpstream(b, func(authz string) (int, string, bool) {
		return http.StatusOK, sseOK, true
	})
	u.SanitizeFingerprints.Store(true)
	sess := session.New(session.Config{
		Available:         p.AvailableUIDs,
		AvailableForModel: p.AvailableUIDsForModel,
	})
	h := NewHandler(Config{
		Pool:       p,
		Upstream:   u,
		Session:    sess,
		PromptMode: "custom",
		PromptText: "Gateway system prompt.",
	})

	b.ReportAllocs()
	b.SetBytes(int64(len(payload)))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(payload))
		req.ContentLength = int64(len(payload))
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			b.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
		}
	}
}

func BenchmarkUpstreamPrepareBodyLargeMultimodal(b *testing.B) {
	payload := buildLargeMultimodalChatBody("deepseek-v4.1-flash", 26, 600*1024)
	b.ReportAllocs()
	b.SetBytes(int64(len(payload)))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		out, _ := upstream.PrepareBodyOptStats(payload, true, nil, nil)
		out, err := upstream.InjectPromptCacheKey(out, "u-bench-1", "conv-1")
		if err != nil || len(out) == 0 {
			b.Fatalf("prepare failed: err=%v len=%d", err, len(out))
		}
	}
}
