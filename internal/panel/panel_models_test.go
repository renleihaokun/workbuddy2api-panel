package panel

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
	"github.com/linguo2625469/workbuddy2api-panel/internal/modelavail"
	"github.com/linguo2625469/workbuddy2api-panel/internal/modelid"
	"github.com/linguo2625469/workbuddy2api-panel/internal/pool"
	"github.com/linguo2625469/workbuddy2api-panel/internal/upstream"
)

// TestPanelModelEntryStyle 面板模型条目的 ID 写法/结构化域字段/名称前缀：
// 与 /v1/models 同口径，且新增字段不改变既有能力/档位字段。
func TestPanelModelEntryStyle(t *testing.T) {
	mi := upstream.ModelInfo{
		ID:                "glm-5.2",
		Name:              "GLM-5.2",
		SupportsReasoning: true,
		Efforts:           []string{"high"},
		DefaultEffort:     "high",
	}

	// 默认 colon：与历史输出一致，并补 realm/model 字段。
	e := panelModelEntry(modelid.StyleColon, false, "cn", mi, nil, "", nil)
	if e["id"] != "cn:glm-5.2" {
		t.Errorf("id=%v want cn:glm-5.2", e["id"])
	}
	if e["realm"] != "cn" || e["model"] != "glm-5.2" {
		t.Errorf("realm/model=%v/%v want cn/glm-5.2", e["realm"], e["model"])
	}
	if e["name"] != "GLM-5.2" {
		t.Errorf("name=%v want GLM-5.2", e["name"])
	}
	if e["supports_reasoning"] != true {
		t.Errorf("supports_reasoning 丢失: %v", e["supports_reasoning"])
	}

	// slash：只换 ID 写法。
	e = panelModelEntry(modelid.StyleSlash, false, "global", upstream.ModelInfo{ID: "gpt-5.6-sol", Name: "GPT-5.6 Sol"}, nil, "", nil)
	if e["id"] != "global/gpt-5.6-sol" {
		t.Errorf("id=%v want global/gpt-5.6-sol", e["id"])
	}
	if e["realm"] != "global" || e["model"] != "gpt-5.6-sol" {
		t.Errorf("realm/model=%v/%v want global/gpt-5.6-sol", e["realm"], e["model"])
	}

	// 名称前缀：仅在开启且 name 非空时生效。
	e = panelModelEntry(modelid.StyleSlash, true, "cn", mi, nil, "", nil)
	if e["name"] != "CN · GLM-5.2" {
		t.Errorf("prefixed name=%v want CN · GLM-5.2", e["name"])
	}
	e = panelModelEntry(modelid.StyleSlash, true, "cn", upstream.ModelInfo{ID: "no-name"}, nil, "", nil)
	if e["name"] != "" {
		t.Errorf("空 name 不应被编造: %v", e["name"])
	}
}

// TestPanelModelEntryPricing 定价字段透出：牌价（credits）、生效价（promo_factor/
// promo_credits）、促销标签与说明；badge-only 条目不得伪造 promo_factor。
// 价格本身来自上游实时目录，这里只锁「有值就透出、无值不编造」的契约。
func TestPanelModelEntryPricing(t *testing.T) {
	factor := 0.5
	mi := upstream.ModelInfo{
		ID:           "glm-5.2",
		Name:         "GLM-5.2",
		Credits:      "x0.79",
		PromoFactor:  &factor,
		PromoCredits: "0.50x",
		PromoLabel:   "夜间折扣",
		PromoNote:    "每晚 23:00—次日 8:00 积分限时立减",
	}
	e := panelModelEntry(modelid.StyleColon, false, "cn", mi, nil, "", nil)
	if e["credits"] != "x0.79" {
		t.Errorf("credits=%v want x0.79", e["credits"])
	}
	if v, ok := e["promo_factor"].(float64); !ok || v != 0.5 {
		t.Errorf("promo_factor=%v want 0.5", e["promo_factor"])
	}
	if e["promo_credits"] != "0.50x" || e["promo_label"] != "夜间折扣" || e["promo_note"] == "" {
		t.Errorf("促销字段透出不全: %v", e)
	}

	// badge-only（错峰类）：只有标签/说明，没有机器可读折扣 → 不应出现 promo_factor。
	e = panelModelEntry(modelid.StyleColon, false, "cn", upstream.ModelInfo{
		ID: "space-bunny", Credits: "x0.08", PromoLabel: "限时折扣", PromoNote: "限时活动",
	}, nil, "", nil)
	if _, has := e["promo_factor"]; has {
		t.Errorf("badge-only 不应携带 promo_factor: %v", e)
	}
	if e["promo_label"] != "限时折扣" {
		t.Errorf("badge-only 标签丢失: %v", e)
	}

	// 无促销：只有牌价，不编造 promo_*。
	e = panelModelEntry(modelid.StyleColon, false, "cn", upstream.ModelInfo{ID: "hy3", Credits: "0"}, nil, "", nil)
	for _, k := range []string{"promo_factor", "promo_credits", "promo_label", "promo_note"} {
		if _, has := e[k]; has {
			t.Errorf("无促销时不应有 %s: %v", k, e)
		}
	}

	// 远端缺 credits → 落 2026-11-20 快照参考价，并标记 credits_reference。
	e = panelModelEntry(modelid.StyleColon, false, "cn", upstream.ModelInfo{ID: "hy4free"}, nil, "", nil)
	if e["credits"] != "x0.00" || e["credits_reference"] != true {
		t.Errorf("快照参考价未生效: %v", e)
	}
	// 远端有值 → 原样优先，不标记。
	e = panelModelEntry(modelid.StyleColon, false, "cn", upstream.ModelInfo{ID: "hy4free", Credits: "x0.99"}, nil, "", nil)
	if e["credits"] != "x0.99" {
		t.Errorf("远端牌价应优先: %v", e)
	}
	if _, has := e["credits_reference"]; has {
		t.Errorf("实时价不应标记 credits_reference: %v", e)
	}
}

