package panel

import (
	"encoding/json"
	"os"
	"os/exec"
	"strings"
	"testing"
)

func TestCreditPriceFrontendWiring(t *testing.T) {
	html, err := os.ReadFile("index.html")
	if err != nil {
		t.Fatal(err)
	}
	for _, must := range []string{
		`id="cpStats"`, `id="cpChart"`, `id="cpBody"`, `id="cpModel"`,
		`id="cpMetric"`, `id="cpFoot"`, `id="cpNote"`, `实际积分价格`,
	} {
		if !strings.Contains(string(html), must) {
			t.Fatalf("index.html 缺 %q（实际积分价格卡片）", must)
		}
	}
	js, err := os.ReadFile("app.js")
	if err != nil {
		t.Fatal(err)
	}
	for _, must := range []string{
		"function renderCreditPrice(", "function renderCpChart(", "function fmtPrice(",
		"function cpRateNote(", "credit_prices?", "function cpChangeHtml(",
	} {
		if !strings.Contains(string(js), must) {
			t.Fatalf("app.js 缺 %q", must)
		}
	}
	css, err := os.ReadFile("index.html")
	if err != nil {
		t.Fatal(err)
	}
	for _, must := range []string{".cp-tbl", ".cp-change", "polyline.cpline"} {
		if !strings.Contains(string(css), must) {
			t.Fatalf("index.html 缺样式 %q", must)
		}
	}
}

