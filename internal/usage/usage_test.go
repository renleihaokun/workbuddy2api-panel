package usage

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/pricing"
)

// 成功/失败尝试计数、total 的 pt+ct 兜底口径、按域/账号聚合。
func TestAddAndTotals(t *testing.T) {
	r := New("")
	now := time.Now()
	r.Add(now, "cn", "uid1", "glm-5.2", Delta{PromptTokens: 100, HasPromptTokens: true, CompletionTokens: 50, HasCompletion: true, Credit: 1.5, HasCredit: true, ModelRate: "0.05", LatencyMs: 200, HasLatency: true}, true)
	// 失败尝试：无 usage → 只计请求数与失败数，token 不加。
	r.Add(now, "global", "uid1", "claude-4.6", Delta{}, false)
	// 上游没给 total 时用 pt+ct 兜底，保证总量口径连续。
	r.Add(now, "cn", "uid1", "glm-5.2", Delta{PromptTokens: 10, HasPromptTokens: true, CompletionTokens: 5, HasCompletion: true}, true)

	s := r.Snapshot(24, nil)
	if s.Totals.Requests != 3 || s.Totals.Errors != 1 {
		t.Fatalf("requests/errors = %d/%d, want 3/1", s.Totals.Requests, s.Totals.Errors)
	}
	if s.Totals.PromptTokens != 110 || s.Totals.CompletionTok != 55 {
		t.Fatalf("pt/ct = %d/%d, want 110/55", s.Totals.PromptTokens, s.Totals.CompletionTok)
	}
	if s.Totals.TotalTokens != 165 {
		t.Fatalf("tt = %d, want 165（无 total 时按 pt+ct 兜底）", s.Totals.TotalTokens)
	}
	if s.Totals.Credits != 1.5 || s.Totals.CreditSamples != 1 || s.Totals.CreditTokens != 150 || s.Totals.CreditsPer1MTokens != 10000 {
		t.Fatalf("credit totals = %+v, want credits=1.5 samples=1 tokens=150 ratio=10000", s.Totals)
	}
	if s.Totals.AvgLatencyMs != 200 {
		t.Fatalf("avg latency = %v, want 200", s.Totals.AvgLatencyMs)
	}
	if len(s.ByRealm) != 2 {
		t.Fatalf("by_realm = %d 项, want 2", len(s.ByRealm))
	}
	if s.ByAccount[0].Realm == "" {
		t.Fatal("by_account 行缺 realm 标注")
	}
	if len(s.CreditByAccount) != 1 || s.CreditByAccount[0].Key != "uid1" ||
		s.CreditByAccount[0].CreditSamples != 1 || s.CreditByAccount[0].CreditsPer1MTokens != 10000 {
		t.Fatalf("credit_by_account = %+v, want one uid1 row", s.CreditByAccount)
	}
	if len(s.CreditByModel) != 1 || s.CreditByModel[0].Key != "glm-5.2" ||
		s.CreditByModel[0].Rate != "0.05" || s.CreditByModel[0].CreditsPer1MTokens != 10000 {
		t.Fatalf("credit_by_model = %+v, want one glm-5.2 rate=0.05 row", s.CreditByModel)
	}
}

// 搜索用量独立聚合：计入总量/域/账号/密钥/时序，但不进入模型与 Token 明细。
func TestSearchUsageSeparatedFromModels(t *testing.T) {
	r := New("")
	now := time.Now()
	r.Add(now, "cn", "u1", "glm-5.2", Delta{PromptTokens: 10, HasPromptTokens: true}, true)
	r.Add(now, "cn", "u1", SearchModel, Delta{LatencyMs: 120, HasLatency: true, KeyID: "k1"}, true)
	r.Add(now, "global", "", SearchModel, Delta{LatencyMs: 80, HasLatency: true}, false)

	s := r.Snapshot(24, map[string]string{"u1": "昵称"})
	if s.Totals.Requests != 3 || s.Totals.Errors != 1 {
		t.Fatalf("totals requests/errors=%d/%d want 3/1", s.Totals.Requests, s.Totals.Errors)
	}
	if s.Search.Requests != 2 || s.Search.Errors != 1 || s.Search.SuccessRate != 50 || s.Search.AvgLatencyMs != 100 {
		t.Fatalf("search=%+v want requests=2 errors=1 success=50 avg=100", s.Search)
	}
	for _, row := range s.ByModel {
		if row.Key == SearchModel {
			t.Fatalf("搜索内部键泄漏到模型明细: %+v", s.ByModel)
		}
	}
	for _, row := range s.ByAccount {
		if row.Key == "" {
			t.Fatalf("空账号搜索桶不应出现在 by_account: %+v", s.ByAccount)
		}
	}
	if len(s.ByKey) != 1 || s.ByKey[0].Key != "k1" || s.ByKey[0].Requests != 1 {
		t.Fatalf("by_key=%+v want only k1 search bucket", s.ByKey)
	}
	if len(s.Series) != 1 || s.Series[0].Requests != 3 {
		t.Fatalf("series=%+v want request count 3 (search included)", s.Series)
	}
}

