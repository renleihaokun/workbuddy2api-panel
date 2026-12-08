package panel

import (
	"encoding/json"
	"os"
	"os/exec"
	"strings"
	"testing"
)

// TestModelPriceFrontendWiring 模型价格页的静态契约：
// 主从容器、热力图/峰谷/现在条的关键 id 与函数必须在；旧的「实际积分价格」
// 卡片与 cp* 代码必须彻底消失（价格只有这一个入口）。
func TestModelPriceFrontendWiring(t *testing.T) {
	html, err := os.ReadFile("index.html")
	if err != nil {
		t.Fatal(err)
	}
	h := string(html)
	for _, must := range []string{
		`id="view-models"`, `id="mdSum"`, `id="mdList"`, `id="mdDetail"`,
		`id="mdDetailBody"`, `id="mdBack"`, `id="mdRange"`, `id="mdRealmTabs"`,
		`模型与价格`, `.mdv-split`, `.mdv-heat-cell`, `polyline.mdline`,
	} {
		if !strings.Contains(h, must) {
			t.Fatalf("index.html 缺 %q（模型与价格页）", must)
		}
	}
	for _, gone := range []string{`id="cpBody"`, `id="cpChart"`, `class="cp-tbl"`, `实际积分价格`} {
		if strings.Contains(h, gone) {
			t.Fatalf("index.html 仍残留旧价格卡片 %q（应已移到模型与价格页）", gone)
		}
	}
	js, err := os.ReadFile("app.js")
	if err != nil {
		t.Fatal(err)
	}
	j := string(js)
	for _, must := range []string{
		"function mdApply(", "function mdRenderList(", "function mdRenderDetail(",
		"function mdHeatHtml(", "function mdRenderChart(", "function mdLoadSeries(",
		"function mdNowHtml(", "function mdPriceTableHtml(", "credit_prices?",
	} {
		if !strings.Contains(j, must) {
			t.Fatalf("app.js 缺 %q", must)
		}
	}
	for _, gone := range []string{"function renderCreditPrice(", "function renderCpChart(", "function cpRateNote("} {
		if strings.Contains(j, gone) {
			t.Fatalf("app.js 仍残留旧价格实现 %q", gone)
		}
	}
}

// TestCSSModelPriceLayout 主从页的布局契约：桌面两栏 + 左列 sticky；
// 窄屏（≤1180）切成列表⇄详情，且手机样式表里真的有这条断点。
func TestCSSModelPriceLayout(t *testing.T) {
	html := panelReadIndex(t)
	split := panelCSSRule(t, html, ".mdv-split")
	if !strings.Contains(split, "grid-template-columns") {
		t.Fatalf(".mdv-split 不是两栏网格：%s", split)
	}
	listBox := panelCSSRule(t, html, ".mdv-list-box")
	if !strings.Contains(listBox, "position: sticky") || !strings.Contains(listBox, "--tbl-max-h") && !strings.Contains(listBox, "max-height") {
		t.Fatalf(".mdv-list-box 必须是 sticky + 有高度上限：%s", listBox)
	}
	mobile, err := os.ReadFile("mobile.css")
	if err != nil {
		t.Fatal(err)
	}
	m := string(mobile)
	for _, must := range []string{
		"@media (max-width: 1180px)",
		".mdv.mdv-open .mdv-list-box { display: none; }",
		".mdv.mdv-open .mdv-detail { display: block; }",
		".mdv-heat-cell",
	} {
		if !strings.Contains(m, must) {
			t.Fatalf("mobile.css 缺 %q（窄屏列表⇄详情切换）", must)
		}
	}
}

