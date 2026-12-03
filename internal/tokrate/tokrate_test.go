package tokrate

import (
	"testing"
	"time"
)

func TestTokensPerSecond(t *testing.T) {
	cases := []struct {
		name    string
		tokens  int64
		total   time.Duration
		ttfb    time.Duration
		wantOK  bool
		wantTps float64
	}{
		{"无 TTFB 观测（非流式）按端到端算", 100, 2 * time.Second, 0, true, 50},
		{"扣掉 TTFB：1200ms 里等了 200ms", 100, 1200 * time.Millisecond, 200 * time.Millisecond, true, 100},
		{"TTFB 占总耗时一半", 50, time.Second, 500 * time.Millisecond, true, 100},
		{"TTFB 超过总耗时 → 退回端到端", 100, 100 * time.Millisecond, 500 * time.Millisecond, true, 1000},
		{"TTFB 恰好等于总耗时 → 退回端到端", 100, 100 * time.Millisecond, 100 * time.Millisecond, true, 1000},
		{"扣除后不足 200ms → 退回端到端，不造幻数", 100, 210 * time.Millisecond, 20 * time.Millisecond, true, 100.0 / 0.21},
		{"token 数为负哨兵", -1, time.Second, 0, false, 0},
		{"零耗时", 100, 0, 0, false, 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, ok := TokensPerSecond(c.tokens, c.total, c.ttfb)
			if ok != c.wantOK {
				t.Fatalf("ok=%v want %v", ok, c.wantOK)
			}
			if ok && diff(got, c.wantTps) > 0.01 {
				t.Fatalf("tps=%v want %v", got, c.wantTps)
			}
		})
	}
}

func TestGenerationWindow(t *testing.T) {
	cases := []struct {
		total, ttfb time.Duration
		want        time.Duration
	}{
		{time.Second, 0, time.Second},
		{time.Second, 200 * time.Millisecond, 800 * time.Millisecond},
		{100 * time.Millisecond, 200 * time.Millisecond, 100 * time.Millisecond},
		{210 * time.Millisecond, 20 * time.Millisecond, 210 * time.Millisecond},
	}
	for _, c := range cases {
		if got := GenerationWindow(c.total, c.ttfb); got != c.want {
			t.Errorf("GenerationWindow(%v,%v)=%v want %v", c.total, c.ttfb, got, c.want)
		}
	}
}

func diff(a, b float64) float64 {
	if a > b {
		return a - b
	}
	return b - a
}