// Rollup 把超出 hourlyKeep 的小时桶折叠为日桶，且幂等：重复折叠不重复计数。
// 窗口口径：24h 窗口不含 100 天前的日桶；hours=0（全部历史）才含日点。
func TestRollupIdempotent(t *testing.T) {
	r := New("")
	old := time.Now().AddDate(0, 0, -100) // 100 天前，超出 90 天小时保留
	r.Add(old, "cn", "u", "m", Delta{PromptTokens: 7, HasPromptTokens: true}, true)
	r.Add(old, "cn", "u", "m", Delta{PromptTokens: 7, HasPromptTokens: true}, true)
	r.Add(time.Now(), "cn", "u", "m", Delta{PromptTokens: 1, HasPromptTokens: true}, true)

	r.Rollup(time.Now())
	after := r.Snapshot(24, nil)
	if after.Totals.Requests != 1 || after.Totals.PromptTokens != 1 {
		t.Fatalf("24h 窗口 totals = %d/%d, want 1/1（窗口外日桶不进聚合）", after.Totals.Requests, after.Totals.PromptTokens)
	}
	if len(after.Series) != 1 || after.Series[0].Scope != "hour" {
		t.Fatalf("series = %+v, want 仅当前小时 1 个点", after.Series)
	}

	all := r.Snapshot(0, nil)
	if all.Totals.Requests != 3 || all.Totals.PromptTokens != 15 {
		t.Fatalf("全部历史 totals = %d/%d, want 3/15", all.Totals.Requests, all.Totals.PromptTokens)
	}
	if len(all.Series) != 2 || all.Series[0].Scope != "day" || all.Series[1].Scope != "hour" {
		t.Fatalf("series = %+v, want 日点在前 + 小时点在后", all.Series)
	}

	r.Rollup(time.Now())
	again := r.Snapshot(0, nil)
	if again.Totals.Requests != 3 || again.Totals.PromptTokens != 15 {
		t.Fatalf("二次折叠后 totals = %d/%d, want 3/15（幂等被破坏）", again.Totals.Requests, again.Totals.PromptTokens)
	}
}

// 落盘→新实例恢复，数据不丢；落盘结构带版本号。
func TestFlushLoadRoundtrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "usage.json")
	r1 := New(path)
	r1.Add(time.Now(), "cn", "u1", "glm-5.2", Delta{PromptTokens: 42, HasPromptTokens: true, TotalTokens: 42, HasTotal: true}, true)
	r1.Save()

	r2 := New(path)
	s := r2.Snapshot(24, nil)
	if s.Totals.Requests != 1 || s.Totals.TotalTokens != 42 {
		t.Fatalf("恢复后 totals = %d/%d, want 1/42", s.Totals.Requests, s.Totals.TotalTokens)
	}
	raw, _ := os.ReadFile(path)
	var f file
	if err := json.Unmarshal(raw, &f); err != nil || f.Version != fileVersion || len(f.Buckets) != 1 {
		t.Fatalf("落盘文件异常: err=%v buckets=%d", err, len(f.Buckets))
	}
}

// 版本 1 文件没有积分字段：按零值恢复，旧 Token 数据保持可见且不产生伪比例。
func TestLoadLegacyWithoutCredit(t *testing.T) {
	path := filepath.Join(t.TempDir(), "usage.json")
	legacy := `{"version":1,"saved":"2026-09-28T00:00:00+08:00","buckets":[{"s":"h:2026-09-28T10","r":"cn","u":"u1","m":"glm-5.2","q":1,"p":42,"t":42}]}`
	if err := os.WriteFile(path, []byte(legacy), 0o600); err != nil {
		t.Fatal(err)
	}
	r := New(path)
	s := r.Snapshot(0, nil)
	if s.Totals.TotalTokens != 42 || s.Totals.CreditSamples != 0 || s.Totals.CreditsPer1MTokens != 0 {
		t.Fatalf("legacy totals = %+v, want token-only history", s.Totals)
	}
	if len(s.CreditByAccount) != 0 || len(s.CreditByModel) != 0 {
		t.Fatalf("legacy credit dimensions = %+v / %+v, want none", s.CreditByAccount, s.CreditByModel)
	}
}

// 小时桶折叠为日桶时必须保留积分、样本数和匹配 Token，比例不能因 Rollup 漂移。
func TestCreditSurvivesRollup(t *testing.T) {
	r := New("")
	old := time.Now().AddDate(0, 0, -100)
	r.Add(old, "cn", "u", "m", Delta{PromptTokens: 100, HasPromptTokens: true, TotalTokens: 100, HasTotal: true, Credit: 1.25, HasCredit: true, ModelRate: "0.5"}, true)
	r.Add(old.Add(2*time.Hour), "cn", "u", "m", Delta{PromptTokens: 300, HasPromptTokens: true, TotalTokens: 300, HasTotal: true, Credit: 3.75, HasCredit: true, ModelRate: "0.5"}, true)
	r.Rollup(time.Now())
	s := r.Snapshot(0, nil)
	if s.Totals.Credits != 5 || s.Totals.CreditSamples != 2 || s.Totals.CreditTokens != 400 || s.Totals.CreditsPer1MTokens != 12500 {
		t.Fatalf("rolled credit totals = %+v, want credits=5 tokens=400 ratio=12500", s.Totals)
	}
	if len(s.CreditByModel) != 1 || s.CreditByModel[0].Rate != "0.5" || s.CreditByModel[0].CreditsPer1MTokens != 12500 {
		t.Fatalf("rolled credit_by_model = %+v, want one rate-preserving row", s.CreditByModel)
	}
}

// 模型维度按“裸模型名 + 生效倍率”合并；同倍率跨账号/时间合并，不同倍率拆行。
func TestCreditDimensionsRateGrouping(t *testing.T) {
	r := New("")
	now := time.Now()
	r.Add(now, "cn", "u1", "cn:glm-5.2", Delta{TotalTokens: 100, HasTotal: true, Credit: 1, HasCredit: true, ModelRate: "0.5"}, true)
	r.Add(now.Add(time.Hour), "cn", "u2", "glm-5.2", Delta{TotalTokens: 200, HasTotal: true, Credit: 2, HasCredit: true, ModelRate: "0.5"}, true)
	r.Add(now.Add(2*time.Hour), "cn", "u2", "glm-5.2", Delta{TotalTokens: 300, HasTotal: true, Credit: 6, HasCredit: true, ModelRate: "0.8"}, true)
	// 斜杠写法（models.id_style=slash 时旧数据/客户端写法）必须与冒号/裸名归并到同一行。
	r.Add(now.Add(3*time.Hour), "cn", "u3", "cn/glm-5.2", Delta{TotalTokens: 400, HasTotal: true, Credit: 4, HasCredit: true, ModelRate: "0.5"}, true)

	s := r.Snapshot(24, nil)
	if len(s.CreditByAccount) != 3 || len(s.CreditByModel) != 2 {
		t.Fatalf("dimensions accounts=%+v models=%+v, want 3 accounts and 2 model-rate rows", s.CreditByAccount, s.CreditByModel)
	}
	// 行序按积分降序（0.5 倍率行合并后 credits=7 排在前面），按 Rate 取行更稳。
	byRate := map[string]CreditAgg{}
	for _, row := range s.CreditByModel {
		byRate[row.Rate] = row
	}
	if row := byRate["0.8"]; row.Key != "glm-5.2" || row.Credits != 6 || row.CreditTokens != 300 {
		t.Fatalf("rate=0.8 row = %+v, want credits=6 tokens=300", row)
	}
	merged := byRate["0.5"]
	if merged.Key != "glm-5.2" || merged.Credits != 7 || merged.CreditTokens != 700 || merged.Requests != 3 {
		t.Fatalf("rate=0.5 row = %+v, want credits=7 tokens=700 requests=3（cn:/cn//bare 三种写法合并）", merged)
	}
}

