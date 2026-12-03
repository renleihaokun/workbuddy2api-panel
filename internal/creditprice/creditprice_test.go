package creditprice

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func observeTriple(l *Ledger, at time.Time, count int, coef [3]float64, seed *uint64) {
	for i := 0; i < count; i++ {
		miss := int64(100_000 + int(lcg(seed)*900_000))
		hit := int64(lcg(seed) * 2_000_000)
		out := int64(1_000 + int(lcg(seed)*200_000))
		credit := (float64(miss)*coef[0] + float64(hit)*coef[1] + float64(out)*coef[2]) / 1e6
		l.Observe(Sample{
			Time: at, Realm: "cn", Model: "test-model",
			PromptTokens: miss + hit, CompletionTokens: out,
			CacheHitTokens: hit, HasCacheTokens: true,
			Credit: credit, HasCredit: true,
		})
	}
}

func dayAt(y int, m time.Month, d int) time.Time {
	return time.Date(y, m, d, 0, 0, 0, 0, time.Local)
}

func TestSnapshotPricesAndSeries(t *testing.T) {
	l := New("")
	base := time.Date(2026, 12, 1, 10, 0, 0, 0, time.Local)
	seed := uint64(1)
	for h := 0; h < 3; h++ {
		observeTriple(l, base.Add(time.Duration(h)*time.Hour), 20, [3]float64{100, 10, 400}, &seed)
	}
	snap := l.Snapshot(base.Add(-time.Hour), base.Add(4*time.Hour), Options{IncludeSeries: true})
	if len(snap.Models) != 1 {
		t.Fatalf("models=%d, want 1: %+v", len(snap.Models), snap.Models)
	}
	m := snap.Models[0]
	if m.Mode != "3p" || m.Input == nil || m.Cache == nil || m.Output == nil {
		t.Fatalf("model=%+v, want 3p with all components", m)
	}
	if math.Abs(*m.Input-100)/100 > 0.05 || math.Abs(*m.Output-400)/400 > 0.05 {
		t.Fatalf("input/output=%v/%v, want ~100/400", *m.Input, *m.Output)
	}
	if m.Effective == nil || *m.Effective <= 0 {
		t.Fatalf("effective=%v, want >0", m.Effective)
	}
	if m.Samples != 60 || m.PriceSamples != 60 {
		t.Fatalf("samples=%d priceSamples=%d, want 60/60", m.Samples, m.PriceSamples)
	}
	if m.CacheHitRate == nil || *m.CacheHitRate <= 0 {
		t.Fatalf("cache hit rate=%v", m.CacheHitRate)
	}
	if len(snap.Series) != 3 || snap.Series[0].Scope != "hour" {
		t.Fatalf("series=%+v, want 3 hourly points", snap.Series)
	}
	if snap.Totals.Priced != 1 || snap.Storage.Hourly != 3 {
		t.Fatalf("totals=%+v storage=%+v", snap.Totals, snap.Storage)
	}
}

func TestCacheHitRateUsesKnownSamples(t *testing.T) {
	l := New("")
	base := time.Date(2026, 12, 1, 10, 0, 0, 0, time.Local)
	for i := 0; i < 5; i++ {
		l.Observe(Sample{
			Time: base, Realm: "cn", Model: "m",
			PromptTokens: 1_000_000, CacheHitTokens: 800_000, CacheMissTokens: 200_000,
			HasCacheTokens: true, Credit: 1, HasCredit: true,
		})
		l.Observe(Sample{
			Time: base, Realm: "cn", Model: "m",
			PromptTokens: 1_000_000, HasCacheTokens: false,
			Credit: 1, HasCredit: true,
		})
	}
	snap := l.Snapshot(base.Add(-time.Hour), base.Add(time.Hour), Options{})
	if len(snap.Models) != 1 {
		t.Fatalf("models=%d", len(snap.Models))
	}
	m := snap.Models[0]
	if m.CacheSamples != 5 {
		t.Fatalf("cache samples=%d, want 5", m.CacheSamples)
	}
	if m.CacheHitRate == nil || math.Abs(*m.CacheHitRate-80) > 0.01 {
		t.Fatalf("cache hit rate=%v, want 80 (只统计缓存已知样本)", m.CacheHitRate)
	}
}

