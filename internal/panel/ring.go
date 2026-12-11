// ring.go 固定容量的结构化日志环形缓冲（并发安全，实现 io.Writer）。
// main 把 log 包输出与 chat 表格日志经 MultiWriter 镜像进来，面板
// /panel/api/logs 读取快照；超出容量的旧行按 FIFO 淘汰。
//
// 每行入环时按前缀规则归类频道（chat=对话请求表格行 / task=任务动作 /
// sys=系统与其它），面板日志视图按频道筛选——对话流量大时任务结果不被冲掉。
package panel

import (
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

// 日志频道。
const (
	ChChat = "chat"
	ChTask = "task"
	ChSys  = "sys"
)

// LogEntry 单条日志（时间戳取写入时刻；log 包行的行首日期时间已被剥离）。
type LogEntry struct {
	TS   time.Time `json:"ts"`
	Ch   string    `json:"ch"`
	Text string    `json:"text"`
	seq  uint64
}

// taskPrefixes 任务动作日志的行首标识（scheduler 与 panel 的既有口径）。
var taskPrefixes = []string{
	"school ", "streak-bonus ", "travel ", "blackcat ", "lottery ",
	"checkin ", "activity ", "keepalive ", "balance ", "user-resource ",
	"panel: 任务", "panel: 一键", "panel: checkin", "panel: 手动",
	"panel: 队列", "panel: 券码",
}

// tsPrefixRe log 包默认 flags（日期 时间）产生的行首时间戳。
var tsPrefixRe = regexp.MustCompile(`^\d{4}/\d{2}/\d{2} \d{2}:\d{2}:\d{2} `)

// classifyLine 按行首特征归类频道。
func classifyLine(line string) string {
	if strings.HasPrefix(line, "| #") { // chat 表格日志（server/logging.go logChatRow）
		return ChChat
	}
	for _, p := range taskPrefixes {
		if strings.HasPrefix(line, p) {
			return ChTask
		}
	}
	return ChSys
}

// Ring 日志环形缓冲：三个频道（chat/task/sys）各自独立保有 cap 容量，
// 避免高并发对话流量把任务结果与系统告警冲出窗口；合并快照时按 seq 保序。
type Ring struct {
	mu      sync.Mutex
	ch      map[string][]LogEntry
	cap     int
	nextSeq uint64
}

// NewRing 构建每频道容量为 capacity 的日志环（非正值回退 500）。
func NewRing(capacity int) *Ring {
	if capacity <= 0 {
		capacity = 500
	}
	return &Ring{
		cap: capacity,
		ch: map[string][]LogEntry{
			ChChat: nil,
			ChTask: nil,
			ChSys:  nil,
		},
	}
}

// Write 按 \n 切分入环（实现 io.Writer）。空行丢弃；单频道超容量淘汰该频道最旧行。
func (r *Ring) Write(p []byte) (int, error) {
	now := time.Now()
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.ch == nil {
		r.ch = map[string][]LogEntry{ChChat: nil, ChTask: nil, ChSys: nil}
	}
	for _, line := range strings.Split(strings.TrimRight(string(p), "\r\n"), "\n") {
		if line == "" {
			continue
		}
		text := tsPrefixRe.ReplaceAllString(line, "")
		ch := classifyLine(text)
		r.nextSeq++
		buf := append(r.ch[ch], LogEntry{TS: now, Ch: ch, Text: text, seq: r.nextSeq})
		if overflow := len(buf) - r.cap; overflow > 0 {
			buf = buf[overflow:]
		}
		r.ch[ch] = buf
	}
	return len(p), nil
}

// Snapshot 按写入先后返回全部频道合并后的快照（拷贝，调用方可安全持有）。
func (r *Ring) Snapshot() []LogEntry {
	r.mu.Lock()
	defer r.mu.Unlock()
	total := len(r.ch[ChChat]) + len(r.ch[ChTask]) + len(r.ch[ChSys])
	out := make([]LogEntry, 0, total)
	for _, k := range []string{ChChat, ChTask, ChSys} {
		out = append(out, r.ch[k]...)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].seq < out[j].seq })
	return out
}

// SnapshotChannel 返回指定频道的快照（"" 或 "all" 返回全频道合并）。
func (r *Ring) SnapshotChannel(channel string) []LogEntry {
	if channel == "" || channel == "all" {
		return r.Snapshot()
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	src := r.ch[channel]
	out := make([]LogEntry, len(src))
	copy(out, src)
	return out
}

// Counts 返回各频道当前缓存行数。
func (r *Ring) Counts() map[string]int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return map[string]int{
		ChChat: len(r.ch[ChChat]),
		ChTask: len(r.ch[ChTask]),
		ChSys:  len(r.ch[ChSys]),
	}
}
