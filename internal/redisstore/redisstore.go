// Package redisstore 封装 Upstash（Redis）持久化，并提供内存降级（Noop）。
//
// 设计约束：Upstash 走公网 TLS，单次 RTT 可能 50~300ms，因此所有写操作都是
// fire-and-forget（后台 worker + 失败仅 debug 日志），读操作只发生在启动时
// （加载粘性会话镜像、恢复冷却/熔断快照）。内存为主、Redis 为辅。
//
// 未配置 url / 连接失败时降级为 Noop：一切功能照常工作（纯内存模式），
// 上层只打一条启动警告日志。
package redisstore

import (
	"context"
	"log"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/redis/go-redis/v9"
)

// keyTTL 粘性会话镜像 + 状态快照的默认 TTL（redis 侧兜底，防脏数据长期滞留）。
const keyTTL = 7 * 24 * time.Hour

// pendingWriteLimit 待写 key 的硬上限。同一 key 只保留最后一次操作，
// 因此高写入速率不会无限堆积 goroutine 或旧值。
const pendingWriteLimit = 2048

// Store 只放本期需要的方法。上下文由实现内部构造（读操作配短超时，写操作 fire-and-forget）。
type Store interface {
	// SetBind 异步镜像粘性会话绑定（key→uid），带 TTL。
	SetBind(key, uid string, ttl time.Duration)
	// DelBind 异步删除粘性会话绑定。
	DelBind(key string)
	// LoadBinds 全量读取粘性会话绑定（key→uid，key 已剥前缀）；仅在启动时调用（同步）。
	// 供冷启动恢复粘性映射（防重启丢粘性）。
	LoadBinds() map[string]string
	// SaveState 异步写池状态 JSON 快照（与本地 state.json 并存，仅作恢复备份）。
	SaveState(data []byte)
	// LoadState 读池状态快照；仅在启动时调用（同步）。
	LoadState() ([]byte, bool)
	// Close 关停 Store：等待已提交的异步写全部执行完再关底层连接（幂等）。
	Close() error
}

const (
	bindPrefix  = "wb2api:bind:"
	stateKey    = "wb2api:state"
	readTimeout = 3 * time.Second
)

// New 根据 url+token 构建 Store。
//   - url 为空 → Noop（纯内存模式）
//   - url 已是完整 rediss:// URL 则直接 ParseURL；否则用 token 组装 rediss://default:token@host:6379
//   - Ping 失败 → Noop + 启动警告（硬性降级要求：不因 Redis 不可用而失败）
func New(url, token string) Store {
	if url == "" {
		log.Printf("[redisstore] upstash 未配置，进入纯内存模式（Noop 降级）")
		return Noop{}
	}

	full := normalizeURL(url, token)
	opt, err := redis.ParseURL(full)
	if err != nil {
		log.Printf("[redisstore] 警告: redis 连接串解析失败 (%v)，降级 Noop", err)
		return Noop{}
	}
	opt.ReadTimeout = readTimeout
	opt.WriteTimeout = readTimeout
	client := redis.NewClient(opt)

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := client.Ping(ctx).Err(); err != nil {
		log.Printf("[redisstore] 警告: upstash 连接失败 (%v)，降级 Noop（纯内存模式）", err)
		_ = client.Close()
		return Noop{}
	}
	log.Printf("[redisstore] upstash 已连接 (addr=%s)", opt.Addr)
	return newUpstash(client)
}

// normalizeURL 把 url+token 归一化为可直接 ParseURL 的完整 rediss:// URL。
// 若 url 本身已含 scheme（rediss://、redis://、https://...upstash.io 等）：
//   - rediss:// 或 redis:// 原样返回（已是完整连接串）
//   - 其余（如 https://xxx.upstash.io）剥掉 "://" 前缀只取 host，再按
//     rediss://default:<token>@<host>:6379 组装
func normalizeURL(url, token string) string {
	if len(url) >= 8 && (url[:8] == "rediss:/" || url[:7] == "redis:/") {
		return url
	}
	host := url
	if i := strings.Index(host, "://"); i >= 0 {
		host = host[i+3:]
	}
	return "rediss://default:" + token + "@" + host + ":6379"
}

type writeKind uint8

const (
	writeSetBind writeKind = iota + 1
	writeDelBind
	writeState
)

type pendingWrite struct {
	kind writeKind
	key  string
	uid  string
	ttl  time.Duration
	data []byte
}

// Upstash 真实现：单 worker + per-key latest-value 队列。
//
// 旧实现每次写都启动一个 goroutine，再用 sem 限制“同时在跑的写”；排队 goroutine
// 本身没有上限，而且 SetBind/DelBind 的执行顺序不可控，旧值可能覆盖新值。现在
// 同一 key 只保留最后一次操作，worker 按批执行，最终状态一定是最新操作。
type Upstash struct {
	client *redis.Client

	// writeHook 仅测试注入；生产为 nil。放在 worker 外可见，测试在首次 enqueue
	// 前赋值即可，不参与生产并发路径。
	writeHook func(pendingWrite)

	mu         sync.Mutex
	pending    map[string]pendingWrite
	closed     bool
	dropped    atomic.Uint64
	wake       chan struct{}
	done       chan struct{}
	workerDone chan struct{}
	initOnce   sync.Once
}

func newUpstash(client *redis.Client) *Upstash {
	u := &Upstash{client: client}
	u.initOnce.Do(func() {
		u.pending = make(map[string]pendingWrite)
		u.wake = make(chan struct{}, 1)
		u.done = make(chan struct{})
		u.workerDone = make(chan struct{})
		go u.run()
	})
	return u
}

