// Package usage 记录并聚合逐请求 token 用量，供面板「用量」视图展示。
//
// 与 internal/pool 的 TokenUsage 的区别：
//   - pool 的 TokenUsage 是**每账号一个累计计数器**，只保留总量与「最近一次」，
//     没有时间维度，也无法按模型/时间下钻；
//   - 本包按 (时间片, realm, uid, model, rate) 分桶累计，因此可以出「今天各模型各用了多少」
//     「这一小时 prompt 涨得多快」这类问题，且能长期保留。
//
// 保留策略（分片粒度自动降级，总量因此有界）：
//   - 近 hourlyKeep 小时内：小时桶（细粒度，看尖峰）
//   - 更早：折叠为日桶，**永久保留**（看长期趋势）
//
// 落盘：data/usage.json，原子替换 + 防抖刷新（默认 30s），重启不丢。
// 桶数上界 ≈ 账号数 × 模型数 × (hourlyKeep + 已过天数)，实测单桶约 90 字节。
package usage

import (
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/atomicfile"
	"github.com/linguo2625469/workbuddy2api-panel/internal/modelid"
	"github.com/linguo2625469/workbuddy2api-panel/internal/pricing"
)

// hourlyKeep 小时桶的保留时长；超出后折叠为日桶。
const hourlyKeep = 90 * 24 * time.Hour

// flushInterval 防抖落盘间隔。
const flushInterval = 30 * time.Second

// maxBuckets 桶数硬上限。超过时立即触发一次折叠，避免异常流量把内存/文件撑爆。
const maxBuckets = 400_000

// SearchModel 是搜索用量在既有 usage 桶里的内部保留模型键。
// 它不展示为真实模型；Snapshot 会把它单独聚合成 Search，并跳过模型明细。
const SearchModel = "__wb2api_search__"

// keySep 查询期复合聚合键（域 / 模型 / 倍率）的分隔符。这三个字段都不会含 NUL
// 字节，用 "\x00" 拼键不会被内容撞开；它只在内存聚合里用，不进落盘格式。
const keySep = "\x00"

// hourLayout / dayLayout 分片键的时间格式（本地时区，与用户直觉一致）。
const (
	hourLayout = "2006-01-02T15"
	dayLayout  = "2006-01-02"
)

// fileVersion 是 usage.json 的当前格式版本。版本 2 增加积分观测字段，版本 3
// 增加模型生效倍率分区，版本 4 增加前缀缓存命中/未命中累计，
// 版本 5 在顶层新增 key_buckets 按 API Key 归因（保留 Buckets 结构零回归/可安全回滚）。
const fileVersion = 5

// bucket 一个 (时间片, realm, uid, model, rate) 的累计量。
// JSON 字段名刻意取短，因为桶数量会随时间增长。
type bucket struct {
	Scope string  `json:"s"`            // "h:2006-01-02T15" 或 "d:2006-01-02"
	Realm string  `json:"r"`            // cn / global
	UID   string  `json:"u"`            // 账号 uid
	Model string  `json:"m"`            // 上游裸模型名
	Rate  string  `json:"x,omitempty"`  // 请求时生效积分倍率（规范化数值；旧桶为空）
	Req   int64   `json:"q"`            // 请求数（含失败）
	Err   int64   `json:"e"`            // 失败数
	PT    int64   `json:"p"`            // prompt tokens
	CT    int64   `json:"c"`            // completion tokens
	TT    int64   `json:"t"`            // total tokens（上游给什么用什么的合计）
	LatMs int64   `json:"l"`            // 延迟累计（ms）
	LatN  int64   `json:"ln"`           // 延迟样本数
	TPS   float64 `json:"v"`            // 吐字速率累计
	TPSN  int64   `json:"vn"`           // 速率样本数
	CR    float64 `json:"cr,omitempty"` // usage.credit 累计（仅明确存在的观测）
	CRN   int64   `json:"cn,omitempty"` // usage.credit 样本数（区分缺字段与真实 0）
	CRT   int64   `json:"ct,omitempty"` // 同时具备 credit 与 token 的 Token 合计
	CH    int64   `json:"ch,omitempty"` // 前缀缓存命中 token 累计（上游回该维度才累计）
	CM    int64   `json:"cm,omitempty"` // 前缀缓存未命中 token 累计
}

// file 落盘结构。KeyBuckets 与 Buckets 分离保存：兼容旧版 loader（按 uid 建键），
// 避免版本回滚时把按 key 拆分的桶当成同一个账号桶相互覆盖。
type file struct {
	Version    int      `json:"version"`
	Saved      string   `json:"saved"`
	Buckets    []bucket `json:"buckets"`
	KeyBuckets []bucket `json:"key_buckets,omitempty"`
}

// Recorder 并发安全的用量记录器。
type Recorder struct {
	mu         sync.Mutex
	writeMu    sync.Mutex // 串行化 ticker / 面板 Save / 停机 flush，防止旧快照后落盘
	path       string
	buckets    map[string]*bucket // key: scope|realm|uid|model|rate
	keyBuckets map[string]*bucket // key: scope|realm|keyID|model|rate
	dirty      bool
	started    time.Time

	stopOnce sync.Once
	stop     chan struct{}
	done     chan struct{}
}

// New 创建记录器。path 为空时禁用落盘（纯内存，测试用）。
func New(path string) *Recorder {
	r := &Recorder{
		path:       path,
		buckets:    make(map[string]*bucket),
		keyBuckets: make(map[string]*bucket),
		started:    time.Now(),
		stop:       make(chan struct{}),
		done:       make(chan struct{}),
	}
	if path != "" {
		if err := r.load(); err != nil {
			log.Printf("[usage] 读取 %s 失败（从零开始）: %v", path, err)
		}
	}
	return r
}

// Start 启动后台防抖落盘与折叠。Stop 前一直运行。
func (r *Recorder) Start() {
	go func() {
		defer close(r.done)
		t := time.NewTicker(flushInterval)
		defer t.Stop()
		for {
			select {
			case <-r.stop:
				r.flush(true)
				return
			case <-t.C:
				r.mu.Lock()
				n := len(r.buckets)
				r.mu.Unlock()
				if n > maxBuckets {
					r.Rollup(time.Now())
				}
				r.flush(false)
			}
		}
	}()
}

// Stop 停止后台循环并做最后一次落盘。
func (r *Recorder) Stop() {
	r.stopOnce.Do(func() { close(r.stop) })
	<-r.done
}

