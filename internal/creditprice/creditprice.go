// Package creditprice 从真实请求的 usage.credit 反推 WorkBuddy 积分单价。
//
// 定位：**纯观测 + 面板展示**。不参与 ModelRate / 选号 / credit-floor /
// pool.NoteModelCost 任何决策；改价、删账本都不会影响路由和计费。
//
// 数据来源与口径：
//   - 每次成功请求的 usage.credit 是本次真实扣除的积分；
//   - 同一请求的 prompt 拆成「缓存命中 / 未命中」，加上 completion，按
//     credit ≈ miss×输入价 + hit×缓存价 + output×输出价 做非负最小二乘；
//   - 系数单位是「积分 / 百万 token」；
//   - 有效价 = Σcredit / Σtoken，不依赖拟合，只要有样本就一定给。
//
// 存储：data/credit-prices.json，按 (小时/日, realm, model) 存充分统计量，
// 不存 uid、不存 prompt、不存任何凭证。小时桶保留 90 天后折叠为日桶，日桶
// 保留 3 年；30 秒防抖原子写。
package creditprice

import (
	"encoding/json"
	"fmt"
	"log"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/atomicfile"
	"github.com/linguo2625469/workbuddy2api-panel/internal/modelid"
)

const (
	// Currency / Unit 面板展示口径：WorkBuddy 积分 / 百万 token。
	Currency = "credits"
	Unit     = "per_1m_tokens"

	// fileVersion 落盘格式版本。
	fileVersion = 1
	// hourlyKeep 小时桶保留期；更早折叠为日桶。
	hourlyKeep = 90 * 24 * time.Hour
	// dailyKeep 日桶保留期。
	dailyKeep = 3 * 365 * 24 * time.Hour
	// flushInterval 防抖落盘间隔。
	flushInterval = 30 * time.Second
	// rollupInterval 定期折叠间隔；main 启动时已先 Rollup 一次。
	rollupInterval = 10 * time.Minute
	// maxBuckets 桶数硬上限；超了立即折叠并丢最旧日桶。
	maxBuckets = 200_000
	// minHourSamples 参与「高峰簇」选择的小时最少样本数。
	//
	// 三档拟合有 3 个参数，10 条样本的小时拟合噪声很大；宁可用当天/窗口的
	// 聚合拟合，也不要把噪声当峰谷。DeepSeek 这类大流量模型每小时远超 20 条，
	// 峰谷识别不受影响。
	minHourSamples = 20
	// minComponentSamples 展示三档/两档单价的最低样本数。低于它只给有效价：
	// 6 条样本把一次请求的最低收费全摊到 output 上，可能算出 1.9 万积分/1M
	// 这种可笑数字；宁可显示 —。
	minComponentSamples = 20
)

const (
	hourLayout = "2006-01-02T15"
	dayLayout  = "2006-01-02"
)

// Sample 一次请求尝试的观测。Token 字段调用方负责把 -1 哨兵清成 0；
// Observe 仍会再钳一次，防止脏输入。
type Sample struct {
	Time             time.Time
	Realm            string
	Model            string
	PromptTokens     int64
	CompletionTokens int64
	CacheHitTokens   int64
	CacheMissTokens  int64
	HasCacheTokens   bool
	Credit           float64
	HasCredit        bool
}

// bucket 一个 (时间片, realm, model) 的充分统计量。
type bucket struct {
	Scope string     `json:"s"`
	Realm string     `json:"r"`
	Model string     `json:"m"`
	Req   int64      `json:"q"`            // 全部尝试数（含无 credit / 无 token）
	N     int64      `json:"n"`            // 有 credit + token 的样本数
	CU    int64      `json:"cu,omitempty"` // 缓存字段缺失的样本数
	CH    float64    `json:"ch,omitempty"` // 缓存已知样本的 Σhit（百万 token）
	CM    float64    `json:"cm,omitempty"` // 缓存已知样本的 Σmiss（百万 token）
	SX    [3]float64 `json:"x"`            // Σmiss, Σhit, Σcompletion（百万 token）
	SY    float64    `json:"y"`            // Σcredit
	SXY   [3]float64 `json:"xy"`           // Σx_i*y
	SXX   [6]float64 `json:"xx"`           // 对称 3×3 上三角
	SYY   float64    `json:"yy"`           // Σy²
}

