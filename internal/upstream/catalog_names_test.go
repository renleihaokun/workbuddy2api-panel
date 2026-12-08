// catalog_names_test.go 每域模型名快照（catalog.go）的三态语义与 TTL：
// 同名模型跨域回退只认 CatalogPresent，且过期/未探测一律 Unknown（不猜）。
package upstream

import (
	"bytes"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
)

// TestCatalogModelStateTriState 三态：未探测 → Unknown；写入后 present/absent；
// realm 隔离（global 的目录不污染 cn）；空 realm 归一化到 cn；空模型名恒 Unknown。
func TestCatalogModelStateTriState(t *testing.T) {
	c := New()
	if got := c.CatalogModelState("cn", "glm-5.2"); got != CatalogUnknown {
		t.Fatalf("未探测 cn = %v, want CatalogUnknown", got)
	}
	c.storeCatalogNames("cn", []string{"glm-5.2", "kimi-k3"})
	if got := c.CatalogModelState("cn", "glm-5.2"); got != CatalogPresent {
		t.Errorf("cn 命中 = %v, want CatalogPresent", got)
	}
	if got := c.CatalogModelState("cn", "no-such-model"); got != CatalogAbsent {
		t.Errorf("cn 未命中 = %v, want CatalogAbsent", got)
	}
	// realm 隔离：cn 的目录不得让 global 判出 present/absent。
	if got := c.CatalogModelState("global", "glm-5.2"); got != CatalogUnknown {
		t.Errorf("global 未探测 = %v, want CatalogUnknown（realm 必须隔离）", got)
	}
	// 空 realm 与全仓口径一致：按 cn 处理。
	if got := c.CatalogModelState("", "glm-5.2"); got != CatalogPresent {
		t.Errorf("空 realm = %v, want CatalogPresent（归一化到 cn）", got)
	}
	// 空模型名不参与判定。
	if got := c.CatalogModelState("cn", ""); got != CatalogUnknown {
		t.Errorf("空模型名 = %v, want CatalogUnknown", got)
	}
}

// TestCatalogModelStateExpires TTL 到期后回落 Unknown（不能拿旧目录决定路由）。
func TestCatalogModelStateExpires(t *testing.T) {
	c := New()
	c.storeCatalogNames("cn", []string{"glm-5.2"})
	// 直接把快照时间推到 TTL 之外（同包测试，允许触碰内部状态）。
	c.catalog.mu.Lock()
	e := c.catalog.m["cn"]
	e.at = time.Now().Add(-2 * catalogTTL)
	c.catalog.m["cn"] = e
	c.catalog.mu.Unlock()

	if got := c.CatalogModelState("cn", "glm-5.2"); got != CatalogUnknown {
		t.Errorf("过期目录 = %v, want CatalogUnknown", got)
	}
	if names := c.CachedCatalogNames("cn"); names != nil {
		t.Errorf("过期快照 = %v, want nil", names)
	}
}

// TestStoreCatalogNamesIgnoresEmpty 空名单不写入：一次异常的空目录不能把
// 「另一域确有同名模型」判成不存在（宁可保持 Unknown）。
func TestStoreCatalogNamesIgnoresEmpty(t *testing.T) {
	c := New()
	c.storeCatalogNames("cn", nil)
	c.storeCatalogNames("cn", []string{"", "   "})
	if got := c.CatalogModelState("cn", "glm-5.2"); got != CatalogUnknown {
		t.Errorf("空名单后 = %v, want CatalogUnknown", got)
	}
	c.storeCatalogNames("cn", []string{"glm-5.2", " glm-5.2 ", ""})
	if names := c.CachedCatalogNames("cn"); len(names) != 1 || names[0] != "glm-5.2" {
		t.Errorf("去重/去空白后 = %v, want [glm-5.2]", names)
	}
}

// TestCatalogStateString 日志口径：三种状态各有稳定可读名。
func TestCatalogStateString(t *testing.T) {
	cases := map[CatalogState]string{
		CatalogUnknown: "unknown",
		CatalogPresent: "present",
		CatalogAbsent:  "absent",
	}
	for st, want := range cases {
		if got := st.String(); got != want {
			t.Errorf("%d.String() = %q, want %q", int(st), got, want)
		}
	}
}

// TestCatalogNilClientNilSafe 零值/nil Client 不得 panic（面板/测试可能裸用）。
func TestCatalogNilClientNilSafe(t *testing.T) {
	var c *Client
	if got := c.CatalogModelState("cn", "glm-5.2"); got != CatalogUnknown {
		t.Errorf("nil client = %v, want CatalogUnknown", got)
	}
	if names := c.CachedCatalogNames("cn"); names != nil {
		t.Errorf("nil client names = %v, want nil", names)
	}
	c.storeCatalogNames("cn", []string{"glm-5.2"}) // 不得 panic
}

