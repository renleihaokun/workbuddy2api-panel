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

// observeShape 每个小时都用同一组 token 结构（种子固定、从同一初值开始），
// 所以同档内每小时的拟合结果逐位相同；用来构造 observeTriple（每小时随机
// token）会掩盖的反例。withCompletion=false 模拟只有 prompt 的小时（只有输入价）。
func observeShape(l *Ledger, model string, at time.Time, count int, coef [3]float64, withCompletion bool) {
	seed := uint64(20261130)
	for i := 0; i < count; i++ {
		miss := int64(100_000 + int(lcg(&seed)*900_000))
		hit := int64(0)
		out := int64(0)
		if withCompletion {
			hit = int64(lcg(&seed) * 2_000_000)
			out = int64(1_000 + int(lcg(&seed)*200_000))
		}
		credit := (float64(miss)*coef[0] + float64(hit)*coef[1] + float64(out)*coef[2]) / 1e6
		l.Observe(Sample{
			Time: at, Realm: "cn", Model: model,
			PromptTokens: miss + hit, CompletionTokens: out,
			CacheHitTokens: hit, HasCacheTokens: true,
			Credit: credit, HasCredit: true,
		})
	}
}

// allBuckets 复制账本里的全部桶（包内测试用，等价于 Snapshot 里的那份拷贝）。
func allBuckets(l *Ledger) []bucket {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make([]bucket, 0, len(l.buckets))
	for _, b := range l.buckets {
		out = append(out, *b)
	}
	return out
}

// TestDetectLevelsNarrowPeakShare 峰时段只占 ~12%、低簇每小时拟合完全相同时
// 仍要认出两档。回归：初值取 p25/p75 会双双落进低簇（hi==lo），旧实现直接返回 nil。
func TestDetectLevelsNarrowPeakShare(t *testing.T) {
	l := New("")
	base := time.Date(2026, 11, 30, 0, 0, 0, 0, time.Local) // 周一
	// 峰：周一/周二 10–16（mid 之前）+ 周六 10–16（mid 之后），共 21 小时 ≈12.5%；
	// 其余 147 小时谷。峰在前后两半都出现，时间交错检查能过。
	isPeak := func(d, h int) bool {
		inRange := h >= 10 && h <= 16
		return inRange && (d == 0 || d == 1 || d == 5)
	}
	for d := 0; d < 7; d++ {
		for h := 0; h < 24; h++ {
			coef := coefOff
			if isPeak(d, h) {
				coef = coefPeak
			}
			observeShape(l, "narrow", base.AddDate(0, 0, d).Add(time.Duration(h)*time.Hour), 20, coef, true)
		}
	}
	la := detectLevels(allBuckets(l), base, base.AddDate(0, 0, 7))
	if la == nil {
		t.Fatal("峰时段占 12.5% 且低簇拟合同构时漏检：应识别出两档")
	}
	if la.metric != "output" {
		t.Fatalf("metric=%q, want output", la.metric)
	}
	if ratio := la.highMedian / la.lowMedian; math.Abs(ratio-2) > 0.02 {
		t.Fatalf("ratio=%.3f, want ~2", ratio)
	}
	if la.fits != 168 {
		t.Fatalf("fits=%d, want 168", la.fits)
	}
}

// TestDetectLevelsMetricStableMixedHours 同一份数据里既有「有输出价」的小时又有
// 「只有输入价」的小时：整次分析必须只用输出价，且 metric 不随 map 遍历顺序变化。
func TestDetectLevelsMetricStableMixedHours(t *testing.T) {
	base := time.Date(2026, 11, 30, 0, 0, 0, 0, time.Local)
	inCoef := [3]float64{10, 0, 0}
	for run := 0; run < 3; run++ {
		l := New("")
		for d := 0; d < 7; d++ {
			for h := 0; h < 24; h++ {
				at := base.AddDate(0, 0, d).Add(time.Duration(h) * time.Hour)
				if h < 12 {
					// 只有 prompt：输入价 10，完全没有输出价。
					observeShape(l, "mixed", at, 20, inCoef, false)
					continue
				}
				coef := coefOff
				if d <= 4 && h >= 14 && h <= 17 {
					coef = coefPeak
				}
				observeShape(l, "mixed", at, 20, coef, true)
			}
		}
		la := detectLevels(allBuckets(l), base, base.AddDate(0, 0, 7))
		if la == nil {
			t.Fatalf("run %d: 输出价小时足够时应该识别出峰谷", run)
		}
		if la.metric != "output" {
			t.Fatalf("run %d: metric=%q，输入/输出混聚类会让 metric 漂移", run, la.metric)
		}
		if ratio := la.highMedian / la.lowMedian; math.Abs(ratio-2) > 0.02 {
			t.Fatalf("run %d: ratio=%.3f, want ~2（不应把输入价当第二档）", run, ratio)
		}
		if la.fits != 84 {
			t.Fatalf("run %d: fits=%d, want 84（只数有输出价的小时）", run, la.fits)
		}
	}
}