// add 累计一次价格样本（不碰 Req；Req 在 Observe 里单独加）。
func (b *bucket) add(x [3]float64, y float64) {
	b.N++
	for i := 0; i < 3; i++ {
		b.SX[i] += x[i]
		b.SXY[i] += x[i] * y
		for j := i; j < 3; j++ {
			b.SXX[xxIdx[i][j]] += x[i] * x[j]
		}
	}
	b.SY += y
	b.SYY += y * y
}

func (b *bucket) normal() normal {
	return normal{
		n: b.N, req: b.Req, cu: b.CU, ch: b.CH, cm: b.CM,
		sx: b.SX, sxy: b.SXY, sy: b.SY, sxx: b.SXX, syy: b.SYY,
	}
}

func (b *bucket) merge(o *bucket) {
	b.Req += o.Req
	b.N += o.N
	b.CU += o.CU
	b.CH += o.CH
	b.CM += o.CM
	for i := 0; i < 3; i++ {
		b.SX[i] += o.SX[i]
		b.SXY[i] += o.SXY[i]
	}
	for i := 0; i < 6; i++ {
		b.SXX[i] += o.SXX[i]
	}
	b.SY += o.SY
	b.SYY += o.SYY
}

// file 落盘结构。
type file struct {
	Version int      `json:"version"`
	Saved   string   `json:"saved"`
	Buckets []bucket `json:"buckets"`
}

// Ledger 并发安全的实际积分单价账本。path 为空 = 纯内存（测试用）。
type Ledger struct {
	mu         sync.Mutex
	writeMu    sync.Mutex // 串行化落盘，避免 Stop 与后台 flush 并发写同一文件
	path       string
	buckets    map[string]*bucket
	dirty      bool
	err        string
	started    time.Time
	lastRollup time.Time
	running    bool

	stopOnce *sync.Once
	stop     chan struct{}
	done     chan struct{}
}

// New 创建账本；path 非空且文件存在时加载。加载失败只记日志、从空账本开始。
func New(path string) *Ledger {
	l := &Ledger{
		path:     path,
		buckets:  make(map[string]*bucket),
		started:  time.Now(),
		stopOnce: new(sync.Once),
		stop:     make(chan struct{}),
		done:     make(chan struct{}),
	}
	if path != "" {
		if err := l.load(); err != nil {
			log.Printf("[creditprice] 读取 %s 失败（从空账本开始）: %v", path, err)
			l.err = err.Error()
		}
	}
	return l
}

// Start 启动后台防抖落盘与折叠；Stop 前一直运行。
func (l *Ledger) Start() {
	if l == nil {
		return
	}
	l.mu.Lock()
	if l.running {
		l.mu.Unlock()
		return
	}
	l.running = true
	stop, done := l.stop, l.done
	l.mu.Unlock()
	go func() {
		defer close(done)
		t := time.NewTicker(flushInterval)
		defer t.Stop()
		for {
			select {
			case <-stop:
				l.flush(true)
				return
			case now := <-t.C:
				l.mu.Lock()
				last := l.lastRollup
				l.mu.Unlock()
				// 定期把 90 天前的小时桶折成日桶；main 启动时已先 Rollup 一次。
				if last.IsZero() || now.Sub(last) >= rollupInterval {
					l.Rollup(now)
				}
				l.flush(false)
			}
		}
	}()
}

// Stop 停止后台循环并做最后一次落盘。未 Start 时调用也不会阻塞。
func (l *Ledger) Stop() {
	if l == nil {
		return
	}
	l.mu.Lock()
	running := l.running
	stop, done := l.stop, l.done
	once := l.stopOnce
	l.mu.Unlock()
	if running && once != nil {
		// 捕获 once 而不是锁外读 l.stopOnce：并发 Stop 时 A 可能已复位成
		// 新的 Once，B 若读新 Once 会重复 close 旧 stop 通道。
		once.Do(func() { close(stop) })
		select {
		case <-done:
		case <-time.After(2 * time.Second):
		}
	}
	// 无论后台循环是否超时，都再落一次盘；writeMu 保证不会和后台 flush 并发写。
	l.flush(true)
	// 复位生命周期字段，允许 Stop 之后再次 Start；旧实现的 stopOnce/done
	// 一次性使用，重启后新观测会静默不落盘。
	l.mu.Lock()
	l.running = false
	l.stop = make(chan struct{})
	l.done = make(chan struct{})
	l.stopOnce = new(sync.Once)
	l.mu.Unlock()
}

