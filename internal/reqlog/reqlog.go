// Package reqlog 记录脱敏的请求级指标与可选 JSONL 归档。
//
// 内存指标有界保存最近 100 条并维护进程级计数；磁盘归档只写请求元数据，
// 不写提示词、响应正文、Authorization 或其它凭证。可选的调用来源（客户端 IP /
// User-Agent，见 Event.ClientIP/UserAgent）由 server 按配置开关决定是否填充。
// 归档队列满时丢弃并计数，不允许日志写盘阻塞模型请求。
package reqlog

import (
	"bufio"
	"bytes"
	"container/heap"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/modelid"
	"github.com/linguo2625469/workbuddy2api-panel/internal/tokrate"
)

const (
	recentLimit     = 100
	defaultFileMax  = int64(16 << 20)
	defaultQueue    = 1024
	defaultReadMax  = 1000
	archiveFileGlob = "requests-*.jsonl"
)

// NewRequestID 生成不含用户信息的本地请求 ID。
func NewRequestID() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err == nil {
		return fmt.Sprintf("req-%x", b[:])
	}
	return fmt.Sprintf("req-%d", time.Now().UnixNano())
}

const (
	OutcomeSuccess     = "success"
	OutcomeHTTPError   = "http_error"
	OutcomeStreamError = "stream_error"
	OutcomeInterrupted = "interrupted"
)

// Config 归档参数。Enabled=false 时仍保留内存指标。
type Config struct {
	Dir           string
	Enabled       bool
	RetentionDays int
	MaxBytes      int64
	FileMaxBytes  int64
	QueueSize     int
}

// Event 是一条脱敏请求记录。Account 只保存“昵称(uid8)”标签，不保存完整 UID。
//
// ClientIP / UserAgent 是**调用来源**：面板「运行日志」用它回答"这条请求是谁打进来的"。
// 二者由 server 侧按 logging.request_client_info 开关决定是否填充（关掉即保持空串，
// 归档里不会出现来源字段）——来源信息比 token 计数敏感，运营可自行决定是否落盘。
// 仍然不写提示词、响应正文、Authorization 或其它凭证。
type Event struct {
	Time             time.Time `json:"time"`
	RequestID        string    `json:"request_id"`
	Path             string    `json:"path"`
	Account          string    `json:"account,omitempty"`
	Model            string    `json:"model,omitempty"`
	Status           int       `json:"status"`
	OK               bool      `json:"ok"`
	Outcome          string    `json:"outcome"`
	DurationMs       int64     `json:"duration_ms"`
	TTFBMs           int64     `json:"ttfb_ms,omitempty"`
	Attempts         int       `json:"attempts,omitempty"`
	PromptTokens     int64     `json:"prompt_tokens,omitempty"`
	CompletionTokens int64     `json:"completion_tokens,omitempty"`
	TotalTokens      int64     `json:"total_tokens,omitempty"`
	Credit           float64   `json:"credit,omitempty"`
	HasCredit        bool      `json:"credit_known"`
	// CacheKnown 上游是否回了缓存维度。false 且 hit/miss 都为 0 表示“没报”，
	// 不等于“整段未命中”；成本回填据此区分。
	CacheKnown bool `json:"cache_known,omitempty"`
	// CacheHitTokens / CacheMissTokens 上游前缀缓存命中/未命中 token（issue #92）。
	// 上游未回该维度时两者皆零值省略；hit=0 + miss>0 即整段未命中。
	CacheHitTokens  int64 `json:"cache_hit_tokens,omitempty"`
	CacheMissTokens int64 `json:"cache_miss_tokens,omitempty"`
	// UpstreamModel / UpstreamProvider 上游实际应答模型/通道（usage.quota
	// 或 routing_info）。空 = 上游没报，不等于请求的模型就是实际模型。
	UpstreamModel    string `json:"upstream_model,omitempty"`
	UpstreamProvider string `json:"upstream_provider,omitempty"`
	ClientIP         string `json:"client_ip,omitempty"`
	UserAgent        string `json:"user_agent,omitempty"`
	// KeyID / KeyName 调用方网关 API Key 归因（非秘密标识与备注名称）。
	KeyID   string `json:"key_id,omitempty"`
	KeyName string `json:"key_name,omitempty"`
	// Realm 实际服务域（cn / global）。一个号都没选到的失败按请求声明的域记。
	// 面板「反代劣化」看板据此按域切分成功率。
	Realm string `json:"realm,omitempty"`
	// ErrKind 归一化失败分类（成功为空）。取值 = 上游错误分类
	// （channel_refused / content_blocked / model_blocked / soft_rate / model_busy /
	// upstream_busy / waf_block / server / …），外加 3 个本地合成值：
	// timeout（上游超时）、stream_read_error（流读取失败）、no_healthy_account（无号）。
	ErrKind string `json:"err_kind,omitempty"`
	// Fallback 本次请求发生了跨域回退（同名模型跨域回退 / 裸名跨域回退）。
	Fallback bool `json:"fallback,omitempty"`
	// Degraded 本次走了 Degraded 中性提示词（内容拦截降级期）。
	Degraded bool `json:"degraded,omitempty"`
	// SysAsUser 本次走过 system→user 角色搬移重试。
	SysAsUser bool `json:"sys_as_user,omitempty"`
}

// Filter 用于从归档中筛选最近记录。字符串字段一律「包含」匹配（大小写不敏感），
// 便于面板用一段 IP 前缀或 UA 片段捞请求；From/To 是闭区间（零值 = 该侧不设界），
// 供「今天 / 近 7 天 / 自定义区间」这类时间查询使用。
type Filter struct {
	Outcome           string
	Account           string
	Model             string
	UpstreamModel     string
	ModelMismatchOnly bool
	ClientIP          string
	UserAgent         string
	Key               string
	Query             string
	Realm             string
	ErrKind           string
	Status            int
	From              time.Time
	To                time.Time
}