// Delta 一次请求尝试的用量增量（与 pool.TokenUsageDelta 同形，避免包间依赖）。
type Delta struct {
	PromptTokens     int64
	HasPromptTokens  bool
	CompletionTokens int64
	HasCompletion    bool
	TotalTokens      int64
	HasTotal         bool
	Credit           float64
	HasCredit        bool
	ModelRate        string
	// CacheHitTokens / CacheMissTokens 前缀缓存命中/未命中观测（issue #92）。
	HasCacheTokens  bool
	CacheHitTokens  int64
	CacheMissTokens int64
	LatencyMs       int64
	HasLatency      bool
	TokensPerSecond float64
	HasTPS          bool
	KeyID           string // 可选 API Key 归因（空 = 无归因，只写账号维度）
}

// applyBucketDelta 将一次请求的测量增量累加到单个桶。
func applyBucketDelta(b *bucket, d Delta, ok bool) {
	b.Req++
	if !ok {
		b.Err++
	}
	if d.HasPromptTokens {
		b.PT += d.PromptTokens
	}
	if d.HasCompletion {
		b.CT += d.CompletionTokens
	}
	if d.HasTotal {
		b.TT += d.TotalTokens
	} else if d.HasPromptTokens || d.HasCompletion {
		// 上游没给 total：用 pt+ct 兜底，保证总量口径连续。
		b.TT += d.PromptTokens + d.CompletionTokens
	}
	if d.HasCredit {
		b.CR += d.Credit
		b.CRN++
		// 比例只使用同一次请求同时具备 credit 与 token 的样本，避免把
		// 仅 token 的旧记录或仅 credit 的观测混进分母。
		if d.HasTotal {
			b.CRT += d.TotalTokens
		} else if d.HasPromptTokens || d.HasCompletion {
			b.CRT += d.PromptTokens + d.CompletionTokens
		}
	}
	if d.HasCacheTokens {
		b.CH += d.CacheHitTokens
		b.CM += d.CacheMissTokens
	}
	if d.HasLatency {
		b.LatMs += d.LatencyMs
		b.LatN++
	}
	if d.HasTPS {
		b.TPS += d.TokensPerSecond
		b.TPSN++
	}
}

// Add 记录一次请求尝试。
//
// ok=false 表示该次尝试失败（传输错误 / 上游 >=400 / 解析失败）。失败尝试通常
// 没有 usage，但**仍要计入请求数与失败数**——重试放大正是靠这一列才看得出来。
func (r *Recorder) Add(now time.Time, realm, uid, model string, d Delta, ok bool) {
	if r == nil {
		return
	}
	if realm == "" {
		realm = "cn"
	}
	if model == "" {
		model = "(unknown)"
	}
	scope := "h:" + now.Format(hourLayout)
	key := scope + "|" + realm + "|" + uid + "|" + model + "|" + d.ModelRate

	r.mu.Lock()
	defer r.mu.Unlock()

	b := r.buckets[key]
	if b == nil {
		b = &bucket{Scope: scope, Realm: realm, UID: uid, Model: model, Rate: d.ModelRate}
		r.buckets[key] = b
	}
	applyBucketDelta(b, d, ok)

	if d.KeyID != "" {
		if r.keyBuckets == nil {
			r.keyBuckets = make(map[string]*bucket)
		}
		kkey := scope + "|" + realm + "|" + d.KeyID + "|" + model + "|" + d.ModelRate
		kb := r.keyBuckets[kkey]
		if kb == nil {
			kb = &bucket{Scope: scope, Realm: realm, UID: d.KeyID, Model: model, Rate: d.ModelRate}
			r.keyBuckets[kkey] = kb
		}
		applyBucketDelta(kb, d, ok)
	}
	r.dirty = true
}

func rollupBucketMap(buckets map[string]*bucket, cutoff time.Time) int {
	type move struct{ from, to string }
	var moves []move
	for k, b := range buckets {
		if !strings.HasPrefix(b.Scope, "h:") {
			continue
		}
		ts, err := time.ParseInLocation(hourLayout, strings.TrimPrefix(b.Scope, "h:"), time.Local)
		if err != nil || !ts.Before(cutoff) {
			continue
		}
		day := "d:" + ts.Format(dayLayout)
		moves = append(moves, move{from: k, to: day + "|" + b.Realm + "|" + b.UID + "|" + b.Model + "|" + b.Rate})
	}
	for _, m := range moves {
		src := buckets[m.from]
		if src == nil {
			continue
		}
		dst := buckets[m.to]
		if dst == nil {
			cp := *src
			cp.Scope = strings.SplitN(m.to, "|", 2)[0]
			dst = &cp
			buckets[m.to] = dst
		} else {
			dst.Req += src.Req
			dst.Err += src.Err
			dst.PT += src.PT
			dst.CT += src.CT
			dst.TT += src.TT
			dst.LatMs += src.LatMs
			dst.LatN += src.LatN
			dst.TPS += src.TPS
			dst.TPSN += src.TPSN
			dst.CR += src.CR
			dst.CRN += src.CRN
			dst.CRT += src.CRT
			dst.CH += src.CH
			dst.CM += src.CM
		}
		delete(buckets, m.from)
	}
	return len(moves)
}

// Rollup 把超出 hourlyKeep 的小时桶折叠为日桶（按本地日历日）。
// 幂等：同一小时反复折叠不会重复计数（先累加再删源桶）。
func (r *Recorder) Rollup(now time.Time) {
	if r == nil {
		return
	}
	cutoff := now.Add(-hourlyKeep)

	r.mu.Lock()
	defer r.mu.Unlock()

	moved := rollupBucketMap(r.buckets, cutoff)
	movedKeys := rollupBucketMap(r.keyBuckets, cutoff)
	if moved > 0 || movedKeys > 0 {
		r.dirty = true
		log.Printf("[usage] 折叠 %d 个小时桶为日桶（按密钥 %d 个，保留 %v 细粒度）", moved, movedKeys, hourlyKeep)
	}
}

// ---------------------------------------------------------------- 持久化 ----