// TestDetectLevelsMetricCoverage 指标还要看覆盖率：只有几个小时带 completion 时
// 不能拿它们去聚类（会把「这个模型很少带输出」误报成峰谷）；反过来，大量只有
// 输入价的小时里真有价差时，要能整体退到输入价识别出来。
func TestDetectLevelsMetricCoverage(t *testing.T) {
	base := time.Date(2026, 11, 30, 0, 0, 0, 0, time.Local)
	inCoef := [3]float64{10, 0, 0}

	// 情形一：164 个小时只有 prompt（输入价 10）+ 4 个小时有输出价（40/80 各 2 个，
	// 分别落在窗口前半与后半，好让旧逻辑能凑齐「时间交错」）。
	// 按「输出价够 4 个就用输出价」会把这 4 个小时切成两簇 → 误报峰谷。
	l := New("")
	outLow := [3]float64{10, 0, 40}
	outHigh := [3]float64{10, 0, 80}
	for d := 0; d < 7; d++ {
		for h := 0; h < 24; h++ {
			at := base.AddDate(0, 0, d).Add(time.Duration(h) * time.Hour)
			if (d == 0 || d == 6) && (h == 3 || h == 15) {
				if h == 3 {
					observeShape(l, "cov", at, 20, outLow, true)
				} else {
					observeShape(l, "cov", at, 20, outHigh, true)
				}
				continue
			}
			observeShape(l, "cov", at, 20, inCoef, false)
		}
	}
	if la := detectLevels(allBuckets(l), base, base.AddDate(0, 0, 7)); la != nil {
		t.Fatalf("只有 4 个带输出价的小时（2.4%%）不该认成峰谷：metric=%q fits=%d ratio=%.2f",
			la.metric, la.fits, la.highMedian/la.lowMedian)
	}

	// 情形二：164 个只有输入价的小时里真有 2 倍价差（工作日 09–17 峰），
	// 另有 4 个孤零零的输出小时。应整体退到输入价识别，而不是丢掉整次分析。
	l2 := New("")
	for d := 0; d < 7; d++ {
		for h := 0; h < 24; h++ {
			at := base.AddDate(0, 0, d).Add(time.Duration(h) * time.Hour)
			coef := inCoef
			if d <= 4 && h >= 9 && h <= 17 {
				coef = [3]float64{20, 0, 0}
			}
			observeShape(l2, "cov2", at, 20, coef, false)
		}
	}
	for i := 0; i < 4; i++ {
		observeShape(l2, "cov2", base.Add(time.Duration(i)*time.Hour), 20, [3]float64{10, 0, 40}, true)
	}
	la := detectLevels(allBuckets(l2), base, base.AddDate(0, 0, 7))
	if la == nil {
		t.Fatal("输入价上有 2 倍价差时应整体退到输入价识别，不该返回 nil")
	}
	if la.metric != "input" {
		t.Fatalf("metric=%q, want input（输出价只覆盖 4/168）", la.metric)
	}
	if ratio := la.highMedian / la.lowMedian; math.Abs(ratio-2) > 0.02 {
		t.Fatalf("ratio=%.3f, want ~2", ratio)
	}
}

// TestBuildProfileLowSampleClearsTiers 单格样本 <20 时只给有效价：
// 与小时曲线同一口径，也符合文档「样本少于 20 条只展示有效价」。
func TestBuildProfileLowSampleClearsTiers(t *testing.T) {
	l := New("")
	base := time.Date(2026, 11, 30, 0, 0, 0, 0, time.Local)
	for d := 0; d < 7; d++ {
		for h := 0; h < 24; h++ {
			if d == 6 && h == 3 {
				continue // 这一格只放 3 条样本
			}
			observeShape(l, "low", base.AddDate(0, 0, d).Add(time.Duration(h)*time.Hour), 20, coefOff, true)
		}
	}
	// 3 条「只有输入、按最低收费摊出来」的样本：单价高得离谱。
	observeShape(l, "low", base.AddDate(0, 0, 6).Add(3*time.Hour), 3, [3]float64{1000, 0, 0}, false)

	raw := allBuckets(l)
	la := detectLevels(raw, base, base.AddDate(0, 0, 7))
	prof := buildProfile(raw, la)
	var cell *ProfileCell
	for i := range prof {
		if prof[i].DOW == 6 && prof[i].Hour == 3 {
			cell = &prof[i]
		}
	}
	if cell == nil {
		t.Fatal("周日 03:00 的格没返回")
	}
	if cell.Samples != 3 {
		t.Fatalf("cell samples=%d, want 3", cell.Samples)
	}
	if cell.Input != nil || cell.Cache != nil || cell.Output != nil {
		t.Fatalf("3 条样本的格不该给三档系数：%+v", *cell)
	}
	if cell.Effective == nil {
		t.Fatalf("3 条样本的格仍应给有效价：%+v", *cell)
	}

	np := nowOf(prof, 6, 3)
	if np == nil || !np.LowSample || np.Samples != 3 {
		t.Fatalf("now 应标出低样本：%+v", np)
	}
	if np.Output != nil {
		t.Fatalf("低样本的 now 不该有输出价：%+v", np)
	}
}