// PageResult 分页读取请求归档的返回结构。
type PageResult struct {
	Entries []Event `json:"entries"`
	Total   int     `json:"total"`
	HasMore bool    `json:"has_more"`
	Limit   int     `json:"limit"`
	Offset  int     `json:"offset"`
}

// MaxArchiveOffset 面板归档分页允许的最大 offset。readPage 需要保留
// offset+limit 条候选，若不设上限，一个超大的 offset 会在扫描前直接分配巨量
// 内存。100 万条足够覆盖正常运维翻页，超出直接拒绝。
const MaxArchiveOffset = 10_000

type pageEvent struct {
	Event
	seq int
}

// pageHeap 保存“最近的 keep 条”中的最旧者；根是当前保留集合里最旧的事件。
// seq 用于同时间事件保持扫描顺序，等价于原来的 stable sort。
type pageHeap []pageEvent

func (h pageHeap) Len() int { return len(h) }
func (h pageHeap) Less(i, j int) bool {
	if h[i].Time.Equal(h[j].Time) {
		return h[i].seq < h[j].seq
	}
	return h[i].Time.Before(h[j].Time)
}
func (h pageHeap) Swap(i, j int) { h[i], h[j] = h[j], h[i] }
func (h *pageHeap) Push(x any)   { *h = append(*h, x.(pageEvent)) }
func (h *pageHeap) Pop() any {
	old := *h
	n := len(old)
	x := old[n-1]
	*h = old[:n-1]
	return x
}

// ArchiveStats 归档存储状态。
type ArchiveStats struct {
	Enabled       bool   `json:"enabled"`
	Dir           string `json:"dir,omitempty"`
	Files         int    `json:"files"`
	Bytes         int64  `json:"bytes"`
	DroppedWrites uint64 `json:"dropped_writes"`
	LastError     string `json:"last_error,omitempty"`
}

// Snapshot 一次面板读取的完整指标快照。
type Snapshot struct {
	StartedAt       time.Time    `json:"started_at"`
	Completed       int64        `json:"completed"`
	InFlight        int64        `json:"in_flight"`
	Succeeded       int64        `json:"succeeded"`
	Failed          int64        `json:"failed"`
	SuccessRate     float64      `json:"success_rate"`
	HTTPSuccessRate float64      `json:"http_success_rate"`
	AvgDurationMs   float64      `json:"avg_duration_ms"`
	Recent          []Event      `json:"recent"`
	Archive         ArchiveStats `json:"archive"`
}

// Recorder 并发安全的有界请求指标与归档记录器。
type Recorder struct {
	mu          sync.Mutex
	started     time.Time
	inFlight    int64
	completed   int64
	succeeded   int64
	httpSuccess int64
	durationSum int64
	recent      []Event
	archive     *archiveWriter
}

// New 创建记录器；Dir 为空或 Enabled=false 时只启用内存指标。
func New(cfg Config) *Recorder {
	if cfg.FileMaxBytes <= 0 {
		cfg.FileMaxBytes = defaultFileMax
	}
	if cfg.QueueSize <= 0 {
		cfg.QueueSize = defaultQueue
	}
	r := &Recorder{started: time.Now(), recent: make([]Event, 0, recentLimit)}
	r.archive = newArchiveWriter(cfg)
	return r
}

// Begin 标记一个请求进入处理。
func (r *Recorder) Begin() {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.inFlight++
	r.mu.Unlock()
}

// Record 记录一个请求完成事件并写入归档队列。
func (r *Recorder) Record(e Event) {
	if r == nil {
		return
	}
	if e.Time.IsZero() {
		e.Time = time.Now()
	}
	if e.Outcome == "" {
		if e.Status == 200 && e.OK {
			e.Outcome = OutcomeSuccess
		} else {
			e.Outcome = OutcomeHTTPError
		}
	}
	r.mu.Lock()
	if r.inFlight > 0 {
		r.inFlight--
	}
	r.completed++
	if e.OK {
		r.succeeded++
	}
	if e.Status >= 200 && e.Status < 300 {
		r.httpSuccess++
	}
	r.durationSum += e.DurationMs
	r.recent = append([]Event{e}, r.recent...)
	if len(r.recent) > recentLimit {
		r.recent = r.recent[:recentLimit]
	}
	r.mu.Unlock()
	if r.archive != nil {
		r.archive.enqueue(e)
	}
}

// Snapshot 返回进程内指标和归档状态。
func (r *Recorder) Snapshot() Snapshot {
	if r == nil {
		return Snapshot{}
	}
	r.mu.Lock()
	s := Snapshot{
		StartedAt: r.started,
		Completed: r.completed,
		InFlight:  r.inFlight,
		Succeeded: r.succeeded,
		Recent:    append([]Event(nil), r.recent...),
	}
	if r.completed > 0 {
		s.Failed = r.completed - r.succeeded
		s.SuccessRate = round1(float64(r.succeeded) / float64(r.completed) * 100)
		s.HTTPSuccessRate = round1(float64(r.httpSuccess) / float64(r.completed) * 100)
		s.AvgDurationMs = float64(r.durationSum) / float64(r.completed)
	}
	r.mu.Unlock()
	if r.archive != nil {
		s.Archive = r.archive.stats()
	}
	return s
}

// ReadArchive 返回最近的归档事件（按时间倒序）。limit<=0 时回落 200，最大 1000。
func (r *Recorder) ReadArchive(limit int, filter Filter) ([]Event, error) {
	if r == nil || r.archive == nil {
		return nil, nil
	}
	return r.archive.read(limit, filter)
}

// ReadArchivePage 按分页读取归档事件（按时间倒序），返回总匹配数与 has_more。
func (r *Recorder) ReadArchivePage(limit, offset int, filter Filter) (PageResult, error) {
	if limit <= 0 {
		limit = 200
	}
	if limit > defaultReadMax {
		limit = defaultReadMax
	}
	if offset < 0 {
		offset = 0
	}
	if offset > MaxArchiveOffset {
		return PageResult{Entries: []Event{}, Limit: limit, Offset: offset}, fmt.Errorf("archive offset exceeds %d", MaxArchiveOffset)
	}
	if r == nil || r.archive == nil {
		return PageResult{Entries: []Event{}, Limit: limit, Offset: offset}, nil
	}
	return r.archive.readPage(limit, offset, filter)
}

