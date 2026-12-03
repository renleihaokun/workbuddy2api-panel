package creditprice

import (
	"encoding/json"
	"math"
	"strings"
	"testing"
	"time"
)

// coefPeak / coefOff 与生产实测的 DeepSeek 峰谷价一致的量级（积分/百万 token）：
// 峰 68.57 / 1.371 / 274.4，谷正好一半。
var (
	coefPeak = [3]float64{68.57, 1.371, 274.4}
	coefOff  = [3]float64{34.29, 0.686, 137.2}
)

// observeSchedule 生成 7 天的小时样本：工作日 09–12、14–18 为峰价，其余与周末为谷价。
// 返回窗口起点（周一 00:00）。
func observeSchedule(l *Ledger, seed *uint64, freeWeekend bool) time.Time {
	base := time.Date(2026, 11, 30, 0, 0, 0, 0, time.Local) // 周一
	for d := 0; d < 7; d++ {
		day := base.AddDate(0, 0, d)
		for h := 0; h < 24; h++ {
			coef := coefOff
			if d <= 4 && ((h >= 9 && h <= 11) || (h >= 14 && h <= 17)) {
				coef = coefPeak
			}
			if freeWeekend && d >= 5 {
				coef = [3]float64{}
			}
			observeTriple(l, day.Add(time.Duration(h)*time.Hour), 20, coef, seed)
		}
	}
	return base
}

func levelsModel(t *testing.T, snap Snapshot) Model {
	t.Helper()
	if len(snap.Models) != 1 {
		t.Fatalf("models=%d, want 1", len(snap.Models))
	}
	return snap.Models[0]
}

func TestDetectLevelsWeekdayPeakWeekendOff(t *testing.T) {
	l := New("")
	seed := uint64(101)
	base := observeSchedule(l, &seed, false)
	now := base.AddDate(0, 0, 3).Add(19 * time.Hour) // 周四 19:00
	snap := l.Snapshot(base, base.AddDate(0, 0, 7), Options{IncludeSeries: true, IncludeProfile: true, Now: now})
	m := levelsModel(t, snap)

	if m.Levels == nil || !m.Levels.Detected {
		t.Fatalf("levels=%+v, want detected", m.Levels)
	}
	if m.Levels.Metric != "output" {
		t.Fatalf("metric=%s, want output", m.Levels.Metric)
	}
	if math.Abs(m.Levels.Ratio-2) > 0.08 {
		t.Fatalf("ratio=%.3f, want ~2", m.Levels.Ratio)
	}
	if m.Peak == nil || m.OffPeak == nil {
		t.Fatalf("peak/off missing: %+v / %+v", m.Peak, m.OffPeak)
	}
	if got := *m.Peak.Output; math.Abs(got-274.4)/274.4 > 0.05 {
		t.Fatalf("peak output=%.3f, want ~274.4", got)
	}
	if got := *m.OffPeak.Output; math.Abs(got-137.2)/137.2 > 0.05 {
		t.Fatalf("off output=%.3f, want ~137.2", got)
	}
	// 基础价 = 峰价（与旧「高峰簇」口径一致）。
	if m.Output == nil || math.Abs(*m.Output-*m.Peak.Output) > 1e-6 {
		t.Fatalf("base output=%v, want peak %v", m.Output, m.Peak.Output)
	}
	// 峰时 = 5 个工作日 × 7 小时 = 35 / 168 ≈ 0.21。
	if m.Peak.Share < 0.15 || m.Peak.Share > 0.30 {
		t.Fatalf("peak share=%.3f, want ~0.21", m.Peak.Share)
	}
	if m.Mix == nil || m.Mix.Peak <= m.Mix.Off {
		t.Fatalf("mix=%+v, want peak > off", m.Mix)
	}
	if snap.Totals.Split != 1 {
		t.Fatalf("totals.split=%d, want 1", snap.Totals.Split)
	}

	// 7×24 时段表：周一 09 点是峰，周六 09 点是谷。
	if len(m.Profile) != 168 {
		t.Fatalf("profile cells=%d, want 168", len(m.Profile))
	}
	byKey := map[[2]int]ProfileCell{}
	for _, c := range m.Profile {
		byKey[[2]int{c.DOW, c.Hour}] = c
	}
	if got := byKey[[2]int{0, 9}].Tier; got != "peak" {
		t.Fatalf("Mon 09 tier=%q, want peak", got)
	}
	if got := byKey[[2]int{5, 9}].Tier; got != "off" {
		t.Fatalf("Sat 09 tier=%q, want off", got)
	}
	if got := byKey[[2]int{6, 3}].Tier; got != "off" {
		t.Fatalf("Sun 03 tier=%q, want off", got)
	}

	if m.Now == nil || m.Now.Tier != "off" {
		t.Fatalf("now=%+v, want off at Thu 19:00", m.Now)
	}
	if m.Now.DOW != 3 || m.Now.Hour != 19 {
		t.Fatalf("now dow/hour=%d/%d, want 3/19", m.Now.DOW, m.Now.Hour)
	}
	if snap.NowHour != 19 || snap.NowDOW != 3 {
		t.Fatalf("snapshot now=%d/%d, want 19/3", snap.NowDOW, snap.NowHour)
	}
}

