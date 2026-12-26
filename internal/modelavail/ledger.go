// Package modelavail 持久化记录每个 (域, 模型) 的实测可用性台账。
//
// 定位：**纯观测 + 面板展示**。与 pool 的临时模型冷却（6h–24h TTL）正交，
// 不干预选号、不改路由策略；即便进程重启、内存最近 100 条请求被大流量冲掉、
// 或 11158/11102 临时负缓存到期，面板依然知道哪些 Global 模型实测可用、哪些对
// 免费账号明确无权限（11158）或已下架（11102）。
//
// 状态转换口径：
//   - 任意一次真实成功观测（at >= LastBlockedAt）立即将 Verdict 翻为 ok 并清 Reason；
//   - 确定性拒绝（11158 无权限 / 11102 上游无此模型 / 归档回填的 model_blocked）
//     仅在 at 严格晚于 LastSuccessAt 时将 Verdict 置为拒绝态；
//   - 临时限流/拥塞（6004/429/5xx）不写入持久台账，由 pool.ModelLockView 实时表达。
//
// 存储：data/model-availability.json，30 秒防抖原子写（0600），优雅停机 flush。
package modelavail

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
)

const (
	fileVersion   = 1
	flushInterval = 30 * time.Second
	maxEntries    = 4096
)

// Verdict 模型实测可用性结论。
type Verdict string

const (
	VerdictUnknown Verdict = "unknown" // 尚无成功或确定性拒绝记录
	VerdictOK      Verdict = "ok"      // 实测可用
	VerdictDenied  Verdict = "denied"  // 11158：当前账号类型（如免费号）无权使用
	VerdictMissing Verdict = "missing" // 11102：上游目录残留、实际无此模型
	VerdictBlocked Verdict = "blocked" // 历史归档命中 model_blocked（未区分 11158/11102）
)

// Entry 单个 (域, 模型) 的持久观测记录。
type Entry struct {
	Realm         string    `json:"realm"`
	Model         string    `json:"model"`
	Verdict       Verdict   `json:"verdict"`
	Reason        string    `json:"reason,omitempty"`
	SuccessCount  int64     `json:"success_count,omitempty"`
	DeniedCount   int64     `json:"denied_count,omitempty"`
	MissingCount  int64     `json:"missing_count,omitempty"`
	BlockedCount  int64     `json:"blocked_count,omitempty"`
	LastSuccessAt time.Time `json:"last_success_at,omitempty"`
	LastBlockedAt time.Time `json:"last_blocked_at,omitempty"`
	UpdatedAt     time.Time `json:"updated_at"`
}

type filePayload struct {
	Version int     `json:"version"`
	Saved   string  `json:"saved"`
	Entries []Entry `json:"entries"`
}

// Ledger 并发安全的模型可用性持久化台账。path 为空表示纯内存（测试用）。
type Ledger struct {
	mu             sync.Mutex
	writeMu        sync.Mutex
	stopMu         sync.Mutex
	path           string
	entries        map[string]*Entry
	dirty          bool
	running        bool
	loadedFromDisk bool

	stopOnce *sync.Once
	stop     chan struct{}
	done     chan struct{}
}

// New 创建台账；path 非空且文件存在时自动加载。文件损坏时记日志并从空台账启动。
func New(path string) *Ledger {
	l := &Ledger{
		path:     path,
		entries:  make(map[string]*Entry),
		stopOnce: new(sync.Once),
		stop:     make(chan struct{}),
		done:     make(chan struct{}),
	}
	if path != "" {
		if err := l.load(); err != nil {
			log.Printf("[modelavail] 读取 %s 失败（从空台账开始）: %v", path, err)
		}
	}
	return l
}

// LoadedFromDisk 返回构造时磁盘上是否已有台账文件（供首次启动回填判定）。
func (l *Ledger) LoadedFromDisk() bool {
	if l == nil {
		return false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.loadedFromDisk
}

// Start 启动后台 30 秒防抖落盘循环。
func (l *Ledger) Start() {
	if l == nil {
		return
	}
	l.stopMu.Lock()
	defer l.stopMu.Unlock()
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
			case <-t.C:
				l.flush(false)
			}
		}
	}()
}

// Stop 停止后台循环并同步落盘；支持重复 Start/Stop。
func (l *Ledger) Stop() {
	if l == nil {
		return
	}
	l.stopMu.Lock()
	defer l.stopMu.Unlock()
	l.mu.Lock()
	running := l.running
	stop, done := l.stop, l.done
	once := l.stopOnce
	l.mu.Unlock()
	flushedByLoop := false
	if running && once != nil {
		once.Do(func() { close(stop) })
		select {
		case <-done:
			flushedByLoop = true
		case <-time.After(2 * time.Second):
		}
	}
	if !flushedByLoop {
		l.flush(true)
	}
	l.mu.Lock()
	l.running = false
	l.stop = make(chan struct{})
	l.done = make(chan struct{})
	l.stopOnce = new(sync.Once)
	l.mu.Unlock()
}