func (r *Recorder) load() error {
	raw, err := os.ReadFile(r.path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	var f file
	if err := json.Unmarshal(raw, &f); err != nil {
		return err
	}
	for i := range f.Buckets {
		b := f.Buckets[i]
		r.buckets[b.Scope+"|"+b.Realm+"|"+b.UID+"|"+b.Model+"|"+b.Rate] = &b
	}
	for i := range f.KeyBuckets {
		b := f.KeyBuckets[i]
		r.keyBuckets[b.Scope+"|"+b.Realm+"|"+b.UID+"|"+b.Model+"|"+b.Rate] = &b
	}
	log.Printf("[usage] 已恢复 %d 个用量桶（按密钥 %d 个，%s）", len(r.buckets), len(r.keyBuckets), r.path)
	return nil
}

func (r *Recorder) flush(force bool) {
	if r == nil || r.path == "" {
		return
	}
	r.writeMu.Lock()
	defer r.writeMu.Unlock()
	r.mu.Lock()
	if !r.dirty && !force {
		r.mu.Unlock()
		return
	}
	snap := file{
		Version:    fileVersion,
		Saved:      time.Now().Format(time.RFC3339),
		Buckets:    make([]bucket, 0, len(r.buckets)),
		KeyBuckets: make([]bucket, 0, len(r.keyBuckets)),
	}
	for _, b := range r.buckets {
		snap.Buckets = append(snap.Buckets, *b)
	}
	for _, b := range r.keyBuckets {
		snap.KeyBuckets = append(snap.KeyBuckets, *b)
	}
	r.dirty = false
	r.mu.Unlock()

	// 快照在 r.mu 外序列化/落盘，但 writeMu 保证同一时刻只有一个 writer；
	// 失败时恢复 dirty，下一轮 ticker 会重试。
	raw, err := json.Marshal(snap)
	if err != nil {
		log.Printf("[usage] 序列化失败: %v", err)
		r.mu.Lock()
		r.dirty = true
		r.mu.Unlock()
		return
	}
	if err := os.MkdirAll(filepath.Dir(r.path), 0o755); err != nil {
		log.Printf("[usage] 建目录失败: %v", err)
		r.mu.Lock()
		r.dirty = true
		r.mu.Unlock()
		return
	}
	if err := atomicfile.Write(r.path, raw, 0o600); err != nil {
		log.Printf("[usage] 落盘失败: %v", err)
		r.mu.Lock()
		r.dirty = true
		r.mu.Unlock()
	}
}

// Save 立即落盘（面板「刷新」或关闭前调用）。
func (r *Recorder) Save() { r.flush(true) }

// ---------------------------------------------------------------- 聚合 ----

// Agg 一组累计量。
// SearchAgg 搜索端点的基础用量画像。搜索不消耗模型 token，因此只统计
// 客户端请求、失败、成功率和端到端延迟。
type SearchAgg struct {
	Requests     int64   `json:"requests"`
	Errors       int64   `json:"errors"`
	SuccessRate  float64 `json:"success_rate"`
	AvgLatencyMs float64 `json:"avg_latency_ms"`
}

type Agg struct {
	Requests           int64   `json:"requests"`
	Errors             int64   `json:"errors"`
	PromptTokens       int64   `json:"prompt_tokens"`
	CompletionTok      int64   `json:"completion_tokens"`
	TotalTokens        int64   `json:"total_tokens"`
	Credits            float64 `json:"credits"`
	CreditSamples      int64   `json:"credit_samples"`
	CreditTokens       int64   `json:"credit_tokens"`
	CreditsPer1MTokens float64 `json:"credits_per_1m_tokens"`
	CacheHitTokens     int64   `json:"cache_hit_tokens,omitempty"`
	CacheMissTokens    int64   `json:"cache_miss_tokens,omitempty"`
	CacheHitRate       float64 `json:"cache_hit_rate,omitempty"`
	// SavedYuan 按模型官方 API 牌价折算的等价支出（元），即面板上的「已省」。
	// 纯展示字段：只由 SnapshotWindowPricing 填充，不参与计费/选号任何决策；
	// PricedTokens / UnpricedTokens 说明这个金额覆盖了多少 token（无牌价的模型
	// 不计金额，只把 token 计入 UnpricedTokens，绝不编造价格）。
	SavedYuan      float64 `json:"saved_yuan"`
	PricedTokens   int64   `json:"priced_tokens,omitempty"`
	UnpricedTokens int64   `json:"unpriced_tokens,omitempty"`
	AvgLatencyMs   float64 `json:"avg_latency_ms"`
	AvgTPS         float64 `json:"avg_tokens_per_second"`
}

// aggAcc 是聚合过程中的累加器：Agg 只放已算好的结果，均值需要样本数才能
// 正确加权（不能对每桶的均值再取平均），所以样本数留在这里。
type aggAcc struct {
	Agg
	latSum     int64
	latSamples int64
	tpsSum     float64
	tpsSamples int64
}

func (g *aggAcc) add(b *bucket) {
	g.Requests += b.Req
	g.Errors += b.Err
	g.PromptTokens += b.PT
	g.CompletionTok += b.CT
	g.TotalTokens += b.TT
	g.Credits += b.CR
	g.CreditSamples += b.CRN
	g.CreditTokens += b.CRT
	g.CacheHitTokens += b.CH
	g.CacheMissTokens += b.CM
	g.latSum += b.LatMs
	g.latSamples += b.LatN
	g.tpsSum += b.TPS
	g.tpsSamples += b.TPSN
}

func (g *aggAcc) merge(o *aggAcc) {
	if o == nil {
		return
	}
	g.Requests += o.Requests
	g.Errors += o.Errors
	g.PromptTokens += o.PromptTokens
	g.CompletionTok += o.CompletionTok
	g.TotalTokens += o.TotalTokens
	g.Credits += o.Credits
	g.CreditSamples += o.CreditSamples
	g.CreditTokens += o.CreditTokens
	g.CacheHitTokens += o.CacheHitTokens
	g.CacheMissTokens += o.CacheMissTokens
	g.SavedYuan += o.SavedYuan
	g.PricedTokens += o.PricedTokens
	g.UnpricedTokens += o.UnpricedTokens
	g.latSum += o.latSum
	g.latSamples += o.latSamples
	g.tpsSum += o.tpsSum
	g.tpsSamples += o.tpsSamples
}

// addCost 累计一次桶的官方价折算：有牌价 → 金额 + 已定价 token；无牌价 → token
// 记进 UnpricedTokens（金额不加，绝不按猜测的价算）。
func (g *aggAcc) addCost(yuan float64, priced bool, tokens int64) {
	if priced {
		g.SavedYuan += yuan
		g.PricedTokens += tokens
		return
	}
	if tokens > 0 {
		g.UnpricedTokens += tokens
	}
}

func (g *aggAcc) finish() Agg {
	a := g.Agg
	if g.latSamples > 0 {
		a.AvgLatencyMs = float64(g.latSum) / float64(g.latSamples)
	}
	if g.tpsSamples > 0 {
		a.AvgTPS = g.tpsSum / float64(g.tpsSamples)
	}
	if g.CreditTokens > 0 {
		a.CreditsPer1MTokens = g.Credits / float64(g.CreditTokens) * 1_000_000
	}
	if total := g.CacheHitTokens + g.CacheMissTokens; total > 0 {
		a.CacheHitRate = float64(g.CacheHitTokens) / float64(total) * 100
	}
	return a
}

// KeyedAgg 按某个维度聚合的一行。
type KeyedAgg struct {
	Key string `json:"key"`
	// Realm 该行所属域（cn / global）。账号行恒有值；模型行只在「该模型只出现在
	// 一个域」时填写，跨域合并的 by_model 行留空，分域明细看 by_model_realm。
	Realm string `json:"realm,omitempty"`
	Extra string `json:"extra,omitempty"` // 账号行放昵称
	// PriceNote 模型行的单价摘要（如「入 8 · 出 28 · 缓存 2」），by_model 与
	// by_model_realm 都可能带；未定价或跨域合并行为空（前端据此显示「未定价」）。
	PriceNote string `json:"price_note,omitempty"`
	Agg
}

// Point 时序上的一个点。
type Point struct {
	T     string `json:"t"`
	Scope string `json:"scope"` // "hour" | "day"
	Agg
}

// CreditAgg 积分扣除统计的一行。Key 在账号维度是 UID，在模型维度是裸模型名；
// Realm 是归一后的域（空域按 cn），模型维度按「域 + 模型 + 倍率」拆行；
// Rate 仅模型维度使用；比例分母只统计与 credit 同时存在的 Token 样本。
type CreditAgg struct {
	Key                string  `json:"key"`
	Realm              string  `json:"realm,omitempty"`
	Nickname           string  `json:"nickname,omitempty"`
	Rate               string  `json:"rate,omitempty"`
	Requests           int64   `json:"requests"`
	Credits            float64 `json:"credits"`
	CreditSamples      int64   `json:"credit_samples"`
	CreditTokens       int64   `json:"credit_tokens"`
	CreditsPer1MTokens float64 `json:"credits_per_1m_tokens"`
	CacheHitTokens     int64   `json:"cache_hit_tokens,omitempty"`
	CacheMissTokens    int64   `json:"cache_miss_tokens,omitempty"`
	CacheHitRate       float64 `json:"cache_hit_rate,omitempty"`
}

type creditAcc struct {
	CreditAgg
}

func (a *creditAcc) add(b *bucket) {
	a.Requests += b.Req
	a.Credits += b.CR
	a.CreditSamples += b.CRN
	a.CreditTokens += b.CRT
	a.CacheHitTokens += b.CH
	a.CacheMissTokens += b.CM
}

func (a *creditAcc) finish() CreditAgg {
	out := a.CreditAgg
	if a.CreditTokens > 0 {
		out.CreditsPer1MTokens = a.Credits / float64(a.CreditTokens) * 1_000_000
	}
	if total := a.CacheHitTokens + a.CacheMissTokens; total > 0 {
		out.CacheHitRate = float64(a.CacheHitTokens) / float64(total) * 100
	}
	return out
}

// PricingInfo 「已省」折算的元信息与汇总（面板「官方 API 价折算」卡片的数据源）。
//
// 只做展示：Enabled=false 表示这次快照没带牌价表（面板显示为未启用），
// 各金额与 token 计数保持零值，绝不估算。
type PricingInfo struct {
	Enabled           bool     `json:"enabled"`
	Currency          string   `json:"currency"`              // CNY
	Unit              string   `json:"unit"`                  // per_1m_tokens
	Models            int      `json:"models"`                // 牌价表行数
	Updated           string   `json:"updated"`               // 牌价快照日期
	Source            string   `json:"source"`                // seed / seed+file
	Error             string   `json:"error,omitempty"`       // 牌价文件最近一次加载错误
	PeakModels        []string `json:"peak_models,omitempty"` // 有峰谷价的模型（DeepSeek 系列）
	SavedYuan         float64  `json:"saved_yuan"`            // 本窗口已省（元）
	LifetimeSavedYuan float64  `json:"lifetime_saved_yuan"`   // 全库累计已省（元）
	CoveragePct       float64  `json:"coverage_pct"`          // 已定价 token / 全部 token
	UnpricedModels    []string `json:"unpriced_models,omitempty"`
	UnpricedModelCnt  int      `json:"unpriced_model_count,omitempty"`
}

// Snapshot 面板一次拉取的全部用量视图数据。
type Snapshot struct {
	Totals    Agg        `json:"totals"`
	ByRealm   []KeyedAgg `json:"by_realm"`
	ByAccount []KeyedAgg `json:"by_account"`
	ByModel   []KeyedAgg `json:"by_model"`
	// ByModelRealm 按「域 + 裸模型名」拆开的口径：同一模型在 cn / global 是两行，
	// 因为两域的牌价与额度口径不同。ByModel 仍是跨域合并口径（见 SnapshotWindowPricing）。
	ByModelRealm    []KeyedAgg  `json:"by_model_realm,omitempty"`
	ByKey           []KeyedAgg  `json:"by_key,omitempty"`
	Search          SearchAgg   `json:"search"`
	Series          []Point     `json:"series"`
	CreditByAccount []CreditAgg `json:"credit_by_account"`
	CreditByModel   []CreditAgg `json:"credit_by_model"`
	Buckets         int         `json:"buckets"`
	FileBytes       int64       `json:"file_bytes"`
	Since           string      `json:"since,omitempty"`
	// WindowFrom/WindowTo 本次实际生效的统计区间（本地时间，RFC3339），供面板
	// 回显口径——「自定义」区间下用户必须能确认服务端到底按哪段算的。
	// 空串 = 该侧不设界（全部历史 / 到今天为止）。
	WindowFrom string `json:"window_from,omitempty"`
	WindowTo   string `json:"window_to,omitempty"`
	Generated  string `json:"generated"`
	// Pricing 「已省」折算的元信息（无牌价表时 Enabled=false + 全零）。
	Pricing PricingInfo `json:"pricing"`
}

// Window 用量统计窗口。三种口径按优先级解析（见 bounds）：
//   - From/To 任一非零 → 显式区间 [From, To]（To 零值 = 不设上界）
//   - 否则 Hours>0     → 滚动窗口：当前整点往回 Hours-1 小时
//   - 否则             → 全部历史
//
// 为什么显式区间用「桶起点落在 [From, To] 内」判定而不是求交集：小时桶的粒度
// 就是一小时，用户选到 14:00 时把 14:00 这一小时的桶算进来符合直觉；同时这也
// 让 Hours 口径与历史行为逐位一致（原实现就是 ts.Before(from) 即跳过）。
type Window struct {
	Hours            int
	From             time.Time
	To               time.Time
	FoldHoursOver72h bool
}

// Bounds 导出窗口边界，供面板其它接口（如实测积分价格）复用同一套口径。
func (w Window) Bounds() (time.Time, time.Time) { return w.bounds() }

// bounds 解析出实际生效的 [from, to]；零值表示该侧不设界。
func (w Window) bounds() (time.Time, time.Time) {
	if !w.From.IsZero() || !w.To.IsZero() {
		return w.From, w.To
	}
	if w.Hours <= 0 {
		return time.Time{}, time.Time{}
	}
	h := w.Hours
	if h > 24*60 {
		h = 24 * 60
	}
	return time.Now().Truncate(time.Hour).Add(-time.Duration(h-1) * time.Hour), time.Time{}
}

// bucketTime 把桶 scope 解析成本地时间；脏 scope 返回 false（不进任何口径）。
func bucketTime(scope string) (time.Time, bool) {
	if strings.HasPrefix(scope, "h:") {
		ts, err := time.ParseInLocation(hourLayout, strings.TrimPrefix(scope, "h:"), time.Local)
		return ts, err == nil
	}
	ts, err := time.ParseInLocation(dayLayout, strings.TrimPrefix(scope, "d:"), time.Local)
	return ts, err == nil
}

// Snapshot 聚合**所选窗口内**的桶，产出面板一次拉取的全部用量视图数据。
//
// hours>0：窗口 = [当前整点-(hours-1)小时, now]，卡片汇总/按域/按账号/按模型/
// 时序**全部**按同一窗口口径统计——切窗口时所有数字随之变化（曾长期是"卡片为
// 全部历史累计、hours 只改时序分片"的口径，界面上被读成"筛选没生效"，已废弃）。
// 小时桶按整点入窗；日桶（Rollup 折叠出的长期数据）按日起点入窗，故小时窗口
// 天然不含更早的日桶。
// hours<=0：全部历史（含已折叠日桶），供「全部历史」选项看长期趋势。
//
// nicks 是 uid→昵称映射，仅用于展示。
func (r *Recorder) Snapshot(hours int, nicks map[string]string) Snapshot {
	return r.SnapshotWithRates(hours, nicks, nil)
}

// SnapshotWithRates 与 Snapshot 相同，但允许为缺少历史倍率的旧桶提供当前
// 模型倍率回填。currentRate 返回空串时该行按“未知倍率”聚合，不伪造价格。
func (r *Recorder) SnapshotWithRates(hours int, nicks map[string]string, currentRate func(realm, model string) string) Snapshot {
	return r.SnapshotWindow(Window{Hours: hours}, nicks, currentRate)
}

// SnapshotWindow 聚合**所选窗口内**的桶，产出面板一次拉取的全部用量视图数据。
//
// 窗口语义见 Window：滚动窗口（Hours）/ 显式区间（From-To）/ 全部历史。卡片汇总、
// 按域、按账号、按模型、时序**全部**按同一窗口口径统计——切窗口时所有数字随之变化
// （曾长期是"卡片为全部历史累计、hours 只改时序分片"的口径，界面上被读成"筛选没
// 生效"，已废弃）。小时桶按整点入窗；日桶（Rollup 折叠出的长期数据）按日起点入窗，
// 故小时窗口天然不含更早的日桶。
func (r *Recorder) SnapshotWindow(w Window, nicks map[string]string, currentRate func(realm, model string) string) Snapshot {
	return r.SnapshotWindowPricing(w, nicks, currentRate, nil)
}

// SnapshotWindowPricing 同 SnapshotWindow，额外按官方牌价表折算「已省」。
//
// prices 为 nil 时行为与 SnapshotWindow 完全一致（Pricing.Enabled=false、金额全零）。
//
// 折算刻意放在**查询时**做，不写进桶：改价后历史数字自动跟着修正，桶结构也不必
// 迁移。「已省」= Σ(命中×缓存价 + 未命中×输入价 + 输出×输出价) / 1e6；峰谷价按桶的
// 时间片取系数（小时桶精确到小时，日桶按当天高峰小时数加权）。
//
// 模型维度给两条口径：ByModel 跨域合并（同一模型一行，只在该模型只出现在一个域时
// 才补 Realm/PriceNote）；ByModelRealm 按「归一域 + 裸模型名」拆行（cn / global
// 各一行，各带自己的牌价摘要），供面板分域看单价与用量。桶格式不变，空域在查询期
// 归一为 cn。
func (r *Recorder) SnapshotWindowPricing(w Window, nicks map[string]string, currentRate func(realm, model string) string, prices *pricing.Table) Snapshot {
	if r == nil {
		return Snapshot{Generated: time.Now().Format(time.RFC3339), Pricing: pricingInfo(nil, Agg{}, 0, nil)}
	}
	from, to := w.bounds()
	explicit := !w.From.IsZero() || !w.To.IsZero()
	windowed := !from.IsZero() || !to.IsZero()

	r.mu.Lock()
	bs := make([]bucket, 0, len(r.buckets))
	for _, b := range r.buckets {
		bs = append(bs, *b)
	}
	kbs := make([]bucket, 0, len(r.keyBuckets))
	for _, b := range r.keyBuckets {
		kbs = append(kbs, *b)
	}
	r.mu.Unlock()

	var total aggAcc
	var search aggAcc
	realmAgg := map[string]*aggAcc{}
	acctAgg := map[string]*aggAcc{}
	acctRealm := map[string]string{}
	modelAgg := map[string]*aggAcc{}
	// modelRealms 原始模型名 → 出现过的归一域集合，供输出阶段判断 ByModel 行
	// 该不该补域与单价（只出现在一个域才敢标）。
	modelRealms := map[string]map[string]struct{}{}
	modelRealmAgg := map[string]*aggAcc{} // key: 归一域 + keySep + 裸模型名
	hourSeries := map[string]*aggAcc{}
	daySeries := map[string]*aggAcc{}
	creditAcctAgg := map[string]*creditAcc{}
	creditModelAgg := map[string]*creditAcc{}
	rateCache := map[string]string{}

	// 官方价折算状态：calc 为 nil = 本次快照没带牌价表，金额与 token 计数保持零值。
	// lifetime 累计全库（含窗口外）的已省金额，供卡片副标题展示「历史累计」。
	var calc *pricing.Calculator
	var lifetime float64
	unpriced := map[string]struct{}{}
	if prices != nil {
		calc = prices.NewCalculator()
	}
	// 时间片解析缓存：桶数远大于时间片数（同一小时会被多个账号/模型重复引用），
	// 而峰谷计价要求每个桶都知道自己的时间片，所以这里按 scope 解一次复用。
	tsCache := map[string]time.Time{}
	scopeTime := func(scope string) (time.Time, bool) {
		if ts, ok := tsCache[scope]; ok {
			return ts, true
		}
		ts, ok := bucketTime(scope)
		if ok {
			tsCache[scope] = ts
		}
		return ts, ok
	}

	// 数据起点（全库最早分片）：不受窗口影响，表示"记录自何时开始"。scope 字典序
	// 即时间序（同前缀内同格式排序；"d:" 恒早于 "h:"——日桶只来自 90 天前的小时折叠）。
	since := ""
	matched := 0
	for i := range bs {
		b := &bs[i]
		// 查询期把空 realm 归一为 cn（与 Add 写入时的默认一致）：旧文件或手改桶里的
		// "r":"" 按 cn 统计，避免同一模型/账号在「按域」里再裂出一行空域。桶格式不动。
		realm := canonicalUsageRealm(b.Realm)
		// 裸模型名每桶只算一次，牌价折算、未定价清单、积分维度共用同一口径。
		model := canonicalUsageModel(b.Model)
		if b.Scope < since || since == "" {
			since = b.Scope
		}
		ts, tsOK := scopeTime(b.Scope)
		// 折算放在窗口过滤之前：窗口外的桶也要进「历史累计已省」。
		yuan, priced := 0.0, false
		tokens := b.PT + b.CT
		if calc != nil && tsOK {
			yuan, priced = calc.Cost(realm, model, ts,
				strings.HasPrefix(b.Scope, "h:"), b.PT, b.CT, b.CH, b.CM)
			if priced {
				lifetime += yuan
			}
		}
		if windowed {
			// 解析失败的脏桶不进窗口聚合（也不该出现在任何口径里）。
			if !tsOK {
				continue
			}
			if !from.IsZero() && ts.Before(from) {
				continue
			}
			if !to.IsZero() && ts.After(to) {
				continue
			}
		}
		matched++
		total.add(b)
		isSearch := b.Model == SearchModel
		if isSearch {
			search.add(b)
		}
		if calc != nil {
			total.addCost(yuan, priced, tokens)
			if !priced && tokens > 0 {
				unpriced[model] = struct{}{}
			}
		}

		if realmAgg[realm] == nil {
			realmAgg[realm] = &aggAcc{}
		}
		realmAgg[realm].add(b)
		if calc != nil {
			realmAgg[realm].addCost(yuan, priced, tokens)
		}

		// 搜索请求在选号前失败时没有 UID；这种请求只进总量/域/时序和
		// 独立搜索区块，不制造一行空账号。
		if b.UID != "" {
			if acctAgg[b.UID] == nil {
				acctAgg[b.UID] = &aggAcc{}
			}
			acctAgg[b.UID].add(b)
			if calc != nil {
				acctAgg[b.UID].addCost(yuan, priced, tokens)
			}
		}
		// 一个账号只属于一个 realm，这里记下来供前端展示「域」列；
		// keyed() 的 Realm 字段默认是空的（它按 key 分组，不知道 realm）。
		if acctRealm[b.UID] == "" {
			acctRealm[b.UID] = realm
		}

		// 搜索不是模型；不要让它出现在模型明细或模型价格账本里。
		if !isSearch {
			// ByModel 是跨域合并口径（同一模型在 cn/global 只算一行）。
			if modelAgg[b.Model] == nil {
				modelAgg[b.Model] = &aggAcc{}
			}
			modelAgg[b.Model].add(b)
			if calc != nil {
				modelAgg[b.Model].addCost(yuan, priced, tokens)
			}
			// 再按「归一域 + 裸模型名」聚合一层：两域的牌价/额度口径不同，面板要看分域
			// 明细；键用归一后的模型名，避免 cn:/cn/ 等写法在同一域内又裂成多行。
			if modelRealms[b.Model] == nil {
				modelRealms[b.Model] = map[string]struct{}{}
			}
			modelRealms[b.Model][realm] = struct{}{}
			mrKey := realm + keySep + model
			if modelRealmAgg[mrKey] == nil {
				modelRealmAgg[mrKey] = &aggAcc{}
			}
			modelRealmAgg[mrKey].add(b)
			if calc != nil {
				modelRealmAgg[mrKey].addCost(yuan, priced, tokens)
			}
		}

		if strings.HasPrefix(b.Scope, "h:") {
			scope := strings.TrimPrefix(b.Scope, "h:")
			if hourSeries[scope] == nil {
				hourSeries[scope] = &aggAcc{}
			}
			hourSeries[scope].add(b)
			if calc != nil {
				hourSeries[scope].addCost(yuan, priced, tokens)
			}
		} else {
			scope := strings.TrimPrefix(b.Scope, "d:")
			if daySeries[scope] == nil {
				daySeries[scope] = &aggAcc{}
			}
			daySeries[scope].add(b)
			if calc != nil {
				daySeries[scope].addCost(yuan, priced, tokens)
			}
		}
		if b.CRN > 0 {
			ca := creditAcctAgg[b.UID]
			if ca == nil {
				ca = &creditAcc{CreditAgg: CreditAgg{
					Key:      b.UID,
					Realm:    realm,
					Nickname: nicks[b.UID],
				}}
				creditAcctAgg[b.UID] = ca
			}
			ca.add(b)

			rate := b.Rate
			if rate == "" && currentRate != nil {
				cacheKey := realm + keySep + model
				if cached, ok := rateCache[cacheKey]; ok {
					rate = cached
				} else {
					rate = currentRate(realm, model)
					rateCache[cacheKey] = rate
				}
			}
			// 同模型同倍率在两个域是两笔不同的额度记录，键里必须带域，否则
			// 跨域积分会被合成一行、比例也一起失真。
			modelKey := realm + keySep + model + keySep + rate
			cm := creditModelAgg[modelKey]
			if cm == nil {
				cm = &creditAcc{CreditAgg: CreditAgg{Key: model, Realm: realm, Rate: rate}}
				creditModelAgg[modelKey] = cm
			}
			cm.add(b)
		}
	}

	keyAgg := map[string]*aggAcc{}
	for i := range kbs {
		kb := &kbs[i]
		ts, tsOK := scopeTime(kb.Scope)
		if windowed {
			if !tsOK {
				continue
			}
			if !from.IsZero() && ts.Before(from) {
				continue
			}
			if !to.IsZero() && ts.After(to) {
				continue
			}
		}
		if keyAgg[kb.UID] == nil {
			keyAgg[kb.UID] = &aggAcc{}
		}
		keyAgg[kb.UID].add(kb)
		if calc != nil && tsOK {
			yuan, priced := calc.Cost(canonicalUsageRealm(kb.Realm), canonicalUsageModel(kb.Model), ts,
				strings.HasPrefix(kb.Scope, "h:"), kb.PT, kb.CT, kb.CH, kb.CM)
			keyAgg[kb.UID].addCost(yuan, priced, kb.PT+kb.CT)
		}
	}

	totals := total.finish()
	searchAgg := search.finish()
	searchOut := SearchAgg{
		Requests:     searchAgg.Requests,
		Errors:       searchAgg.Errors,
		AvgLatencyMs: searchAgg.AvgLatencyMs,
	}
	if searchOut.Requests > 0 {
		searchOut.SuccessRate = float64(searchOut.Requests-searchOut.Errors) / float64(searchOut.Requests) * 100
	}
	snap := Snapshot{
		Totals: totals,
		ByRealm: keyed(realmAgg, func(k string) (string, string) {
			return k, ""
		}),
		ByAccount: keyed(acctAgg, func(k string) (string, string) {
			return k, nicks[k]
		}),
		ByModel:         keyed(modelAgg, func(k string) (string, string) { return k, "" }),
		ByModelRealm:    modelRealmKeyed(modelRealmAgg, prices),
		ByKey:           keyed(keyAgg, func(k string) (string, string) { return k, "" }),
		Search:          searchOut,
		CreditByAccount: creditKeyed(creditAcctAgg),
		CreditByModel:   creditKeyed(creditModelAgg),
		Buckets:         matched,
		Generated:       time.Now().Format(time.RFC3339),
		Pricing:         pricingInfo(prices, totals, lifetime, unpriced),
	}
	for i := range snap.ByAccount {
		snap.ByAccount[i].Realm = acctRealm[snap.ByAccount[i].Key]
	}
	for i := range snap.ByModel {
		row := &snap.ByModel[i]
		// 只有「该模型只出现在一个域」时才补域与单价：跨域合并行如果标上某一个域的
		// 价，看起来就像整行都在那个域跑，属于误导——分域明细看 by_model_realm。
		realms := modelRealms[row.Key]
		if len(realms) != 1 {
			continue
		}
		for realm := range realms {
			row.Realm = realm
			row.PriceNote = usagePriceNote(prices, realm, row.Key)
		}
	}

	// 若请求开启了长窗按天聚合（>72h 或小时点数 >96 或已混有历史日桶），把 hourSeries 归并进 daySeries，
	// 避免 7 天 / 30 天 / 全部历史返回上千根小时柱把前端图表挤成实墙。
	if w.FoldHoursOver72h && len(hourSeries) > 0 && shouldFoldHoursToDays(from, to, hourSeries, daySeries, w.Hours) {
		for hKey, acc := range hourSeries {
			dKey := hKey
			if len(hKey) >= len(dayLayout) {
				dKey = hKey[:len(dayLayout)]
			}
			if daySeries[dKey] == nil {
				daySeries[dKey] = &aggAcc{}
			}
			daySeries[dKey].merge(acc)
		}
		hourSeries = map[string]*aggAcc{}
	}

	// 日点（升序）+ 小时点（升序）拼成一条连续时序。
	dayKeys := make([]string, 0, len(daySeries))
	for k := range daySeries {
		dayKeys = append(dayKeys, k)
	}
	sort.Strings(dayKeys)
	for _, k := range dayKeys {
		snap.Series = append(snap.Series, Point{T: k, Scope: "day", Agg: daySeries[k].finish()})
	}
	hourKeys := make([]string, 0, len(hourSeries))
	for k := range hourSeries {
		hourKeys = append(hourKeys, k)
	}
	sort.Strings(hourKeys)
	for _, k := range hourKeys {
		snap.Series = append(snap.Series, Point{T: k, Scope: "hour", Agg: hourSeries[k].finish()})
	}

	if r.path != "" {
		if fi, err := os.Stat(r.path); err == nil {
			snap.FileBytes = fi.Size()
		}
	}
	// since 去掉 scope 前缀（"h:2026-09-16T13" → "2026-09-16T13"）给前端展示；
	// 无任何桶时保持空（无数据不伪造起点）。
	snap.Since = strings.TrimPrefix(strings.TrimPrefix(since, "h:"), "d:")
	// 回显实际生效的区间：**仅显式区间口径**。滚动窗口由 hours 表达（前端自己
	// 知道选的是哪个预设），全部历史没有区间——两者回显都会变成噪音。
	if explicit {
		if !w.From.IsZero() {
			snap.WindowFrom = w.From.Format(time.RFC3339)
		}
		if !w.To.IsZero() {
			snap.WindowTo = w.To.Format(time.RFC3339)
		}
	}
	return snap
}

// shouldFoldHoursToDays 判断当前窗口的时序是否需要从小时点归并为天点。
// hours 用于识别滚动窗口：Hours=72 的 from 按整点回推，若用 time.Now() 再算差值，
// 整点后几分钟就会被误判成 >72h；滚动窗口应直接按声明的小时数判断。
func shouldFoldHoursToDays(from, to time.Time, hourSeries, daySeries map[string]*aggAcc, hours int) bool {
	if len(daySeries) > 0 || len(hourSeries) > 96 {
		return true
	}
	if hours > 72 {
		return true
	}
	const limit = 72*time.Hour + time.Minute
	if !from.IsZero() {
		end := to
		if end.IsZero() {
			// Hours 是滚动窗口的权威口径；Hours<=72 时不要用当前分钟数把窗口撑大。
			if hours > 0 {
				return false
			}
			end = time.Now()
		}
		if end.Sub(from) > limit {
			return true
		}
	}
	var minK, maxK string
	for k := range hourSeries {
		if minK == "" || k < minK {
			minK = k
		}
		if maxK == "" || k > maxK {
			maxK = k
		}
	}
	if minK != "" && maxK != "" && minK != maxK {
		t0, err0 := time.ParseInLocation(hourLayout, minK, time.Local)
		t1, err1 := time.ParseInLocation(hourLayout, maxK, time.Local)
		if err0 == nil && err1 == nil && t1.Sub(t0) > limit {
			return true
		}
	}
	return false
}

// canonicalUsageModel 把「模型 ID 的各种客户端写法」归并为裸模型名，供快照按
// 模型维度聚合。
//
// 历史数据/旧客户端可能带 realm 前缀，且 models.id_style 允许展示侧用斜杠
// （cn/xxx）；两者都必须归并到同一个裸名，否则同一模型会在「用量 → 按模型」
// 里裂成多行。前缀解析统一走 modelid.Split（与请求侧同源，不维护第二套规则）；
// 空模型名（含只有前缀的情况）统一记 "(unknown)"，与历史口径一致。
func canonicalUsageModel(model string) string {
	model = strings.TrimSpace(model)
	if _, bare, explicit := modelid.Split(model); explicit {
		model = bare
	}
	if model == "" {
		return "(unknown)"
	}
	return model
}

// canonicalUsageRealm 归一用量域：空串统一当 cn。
//
// Add 写入时已经把空域改成 cn，所以空域只会出现在旧文件或手改的桶里；查询期
// 再归一一次，避免同一账号/模型在「按域」「按模型分域」里多出一行空域。只影响
// 聚合口径，桶结构和落盘内容都不动。
func canonicalUsageRealm(realm string) string {
	if realm == "" {
		return "cn"
	}
	return realm
}

// usagePriceNote 某域某模型的单价摘要（如「入 8 · 出 28 · 缓存 2」）。
// 没有牌价表或该模型未定价时返回空串——绝不编价格。
func usagePriceNote(prices *pricing.Table, realm, model string) string {
	if prices == nil {
		return ""
	}
	pr, ok := prices.Lookup(realm, canonicalUsageModel(model))
	if !ok {
		return ""
	}
	return pr.Summary()
}

// modelRealmKeyed 把「归一域 + 裸模型名」的聚合结果转成行：Key 是裸模型名，
// Realm 是该行所属域，PriceNote 取该域该模型的单价摘要（未定价留空）。
//
// 同一模型在两个域就是两行：两域牌价不同，面板据 Realm 分列展示。
func modelRealmKeyed(m map[string]*aggAcc, prices *pricing.Table) []KeyedAgg {
	out := make([]KeyedAgg, 0, len(m))
	for k, v := range m {
		realm, model, _ := strings.Cut(k, keySep)
		out = append(out, KeyedAgg{
			Key:       model,
			Realm:     realm,
			PriceNote: usagePriceNote(prices, realm, model),
			Agg:       v.finish(),
		})
	}
	sortKeyedAggs(out)
	return out
}

func creditKeyed(m map[string]*creditAcc) []CreditAgg {
	out := make([]CreditAgg, 0, len(m))
	for _, v := range m {
		out = append(out, v.finish())
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Credits != out[j].Credits {
			return out[i].Credits > out[j].Credits
		}
		if out[i].CreditTokens != out[j].CreditTokens {
			return out[i].CreditTokens > out[j].CreditTokens
		}
		if out[i].Key != out[j].Key {
			return out[i].Key < out[j].Key
		}
		if out[i].Rate != out[j].Rate {
			return out[i].Rate < out[j].Rate
		}
		// 同 key 同倍率还会因域不同出多行，realm 兜底成全序（否则先后随 map 迭代变）。
		return out[i].Realm < out[j].Realm
	})
	return out
}

