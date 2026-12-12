package upstream

import (
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
)

// TestRefreshTokenSingleFlightPerAccount 验证同一账号并发 refresh 只打一次上游。
// 单飞的理由不是"第二发必定 12153"：2026-11-26 CN 实测短窗口内同一 RT 并发两发
// 都成功（R-E），旧票也还能用；但长窗口/跨机器各持一份时有旧票作废、账号掉登录的
// 报告（issue #215，同类项目 #184）。单飞消除同进程并发这条变量，不赌上游宽限。
func TestRefreshTokenSingleFlightPerAccount(t *testing.T) {
	var hits, inFlight, maxInFlight int32
	c := testClient(func(r *http.Request) (*http.Response, error) {
		atomic.AddInt32(&hits, 1)
		n := atomic.AddInt32(&inFlight, 1)
		for {
			old := atomic.LoadInt32(&maxInFlight)
			if n <= old || atomic.CompareAndSwapInt32(&maxInFlight, old, n) {
				break
			}
		}
		time.Sleep(50 * time.Millisecond) // 拉长窗口：无单飞时 8 个调用必然并发
		atomic.AddInt32(&inFlight, -1)
		return jsonResp(200, `{"code":0,"msg":"ok","data":{"accessToken":"at1","refreshToken":"rt1","expiresIn":3600}}`), nil
	})
	a := &auth.Auth{UID: "uid-a", AccessToken: "at0", RefreshToken: "rt0", ExpiresAt: 1}

	const callers = 8
	var wg sync.WaitGroup
	errs := make([]error, callers)
	for i := 0; i < callers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			errs[i] = c.RefreshToken(a)
		}(i)
	}
	wg.Wait()

	for i, err := range errs {
		if err != nil {
			t.Fatalf("caller %d: %v", i, err)
		}
	}
	if got := atomic.LoadInt32(&hits); got != 1 {
		t.Errorf("upstream refresh hits = %d, want 1 (single-flight)", got)
	}
	if got := atomic.LoadInt32(&maxInFlight); got != 1 {
		t.Errorf("max concurrent refresh = %d, want 1", got)
	}
	if a.AccessToken != "at1" || a.RefreshToken != "rt1" {
		t.Errorf("tokens not updated: at=%q rt=%q", a.AccessToken, a.RefreshToken)
	}
}

// TestRefreshTokenSingleFlightIsPerAccount 验证单飞按账号隔离：不同 UID 的刷新
// 并行执行，不被同一把锁串行化（否则 keepalive 全量刷新会退化成串行慢刷）。
func TestRefreshTokenSingleFlightIsPerAccount(t *testing.T) {
	var inFlight, maxInFlight int32
	c := testClient(func(r *http.Request) (*http.Response, error) {
		n := atomic.AddInt32(&inFlight, 1)
		for {
			old := atomic.LoadInt32(&maxInFlight)
			if n <= old || atomic.CompareAndSwapInt32(&maxInFlight, old, n) {
				break
			}
		}
		time.Sleep(50 * time.Millisecond)
		atomic.AddInt32(&inFlight, -1)
		return jsonResp(200, `{"code":0,"data":{"accessToken":"at1","refreshToken":"rt1","expiresIn":3600}}`), nil
	})
	accounts := []*auth.Auth{
		{UID: "uid-a", AccessToken: "at0", RefreshToken: "rt0", ExpiresAt: 1},
		{UID: "uid-b", AccessToken: "at0", RefreshToken: "rt0", ExpiresAt: 1},
		{UID: "uid-c", AccessToken: "at0", RefreshToken: "rt0", ExpiresAt: 1},
	}
	var wg sync.WaitGroup
	for _, a := range accounts {
		wg.Add(1)
		go func(a *auth.Auth) {
			defer wg.Done()
			if err := c.RefreshToken(a); err != nil {
				t.Errorf("refresh %s: %v", a.UID, err)
			}
		}(a)
	}
	wg.Wait()
	if got := atomic.LoadInt32(&maxInFlight); got < 2 {
		t.Errorf("max concurrent refresh across accounts = %d, want >= 2 (per-account single-flight)", got)
	}
}

