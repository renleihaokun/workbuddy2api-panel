package outbound

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestStripProxyHeadersRemovesProxyFamilies(t *testing.T) {
	h := make(http.Header)
	for k, v := range map[string]string{
		"Forwarded":                "for=203.0.113.9",
		"X-Forwarded-For":          "203.0.113.9",
		"X-Forwarded-Proto":        "https",
		"X-Real-IP":                "203.0.113.9",
		"X-Client-IP":              "203.0.113.9",
		"CF-Connecting-IP":         "203.0.113.9",
		"X-Envoy-External-Address": "203.0.113.9",
		"Via":                      "edge",
		"Proxy-Connection":         "keep-alive",
		"X-Request-Start":          "1",
		// 官方客户端头必须保留。
		"X-Client-Version":  "5.11.3",
		"X-Client-Platform": "windows",
		"X-Client-Product":  "WorkBuddy",
		"X-Trace-ID":        "0123456789abcdef0123456789abcdef",
		"X-Conversation-ID": "01234567-89ab-7def-8123-456789abcdef",
	} {
		h.Set(k, v)
	}

	if got := StripProxyHeaders(h); got != 10 {
		t.Fatalf("removed=%d, want 10; headers=%v", got, h)
	}
	for _, key := range []string{"Forwarded", "X-Forwarded-For", "X-Forwarded-Proto", "X-Real-IP", "X-Client-IP", "CF-Connecting-IP", "X-Envoy-External-Address", "Via", "Proxy-Connection", "X-Request-Start"} {
		if got := h.Get(key); got != "" {
			t.Errorf("%s 未删除: %q", key, got)
		}
	}
	for _, key := range []string{"X-Client-Version", "X-Client-Platform", "X-Client-Product", "X-Trace-ID", "X-Conversation-ID"} {
		if got := h.Get(key); got == "" {
			t.Errorf("官方头 %s 被误删", key)
		}
	}
}

func TestGuardTransportStripsBeforeNextRoundTrip(t *testing.T) {
	var got http.Header
	next := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		got = r.Header.Clone()
		return &http.Response{
			StatusCode: http.StatusOK,
			Body:       io.NopCloser(strings.NewReader("ok")),
			Header:     make(http.Header),
		}, nil
	})
	tr := NewGuardTransport(next)
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, "https://upstream.example/v2/chat/completions", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-Forwarded-For", "203.0.113.9")
	req.Header.Set("X-Real-IP", "203.0.113.9")
	req.Header.Set("X-Client-Version", "5.11.3")
	req.Header.Set("X-Trace-ID", "0123456789abcdef0123456789abcdef")

	resp, err := tr.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if got.Get("X-Forwarded-For") != "" || got.Get("X-Real-IP") != "" {
		t.Fatalf("代理头到达 next: %v", got)
	}
	if got.Get("X-Client-Version") != "5.11.3" || got.Get("X-Trace-ID") == "" {
		t.Fatalf("官方头被误删: %v", got)
	}
	// 原始请求不能被 GuardTransport 修改。
	if req.Header.Get("X-Forwarded-For") == "" || req.Header.Get("X-Real-IP") == "" {
		t.Fatal("GuardTransport 不应原地修改调用方 Header")
	}
}

func TestStripProxyHeadersNilSafe(t *testing.T) {
	if got := StripProxyHeaders(nil); got != 0 {
		t.Fatalf("nil removed=%d", got)
	}
}

func TestCheckRedirectRejectsCrossOrigin(t *testing.T) {
	base, _ := http.NewRequest(http.MethodGet, "https://upstream.example/a", nil)
	same, _ := http.NewRequest(http.MethodGet, "https://upstream.example/b", nil)
	cross, _ := http.NewRequest(http.MethodGet, "https://attacker.example/steal", nil)
	downgrade, _ := http.NewRequest(http.MethodGet, "http://upstream.example/plain", nil)
	via := []*http.Request{base}
	if err := CheckRedirect(same, via); err != nil {
		t.Fatalf("same-origin redirect should be allowed: %v", err)
	}
	if err := CheckRedirect(cross, via); !errors.Is(err, http.ErrUseLastResponse) {
		t.Fatalf("cross-origin redirect err=%v, want ErrUseLastResponse", err)
	}
	if err := CheckRedirect(downgrade, via); !errors.Is(err, http.ErrUseLastResponse) {
		t.Fatalf("scheme downgrade err=%v, want ErrUseLastResponse", err)
	}
}