const creditPriceNodeScript = `const fs = require('fs');
const vm = require('vm');
const src = fs.readFileSync(process.argv[2], 'utf8');
function between(a, b) {
  const i = src.indexOf(a);
  const j = src.indexOf(b, i + 1);
  if (i < 0 || j < 0) throw new Error('slice not found: ' + a + ' -> ' + b);
  return src.slice(i, j);
}
const code =
  between('function esc(', 'function ago(') +
  between('function fmtTok(', 'function fmtMs(') +
  between('function trimFixed(', 'function fmtMoney(') +
  between('function parseAPITime(', 'function fmtLocalDateTime(') +
  between('function usKpi(', 'const SAVE_ROWS') +
  between('function cpKeyOf(', '/* renderUsageChart') +
  between('function cpRateNote(', 'let modelsInFlight');
const els = {};
const $ = id => (els[id] || (els[id] = {
  innerHTML: '', textContent: '', value: '', title: '',
  onclick: null, onchange: null,
  addEventListener: () => {},
}));
const ctx = {
  Date, Number, String, Math, RegExp, isNaN, Set, console, $,
  trangeLabel: () => '近 3 天',
  trangeQuery: () => ({ toString: () => '' }),
  api: async () => ({}),
  chartWidth: () => 1200,
  niceStep: m => (m > 0 ? m / 4 : 1),
  fmtAxisTimeLabel: () => '12-01',
  parsePointTime: p => Date.parse(p.t),
};
vm.createContext(ctx);
vm.runInContext('let cpData=null, cpSelKey="", cpMetric="output", cpSort="samples", cpByKey={};\n' +
  'function mdSplitId(id){const p=String(id||"").split("/");return {realm:p[0]||"cn",bare:p[1]||p[0]||""};}\n' + code, ctx);
const out = {};
const run = (key, fn) => { try { fn(); out[key] = true; } catch (e) { out[key] = String((e && e.stack) || e); } };
const model = {
  model: '<img src=x onerror=alert(1)>', realm: 'cn', rate: '0.11',
  samples: 100, requests: 120, coverage_pct: 83.3, cache_hit_rate: 98,
  mode: '3p', confidence: 'high', input: 68.6, cache: 1.4, output: 274.5,
  effective: 1.84, price_samples: 80, r2: 0.99,
  change: { output: 12.3, input: null, cache: null, effective: -2 },
  last_change: { at: '2026-11-30T00:00:00+08:00', pct: -50, metric: 'output' },
};
const low = {
  model: 'low-model', realm: 'cn', rate: '0.2', samples: 3, requests: 3,
  coverage_pct: 100, mode: '1p', confidence: 'low', effective: 12.3,
  change: null, last_change: null,
};
run('mainOk', () => ctx.renderCreditPrice({
  currency: 'credits', unit: 'per_1m_tokens',
  totals: { models: 2, priced: 2, samples: 103, requests: 123, coverage_pct: 83.7, changes_7d: 1 },
  models: [model, low], series: [], series_truncated: 3,
  storage: { since: '2026-11-26T10', file_bytes: 1024 },
}));
out.body = els.cpBody.innerHTML;
out.stats = els.cpStats.innerHTML;
out.chart = els.cpChart.innerHTML;
out.note = els.cpNote.textContent;
out.foot = els.cpFoot.textContent;
run('chartOk', () => ctx.renderCreditPrice({
  totals: { models: 1, priced: 1, samples: 100, requests: 120, coverage_pct: 83.3, changes_7d: 1 },
  models: [model],
  series: [
    { t: '2026-11-29', scope: 'day', model: model.model, realm: 'cn', output: 200, effective: 2, samples: 30 },
    { t: '2026-11-30', scope: 'day', model: model.model, realm: 'cn', output: 240, effective: 2.2, samples: 30 },
    { t: '2026-12-01', scope: 'day', model: model.model, realm: 'cn', output: 274.5, effective: 2.4, samples: 40 },
  ],
  storage: {},
}));
out.chartSvg = els.cpChart.innerHTML;
out.chartNote = els.cpChartNote.textContent;
vm.runInContext('cpMetric="cache"', ctx);
run('metricTruncOk', () => ctx.renderCreditPrice({
  totals: { models: 1, priced: 1, samples: 100, requests: 120, coverage_pct: 83.3, changes_7d: 1 },
  models: [model],
  series: [{ t: '2026-11-30', scope: 'day', model: model.model, realm: 'cn', output: 274, effective: 2.4, samples: 30 }],
  series_truncated: 3, storage: {},
}));
out.chartMetricTrunc = els.cpChart.innerHTML;
vm.runInContext('cpMetric="output"', ctx);
run('dirtyOk', () => ctx.renderCreditPrice({ models: [null, model], totals: null, series: null }));
out.dirtyBody = els.cpBody.innerHTML;
run('errorOk', () => ctx.renderCreditPrice({ __error: '<b>boom</b>' }));
out.errorChart = els.cpChart.innerHTML;
out.errorBody = els.cpBody.innerHTML;
out.prices = [ctx.fmtPrice(null), ctx.fmtPrice(0), ctx.fmtPrice(0.5), ctx.fmtPrice(68.6), ctx.fmtPrice(274.5), ctx.fmtPrice(1200)];
out.metric = ctx.cpMetricLabel('cache');
out.freeTag = ctx.cpConfidenceTag('low', 'free');
out.oneTag = ctx.cpConfidenceTag('low', '1p');
vm.runInContext('cpByKey = {"cn\\u0000deepseek": {effective:2.6,output:274,input:68,cache:1.3,samples:100,confidence:"high"}};', ctx);
out.rateNote = ctx.cpRateNote({ id: 'cn/deepseek' });
out.rateMiss = ctx.cpRateNote({ id: 'cn/unknown' });
out.rateXSS = ctx.cpRateNote({ id: 'cn/deepseek"><img>' });
process.stdout.write(JSON.stringify(out));`