// TestRefreshGlobalModelInfosRefreshesCatalogPastTTL 回归：globalModelsTTL=1h 命中缓存时
// FetchGlobalModels 不再重写 catalog.m["global"].at；周期刷新必须调用 RefreshGlobalModelInfos
// 才能在无人访问 /v1/models 时持续刷新名字快照、维持跨域模型回退。
func TestRefreshGlobalModelInfosRefreshesCatalogPastTTL(t *testing.T) {
	probes := 0
	c := testClient(func(r *http.Request) (*http.Response, error) {
		probes++
		switch {
		case strings.HasSuffix(r.URL.Path, "/v3/config"):
			return &http.Response{
				StatusCode: 200,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body: io.NopCloser(bytes.NewBufferString(`{"code":0,"data":{"models":[
					{"id":"deepseek-v4.1-flash","name":"DeepSeek-V4.1-Flash","maxInputTokens":131072,"maxOutputTokens":8192}
				]}}`)),
			}, nil
		case strings.HasSuffix(r.URL.Path, "/v2/enterprises/personal/models"):
			return &http.Response{
				StatusCode: 200,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body: io.NopCloser(bytes.NewBufferString(`{"code":0,"data":{
					"models":[{"id":"deepseek-v4.1-flash","name":"DeepSeek-V4.1-Flash","credits":"x0.10"}],
					"agents":[{"name":"cli","models":["deepseek-v4.1-flash"]}]}}`)),
			}, nil
		}
		return jsonResp(404, `{}`), nil
	})
	c.GlobalEnabled = true
	c.ChatBaseGlobal = "https://global.example"
	globalAcct := &auth.Auth{AccessToken: "at", UID: "g1", Domain: "www.workbuddy.ai"}
	_, _ = globalAcct.BackfillRealm()

	if infos := c.RefreshGlobalModelInfos(globalAcct, 30*time.Minute); len(infos) == 0 {
		t.Fatal("initial RefreshGlobalModelInfos returned empty")
	}
	if got := c.CatalogModelState("global", "deepseek-v4.1-flash"); got != CatalogPresent {
		t.Fatalf("after initial refresh = %v, want CatalogPresent", got)
	}
	before := probes

	// 模拟整夜无流量：catalog 快照已超过 catalogTTL，而 globalModels 仍在 1h 缓存期内（45m 前）。
	c.catalog.mu.Lock()
	e := c.catalog.m["global"]
	e.at = time.Now().Add(-2 * catalogTTL)
	c.catalog.m["global"] = e
	c.catalog.mu.Unlock()
	c.globalModels.Lock()
	c.globalModels.fetched = time.Now().Add(-45 * time.Minute)
	c.globalModels.lastRefresh = time.Now().Add(-45 * time.Minute)
	c.globalModels.Unlock()

	if got := c.CatalogModelState("global", "deepseek-v4.1-flash"); got != CatalogUnknown {
		t.Fatalf("expired catalog = %v, want CatalogUnknown", got)
	}
	// 仅调 FetchGlobalModels 会命中 1h 缓存而跳过 storeCatalogNames。
	_ = c.FetchGlobalModels(globalAcct)
	if probes != before {
		t.Fatalf("FetchGlobalModels unexpectedly probed (%d -> %d) inside globalModelsTTL", before, probes)
	}
	if got := c.CatalogModelState("global", "deepseek-v4.1-flash"); got != CatalogUnknown {
		t.Fatalf("cached FetchGlobalModels should not refresh expired catalog: got %v", got)
	}

	// 45m >= 30m 冷却门槛：RefreshGlobalModelInfos 重新探测并刷新 catalog 快照。
	if infos := c.RefreshGlobalModelInfos(globalAcct, 30*time.Minute); len(infos) == 0 {
		t.Fatal("periodic RefreshGlobalModelInfos returned empty")
	}
	if probes <= before {
		t.Fatalf("expected RefreshGlobalModelInfos to re-probe upstream (probes stayed %d)", probes)
	}
	if got := c.CatalogModelState("global", "deepseek-v4.1-flash"); got != CatalogPresent {
		t.Fatalf("after RefreshGlobalModelInfos = %v, want CatalogPresent", got)
	}
}