func TestDetectLevelsSkipsLongWeekendOnlyHours(t *testing.T) {
	// 同一份数据，把「现在」放到周六 10 点：必须显示谷价，而不是按小时中位
	// 把工作日的峰价摊到周末。
	l := New("")
	seed := uint64(102)
	base := observeSchedule(l, &seed, false)
	now := base.AddDate(0, 0, 5).Add(10 * time.Hour) // 周六 10:00
	snap := l.Snapshot(base, base.AddDate(0, 0, 7), Options{IncludeProfile: true, Now: now})
	m := levelsModel(t, snap)
	if m.Now == nil || m.Now.Tier != "off" {
		t.Fatalf("now=%+v, want off at Sat 10:00", m.Now)
	}
}

func TestDetectLevelsUniformPriceIgnored(t *testing.T) {
	l := New("")
	base := time.Date(2026, 11, 30, 0, 0, 0, 0, time.Local)
	seed := uint64(103)
	for d := 0; d < 7; d++ {
		for h := 0; h < 24; h++ {
			observeTriple(l, base.AddDate(0, 0, d).Add(time.Duration(h)*time.Hour), 20, [3]float64{100, 10, 400}, &seed)
		}
	}
	snap := l.Snapshot(base, base.AddDate(0, 0, 7), Options{IncludeProfile: true, IncludeSeries: true})
	m := levelsModel(t, snap)
	if m.Levels != nil {
		t.Fatalf("levels=%+v, want nil for uniform price", m.Levels)
	}
	if m.Peak != nil || m.OffPeak != nil || m.Mix != nil || m.Now != nil {
		t.Fatalf("unexpected split fields: peak=%+v off=%+v mix=%+v now=%+v", m.Peak, m.OffPeak, m.Mix, m.Now)
	}
	if m.Profile != nil {
		t.Fatalf("profile should be omitted without levels, got %d cells", len(m.Profile))
	}
	if m.Output == nil || math.Abs(*m.Output-400)/400 > 0.05 {
		t.Fatalf("output=%v, want ~400", m.Output)
	}
}