func TestPickBaseMixedFreeAndPaid(t *testing.T) {
	l := New("")
	base := time.Date(2026, 12, 1, 0, 0, 0, 0, time.Local)
	seed := uint64(11)
	for h := 0; h < 24; h++ {
		observeTriple(l, base.Add(time.Duration(h)*time.Hour), 20, [3]float64{0, 0, 0}, &seed)
	}
	for h := 0; h < 24; h++ {
		observeTriple(l, base.Add(24*time.Hour+time.Duration(h)*time.Hour), 20, [3]float64{100, 10, 400}, &seed)
	}
	snap := l.Snapshot(base.Add(-time.Hour), base.Add(49*time.Hour), Options{})
	if len(snap.Models) != 1 {
		t.Fatalf("models=%d", len(snap.Models))
	}
	m := snap.Models[0]
	if m.Mode == "free" || m.Output == nil || *m.Output < 100 {
		t.Fatalf("mixed free/paid model=%+v, want paid components", m)
	}
	if m.Effective == nil || *m.Effective <= 0 {
		t.Fatalf("effective=%v, want >0", m.Effective)
	}
}

func TestSnapshotOmitsZeroTimes(t *testing.T) {
	l := New("")
	now := time.Now()
	// 只有尝试、没有 credit 的模型会走 mode=none，容易带出零值 PriceFrom/To。
	l.Observe(Sample{Time: now, Realm: "cn", Model: "m", PromptTokens: 1, HasCredit: false})
	snap := l.Snapshot(time.Time{}, now.Add(time.Hour), Options{})
	raw, err := json.Marshal(snap)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "0001-01-01") {
		t.Fatalf("零值时间不应序列化: %s", raw)
	}
}

func TestStartStopRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "credit-prices.json")
	base := time.Date(2026, 12, 1, 10, 0, 0, 0, time.Local)
	l := New(path)
	l.Start()
	observeTriple(l, base, 1, [3]float64{100, 10, 400}, ptrU64(1))
	l.Stop()
	l.Start()
	observeTriple(l, base, 1, [3]float64{100, 10, 400}, ptrU64(2))
	l.Stop()

	l2 := New(path)
	snap := l2.Snapshot(base.Add(-time.Hour), base.Add(time.Hour), Options{})
	if len(snap.Models) != 1 || snap.Models[0].Samples != 2 {
		t.Fatalf("restart samples=%+v, want 2", snap.Models)
	}
}

func TestConcurrentStopNoPanic(t *testing.T) {
	path := filepath.Join(t.TempDir(), "credit-prices.json")
	base := time.Date(2026, 12, 1, 10, 0, 0, 0, time.Local)
	l := New(path)
	l.Start()
	observeTriple(l, base, 1, [3]float64{100, 10, 400}, ptrU64(3))
	var wg sync.WaitGroup
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); l.Stop() }()
	}
	wg.Wait()
	if got := New(path); got.Len() == 0 {
		t.Fatal("并发 Stop 后账本没有落盘")
	}
}

func ptrU64(v uint64) *uint64 { return &v }

func TestLowSampleComponentsSuppressed(t *testing.T) {
	l := New("")
	base := time.Date(2026, 12, 1, 10, 0, 0, 0, time.Local)
	seed := uint64(9)
	observeTriple(l, base, 6, [3]float64{100, 10, 400}, &seed)
	snap := l.Snapshot(base.Add(-time.Hour), base.Add(time.Hour), Options{IncludeSeries: true})
	if len(snap.Models) != 1 {
		t.Fatalf("models=%d", len(snap.Models))
	}
	m := snap.Models[0]
	if m.Mode != "1p" || m.Input != nil || m.Cache != nil || m.Output != nil {
		t.Fatalf("low-sample model=%+v, want 1p without components", m)
	}
	if m.Effective == nil || m.PriceSamples != 6 {
		t.Fatalf("effective/price samples=%+v", m)
	}
	if len(snap.Series) != 1 || snap.Series[0].Mode != "1p" ||
		snap.Series[0].Input != nil || snap.Series[0].Output != nil {
		t.Fatalf("series=%+v, want 1p without components", snap.Series)
	}
}

func TestPersistenceRoundTrip(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "credit-prices.json")
	l := New(path)
	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.Local)
	seed := uint64(2)
	observeTriple(l, at, 30, [3]float64{100, 10, 400}, &seed)
	l.Save()
	if fi, err := os.Stat(path); err != nil || fi.Size() == 0 {
		t.Fatalf("file not written: %v", err)
	}
	l2 := New(path)
	if got := l2.Len(); got != 1 {
		t.Fatalf("restored buckets=%d, want 1", got)
	}
	snap := l2.Snapshot(at.Add(-time.Hour), at.Add(time.Hour), Options{IncludeSeries: false})
	if len(snap.Models) != 1 || snap.Models[0].Mode != "3p" {
		t.Fatalf("restored snapshot=%+v", snap.Models)
	}
}