// ScanArchive 流式扫描 [from,to] 内的归档事件，供一次性回填使用。
//
// 文件按时间倒序（最新优先）扫描：回填达到 limit 时应保留最近的请求，
// 而不是把最近几天截掉。不修改归档、不阻塞写入；解析失败的行跳过。
// limit<=0 表示不限，否则最多回调 limit 条。返回实际回调的事件数。
func (r *Recorder) ScanArchive(from, to time.Time, limit int, fn func(Event)) (int, error) {
	if r == nil || r.archive == nil || fn == nil || !r.archive.enabled() {
		return 0, nil
	}
	dir := strings.TrimSpace(r.archive.cfg.Dir)
	if dir == "" {
		return 0, nil
	}
	files, err := archiveFiles(dir)
	if err != nil {
		return 0, err
	}
	scanned := 0
	for i := len(files) - 1; i >= 0; i-- {
		if limit > 0 && scanned >= limit {
			break
		}
		if err := scanFileReverse(files[i], from, to, func(e Event) {
			if limit > 0 && scanned >= limit {
				return
			}
			fn(e)
			scanned++
		}); err != nil {
			return scanned, err
		}
	}
	return scanned, nil
}

// Close 刷盘并停止后台归档。
func (r *Recorder) Close() {
	if r == nil || r.archive == nil {
		return
	}
	r.archive.close()
}

func round1(v float64) float64 {
	return float64(int(v*10+0.5)) / 10
}

type archiveWriter struct {
	cfg       Config
	ch        chan Event
	stop      chan struct{}
	done      chan struct{}
	closeOnce sync.Once
	dropped   atomic.Uint64
	lastErrMu sync.Mutex
	lastErr   string

	file *os.File
	buf  *bufio.Writer
	path string
	day  string
	size int64
}

func newArchiveWriter(cfg Config) *archiveWriter {
	if !cfg.Enabled || strings.TrimSpace(cfg.Dir) == "" {
		return &archiveWriter{cfg: cfg}
	}
	if cfg.RetentionDays <= 0 {
		cfg.RetentionDays = 7
	}
	if cfg.MaxBytes <= 0 {
		cfg.MaxBytes = 100 << 20
	}
	if cfg.FileMaxBytes <= 0 {
		cfg.FileMaxBytes = defaultFileMax
	}
	if cfg.QueueSize <= 0 {
		cfg.QueueSize = defaultQueue
	}
	w := &archiveWriter{
		cfg:  cfg,
		ch:   make(chan Event, cfg.QueueSize),
		stop: make(chan struct{}),
		done: make(chan struct{}),
	}
	if err := os.MkdirAll(cfg.Dir, 0o700); err != nil {
		w.setErr(err)
		w.cfg.Enabled = false
		close(w.done)
		return w
	}
	go w.run()
	return w
}

func (w *archiveWriter) enabled() bool {
	return w != nil && w.cfg.Enabled && w.cfg.Dir != "" && w.done != nil
}

func (w *archiveWriter) enqueue(e Event) {
	if !w.enabled() {
		return
	}
	select {
	case w.ch <- e:
	default:
		w.dropped.Add(1)
	}
}

func (w *archiveWriter) run() {
	defer close(w.done)
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case e := <-w.ch:
			w.writeEvent(e)
		case <-ticker.C:
			w.flush()
			w.prune()
		case <-w.stop:
			for {
				select {
				case e := <-w.ch:
					w.writeEvent(e)
				default:
					w.flush()
					w.closeFile()
					return
				}
			}
		}
	}
}

func (w *archiveWriter) writeEvent(e Event) {
	raw, err := json.Marshal(e)
	if err != nil {
		w.setErr(err)
		return
	}
	now := e.Time
	if now.IsZero() {
		now = time.Now()
	}
	day := now.Format("2006-01-02")
	if w.file == nil || w.day != day {
		if err := w.openFile(now, false); err != nil {
			w.setErr(err)
			return
		}
	}
	if w.size > 0 && w.size+int64(len(raw))+1 > w.cfg.FileMaxBytes {
		if err := w.openFile(now, true); err != nil {
			w.setErr(err)
			return
		}
	}
	if _, err := w.buf.Write(raw); err != nil {
		w.setErr(err)
		return
	}
	if err := w.buf.WriteByte('\n'); err != nil {
		w.setErr(err)
		return
	}
	w.size += int64(len(raw)) + 1
}

func (w *archiveWriter) openFile(now time.Time, rotate bool) error {
	w.closeFile()
	day := now.Format("2006-01-02")
	if err := os.MkdirAll(w.cfg.Dir, 0o700); err != nil {
		return err
	}
	path := filepath.Join(w.cfg.Dir, "requests-"+day+".jsonl")
	if rotate {
		path = nextArchivePath(w.cfg.Dir, day)
	} else if latest := latestArchiveForDay(w.cfg.Dir, day); latest != "" {
		path = filepath.Join(w.cfg.Dir, latest)
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return err
	}
	w.file = f
	w.buf = bufio.NewWriterSize(f, 64<<10)
	w.path = path
	w.day = day
	w.size = info.Size()
	return nil
}

func latestArchiveForDay(dir, day string) string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return ""
	}
	prefix := "requests-" + day
	best := ""
	bestIndex := -1
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if !strings.HasPrefix(name, prefix) || !strings.HasSuffix(name, ".jsonl") {
			continue
		}
		idx := 0
		if name[len(prefix):len(name)-len(".jsonl")] != "" {
			part := strings.TrimSuffix(strings.TrimPrefix(name[len(prefix):], "."), ".jsonl")
			n, err := strconv.Atoi(part)
			if err != nil {
				continue
			}
			idx = n
		}
		if idx > bestIndex {
			bestIndex = idx
			best = name
		}
	}
	if best == "" {
		return ""
	}
	return best
}