func TestDetectLevelsIgnoresOneWayChange(t *testing.T) {
	// 前 10 天谷价、后 10 天峰价：这是一次调价，不是峰谷，不能被识别成时段价差。
	l := New("")
	base := time.Date(2026, 11, 1, 0, 0, 0, 0, time.Local)
	seed := uint64(104)
	for d := 0; d < 20; d++ {
		coef := coefOff
		if d >= 10 {
			coef = coefPeak
		}
		for h := 0; h < 24; h++ {
			observeTriple(l, base.AddDate(0, 0, d).Add(time.Duration(h)*time.Hour), 20, coef, &seed)
		}
	}
	now := base.AddDate(0, 0, 20)
	snap := l.Snapshot(base, now, Options{Now: now, IncludeSeries: true})
	m := levelsModel(t, snap)
	if m.Levels != nil {
		t.Fatalf("levels=%+v, want nil for one-way change (not peak/off)", m.Levels)
	}
	// 基础价仍按窗口末端取最近价（峰价），与旧行为一致。
	if m.Output == nil || math.Abs(*m.Output-274.4)/274.4 > 0.05 {
		t.Fatalf("output=%v, want recent peak ~274.4", m.Output)
	}
}

func TestDetectLevelsSparseDoesNotInvent(t *testing.T) {
	l := New("")
	base := time.Date(2026, 11, 30, 0, 0, 0, 0, time.Local)
	seed := uint64(105)
	for d := 0; d < 2; d++ {
		for h := 0; h < 24; h++ {
			coef := coefOff
			if h >= 9 && h <= 11 {
				coef = coefPeak
			}
			observeTriple(l, base.AddDate(0, 0, d).Add(time.Duration(h)*time.Hour), 3, coef, &seed)
		}
	}
	now := base.AddDate(0, 0, 2)
	snap := l.Snapshot(base, now, Options{Now: now, IncludeProfile: true})
	m := levelsModel(t, snap)
	if m.Levels != nil {
		t.Fatalf("levels=%+v, want nil for sparse hours (<minHourSamples)", m.Levels)
	}
	if m.Peak != nil || m.OffPeak != nil {
		t.Fatalf("sparse model must not claim peak/off: %+v / %+v", m.Peak, m.OffPeak)
	}
	// 聚合仍可给价（144 条样本），只是不给峰谷。
	if m.Output == nil {
		t.Fatalf("sparse aggregate output missing: mode=%s samples=%d", m.Mode, m.Samples)
	}
}

func TestDetectLevelsFreeWeekend(t *testing.T) {
	l := New("")
	seed := uint64(106)
	base := observeSchedule(l, &seed, true)
	now := base.AddDate(0, 0, 5).Add(10 * time.Hour) // 周六 10:00
	snap := l.Snapshot(base, base.AddDate(0, 0, 7), Options{IncludeProfile: true, Now: now})
	m := levelsModel(t, snap)
	if m.Levels == nil || !m.Levels.Detected {
		t.Fatalf("levels=%+v, want detected from weekday samples", m.Levels)
	}
	if m.Now == nil || m.Now.Tier != "free" {
		t.Fatalf("now=%+v, want free on Saturday", m.Now)
	}
	foundFree := false
	for _, c := range m.Profile {
		if c.DOW == 5 && c.Hour == 10 {
			foundFree = c.Tier == "free"
		}
	}
	if !foundFree {
		t.Fatal("Sat 10:00 profile cell should be free")
	}
}

func TestSeriesHourlyModeLongWindow(t *testing.T) {
	l := New("")
	seed := uint64(107)
	base := observeSchedule(l, &seed, false)
	now := base.AddDate(0, 0, 7)
	opts := Options{IncludeSeries: true, SeriesMode: "hour", IncludeProfile: true, Now: now,
		ModelRealm: "cn", Model: "test-model", SeriesMaxModels: 1, MaxSeriesPoints: 800}
	snap := l.Snapshot(base, now, opts)
	if len(snap.Models) != 1 {
		t.Fatalf("models=%d, want filtered 1", len(snap.Models))
	}
	if len(snap.Series) != 168 {
		t.Fatalf("series=%d, want 168 hourly points", len(snap.Series))
	}
	first := snap.Series[0]
	if first.Scope != "hour" || first.Ts == 0 {
		t.Fatalf("first point=%+v, want hour scope with ts", first)
	}
	peaks := 0
	for _, p := range snap.Series {
		if p.Tier != "peak" && p.Tier != "off" && p.Tier != "free" {
			t.Fatalf("point tier=%q, want peak/off/free", p.Tier)
		}
		if p.Tier == "peak" {
			peaks++
		}
	}
	if peaks != 35 {
		t.Fatalf("peak points=%d, want 35", peaks)
	}

	daySnap := l.Snapshot(base, now, Options{IncludeSeries: true, SeriesMode: "day", Now: now})
	if len(daySnap.Series) != 7 || daySnap.Series[0].Scope != "day" {
		t.Fatalf("daily series=%d scope=%s, want 7 day points", len(daySnap.Series), daySnap.Series[0].Scope)
	}
	if daySnap.Series[0].Tier != "" {
		t.Fatalf("daily point tier=%q, want empty (mixed day)", daySnap.Series[0].Tier)
	}
	if daySnap.Series[0].Ts == 0 {
		t.Fatal("daily point ts missing")
	}
}