// pricingInfo 组装「已省」元信息：牌价表身份 + 本窗口金额 + 覆盖率 + 未定价模型。
//
// prices 为 nil（未接线/测试裸用）时返回 Enabled=false 的全零结构：面板据此显示
// 「牌价未启用」，而不是把 0 当成"真的省了 0 元"。
func pricingInfo(prices *pricing.Table, totals Agg, lifetime float64, unpriced map[string]struct{}) PricingInfo {
	if prices == nil {
		return PricingInfo{}
	}
	m := prices.Meta()
	info := PricingInfo{
		Enabled:           true,
		Currency:          m.Currency,
		Unit:              m.Unit,
		Models:            m.Models,
		Updated:           m.Updated,
		Source:            m.Source,
		Error:             m.Error,
		PeakModels:        m.PeakModels,
		SavedYuan:         totals.SavedYuan,
		LifetimeSavedYuan: lifetime,
	}
	if info.Source == "" {
		info.Source = "seed"
	}
	if total := totals.PricedTokens + totals.UnpricedTokens; total > 0 {
		info.CoveragePct = float64(totals.PricedTokens) / float64(total) * 100
	}
	if len(unpriced) > 0 {
		names := make([]string, 0, len(unpriced))
		for n := range unpriced {
			names = append(names, n)
		}
		sort.Strings(names)
		info.UnpricedModelCnt = len(names)
		if len(names) > 20 { // 响应体有界：只透出前 20 个，数量另给
			names = names[:20]
		}
		info.UnpricedModels = names
	}
	return info
}