func TestCreditPriceFrontendNode(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed; credit price frontend test skipped")
	}
	f, err := os.CreateTemp(t.TempDir(), "credit-price-*.cjs")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(creditPriceNodeScript); err != nil {
		t.Fatal(err)
	}
	f.Close()
	out, err := exec.Command(node, f.Name(), "app.js").CombinedOutput()
	if err != nil {
		t.Fatalf("credit price frontend node test failed: %v\n%s", err, out)
	}
	var got map[string]any
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("node 输出不是 JSON: %v\n%s", err, out)
	}
	if got["mainOk"] != true || got["dirtyOk"] != true || got["errorOk"] != true ||
		got["chartOk"] != true || got["metricTruncOk"] != true {
		t.Fatalf("渲染抛异常: %+v", got)
	}
	body, _ := got["body"].(string)
	if strings.Contains(body, "<img") || !strings.Contains(body, "&lt;img") {
		t.Fatalf("模型名未转义: %s", body)
	}
	if strings.Contains(body, "NaN") || strings.Contains(body, "undefined") {
		t.Fatalf("表格出现 NaN/undefined: %s", body)
	}
	if !strings.Contains(body, "仅有效价") {
		t.Fatalf("低样本行没有标注仅有效价: %s", body)
	}
	if !strings.Contains(body, "有效价环比 -2%") || strings.Contains(body, "较上期 +12.3%") {
		t.Fatalf("环比应优先用有效价而不是输出价: %s", body)
	}
	if !strings.Contains(got["freeTag"].(string), "免费") {
		t.Fatalf("免费标签=%v", got["freeTag"])
	}
	if !strings.Contains(got["oneTag"].(string), "低") {
		t.Fatalf("1p 置信度标签=%v", got["oneTag"])
	}
	if !strings.Contains(got["rateNote"].(string), "实测 出 274") {
		t.Fatalf("模型页实测价=%v", got["rateNote"])
	}
	if got["rateMiss"] != "" || got["rateXSS"] != "" {
		t.Fatalf("未命中/注入模型名不应生成实测价: %v / %v", got["rateMiss"], got["rateXSS"])
	}
	if !strings.Contains(got["stats"].(string), "观测模型") {
		t.Fatalf("KPI 缺观测模型: %s", got["stats"])
	}
	if !strings.Contains(got["note"].(string), "账本自") || !strings.Contains(got["note"].(string), "曲线截断") {
		t.Fatalf("口径行缺账本起点/截断提示: %v", got["note"])
	}
	if !strings.Contains(got["chart"].(string), "曲线只返回") {
		t.Fatalf("截断态文案缺失: %v", got["chart"])
	}
	if strings.Contains(got["errorChart"].(string), "<b>") {
		t.Fatalf("错误信息未转义: %s", got["errorChart"])
	}
	if strings.Contains(got["errorBody"].(string), "<b>") {
		t.Fatalf("错误表格未转义: %s", got["errorBody"])
	}
	if got["metric"] != "缓存价" {
		t.Fatalf("cpMetricLabel(cache)=%v", got["metric"])
	}
	svg, _ := got["chartSvg"].(string)
	if !strings.Contains(svg, "<svg") || !strings.Contains(svg, "polyline class=\"cpline\"") {
		t.Fatalf("价格曲线未渲染: %s", svg)
	}
	if strings.Contains(svg, "NaN") {
		t.Fatalf("曲线出现 NaN: %s", svg)
	}
	if !strings.Contains(svg, "cpmark") || !strings.Contains(svg, "调价 -50%") {
		t.Fatalf("调价标记未渲染: %s", svg)
	}
	if !strings.Contains(got["chartNote"].(string), "个点") {
		t.Fatalf("曲线 note=%v", got["chartNote"])
	}
	if metricChart, _ := got["chartMetricTrunc"].(string); !strings.Contains(metricChart, "没有「缓存价」") ||
		strings.Contains(metricChart, "曲线只返回") {
		t.Fatalf("模型在 series 内但缺指标时不应归因截断: %s", metricChart)
	}
	prices, _ := got["prices"].([]any)
	want := []string{"—", "0", "0.5", "68.6", "274.5", "1.2k"}
	if len(prices) != len(want) {
		t.Fatalf("prices=%v", prices)
	}
	for i := range want {
		if prices[i] != want[i] {
			t.Fatalf("fmtPrice[%d]=%v, want %s", i, prices[i], want[i])
		}
	}
}