func TestRollupKeepsOldData(t *testing.T) {
	l := New("")
	now := time.Now()
	old := now.Add(-100 * 24 * time.Hour)
	seed := uint64(3)
	observeTriple(l, old, 20, [3]float64{100, 10, 400}, &seed)
	observeTriple(l, now.Add(-time.Hour), 20, [3]float64{100, 10, 400}, &seed)
	l.Rollup(now)

	l.mu.Lock()
	hourly, daily := 0, 0
	for _, b := range l.buckets {
		if len(b.Scope) > 0 && b.Scope[0] == 'h' {
			hourly++
		} else {
			daily++
		}
	}
	l.mu.Unlock()
	if hourly != 1 || daily != 1 {
		t.Fatalf("after rollup hourly=%d daily=%d, want 1/1", hourly, daily)
	}
	oldDay := time.Date(old.Year(), old.Month(), old.Day(), 0, 0, 0, 0, time.Local)
	snap := l.Snapshot(oldDay, now.Add(time.Hour), Options{IncludeSeries: true})
	if len(snap.Models) != 1 || snap.Models[0].Samples != 40 {
		t.Fatalf("snapshot after rollup=%+v", snap.Models)
	}
}

func TestCorruptFileStartsEmpty(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "credit-prices.json")
	if err := os.WriteFile(path, []byte("{not-json"), 0o600); err != nil {
		t.Fatal(err)
	}
	l := New(path)
	if l.Len() != 0 {
		t.Fatalf("corrupt file should start empty, got %d", l.Len())
	}
	snap := l.Snapshot(time.Time{}, time.Time{}, Options{})
	if snap.Storage.Error == "" {
		t.Fatalf("storage.error should expose load error: %+v", snap.Storage)
	}
	seed := uint64(4)
	observeTriple(l, time.Now(), 20, [3]float64{100, 10, 400}, &seed)
	if l.Len() == 0 {
		t.Fatal("observe after corrupt load should work")
	}
}

func TestOnlyFailedRequestsShowNone(t *testing.T) {
	l := New("")
	now := time.Now()
	for i := 0; i < 3; i++ {
		l.Observe(Sample{Time: now, Realm: "cn", Model: "failed-model", HasCredit: false})
	}
	snap := l.Snapshot(now.Add(-time.Hour), now.Add(time.Hour), Options{IncludeSeries: true})
	if len(snap.Models) != 1 {
		t.Fatalf("models=%d, want 1", len(snap.Models))
	}
	m := snap.Models[0]
	if m.Mode != "none" || m.Requests != 3 || m.Samples != 0 || m.Effective != nil {
		t.Fatalf("failed-only model=%+v", m)
	}
	if snap.Totals.CoveragePct != 0 {
		t.Fatalf("coverage=%v, want 0", snap.Totals.CoveragePct)
	}
}

func TestSnapshotDailySeriesAndChange(t *testing.T) {
	l := New("")
	seed := uint64(5)
	// 前 5 天 400，后 6 天 800；每天 10:00 / 14:00 各 10 条。
	for d := -5; d <= 5; d++ {
		day := dayAt(2026, 12, 1).AddDate(0, 0, d)
		coef := [3]float64{100, 10, 400}
		if d >= 0 {
			coef = [3]float64{100, 10, 800}
		}
		observeTriple(l, day.Add(10*time.Hour), 10, coef, &seed)
		observeTriple(l, day.Add(14*time.Hour), 10, coef, &seed)
	}
	day0 := dayAt(2026, 12, 1)
	prev := l.Snapshot(day0.AddDate(0, 0, -5), day0, Options{IncludeSeries: false})
	cur := l.Snapshot(day0, day0.AddDate(0, 0, 5), Options{IncludeSeries: true})
	cur.AttachPrevious(&prev)
	if len(cur.Models) != 1 {
		t.Fatalf("models=%d, want 1", len(cur.Models))
	}
	m := cur.Models[0]
	if m.Output == nil {
		t.Fatalf("current output nil; model=%+v", m)
	}
	if math.Abs(*m.Output-800)/800 > 0.05 {
		t.Fatalf("current output=%v, want ~800; model=%+v change=%+v last=%+v", *m.Output, m, m.Change, m.LastChange)
	}
	if m.Change == nil || m.Change.Output == nil || math.Abs(*m.Change.Output-100) > 5 {
		t.Fatalf("change=%+v, want output +100%%", m.Change)
	}
	if m.LastChange == nil || m.LastChange.Metric != "output" {
		t.Fatalf("last change=%+v, want output change", m.LastChange)
	}
	if m.LastChange.At.Format(dayLayout) != day0.Format(dayLayout) {
		t.Fatalf("last change at=%s, want %s", m.LastChange.At.Format(dayLayout), day0.Format(dayLayout))
	}
	if len(cur.Series) != 5 || cur.Series[0].Scope != "day" {
		t.Fatalf("series=%+v, want 5 daily points", cur.Series)
	}
	if cur.Totals.Changes7d != 1 {
		t.Fatalf("changes7d=%d, want 1", cur.Totals.Changes7d)
	}
}