func keyed(m map[string]*aggAcc, label func(string) (string, string)) []KeyedAgg {
	out := make([]KeyedAgg, 0, len(m))
	for k, v := range m {
		key, extra := label(k)
		out = append(out, KeyedAgg{Key: key, Extra: extra, Agg: v.finish()})
	}
	sortKeyedAggs(out)
	return out
}

// sortKeyedAggs 按总量降序、同量按请求数降序、再按 key/realm 升序，保证输出稳定
// （前端 diff 不抖）。by_model_realm 里同一模型会按域出两行（key 相同），所以
// Realm 也要参与比较，否则同量行的先后顺序会随 map 迭代顺序变。
func sortKeyedAggs(out []KeyedAgg) {
	sort.Slice(out, func(i, j int) bool {
		if out[i].TotalTokens != out[j].TotalTokens {
			return out[i].TotalTokens > out[j].TotalTokens
		}
		if out[i].Requests != out[j].Requests {
			return out[i].Requests > out[j].Requests
		}
		if out[i].Key != out[j].Key {
			return out[i].Key < out[j].Key
		}
		return out[i].Realm < out[j].Realm
	})
}

// ModelSuccessStat 某个 (域, 模型) 在全历史用量桶里的累计成功数与最近时间。
// 用于 modelavail 首次启动空账本回填，保证已跑通的老模型立即可标为「可用」。
type ModelSuccessStat struct {
	Realm     string
	Model     string
	Successes int64
	LastAt    time.Time
}