// ensureInit 兼容测试直接构造 &Upstash{} 的路径。
func (u *Upstash) ensureInit() {
	if u == nil {
		return
	}
	u.initOnce.Do(func() {
		if u.pending == nil {
			u.pending = make(map[string]pendingWrite)
		}
		if u.wake == nil {
			u.wake = make(chan struct{}, 1)
		}
		if u.done == nil {
			u.done = make(chan struct{})
		}
		if u.workerDone == nil {
			u.workerDone = make(chan struct{})
		}
		go u.run()
	})
}

func (u *Upstash) enqueue(w pendingWrite) {
	if u == nil {
		return
	}
	u.ensureInit()
	u.mu.Lock()
	if u.closed {
		u.mu.Unlock()
		return
	}
	key := pendingKey(w)
	if _, exists := u.pending[key]; !exists && len(u.pending) >= pendingWriteLimit {
		n := u.dropped.Add(1)
		if n == 1 || n%1000 == 0 {
			log.Printf("[redisstore] WARN: pending writes full, dropped=%d", n)
		}
		u.mu.Unlock()
		return
	}
	u.pending[key] = w
	u.mu.Unlock()
	select {
	case u.wake <- struct{}{}:
	default:
	}
}

func pendingKey(w pendingWrite) string {
	if w.kind == writeState {
		return "state"
	}
	return "bind|" + w.key
}

func (u *Upstash) run() {
	defer close(u.workerDone)
	for {
		select {
		case <-u.wake:
			u.drain()
		case <-u.done:
			u.drain()
			return
		}
	}
}

func (u *Upstash) drain() {
	for {
		u.mu.Lock()
		if len(u.pending) == 0 {
			u.mu.Unlock()
			return
		}
		batch := u.pending
		u.pending = make(map[string]pendingWrite)
		u.mu.Unlock()
		for _, w := range batch {
			u.execute(w)
		}
	}
}

func (u *Upstash) execute(w pendingWrite) {
	if u.writeHook != nil {
		u.writeHook(w)
		return
	}
	if u.client == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	switch w.kind {
	case writeSetBind:
		if err := u.client.Set(ctx, bindKey(w.key), w.uid, w.ttl).Err(); err != nil {
			log.Printf("[redisstore] debug: SetBind %s: %v", w.key, err)
		}
	case writeDelBind:
		if err := u.client.Del(ctx, bindKey(w.key)).Err(); err != nil {
			log.Printf("[redisstore] debug: DelBind %s: %v", w.key, err)
		}
	case writeState:
		if err := u.client.Set(ctx, stateKey, w.data, keyTTL).Err(); err != nil {
			log.Printf("[redisstore] debug: SaveState: %v", err)
		}
	}
}

func (u *Upstash) Close() error {
	if u == nil {
		return nil
	}
	u.ensureInit()
	u.mu.Lock()
	if !u.closed {
		u.closed = true
		close(u.done)
	}
	u.mu.Unlock()
	select {
	case <-u.workerDone:
	case <-time.After(10 * time.Second):
		log.Printf("[redisstore] WARN: Close 等待在途写超时，放弃（镜像可能未写完）")
	}
	if u.client == nil {
		return nil
	}
	return u.client.Close()
}

func bindKey(key string) string { return bindPrefix + key }

// SetBind 异步镜像粘性会话绑定。
func (u *Upstash) SetBind(key, uid string, ttl time.Duration) {
	if ttl <= 0 {
		ttl = keyTTL
	}
	u.enqueue(pendingWrite{kind: writeSetBind, key: key, uid: uid, ttl: ttl})
}

// DelBind 异步删除粘性会话绑定。
func (u *Upstash) DelBind(key string) {
	u.enqueue(pendingWrite{kind: writeDelBind, key: key})
}

// SaveState 异步写池状态 JSON 快照。
func (u *Upstash) SaveState(data []byte) {
	u.enqueue(pendingWrite{kind: writeState, key: stateKey, data: append([]byte(nil), data...)})
}

// LoadState 同步读池状态快照。
func (u *Upstash) LoadState() ([]byte, bool) {
	if u == nil || u.client == nil {
		return nil, false
	}
	ctx, cancel := context.WithTimeout(context.Background(), readTimeout)
	defer cancel()
	v, err := u.client.Get(ctx, stateKey).Bytes()
	if err != nil {
		return nil, false
	}
	return v, true
}

// LoadBinds 全量读取粘性会话绑定（SCAN bind:* 前缀）。
func (u *Upstash) LoadBinds() map[string]string {
	out := map[string]string{}
	if u == nil || u.client == nil {
		return out
	}
	ctx, cancel := context.WithTimeout(context.Background(), readTimeout)
	defer cancel()
	iter := u.client.Scan(ctx, 0, bindPrefix+"*", 200).Iterator()
	for iter.Next(ctx) {
		key := iter.Val()
		v, err := u.client.Get(ctx, key).Result()
		if err != nil {
			continue
		}
		out[strings.TrimPrefix(key, bindPrefix)] = v
	}
	return out
}

// Noop 纯内存降级：所有方法空实现。
type Noop struct{}

func (Noop) SetBind(string, string, time.Duration) {}
func (Noop) DelBind(string)                        {}
func (Noop) LoadBinds() map[string]string          { return nil }
func (Noop) SaveState([]byte)                      {}
func (Noop) LoadState() ([]byte, bool)             { return nil, false }
func (Noop) Close() error                          { return nil }