const modelPriceNodeScript = `const fs = require('fs');
const vm = require('vm');
const src = fs.readFileSync(process.argv[2], 'utf8');

function mkEl(id) {
  const set = new Set();
  return {
    id: id, innerHTML: '', textContent: '', title: '', value: '', className: '', hidden: false,
    dataset: {}, children: [], clientWidth: 0,
    classList: {
      add(c) { set.add(c); }, remove(c) { set.delete(c); },
      toggle(c, on) { if (on === undefined) on = !set.has(c); if (on) set.add(c); else set.delete(c); return on; },
      contains(c) { return set.has(c); }
    },
    querySelector() { return null; }, querySelectorAll() { return []; },
    addEventListener() {}, removeEventListener() {}, focus() {}, remove() {},
    setAttribute() {}, removeAttribute() {}, getAttribute() { return null; },
    appendChild() {}, contains() { return false; }
  };
}
const els = {};
const documentStub = {
  getElementById(id) { return els[id] || (els[id] = mkEl(id)); },
  querySelector() { return null; },
  querySelectorAll() { return []; },
  createElement() { return mkEl('created'); },
  addEventListener() {}, removeEventListener() {}, cookie: '',
  documentElement: mkEl('html'),
  body: mkEl('body'),
  head: mkEl('head')
};

function jsonRes(d) {
  return Promise.resolve({ ok: true, status: 200, json: () => Promise.resolve(d) });
}
function pending() { return new Promise(() => {}); }
// 可控的迟到响应：用来验证「缓存命中后，旧模型的在途请求不得覆盖当前曲线」。
const deferred = [];

const peak = { input: 68.57, cache: 1.371, output: 274.103, effective: 3.621, samples: 7282, share: 0.343, mode: '3p', confidence: 'high' };
const off = { input: 34.007, cache: 0.681, output: 136.097, effective: 1.744, samples: 14050, share: 0.657, mode: '3p', confidence: 'high' };
const mainRow = {
  model: 'deepseek-v4.1-flash', realm: 'cn', rate: '0.11', samples: 22035, requests: 22080,
  coverage_pct: 99.8, cache_samples: 21900, cache_hit_rate: 97.1, mode: '3p', confidence: 'high', r2: 0.997,
  input: 68.57, cache: 1.371, output: 274.4, effective: 2.403, price_samples: 22035,
  price_from: '2026-11-30T20:00:00+08:00', price_to: '2026-12-03T20:00:00+08:00',
  first_seen: '2026-11-26T17:00:00+08:00', last_seen: '2026-12-03T19:59:00+08:00',
  credits: 12108.41, tokens: 5038906757,
  levels: { detected: true, metric: 'output', ratio: 2.01, peak: 274.103, off: 136.097, fits: 96,
    from: '2026-11-19T20:00:00+08:00', to: '2026-12-03T20:00:00+08:00' },
  peak: peak, off_peak: off, mix: { peak: 3.58, off: 1.777 },
  now: { tier: 'off', dow: 3, hour: 19, input: 34.007, cache: 0.681, output: 136.097, effective: 1.744 },
  change: { effective: -2 },
  last_change: { at: '2026-11-30T00:00:00+08:00', pct: -50, metric: 'output' }
};

// 7×24 时段表：工作日 9–12、14–18 峰，其余与周末谷。
function mkProfile() {
  const cells = [];
  for (let d = 0; d < 7; d++) {
    for (let h = 0; h < 24; h++) {
      const isPeak = d <= 4 && ((h >= 9 && h <= 11) || (h >= 14 && h <= 17));
      cells.push({
        dow: d, hour: h, n: 100 + d * 10 + h,
        input: isPeak ? 68.57 : 34.007, cache: isPeak ? 1.371 : 0.681,
        output: isPeak ? 274.103 : 136.097, effective: isPeak ? 3.62 : 1.74,
        tier: isPeak ? 'peak' : 'off'
      });
    }
  }
  return cells;
}
const profile = mkProfile();
const detailRow = Object.assign({}, mainRow, { profile: profile });
// 明细接口若返回多行（缓存/网关合并），第一行是别的模型；选中模型必须按
// realm+model 精确取自己的行，不能盲取 models[0] 把 999 的假价写进来。
const otherDetailRow = Object.assign({}, mainRow, {
  model: 'wrong-model', output: 999, effective: 999, profile: mkProfile()
});

const series = [];
const t0 = Date.parse('2026-11-27T00:00:00+08:00');
for (let i = 0; i < 168; i++) {
  const d = new Date(t0 + i * 3600000);
  const raw = d.getFullYear() + '-' + String(d.getMonth() + 1).padStart(2, '0') + '-' + String(d.getDate()).padStart(2, '0') + 'T' + String(d.getHours()).padStart(2, '0');
  const isPeak = i % 24 >= 9 && i % 24 <= 11 || i % 24 >= 14 && i % 24 <= 17;
  series.push({ t: raw, ts: t0 + i * 3600000, scope: 'hour', model: 'deepseek-v4.1-flash', realm: 'cn',
    output: isPeak ? 274.1 : 136.1, input: isPeak ? 68.6 : 34.0, cache: isPeak ? 1.37 : 0.68,
    effective: isPeak ? 3.6 : 1.7, samples: 100, tier: isPeak ? 'peak' : 'off', mode: '3p' });
}

const priceList = {
  currency: 'credits', unit: 'per_1m_tokens', generated: '2026-12-03T19:24:00+08:00',
  tz: 'Asia/Shanghai', tz_offset: 28800, now_hour: 19, now_dow: 3,
  window_from: '2026-11-26T20:00:00+08:00', window_to: '2026-12-03T20:00:00+08:00',
  totals: { models: 4, priced: 3, split_models: 1, samples: 22087, requests: 22135, coverage_pct: 99.8, changes_7d: 1 },
  models: [mainRow,
    { model: 'glm-5.2', realm: 'cn', mode: 'none', confidence: 'none', samples: 0, requests: 3 },
    { model: 'legacy-model', realm: 'cn', mode: '1p', confidence: 'low', samples: 12, requests: 12, effective: 12.3 },
    { model: 'hy4free', realm: 'cn', mode: 'free', confidence: 'high', samples: 40, requests: 40, effective: 0, output: 0, credits: 0, tokens: 500 }],
  series: [], storage: { since: '2026-11-26T17', file_bytes: 53248 }
};
const catalog = {
  ok: true, cached: true, fetched_at: '2026-12-03T19:00:00+08:00', hidden_count: 2,
  models: [
    { id: 'cn:deepseek-v4.1-flash', realm: 'cn', model: 'deepseek-v4.1-flash', name: 'DeepSeek V4.1 Flash',
      vendor: 'DeepSeek', description: '快速版', credits: '0.11', supported_efforts: ['high', 'xhigh'],
      default_effort: 'high', supports_reasoning: true, supports_tool_call: true, supports_images: true,
      context_length: 1000000, max_output_tokens: 128000, tags: ['工具'] },
    { id: 'cn:glm-5.2', realm: 'cn', model: 'glm-5.2', name: 'GLM-5.2', vendor: 'Zhipu',
      credits: '0.79', promo_factor: 0.5, promo_credits: '0.50x', promo_label: '夜间折扣',
      supported_efforts: ['high', 'xhigh'], default_effort: 'high', supports_reasoning: true,
      context_length: 1000000, max_output_tokens: 131000 },
    { id: 'cn:<img src=x>', realm: 'cn', model: '<img src=x>', name: '<img src=x onerror=alert(1)>',
      supports_tool_call: true },
    // 目录里有、账本里完全没有的模型：详情必须写「没有价格样本」，不能停在加载态。
    { id: 'cn:no-ledger', realm: 'cn', model: 'no-ledger', name: 'No Ledger', credits: '0.5' },
    { id: 'cn:hy4free', realm: 'cn', model: 'hy4free', name: 'Hy4 Free', credits: '0' }
  ]
};
// 使用频率：glm 9 > no-ledger 5 > deepseek 2，用来验证默认按请求数排序。
const usage = {
  by_model_realm: [
    { key: 'glm-5.2', realm: 'cn', requests: 9 },
    { key: 'no-ledger', realm: 'cn', requests: 5 },
    { key: 'deepseek-v4.1-flash', realm: 'cn', requests: 2 }
  ],
  by_model: [
    { key: 'glm-5.2', requests: 9 },
    { key: 'no-ledger', requests: 5 },
    { key: 'deepseek-v4.1-flash', requests: 2 }
  ]
};

const sandbox = {
  console: console, JSON: JSON, Math: Math, Date: Date, Number: Number, String: String, Boolean: Boolean,
  Object: Object, Array: Array, Promise: Promise, Map: Map, Set: Set, RegExp: RegExp, Error: Error,
  TypeError: TypeError, isNaN: isNaN, parseInt: parseInt, parseFloat: parseFloat,
  encodeURIComponent: encodeURIComponent, decodeURIComponent: decodeURIComponent,
  URL: URL, URLSearchParams: URLSearchParams, Symbol: Symbol, Proxy: Proxy, Reflect: Reflect,
  setTimeout: setTimeout, clearTimeout: clearTimeout, setInterval: function () { return 0; }, clearInterval: function () {},
  addEventListener: function () {}, removeEventListener: function () {}, scrollTo: function () {},
  localStorage: { getItem: function () { return null; }, setItem: function () {}, removeItem: function () {} },
  matchMedia: function () { return { matches: false, addEventListener: function () {}, addListener: function () {} }; },
  document: documentStub,
  history: { pushState: function () {}, replaceState: function () {} },
  location: { hash: '' },
  navigator: { clipboard: { writeText: function () { return Promise.resolve(); } } },
  MutationObserver: function () { this.observe = function () {}; this.disconnect = function () {}; this.takeRecords = function () { return []; }; },
  fetch: function (url) {
    const u = String(url);
    if (u.indexOf('credit_prices?') >= 0 && u.indexOf('series=none') >= 0) return jsonRes(priceList);
    if (u.indexOf('credit_prices?') >= 0 && u.indexOf('legacy-model') >= 0) {
      // 不立刻返回：等 harness 手动 flush，模拟慢请求。
      return new Promise(function (resolve) {
        deferred.push(function () {
          resolve({ ok: true, status: 200, json: () => Promise.resolve({ models: [], series: [
            { t: '2026-12-01T10', ts: Date.parse('2026-12-01T10:00:00+08:00'), scope: 'hour',
              model: 'legacy-model', realm: 'cn', output: 12.3, effective: 12.3, samples: 5, tier: '' }] }) });
        });
      });
    }
    if (u.indexOf('credit_prices?') >= 0 && u.indexOf('deepseek-v4.1-flash') >= 0) return jsonRes({ models: [otherDetailRow, detailRow], series: series });
    if (u.indexOf('credit_prices?') >= 0) return jsonRes({ models: [], series: [] });
    return pending();
  }
};
sandbox.window = sandbox;
sandbox.globalThis = sandbox;
sandbox.__catalog = catalog;
sandbox.__price = priceList;
sandbox.__usage = usage;
sandbox.__flush = function () { const f = deferred.splice(0); f.forEach(function (fn) { fn(); }); };
vm.createContext(sandbox);
vm.runInContext(src, sandbox, { filename: 'app.js' });

const out = {};
const key = 'cn\u0000deepseek-v4.1-flash';
(async function () {
  try {
    vm.runInContext('mdApply(__catalog, "", {data: __price}, {}, {}, {}, {data: __usage})', sandbox);
    out.list = els.mdList.innerHTML;
    out.sum = els.mdSum.textContent;
    out.count = els.mdCount.textContent;
    out.foot = els.mdListFoot.textContent;
    out.tz = sandbox.mdTzOffsetLabel();
    // 默认按使用频率排序：glm(9) → no-ledger(5) → deepseek(2)。
    out.order = [...els.mdList.innerHTML.matchAll(/data-key="([^"]+)"/g)].map(m => m[1]);
    out.baseDefault = els.mdBase.value;
    out.baseChip = els.mdList.innerHTML.indexOf('基准 ×4.55') >= 0;
    out.selfChip = els.mdList.innerHTML.indexOf('基准 ×1</span>') >= 0;
    out.freeChip = els.mdList.innerHTML.indexOf('基准 免费') >= 0;
    // 切换基准到 glm 后，deepseek 的相对倍率应变成 0.11 / 0.50 = ×0.22。
    vm.runInContext('mdBaseKey = "cn" + String.fromCharCode(0) + "glm-5.2"; mdRenderAll(); mdRenderDetail(mdSelectedModel());', sandbox);
    out.switchedChip = els.mdList.innerHTML.indexOf('基准 ×0.22') >= 0;
    out.baseDetail = els.mdDetailBody.innerHTML;
    vm.runInContext('mdBaseKey = "cn" + String.fromCharCode(0) + "deepseek-v4.1-flash"; mdRenderAll();', sandbox);

    vm.runInContext('mdSelectKey(' + JSON.stringify(key) + ', true)', sandbox);
    out.openCls = els['view-models'].classList.contains('mdv-open');
    out.detail0 = els.mdDetailBody.innerHTML;
    await new Promise(function (r) { setTimeout(r, 60); });
    out.detail = els.mdDetailBody.innerHTML;
    out.detailPxModel = vm.runInContext('mdSelectedModel() && mdSelectedModel().px && mdSelectedModel().px.model', sandbox);
    out.chart = els.mdChart ? els.mdChart.innerHTML : '';
    out.chartNote = els.mdChartNote ? els.mdChartNote.textContent : '';
    out.seriesLoaded = vm.runInContext('!!(mdSeries && mdSeries.profile)', sandbox);
    out.seriesProfile = vm.runInContext('(mdSeries && mdSeries.profile) ? mdSeries.profile.length : 0', sandbox);
    out.heatInfo = sandbox.mdHeatInfoHtml(sandbox.mdSelectedModel(), 0, 9);
    out.todayRanges = sandbox.mdTodayRanges(sandbox.mdSelectedModel());

    // 切指标：缓存价，图表 aria-label 与数据点随之变化。
    vm.runInContext('mdMetric = "cache"; mdRenderChart(mdSelectedModel());', sandbox);
    out.chartCache = els.mdChart.innerHTML;
    vm.runInContext('mdMetric = "output"; mdRenderChart(mdSelectedModel());', sandbox);

    // 曲线粒度：窗口未知（全部历史 / 接口失败）按日，≤30 天按小时——否则会被 800 点上限截断。
    function seriesModeWith(from, to) {
      return vm.runInContext('(function(){var a=mdPrice.windowFrom,b=mdPrice.windowTo;' +
        'mdPrice.windowFrom=' + JSON.stringify(from) + ';mdPrice.windowTo=' + JSON.stringify(to) + ';' +
        'var v=mdSeriesMode();mdPrice.windowFrom=a;mdPrice.windowTo=b;return v;})()', sandbox);
    }
    out.modeUnknown = seriesModeWith('', '');
    out.mode7d = seriesModeWith('2026-11-26T20:00:00+08:00', '2026-12-03T20:00:00+08:00');
    out.mode40d = seriesModeWith('2026-10-25T20:00:00+08:00', '2026-12-03T20:00:00+08:00');

    // 倍率：上游原文带 x 后缀（"0.50x" / "0x"），不能渲染成 ×0.50x / ×0x
    out.ratePromo = sandbox.mdRatePart('0.50x');
    out.rateFree = sandbox.mdRatePart('0x');
    out.ratePlain = sandbox.mdRatePart('0.11');
    out.listRate = els.mdList.innerHTML.indexOf('×0.50x') < 0 && els.mdList.innerHTML.indexOf('×0.50') >= 0;

    // 缓存命中 + 迟到响应：mdSeries 不能切回旧模型（否则图表永久停在加载态）
    vm.runInContext('mdSelectKey("cn" + String.fromCharCode(0) + "legacy-model", true)', sandbox);
    await new Promise(function (r) { setTimeout(r, 20); });
    vm.runInContext('mdSelectKey(' + JSON.stringify(key) + ', true)', sandbox);
    await new Promise(function (r) { setTimeout(r, 20); });
    vm.runInContext('__flush()', sandbox);
    await new Promise(function (r) { setTimeout(r, 40); });
    out.staleKey = vm.runInContext('mdSeries && mdSeries.key', sandbox);
    out.staleChart = els.mdChart.innerHTML;

    // 跨午夜：周五 19:00 谷时（周末全谷），下一次切换是周一 09:00，不是「今天 09:00」
    const friPx = Object.assign({}, mainRow, {
      now: { tier: 'off', dow: 4, hour: 19, input: 34.007, cache: 0.681, output: 136.097, effective: 1.744 } });
    out.nextSwitch = sandbox.mdNextSwitchText(sandbox.mdSelectedModel(), friPx);

    // ref_hour=0 时不能显示成「undefined:00」
    out.refHour = sandbox.mdNowHtml({ model: 'x', realm: 'cn', px: {} }, {
      levels: { detected: true, metric: 'output', peak: 274 },
      now: { tier: 'off', dow: 3, hour: 1, fallback: 'hour', ref_hour: 0, output: 136, input: 34, cache: 0.7, effective: 1.7 } });

    // levels.metric=input：界面要说明按输入价聚类，百分比也按输入价算
    const inputMetric = Object.assign({}, mainRow, {
      levels: Object.assign({}, mainRow.levels, { metric: 'input', peak: 100, off: 40 }),
      peak: { input: 100, output: 274 },
      off_peak: { input: 40, output: 136 },
      now: { tier: 'off', dow: 3, hour: 19, input: 40, cache: 0.7, output: 136, effective: 1.7 } });
    out.inputMetricTable = sandbox.mdPriceTableHtml(inputMetric);
    out.inputMetricNow = sandbox.mdNowHtml({ model: 'x', realm: 'cn', px: inputMetric }, inputMetric);

    // 历史区间：窗口结束远早于生成时刻时，「现在」要明确说历史区间而不是硬套当前时段。
    function nowHtmlWithWindow(from, to, gen) {
      return vm.runInContext('(function(){var a=mdPrice.windowFrom,b=mdPrice.windowTo,c=mdPrice.generated;' +
        'mdPrice.windowFrom=' + JSON.stringify(from) + ';mdPrice.windowTo=' + JSON.stringify(to) +
        ';mdPrice.generated=' + JSON.stringify(gen) + ';' +
        'var v=mdNowHtml({model:"x",realm:"cn"}, __price.models[0]);mdPrice.windowFrom=a;mdPrice.windowTo=b;mdPrice.generated=c;return v;})()', sandbox);
    }
    out.nowStale = nowHtmlWithWindow('2026-10-01T00:00:00+08:00', '2026-11-01T00:00:00+08:00', '2026-12-04T10:00:00+08:00');

    // 目录里有、账本里没有：走势卡必须写「没有价格样本」，不能永久停在加载态
    vm.runInContext('mdApply(__catalog, "", {data: __price}, {}, {}, {})', sandbox);
    vm.runInContext('mdSelectKey("cn" + String.fromCharCode(0) + "no-ledger", true)', sandbox);
    await new Promise(function (r) { setTimeout(r, 30); });
    out.noLedgerChart = els.mdChart.innerHTML;
    out.noLedgerDetail = els.mdDetailBody.innerHTML;

    // 无样本模型
    vm.runInContext('mdSelectKey("cn" + String.fromCharCode(0) + "glm-5.2", true)', sandbox);
    out.detailNoSample = els.mdDetailBody.innerHTML;

    // 目录外模型（账本里还有价格，目录已下架）
    vm.runInContext('mdSelectKey("cn" + String.fromCharCode(0) + "legacy-model", true)', sandbox);
    out.detailPxOnly = els.mdDetailBody.innerHTML;

    // 免费模型
    vm.runInContext('mdSelectKey("cn" + String.fromCharCode(0) + "hy4free", true)', sandbox);
    out.detailFree = els.mdDetailBody.innerHTML;

    // 价格接口失败：目录仍可用，摘要如实写失败；详情不能把故障说成「没有样本」
    vm.runInContext('mdApply(__catalog, "", {error: "<b>boom</b>"}, {}, {}, {})', sandbox);
    out.errSum = els.mdSum.textContent;
    out.errList = els.mdList.innerHTML;
    vm.runInContext('mdSelectKey("cn" + String.fromCharCode(0) + "no-ledger", true)', sandbox);
    await new Promise(function (r) { setTimeout(r, 30); });
    out.errDetail = els.mdDetailBody.innerHTML;
    out.errChart = els.mdChart.innerHTML;

    out.splitMatch = sandbox.mdMatch({ id: 'cn:deepseek-v4.1-flash', px: mainRow }, { promo: 'split' });
    out.noneMatch = sandbox.mdMatch({ id: 'cn:glm-5.2' }, { promo: 'none' });
    out.pricedMatch = sandbox.mdMatch({ id: 'cn:glm-5.2' }, { promo: 'priced' });
    out.sortSpend = sandbox.mdSortList([{ model: 'a', px: { credits: 1 } }, { model: 'b', px: { credits: 9 } }, { model: 'c' }], { sort: 'spend' }).map(function (m) { return m.model; });
    out.sortPrice = sandbox.mdSortList([{ model: 'a', px: { output: 300 } }, { model: 'b', px: { output: 100 } }, { model: 'c' }], { sort: 'priceout' }).map(function (m) { return m.model; });
    out.ratio = sandbox.mdRatioText(2.01);
    out.priceFmt = sandbox.fmtPrice(136.097);
    out.escaped = els.mdList.innerHTML.indexOf('&lt;img') >= 0 && els.mdList.innerHTML.indexOf('<img src') < 0;

    // 频率回退：by_model_realm 存在但没有本域行时必须是 0，不能拿合并行
    // （realm 为空、含两个域）冒充本域请求数。
    vm.runInContext('mdUsage = { by_model_realm: [{ key: "deepseek-v4.1-flash", realm: "cn", requests: 7 }], by_model: [{ key: "deepseek-v4.1-flash", requests: 7 }] };', sandbox);
    out.crossRealmFreq = sandbox.mdFreqOf({ id: 'global:deepseek-v4.1-flash', realm: 'global', model: 'deepseek-v4.1-flash' });
    out.cnRealmFreq = sandbox.mdFreqOf({ id: 'cn:deepseek-v4.1-flash', realm: 'cn', model: 'deepseek-v4.1-flash' });

    // 目标域没有同名基准时回退到所选基准行，tooltip/详情要能说明实际用的是 CN 基准。
    const fb = sandbox.mdBaseInfo({ id: 'global:glm-5.3', realm: 'global', model: 'glm-5.3', credits: '0.50' });
    out.fallbackBaseRealm = fb.baseRealm;
    out.fallbackRatio = fb.ratio;

    // 上游 promo_credits 是外部数据：option 文本必须转义，不能把 </option><img> 拼进 innerHTML。
    vm.runInContext('mdAll = [{ id: "cn:evil", realm: "cn", model: "evil", credits: "1</option></select><img src=x onerror=window.__xssRate=1>" }]; mdBaseKey = ""; mdRenderBaseSelect();', sandbox);
    out.baseSelectEscaped = els.mdBase.innerHTML.indexOf('<img') < 0 && els.mdBase.innerHTML.indexOf('&lt;') >= 0;
    out.baseSelect = els.mdBase.innerHTML;
    const evilItem = sandbox.mdItemHtml({ id: 'cn:evil2', realm: 'cn</span><img src=x onerror=window.__xssItem=1>', model: 'evil2', credits: '0.1' });
    out.itemRealmEscaped = evilItem.indexOf('<img') < 0 && evilItem.indexOf('&lt;') >= 0;
    out.itemRealm = evilItem;

    // 等 stdout 真正写完再退出：stdout 是 Go 的管道，直接 process.exit() 有可能
    // 在刷新前退出（CI 实测过「退出码 0 + 空输出」，这里就成了 unexpected end of JSON）。
    const payload = JSON.stringify(out) + '\n';
    process.stdout.write(payload, function () { process.exit(0); });
  } catch (e) {
    process.stdout.write('HARNESS FAIL: ' + ((e && e.stack) || e) + '\n', function () { process.exit(1); });
  }
})();`