func nextArchivePath(dir, day string) string {
	base := filepath.Join(dir, "requests-"+day)
	path := base + ".jsonl"
	for i := 1; fileExists(path); i++ {
		path = fmt.Sprintf("%s.%d.jsonl", base, i)
	}
	return path
}

func fileExists(path string) bool {
	st, err := os.Stat(path)
	return err == nil && !st.IsDir()
}

func (w *archiveWriter) flush() {
	if w.buf == nil {
		return
	}
	if err := w.buf.Flush(); err != nil {
		w.setErr(err)
	}
}

func (w *archiveWriter) closeFile() {
	if w.buf != nil {
		_ = w.buf.Flush()
	}
	if w.file != nil {
		_ = w.file.Close()
	}
	w.file = nil
	w.buf = nil
	w.path = ""
	w.day = ""
	w.size = 0
}

func (w *archiveWriter) prune() {
	if !w.enabled() {
		return
	}
	entries, err := os.ReadDir(w.cfg.Dir)
	if err != nil {
		w.setErr(err)
		return
	}
	type item struct {
		path  string
		size  int64
		mtime time.Time
	}
	items := make([]item, 0, len(entries))
	var total int64
	cutoff := time.Now().AddDate(0, 0, -w.cfg.RetentionDays)
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasPrefix(entry.Name(), "requests-") || !strings.HasSuffix(entry.Name(), ".jsonl") {
			continue
		}
		path := filepath.Join(w.cfg.Dir, entry.Name())
		info, err := entry.Info()
		if err != nil {
			continue
		}
		items = append(items, item{path: path, size: info.Size(), mtime: info.ModTime()})
		total += info.Size()
	}
	sort.Slice(items, func(i, j int) bool {
		if items[i].mtime.Equal(items[j].mtime) {
			return items[i].path < items[j].path
		}
		return items[i].mtime.Before(items[j].mtime)
	})
	for _, it := range items {
		if it.path != w.path && (it.mtime.Before(cutoff) || total > w.cfg.MaxBytes) {
			if err := os.Remove(it.path); err == nil {
				total -= it.size
			}
		}
	}
}

func (w *archiveWriter) read(limit int, filter Filter) ([]Event, error) {
	res, err := w.readPage(limit, 0, filter)
	return res.Entries, err
}

func (w *archiveWriter) readPage(limit, offset int, filter Filter) (PageResult, error) {
	if limit <= 0 {
		limit = 200
	}
	if limit > defaultReadMax {
		limit = defaultReadMax
	}
	if offset < 0 {
		offset = 0
	}
	res := PageResult{Entries: []Event{}, Limit: limit, Offset: offset}
	if !w.enabled() {
		return res, nil
	}
	files, err := archiveFiles(w.cfg.Dir)
	if err != nil {
		return res, err
	}
	// 文件读取顺序无关紧要：结果一律按事件时间排序。不能依赖归档文件的 mtime 还原时间
	// 顺序——同一秒内连续轮转写出的多个文件 mtime 经常完全相同（Linux 文件时间戳粒度粗），
	// os.ReadDir 的字典序又会把装着最早事件的基准文件 requests-<day>.jsonl 排在
	// requests-<day>.N.jsonl 之后；目录被整体拷贝 / 恢复备份后 mtime 更不可信。
	// 按文件名日期先剪枝：留 ±24h 时区余量，跳过明显不在区间内的历史日文件。
	keep := offset + limit
	if keep < limit || keep < 0 {
		keep = limit
	}
	capHint := keep
	if capHint > 4096 {
		capHint = 4096 // 预分配不再随 offset 线性增长；实际只按命中事件增长。
	}
	top := make(pageHeap, 0, capHint)
	total := 0
	seq := 0
	for _, path := range files {
		name := filepath.Base(path)
		if !fileMightMatchRange(path, name, filter.From, filter.To) {
			continue
		}
		rows, err := readFile(path, filter)
		if err != nil {
			res.Entries = heapEntriesNewest(top)
			return res, err
		}
		for _, e := range rows {
			total++
			seq++
			pe := pageEvent{Event: e, seq: seq}
			if top.Len() < keep {
				heap.Push(&top, pe)
				continue
			}
			if top[0].Time.Before(pe.Time) || (top[0].Time.Equal(pe.Time) && top[0].seq < pe.seq) {
				heap.Pop(&top)
				heap.Push(&top, pe)
			}
		}
	}
	// 契约：按事件时间倒序返回（同一时刻保留扫描先后）。
	out := heapEntriesNewest(top)
	res.Total = total
	if offset >= res.Total {
		return res, nil
	}
	end := offset + limit
	if end > res.Total {
		end = res.Total
	}
	res.Entries = out[offset:end]
	res.HasMore = end < res.Total
	return res, nil
}

func heapEntriesNewest(h pageHeap) []Event {
	out := make([]Event, len(h))
	sort.SliceStable(h, func(i, j int) bool {
		if h[i].Time.Equal(h[j].Time) {
			return h[i].seq < h[j].seq
		}
		return h[i].Time.After(h[j].Time)
	})
	for i := range h {
		out[i] = h[i].Event
	}
	return out
}

func readFile(path string, filter Filter) ([]Event, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 64<<10), 1<<20)
	var out []Event
	for scanner.Scan() {
		var e Event
		if json.Unmarshal(scanner.Bytes(), &e) != nil || !filter.match(e) {
			continue
		}
		out = append(out, e)
	}
	return out, scanner.Err()
}