// Flush 立即同步落盘（有未写变更时写入）。
func (l *Ledger) Flush() {
	if l == nil {
		return
	}
	l.flush(false)
}

// Len 返回当前台账中的条目数。
func (l *Ledger) Len() int {
	if l == nil {
		return 0
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.entries)
}

// Describe 返回台账状态摘要，供启动日志打印。
func (l *Ledger) Describe() string {
	if l == nil {
		return "disabled"
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	var okN, deniedN, missingN, blockedN int
	for _, e := range l.entries {
		switch e.Verdict {
		case VerdictOK:
			okN++
		case VerdictDenied:
			deniedN++
		case VerdictMissing:
			missingN++
		case VerdictBlocked:
			blockedN++
		}
	}
	return fmt.Sprintf("%d 条（可用 %d · 无权限 %d · 已下架 %d · 不可用 %d）",
		len(l.entries), okN, deniedN, missingN, blockedN)
}

// ObserveSuccess 记录一次真实成功请求。
func (l *Ledger) ObserveSuccess(realm, model string, at time.Time) {
	l.ObserveSuccessBatch(realm, model, 1, at)
}

// ObserveSuccessTime 仅推进最近成功时间并视情况置为 ok，不累加 SuccessCount
// （首次启动用 reqlog 校准 usage 小时/日桶精度时避免双重计数）。
func (l *Ledger) ObserveSuccessTime(realm, model string, at time.Time) {
	if l == nil {
		return
	}
	r, m, ok := normalizeTarget(realm, model)
	if !ok {
		return
	}
	if at.IsZero() {
		at = time.Now()
	}
	key := r + "\x00" + m

	l.mu.Lock()
	defer l.mu.Unlock()
	e := l.entries[key]
	if e == nil {
		if len(l.entries) >= maxEntries {
			return
		}
		e = &Entry{Realm: r, Model: m, Verdict: VerdictUnknown, SuccessCount: 1}
		l.entries[key] = e
	}
	if e.LastSuccessAt.IsZero() || at.After(e.LastSuccessAt) {
		e.LastSuccessAt = at
	}
	if e.LastBlockedAt.IsZero() || !e.LastSuccessAt.Before(e.LastBlockedAt) {
		e.Verdict = VerdictOK
		e.Reason = ""
	}
	if at.After(e.UpdatedAt) {
		e.UpdatedAt = at
	}
	l.dirty = true
}

// ObserveSuccessBatch 批量记录历史成功计数（首次启动从 usage.json 回填用）。
func (l *Ledger) ObserveSuccessBatch(realm, model string, count int64, at time.Time) {
	if l == nil || count <= 0 {
		return
	}
	r, m, ok := normalizeTarget(realm, model)
	if !ok {
		return
	}
	if at.IsZero() {
		at = time.Now()
	}
	key := r + "\x00" + m

	l.mu.Lock()
	defer l.mu.Unlock()
	e := l.entries[key]
	if e == nil {
		if len(l.entries) >= maxEntries {
			return
		}
		e = &Entry{Realm: r, Model: m, Verdict: VerdictUnknown}
		l.entries[key] = e
	}
	e.SuccessCount += count
	if e.LastSuccessAt.IsZero() || at.After(e.LastSuccessAt) {
		e.LastSuccessAt = at
	}
	// 成功时间不早于最近一次确定性拒绝，即认为该模型当前已可用。
	if e.LastBlockedAt.IsZero() || !e.LastSuccessAt.Before(e.LastBlockedAt) {
		e.Verdict = VerdictOK
		e.Reason = ""
	}
	if at.After(e.UpdatedAt) {
		e.UpdatedAt = at
	}
	l.dirty = true
}

// ClassifyBlockReason 识别上游模型级拒绝原因对应的持久结论。
// 仅 11158 / 11102 / 归档 model_blocked 会返回非 unknown；6004 等瞬时限流返回 unknown。
func ClassifyBlockReason(reason string) Verdict {
	s := strings.TrimSpace(reason)
	if s == "" {
		return VerdictUnknown
	}
	lower := strings.ToLower(s)
	if strings.HasPrefix(lower, "11158") || strings.Contains(lower, "not allowed for user type") {
		return VerdictDenied
	}
	if strings.HasPrefix(lower, "11102") || strings.Contains(lower, "service info not found") {
		return VerdictMissing
	}
	if lower == "model_blocked" || strings.HasPrefix(lower, "model_blocked") {
		return VerdictBlocked
	}
	return VerdictUnknown
}

// ObserveBlocked 记录一次确定性模型拒绝（11158/11102/归档 model_blocked）。
// 非确定性原因（如 6004 限流）直接忽略。
func (l *Ledger) ObserveBlocked(realm, model, reason string, at time.Time) {
	if l == nil {
		return
	}
	v := ClassifyBlockReason(reason)
	if v == VerdictUnknown {
		return
	}
	r, m, ok := normalizeTarget(realm, model)
	if !ok {
		return
	}
	if at.IsZero() {
		at = time.Now()
	}
	key := r + "\x00" + m

	l.mu.Lock()
	defer l.mu.Unlock()
	e := l.entries[key]
	if e == nil {
		if len(l.entries) >= maxEntries {
			return
		}
		e = &Entry{Realm: r, Model: m, Verdict: VerdictUnknown}
		l.entries[key] = e
	}
	switch v {
	case VerdictDenied:
		e.DeniedCount++
	case VerdictMissing:
		e.MissingCount++
	case VerdictBlocked:
		e.BlockedCount++
	}
	newerBlock := e.LastBlockedAt.IsZero() || at.After(e.LastBlockedAt)
	if newerBlock {
		e.LastBlockedAt = at
	}
	// 仅当拒绝时间严格晚于最近一次成功，才覆写 Verdict 为拒绝态；
	// 同为拒绝态时，精确码（11158/11102）优先于归档泛化的 model_blocked，且旧事件不覆盖新原因。
	if e.LastSuccessAt.IsZero() || at.After(e.LastSuccessAt) {
		trimmed := strings.TrimSpace(reason)
		curUnknown := e.Verdict == "" || e.Verdict == VerdictUnknown
		switch {
		case curUnknown || e.Verdict == VerdictOK:
			e.Verdict = v
			e.Reason = trimmed
		case e.Verdict == VerdictBlocked:
			e.Verdict = v
			if v != VerdictBlocked || newerBlock || e.Reason == "" {
				e.Reason = trimmed
			}
		case v != VerdictBlocked && (newerBlock || e.Verdict == v):
			prev := e.Verdict
			e.Verdict = v
			if newerBlock || prev != v || e.Reason == "" {
				e.Reason = trimmed
			}
		}
	}
	if at.After(e.UpdatedAt) {
		e.UpdatedAt = at
	}
	l.dirty = true
}

// Clear 清除单个 (域, 模型) 的持久观测记录（回到未测状态）。
func (l *Ledger) Clear(realm, model string) bool {
	if l == nil {
		return false
	}
	r, m, ok := normalizeTarget(realm, model)
	if !ok {
		return false
	}
	key := r + "\x00" + m
	l.mu.Lock()
	_, existed := l.entries[key]
	if existed {
		delete(l.entries, key)
		l.dirty = true
	}
	l.mu.Unlock()
	if existed {
		l.flush(false)
	}
	return existed
}

// Snapshot 返回以 "realm:model" 为键的浅拷贝快照。
func (l *Ledger) Snapshot() map[string]Entry {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.entries) == 0 {
		return map[string]Entry{}
	}
	out := make(map[string]Entry, len(l.entries))
	for _, e := range l.entries {
		out[e.Realm+":"+e.Model] = *e
	}
	return out
}

