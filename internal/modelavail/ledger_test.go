package modelavail

import (
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func TestLedgerTransitionsAndPersistence(t *testing.T) {
	path := filepath.Join(t.TempDir(), "model-availability.json")
	l := New(path)
	t1 := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	t2 := t1.Add(2 * time.Hour)
	t3 := t2.Add(2 * time.Hour)

	// 11158 无权限
	l.ObserveBlocked("global", "gpt-6.1-terra", "11158 model not allowed for account type", t1)
	// 11102 上游无此模型
	l.ObserveBlocked("global", "auto-chat", "11102 service info not found", t1)
	// 6004 瞬时限流不进持久台账
	l.ObserveBlocked("global", "kimi-k3", "6004 model rate limit", t1)
	// 归档回填的通用 model_blocked，之后被精确 11158 升级
	l.ObserveBlocked("global", "gemini-4-hydrogen", "model_blocked", t1)
	l.ObserveBlocked("global", "gemini-4-hydrogen", "11158 model not allowed for user type", t2)
	// 历史成功不被更旧的拒绝回填覆盖
	l.ObserveSuccessBatch("global", "kimi-k3", 2300, t2)
	l.ObserveBlocked("global", "kimi-k3", "11158 model not allowed for account type", t1)
	// 曾被 11158 拒过的模型后来成功了 → 翻回 ok 并清空 reason
	l.ObserveBlocked("global", "qwen4-max", "11158 model not allowed for account type", t1)
	l.ObserveSuccess("global", "qwen4-max", t3)

	l.Flush()

	// 重新加载验证落盘与恢复
	l2 := New(path)
	snap := l2.Snapshot()

	if got := snap["global:gpt-6.1-terra"]; got.Verdict != VerdictDenied || got.DeniedCount != 1 {
		t.Fatalf("gpt-6.1-terra = %+v, want denied count=1", got)
	}
	if got := snap["global:auto-chat"]; got.Verdict != VerdictMissing || got.MissingCount != 1 {
		t.Fatalf("auto-chat = %+v, want missing count=1", got)
	}
	if got := snap["global:gemini-4-hydrogen"]; got.Verdict != VerdictDenied || got.BlockedCount != 1 || got.DeniedCount != 1 {
		t.Fatalf("gemini-4-hydrogen = %+v, want upgraded denied", got)
	}
	if got := snap["global:kimi-k3"]; got.Verdict != VerdictOK || got.SuccessCount != 2300 || got.Reason != "" {
		t.Fatalf("kimi-k3 = %+v, want ok with 2300 successes", got)
	}
	if got := snap["global:qwen4-max"]; got.Verdict != VerdictOK || got.Reason != "" || got.SuccessCount != 1 || got.DeniedCount != 1 {
		t.Fatalf("qwen4-max = %+v, want ok after recovery", got)
	}

	// Clear 删除条目并持久化
	if !l2.Clear("global", "gpt-6.1-terra") {
		t.Fatal("Clear should return true for existing entry")
	}
	if l2.Clear("global", "gpt-6.1-terra") {
		t.Fatal("second Clear should return false")
	}
	l3 := New(path)
	if _, ok := l3.Snapshot()["global:gpt-6.1-terra"]; ok {
		t.Fatal("cleared entry should stay removed after reload")
	}
}

func TestLedgerPrefixNormalizationAndConcurrency(t *testing.T) {
	l := New("")
	now := time.Now()
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 25; j++ {
				l.ObserveSuccess("", "global/kimi-k3.2-flash", now)
				l.ObserveBlocked("", "global:gpt-6-luna", "11158 not allowed for user type", now)
				_ = l.Snapshot()
			}
		}()
	}
	wg.Wait()
	snap := l.Snapshot()
	if got := snap["global:kimi-k3.2-flash"]; got.Verdict != VerdictOK || got.SuccessCount != 200 {
		t.Fatalf("normalized global/kimi-k3.2-flash = %+v", got)
	}
	if got := snap["global:gpt-6-luna"]; got.Verdict != VerdictDenied || got.DeniedCount != 200 {
		t.Fatalf("normalized global:gpt-6-luna = %+v", got)
	}
}

func TestLedgerStandaloneBlockedReloadAndOlderReason(t *testing.T) {
	path := filepath.Join(t.TempDir(), "model-availability.json")
	l := New(path)
	if l.LoadedFromDisk() {
		t.Fatal("fresh nonexistent path should not report LoadedFromDisk=true")
	}
	t1 := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	t2 := t1.Add(3 * time.Hour)

	// 单独从归档回填的 model_blocked（从未成功、也无后续 11158）必须落为 VerdictBlocked 并在重启后保留
	l.ObserveBlocked("global", "legacy-blocked-model", "model_blocked", t1)
	// 同态拒绝：较旧事件不得覆盖较新事件的 Reason
	l.ObserveBlocked("global", "gpt-6.1-terra", "11158 newer reason", t2)
	l.ObserveBlocked("global", "gpt-6.1-terra", "11158 older reason", t1)
	// ObserveSuccessTime 推进 LastSuccessAt 但不重复增加已有 SuccessCount
	l.ObserveSuccessBatch("global", "kimi-k3", 50, t1)
	l.ObserveSuccessTime("global", "kimi-k3", t2)
	l.Flush()

	l2 := New(path)
	if !l2.LoadedFromDisk() {
		t.Fatal("reloaded ledger should report LoadedFromDisk=true")
	}
	snap := l2.Snapshot()
	if got := snap["global:legacy-blocked-model"]; got.Verdict != VerdictBlocked || got.BlockedCount != 1 || got.Reason != "model_blocked" {
		t.Fatalf("standalone model_blocked after reload = %+v, want VerdictBlocked", got)
	}
	if got := snap["global:gpt-6.1-terra"]; got.Verdict != VerdictDenied || got.Reason != "11158 newer reason" {
		t.Fatalf("older blocked event overwrote newer reason: %+v", got)
	}
	if got := snap["global:kimi-k3"]; got.Verdict != VerdictOK || got.SuccessCount != 50 || !got.LastSuccessAt.Equal(t2) {
		t.Fatalf("ObserveSuccessTime should update time without double counting: %+v", got)
	}
}