// ModelSuccessStats 按 (realm, model) 汇总全历史成功请求数（Req - Err > 0）。
func (r *Recorder) ModelSuccessStats() []ModelSuccessStat {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.buckets) == 0 {
		return nil
	}
	type agg struct {
		realm     string
		model     string
		successes int64
		lastAt    time.Time
	}
	by := make(map[string]*agg)
	for _, b := range r.buckets {
		if b == nil || b.Model == "" || b.Model == SearchModel || b.Model == "(unknown)" {
			continue
		}
		okN := b.Req - b.Err
		if okN <= 0 {
			continue
		}
		realm := b.Realm
		if realm == "" {
			realm = modelid.RealmCN
		}
		var ts time.Time
		switch {
		case strings.HasPrefix(b.Scope, "h:"):
			ts, _ = time.ParseInLocation(hourLayout, strings.TrimPrefix(b.Scope, "h:"), time.Local)
		case strings.HasPrefix(b.Scope, "d:"):
			ts, _ = time.ParseInLocation(dayLayout, strings.TrimPrefix(b.Scope, "d:"), time.Local)
		}
		if ts.IsZero() {
			continue
		}
		k := realm + keySep + b.Model
		a := by[k]
		if a == nil {
			a = &agg{realm: realm, model: b.Model}
			by[k] = a
		}
		a.successes += okN
		if ts.After(a.lastAt) {
			a.lastAt = ts
		}
	}
	if len(by) == 0 {
		return nil
	}
	out := make([]ModelSuccessStat, 0, len(by))
	for _, a := range by {
		out = append(out, ModelSuccessStat{
			Realm:     a.realm,
			Model:     a.model,
			Successes: a.successes,
			LastAt:    a.lastAt,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Realm != out[j].Realm {
			return out[i].Realm < out[j].Realm
		}
		return out[i].Model < out[j].Model
	})
	return out
}

// Describe 返回一行人类可读的占用摘要（启动日志用）。
func (r *Recorder) Describe() string {
	if r == nil {
		return "disabled"
	}
	r.mu.Lock()
	n := len(r.buckets)
	r.mu.Unlock()
	var sz int64
	if r.path != "" {
		if fi, err := os.Stat(r.path); err == nil {
			sz = fi.Size()
		}
	}
	return fmt.Sprintf("%d buckets, file %d bytes", n, sz)
}
