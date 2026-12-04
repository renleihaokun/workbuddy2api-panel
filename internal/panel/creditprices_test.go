package panel

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/creditprice"
	"github.com/linguo2625469/workbuddy2api-panel/internal/pool"
)

func cpRand(seed *uint64) float64 {
	*seed = *seed*6364136223846793005 + 1442695040888963407
	return float64(*seed>>11) / float64(uint64(1)<<53)
}

func addCPHours(l *creditprice.Ledger, base time.Time, hours int, coef [3]float64, seed *uint64) {
	for h := 0; h < hours; h++ {
		for i := 0; i < 30; i++ {
			miss := int64(100_000 + int(cpRand(seed)*900_000))
			hit := int64(cpRand(seed) * 2_000_000)
			out := int64(1_000 + int(cpRand(seed)*200_000))
			credit := (float64(miss)*coef[0] + float64(hit)*coef[1] + float64(out)*coef[2]) / 1e6
			l.Observe(creditprice.Sample{
				Time: base.Add(time.Duration(h) * time.Hour), Realm: "cn", Model: "glm-test",
				PromptTokens: miss + hit, CompletionTokens: out,
				CacheHitTokens: hit, HasCacheTokens: true,
				Credit: credit, HasCredit: true,
			})
		}
	}
}

// addCPSchedule 生成「工作日 09–12、14–18 峰价，其余与周末谷价」的 7 天样本。
// 日期固定从周一开始，方便断言 7×24 时段表。
func addCPSchedule(l *creditprice.Ledger, base time.Time, seed *uint64) {
	peak := [3]float64{68.57, 1.371, 274.4}
	off := [3]float64{34.29, 0.686, 137.2}
	for d := 0; d < 7; d++ {
		for h := 0; h < 24; h++ {
			coef := off
			if d <= 4 && ((h >= 9 && h <= 11) || (h >= 14 && h <= 17)) {
				coef = peak
			}
			for i := 0; i < 20; i++ {
				miss := int64(100_000 + int(cpRand(seed)*900_000))
				hit := int64(cpRand(seed) * 2_000_000)
				out := int64(1_000 + int(cpRand(seed)*200_000))
				credit := (float64(miss)*coef[0] + float64(hit)*coef[1] + float64(out)*coef[2]) / 1e6
				l.Observe(creditprice.Sample{
					Time: base.AddDate(0, 0, d).Add(time.Duration(h) * time.Hour), Realm: "cn", Model: "glm-test",
					PromptTokens: miss + hit, CompletionTokens: out,
					CacheHitTokens: hit, HasCacheTokens: true,
					Credit: credit, HasCredit: true,
				})
			}
		}
	}
}