func normalizeTarget(realm, model string) (string, string, bool) {
	r := strings.ToLower(strings.TrimSpace(realm))
	m := strings.TrimSpace(model)
	if m == "" {
		return "", "", false
	}
	splitRealm, bare, explicit := modelid.Split(m)
	if explicit {
		if r == "" {
			r = splitRealm
		}
		m = bare
	}
	if m == "" {
		return "", "", false
	}
	if r != modelid.RealmGlobal {
		r = modelid.RealmCN
	}
	return r, m, true
}

func (l *Ledger) load() error {
	raw, err := os.ReadFile(l.path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	var payload filePayload
	if err := json.Unmarshal(raw, &payload); err != nil {
		return err
	}
	l.loadedFromDisk = true
	for _, e := range payload.Entries {
		r, m, ok := normalizeTarget(e.Realm, e.Model)
		if !ok {
			continue
		}
		if e.Verdict != VerdictOK && e.Verdict != VerdictDenied && e.Verdict != VerdictMissing && e.Verdict != VerdictBlocked {
			continue
		}
		cp := e
		cp.Realm = r
		cp.Model = m
		l.entries[r+"\x00"+m] = &cp
	}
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
	payload := filePayload{
		Version: fileVersion,
		Saved:   time.Now().Format(time.RFC3339),
		Entries: make([]Entry, 0, len(l.entries)),
	}
	for _, e := range l.entries {
		payload.Entries = append(payload.Entries, *e)
	}
	sort.Slice(payload.Entries, func(i, j int) bool {
		if payload.Entries[i].Realm != payload.Entries[j].Realm {
			return payload.Entries[i].Realm < payload.Entries[j].Realm
		}
		return payload.Entries[i].Model < payload.Entries[j].Model
	})
	l.dirty = false
	l.mu.Unlock()

	raw, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		log.Printf("[modelavail] 序列化失败: %v", err)
		l.mu.Lock()
		l.dirty = true
		l.mu.Unlock()
		return
	}
	if dir := filepath.Dir(l.path); dir != "" {
		_ = os.MkdirAll(dir, 0o755)
	}
	if err := atomicfile.Write(l.path, raw, 0o600); err != nil {
		log.Printf("[modelavail] 落盘失败: %v", err)
		l.mu.Lock()
		l.dirty = true
		l.mu.Unlock()
	}
}