func (f Filter) match(e Event) bool {
	if f.Outcome != "" && e.Outcome != f.Outcome {
		return false
	}
	if !containsFold(e.Account, f.Account) {
		return false
	}
	if !containsFold(e.Model, f.Model) {
		return false
	}
	if !containsFold(e.UpstreamModel, f.UpstreamModel) {
		return false
	}
	if f.ModelMismatchOnly {
		if e.Model == "" || e.UpstreamModel == "" || modelid.Same(e.Model, e.UpstreamModel) {
			return false
		}
	}
	if !containsFold(e.ClientIP, f.ClientIP) {
		return false
	}
	if !containsFold(e.UserAgent, f.UserAgent) {
		return false
	}
	if f.Key != "" && !containsFold(e.KeyName, f.Key) && !containsFold(e.KeyID, f.Key) {
		return false
	}
	if f.Realm != "" && !strings.EqualFold(e.Realm, f.Realm) {
		return false
	}
	if !containsFold(e.ErrKind, f.ErrKind) {
		return false
	}
	if f.Status > 0 && e.Status != f.Status {
		return false
	}
	if f.Query != "" && !matchQuery(e, f.Query) {
		return false
	}
	if !f.From.IsZero() && e.Time.Before(f.From) {
		return false
	}
	if !f.To.IsZero() && e.Time.After(f.To) {
		return false
	}
	return true
}

func matchQuery(e Event, query string) bool {
	tokens := strings.Fields(strings.ToLower(query))
	if len(tokens) == 0 {
		return true
	}
	fields := [...]string{
		strings.ToLower(e.ClientIP),
		strings.ToLower(e.UserAgent),
		strings.ToLower(e.Model),
		strings.ToLower(e.UpstreamModel),
		strings.ToLower(e.Account),
		strings.ToLower(e.KeyName),
		strings.ToLower(e.KeyID),
		strings.ToLower(e.RequestID),
		strings.ToLower(e.ErrKind),
	}
	for _, tok := range tokens {
		hit := false
		for _, fld := range fields {
			if fld != "" && strings.Contains(fld, tok) {
				hit = true
				break
			}
		}
		if !hit {
			return false
		}
	}
	return true
}

// archiveFileInRange 判断归档文件名中的日期是否可能落在 [from, to] 内。
// 留 ±24h 时区余量，避免 UTC/+08 跨日切分导致边界漏读；解析失败一律返回 true。
func archiveFileInRange(name string, from, to time.Time) bool {
	if from.IsZero() && to.IsZero() {
		return true
	}
	dayStart, ok := parseArchiveFileDay(name)
	if !ok {
		return true
	}
	dayEnd := dayStart.Add(24 * time.Hour)
	if !from.IsZero() && dayEnd.Before(from.Add(-24*time.Hour)) {
		return false
	}
	if !to.IsZero() && dayStart.After(to.Add(24*time.Hour)) {
		return false
	}
	return true
}

func parseArchiveFileDay(name string) (time.Time, bool) {
	rest := strings.TrimPrefix(name, "requests-")
	if len(rest) < 11 || rest[10] != '.' {
		return time.Time{}, false
	}
	dayStart, err := time.ParseInLocation("2006-01-02", rest[:10], time.Local)
	if err != nil {
		return time.Time{}, false
	}
	return dayStart, true
}

// fileMightMatchRange 先按文件名日期剪枝；若文件名落在区间外，再抽样首条有效事件
// 确认文件内容确实属于该日期（防止手工合并或测试构造的异日文件名被误跳过）。
func fileMightMatchRange(path, name string, from, to time.Time) bool {
	if archiveFileInRange(name, from, to) {
		return true
	}
	dayStart, ok := parseArchiveFileDay(name)
	if !ok {
		return true
	}
	f, err := os.Open(path)
	if err != nil {
		return true
	}
	defer f.Close()
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 8<<10), 1<<20)
	checked := 0
	for checked < 5 && scanner.Scan() {
		var e Event
		if json.Unmarshal(scanner.Bytes(), &e) != nil || e.Time.IsZero() {
			continue
		}
		checked++
		// 抽样前 5 条有效事件；只要有任何事件超出文件名日期 ±24h，就放行整文件由过滤逻辑精确判定。
		if e.Time.Before(dayStart.Add(-24*time.Hour)) || e.Time.After(dayStart.Add(48*time.Hour)) {
			return true
		}
	}
	if scanner.Err() != nil || checked == 0 {
		return true
	}
	return false
}

// containsFold 大小写不敏感的子串匹配；needle 为空视为命中（不筛该字段）。
func containsFold(haystack, needle string) bool {
	if needle == "" {
		return true
	}
	return strings.Contains(strings.ToLower(haystack), strings.ToLower(needle))
}

func (w *archiveWriter) stats() ArchiveStats {
	s := ArchiveStats{Enabled: w.enabled(), Dir: w.cfg.Dir, DroppedWrites: w.dropped.Load(), LastError: w.errString()}
	if !s.Enabled {
		return s
	}
	entries, err := os.ReadDir(w.cfg.Dir)
	if err != nil {
		s.LastError = err.Error()
		return s
	}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasPrefix(entry.Name(), "requests-") || !strings.HasSuffix(entry.Name(), ".jsonl") {
			continue
		}
		if info, err := entry.Info(); err == nil {
			s.Files++
			s.Bytes += info.Size()
		}
	}
	return s
}

func (w *archiveWriter) close() {
	if !w.enabled() {
		return
	}
	w.closeOnce.Do(func() {
		close(w.stop)
		<-w.done
	})
}

func (w *archiveWriter) setErr(err error) {
	if err == nil {
		return
	}
	w.lastErrMu.Lock()
	w.lastErr = err.Error()
	w.lastErrMu.Unlock()
}

func (w *archiveWriter) errString() string {
	w.lastErrMu.Lock()
	defer w.lastErrMu.Unlock()
	return w.lastErr
}

// ---------------------------------------------------------------------------
// 窗口聚合（面板「反代劣化」看板）
// ---------------------------------------------------------------------------