// 积分维度也按域拆行：同模型同倍率在 cn / global 是两笔不同的账，行上带域。
// 之前只按「模型 + 倍率」聚合，跨域会被合成一行、比例一起失真。
func TestCreditByModelSplitsAcrossRealms(t *testing.T) {
	r := New("")
	now := time.Now()
	r.Add(now, "cn", "u1", "glm-5.2", Delta{TotalTokens: 100, HasTotal: true, Credit: 1, HasCredit: true, ModelRate: "0.5"}, true)
	r.Add(now.Add(time.Hour), "global", "u2", "glm-5.2", Delta{TotalTokens: 200, HasTotal: true, Credit: 2, HasCredit: true, ModelRate: "0.5"}, true)

	s := r.Snapshot(24, nil)
	if len(s.CreditByModel) != 2 {
		t.Fatalf("credit_by_model = %+v, want 2 行（cn / global 各一行）", s.CreditByModel)
	}
	// 行序按积分降序：global 2 > cn 1，顺序也应稳定（不含 map 迭代随机性）。
	if s.CreditByModel[0].Realm != "global" || s.CreditByModel[1].Realm != "cn" {
		t.Fatalf("credit_by_model 行序 = %+v, want global 行在前", s.CreditByModel)
	}
	byRealm := map[string]CreditAgg{}
	for _, row := range s.CreditByModel {
		if row.Key != "glm-5.2" || row.Rate != "0.5" {
			t.Fatalf("credit_by_model 行 = %+v, want key=glm-5.2 rate=0.5", row)
		}
		byRealm[row.Realm] = row
	}
	if row := byRealm["cn"]; row.Credits != 1 || row.CreditTokens != 100 || row.Requests != 1 {
		t.Fatalf("cn 行 = %+v, want credits=1 tokens=100 requests=1", row)
	}
	if row := byRealm["global"]; row.Credits != 2 || row.CreditTokens != 200 || row.Requests != 1 {
		t.Fatalf("global 行 = %+v, want credits=2 tokens=200 requests=1", row)
	}
}

// TestCanonicalUsageModelSeparators 归并口径：冒号/斜杠/裸名统一成裸名；
// 非保留前缀与空模型名保持历史行为。
func TestCanonicalUsageModelSeparators(t *testing.T) {
	cases := map[string]string{
		"glm-5.2":            "glm-5.2",
		"cn:glm-5.2":         "glm-5.2",
		"cn/glm-5.2":         "glm-5.2",
		"global:gpt-5.6-sol": "gpt-5.6-sol",
		"global/gpt-5.6-sol": "gpt-5.6-sol",
		"  cn/glm-5.2  ":     "glm-5.2",
		"cn:":                "(unknown)",
		"cn/":                "(unknown)",
		"":                   "(unknown)",
		"foo:bar":            "foo:bar",
		"foo/bar":            "foo/bar",
		"CN/x":               "CN/x",
	}
	for in, want := range cases {
		if got := canonicalUsageModel(in); got != want {
			t.Errorf("canonicalUsageModel(%q) = %q, want %q", in, got, want)
		}
	}
}

// 旧桶缺倍率时由当前目录倍率回填，并与新桶同倍率记录合并；目录缺失时保留未知行。
func TestCreditLegacyRateFallback(t *testing.T) {
	r := New("")
	now := time.Now()
	r.Add(now, "cn", "u1", "glm-5.2", Delta{TotalTokens: 100, HasTotal: true, Credit: 1, HasCredit: true}, true)
	r.Add(now.Add(time.Hour), "cn", "u1", "glm-5.2", Delta{TotalTokens: 200, HasTotal: true, Credit: 2, HasCredit: true, ModelRate: "0.79"}, true)

	s := r.SnapshotWithRates(24, nil, func(realm, model string) string {
		if realm == "cn" && model == "glm-5.2" {
			return "0.79"
		}
		return ""
	})
	if len(s.CreditByModel) != 1 || s.CreditByModel[0].Rate != "0.79" ||
		s.CreditByModel[0].Credits != 3 || s.CreditByModel[0].CreditTokens != 300 {
		t.Fatalf("fallback model rows = %+v, want legacy merged into rate=0.79", s.CreditByModel)
	}
}