// Observe 记录一次请求尝试。
//
// 没有 credit 或没有 token 时只增加 Req（用于覆盖率），不产生价格样本。
func (l *Ledger) Observe(s Sample) {
	if l == nil {
		return
	}
	if s.Time.IsZero() {
		s.Time = time.Now()
	}
	realm, model, ok := normalizeTarget(s.Realm, s.Model)
	if !ok {
		return
	}
	t := s.Time.In(time.Local)
	scope := "h:" + t.Format(hourLayout)
	key := bucketKey(scope, realm, model)

	prompt := s.PromptTokens
	if prompt < 0 {
		prompt = 0
	}
	completion := s.CompletionTokens
	if completion < 0 {
		completion = 0
	}

	l.mu.Lock()
	b := l.buckets[key]
	if b == nil {
		b = &bucket{Scope: scope, Realm: realm, Model: model}
		l.buckets[key] = b
	}
	b.Req++
	l.dirty = true
	if !s.HasCredit || prompt+completion <= 0 || !finite(s.Credit) || s.Credit < 0 {
		l.mu.Unlock()
		return
	}
	hit := int64(0)
	if s.HasCacheTokens {
		hit = s.CacheHitTokens
		if hit < 0 {
			hit = 0
		}
		if hit > prompt {
			hit = prompt
		}
	} else {
		// 上游没回缓存维度：按全未命中处理（保守，偏高），并记一条缺失。
		b.CU++
	}
	miss := prompt - hit
	b.add([3]float64{
		float64(miss) / 1e6,
		float64(hit) / 1e6,
		float64(completion) / 1e6,
	}, s.Credit)
	if s.HasCacheTokens {
		// 命中率只统计「缓存维度确实上报了」的样本；未知样本仍按全未命中
		// 参与价格拟合（保守），但不能把它的 prompt 算进命中率分母。
		b.CH += float64(hit) / 1e6
		b.CM += float64(miss) / 1e6
	}
	l.mu.Unlock()
}

// Rollup 把超过 hourlyKeep 的小时桶折叠为日桶，并清理超期日桶。
// 幂等：先合并再删源桶；同一小时反复折叠不会重复计数。
func (l *Ledger) Rollup(now time.Time) {
	if l == nil {
		return
	}
	cutoff := now.Add(-hourlyKeep)
	dailyCutoff := now.Add(-dailyKeep)

	l.mu.Lock()
	defer l.mu.Unlock()

	type move struct {
		from, to string
	}
	var moves []move
	for k, b := range l.buckets {
		if !strings.HasPrefix(b.Scope, "h:") {
			continue
		}
		ts, ok := parseScope(b.Scope)
		if !ok || !ts.Before(cutoff) {
			continue
		}
		day := "d:" + ts.Format(dayLayout)
		moves = append(moves, move{from: k, to: bucketKey(day, b.Realm, b.Model)})
	}
	for _, m := range moves {
		src := l.buckets[m.from]
		if src == nil {
			continue
		}
		if dst := l.buckets[m.to]; dst != nil {
			dst.merge(src)
		} else {
			cp := *src
			cp.Scope = strings.SplitN(m.to, "|", 2)[0]
			l.buckets[m.to] = &cp
		}
		delete(l.buckets, m.from)
	}
	removed := 0
	for k, b := range l.buckets {
		if !strings.HasPrefix(b.Scope, "d:") {
			continue
		}
		ts, ok := parseScope(b.Scope)
		if !ok || ts.Before(dailyCutoff) {
			delete(l.buckets, k)
			removed++
		}
	}
	// 桶数硬上限：先挤掉最旧的日桶；仍超限就挤最旧的小时桶。
	if len(l.buckets) > maxBuckets {
		type row struct {
			key string
			ts  time.Time
		}
		rows := make([]row, 0, len(l.buckets))
		for k, b := range l.buckets {
			ts, ok := parseScope(b.Scope)
			if !ok {
				ts = time.Time{}
			}
			rows = append(rows, row{key: k, ts: ts})
		}
		sort.Slice(rows, func(i, j int) bool { return rows[i].ts.Before(rows[j].ts) })
		for _, r := range rows {
			if len(l.buckets) <= maxBuckets {
				break
			}
			delete(l.buckets, r.key)
			removed++
		}
	}
	l.lastRollup = now
	if len(moves) > 0 || removed > 0 {
		l.dirty = true
	}
	if len(moves) > 0 {
		log.Printf("[creditprice] 折叠 %d 个小时桶为日桶（保留 %v 细粒度）", len(moves), hourlyKeep)
	}
}

// Len 当前桶数。
func (l *Ledger) Len() int {
	if l == nil {
		return 0
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.buckets)
}