func TestSnapshotShortWindowUsesHourlyPoints(t *testing.T) {
	l := New("")
	base := time.Date(2026, 12, 1, 10, 0, 0, 0, time.Local)
	seed := uint64(6)
	for h := 0; h < 2; h++ {
		observeTriple(l, base.Add(time.Duration(h)*time.Hour), 10, [3]float64{100, 10, 400}, &seed)
	}
	snap := l.Snapshot(base, base.Add(2*time.Hour), Options{IncludeSeries: true})
	if len(snap.Series) != 2 || snap.Series[0].Scope != "hour" {
		t.Fatalf("series=%+v, want 2 hourly points", snap.Series)
	}
	long := l.Snapshot(base.AddDate(0, 0, -7), base.Add(2*time.Hour), Options{IncludeSeries: true})
	if len(long.Series) == 0 || long.Series[0].Scope != "day" {
		t.Fatalf("long series=%+v, want daily points", long.Series)
	}
}

func TestObserveConcurrent(t *testing.T) {
	l := New("")
	base := time.Date(2026, 12, 1, 10, 0, 0, 0, time.Local)
	var wg sync.WaitGroup
	for g := 0; g < 4; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			seed := uint64(g + 10)
			for i := 0; i < 100; i++ {
				observeTriple(l, base.Add(time.Duration(i%4)*time.Hour), 1, [3]float64{100, 10, 400}, &seed)
				if i%10 == 0 {
					_ = l.Snapshot(base.Add(-time.Hour), base.Add(4*time.Hour), Options{IncludeSeries: true})
				}
			}
		}(g)
	}
	wg.Wait()
	if l.Len() == 0 {
		t.Fatal("no buckets after concurrent observe")
	}
	snap := l.Snapshot(base.Add(-time.Hour), base.Add(4*time.Hour), Options{})
	if len(snap.Models) != 1 || snap.Models[0].Samples != 400 {
		t.Fatalf("snapshot=%+v", snap.Models)
	}
}

func TestNormalizeTarget(t *testing.T) {
	cases := []struct {
		realm, model string
		wantRealm    string
		wantModel    string
		ok           bool
	}{
		{"", "global:gpt-x", "global", "gpt-x", true},
		{"cn", "cn/glm-x", "cn", "glm-x", true},
		{"", "deepseek-v4", "cn", "deepseek-v4", true},
		{"global", "kimi-k3", "global", "kimi-k3", true},
		{"", " ", "", "", false},
	}
	for _, c := range cases {
		realm, model, ok := normalizeTarget(c.realm, c.model)
		if ok != c.ok || realm != c.wantRealm || model != c.wantModel {
			t.Fatalf("normalizeTarget(%q,%q)=(%q,%q,%v), want (%q,%q,%v)",
				c.realm, c.model, realm, model, ok, c.wantRealm, c.wantModel, c.ok)
		}
	}
}

func BenchmarkSnapshot(b *testing.B) {
	l := New("")
	base := time.Date(2026, 11, 1, 0, 0, 0, 0, time.Local)
	seed := uint64(7)
	for d := 0; d < 30; d++ {
		for h := 0; h < 12; h++ {
			observeTriple(l, base.AddDate(0, 0, d).Add(time.Duration(h)*time.Hour), 20, [3]float64{100, 10, 400}, &seed)
		}
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = l.Snapshot(base, base.AddDate(0, 0, 30), Options{IncludeSeries: true})
	}
}