// TestRefreshAdoptsNewerDiskTokenAfterSessionDead 验证跨进程兜底：内存 RT 已被上游
// 判 12153，但磁盘上的 auth 文件已被另一进程（如 signin 工具）rotate 过时，采纳
// 磁盘 token 重试一次即可自救，而不是直接把账号判死。
func TestRefreshAdoptsNewerDiskTokenAfterSessionDead(t *testing.T) {
	dir := t.TempDir()
	fp := filepath.Join(dir, "uid-a.json")
	disk := `{"auth":{"accessToken":"at-disk","refreshToken":"rt-disk","expiresAt":1999999999,"domain":"copilot.tencent.com","realm":"cn"},"account":{"uid":"uid-a"}}`
	if err := os.WriteFile(fp, []byte(disk), 0o600); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	var seen []string
	c := testClient(func(r *http.Request) (*http.Response, error) {
		rt := r.Header.Get("X-Refresh-Token")
		mu.Lock()
		seen = append(seen, rt)
		mu.Unlock()
		if rt != "rt-disk" {
			return &http.Response{
				StatusCode: 401,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(strings.NewReader(`{"code":12153,"msg":"refresh token is invalid"}`)),
			}, nil
		}
		return jsonResp(200, `{"code":0,"data":{"accessToken":"at2","refreshToken":"rt2","expiresIn":3600}}`), nil
	})
	a := &auth.Auth{UID: "uid-a", AccessToken: "at0", RefreshToken: "rt0", ExpiresAt: 1, FilePath: fp}

	if err := c.RefreshToken(a); err != nil {
		t.Fatalf("refresh should recover from disk token: %v", err)
	}
	if a.RefreshToken != "rt2" || a.AccessToken != "at2" {
		t.Errorf("tokens not updated after retry: at=%q rt=%q", a.AccessToken, a.RefreshToken)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(seen) != 1 || seen[0] != "rt-disk" {
		t.Errorf("refresh attempts = %v, want [rt-disk] (disk token adopted before network)", seen)
	}
}

// TestRefreshDoesNotRetryWhenDiskTokenUnchanged 验证兜底不改变失败语义：磁盘 RT 与
// 内存一致（无跨进程刷新）时，12153 原样返回，不会无限重试打上游。
func TestRefreshDoesNotRetryWhenDiskTokenUnchanged(t *testing.T) {
	dir := t.TempDir()
	fp := filepath.Join(dir, "uid-a.json")
	disk := `{"auth":{"accessToken":"at0","refreshToken":"rt0","expiresAt":1,"domain":"copilot.tencent.com","realm":"cn"},"account":{"uid":"uid-a"}}`
	if err := os.WriteFile(fp, []byte(disk), 0o600); err != nil {
		t.Fatal(err)
	}
	var hits int32
	c := testClient(func(r *http.Request) (*http.Response, error) {
		atomic.AddInt32(&hits, 1)
		return &http.Response{
			StatusCode: 401,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       io.NopCloser(strings.NewReader(`{"code":12153,"msg":"refresh token is invalid"}`)),
		}, nil
	})
	a := &auth.Auth{UID: "uid-a", AccessToken: "at0", RefreshToken: "rt0", ExpiresAt: 1, FilePath: fp}

	err := c.RefreshToken(a)
	if err == nil {
		t.Fatal("want error")
	}
	if !isSessionDead(err) {
		t.Errorf("want ErrSessionDead, got %v", err)
	}
	if got := atomic.LoadInt32(&hits); got != 1 {
		t.Errorf("refresh attempts = %d, want 1 (no retry when disk token unchanged)", got)
	}
}

// TestAdoptNewerTokensDoesNotRollbackUnpersistedRotation 覆盖“上游已经轮换成功，
// 但主文件落盘失败”的场景：磁盘仍是旧基线，内存里的新 RT 必须保留；只有磁盘
// 摘要确实变了（另一个进程写入）才允许采纳。
func TestAdoptNewerTokensDoesNotRollbackUnpersistedRotation(t *testing.T) {
	dir := t.TempDir()
	fp := filepath.Join(dir, "uid-a.json")
	oldDisk := []byte(`{"auth":{"accessToken":"at-old","refreshToken":"rt-old","expiresAt":1,"domain":"copilot.tencent.com","realm":"cn"},"account":{"uid":"uid-a"}}`)
	if err := os.WriteFile(fp, oldDisk, 0o600); err != nil {
		t.Fatal(err)
	}
	a, err := auth.Parse(oldDisk)
	if err != nil {
		t.Fatal(err)
	}
	a.FilePath = fp
	a.AccessToken, a.RefreshToken = "at-new-unpersisted", "rt-new-unpersisted"

	if adoptNewerTokensFromDisk(a) {
		t.Fatal("unchanged disk baseline must not be adopted over newer in-memory RT")
	}
	if a.RefreshToken != "rt-new-unpersisted" {
		t.Fatalf("unpersisted RT rolled back to disk: %q", a.RefreshToken)
	}

	metadataDisk := []byte(`{"auth":{"accessToken":"at-old","refreshToken":"rt-old","expiresAt":1,"domain":"copilot.tencent.com","realm":"cn"},"account":{"uid":"uid-a","nickname":"changed"},"proxy":"keep"}`)
	if err := os.WriteFile(fp, metadataDisk, 0o600); err != nil {
		t.Fatal(err)
	}
	if adoptNewerTokensFromDisk(a) {
		t.Fatal("metadata-only disk change must not roll back unpersisted RT")
	}
	if !a.FileBaselineMatches(metadataDisk) {
		t.Fatal("metadata-only disk change should advance CAS baseline")
	}
	if a.RefreshToken != "rt-new-unpersisted" {
		t.Fatalf("RT rolled back by metadata-only disk write: %q", a.RefreshToken)
	}

	newDisk := []byte(`{"auth":{"accessToken":"at-external","refreshToken":"rt-external","expiresAt":2,"domain":"copilot.tencent.com","realm":"cn"},"account":{"uid":"uid-a"}}`)
	if err := os.WriteFile(fp, newDisk, 0o600); err != nil {
		t.Fatal(err)
	}
	if !adoptNewerTokensFromDisk(a) {
		t.Fatal("changed disk token should be adopted")
	}
	if a.RefreshToken != "rt-external" {
		t.Fatalf("external RT not adopted: %q", a.RefreshToken)
	}
}

// TestRefresh429ProtectivePause 验证 refresh 端点返回 429 后触发全局保护性暂停：
// 暂停期间后续 RefreshToken 直接返回 429 而不打上游，且 VerifySession 返回
// SessionInconclusive（绝不误判为 SessionDead）。
func TestRefresh429ProtectivePause(t *testing.T) {
	var hits int32
	c := testClient(func(r *http.Request) (*http.Response, error) {
		atomic.AddInt32(&hits, 1)
		return &http.Response{
			StatusCode: http.StatusTooManyRequests,
			Header:     http.Header{"Content-Type": []string{"application/json"}, "Retry-After": []string{"120"}},
			Body:       io.NopCloser(strings.NewReader(`{"code":429,"msg":"too many refresh requests"}`)),
		}, nil
	})
	a1 := &auth.Auth{UID: "u1", AccessToken: "at1", RefreshToken: "rt1", ExpiresAt: 1}
	a2 := &auth.Auth{UID: "u2", AccessToken: "at2", RefreshToken: "rt2", ExpiresAt: 1}

	err := c.RefreshToken(a1)
	if err == nil {
		t.Fatal("want 429 error")
	}
	if c.RefreshPausedUntil().IsZero() {
		t.Fatal("429 后应设置全局 refresh 暂停截止时刻")
	}
	if v := c.VerifySession(a2); v != SessionInconclusive {
		t.Errorf("暂停期间 VerifySession=%s want inconclusive", v)
	}
	if got := atomic.LoadInt32(&hits); got != 1 {
		t.Errorf("暂停期间不应再打上游 refresh，hits=%d want 1", got)
	}

	c.ClearRefreshPause()
	if !c.RefreshPausedUntil().IsZero() {
		t.Error("ClearRefreshPause 后应解除暂停")
	}
}
