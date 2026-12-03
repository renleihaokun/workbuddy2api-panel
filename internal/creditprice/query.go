package creditprice

// query.go 面板查询：把账本里的充分统计量按窗口拟合成单价、日/小时序列和调价记录。
//
// 关键口径：
//   - 基础价（输入/缓存/输出）取窗口末端最近 3 天的稳定值；短窗口用窗口内
//     全部小时点的高峰簇。这样 30 天窗口跨过一次调价时，表里显示的是最近价，
//     不会被整段平均掉。
//   - 有效价始终按所选窗口的真实 token 混合计算。
//   - 最近调价从 30 天回看的日基础价里检测，不受所选窗口太短影响。
//   - 每个有 credit 样本的模型至少给有效价；三档给不出来时对应字段省略。

import (
	"math"
	"os"
	"sort"
	"strings"
	"time"
)

const (
	// defaultLookback 调价检测的回看窗口。
	defaultLookback = 30 * 24 * time.Hour
	// defaultSeriesMaxModels 曲线最多返回多少个模型（表仍返回全部）。
	defaultSeriesMaxModels = 50
	// defaultMaxSeriesPoints 单条曲线最多返回多少个点。
	defaultMaxSeriesPoints = 400
	// hourlySeriesMax 窗口不超过该跨度时出小时点，否则出日点。
	hourlySeriesMax = 96 * time.Hour
	// changeThreshold 调价检测阈值（5%）。
	changeThreshold = 0.05
)

// Options 查询选项。
type Options struct {
	// IncludeSeries 是否生成曲线和 last_change。上一个窗口做对比时可以关掉。
	IncludeSeries bool
	// Lookback 调价检测回看时长；<=0 回落 30 天。
	Lookback time.Duration
	// SeriesMaxModels 曲线最多返回的模型数；<=0 回落 50。
	SeriesMaxModels int
	// MaxSeriesPoints 单条曲线最多点数；<=0 回落 400。
	MaxSeriesPoints int
}

// Snapshot 一次查询的完整结果。
type Snapshot struct {
	Currency  string    `json:"currency"`
	Unit      string    `json:"unit"`
	Generated time.Time `json:"generated"`

	WindowFrom *time.Time `json:"window_from,omitempty"`
	WindowTo   *time.Time `json:"window_to,omitempty"`
	PrevFrom   *time.Time `json:"prev_from,omitempty"`
	PrevTo     *time.Time `json:"prev_to,omitempty"`

	Totals Totals  `json:"totals"`
	Models []Model `json:"models"`
	Series []Point `json:"series"`
	// SeriesTruncated 因模型数超过 SeriesMaxModels 而没返回曲线的模型数。
	SeriesTruncated int     `json:"series_truncated,omitempty"`
	Storage         Storage `json:"storage"`
}

// Totals 汇总。
type Totals struct {
	Models      int     `json:"models"`
	Priced      int     `json:"priced"`
	Samples     int64   `json:"samples"`
	Requests    int64   `json:"requests"`
	CoveragePct float64 `json:"coverage_pct"`
	Changes7d   int     `json:"changes_7d"`
}

// Model 一个模型（按 realm 分开）的价格与区间统计。
type Model struct {
	Model string `json:"model"`
	Realm string `json:"realm"`
	// Rate 由面板填入当前上游倍率（只展示，不参与计算）。
	Rate string `json:"rate,omitempty"`

	Input     *float64 `json:"input,omitempty"`
	Cache     *float64 `json:"cache,omitempty"`
	Output    *float64 `json:"output,omitempty"`
	Effective *float64 `json:"effective,omitempty"`

	Mode       string  `json:"mode"`
	Confidence string  `json:"confidence"`
	R2         float64 `json:"r2,omitempty"`

	Samples      int64    `json:"samples"`
	Requests     int64    `json:"requests"`
	CacheSamples int64    `json:"cache_samples"`
	CoveragePct  float64  `json:"coverage_pct"`
	CacheHitRate *float64 `json:"cache_hit_rate,omitempty"`

	PriceSamples int64      `json:"price_samples"`
	PriceFrom    *time.Time `json:"price_from,omitempty"`
	PriceTo      *time.Time `json:"price_to,omitempty"`

	FirstSeen *time.Time `json:"first_seen,omitempty"`
	LastSeen  *time.Time `json:"last_seen,omitempty"`

	Change     *Change     `json:"change,omitempty"`
	LastChange *LastChange `json:"last_change,omitempty"`
}

