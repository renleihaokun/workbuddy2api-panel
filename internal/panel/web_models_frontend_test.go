package panel

import (
	"encoding/json"
	"os"
	"os/exec"
	"strings"
	"testing"
)

const webModelsNodeScript = `const fs = require('fs');
const vm = require('vm');
let src = fs.readFileSync(process.argv[2], 'utf8');
// 剥离 ES module 顶层 import，并在沙箱注入最小工具桩，直接单测 web/assets/js/app.js 真实实现。
src = src.replace(/^import\s+[\s\S]*?from\s+['"][^'"]+['"];\s*$/gm, '');

function mkEl(id) {
  const set = new Set();
  const listeners = {};
  const el = {
    id, innerHTML: '', textContent: '', title: '', value: '', className: '', hidden: false,
    checked: false, dataset: {}, children: [], clientWidth: 680, isConnected: true, focused: 0,
    classList: {
      add(...cs) { cs.forEach(c => set.add(c)); },
      remove(...cs) { cs.forEach(c => set.delete(c)); },
      toggle(c, on) { if (on === undefined) on = !set.has(c); if (on) set.add(c); else set.delete(c); return on; },
      contains(c) { return set.has(c); }
    },
    querySelector() { return null; }, querySelectorAll() { return []; },
    addEventListener(type, fn) { (listeners[type] || (listeners[type] = [])).push(fn); },
    removeEventListener(type, fn) { if (listeners[type]) listeners[type] = listeners[type].filter(x => x !== fn); },
    _emit(type, ev) { (listeners[type] || []).slice().forEach(fn => fn(ev)); },
    focus() { el.focused++; documentStub.activeElement = el; }, remove() {},
    setAttribute() {}, removeAttribute() {}, getAttribute() { return null; },
    appendChild() {}, contains() { return false; },
    getBoundingClientRect() { return { width: 100, height: 24 }; }
  };
  return el;
}
const els = {};
const documentStub = {
  getElementById(id) { return els[id] || (els[id] = mkEl(id)); },
  querySelector(sel) {
    if (sel === '.app-shell') return els.__shell || (els.__shell = mkEl('shell'));
    return null;
  },
  querySelectorAll() { return []; },
  createElement() { return mkEl('created'); },
  addEventListener() {}, removeEventListener() {}, cookie: '',
  documentElement: mkEl('html'),
  body: mkEl('body'),
  head: mkEl('head'),
  activeElement: null,
};

const esc = s => String(s == null ? '' : s)
  .replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;');
const trimFixed = v => String(v).includes('.') ? String(v).replace(/0+$/, '').replace(/\.$/, '') : String(v);
const fmtPrice = v => {
  const n = Number(v);
  if (!Number.isFinite(n)) return '—';
  if (n >= 100) return trimFixed(n.toFixed(1));
  if (n >= 10) return trimFixed(n.toFixed(2));
  return trimFixed(n.toFixed(2));
};
const fmtTok = v => {
  const n = Number(v);
  if (!Number.isFinite(n)) return '—';
  if (n >= 1e3) return trimFixed((n / 1e3).toFixed(1)) + 'k';
  return String(n);
};

const toastCalls = [];
const sandbox = {
  console, JSON, Math, Date, Number, String, Boolean, Object, Array, Promise, Map, Set, RegExp, Error, TypeError,
  isNaN, parseInt, parseFloat, encodeURIComponent, decodeURIComponent, URL, URLSearchParams, Symbol, Proxy, Reflect,
  setTimeout: () => 0, clearTimeout: () => {}, setInterval: () => 0, clearInterval: () => {},
  addEventListener() {}, removeEventListener() {}, scrollTo() {}, dispatchEvent() {},
  localStorage: { getItem: () => null, setItem() {}, removeItem() {} },
  matchMedia: () => ({ matches: false, addEventListener() {}, addListener() {} }),
  document: documentStub,
  history: { pushState() {}, replaceState() {} },
  location: { hash: '' },
  navigator: { clipboard: { writeText: () => Promise.resolve() } },
  MutationObserver: function () { this.observe = () => {}; this.disconnect = () => {}; this.takeRecords = () => []; },
  CustomEvent: function (t, o) { this.type = t; this.detail = o && o.detail; },
  fetch: () => Promise.resolve({ ok: true, status: 200, json: () => Promise.resolve({ models: [], series: [] }) }),
  // core/module stubs
  WORKSPACES: { overview: { default: 'overview', subviews: ['overview'], title: '总览' } },
  VIEW_WORKSPACE: { overview: 'overview', models: 'observability' },
  canonicalSubview: s => s || 'overview',
  parseRoute: () => ({ workspace: 'overview', subview: 'overview' }),
  routeHash: () => '#overview',
  $: id => documentStub.getElementById(id),
  esc, shortErr: s => String(s || ''), setBusy: () => () => {}, delayMs: () => Promise.resolve(), pollUntilIdle: () => Promise.resolve(),
  realmLabel: r => r === 'global' ? 'Global' : 'CN',
  ago: () => '1 分钟前', shortUid: s => String(s || ''), dur: s => s + '秒',
  parseAPITime: v => { const t = Date.parse(String(v || '')); return Number.isFinite(t) ? t : 0; },
  fmtLocalDateTime: () => '2026-12-24 12:00', fmtStampShort: () => '12-24 12:00',
  trimFixed, fmtTok, fmtInt: v => String(v || 0), fmtMs: v => v + 'ms', fmtRate: v => String(v),
  fmtCredit: v => String(v), fmtCreditCompact: v => String(v), fmtCreditRatio: v => String(v),
  fmtPrice, fmtPctSigned: v => (v >= 0 ? '+' : '') + v + '%', fmtModelRate: v => String(v),
  fmtMoney: v => String(v), fmtCoverage: v => String(v), fmtShare: v => String(v), fmtShareValue: v => String(v),
  toast(msg, cls) { toastCalls.push({ msg, cls }); }, stateBlock: () => '',
  ACCOUNTS_PAGE: { title: '账号', subviews: { pool: '账号池', packages: '积分构成', tasks: '任务中心' } },
  OBSERVABILITY_PAGE: { title: '观测', subviews: { usage: '用量', channel: '通道健康', models: '模型与价格', logs: '运行日志' } },
  SYSTEM_PAGE: { title: '系统', subviews: { keys: 'API 密钥', config: '配置', security: '安全' } },
  workspaceEyebrow: () => '',
  createAPI: () => (path, opts) => {
    if (path === 'models/availability/clear' && opts && opts.method === 'POST') {
      return Promise.resolve({ ok: true, ledger_cleared: true, locks_cleared: 1, availability: {} });
    }
    return Promise.resolve({ models: [], series: [] });
  },
};
sandbox.window = sandbox;
sandbox.globalThis = sandbox;
vm.createContext(sandbox);
vm.runInContext(src, sandbox, { filename: 'web-app.js' });

const catalog = {
  ok: true, cached: true, fetched_at: '2026-12-24T12:45:00+08:00', hidden_count: 1,
  availability: {
    'cn:deepseek-v4.1-flash': { state: 'ok', source: 'ledger', success_count: 969 },
    'global:deepseek-v4.1-flash': { state: 'ok', source: 'ledger', success_count: 8200 },
    'global:kimi-k3': { state: 'ok', source: 'ledger', success_count: 2300 },
    'global:gpt-6.1-terra': { state: 'denied', source: 'ledger', reason: '11158 model not allowed for account type', denied_count: 3 },
    'global:auto-chat': { state: 'missing', source: 'ledger', reason: '11102 service info not found', missing_count: 1 },
  },
  models: [
    { id: 'cn/deepseek-v4.1-flash', realm: 'cn', model: 'deepseek-v4.1-flash', vendor: 'f', credits: '0.11', context_length: 1000000, max_output_tokens: 128000 },
    { id: 'global/deepseek-v4.1-flash', realm: 'global', model: 'deepseek-v4.1-flash', vendor: 'f', credits: '0', promo_factor: 0, promo_credits: '0', promo_label: '限时免费' },
    { id: 'global/kimi-k3', realm: 'global', model: 'kimi-k3', vendor: 'f', context_length: 1000000, max_output_tokens: 128000 },
    { id: 'global/gpt-6.1-terra', realm: 'global', model: 'gpt-6.1-terra', vendor: 'f', credits: '0.54' },
    { id: 'global/auto-chat', realm: 'global', model: 'auto-chat', vendor: 'f' },
    { id: 'global/gemini-3.8-flash', realm: 'global', model: 'gemini-3.8-flash', vendor: 'f', credits: '0.95' },
    { id: 'cn/minimax-m4', realm: 'cn', model: 'minimax-m4', vendor: 'f', credits: '0.35' },
    { id: 'cn/hy4flash-free', realm: 'cn', model: 'hy4flash-free', vendor: 'f' },
    { id: 'cn/mystery-box', realm: 'cn', model: 'mystery-box', vendor: 'f' },
    { id: 'cn/<img src=x>', realm: 'cn', model: '<img src=x>', vendor: '<b>xss</b>' },
  ],
};
const priceList = {
  generated: '2026-12-24T12:45:00+08:00', tz: 'Asia/Shanghai', tz_offset: 28800, now_hour: 13, now_dow: 4,
  window_from: '2026-12-17T13:45:00+08:00', window_to: '2026-12-24T13:45:00+08:00',
  totals: { models: 4, priced: 4, split_models: 1, samples: 11474, requests: 11500, coverage_pct: 99.7 },
  models: [
    {
      model: 'deepseek-v4.1-flash', realm: 'cn', mode: '3p', confidence: 'high', samples: 969, requests: 969,
      input: 68.57, cache: 1.37, output: 289.9, effective: 6.94, credits: 1400, tokens: 200000000,
      levels: { detected: true, metric: 'output', ratio: 2.0, peak: 289.9, off: 145.1 },
      peak: { input: 68.57, cache: 1.37, output: 289.9, effective: 8.9 },
      off_peak: { input: 34.01, cache: 0.68, output: 145.1, effective: 4.45 },
      now: { tier: 'off', dow: 4, hour: 13, input: 34.01, cache: 0.68, output: 145.1, effective: 4.45 }
    },
    { model: 'deepseek-v4.1-flash', realm: 'global', mode: 'free', confidence: 'high', samples: 8200, requests: 8200, cache: 0, input: 0, output: 0, effective: 0, credits: 0, tokens: 900000000 },
    { model: 'kimi-k3', realm: 'global', mode: '3p', confidence: 'high', samples: 2300, requests: 2300, input: 31.4, cache: 0.63, output: 125.5, effective: 2.58, credits: 3200, tokens: 1200000000 },
    { model: 'minimax-m4', realm: 'cn', mode: '1p', confidence: 'low', samples: 5, requests: 5, effective: 71.67, credits: 3.36, tokens: 46881 },
  ],
  series: [], storage: { since: '2026-11-26T17' },
};
const usage = {
  by_model_realm: [
    { key: 'deepseek-v4.1-flash', realm: 'global', requests: 8200, errors: 0 },
    { key: 'kimi-k3', realm: 'global', requests: 2300, errors: 0 },
    { key: 'deepseek-v4.1-flash', realm: 'cn', requests: 969, errors: 0 },
    { key: 'gpt-6.1-terra', realm: 'global', requests: 3, errors: 3 },
  ],
};

sandbox.__catalog = catalog;
sandbox.__price = priceList;
sandbox.__usage = usage;
vm.runInContext('mdApply(__catalog, "", {data: __price}, {}, {}, {recent: []}, {data: __usage})', sandbox);

const out = {};
out.defaultMetric = vm.runInContext('mdBaseMetric', sandbox);
out.defaultChartMetric = vm.runInContext('mdMetric', sandbox);
out.baseDefault = els.mdBase.value;
out.thPrimary = els.mdThPrimary.innerHTML;
out.listHtml = els.mdList.innerHTML;
out.statsHtml = els.mdStats.innerHTML;
out.baseNote = els.mdBaseNote.textContent;

// 关键断言 1：即使 global:deepseek-v4.1-flash 限时免费 ×0，global:kimi-k3 仍严格以 CN 基准算缓存价比值 (0.63 / 1.37 = 0.4598 -> ×0.46)
const kimiInfo = vm.runInContext('mdBaseInfo(mdAll.find(m => m.realm === "global" && m.model === "kimi-k3"))', sandbox);
out.kimiCacheRatio = kimiInfo.primaryRatio;
out.kimiOutRatio = kimiInfo.ratios.output;
out.kimiBaseRealm = kimiInfo.base && kimiInfo.base.realm;

// 关键断言 2：1p 样本不足模型（只有 effective）不得用 effective 算出假比值
const miniInfo = vm.runInContext('mdBaseInfo(mdAll.find(m => m.realm === "cn" && m.model === "minimax-m4"))', sandbox);
out.miniRatio = miniInfo.primaryRatio;

// 关键断言 3：切换比价维度到 output，比值立即切为输出价比值 (125.5 / 289.9 = 0.4329 -> ×0.43)
vm.runInContext('mdBaseMetric = "output"; mdRenderTableHead(); mdRenderList();', sandbox);
out.thPrimaryOutput = els.mdThPrimary.innerHTML;
out.listHtmlOutput = els.mdList.innerHTML;
vm.runInContext('mdBaseMetric = "cache"; mdRenderTableHead(); mdRenderList();', sandbox);

// 关键断言 4：持久化可用性（recent 为空时 kimi-k3 仍为可用，gpt-6.1-terra 为无权限，auto-chat 为已下架，gemini 为未测）
out.availKimi = vm.runInContext('mdAvailabilityOf(mdAll.find(m => m.realm === "global" && m.model === "kimi-k3")).key', sandbox);
out.availTerra = vm.runInContext('mdAvailabilityOf(mdAll.find(m => m.realm === "global" && m.model === "gpt-6.1-terra")).key', sandbox);
out.availAuto = vm.runInContext('mdAvailabilityOf(mdAll.find(m => m.realm === "global" && m.model === "auto-chat")).key', sandbox);
out.availGemini = vm.runInContext('mdAvailabilityOf(mdAll.find(m => m.realm === "global" && m.model === "gemini-3.8-flash")).key', sandbox);

// 关键断言 5：勾选「隐藏无权限」隐藏 denied 与 missing，但显式选 avail=unavailable 仍可查看，且 priced 不含免费
vm.runInContext('mdFilter.hideDenied = true; mdRenderList();', sandbox);
out.hiddenListHtml = els.mdList.innerHTML;
vm.runInContext('mdFilter.avail = "unavailable"; mdRenderList();', sandbox);
out.explicitUnavailableHtml = els.mdList.innerHTML;
vm.runInContext('mdFilter.hideDenied = false; mdFilter.avail = ""; mdFilter.promo = "priced"; mdRenderList();', sandbox);
out.pricedFilterHtml = els.mdList.innerHTML;
vm.runInContext('mdFilter.promo = ""; mdRenderList();', sandbox);

// 关键断言 6：打开抽屉不重建 tbody、保留焦点元素；Escape 阻断冒泡并恢复焦点
const triggerBtn = mkEl('rowBtn');
documentStub.activeElement = triggerBtn;
els.mdList.__sentinel = true;
vm.runInContext('mdSelectKey("global" + String.fromCharCode(0) + "kimi-k3", true)', sandbox);
out.drawerOpen = !els.mdDetail.hidden && els.mdDetail.classList.contains('open');
out.drawerTitle = els.mdDrawerTitle.textContent;
out.drawerBody = els.mdDetailBody.innerHTML;
let escStopped = false;
els.mdDetail._emit('keydown', { key: 'Escape', preventDefault() {}, stopPropagation() { escStopped = true; } });
out.escStopped = escStopped;
out.drawerClosed = els.mdDetail.hidden && !els.mdDetail.classList.contains('open');
out.focusRestored = triggerBtn.focused === 1 && documentStub.activeElement === triggerBtn;

// 关键断言 7：打开 denied 模型抽屉，点击重置状态清除 overviewData.model_locks 且 toast 传字符串 'ok'
vm.runInContext('overviewData = { model_locks: [{ realm: "global", model: "gpt-6.1-terra", reason: "11158 denied" }, { realm: "global", model: "kimi-k3", reason: "6004 limit" }] }; overviewLoadedAt = Date.now();', sandbox);
vm.runInContext('mdSelectKey("global" + String.fromCharCode(0) + "gpt-6.1-terra", true)', sandbox);
out.deniedDrawerActs = els.mdDrawerActs.innerHTML;
const clearEv = {
  target: {
    closest(sel) {
      if (sel === '[data-md-clear-avail]') return { dataset: { mdClearAvail: 'global|gpt-6.1-terra' } };
      return null;
    }
  }
};
els.mdDetail._emit('click', clearEv);
setImmediate(() => {
  out.overviewLocksLeft = vm.runInContext('(overviewData.model_locks || []).length', sandbox);
  out.overviewLoadedAt = vm.runInContext('overviewLoadedAt', sandbox);
  out.toastCls = toastCalls.map(t => t.cls);
  // 关键断言 8：热力图转义 tier 类名 + 屏蔽上游短代号 vendor="f" 并自动识别厂商/中文搜索
  out.vendorKimi = vm.runInContext('mdVendorLabel(mdAll.find(m => m.realm === "global" && m.model === "kimi-k3"))', sandbox);
  out.vendorHy = vm.runInContext('mdVendorLabel(mdAll.find(m => m.realm === "cn" && m.model === "hy4flash-free"))', sandbox);
  out.vendorAuto = vm.runInContext('mdVendorLabel(mdAll.find(m => m.realm === "global" && m.model === "auto-chat"))', sandbox);
  out.vendorMystery = vm.runInContext('mdVendorLabel(mdAll.find(m => m.realm === "cn" && m.model === "mystery-box"))', sandbox);
  out.searchZhKimi = vm.runInContext('mdMatch(mdAll.find(m => m.realm === "global" && m.model === "kimi-k3"), { q: "月之暗面" })', sandbox);
  out.searchRawF = vm.runInContext('mdMatch(mdAll.find(m => m.realm === "global" && m.model === "kimi-k3"), { q: "f" })', sandbox);
  vm.runInContext('mdSeries = { key: "cn" + String.fromCharCode(0) + "deepseek-v4.1-flash", state: "ready", loading: false, profile: [{ dow: 0, hour: 0, n: 10, tier: "peak\\"><svg>" }] };', sandbox);
  out.heatHtml = vm.runInContext('mdHeatHtml(mdAll.find(m => m.realm === "cn" && m.model === "deepseek-v4.1-flash"), mdPxOf(mdAll.find(m => m.realm === "cn" && m.model === "deepseek-v4.1-flash")))', sandbox);
  vm.runInContext('mdCloseDetail(false)', sandbox);
  process.stdout.write(JSON.stringify(out) + '\n', () => process.exit(0));
});
`