func TestModelPriceFrontendNode(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed; model price frontend test skipped")
	}
	f, err := os.CreateTemp(t.TempDir(), "model-price-*.cjs")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(modelPriceNodeScript); err != nil {
		t.Fatal(err)
	}
	f.Close()
	out, err := exec.Command(node, f.Name(), "app.js").CombinedOutput()
	if err != nil {
		t.Fatalf("model price frontend node test failed: %v\n%s", err, out)
	}
	var got map[string]any
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("node 输出不是 JSON: %v\n%s", err, out)
	}
	str := func(k string) string { s, _ := got[k].(string); return s }
	for _, k := range []string{"list", "detail", "chart", "detailNoSample", "detailPxOnly", "detailFree", "errList", "chartCache",
		"noLedgerChart", "noLedgerDetail", "errDetail", "refHour", "inputMetricNow", "staleChart"} {
		v := str(k)
		if strings.Contains(v, "NaN") || strings.Contains(v, "undefined") {
			t.Fatalf("%s 出现 NaN/undefined：%s", k, v)
		}
	}
	list := str("list")
	for _, want := range []string{"deepseek-v4.1-flash", "glm-5.2", "legacy-model", "谷 136.1", "峰 274.1", "×2.01", "无样本"} {
		if !strings.Contains(list, want) {
			t.Fatalf("列表缺 %q：%s", want, list)
		}
	}
	if !got["escaped"].(bool) {
		t.Fatalf("模型名未转义：%s", list)
	}
	sum := str("sum")
	for _, want := range []string{"4 个有价格", "1 个有峰谷", "账本自 2026-11-26"} {
		if !strings.Contains(sum, want) {
			t.Fatalf("摘要缺 %q：%s", want, sum)
		}
	}
	if got["openCls"] != true {
		t.Fatal("点模型后没有标记 mdv-open（窄屏列表⇄详情切换）")
	}
	detail := str("detail")
	for _, want := range []string{"现在 · 谷时", "输出价", "峰时 vs 谷时", "×2.01", "同一份 token 结构折算", "下次切换", "时段价差（星期 × 小时）"} {
		if !strings.Contains(detail, want) {
			t.Fatalf("详情缺 %q：%s", want, detail)
		}
	}
	if n := strings.Count(detail, "mdv-heat-cell"); n != 168 {
		t.Fatalf("热力图格子=%d，应为 168（7×24）", n)
	}
	if strings.Contains(detail, "峰时 token 占 34%") == false {
		t.Fatalf("详情缺峰时占比：%s", detail)
	}
	if got["seriesProfile"].(float64) != 168 {
		t.Fatalf("profile 格子=%v，应为 168", got["seriesProfile"])
	}
	chart := str("chart")
	for _, want := range []string{"<svg", "class=\"mdline\"", "lvl-peak", "lvl-off", "peakband", "调价 -50%"} {
		if !strings.Contains(chart, want) {
			t.Fatalf("走势图缺 %q：%s", want, chart)
		}
	}
	if note := str("chartNote"); !strings.Contains(note, "个点") || !strings.Contains(note, "按小时") {
		t.Fatalf("走势 note=%q", note)
	}
	if !strings.Contains(str("chartCache"), "缓存价") {
		t.Fatalf("切到缓存价后 aria-label 未更新：%s", str("chartCache"))
	}

	// 曲线粒度：未知窗口（全部历史）必须按日，否则会被单模型 800 点上限悄悄截断。
	if got["modeUnknown"] != "day" || got["mode7d"] != "hour" || got["mode40d"] != "day" {
		t.Fatalf("曲线粒度 all=%v 7d=%v 40d=%v（应为 day/hour/day）", got["modeUnknown"], got["mode7d"], got["mode40d"])
	}
	// 倍率原文带 x 后缀时不能渲染成 ×0.50x / ×0x。
	if got["ratePromo"] != "×0.50" || got["rateFree"] != "×0" || got["ratePlain"] != "×0.11" {
		t.Fatalf("倍率格式 promo=%v free=%v plain=%v", got["ratePromo"], got["rateFree"], got["ratePlain"])
	}
	if got["listRate"] != true {
		t.Fatalf("列表里的倍率格式不对（不应出现 ×0.50x）：%s", list)
	}
	// 明细接口回多行时，选中模型必须按 realm+model 取自己的 px，不能盲取 models[0]。
	if got["detailPxModel"] != "deepseek-v4.1-flash" {
		t.Fatalf("选中模型的 px 被错误行覆盖：%v（want deepseek-v4.1-flash）", got["detailPxModel"])
	}
	// 默认使用频率排序：glm(9) → no-ledger(5) → deepseek(2)。
	if order, _ := got["order"].([]any); len(order) < 3 ||
		order[0] != "cn|glm-5.2" || order[1] != "cn|no-ledger" || order[2] != "cn|deepseek-v4.1-flash" {
		t.Fatalf("默认使用频率排序=%v（want glm/no-ledger/deepseek）", got["order"])
	}
	if got["baseDefault"] != "cn|deepseek-v4.1-flash" {
		t.Fatalf("基准默认值=%v（want cn|deepseek-v4.1-flash）", got["baseDefault"])
	}
	if got["baseChip"] != true || got["selfChip"] != true || got["freeChip"] != true {
		t.Fatalf("相对基准 chip：glm4.55=%v self=%v free=%v", got["baseChip"], got["selfChip"], got["freeChip"])
	}
	if got["switchedChip"] != true {
		t.Fatalf("切基准到 glm 后 deepseek 应显示 基准 ×0.22：%v", got["switchedChip"])
	}
	if d := str("baseDetail"); !strings.Contains(d, "相对基准") || !strings.Contains(d, "实测") {
		t.Fatalf("详情缺少相对基准/实测口径：%s", d)
	}
	// 按域出现行缺失时不能把合并行算到别的域。
	if got["crossRealmFreq"] != float64(0) || got["cnRealmFreq"] != float64(7) {
		t.Fatalf("频率按域回退错误：global=%v cn=%v（want 0/7）", got["crossRealmFreq"], got["cnRealmFreq"])
	}
	// 目标域没有同名基准：回退到所选基准行，详情要能看出实际用了 CN 基准。
	if got["fallbackBaseRealm"] != "cn" {
		t.Fatalf("跨域基准回退 realm=%v（want cn）", got["fallbackBaseRealm"])
	}
	if ratio, _ := got["fallbackRatio"].(float64); ratio < 4.54 || ratio > 4.55 {
		t.Fatalf("跨域基准回退倍率=%v（want ≈4.545）", got["fallbackRatio"])
	}
	// 上游 promo_credits / realm 都是外部数据，进 innerHTML 前必须转义。
	if got["baseSelectEscaped"] != true {
		t.Fatalf("基准选择器 option 文本未转义：%s", str("baseSelect"))
	}
	if got["itemRealmEscaped"] != true {
		t.Fatalf("模型列表 realm 未转义：%s", str("itemRealm"))
	}
	// 缓存命中后，旧模型的迟到响应不得覆盖当前曲线。
	if k := str("staleKey"); !strings.HasSuffix(k, "deepseek-v4.1-flash") {
		t.Fatalf("迟到响应覆盖了当前曲线：mdSeries.key=%q", k)
	}
	if strings.Contains(str("staleChart"), "正在读取价格走势") {
		t.Fatalf("缓存命中 + 迟到响应把走势打回加载态：%s", str("staleChart"))
	}
	// 跨午夜：周五 19:00 谷时的下一次切换是周一 09:00。
	if s := str("nextSwitch"); !strings.Contains(s, "周一 09:00 转峰时") {
		t.Fatalf("跨午夜的下次切换=%q（应为「周一 09:00 转峰时」）", s)
	}
	// ref_hour=0 不能被 omitempty 吃成 undefined；兜底文案要写清参考的是哪个星期几点。
	if s := str("refHour"); !strings.Contains(s, "按最近 周四 00:00 估算") {
		t.Fatalf("ref_hour=0 的兜底文案=%q", s)
	}
	// 峰谷按输入价聚类时要写清楚，百分比也按输入价算。
	if s := str("inputMetricTable"); !strings.Contains(s, "按输入价聚类") {
		t.Fatalf("levels.metric=input 的表格说明=%q", s)
	}
	if s := str("inputMetricNow"); !strings.Contains(s, "比峰时低 60%") {
		t.Fatalf("levels.metric=input 的百分比=%q（应为 60%%，按 40/100 算）", s)
	}
	// 历史区间不硬套「现在」。
	if s := str("nowStale"); !strings.Contains(s, "历史区间") || strings.Contains(s, "比峰时低") {
		t.Fatalf("历史区间的「现在」=%q", s)
	}
	// 目录有、账本无：走势卡写「没有价格样本」，不是永久加载。
	if s := str("noLedgerChart"); !strings.Contains(s, "没有价格样本") || strings.Contains(s, "正在读取价格走势") {
		t.Fatalf("无账本模型的走势卡=%q", s)
	}
	if s := str("noLedgerDetail"); !strings.Contains(s, "没有带 usage.credit 的样本") {
		t.Fatalf("无账本模型的详情=%q", s)
	}
	// 价格接口失败时，详情要写「账本读取失败」，不能落进「没有样本」。
	if s := str("errDetail"); !strings.Contains(s, "价格账本读取失败") || strings.Contains(s, "没有带 usage.credit 的样本") {
		t.Fatalf("价格失败时的详情=%q", s)
	}
	if s := str("errChart"); !strings.Contains(s, "价格账本读取失败") || strings.Contains(s, "没有价格样本") {
		t.Fatalf("价格失败时的走势卡=%q", s)
	}
	if info := str("heatInfo"); !strings.Contains(info, "周一 09:00") || !strings.Contains(info, "峰时") || !strings.Contains(info, "输出 274") {
		t.Fatalf("格子读出条=%q", info)
	}
	if r := str("todayRanges"); !strings.Contains(r, "今天峰时 09–12、14–18") {
		t.Fatalf("今天时段摘要=%q", r)
	}
	if d := str("detailNoSample"); !strings.Contains(d, "没有带 usage.credit 的样本") {
		t.Fatalf("无样本模型详情=%s", d)
	}
	if d := str("detailPxOnly"); !strings.Contains(d, "目录外") {
		t.Fatalf("目录外模型详情=%s", d)
	}
	if d := str("detailFree"); !strings.Contains(d, "实测免费") || !strings.Contains(d, "0 积分") {
		t.Fatalf("免费模型详情=%s（应显示 0 积分而不是 —）", d)
	}
	if s := str("errSum"); !strings.Contains(s, "价格读取失败") {
		t.Fatalf("价格失败摘要=%q", s)
	}
	if !strings.Contains(str("errList"), "deepseek-v4.1-flash") {
		t.Fatalf("价格失败时目录应仍可用：%s", str("errList"))
	}
	if got["splitMatch"] != true || got["noneMatch"] != true || got["pricedMatch"] != false {
		t.Fatalf("价格筛选 split=%v none=%v priced=%v", got["splitMatch"], got["noneMatch"], got["pricedMatch"])
	}
	if spend, _ := got["sortSpend"].([]any); len(spend) != 3 || spend[0] != "b" || spend[2] != "c" {
		t.Fatalf("按扣费排序=%v（缺价格的应排最后）", got["sortSpend"])
	}
	if pr, _ := got["sortPrice"].([]any); len(pr) != 3 || pr[0] != "b" || pr[2] != "c" {
		t.Fatalf("按输出价排序=%v（缺价格的应排最后）", got["sortPrice"])
	}
	if got["ratio"] != "2.01" {
		t.Fatalf("ratio=%v", got["ratio"])
	}
	if got["tz"] != "UTC+08:00" {
		t.Fatalf("tz=%v", got["tz"])
	}
	if got["priceFmt"] != "136.1" {
		t.Fatalf("fmtPrice(136.097)=%v，应为 136.1", got["priceFmt"])
	}
}