// Point 曲线上的一个点。
type Point struct {
	T     string `json:"t"`
	Scope string `json:"scope"`
	Model string `json:"model"`
	Realm string `json:"realm"`

	Input     *float64 `json:"input,omitempty"`
	Cache     *float64 `json:"cache,omitempty"`
	Output    *float64 `json:"output,omitempty"`
	Effective *float64 `json:"effective,omitempty"`

	Samples    int64  `json:"samples"`
	Mode       string `json:"mode"`
	Confidence string `json:"confidence"`
}

// Change 当前基础价相对上一个等长窗口的变化百分比。
type Change struct {
	Input     *float64 `json:"input,omitempty"`
	Cache     *float64 `json:"cache,omitempty"`
	Output    *float64 `json:"output,omitempty"`
	Effective *float64 `json:"effective,omitempty"`
}

// LastChange 最近一次检测到的调价。
type LastChange struct {
	At     time.Time `json:"at"`
	Pct    float64   `json:"pct"`
	Metric string    `json:"metric"`
	From   *float64  `json:"from,omitempty"`
	To     *float64  `json:"to,omitempty"`
}

// Storage 账本自身状态（排障用）。
type Storage struct {
	Hourly    int    `json:"hourly"`
	Daily     int    `json:"daily"`
	FileBytes int64  `json:"file_bytes"`
	Since     string `json:"since,omitempty"`
	Error     string `json:"error,omitempty"`
}

type targetKey struct {
	realm string
	model string
}

func (k targetKey) key() string { return k.realm + "\x00" + k.model }

type targetAgg struct {
	win     normal
	look    []bucket
	all     []bucket
	buckets int
	first   time.Time
	last    time.Time
}

type modelBuild struct {
	price  Model
	series []Point
}

// Snapshot 聚合窗口内的桶，产出面板所需的全部价格数据。
//
// from/to 零值表示该侧不设界；to 零值按 now。opts.IncludeSeries=false 时
// 只算表内价格（用于上一个窗口对比），不算曲线和调价。
func (l *Ledger) Snapshot(from, to time.Time, opts Options) Snapshot {
	if l == nil {
		return Snapshot{
			Currency: Currency, Unit: Unit,
			Generated: time.Now(),
			Models:    []Model{},
			Series:    []Point{},
			Storage:   Storage{},
		}
	}
	if to.IsZero() {
		to = time.Now()
	}
	if opts.Lookback <= 0 {
		opts.Lookback = defaultLookback
	}
	if opts.SeriesMaxModels <= 0 {
		opts.SeriesMaxModels = defaultSeriesMaxModels
	}
	if opts.MaxSeriesPoints <= 0 {
		opts.MaxSeriesPoints = defaultMaxSeriesPoints
	}

	l.mu.Lock()
	raw := make([]bucket, 0, len(l.buckets))
	for _, b := range l.buckets {
		raw = append(raw, *b)
	}
	errMsg := l.err
	path := l.path
	l.mu.Unlock()

	calcFrom := from
	if calcFrom.IsZero() {
		calcFrom = earliestBucket(raw)
		if calcFrom.IsZero() {
			calcFrom = to.Add(-opts.Lookback)
		}
	}
	if calcFrom.After(to) {
		calcFrom = to
	}
	span := to.Sub(calcFrom)
	lookFrom := to.Add(-opts.Lookback)

	// 调价回看必须能跨过窗口起点：先单独收一份 [to-lookback, to] 的桶，
	// 再把它挂到窗口内出现的模型上。否则「今天」窗口永远看不到前几天的价格。
	lookByKey := make(map[string][]bucket)
	for i := range raw {
		b := &raw[i]
		ts, ok := parseScope(b.Scope)
		if !ok || ts.After(to) || ts.Before(lookFrom) {
			continue
		}
		key := targetKey{realm: b.Realm, model: b.Model}.key()
		lookByKey[key] = append(lookByKey[key], *b)
	}

	targets := make(map[string]*targetAgg)
	for i := range raw {
		b := &raw[i]
		ts, ok := parseScope(b.Scope)
		if !ok || ts.After(to) {
			continue
		}
		if !from.IsZero() && ts.Before(from) {
			continue
		}
		key := targetKey{realm: b.Realm, model: b.Model}
		t := targets[key.key()]
		if t == nil {
			t = &targetAgg{look: lookByKey[key.key()]}
			targets[key.key()] = t
		}
		t.buckets++
		t.all = append(t.all, *b)
		n := b.normal()
		t.win.merge(&n)
		if t.first.IsZero() || ts.Before(t.first) {
			t.first = ts
		}
		if t.last.IsZero() || ts.After(t.last) {
			t.last = ts
		}
	}

	builds := make([]*modelBuild, 0, len(targets))
	for key, t := range targets {
		parts := strings.SplitN(key, "\x00", 2)
		tk := targetKey{realm: parts[0], model: parts[1]}
		b := buildModel(tk, t, from, calcFrom, to, span, opts)
		if b == nil {
			continue
		}
		builds = append(builds, b)
	}
	sort.SliceStable(builds, func(i, j int) bool {
		if builds[i].price.Samples != builds[j].price.Samples {
			return builds[i].price.Samples > builds[j].price.Samples
		}
		if builds[i].price.Model != builds[j].price.Model {
			return builds[i].price.Model < builds[j].price.Model
		}
		return builds[i].price.Realm < builds[j].price.Realm
	})

	snap := Snapshot{
		Currency:   Currency,
		Unit:       Unit,
		Generated:  time.Now(),
		WindowFrom: timePtr(from),
		WindowTo:   timePtr(to),
		Models:     []Model{},
		Series:     []Point{},
		Storage:    storageStats(raw, path, errMsg),
	}
	for _, b := range builds {
		snap.Models = append(snap.Models, b.price)
	}
	if opts.IncludeSeries {
		for i, b := range builds {
			if len(b.series) == 0 {
				continue
			}
			if i < opts.SeriesMaxModels {
				snap.Series = append(snap.Series, b.series...)
			} else {
				snap.SeriesTruncated++
			}
		}
	}
	for _, m := range snap.Models {
		snap.Totals.Models++
		snap.Totals.Samples += m.Samples
		snap.Totals.Requests += m.Requests
		if m.Effective != nil {
			snap.Totals.Priced++
		}
		if m.LastChange != nil && !m.LastChange.At.Before(to.Add(-7*24*time.Hour)) {
			snap.Totals.Changes7d++
		}
	}
	snap.Totals.CoveragePct = pct(snap.Totals.Samples, snap.Totals.Requests)
	return snap
}