// Snapshot 全口径窗口过滤：窗口外的数据不进**任何**聚合（卡片/表格/时序），
// 切窗口数字随之变化；hours=0 全部历史。Buckets 为窗口内命中的桶数。
func TestSnapshotWindowFilter(t *testing.T) {
	r := New("")
	now := time.Now()
	r.Add(now.Add(-48*time.Hour), "cn", "u", "m", Delta{PromptTokens: 5, HasPromptTokens: true}, true) // 窗口(24h)外
	r.Add(now, "cn", "u", "m", Delta{PromptTokens: 3, HasPromptTokens: true}, true)                    // 窗口内
	s := r.Snapshot(24, nil)
	if s.Totals.Requests != 1 || s.Totals.PromptTokens != 3 {
		t.Fatalf("24h 窗口 totals = %d/%d, want 1/3（48h 前的数据应被过滤）", s.Totals.Requests, s.Totals.PromptTokens)
	}
	if len(s.Series) != 1 || s.Series[0].Scope != "hour" || s.Series[0].PromptTokens != 3 {
		t.Fatalf("series = %+v, want 仅窗口内 1 个小时点", s.Series)
	}
	if s.Buckets != 1 {
		t.Fatalf("buckets = %d, want 1（窗口内命中桶数）", s.Buckets)
	}

	all := r.Snapshot(0, nil)
	if all.Totals.Requests != 2 || all.Totals.PromptTokens != 8 {
		t.Fatalf("全部历史 totals = %d/%d, want 2/8", all.Totals.Requests, all.Totals.PromptTokens)
	}
	// since 是全库数据起点，不受窗口影响。
	if all.Since == "" || s.Since != all.Since {
		t.Fatalf("since 应为全库起点且不随窗口变化: all=%q windowed=%q", all.Since, s.Since)
	}
}

// 显式区间（「今天」/「自定义」）与滚动窗口走同一套全口径过滤；区间是闭区间
// （桶起点落在 [From, To] 内即命中），且 From/To 会回显给面板确认口径。
func TestSnapshotExplicitWindow(t *testing.T) {
	r := New("")
	base := time.Now().Truncate(time.Hour).Add(-5 * time.Hour)
	for i := 0; i < 6; i++ {
		r.Add(base.Add(time.Duration(i)*time.Hour), "cn", "u", "m",
			Delta{PromptTokens: 10, HasPromptTokens: true}, true)
	}
	// 只取中间两小时（base+2h、base+3h）。
	s := r.SnapshotWindow(Window{
		From: base.Add(2 * time.Hour),
		To:   base.Add(3 * time.Hour),
	}, nil, nil)
	if s.Totals.Requests != 2 || s.Totals.PromptTokens != 20 {
		t.Fatalf("显式区间 totals = %d/%d, want 2/20", s.Totals.Requests, s.Totals.PromptTokens)
	}
	if len(s.Series) != 2 || s.Buckets != 2 {
		t.Fatalf("显式区间 series/buckets = %d/%d, want 2/2", len(s.Series), s.Buckets)
	}
	if s.WindowFrom == "" || s.WindowTo == "" {
		t.Fatalf("显式区间应回显 window_from/window_to: %+v", s)
	}
	if _, err := time.Parse(time.RFC3339, s.WindowFrom); err != nil {
		t.Fatalf("window_from 不是 RFC3339: %q", s.WindowFrom)
	}

	// 只有 From（「今天」的形态）：从该点起到最新，全量命中。
	only := r.SnapshotWindow(Window{From: base.Add(4 * time.Hour)}, nil, nil)
	if only.Totals.Requests != 2 {
		t.Fatalf("仅 From 的 totals = %d, want 2", only.Totals.Requests)
	}
	if only.WindowFrom == "" || only.WindowTo != "" {
		t.Fatalf("仅 From 时 window_to 应为空: %+v", only)
	}

	// 空窗口（From/To 全零且 Hours<=0）= 全部历史，与 Snapshot(0) 等价。
	all := r.SnapshotWindow(Window{}, nil, nil)
	if all.Totals.Requests != 6 {
		t.Fatalf("全零窗口 totals = %d, want 6（全部历史）", all.Totals.Requests)
	}
	if all.WindowFrom != "" || all.WindowTo != "" {
		t.Fatalf("全部历史不应回显区间: %+v", all)
	}
}