// AggTotals 一个窗口（或一个域）的汇总。字段口径与面板 KPI 卡一一对应。
type AggTotals struct {
	Requests    int64 `json:"requests"`
	Success     int64 `json:"success"`
	HTTPError   int64 `json:"http_error"`
	StreamError int64 `json:"stream_error"`
	Interrupted int64 `json:"interrupted"`
	// Fallbacks 跨域回退命中次数；Degraded / SysAsUser 走降级提示词 / 角色搬移的次数。
	Fallbacks     int64   `json:"fallbacks"`
	Degraded      int64   `json:"degraded"`
	SysAsUser     int64   `json:"sys_as_user"`
	SuccessRate   float64 `json:"success_rate"`
	AvgDurationMs float64 `json:"avg_duration_ms"`
	AvgTTFBMs     float64 `json:"avg_ttfb_ms"`

	// 吐字速率聚合（仅流式：TTFB>0）。AvgTPS 是 token 加权平均（总 token /
	// 总生成时长），SlowShare 是单请求 TPS<90 的占比；口径与 server 流水行一致。
	CompletionTokens int64   `json:"completion_tokens,omitempty"`
	GenerationMs     int64   `json:"generation_ms,omitempty"`
	TPSamples        int64   `json:"tps_samples,omitempty"`
	SlowSamples      int64   `json:"slow_samples,omitempty"`
	AvgTPS           float64 `json:"avg_tps,omitempty"`
	SlowShare        float64 `json:"slow_share,omitempty"`
	// LastAt 该桶最近一条事件时刻（RFC3339）；零值不写。
	LastAt string `json:"last_at,omitempty"`

	durationSum int64
	ttfbSum     int64
	ttfbCount   int64
	lastAt      time.Time
}

// add 累加一条事件（内部口径；finish 之前不对外）。
func (a *AggTotals) add(e Event) {
	a.Requests++
	if e.Time.After(a.lastAt) {
		a.lastAt = e.Time
	}
	switch e.Outcome {
	case OutcomeSuccess:
		a.Success++
	case OutcomeStreamError:
		a.StreamError++
	case OutcomeInterrupted:
		a.Interrupted++
	default:
		a.HTTPError++
	}
	if e.Fallback {
		a.Fallbacks++
	}
	if e.Degraded {
		a.Degraded++
	}
	if e.SysAsUser {
		a.SysAsUser++
	}
	if e.DurationMs > 0 {
		a.durationSum += e.DurationMs
	}
	// TTFB 只在流式成功时有观测；非流式恒 0，不能把它算进均值（会把平均拉成 0）。
	if e.TTFBMs > 0 {
		a.ttfbSum += e.TTFBMs
		a.ttfbCount++
	}
	// 吐字速率只对「有首帧观测」的流式请求计算：非流式 TTFB=0，端到端里混着
	// 排队/首字，和流式 TPS 不可比。口径与 server.tokensPerSecond 完全一致。
	if e.TTFBMs > 0 && e.CompletionTokens > 0 && e.DurationMs > 0 {
		total := time.Duration(e.DurationMs) * time.Millisecond
		ttfb := time.Duration(e.TTFBMs) * time.Millisecond
		if tps, ok := tokrate.TokensPerSecond(e.CompletionTokens, total, ttfb); ok {
			gen := tokrate.GenerationWindow(total, ttfb)
			if gen > 0 {
				a.CompletionTokens += e.CompletionTokens
				a.GenerationMs += gen.Milliseconds()
				a.TPSamples++
				if tps < 90 {
					a.SlowSamples++
				}
			}
		}
	}
}

// finish 收敛派生指标。
func (a *AggTotals) finish() {
	if a.Requests > 0 {
		a.SuccessRate = round1(float64(a.Success) / float64(a.Requests) * 100)
		a.AvgDurationMs = float64(a.durationSum) / float64(a.Requests)
	}
	if a.ttfbCount > 0 {
		a.AvgTTFBMs = float64(a.ttfbSum) / float64(a.ttfbCount)
	}
	if a.GenerationMs > 0 {
		a.AvgTPS = float64(a.CompletionTokens) * 1000 / float64(a.GenerationMs)
	}
	if a.TPSamples > 0 {
		a.SlowShare = float64(a.SlowSamples) / float64(a.TPSamples) * 100
	}
	if !a.lastAt.IsZero() {
		a.LastAt = a.lastAt.Format(time.RFC3339)
	}
}

// AggBucket 一个时间桶。t 的格式与 usage 的时序点一致（hour: 2006-01-02T15，
// day: 2006-01-02），前端可直接复用 parsePointTime / fmtTokTimeLabel。
type AggBucket struct {
	T           string           `json:"t"`
	Scope       string           `json:"scope"`
	Requests    int64            `json:"requests"`
	Success     int64            `json:"success"`
	HTTPError   int64            `json:"http_error"`
	StreamError int64            `json:"stream_error"`
	Interrupted int64            `json:"interrupted"`
	Fallbacks   int64            `json:"fallbacks"`
	Kinds       map[string]int64 `json:"kinds,omitempty"`
}

// KindCount 某失败分类在窗口内的次数与最近发生时间。
type KindCount struct {
	Kind   string    `json:"kind"`
	Count  int64     `json:"count"`
	LastAt time.Time `json:"last_at,omitempty"`
}

// AggregateUpstreamUnknown 上游没有报告实际模型时的分桶键。
const AggregateUpstreamUnknown = "unknown"

// AggregateUpstreamPath / AggregateResponsesPath 会产生 upstream_model：chat 补全
// 与 /v1/responses 都复用 chatStat；搜索路径没有该字段，不进标注率分母。
//
// AggregateResponsesPath 是**只读的历史路径**：网关已不再提供 POST /v1/responses
// （协议转换交给用户自己的网关），不会再产生新事件。但归档目录里保留期内仍有旧的
// responses 事件落盘，删掉这个分支会让历史窗口的 total / 标注率 / 不一致率静默变小，
// 与旧截图、旧报告不可比。所以常量与 isUpstreamPath 的分支都保留，等留存期过后自然
// 归零。**注意**：handler 的 tracedRequest 已经摘掉这个路径，写新事件那条线是分开的，
// 不要把两者混为一谈。
const (
	AggregateUpstreamPath  = "/v1/chat/completions"
	AggregateResponsesPath = "/v1/responses"
)

func isUpstreamPath(path string) bool {
	return path == AggregateUpstreamPath || path == AggregateResponsesPath
}

// ModelMismatchAgg 一组「请求模型 → 实际模型」的不一致聚合。
type ModelMismatchAgg struct {
	Requested string    `json:"requested"`
	Actual    string    `json:"actual"`
	Totals    AggTotals `json:"totals"`
}