func getCreditPrices(t *testing.T, p *Panel, url string) map[string]any {
	t.Helper()
	req := httptest.NewRequest("GET", url, nil)
	req.Header.Set("Authorization", "Bearer k")
	rr := httptest.NewRecorder()
	p.ServeHTTP(rr, req)
	if rr.Code != 200 {
		t.Fatalf("%s -> %d %s", url, rr.Code, rr.Body)
	}
	var out map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestCreditPricesHandler(t *testing.T) {
	l := creditprice.New("")
	base := time.Now().Add(-3 * time.Hour).Truncate(time.Hour)
	seed := uint64(1)
	addCPHours(l, base, 3, [3]float64{100, 10, 400}, &seed)
	p := New(Config{Version: "test", APIKey: "k", CreditPrice: l, Pool: pool.New("")})

	from := base.Add(-time.Hour).Unix()
	to := base.Add(4 * time.Hour).Unix()
	out := getCreditPrices(t, p, fmt.Sprintf("/panel/api/credit_prices?from=%d&to=%d", from, to))
	if out["currency"] != "credits" || out["unit"] != "per_1m_tokens" {
		t.Fatalf("currency/unit=%v/%v", out["currency"], out["unit"])
	}
	models := out["models"].([]any)
	if len(models) != 1 {
		t.Fatalf("models=%v", models)
	}
	m := models[0].(map[string]any)
	if m["model"] != "glm-test" || m["realm"] != "cn" {
		t.Fatalf("model row=%+v", m)
	}
	if m["mode"] != "3p" || m["effective"] == nil {
		t.Fatalf("price row=%+v", m)
	}
	if got := m["samples"].(float64); got != 90 {
		t.Fatalf("samples=%v, want 90", got)
	}
	series := out["series"].([]any)
	if len(series) != 3 {
		t.Fatalf("series=%v, want 3", series)
	}
	first := series[0].(map[string]any)
	if first["scope"] != "hour" {
		t.Fatalf("series scope=%v, want hour", first["scope"])
	}
	storage := out["storage"].(map[string]any)
	if storage["hourly"].(float64) != 3 {
		t.Fatalf("storage=%+v", storage)
	}
}

func TestCreditPricesHandlerPreviousChange(t *testing.T) {
	l := creditprice.New("")
	base := time.Now().Add(-6 * time.Hour).Truncate(time.Hour)
	seed := uint64(2)
	addCPHours(l, base, 2, [3]float64{100, 10, 400}, &seed)
	addCPHours(l, base.Add(2*time.Hour), 1, [3]float64{100, 10, 400}, &seed)
	// 边界小时：只应进当期（from=base+3h），不能同时进上一窗。
	addCPHours(l, base.Add(3*time.Hour), 1, [3]float64{100, 10, 800}, &seed)
	addCPHours(l, base.Add(4*time.Hour), 2, [3]float64{100, 10, 800}, &seed)
	p := New(Config{Version: "test", APIKey: "k", CreditPrice: l, Pool: pool.New("")})

	from := base.Add(3 * time.Hour).Unix()
	to := base.Add(6 * time.Hour).Unix()
	out := getCreditPrices(t, p, fmt.Sprintf("/panel/api/credit_prices?from=%d&to=%d", from, to))
	models := out["models"].([]any)
	if len(models) != 1 {
		t.Fatalf("models=%v", models)
	}
	m := models[0].(map[string]any)
	ch, _ := m["change"].(map[string]any)
	if ch == nil || ch["output"] == nil {
		t.Fatalf("change=%+v, want output change", m["change"])
	}
	if got := ch["output"].(float64); got < 90 || got > 110 {
		t.Fatalf("output change=%v, want ~100", got)
	}
}

// TestCreditPricesListKeepsChangeAndProfileScope 列表请求（series=none）也要带
// 「最近调价 / 近 7 天调价」；profile=1 只在带 model 时生效；model=cn: 明确报错
// 而不是静默退化成「返回全部模型」。
func TestCreditPricesListKeepsChangeAndProfileScope(t *testing.T) {
	l := creditprice.New("")
	base := time.Date(2026, 11, 30, 0, 0, 0, 0, time.Local) // 周一
	seed := uint64(11)
	// 前 11 天输出价 200，最近 3 天 400：3 天前发生一次调价。
	addCPHours(l, base, 11*24, [3]float64{20, 0, 200}, &seed)
	addCPHours(l, base.AddDate(0, 0, 11), 3*24, [3]float64{20, 0, 400}, &seed)
	p := New(Config{Version: "test", APIKey: "k", CreditPrice: l, Pool: pool.New("")})
	baseURL := fmt.Sprintf("/panel/api/credit_prices?from=%d&to=%d", base.Unix(), base.AddDate(0, 0, 14).Unix())

	out := getCreditPrices(t, p, baseURL+"&series=none")
	models := out["models"].([]any)
	if len(models) != 1 {
		t.Fatalf("models=%v", models)
	}
	m := models[0].(map[string]any)
	if m["last_change"] == nil {
		t.Fatalf("series=none 丢了 last_change（前端「最近调价 / 调价虚线」会消失）：%+v", m)
	}
	if tot := out["totals"].(map[string]any); tot["changes_7d"].(float64) == 0 {
		t.Fatalf("series=none 的 changes_7d=0，摘要「近 7 天调价」永不显示")
	}

	// profile=1 不带 model：忽略，不下发时段表（否则 50 个模型约 1MB）。
	noModel := getCreditPrices(t, p, baseURL+"&profile=1")
	if pm := noModel["models"].([]any)[0].(map[string]any); pm["profile"] != nil {
		t.Fatalf("profile=1 不带 model 时不该返回时段表：%+v", pm["profile"])
	}

	// model=cn: 指名了域却没给模型名：400，不退化成「全部模型」。
	req := httptest.NewRequest("GET", baseURL+"&model=cn%3A", nil)
	req.Header.Set("Authorization", "Bearer k")
	rr := httptest.NewRecorder()
	p.ServeHTTP(rr, req)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("model=cn: -> %d, want 400（body=%s）", rr.Code, rr.Body)
	}
}