// 同一模型跨 CN / Global 时 by_model_realm 拆成两行（各自带域与单价），
// by_model 仍是跨域合并口径：多域行不标域、不标单价，避免把单域价误导到合并行。
func TestSnapshotByModelRealmSplitsAcrossRealms(t *testing.T) {
	cheap := func(v float64) *float64 { return &v }
	tbl := pricing.NewTable(map[string]pricing.Price{
		"glm-5.3":        {Input: 8, Output: 28, CacheHit: cheap(2)},
		"global:glm-5.3": {Input: 10, Output: 30, CacheHit: cheap(3)},
	}, pricing.Meta{})

	r := New("")
	now := time.Now()
	r.Add(now, "cn", "u1", "glm-5.3", Delta{PromptTokens: 100, HasPromptTokens: true, TotalTokens: 100, HasTotal: true}, true)
	r.Add(now, "global", "u2", "glm-5.3", Delta{PromptTokens: 50, HasPromptTokens: true, TotalTokens: 50, HasTotal: true}, true)

	s := r.SnapshotWindowPricing(Window{Hours: 24}, nil, nil, tbl)
	if len(s.ByModelRealm) != 2 {
		t.Fatalf("by_model_realm = %+v, want 2 行（cn / global 各一行）", s.ByModelRealm)
	}
	byRealm := map[string]KeyedAgg{}
	for _, row := range s.ByModelRealm {
		if row.Key != "glm-5.3" {
			t.Fatalf("by_model_realm 行 key=%q, want 裸模型名 glm-5.3", row.Key)
		}
		byRealm[row.Realm] = row
	}
	cn, ok := byRealm["cn"]
	if !ok || cn.PromptTokens != 100 || !strings.Contains(cn.PriceNote, "入 8") {
		t.Fatalf("cn 行 = %+v, want 100 prompt + 「入 8」单价摘要", cn)
	}
	global, ok := byRealm["global"]
	if !ok || global.PromptTokens != 50 || !strings.Contains(global.PriceNote, "入 10") {
		t.Fatalf("global 行 = %+v, want 50 prompt + 「入 10」单价摘要", global)
	}

	// by_model 合并成一行；跨域时域与单价留空（分域明细看 by_model_realm）。
	if len(s.ByModel) != 1 {
		t.Fatalf("by_model = %+v, want 合并成 1 行", s.ByModel)
	}
	if row := s.ByModel[0]; row.Key != "glm-5.3" || row.TotalTokens != 150 || row.Realm != "" || row.PriceNote != "" {
		t.Fatalf("by_model 合并行 = %+v, want key=glm-5.3 total=150 且 realm/price_note 留空", row)
	}

	// JSON 契约：by_model_realm 是顶层独立数组（前端按行读 realm/price_note）。
	raw, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"by_model_realm":`) || strings.Contains(string(raw), `"by_model_realm":null`) {
		t.Fatalf("快照 JSON 缺 by_model_realm 数组: %s", raw)
	}
}

// 模型只出现在一个域时：by_model_realm 一行，by_model 也补上域与单价；
// 没有牌价表时单价留空但域照标（域来自桶，不依赖牌价）。
func TestSnapshotByModelRealmSingleRealm(t *testing.T) {
	cheap := func(v float64) *float64 { return &v }
	tbl := pricing.NewTable(map[string]pricing.Price{
		"glm-5.3": {Input: 8, Output: 28, CacheHit: cheap(2)},
	}, pricing.Meta{})

	r := New("")
	r.Add(time.Now(), "cn", "u1", "cn:glm-5.3", Delta{PromptTokens: 40, HasPromptTokens: true}, true)

	s := r.SnapshotWindowPricing(Window{Hours: 24}, nil, nil, tbl)
	if len(s.ByModelRealm) != 1 || s.ByModelRealm[0].Key != "glm-5.3" ||
		s.ByModelRealm[0].Realm != "cn" || s.ByModelRealm[0].PromptTokens != 40 {
		t.Fatalf("by_model_realm = %+v, want 单域 1 行 cn/glm-5.3/40", s.ByModelRealm)
	}
	if !strings.Contains(s.ByModelRealm[0].PriceNote, "入 8") {
		t.Fatalf("单域行应带单价摘要: %+v", s.ByModelRealm[0])
	}
	if len(s.ByModel) != 1 || s.ByModel[0].Realm != "cn" || !strings.Contains(s.ByModel[0].PriceNote, "入 8") {
		t.Fatalf("单域 by_model 行应补域与单价: %+v", s.ByModel)
	}

	noPrice := r.Snapshot(24, nil)
	if len(noPrice.ByModelRealm) != 1 || noPrice.ByModelRealm[0].Realm != "cn" || noPrice.ByModelRealm[0].PriceNote != "" {
		t.Fatalf("无牌价表时 by_model_realm = %+v, want 域在、单价留空", noPrice.ByModelRealm)
	}
}

// 旧文件里 "r":"" 的桶按 cn 归一：与 cn 桶合并到同一行，不额外裂出空域行；
// 桶格式与落盘内容都不动，只在查询期聚合归一。
func TestSnapshotByModelRealmNormalizesEmptyRealm(t *testing.T) {
	path := filepath.Join(t.TempDir(), "usage.json")
	hour := "h:" + time.Now().Format(hourLayout)
	raw, err := json.Marshal(file{
		Version: fileVersion,
		Saved:   time.Now().Format(time.RFC3339),
		Buckets: []bucket{
			{Scope: hour, Realm: "", UID: "u1", Model: "glm-5.2", Req: 1, PT: 7, TT: 7, CR: 1.5, CRN: 1, CRT: 7},
			{Scope: hour, Realm: "cn", UID: "u1", Model: "glm-5.2", Req: 1, PT: 3, TT: 3},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}

	s := New(path).Snapshot(24, nil)
	if len(s.ByModelRealm) != 1 ||
		s.ByModelRealm[0].Realm != "cn" || s.ByModelRealm[0].PromptTokens != 10 {
		t.Fatalf("by_model_realm = %+v, want 空域并入 cn 一行（10 prompt）", s.ByModelRealm)
	}
	if len(s.ByRealm) != 1 || s.ByRealm[0].Key != "cn" {
		t.Fatalf("by_realm = %+v, want 只留 cn 一行", s.ByRealm)
	}
	if len(s.ByModel) != 1 || s.ByModel[0].Realm != "cn" {
		t.Fatalf("by_model = %+v, want 一行且标 cn", s.ByModel)
	}
	if len(s.CreditByModel) != 1 || s.CreditByModel[0].Realm != "cn" || s.CreditByModel[0].Credits != 1.5 {
		t.Fatalf("credit_by_model = %+v, want 空域按 cn 归一行", s.CreditByModel)
	}
}

// 滚动窗口的上限仍是 60 天，且与显式区间互不干扰（From/To 优先）。
func TestWindowBounds(t *testing.T) {
	// From/To 优先于 Hours。
	from := time.Now().Add(-2 * time.Hour)
	gotFrom, gotTo := Window{Hours: 720, From: from}.bounds()
	if !gotFrom.Equal(from) || !gotTo.IsZero() {
		t.Fatalf("From 应优先于 Hours: from=%v to=%v", gotFrom, gotTo)
	}
	// 只有 Hours：起点 = 当前整点往回 Hours-1 小时。
	f, to := Window{Hours: 24}.bounds()
	want := time.Now().Truncate(time.Hour).Add(-23 * time.Hour)
	if !f.Equal(want) || !to.IsZero() {
		t.Fatalf("24h bounds = %v/%v, want %v/零值", f, to, want)
	}
	// Hours<=0 且无 From/To = 全部历史。
	if f, to := (Window{}).bounds(); !f.IsZero() || !to.IsZero() {
		t.Fatalf("空窗口 bounds = %v/%v, want 零值/零值", f, to)
	}
	// 上限 60 天。
	f60, _ := Window{Hours: 100000}.bounds()
	want60 := time.Now().Truncate(time.Hour).Add(-(24*60 - 1) * time.Hour)
	if !f60.Equal(want60) {
		t.Fatalf("超限 Hours 未被夹到 60 天: %v want %v", f60, want60)
	}
	// 导出的 Bounds 必须与内部 bounds 同口径（面板实测价接口复用）。
	if bf, bt := (Window{Hours: 24}).Bounds(); !bf.Equal(f) || !bt.Equal(to) {
		t.Fatalf("Bounds = %v/%v, want %v/%v", bf, bt, f, to)
	}
}

// 脏 scope（解析失败）不进任何口径，也不会让整次快照失败。
func TestBucketTimeRejectsGarbage(t *testing.T) {
	if _, ok := bucketTime("h:not-a-time"); ok {
		t.Fatal("脏小时 scope 应判定失败")
	}
	if _, ok := bucketTime("d:2026-13-45"); ok {
		t.Fatal("脏日 scope 应判定失败")
	}
	if ts, ok := bucketTime("h:2026-09-30T13"); !ok || ts.Hour() != 13 {
		t.Fatalf("合法小时 scope 解析失败: %v %v", ts, ok)
	}
	if ts, ok := bucketTime("d:2026-09-30"); !ok || ts.Day() != 30 {
		t.Fatalf("合法日 scope 解析失败: %v %v", ts, ok)
	}
}

// Stop 触发最终落盘（Start 后未到防抖间隔也要落）。
func TestLifecycleFlush(t *testing.T) {
	path := filepath.Join(t.TempDir(), "usage.json")
	r := New(path)
	r.Start()
	r.Add(time.Now(), "cn", "u", "m", Delta{PromptTokens: 9, HasPromptTokens: true}, true)
	r.Stop()
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("Stop 后应有落盘文件: %v", err)
	}
}

// TestCacheHitRateAccumulation（issue #92）：桶累计 hit/miss，credit_by_model
// 与 totals 输出命中率；无缓存观测的桶不参与（rate 零值省略）。
func TestCacheHitRateAccumulation(t *testing.T) {
	r := New(t.TempDir() + "/usage.json")
	base := time.Date(2026, 10, 1, 10, 0, 0, 0, time.Local)
	r.Add(base, "cn", "u1", "glm-5.3", Delta{
		PromptTokens: 1000, HasPromptTokens: true,
		Credit: 1, HasCredit: true, TotalTokens: 1005, HasTotal: true,
		HasCacheTokens: true, CacheHitTokens: 900, CacheMissTokens: 100,
	}, true)
	r.Add(base.Add(time.Minute), "cn", "u1", "glm-5.3", Delta{
		PromptTokens: 1000, HasPromptTokens: true,
		Credit: 2, HasCredit: true, TotalTokens: 1004, HasTotal: true,
		HasCacheTokens: true, CacheHitTokens: 100, CacheMissTokens: 900,
	}, true)
	snap := r.Snapshot(0, nil)
	if got := snap.CreditByModel[0].CacheHitRate; got != 50 {
		t.Fatalf("cache_hit_rate=%v want 50", got)
	}
	if snap.Totals.CacheHitRate != 50 {
		t.Fatalf("totals cache_hit_rate=%v want 50", snap.Totals.CacheHitRate)
	}
	if snap.CreditByModel[0].CacheHitTokens != 1000 || snap.CreditByModel[0].CacheMissTokens != 1000 {
		t.Fatalf("hit/miss 累计错误: %+v", snap.CreditByModel[0])
	}

	// 无缓存观测的桶：rate 零值。
	r2 := New(t.TempDir() + "/usage2.json")
	r2.Add(base, "cn", "u1", "m", Delta{PromptTokens: 10, HasPromptTokens: true, Credit: 1, HasCredit: true, TotalTokens: 12, HasTotal: true}, true)
	if got := r2.Snapshot(0, nil).CreditByModel[0].CacheHitRate; got != 0 {
		t.Fatalf("无缓存观测应 rate=0, got %v", got)
	}
}

// TestCacheTokensPersistRoundtrip：ch/cm 落盘 v4 并无损恢复。
func TestCacheTokensPersistRoundtrip(t *testing.T) {
	dir := t.TempDir()
	r := New(dir + "/usage.json")
	base := time.Date(2026, 10, 1, 10, 0, 0, 0, time.Local)
	r.Add(base, "cn", "u1", "m", Delta{
		Credit: 1, HasCredit: true, TotalTokens: 100, HasTotal: true,
		HasCacheTokens: true, CacheHitTokens: 75, CacheMissTokens: 25,
	}, true)
	r.Save()
	r2 := New(dir + "/usage.json")
	snap := r2.Snapshot(0, nil)
	if snap.CreditByModel[0].CacheHitRate != 75 {
		t.Fatalf("恢复后 cache_hit_rate=%v want 75", snap.CreditByModel[0].CacheHitRate)
	}
}

// 官方价折算：分段计价（命中/未命中/输出）、未定价模型只计 token 不计金额、
// 覆盖率按 token 口径、历史累计金额不受窗口影响。
func TestSnapshotPricing(t *testing.T) {
	cheap := func(v float64) *float64 { return &v }
	tbl := pricing.NewTable(map[string]pricing.Price{
		"glm-5.3": {Input: 8, Output: 28, CacheHit: cheap(2)},
	}, pricing.Meta{})

	r := New("")
	now := time.Now()
	// 1e6 prompt（命中 5e5 / 未命中 5e5）+ 1e5 输出 → 5e5×2 + 5e5×8 + 1e5×28 = 7.8 元
	r.Add(now, "cn", "u1", "glm-5.3", Delta{
		PromptTokens: 1_000_000, HasPromptTokens: true,
		CompletionTokens: 100_000, HasCompletion: true,
		CacheHitTokens: 500_000, CacheMissTokens: 500_000, HasCacheTokens: true,
	}, true)
	// 无牌价模型：只进 unpriced_tokens
	r.Add(now, "cn", "u1", "mystery-model", Delta{
		PromptTokens: 1000, HasPromptTokens: true,
		CompletionTokens: 1000, HasCompletion: true,
	}, true)
	// 100 天前（窗口外）的同模型桶：只影响「历史累计已省」
	r.Add(now.AddDate(0, 0, -100), "cn", "u1", "glm-5.3", Delta{
		PromptTokens: 1_000_000, HasPromptTokens: true,
	}, true)

	s := r.SnapshotWindowPricing(Window{Hours: 24}, nil, nil, tbl)
	if math.Abs(s.Totals.SavedYuan-7.8) > 1e-9 {
		t.Fatalf("saved_yuan=%v want 7.8", s.Totals.SavedYuan)
	}
	if s.Totals.PricedTokens != 1_100_000 || s.Totals.UnpricedTokens != 2000 {
		t.Fatalf("priced/unpriced=%d/%d want 1100000/2000", s.Totals.PricedTokens, s.Totals.UnpricedTokens)
	}
	if !s.Pricing.Enabled || s.Pricing.Source == "" {
		t.Fatalf("pricing meta 缺失: %+v", s.Pricing)
	}
	if s.Pricing.SavedYuan != s.Totals.SavedYuan {
		t.Fatalf("pricing.saved_yuan=%v totals=%v 应一致", s.Pricing.SavedYuan, s.Totals.SavedYuan)
	}
	// 窗口外那 1e6 prompt 按未命中价 8 元计入累计
	if math.Abs(s.Pricing.LifetimeSavedYuan-15.8) > 1e-9 {
		t.Fatalf("lifetime=%v want 15.8", s.Pricing.LifetimeSavedYuan)
	}
	wantCoverage := float64(1_100_000) / float64(1_102_000) * 100
	if math.Abs(s.Pricing.CoveragePct-wantCoverage) > 1e-9 {
		t.Fatalf("coverage=%v want %v", s.Pricing.CoveragePct, wantCoverage)
	}
	if len(s.Pricing.UnpricedModels) != 1 || s.Pricing.UnpricedModels[0] != "mystery-model" {
		t.Fatalf("unpriced_models=%v", s.Pricing.UnpricedModels)
	}
	// 按模型维度也要带金额
	found := false
	for _, row := range s.ByModel {
		if row.Key == "glm-5.3" {
			found = true
			if math.Abs(row.SavedYuan-7.8) > 1e-9 {
				t.Fatalf("by_model glm-5.3 saved_yuan=%v want 7.8", row.SavedYuan)
			}
			if row.PriceNote == "" {
				t.Fatal("已定价模型行应带单价摘要 price_note")
			}
		}
		if row.Key == "mystery-model" && row.PriceNote != "" {
			t.Fatalf("未定价模型不应有 price_note: %q", row.PriceNote)
		}
	}
	if !found {
		t.Fatal("by_model 缺 glm-5.3 行")
	}
	// 时序点也带金额（后续做图不用再查一次）
	var seriesSum float64
	for _, p := range s.Series {
		seriesSum += p.SavedYuan
	}
	if math.Abs(seriesSum-7.8) > 1e-9 {
		t.Fatalf("series saved 合计=%v want 7.8", seriesSum)
	}
}

// 没有牌价表时：金额全零、Pricing.Enabled=false（面板显示"未启用"，不是"省了 0 元"）。
func TestSnapshotPricingDisabled(t *testing.T) {
	r := New("")
	r.Add(time.Now(), "cn", "u1", "glm-5.3", Delta{PromptTokens: 1_000_000, HasPromptTokens: true}, true)
	s := r.SnapshotWindowPricing(Window{Hours: 24}, nil, nil, nil)
	if s.Totals.SavedYuan != 0 || s.Totals.PricedTokens != 0 || s.Totals.UnpricedTokens != 0 {
		t.Fatalf("无牌价表时金额应为零: %+v", s.Totals)
	}
	if s.Pricing.Enabled || s.Pricing.SavedYuan != 0 {
		t.Fatalf("无牌价表时 pricing 应 disabled: %+v", s.Pricing)
	}
	// 旧入口（SnapshotWindow）等价于不带牌价表
	if old := r.SnapshotWindow(Window{Hours: 24}, nil, nil); old.Pricing.Enabled {
		t.Fatal("SnapshotWindow 不应带牌价表")
	}
}

// 峰谷价在聚合层同样生效：同一模型工作日 10 点（高峰）与 13 点（午休）单价不同。
// 两个桶都显式按北京时间造，并取「最近一个工作日」，避免原来的
// time.Now().Truncate(24h)（UTC 零点）在非 +08 机器上漂成两个谷时还擦边通过。
func TestSnapshotPricingPeakHours(t *testing.T) {
	tbl := pricing.Seed()
	r := New("")
	zone := time.FixedZone("CST", 8*3600)
	day := time.Now().In(zone).AddDate(0, 0, -1)
	for day.Weekday() == time.Saturday || day.Weekday() == time.Sunday {
		day = day.AddDate(0, 0, -1)
	}
	// 桶分片键按 time.Local 的墙上时间格式化（Recorder.Add 的既定口径），
	// CI 跑在 UTC，所以先按北京时间造时刻、再转成 time.Local 再入账，
	// 否则 10:00 会被当成 UTC 10:00 解析回北京 18:00（两个桶都成谷时）。
	peak := time.Date(day.Year(), day.Month(), day.Day(), 10, 0, 0, 0, zone).In(time.Local)
	off := time.Date(day.Year(), day.Month(), day.Day(), 13, 0, 0, 0, zone).In(time.Local)
	r.Add(peak, "cn", "u1", "deepseek-v4-pro", Delta{PromptTokens: 1_000_000, HasPromptTokens: true}, true)
	r.Add(off, "cn", "u1", "deepseek-v4-pro", Delta{PromptTokens: 1_000_000, HasPromptTokens: true}, true)

	// 窗口放 7 天：最近工作日最多回退到 3 天前（周一的上一工作日是周五）。
	s := r.SnapshotWindowPricing(Window{Hours: 24 * 7}, nil, nil, tbl)
	// deepseek-v4-pro 高峰 9 元/百万、空闲 4.5 元/百万：9 + 4.5 = 13.5。
	// 峰谷没生效时会是 18（都按高峰）或 9（都按空闲）。
	if math.Abs(s.Totals.SavedYuan-13.5) > 1e-9 {
		t.Fatalf("峰谷计价未生效：saved=%v，want 13.5（峰 9 + 谷 4.5）", s.Totals.SavedYuan)
	}
	// 峰谷模型清单以 pricing 种子为准，这里不重复硬编码个数/名单。
	wantPeaks := pricing.Seed().Meta().PeakModels
	gotPeaks := s.Pricing.PeakModels
	if len(gotPeaks) != len(wantPeaks) {
		t.Fatalf("peak_models=%v want %v", gotPeaks, wantPeaks)
	}
	for i := range wantPeaks {
		if gotPeaks[i] != wantPeaks[i] {
			t.Fatalf("peak_models=%v want %v", gotPeaks, wantPeaks)
		}
	}
}

func TestKeyBucketsPersistAndRollupWithoutTouchingAccountBuckets(t *testing.T) {
	path := filepath.Join(t.TempDir(), "usage.json")
	now := time.Now()
	old := now.AddDate(0, 0, -100)

	r := New(path)
	r.Add(now, "cn", "uid1", "glm-5.2", Delta{TotalTokens: 100, HasTotal: true, KeyID: "k_alpha"}, true)
	r.Add(now, "cn", "uid1", "glm-5.2", Delta{TotalTokens: 50, HasTotal: true, KeyID: "k_beta"}, true)
	r.Add(old, "cn", "uid1", "glm-5.2", Delta{TotalTokens: 25, HasTotal: true, KeyID: "k_alpha"}, true)
	r.Save()

	// 验证落盘 JSON：Buckets 不被 key 拆分污染（同 hour/uid/model 仅 1 个账号桶），KeyBuckets 单独存在。
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var persisted file
	if err := json.Unmarshal(raw, &persisted); err != nil {
		t.Fatal(err)
	}
	if len(persisted.Buckets) != 2 { // now 1 个 + old 1 个
		t.Fatalf("account buckets=%d want 2 (must not split by key)", len(persisted.Buckets))
	}
	if len(persisted.KeyBuckets) != 3 { // k_alpha@now, k_beta@now, k_alpha@old
		t.Fatalf("key buckets=%d want 3", len(persisted.KeyBuckets))
	}

	r2 := New(path)
	r2.Rollup(now)
	snap := r2.Snapshot(0, map[string]string{"uid1": "alice"})
	if snap.Totals.TotalTokens != 175 {
		t.Fatalf("totals=%d want 175", snap.Totals.TotalTokens)
	}
	if len(snap.ByKey) != 2 || snap.ByKey[0].Key != "k_alpha" || snap.ByKey[0].TotalTokens != 125 {
		t.Fatalf("by_key=%+v", snap.ByKey)
	}
}

func TestFoldHoursOver72h(t *testing.T) {
	r := New("")
	now := time.Now().Truncate(time.Hour)
	for d := 0; d < 5; d++ {
		for h := 0; h < 2; h++ {
			ts := now.Add(-time.Duration(d*24+h) * time.Hour)
			r.Add(ts, "cn", "u1", "glm-5.2", Delta{PromptTokens: 10, HasPromptTokens: true, TotalTokens: 10, HasTotal: true}, true)
		}
	}

	raw := r.SnapshotWindowPricing(Window{Hours: 24 * 7, FoldHoursOver72h: false}, nil, nil, nil)
	if len(raw.Series) != 10 {
		t.Fatalf("raw series len=%d want 10", len(raw.Series))
	}
	folded := r.SnapshotWindowPricing(Window{Hours: 24 * 7, FoldHoursOver72h: true}, nil, nil, nil)
	for _, p := range folded.Series {
		if p.Scope != "day" {
			t.Fatalf("expected all daily points when FoldHoursOver72h=true, got %+v", p)
		}
	}
	var sumTok int64
	for _, p := range folded.Series {
		sumTok += p.TotalTokens
	}
	if sumTok != 100 {
		t.Fatalf("folded token sum=%d want 100", sumTok)
	}

	short := r.SnapshotWindowPricing(Window{Hours: 24, FoldHoursOver72h: true}, nil, nil, nil)
	for _, p := range short.Series {
		if p.Scope != "hour" {
			t.Fatalf("expected <=72h window to retain hourly points, got %+v", p)
		}
	}
	// Hours=72 是滚动窗口，from 按整点回推；整点后几分钟不能被误判成 >72h。
	now72 := time.Now().Truncate(time.Hour)
	from72 := now72.Add(-71 * time.Hour)
	if shouldFoldHoursToDays(from72, time.Time{}, map[string]*aggAcc{"x": {}}, nil, 72) {
		t.Fatal("72h rolling window must keep hourly points")
	}
	if !shouldFoldHoursToDays(from72, time.Time{}, map[string]*aggAcc{"x": {}}, nil, 73) {
		t.Fatal("73h rolling window must fold to daily points")
	}
}

// TestFlushFailureKeepsDirtyAndRetries 写失败后 dirty 不能丢，下一轮 Save 必须补上。
func TestFlushFailureKeepsDirtyAndRetries(t *testing.T) {
	base := t.TempDir()
	blocker := filepath.Join(base, "blocker")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(blocker, "usage.json")
	r := New(path)
	r.Add(time.Now(), "cn", "u1", "m", Delta{HasPromptTokens: true, PromptTokens: 1}, true)
	r.Save() // 父路径是普通文件，MkdirAll 失败；dirty 必须恢复
	if _, err := os.Stat(path); err == nil {
		t.Fatal("写失败路径不应出现文件")
	}
	if err := os.Remove(blocker); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(blocker, 0o755); err != nil {
		t.Fatal(err)
	}
	r.Save()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("重试后没有落盘: %v", err)
	}
	if !strings.Contains(string(raw), `"buckets"`) {
		t.Fatalf("落盘内容异常: %s", raw)
	}
}