type modelPairKey struct {
	requested, actual string
}

// Aggregate 窗口聚合结果。
type Aggregate struct {
	Bucket string    `json:"bucket"` // "hour" / "day"
	From   time.Time `json:"from"`
	To     time.Time `json:"to"`
	// Since 本窗口内最早一条记录的时刻（零值 = 窗口内没有记录）。面板「数据覆盖」
	// 条用它说明归档在这一段的实际起点，而不是拿窗口起点冒充。
	Since   time.Time            `json:"since,omitempty"`
	Totals  AggTotals            `json:"totals"`
	Buckets []AggBucket          `json:"buckets"`
	Kinds   []KindCount          `json:"kinds"`
	Realms  map[string]AggTotals `json:"realms"`
	// Requested 按请求模型统计（不一致占比的分母）；Upstreams 按实际模型统计；
	// ModelMismatches 只含「实际模型非空且归一化后不同」的组合。
	Requested       map[string]AggTotals `json:"requested"`
	Upstreams       map[string]AggTotals `json:"upstreams"`
	ModelMismatches []ModelMismatchAgg   `json:"model_mismatches"`
	Archive         ArchiveStats         `json:"archive"`
}

// aggregateKindUnknown 旧归档没有 err_kind 字段（或失败分类缺失）时的兜底桶。
const aggregateKindUnknown = "unknown"

// Aggregate 扫描归档并按时间桶聚合（只读、内存有界：只保留桶与分类计数，
// 不把事件整批读进内存）。
//
// 参数：from/to 为闭区间（零值 = 该侧不设界）；bucket<=0 按小时。
// 归档未启用/无目录 → 返回空结果（Archive.Enabled=false），不报错——面板据此
// 提示「归档已关闭」而不是显示一片 0。
//
// 与 ReadArchive 的取舍：后者为「最近 N 条」而生（全量读+排序+截断），窗口聚合
// 要的是全窗口计数，因此这里流式扫描、边读边累加，不保留事件本体。
//
// Requested / Upstreams / ModelMismatches 只统计会带 upstream_model 的
// /v1/chat/completions 与历史归档里的 /v1/responses；搜索路径没有该字段。Totals /
// Buckets / Realms 仍统计全量归档。
func (r *Recorder) Aggregate(from, to time.Time, bucket time.Duration) (Aggregate, error) {
	// 空切片而不是 nil：面板把 null 与「接口不可用」混在一起会显示成加载失败
	// （与 ReadArchive 的空结果回 [] 同口径）。
	agg := Aggregate{
		From: from, To: to,
		Buckets:         []AggBucket{},
		Kinds:           []KindCount{},
		Realms:          map[string]AggTotals{},
		Requested:       map[string]AggTotals{},
		Upstreams:       map[string]AggTotals{},
		ModelMismatches: []ModelMismatchAgg{},
	}
	scope, layout := aggregateScope(bucket)
	agg.Bucket = scope
	if r == nil || r.archive == nil {
		return agg, nil
	}
	agg.Archive = r.archive.stats()
	if !r.archive.enabled() {
		return agg, nil
	}
	paths, err := archiveFiles(r.archive.cfg.Dir)
	if err != nil {
		return agg, err
	}
	buckets := map[string]*AggBucket{}
	kinds := map[string]*KindCount{}
	mismatchMap := map[modelPairKey]AggTotals{}
	var total AggTotals
	// firstSeen/lastSeen 用于「不设界」时回显真实数据区间（面板右上角的口径说明）。
	var firstSeen, lastSeen time.Time
	for _, path := range paths {
		if !fileMightMatchRange(path, filepath.Base(path), from, to) {
			continue
		}
		if err := scanFile(path, from, to, func(e Event) {
			if firstSeen.IsZero() || e.Time.Before(firstSeen) {
				firstSeen = e.Time
			}
			if e.Time.After(lastSeen) {
				lastSeen = e.Time
			}
			total.add(e)
			if isUpstreamPath(e.Path) {
				if e.Model != "" {
					rq := agg.Requested[e.Model]
					rq.add(e)
					agg.Requested[e.Model] = rq
				}
				upstream := e.UpstreamModel
				if upstream == "" {
					upstream = AggregateUpstreamUnknown
				}
				ua := agg.Upstreams[upstream]
				ua.add(e)
				agg.Upstreams[upstream] = ua
				if e.Model != "" && e.UpstreamModel != "" && !modelid.Same(e.Model, e.UpstreamModel) {
					key := modelPairKey{requested: e.Model, actual: e.UpstreamModel}
					pair := mismatchMap[key]
					pair.add(e)
					mismatchMap[key] = pair
				}
			}
			realm := e.Realm
			if realm == "" {
				realm = aggregateKindUnknown
			}
			ra := agg.Realms[realm]
			ra.add(e)
			agg.Realms[realm] = ra

			key := e.Time.In(time.Local).Format(layout)
			b := buckets[key]
			if b == nil {
				b = &AggBucket{T: key, Scope: scope, Kinds: map[string]int64{}}
				buckets[key] = b
			}
			b.Requests++
			switch e.Outcome {
			case OutcomeSuccess:
				b.Success++
			case OutcomeStreamError:
				b.StreamError++
			case OutcomeInterrupted:
				b.Interrupted++
			default:
				b.HTTPError++
			}
			if e.Fallback {
				b.Fallbacks++
			}
			kind := e.ErrKind
			if kind == "" {
				// 成功与「客户端断连」都不属于失败分类：前者无失败，后者是客户端
				// 主动离开（上游帧无恙），把它算进错误表会让看板虚高。
				if e.Outcome == OutcomeSuccess || e.Outcome == OutcomeInterrupted {
					return
				}
				kind = aggregateKindUnknown
			}
			b.Kinds[kind]++
			kc := kinds[kind]
			if kc == nil {
				kc = &KindCount{Kind: kind}
				kinds[kind] = kc
			}
			kc.Count++
			if e.Time.After(kc.LastAt) {
				kc.LastAt = e.Time
			}
		}); err != nil {
			return agg, err
		}
	}
	total.finish()
	agg.Totals = total
	for realm, ra := range agg.Realms {
		ra.finish()
		agg.Realms[realm] = ra
	}
	for model, rq := range agg.Requested {
		rq.finish()
		agg.Requested[model] = rq
	}
	for model, ua := range agg.Upstreams {
		ua.finish()
		agg.Upstreams[model] = ua
	}
	for key, pair := range mismatchMap {
		pair.finish()
		agg.ModelMismatches = append(agg.ModelMismatches, ModelMismatchAgg{
			Requested: key.requested,
			Actual:    key.actual,
			Totals:    pair,
		})
	}
	sort.SliceStable(agg.ModelMismatches, func(i, j int) bool {
		a, b := agg.ModelMismatches[i], agg.ModelMismatches[j]
		if a.Totals.Requests != b.Totals.Requests {
			return a.Totals.Requests > b.Totals.Requests
		}
		if a.Requested != b.Requested {
			return a.Requested < b.Requested
		}
		return a.Actual < b.Actual
	})
	// 桶按时间升序（格式本身即字典序），空桶不补——前端按真实时间轴定位。
	keys := make([]string, 0, len(buckets))
	for k := range buckets {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	agg.Buckets = make([]AggBucket, 0, len(keys))
	for _, k := range keys {
		b := buckets[k]
		if len(b.Kinds) == 0 {
			b.Kinds = nil
		}
		agg.Buckets = append(agg.Buckets, *b)
	}
	agg.Kinds = make([]KindCount, 0, len(kinds))
	for _, kc := range kinds {
		agg.Kinds = append(agg.Kinds, *kc)
	}
	sort.SliceStable(agg.Kinds, func(i, j int) bool {
		if agg.Kinds[i].Count == agg.Kinds[j].Count {
			return agg.Kinds[i].Kind < agg.Kinds[j].Kind
		}
		return agg.Kinds[i].Count > agg.Kinds[j].Count
	})
	// 不设界的一侧回显真实数据区间：面板右上角要显示「数据自 … → …」，
	// 零值时间会让前端渲染出 0001-01-01。
	if agg.From.IsZero() {
		agg.From = firstSeen
	}
	if agg.To.IsZero() {
		agg.To = lastSeen
	}
	agg.Since = firstSeen
	return agg, nil
}

// aggregateScope 把桶宽映射成 (scope, 本地时间格式)。
func aggregateScope(bucket time.Duration) (scope, layout string) {
	if bucket >= 24*time.Hour {
		return "day", "2006-01-02"
	}
	return "hour", "2006-01-02T15"
}

// archiveFiles 列出归档目录下的 JSONL 文件（完整路径，按日期 + 轮转序号升序）。
// 不能直接用字符串排序：requests-<day>.1.jsonl 会排在 requests-<day>.jsonl
// 之前，导致 ScanArchive 的“最新优先”反向遍历顺序错误。
func archiveFiles(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(entries))
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasPrefix(name, "requests-") || !strings.HasSuffix(name, ".jsonl") {
			continue
		}
		out = append(out, filepath.Join(dir, name))
	}
	sort.Slice(out, func(i, j int) bool {
		di, ii, oki := archiveFileIndex(filepath.Base(out[i]))
		dj, ij, okj := archiveFileIndex(filepath.Base(out[j]))
		if oki && okj {
			if di != dj {
				return di < dj
			}
			return ii < ij
		}
		return out[i] < out[j]
	})
	return out, nil
}

