package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
	"github.com/linguo2625469/workbuddy2api-panel/internal/upstream"
)

// 同域全部账号都被 6004/6000 模型级限流时，客户端应看到可重试的 429，
// 而不是把“等重置/换模型”误报成 400 客户端错误。
func TestChatModelRateLimitAllAccountsReturns429(t *testing.T) {
	p := testPoolWith(&auth.Auth{UID: "u1", AccessToken: "at1", ExpiresAt: 9999999999})
	until := time.Now().Add(time.Hour)
	p.CooldownSoftForModel("u1", time.Hour, until, "glm-5.3", "6004 model rate limit")
	h := NewHandler(Config{Pool: p, Upstream: upstreamForSearchTests()})
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions",
		strings.NewReader(`{"model":"glm-5.3","messages":[{"role":"user","content":"hi"}]}`))
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("code=%d want 429 body=%s", rec.Code, rec.Body)
	}
	if !strings.Contains(rec.Body.String(), "rate_limit_exceeded") {
		t.Fatalf("body=%s want rate_limit_exceeded", rec.Body)
	}
	if rec.Header().Get("Retry-After") == "" {
		t.Fatalf("model rate limit must carry Retry-After: %s", rec.Header())
	}
}

// 仅用于“不应访问上游”的模型阻塞用例；若真的调用上游，测试会明确失败。
func upstreamForSearchTests() *upstream.Client {
	return &upstream.Client{
		HTTP: &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			panic("upstream must not be called for a pre-existing model cooldown")
		})},
		ChatBaseCN: "https://fake.example",
	}
}

// 11102/11158 是确定性的模型不可用/无权限，仍应是 400 model_unavailable；
// 只有 6004/6000 模型限流才是可重试的 429。
func TestChatModelUnavailableAllAccountsReturns400(t *testing.T) {
	for _, reason := range []string{
		"11102 model service info not found",
		"11158 model is not allowed for user type",
	} {
		t.Run(reason[:5], func(t *testing.T) {
			p := testPoolWith(&auth.Auth{UID: "u1", AccessToken: "at1", ExpiresAt: 9999999999})
			p.BlockModelBackoff("u1", "glm-5.3", reason)
			h := NewHandler(Config{Pool: p, Upstream: upstreamForSearchTests()})
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions",
				strings.NewReader(`{"model":"glm-5.3","messages":[{"role":"user","content":"hi"}]}`))
			h.ServeHTTP(rec, req)
			if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "model_unavailable") {
				t.Fatalf("reason=%q code=%d body=%s", reason, rec.Code, rec.Body)
			}
		})
	}
}

// 不同账号分别处于模型限流与模型不可用时，整池仍然可重试：按 mixed 返回 429。
func TestChatModelMixedLockReturns429(t *testing.T) {
	p := testPoolWith(
		&auth.Auth{UID: "u1", AccessToken: "at1", ExpiresAt: 9999999999},
		&auth.Auth{UID: "u2", AccessToken: "at2", ExpiresAt: 9999999999},
	)
	until := time.Now().Add(time.Hour)
	p.CooldownSoftForModel("u1", time.Hour, until, "glm-5.3", "6004 model rate limit")
	p.BlockModelBackoff("u2", "glm-5.3", "11102 model service info not found")
	h := NewHandler(Config{Pool: p, Upstream: upstreamForSearchTests()})
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions",
		strings.NewReader(`{"model":"glm-5.3","messages":[{"role":"user","content":"hi"}]}`))
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusTooManyRequests || !strings.Contains(rec.Body.String(), "rate_limit_exceeded") {
		t.Fatalf("code=%d body=%s", rec.Code, rec.Body)
	}
	if rec.Header().Get("Retry-After") == "" {
		t.Fatalf("mixed model lock must carry Retry-After: %s", rec.Header())
	}
}

// MaxRotate=1 时最后一跳 6004 之后没有下一轮选号，仍必须按全池模型限流
// 返回 429，不能落回默认 no_healthy_account / 400。
func TestChatModelRateLimitLastAttemptWithSingleRotate(t *testing.T) {
	p := testPoolWith(&auth.Auth{UID: "u1", AccessToken: "at1", ExpiresAt: 9999999999})
	up := newFakeUpstream(t, func(string) (int, string, bool) {
		return http.StatusTooManyRequests, `{"code":6004,"msg":"model rate limit","retry_after":45}`, false
	})
	h := NewHandler(Config{Pool: p, Upstream: up, MaxRotate: 1})
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions",
		strings.NewReader(`{"model":"glm-5.3","messages":[{"role":"user","content":"hi"}]}`))
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusTooManyRequests || !strings.Contains(rec.Body.String(), "rate_limit_exceeded") {
		t.Fatalf("code=%d body=%s", rec.Code, rec.Body)
	}
}