func TestSnapshotModelFilter(t *testing.T) {
	l := New("")
	base := time.Date(2026, 11, 30, 12, 0, 0, 0, time.Local)
	seed := uint64(108)
	for i := 0; i < 30; i++ {
		observeTriple(l, base.Add(time.Duration(i)*time.Minute), 1, coefOff, &seed)
	}
	// observeTriple 固定写 test-model；再补一个模型。
	for i := 0; i < 30; i++ {
		miss := int64(100_000)
		hit := int64(0)
		out := int64(10_000)
		l.Observe(Sample{Time: base.Add(time.Duration(i) * time.Minute), Realm: "cn", Model: "other-model",
			PromptTokens: miss + hit, CompletionTokens: out, CacheHitTokens: hit, HasCacheTokens: true,
			Credit: 3, HasCredit: true})
	}
	all := l.Snapshot(base.Add(-time.Hour), base.Add(time.Hour), Options{})
	if len(all.Models) != 2 {
		t.Fatalf("all models=%d, want 2", len(all.Models))
	}
	one := l.Snapshot(base.Add(-time.Hour), base.Add(time.Hour), Options{ModelRealm: "cn", Model: "other-model"})
	if len(one.Models) != 1 || one.Models[0].Model != "other-model" {
		t.Fatalf("filtered models=%+v, want other-model only", one.Models)
	}
}

func TestSnapshotSkipAnalysis(t *testing.T) {
	l := New("")
	seed := uint64(109)
	base := observeSchedule(l, &seed, false)
	now := base.AddDate(0, 0, 3).Add(19 * time.Hour)
	snap := l.Snapshot(base, base.AddDate(0, 0, 7), Options{SkipAnalysis: true, Now: now})
	m := levelsModel(t, snap)
	if m.Levels != nil || m.Peak != nil || m.OffPeak != nil || m.Now != nil || m.Profile != nil {
		t.Fatalf("SkipAnalysis should omit split fields: %+v", m)
	}
	if snap.Totals.Split != 0 {
		t.Fatalf("split count=%d, want 0", snap.Totals.Split)
	}
}

func TestSnapshotLevelsJSONSafe(t *testing.T) {
	l := New("")
	seed := uint64(110)
	base := observeSchedule(l, &seed, false)
	now := base.AddDate(0, 0, 3).Add(19 * time.Hour)
	snap := l.Snapshot(base, base.AddDate(0, 0, 7), Options{IncludeSeries: true, IncludeProfile: true, Now: now})
	raw, err := json.Marshal(snap)
	if err != nil {
		t.Fatal(err)
	}
	s := string(raw)
	for _, bad := range []string{"NaN", "Inf", "0001-01-01"} {
		if strings.Contains(s, bad) {
			t.Fatalf("snapshot JSON contains %s", bad)
		}
	}
	if !strings.Contains(s, `"detected":true`) || !strings.Contains(s, `"profile":[`) {
		t.Fatalf("snapshot JSON missing levels/profile: %s", s[:min(len(s), 400)])
	}
}