// buildModel 单个模型/域的价格、序列与调价。
func buildModel(key targetKey, t *targetAgg, from, calcFrom, to time.Time, span time.Duration, opts Options) *modelBuild {
	if t == nil || t.win.n == 0 {
		// 只有失败尝试的模型也给一行，让面板能显示“无积分样本”。
		if t == nil || t.win.req == 0 {
			return nil
		}
		m := Model{
			Model: key.model, Realm: key.realm,
			Mode: "none", Confidence: "none",
			Requests:  t.win.req,
			FirstSeen: timePtr(t.first), LastSeen: timePtr(t.last),
		}
		return &modelBuild{price: m}
	}

	priceSpan := 3 * 24 * time.Hour
	if span > 0 && span < priceSpan {
		priceSpan = span
	}
	if priceSpan <= 0 {
		priceSpan = 3 * 24 * time.Hour
	}
	priceFrom := to.Add(-priceSpan)
	if priceFrom.Before(calcFrom) {
		priceFrom = calcFrom
	}
	var priceN normal
	for i := range t.all {
		b := &t.all[i]
		ts, ok := parseScope(b.Scope)
		if !ok || ts.Before(priceFrom) || ts.After(to) {
			continue
		}
		n := b.normal()
		priceN.merge(&n)
	}
	if priceN.n == 0 {
		priceN = t.win
		priceFrom = calcFrom
	}

	fits := make([]fitResult, 0, 24)
	for i := range t.all {
		b := &t.all[i]
		if !strings.HasPrefix(b.Scope, "h:") || b.N < minHourSamples {
			continue
		}
		ts, ok := parseScope(b.Scope)
		if !ok || ts.Before(priceFrom) || ts.After(to) {
			continue
		}
		fits = append(fits, fitNormal(b.normal()))
	}
	base := pickBase(fits, priceN)

	eff, hasEff := t.win.effective()
	if !hasEff {
		eff, hasEff = priceN.effective()
	}
	if !base.Valid && !hasEff {
		return nil
	}

	m := Model{
		Model: key.model, Realm: key.realm,
		Mode:         base.Mode,
		Confidence:   base.Confidence,
		R2:           base.R2,
		Samples:      t.win.n,
		Requests:     t.win.req,
		PriceSamples: priceN.n,
		PriceFrom:    timePtr(priceFrom),
		PriceTo:      timePtr(to),
		FirstSeen:    timePtr(t.first),
		LastSeen:     timePtr(t.last),
	}
	if m.Mode == "" || !base.Valid {
		m.Mode = "1p"
		if !hasEff {
			m.Mode = "none"
		}
	}
	if m.Confidence == "" || !base.Valid {
		m.Confidence = "low"
	}
	if base.Has[0] {
		m.Input = ptr(round(base.Coef[0], 4))
	}
	if base.Has[1] {
		m.Cache = ptr(round(base.Coef[1], 4))
	}
	if base.Has[2] {
		m.Output = ptr(round(base.Coef[2], 4))
	}
	if hasEff {
		m.Effective = ptr(round(eff, 4))
	}
	// 样本太少时只给有效价：低样本两档拟合容易把最低收费摊成离谱单价。
	if m.Mode != "free" && m.PriceSamples < minComponentSamples {
		m.Input, m.Cache, m.Output = nil, nil, nil
		m.Mode = "1p"
		m.R2 = 0
	}
	m.CacheSamples = t.win.n - t.win.cu
	if m.CacheSamples < 0 {
		m.CacheSamples = 0
	}
	m.CoveragePct = pct(t.win.n, t.win.req)
	if denom := t.win.ch + t.win.cm; denom > 0 {
		m.CacheHitRate = ptr(round(t.win.ch/denom*100, 1))
	}
	// 置信度降级：样本少、覆盖率低、缓存字段缺失多。
	if priceN.n < 20 || m.CoveragePct < 50 || (t.win.n > 0 && t.win.cu*10 > t.win.n) {
		m.Confidence = lowerConfidence(m.Confidence)
	}

	out := &modelBuild{price: m}
	if !opts.IncludeSeries {
		return out
	}

	// 调价检测固定看最近 30 天；长窗口曲线则必须覆盖整个窗口，不能只看回看段。
	dailyLook := buildDailyPoints(key, t.look, to.Add(-opts.Lookback), to)
	out.price.LastChange = detectChange(dailyLook, changeThreshold)
	if span <= hourlySeriesMax {
		out.series = buildHourlyPoints(key, t.all, from, to)
	} else {
		dailyWindow := dailyLook
		if span > opts.Lookback || len(t.all) != len(t.look) {
			dailyWindow = buildDailyPoints(key, t.all, calcFrom, to)
		}
		out.series = filterPointsFrom(dailyWindow, from)
	}
	if len(out.series) > opts.MaxSeriesPoints {
		out.series = out.series[len(out.series)-opts.MaxSeriesPoints:]
	}
	return out
}