// TestPanelModelsAvailabilityAndClear 验证 /panel/api/models 合并持久台账与实时锁池，
// 以及 POST /panel/api/models/availability/clear 同步清除台账与 11158/11102 负缓存（不动 6004）。
func TestPanelModelsAvailabilityAndClear(t *testing.T) {
	pl := pool.New("")
	g1 := &auth.Auth{UID: "g1", AccessToken: "tok", Domain: "https://www.codebuddy.ai"}
	_, _ = auth.BackfillRealmFor(g1, "global")
	pl.Add(g1)
	pl.BlockModelBackoff("g1", "gpt-6.1-terra", "11158 model not allowed for account type")
	pl.CooldownSoftForModel("g1", 10*time.Minute, time.Now().Add(30*time.Minute), "kimi-k3", "6004 rate limit")

	avail := modelavail.New("")
	now := time.Now()
	avail.ObserveSuccessBatch("global", "kimi-k3", 2300, now.Add(-time.Hour))
	avail.ObserveBlocked("global", "gpt-6.1-terra", "11158 model not allowed for account type", now)
	avail.ObserveBlocked("global", "auto-chat", "11102 service info not found", now)

	pn := New(Config{
		Pool:       pl,
		Upstream:   upstream.New(),
		ModelAvail: avail,
	})

	rec := httptest.NewRecorder()
	pn.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/panel/api/models", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /panel/api/models status=%d body=%s", rec.Code, rec.Body.String())
	}
	var got struct {
		OK           bool                             `json:"ok"`
		Availability map[string]modelAvailabilityView `json:"availability"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode /panel/api/models: %v", err)
	}
	// 实时 6004 锁优先于持久 ok，但仍保留累计成功数
	if km := got.Availability["global:kimi-k3"]; km.State != "limited" || km.Source != "lock" || km.SuccessCount != 2300 {
		t.Fatalf("global:kimi-k3 = %+v, want state=limited source=lock success=2300", km)
	}
	if tr := got.Availability["global:gpt-6.1-terra"]; tr.State != "denied" || tr.Source != "lock" {
		t.Fatalf("global:gpt-6.1-terra = %+v, want state=denied source=lock", tr)
	}
	if ac := got.Availability["global:auto-chat"]; ac.State != "missing" || ac.Source != "ledger" {
		t.Fatalf("global:auto-chat = %+v, want state=missing source=ledger", ac)
	}

	// 清除 gpt-6.1-terra：持久台账 + 11158 负缓存同时清掉；kimi-k3 的 6004 限流不受影响
	req := httptest.NewRequest(http.MethodPost, "/panel/api/models/availability/clear",
		bytes.NewBufferString(`{"realm":"global","model":"gpt-6.1-terra"}`))
	rec = httptest.NewRecorder()
	pn.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("clear status=%d body=%s", rec.Code, rec.Body.String())
	}
	var cleared struct {
		OK            bool                             `json:"ok"`
		LedgerCleared bool                             `json:"ledger_cleared"`
		LocksCleared  int                              `json:"locks_cleared"`
		Availability  map[string]modelAvailabilityView `json:"availability"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &cleared); err != nil {
		t.Fatalf("decode clear: %v", err)
	}
	if !cleared.OK || !cleared.LedgerCleared || cleared.LocksCleared != 1 {
		t.Fatalf("clear response=%+v want ok/ledgerCleared/locksCleared=1", cleared)
	}
	if _, still := cleared.Availability["global:gpt-6.1-terra"]; still {
		t.Fatalf("global:gpt-6.1-terra should be absent after clear: %+v", cleared.Availability)
	}
	if km := cleared.Availability["global:kimi-k3"]; km.State != "limited" {
		t.Fatalf("6004 rate limit on kimi-k3 must not be cleared: %+v", km)
	}

	// 空裸模型名（如 global/）与显式域冲突必须返回 400
	for _, body := range []string{
		`{"realm":"global","model":"global/"}`,
		`{"realm":"cn","model":"cn:   "}`,
		`{"realm":"cn","model":"global/kimi-k3"}`,
	} {
		badReq := httptest.NewRequest(http.MethodPost, "/panel/api/models/availability/clear", bytes.NewBufferString(body))
		badRec := httptest.NewRecorder()
		pn.ServeHTTP(badRec, badReq)
		if badRec.Code != http.StatusBadRequest {
			t.Fatalf("clear(%s) status=%d, want 400 body=%s", body, badRec.Code, badRec.Body.String())
		}
	}
}
