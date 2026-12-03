package panel

import (
	"encoding/json"
	"fmt"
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
