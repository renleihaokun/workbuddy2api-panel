// limiter.go 控制台登录失败限流。
//
// 目标是挡住在线撞库/暴力猜密码，而不是做完整的账号风控：按客户端 IP 计失败，
// 超过阈值锁一段时间；同时保留一个全局上限，防止攻击者换 IP 绕过单 IP 限制。
// 计数只在内存里，重启即清零。
package panelauth

import (
	"sync"
	"time"
)

// Limiter 登录失败限流器。所有方法都接受 now，便于测试固定时钟。
type Limiter struct {
	mu       sync.Mutex
	window   time.Duration
	maxFails int
	lockout  time.Duration
	// globalMax 全局窗口内允许的失败总数；<=0 表示关闭全局限流。
	globalMax int

	entries map[string]*limiterEntry
	global  []time.Time

	globalLockedUntil time.Time
}

type limiterEntry struct {
	failures    []time.Time
	lockedUntil time.Time
}

// NewLimiter 创建限流器。maxFails<=0 回落 5；lockout<=0 回落 15m。
// 全局上限取 max(50, maxFails*10)，对单人控制台足够宽，又能兜住分布式撞库。
func NewLimiter(maxFails int, lockout time.Duration) *Limiter {
	if maxFails <= 0 {
		maxFails = DefaultLoginMaxFails
	}
	if maxFails > MaxLoginMaxFails {
		maxFails = MaxLoginMaxFails
	}
	if lockout <= 0 {
		lockout = DefaultLoginLockout
	}
	globalMax := maxFails * 10
	if globalMax < 50 {
		globalMax = 50
	}
	return &Limiter{
		window:    lockout,
		maxFails:  maxFails,
		lockout:   lockout,
		globalMax: globalMax,
		entries:   make(map[string]*limiterEntry),
	}
}

// Allow 报告当前是否允许尝试登录；不允许时返回建议的 Retry-After。
func (l *Limiter) Allow(key string, now time.Time) (bool, time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.pruneGlobalLocked(now)
	if now.Before(l.globalLockedUntil) {
		return false, l.globalLockedUntil.Sub(now)
	}
	ent := l.entries[key]
	if ent == nil {
		return true, 0
	}
	if now.Before(ent.lockedUntil) {
		return false, ent.lockedUntil.Sub(now)
	}
	l.pruneEntryLocked(ent, now)
	if len(ent.failures) >= l.maxFails {
		ent.lockedUntil = now.Add(l.lockout)
		return false, l.lockout
	}
	if len(ent.failures) == 0 && now.After(ent.lockedUntil) {
		delete(l.entries, key)
	}
	return true, 0
}

// Fail 记录一次失败；达到阈值后锁定该 key。
func (l *Limiter) Fail(key string, now time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	ent := l.entries[key]
	if ent == nil {
		ent = &limiterEntry{}
		l.entries[key] = ent
	}
	l.pruneEntryLocked(ent, now)
	ent.failures = append(ent.failures, now)
	if len(ent.failures) >= l.maxFails {
		ent.lockedUntil = now.Add(l.lockout)
	}

	l.global = append(l.global, now)
	l.pruneGlobalLocked(now)
	if l.globalMax > 0 && len(l.global) >= l.globalMax {
		l.globalLockedUntil = now.Add(l.lockout)
	}
}

// Reset 在登录成功后清掉该 key 的失败计数。
func (l *Limiter) Reset(key string) {
	l.mu.Lock()
	delete(l.entries, key)
	l.mu.Unlock()
}

// Failures 返回当前窗口内该 key 的失败次数（观测/日志用）。
func (l *Limiter) Failures(key string, now time.Time) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	ent := l.entries[key]
	if ent == nil {
		return 0
	}
	l.pruneEntryLocked(ent, now)
	return len(ent.failures)
}

func (l *Limiter) pruneEntryLocked(ent *limiterEntry, now time.Time) {
	if len(ent.failures) == 0 {
		return
	}
	cutoff := now.Add(-l.window)
	keep := ent.failures[:0]
	for _, t := range ent.failures {
		if t.After(cutoff) {
			keep = append(keep, t)
		}
	}
	ent.failures = keep
}

func (l *Limiter) pruneGlobalLocked(now time.Time) {
	if len(l.global) == 0 {
		return
	}
	cutoff := now.Add(-l.window)
	keep := l.global[:0]
	for _, t := range l.global {
		if t.After(cutoff) {
			keep = append(keep, t)
		}
	}
	l.global = keep
}