// buildDailyPoints 按本地日聚合，优先用当天小时拟合的高峰簇，没有小时样本
// 时用日聚合拟合（90 天前折叠出的日桶走这条）。
func buildDailyPoints(key targetKey, buckets []bucket, from, to time.Time) []Point {
	type dayAgg struct {
		day   string
		all   normal
		hours []bucket
	}
	days := make(map[string]*dayAgg)
	for i := range buckets {
		b := &buckets[i]
		ts, ok := parseScope(b.Scope)
		if !ok || ts.Before(from) || ts.After(to) {
			continue
		}
		day := ts.Format(dayLayout)
		d := days[day]
		if d == nil {
			d = &dayAgg{day: day}
			days[day] = d
		}
		n := b.normal()
		d.all.merge(&n)
		if strings.HasPrefix(b.Scope, "h:") {
			d.hours = append(d.hours, *b)
		}
	}
	keys := make([]string, 0, len(days))
	for k := range days {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]Point, 0, len(keys))
	for _, day := range keys {
		d := days[day]
		if d == nil || d.all.n == 0 {
			continue
		}
		fits := make([]fitResult, 0, len(d.hours))
		for i := range d.hours {
			if d.hours[i].N >= minHourSamples {
				fits = append(fits, fitNormal(d.hours[i].normal()))
			}
		}
		f := pickBase(fits, d.all)
		if !f.Valid {
			continue
		}
		eff, ok := d.all.effective()
		if !ok {
			continue
		}
		out = append(out, pointFromFit(day, "day", key, d.all, f, eff))
	}
	return out
}

// buildHourlyPoints 短窗口逐小时出点（含峰谷波动）。
func buildHourlyPoints(key targetKey, buckets []bucket, from, to time.Time) []Point {
	out := make([]Point, 0, 72)
	for i := range buckets {
		b := &buckets[i]
		if !strings.HasPrefix(b.Scope, "h:") || b.N == 0 {
			continue
		}
		ts, ok := parseScope(b.Scope)
		if !ok || ts.Before(from) || ts.After(to) {
			continue
		}
		n := b.normal()
		f := fitNormal(n)
		if !f.Valid {
			continue
		}
		eff, ok := n.effective()
		if !ok {
			continue
		}
		out = append(out, pointFromFit(ts.Format(hourLayout), "hour", key, n, f, eff))
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].T < out[j].T })
	return out
}

