package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// TestErrorEnvelopes 固定三种协议的错误体字段，防止后续改端点时又出现
// “同一状态码在不同路由返回不同 type/code”的漂移。
func TestErrorEnvelopes(t *testing.T) {
	t.Run("openai", func(t *testing.T) {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
		writeOpenAIErrorParam(rec, req, http.StatusBadRequest, "invalid_request", "model", "bad model")

		if rec.Code != http.StatusBadRequest {
			t.Fatalf("status=%d", rec.Code)
		}
		var body struct {
			Error struct {
				Message string `json:"message"`
				Type    string `json:"type"`
				Param   string `json:"param"`
				Code    string `json:"code"`
			} `json:"error"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		if body.Error.Type != "invalid_request_error" || body.Error.Code != "invalid_request" || body.Error.Param != "model" {
			t.Fatalf("openai error=%+v", body.Error)
		}
	})

	t.Run("anthropic", func(t *testing.T) {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/v1/search/messages", nil)
		req = req.WithContext(context.WithValue(req.Context(), requestIDKey{}, "req-test"))
		writeAnthropicError(rec, req, http.StatusTooManyRequests, "rate_limit_exceeded", "query", "slow down", "retry later")

		var body struct {
			Type      string `json:"type"`
			RequestID string `json:"request_id"`
			Error     struct {
				Type    string `json:"type"`
				Message string `json:"message"`
				Details struct {
					ErrorCode   string `json:"error_code"`
					Param       string `json:"param"`
					GatewayHint string `json:"gateway_hint"`
				} `json:"details"`
			} `json:"error"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		if body.Type != "error" || body.RequestID != "req-test" || body.Error.Type != "rate_limit_error" ||
			body.Error.Details.ErrorCode != "rate_limit_exceeded" || body.Error.Details.Param != "query" ||
			body.Error.Details.GatewayHint != "retry later" {
			t.Fatalf("anthropic error=%+v", body)
		}
	})

	t.Run("deepseek", func(t *testing.T) {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/v1/tools/search", nil)
		writeDeepSeekError(rec, req, http.StatusBadRequest, "unsupported_parameter", "need_content", "not supported", "", 0)

		var body struct {
			Error struct {
				Message     string `json:"message"`
				Type        string `json:"type"`
				Param       string `json:"param"`
				Code        string `json:"code"`
				GatewayCode string `json:"gateway_code"`
			} `json:"error"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		if body.Error.Type != "invalid_request_error" || body.Error.Code != "invalid_request_error" ||
			body.Error.Param != "need_content" || body.Error.GatewayCode != "unsupported_parameter" {
			t.Fatalf("deepseek error=%+v", body.Error)
		}
	})
}

// TestErrorRetryAfterRoundsUp 等待时间只放标准响应头，并按秒向上取整；
// 0/负数不写头，避免客户端把未知等待时间误读成 0 秒。
func TestErrorRetryAfterRoundsUp(t *testing.T) {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/v1/search", nil)
	writeClientError(rec, req, protocolOpenAI, http.StatusTooManyRequests, "rate_limit_exceeded", "", "slow", "", 1500*time.Millisecond)
	if got := rec.Header().Get("Retry-After"); got != "2" {
		t.Fatalf("Retry-After=%q want 2", got)
	}

	rec = httptest.NewRecorder()
	writeClientError(rec, req, protocolOpenAI, http.StatusTooManyRequests, "rate_limit_exceeded", "", "slow", "", 0)
	if got := rec.Header().Get("Retry-After"); got != "" {
		t.Fatalf("Retry-After=%q want empty", got)
	}
}