func TestWebModelsV8RedesignNode(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed; web models test skipped")
	}
	f, err := os.CreateTemp(t.TempDir(), "web-models-*.cjs")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(webModelsNodeScript); err != nil {
		t.Fatal(err)
	}
	f.Close()
	out, err := exec.Command(node, f.Name(), "web/assets/js/app.js").CombinedOutput()
	if err != nil {
		t.Fatalf("web models node test failed: %v\n%s", err, out)
	}
	var got map[string]any
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("node output invalid json: %v\n%s", err, out)
	}
	str := func(k string) string { s, _ := got[k].(string); return s }

	if got["defaultMetric"] != "cache" || got["defaultChartMetric"] != "cache" {
		t.Fatalf("default metric=%v chart=%v, want cache/cache", got["defaultMetric"], got["defaultChartMetric"])
	}
	if got["baseDefault"] != "cn|deepseek-v4.1-flash" {
		t.Fatalf("baseDefault=%v want cn|deepseek-v4.1-flash", got["baseDefault"])
	}
	if !strings.Contains(str("thPrimary"), "实测缓存价") {
		t.Fatalf("default primary header=%q want 实测缓存价", str("thPrimary"))
	}
	if got["kimiBaseRealm"] != "cn" {
		t.Fatalf("global model should compare against selected CN base without realm swap, got %v", got["kimiBaseRealm"])
	}
	if r, _ := got["kimiCacheRatio"].(float64); r < 0.45 || r > 0.47 {
		t.Fatalf("kimi-k3 cache ratio=%v want ~0.46", got["kimiCacheRatio"])
	}
	if r, _ := got["kimiOutRatio"].(float64); r < 0.43 || r > 0.44 {
		t.Fatalf("kimi-k3 output ratio=%v want ~0.433", got["kimiOutRatio"])
	}
	if got["miniRatio"] != nil {
		t.Fatalf("1p model without 3-tier fit must not compute fake effective ratio, got %v", got["miniRatio"])
	}

	listHtml := str("listHtml")
	for _, want := range []string{"deepseek-v4.1-flash", "kimi-k3", "×0.46", "基准 ×1", "免费", "样本不足", "无权限", "已下架", "未测"} {
		if !strings.Contains(listHtml, want) {
			t.Fatalf("listHtml missing %q", want)
		}
	}
	for _, forbidden := range []string{"牌价比值", "待验证", "有效 6.94", "NaN", "undefined", "<img src=x>"} {
		if strings.Contains(listHtml, forbidden) {
			t.Fatalf("listHtml must not contain %q", forbidden)
		}
	}
	if !strings.Contains(listHtml, "&lt;img src=x&gt;") {
		t.Fatal("model id must be HTML escaped")
	}
	if !strings.Contains(str("thPrimaryOutput"), "实测输出价") || !strings.Contains(str("listHtmlOutput"), "×0.43") {
		t.Fatalf("switching base metric to output failed: header=%q", str("thPrimaryOutput"))
	}

	if got["availKimi"] != "ok" || got["availTerra"] != "denied" || got["availAuto"] != "missing" || got["availGemini"] != "unknown" {
		t.Fatalf("availability keys=(%v,%v,%v,%v) want (ok,denied,missing,unknown)",
			got["availKimi"], got["availTerra"], got["availAuto"], got["availGemini"])
	}

	hidden := str("hiddenListHtml")
	if strings.Contains(hidden, "gpt-6.1-terra") || strings.Contains(hidden, "auto-chat") {
		t.Fatal("hideDenied should filter out denied and missing models")
	}
	if !strings.Contains(hidden, "kimi-k3") || !strings.Contains(hidden, "gemini-3.8-flash") {
		t.Fatal("hideDenied must keep ok and unknown models")
	}

	if got["drawerOpen"] != true || got["drawerClosed"] != true || got["drawerTitle"] != "kimi-k3" {
		t.Fatalf("drawer lifecycle failed: open=%v closed=%v title=%v", got["drawerOpen"], got["drawerClosed"], got["drawerTitle"])
	}
	body := str("drawerBody")
	for _, want := range []string{"缓存命中价", "输入未命中价", "输出价", "×0.46", "×0.43", "实际均摊（受缓存影响）"} {
		if !strings.Contains(body, want) {
			t.Fatalf("drawerBody missing %q", want)
		}
	}
	if strings.Contains(body, "牌价比值") || strings.Contains(body, "NaN") || strings.Contains(body, "undefined") {
		t.Fatalf("drawerBody has forbidden text")
	}
	if !strings.Contains(str("deniedDrawerActs"), "重置状态") {
		t.Fatalf("denied model drawer missing reset status action: %s", str("deniedDrawerActs"))
	}
	if !strings.Contains(str("explicitUnavailableHtml"), "gpt-6.1-terra") {
		t.Fatal("avail=unavailable should override hideDenied")
	}
	if strings.Contains(str("pricedFilterHtml"), "global|deepseek-v4.1-flash") {
		t.Fatal("promo=priced should exclude free models to align with KPI")
	}
	if got["escStopped"] != true || got["focusRestored"] != true {
		t.Fatalf("drawer escape/focus failed: escStopped=%v focusRestored=%v", got["escStopped"], got["focusRestored"])
	}
	if n, _ := got["overviewLocksLeft"].(float64); n != 1 {
		t.Fatalf("clear should filter overviewData.model_locks down to 1, got %v", got["overviewLocksLeft"])
	}
	if v, _ := got["overviewLoadedAt"].(float64); v != 0 {
		t.Fatalf("clear should invalidate overviewLoadedAt=0, got %v", got["overviewLoadedAt"])
	}
	if clss, ok := got["toastCls"].([]any); !ok || len(clss) == 0 || clss[0] != "ok" {
		t.Fatalf("toast second arg must be string 'ok', got %#v", got["toastCls"])
	}
	if strings.Contains(str("heatHtml"), "<svg>") {
		t.Fatalf("mdHeatHtml must escape tier class attribute: %s", str("heatHtml"))
	}
	if strings.Contains(listHtml, "<span>f</span>") || strings.Contains(body, ">f<") {
		t.Fatal("opaque single-char vendor 'f' must not render in list or drawer")
	}
	if got["vendorKimi"] != "Moonshot" || got["vendorHy"] != "Tencent" || got["vendorAuto"] != "WorkBuddy" || got["vendorMystery"] != "" {
		t.Fatalf("vendor inference=(%v,%v,%v,%v) want (Moonshot,Tencent,WorkBuddy,'')",
			got["vendorKimi"], got["vendorHy"], got["vendorAuto"], got["vendorMystery"])
	}
	if got["searchZhKimi"] != true || got["searchRawF"] != false {
		t.Fatalf("vendor search=(zh:%v, f:%v) want (true,false)", got["searchZhKimi"], got["searchRawF"])
	}
}