// archiveFileIndex 解析 requests-<YYYY-MM-DD>[.<n>].jsonl。
// 基础文件序号为 0，.1.jsonl 为 1；解析失败返回 ok=false。
func archiveFileIndex(name string) (day string, index int, ok bool) {
	if !strings.HasPrefix(name, "requests-") || !strings.HasSuffix(name, ".jsonl") {
		return "", 0, false
	}
	rest := strings.TrimSuffix(strings.TrimPrefix(name, "requests-"), ".jsonl")
	if len(rest) < 10 {
		return "", 0, false
	}
	day = rest[:10]
	if _, err := time.ParseInLocation("2006-01-02", day, time.Local); err != nil {
		return "", 0, false
	}
	if len(rest) == 10 {
		return day, 0, true
	}
	if rest[10] != '.' || len(rest) == 11 {
		return "", 0, false
	}
	n, err := strconv.Atoi(rest[11:])
	if err != nil || n < 0 {
		return "", 0, false
	}
	return day, n, true
}

// scanFile 流式扫描单个归档文件：只回调落在 [from,to] 内的事件（零值侧不设界）。
// 解析失败的行跳过（半截写入/手工编辑），不中断整窗统计。
func scanFile(path string, from, to time.Time, fn func(Event)) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 64<<10), 1<<20)
	for scanner.Scan() {
		var e Event
		if json.Unmarshal(scanner.Bytes(), &e) != nil || e.Time.IsZero() {
			continue
		}
		if !from.IsZero() && e.Time.Before(from) {
			continue
		}
		if !to.IsZero() && e.Time.After(to) {
			continue
		}
		fn(e)
	}
	return scanner.Err()
}

// scanFileReverse 与 scanFile 相同，但按文件内写入顺序反向回调。
// 单文件默认上限 16 MiB，读取一次是有界的；这样 limit 截断时能先保留最新事件。
func scanFileReverse(path string, from, to time.Time, fn func(Event)) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	lines := bytes.Split(raw, []byte{'\n'})
	for i := len(lines) - 1; i >= 0; i-- {
		line := bytes.TrimSpace(lines[i])
		if len(line) == 0 {
			continue
		}
		var e Event
		if json.Unmarshal(line, &e) != nil || e.Time.IsZero() {
			continue
		}
		if !from.IsZero() && e.Time.Before(from) {
			continue
		}
		if !to.IsZero() && e.Time.After(to) {
			continue
		}
		fn(e)
	}
	return nil
}