// Describe 返回启动日志用的摘要。
func (l *Ledger) Describe() string {
	if l == nil {
		return "disabled"
	}
	l.mu.Lock()
	hourly, daily := 0, 0
	for _, b := range l.buckets {
		if strings.HasPrefix(b.Scope, "h:") {
			hourly++
		} else {
			daily++
		}
	}
	l.mu.Unlock()
	var sz int64
	if l.path != "" {
		if fi, err := os.Stat(l.path); err == nil {
			sz = fi.Size()
		}
	}
	return fmt.Sprintf("%d hourly, %d daily, file %d bytes", hourly, daily, sz)
}

// Save 立即落盘（测试 / 优雅停机备用）。
func (l *Ledger) Save() {
	if l != nil {
		l.flush(true)
	}
}

func (l *Ledger) load() error {
	raw, err := os.ReadFile(l.path)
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
	if f.Version > fileVersion {
		return fmt.Errorf("账本版本 %d 高于当前支持的 %d", f.Version, fileVersion)
	}
	for i := range f.Buckets {
		b := f.Buckets[i]
		if _, ok := parseScope(b.Scope); !ok {
			continue
		}
		realm, model, ok := normalizeTarget(b.Realm, b.Model)
		if !ok {
			continue
		}
		b.Realm, b.Model = realm, model
		// v1.32.2 之前的桶没有 CH/CM；若该桶从未出现过缓存字段缺失（CU=0），
		// 可以从 SX 无损恢复已知缓存和，让升级后命中率不是一片空白。
		if b.CH == 0 && b.CM == 0 && b.CU == 0 && b.N > 0 {
			b.CH, b.CM = b.SX[1], b.SX[0]
		}
		l.buckets[bucketKey(b.Scope, realm, model)] = &b
	}
	log.Printf("[creditprice] 已恢复 %d 个价格桶（%s）", len(l.buckets), l.path)
	return nil
}

func (l *Ledger) flush(force bool) {
	if l == nil || l.path == "" {
		return
	}
	l.writeMu.Lock()
	defer l.writeMu.Unlock()
	l.mu.Lock()
	if !l.dirty && !force {
		l.mu.Unlock()
		return
	}
	snap := file{Version: fileVersion, Saved: time.Now().Format(time.RFC3339), Buckets: make([]bucket, 0, len(l.buckets))}
	for _, b := range l.buckets {
		snap.Buckets = append(snap.Buckets, *b)
	}
	l.dirty = false
	l.mu.Unlock()

	raw, err := json.Marshal(snap)
	if err != nil {
		log.Printf("[creditprice] 序列化失败: %v", err)
		return
	}
	if err := os.MkdirAll(filepath.Dir(l.path), 0o755); err != nil {
		log.Printf("[creditprice] 建目录失败: %v", err)
		return
	}
	if err := atomicfile.Write(l.path, raw, 0o600); err != nil {
		log.Printf("[creditprice] 落盘失败: %v", err)
		l.mu.Lock()
		l.dirty = true // 写失败别把 dirty 清掉，后台 ticker 下次继续重试
		l.mu.Unlock()
	}
}

func bucketKey(scope, realm, model string) string {
	return scope + "|" + realm + "|" + model
}

func parseScope(scope string) (time.Time, bool) {
	switch {
	case strings.HasPrefix(scope, "h:"):
		t, err := time.ParseInLocation(hourLayout, strings.TrimPrefix(scope, "h:"), time.Local)
		return t, err == nil
	case strings.HasPrefix(scope, "d:"):
		t, err := time.ParseInLocation(dayLayout, strings.TrimPrefix(scope, "d:"), time.Local)
		return t, err == nil
	default:
		return time.Time{}, false
	}
}

// normalizeTarget 统一 realm/model：去 realm 前缀、空 realm 落 cn。
func normalizeTarget(realm, model string) (string, string, bool) {
	model = strings.TrimSpace(model)
	if model == "" {
		return "", "", false
	}
	r, bare, explicit := modelid.Split(model)
	if explicit {
		model = strings.TrimSpace(bare)
	}
	realm = strings.TrimSpace(realm)
	if realm == "" {
		if explicit {
			realm = r
		} else {
			realm = modelid.RealmCN
		}
	}
	if realm != modelid.RealmGlobal {
		realm = modelid.RealmCN
	}
	if model == "" {
		return "", "", false
	}
	return realm, model, true
}

// finite 判断浮点是否可用。
func finite(v float64) bool { return !math.IsNaN(v) && !math.IsInf(v, 0) }