// TestNowOfNearestCellCrossMidnight 没有精确格时按绝对时间最近的格兜底：
// 周日 23:00 的最近格是「周一 00」（1 小时后），不是「周日 00」（23 小时前）。
func TestNowOfNearestCellCrossMidnight(t *testing.T) {
	prof := []ProfileCell{
		{DOW: 0, Hour: 0, Samples: 40, Tier: "peak", Output: ptr(274.4)},
		{DOW: 6, Hour: 0, Samples: 40, Tier: "off", Output: ptr(137.2)},
	}
	np := nowOf(prof, 6, 23)
	if np == nil {
		t.Fatal("nowOf 返回 nil")
	}
	if np.Fallback != "dow" || np.RefDOW != 0 || np.RefHour != 0 {
		t.Fatalf("应退到周一 00:00（跨午夜最近的格），实际 fallback=%q ref_dow=%d ref_hour=%d",
			np.Fallback, np.RefDOW, np.RefHour)
	}
	if np.Tier != "peak" {
		t.Fatalf("tier=%q, want peak（周一 00 是峰价）", np.Tier)
	}
	// 精确命中时不带 fallback、ref 归零。
	hit := nowOf(prof, 0, 0)
	if hit == nil || hit.Fallback != "" || hit.RefDOW != 0 || hit.RefHour != 0 || hit.Samples != 40 {
		t.Fatalf("精确命中=%+v", hit)
	}
}

// TestSnapshotSeriesNoneKeepsLastChange 列表请求（series=none）也要「最近调价 /
// 近 7 天调价」：它们曾经挂在 IncludeSeries 后面，导致前端永远显示不出来。
func TestSnapshotSeriesNoneKeepsLastChange(t *testing.T) {
	l := New("")
	base := time.Date(2026, 11, 30, 0, 0, 0, 0, time.Local) // 周一
	low := [3]float64{20, 0, 200}
	high := [3]float64{20, 0, 400}
	for d := 0; d < 14; d++ {
		for h := 0; h < 24; h++ {
			coef := low
			if d >= 11 { // 3 天前调价
				coef = high
			}
			observeShape(l, "chg", base.AddDate(0, 0, d).Add(time.Duration(h)*time.Hour), 20, coef, true)
		}
	}
	to := base.AddDate(0, 0, 14)
	snap := l.Snapshot(base, to, Options{IncludeSeries: false})
	m := levelsModel(t, snap)
	if m.LastChange == nil {
		t.Fatalf("series=none 丢了 last_change：%+v", m)
	}
	if snap.Totals.Changes7d == 0 {
		t.Fatalf("series=none 的 changes_7d=0，前端「近 7 天调价」会永远不显示")
	}
	if len(snap.Series) != 0 {
		t.Fatalf("series=none 仍返回了 %d 个曲线点", len(snap.Series))
	}
}

// TestSnapshotWindowFromAllHistory from 零值（「全部历史」）时 window_from 要回填
// 账本起点，前端才能算出真实跨度、决定曲线按小时还是按日。
func TestSnapshotWindowFromAllHistory(t *testing.T) {
	l := New("")
	base := time.Date(2026, 11, 30, 0, 0, 0, 0, time.Local)
	for h := 0; h < 30; h++ {
		observeShape(l, "hist", base.Add(time.Duration(h)*time.Hour), 20, coefOff, true)
	}
	to := base.Add(30 * time.Hour)
	snap := l.Snapshot(time.Time{}, to, Options{})
	if snap.WindowFrom == nil {
		t.Fatal("全部历史时 window_from 被省略了")
	}
	if !snap.WindowFrom.Equal(base) {
		t.Fatalf("window_from=%v, want %v（账本起点）", snap.WindowFrom, base)
	}
	if snap.WindowTo == nil || !snap.WindowTo.Equal(to) {
		t.Fatalf("window_to=%v, want %v", snap.WindowTo, to)
	}
}