func TestCreditPricesUnwiredAndEmpty(t *testing.T) {
	p := New(Config{Version: "test", APIKey: "k", Pool: pool.New("")})
	req := httptest.NewRequest("GET", "/panel/api/credit_prices?hours=24", nil)
	req.Header.Set("Authorization", "Bearer k")
	rr := httptest.NewRecorder()
	p.ServeHTTP(rr, req)
	if rr.Code != 501 {
		t.Fatalf("unwired code=%d, want 501", rr.Code)
	}

	empty := creditprice.New("")
	p2 := New(Config{Version: "test", APIKey: "k", CreditPrice: empty, Pool: pool.New("")})
	out := getCreditPrices(t, p2, "/panel/api/credit_prices?hours=24")
	if out["models"] == nil {
		t.Fatalf("empty response should still carry models []: %+v", out)
	}
	if len(out["models"].([]any)) != 0 {
		t.Fatalf("empty models=%v", out["models"])
	}
}

// TestCreditPricesSplitAndProfile 峰谷/时段表/单模型过滤三条新契约。
func TestCreditPricesSplitAndProfile(t *testing.T) {
	l := creditprice.New("")
	base := time.Date(2026, 11, 30, 0, 0, 0, 0, time.Local) // 周一
	seed := uint64(7)
	addCPSchedule(l, base, &seed)
	p := New(Config{Version: "test", APIKey: "k", CreditPrice: l, Pool: pool.New("")})

	baseURL := fmt.Sprintf("/panel/api/credit_prices?from=%d&to=%d", base.Unix(), base.AddDate(0, 0, 7).Unix())
	out := getCreditPrices(t, p, baseURL+"&series=none")
	if out["tz"] == nil || out["now_hour"] == nil || out["now_dow"] == nil {
		t.Fatalf("missing tz/now fields: %+v", out)
	}
	series, _ := out["series"].([]any)
	if len(series) != 0 {
		t.Fatalf("series=none returned %d points", len(series))
	}
	models := out["models"].([]any)
	if len(models) != 1 {
		t.Fatalf("models=%v", models)
	}
	m := models[0].(map[string]any)
	lv, _ := m["levels"].(map[string]any)
	if lv == nil || lv["detected"] != true {
		t.Fatalf("levels=%+v, want detected", m["levels"])
	}
	if m["peak"] == nil || m["off_peak"] == nil {
		t.Fatalf("peak/off_peak missing: %+v", m)
	}
	if m["mix"] == nil || m["now"] == nil {
		t.Fatalf("mix/now missing: %+v", m)
	}
	if _, ok := m["profile"]; ok {
		t.Fatalf("profile should be omitted without profile=1: %+v", m["profile"])
	}
	totals := out["totals"].(map[string]any)
	if totals["split_models"].(float64) != 1 {
		t.Fatalf("split_models=%v, want 1", totals["split_models"])
	}

	// 单模型 + profile=1 + 强制小时曲线。
	one := getCreditPrices(t, p, baseURL+"&model=cn:glm-test&profile=1&series=hour")
	if got := one["models"].([]any); len(got) != 1 {
		t.Fatalf("filtered models=%d, want 1", len(got))
	}
	om := one["models"].([]any)[0].(map[string]any)
	profile, _ := om["profile"].([]any)
	if len(profile) != 168 {
		t.Fatalf("profile cells=%d, want 168", len(profile))
	}
	if hs, _ := one["series"].([]any); len(hs) == 0 {
		t.Fatal("series=hour returned no points for 7-day window")
	}

	// 不存在的域：空结果而不是别的模型。
	none := getCreditPrices(t, p, baseURL+"&model=global:glm-test")
	if got := none["models"].([]any); len(got) != 0 {
		t.Fatalf("global filter models=%d, want 0", len(got))
	}
}