func pointFromFit(t, scope string, key targetKey, n normal, f fitResult, eff float64) Point {
	p := Point{
		T: t, Scope: scope, Model: key.model, Realm: key.realm,
		Samples: n.n, Mode: f.Mode, Confidence: f.Confidence,
	}
	if f.Has[0] {
		p.Input = ptr(round(f.Coef[0], 4))
	}
	if f.Has[1] {
		p.Cache = ptr(round(f.Coef[1], 4))
	}
	if f.Has[2] {
		p.Output = ptr(round(f.Coef[2], 4))
	}
	if finite(eff) && eff >= 0 {
		p.Effective = ptr(round(eff, 4))
	}
	if f.Mode != "free" && n.n < minComponentSamples {
		p.Input, p.Cache, p.Output = nil, nil, nil
		p.Mode = "1p"
	}
	if n.n < 10 || (n.n > 0 && n.cu*10 > n.n) {
		p.Confidence = lowerConfidence(p.Confidence)
	}
	return p
}

func filterPointsFrom(points []Point, from time.Time) []Point {
	if from.IsZero() {
		return points
	}
	out := make([]Point, 0, len(points))
	for _, p := range points {
		ts, ok := parseScope("d:" + p.T)
		if !ok || !ts.Before(from) {
			out = append(out, p)
		}
	}
	return out
}

// AttachPrevious 把上一个等长窗口的基础价对比填进 Change。
func (s *Snapshot) AttachPrevious(prev *Snapshot) {
	if s == nil || prev == nil {
		return
	}
	idx := make(map[string]*Model, len(prev.Models))
	for i := range prev.Models {
		m := &prev.Models[i]
		idx[m.Realm+"\x00"+m.Model] = m
	}
	for i := range s.Models {
		m := &s.Models[i]
		p := idx[m.Realm+"\x00"+m.Model]
		if p == nil {
			continue
		}
		ch := &Change{
			Input:     changePct(m.Input, p.Input),
			Cache:     changePct(m.Cache, p.Cache),
			Output:    changePct(m.Output, p.Output),
			Effective: changePct(m.Effective, p.Effective),
		}
		if ch.Input == nil && ch.Cache == nil && ch.Output == nil && ch.Effective == nil {
			continue
		}
		m.Change = ch
	}
}

func changePct(cur, prev *float64) *float64 {
	if cur == nil || prev == nil || !finite(*cur) || !finite(*prev) {
		return nil
	}
	var v float64
	switch {
	case math.Abs(*prev) > 1e-9:
		v = (*cur - *prev) / math.Abs(*prev) * 100
	case math.Abs(*cur) <= 1e-9:
		v = 0
	default:
		v = 100
	}
	return ptr(round(v, 1))
}

func storageStats(raw []bucket, path, errMsg string) Storage {
	var s Storage
	s.Error = errMsg
	since := time.Time{}
	sinceScope := ""
	for i := range raw {
		b := &raw[i]
		ts, ok := parseScope(b.Scope)
		if !ok {
			continue
		}
		if strings.HasPrefix(b.Scope, "h:") {
			s.Hourly++
		} else {
			s.Daily++
		}
		if since.IsZero() || ts.Before(since) {
			since = ts
			sinceScope = b.Scope
		}
	}
	if !since.IsZero() {
		s.Since = strings.TrimPrefix(strings.TrimPrefix(sinceScope, "h:"), "d:")
	}
	if path != "" {
		if fi, err := os.Stat(path); err == nil {
			s.FileBytes = fi.Size()
		}
	}
	return s
}

func earliestBucket(raw []bucket) time.Time {
	var out time.Time
	for i := range raw {
		ts, ok := parseScope(raw[i].Scope)
		if !ok {
			continue
		}
		if out.IsZero() || ts.Before(out) {
			out = ts
		}
	}
	return out
}

func pct(part, total int64) float64 {
	if total <= 0 {
		return 0
	}
	v := float64(part) / float64(total) * 100
	if !finite(v) {
		return 0
	}
	if v < 0 {
		return 0
	}
	if v > 100 {
		return 100
	}
	return round(v, 1)
}

func ptr(v float64) *float64 {
	if !finite(v) {
		return nil
	}
	return &v
}

// timePtr 零值返回 nil，让 json omitempty 真正省略；time.Time 的 omitempty
// 不会把零值结构体当空，之前会序列化成 0001-01-01T00:00:00Z。
func timePtr(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return &t
}