// TestRefreshGlobalModelInfosPreservesCacheOnFailure 回归：已有在线 global 缓存时，
// 后台刷新瞬时失败不得清零既有 names/infos/fetched，也不得写入 lastRefresh（后续重试可立刻生效）。
func TestRefreshGlobalModelInfosPreservesCacheOnFailure(t *testing.T) {
	fail := false
	probes := 0
	c := testClient(func(r *http.Request) (*http.Response, error) {
		probes++
		if fail {
			return jsonResp(502, `{"code":502}`), nil
		}
		switch {
		case strings.HasSuffix(r.URL.Path, "/v3/config"):
			return jsonResp(200, `{"code":0,"data":{"models":[{"id":"deepseek-v4.1-flash","name":"DeepSeek-V4.1-Flash"}]}}`), nil
		case strings.HasSuffix(r.URL.Path, "/v2/enterprises/personal/models"):
			return jsonResp(200, `{"code":0,"data":{"models":[{"id":"deepseek-v4.1-flash","name":"DeepSeek-V4.1-Flash","credits":"x0.10"}],"agents":[{"name":"cli","models":["deepseek-v4.1-flash"]}]}}`), nil
		}
		return jsonResp(404, `{}`), nil
	})
	c.GlobalEnabled = true
	c.ChatBaseGlobal = "https://global.example"
	c.SetLegacyCatalogProbe(false)
	acct := &auth.Auth{AccessToken: "at", UID: "g1", Domain: "www.workbuddy.ai"}
	_, _ = acct.BackfillRealm()

	if infos := c.RefreshGlobalModelInfos(acct, 30*time.Minute); len(infos) == 0 {
		t.Fatal("initial RefreshGlobalModelInfos returned empty")
	}

	c.globalModels.Lock()
	c.globalModels.fetched = time.Now().Add(-45 * time.Minute)
	c.globalModels.lastRefresh = time.Now().Add(-45 * time.Minute)
	c.globalModels.Unlock()
	fail = true

	if infos := c.RefreshGlobalModelInfos(acct, 30*time.Minute); len(infos) != 0 {
		t.Fatalf("expected nil on failed refresh, got %d", len(infos))
	}
	// 既有 1h TTL 缓存与 catalog 快照必须完好保留，不因后台一次瞬断被清空。
	if cached, at := c.GlobalModelInfosCached(0); len(cached) == 0 || at.IsZero() {
		t.Fatalf("existing GlobalModelInfosCached wiped on failure: len=%d at=%v", len(cached), at)
	}
	if names := c.FetchGlobalModels(acct); len(names) == 0 {
		t.Fatal("FetchGlobalModels within 1h TTL should keep serving cached names after failed refresh")
	}
	if got := c.CatalogModelState("global", "deepseek-v4.1-flash"); got != CatalogPresent {
		t.Fatalf("catalog state wiped on failed refresh: got %v", got)
	}

	// 恢复后立即切另一账号顺延刷新：不得被失败记录的 lastRefresh 拦住。
	fail = false
	before := probes
	acct2 := &auth.Auth{AccessToken: "at2", UID: "g2", Domain: "www.workbuddy.ai"}
	_, _ = acct2.BackfillRealm()
	if infos := c.RefreshGlobalModelInfos(acct2, 30*time.Minute); len(infos) == 0 {
		t.Fatal("fallback account RefreshGlobalModelInfos failed")
	}
	if probes <= before {
		t.Fatalf("expected immediate retry to probe upstream (probes stayed %d)", probes)
	}
}

// TestRefreshGlobalModelInfosCoalesced 验证并发调用 RefreshGlobalModelInfos 通过单飞合并，
// 不对上游发出并发重复探测。
func TestRefreshGlobalModelInfosCoalesced(t *testing.T) {
	entered := make(chan struct{})
	release := make(chan struct{})
	var v3Calls int
	var mu sync.Mutex
	c := testClient(func(r *http.Request) (*http.Response, error) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/v3/config"):
			mu.Lock()
			v3Calls++
			first := v3Calls == 1
			mu.Unlock()
			if first {
				close(entered)
				<-release
			}
			return jsonResp(200, `{"code":0,"data":{"models":[{"id":"deepseek-v4.1-flash","name":"DeepSeek-V4.1-Flash"}]}}`), nil
		case strings.HasSuffix(r.URL.Path, "/v2/enterprises/personal/models"):
			return jsonResp(200, `{"code":0,"data":{"models":[{"id":"deepseek-v4.1-flash","name":"DeepSeek-V4.1-Flash"}],"agents":[{"name":"cli","models":["deepseek-v4.1-flash"]}]}}`), nil
		}
		return jsonResp(404, `{}`), nil
	})
	c.GlobalEnabled = true
	c.ChatBaseGlobal = "https://global.example"
	c.SetLegacyCatalogProbe(false)
	acct := &auth.Auth{AccessToken: "at", UID: "g1", Domain: "www.workbuddy.ai"}
	_, _ = acct.BackfillRealm()

	var wg sync.WaitGroup
	wg.Add(2)
	res1 := make([][]ModelInfo, 2)
	go func() {
		defer wg.Done()
		res1[0] = c.RefreshGlobalModelInfos(acct, 30*time.Minute)
	}()
	<-entered
	go func() {
		defer wg.Done()
		res1[1] = c.RefreshGlobalModelInfos(acct, 30*time.Minute)
	}()
	// 让第二个 goroutine 落入 Coalescer 或锁等待后再放行第一个请求。
	time.Sleep(15 * time.Millisecond)
	close(release)
	wg.Wait()

	mu.Lock()
	gotCalls := v3Calls
	mu.Unlock()
	if gotCalls != 1 {
		t.Fatalf("concurrent RefreshGlobalModelInfos v3/config calls = %d, want 1 (singleflight)", gotCalls)
	}
	if len(res1[0]) == 0 {
		t.Error("first concurrent caller returned empty")
	}
	// 第二个调用可能走 Do 合并直接复用 result，或紧接进入后命中 minCooldown 返回缓存，均不得为空。
	if len(res1[1]) == 0 {
		t.Error("second concurrent caller returned empty")
	}
}
