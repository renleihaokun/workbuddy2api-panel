package auth

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"log"
	"os"
	"strings"
	"time"
)

// authLockWait 同一 auth 文件的跨进程写锁等待上限。普通刷新/重登写盘是毫秒级；
// 普通写入等待 5 秒足够覆盖并发保存，又不会让请求线程卡住。
const authLockWait = 5 * time.Second

// authLockStale 进程崩溃留下的锁文件超过该时长后允许清理。正常写入不会持有
// 这么久；清理前仍会走 O_EXCL，避免把新锁误删。
const authLockStale = 2 * time.Minute

// pending 只在主文件 rename 前的窗口存在，但 writer 可能正处在 30s 网络 +
// 16s 落盘重试内。恢复 stale 必须大于一次完整写锁持有时间，避免误删活跃锁；
// 启动恢复并行执行，多个 pending 也不会串行累加。
const (
	authRecoveryStale    = 60 * time.Second
	authRecoveryLockWait = authRecoveryStale + 5*time.Second
)

// authRemoveLockWait 覆盖一次 refresh 的 20s 跨进程锁等待 + 30s 网络 I/O
// + 约 16s 落盘重试，并给 HTTP Shutdown 的 75s 上限留出余量。
// 删号宁可请求慢一点，也不能 5s 超时后留下“已出池但文件还在”的假成功。
const authRemoveLockWait = 70 * time.Second

// acquireAuthFileLock 用同目录 .lock 文件做跨进程写锁。
// server 与 signin/重登工具可能同时写同一 auth 文件；仅靠 Auth.mu 只能保护单进程。
func acquireAuthFileLock(path string, wait time.Duration) (func(), error) {
	return acquireAuthFileLockWithStale(path, wait, authLockStale)
}

func acquireAuthFileLockWithStale(path string, wait, stale time.Duration) (func(), error) {
	lockPath := path + ".lock"
	if wait <= 0 {
		wait = authLockWait
	}
	deadline := time.Now().Add(wait)
	for {
		f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err == nil {
			nonceRaw := make([]byte, 16)
			_, _ = rand.Read(nonceRaw)
			nonce := hex.EncodeToString(nonceRaw)
			_, _ = f.WriteString(nonce)
			_ = f.Close()
			return func() {
				// 只删除自己持有的锁。若锁已被 stale 清理器/另一个持有者替换，
				// 绝不能无条件 Remove 掉新持有者的锁。
				got, readErr := os.ReadFile(lockPath)
				if readErr == nil && strings.TrimSpace(string(got)) == nonce {
					_ = os.Remove(lockPath)
				}
			}, nil
		}
		if !os.IsExist(err) {
			return nil, fmt.Errorf("lock auth file: %w", err)
		}
		if info, statErr := os.Stat(lockPath); statErr == nil && time.Since(info.ModTime()) > stale {
			before, _ := os.ReadFile(lockPath)
			if after, readErr := os.ReadFile(lockPath); readErr == nil && string(before) == string(after) {
				_ = os.Remove(lockPath)
				continue
			}
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("auth file is busy: %s", lockPath)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// AcquireFileLockWait 导出给跨进程 refresh/删号使用。调用方必须在 fn 结束前
// 释放锁；refresh 的网络等待可以显式传更长的 wait。
func AcquireFileLockWait(path string, wait time.Duration) (func(), error) {
	return acquireAuthFileLock(path, wait)
}

// RemoveFileWithLock 与 SaveAtomic 共用同一把 sidecar 锁删除 auth 文件。
// 这样“保存已通过摘要检查但尚未 rename”与“删除”不会交错导致账号复活。
func RemoveFileWithLock(path string) error {
	unlock, err := acquireAuthFileLock(path, authRemoveLockWait)
	if err != nil {
		return err
	}
	defer unlock()
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return err
	}
	// 先删主文件，再清 journal：若主文件删除失败，pending 里可能还有唯一
	// 一份新 RT，不能提前丢掉。主文件已删时 pending 清理失败只会留下一个
	// 不会被 LoadDir 复活的 journal，记日志供人工清理。
	if err := os.Remove(path + authPendingSuffix); err != nil && !os.IsNotExist(err) {
		log.Printf("auth: 已删除 %s，但清理恢复日志失败: %v", path, err)
	}
	return nil
}
