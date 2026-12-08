package panel

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

// TestUsageModelRealmBadges 用量页模型维度/已省/积分扣除三张表都要带 CN/Global 标识。
// 同一模型在 CN 与 Global 都有用量时按域拆成两行；旧接口只有 by_model 时回退不报错。
func TestUsageModelRealmBadges(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed; usage realm test skipped")
	}
	script := `const fs = require('fs');
const vm = require('vm');
const src = fs.readFileSync(process.argv[2], 'utf8');

function mkEl(id) {
  const set = new Set();
  return {
    id: id, innerHTML: '', textContent: '', title: '', value: '', className: '', hidden: false,
    dataset: {}, children: [], clientWidth: 0, style: {},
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
  documentElement: mkEl('html'), body: mkEl('body'), head: mkEl('head')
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
  fetch: function () { return new Promise(function () {}); }
};
sandbox.window = sandbox;
sandbox.globalThis = sandbox;
vm.createContext(sandbox);
vm.runInContext(src, sandbox, { filename: 'app.js' });

const row = (realm, reqs, tokens, priced, saved, note) => ({
  key: 'shared-model', realm: realm, requests: reqs, errors: 0,
  prompt_tokens: tokens - 20, completion_tokens: 20, total_tokens: tokens,
  priced_tokens: priced, saved_yuan: saved, price_note: note
});
const usage = {
  totals: { requests: 3, total_tokens: 300, unpriced_tokens: 0 },
  by_realm: [], by_account: [], by_key: [],
  by_model: [
    { key: 'shared-model', requests: 3, errors: 0, prompt_tokens: 260, completion_tokens: 40, total_tokens: 300,
      priced_tokens: 300, saved_yuan: 0.3, price_note: '' }
  ],
  by_model_realm: [
    row('cn', 2, 200, 200, 0.2, '入 8 · 出 28'),
    row('global', 1, 100, 100, 0.1, '入 9 · 出 30')
  ],
  credit_by_account: [],
  credit_by_model: [
    { key: 'shared-model', realm: 'cn', rate: '0.50', requests: 2, credits: 1.2,
      credit_samples: 2, credit_tokens: 200, credits_per_1m_tokens: 6000,
      cache_hit_tokens: 100, cache_miss_tokens: 100 },
    { key: 'shared-model', realm: 'global', rate: '0.60', requests: 1, credits: 0.8,
      credit_samples: 1, credit_tokens: 100, credits_per_1m_tokens: 8000,
      cache_hit_tokens: 50, cache_miss_tokens: 50 }
  ],
  series: [],
  pricing: { enabled: true, currency: 'CNY', unit: 'per_1m_tokens', models: 2,
    updated: '2026-12-08', source: 'seed', saved_yuan: 0.3, lifetime_saved_yuan: 1.2,
    coverage_pct: 100, unpriced_models: [] }
};
sandbox.__usage = usage;
// 旧服务端没有 by_model_realm：只剩 by_model 时回退，且域列显示 — 而不是伪造 CN。
const fallback = Object.assign({}, usage);
delete fallback.by_model_realm;
sandbox.__fallback = fallback;
const out = {};
vm.runInContext('usageData = __usage; usDim = "model"; renderUsageDim();', sandbox);
out.modelHead = els.usDimHead.innerHTML.indexOf('域') >= 0;
out.modelCN = els.usDimBody.innerHTML.indexOf('>CN<') >= 0;
out.modelGlobal = els.usDimBody.innerHTML.indexOf('>Global<') >= 0;
out.modelPriceNote = els.usDimBody.innerHTML.indexOf('入 8') >= 0;
out.modelRows = (els.usDimBody.innerHTML.match(/realm-tag/g) || []).length;
vm.runInContext('usCreditDim = "model"; renderCreditDim();', sandbox);
out.creditCN = els.usCreditBody.innerHTML.indexOf('>CN<') >= 0;
out.creditGlobal = els.usCreditBody.innerHTML.indexOf('>Global<') >= 0;
vm.runInContext('renderSaveStats(__usage);', sandbox);
out.saveCN = els.usSaveRows.innerHTML.indexOf('>CN<') >= 0;
out.saveGlobal = els.usSaveRows.innerHTML.indexOf('>Global<') >= 0;
vm.runInContext('usageData = __fallback; usDim = "model"; renderUsageDim();', sandbox);
out.fallbackNote = els.usDimNote.textContent;
out.fallbackRows = (els.usDimBody.innerHTML.match(/<tr>/g) || []).length;
out.fallbackMuted = els.usDimBody.innerHTML.indexOf('class="muted"') >= 0;
process.stdout.write(JSON.stringify(out));`
	f, err := os.CreateTemp(t.TempDir(), "usage-realm-*.cjs")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(script); err != nil {
		t.Fatal(err)
	}
	f.Close()
	out, err := exec.Command(node, f.Name(), "app.js").CombinedOutput()
	if err != nil {
		t.Fatalf("usage realm node test failed: %v\n%s", err, out)
	}
	got := decodeAccountsRealmJSON(t, string(out))
	for _, key := range []string{
		"modelHead", "modelCN", "modelGlobal", "modelPriceNote",
		"creditCN", "creditGlobal", "saveCN", "saveGlobal",
	} {
		if !boolField(t, got, key) {
			t.Errorf("%s = false，用量页域标识不符合预期", key)
		}
	}
	if n, _ := got["modelRows"].(float64); n != 2 {
		t.Errorf("模型维度域徽标数 = %v，want 2（CN + Global 两行）", got["modelRows"])
	}
	if note, _ := got["fallbackNote"].(string); !strings.Contains(note, "旧接口无域明细") {
		t.Errorf("旧接口回退 note = %q，want 含「旧接口无域明细」", note)
	}
	if n, _ := got["fallbackRows"].(float64); n != 1 {
		t.Errorf("旧接口回退行数 = %v，want 1", got["fallbackRows"])
	}
	if !boolField(t, got, "fallbackMuted") {
		t.Error("旧接口回退时域列应为 —（muted），不能伪造 CN")
	}
}

// TestUsageRealmMarkup 域徽标来自 by_model_realm，且旧接口回退仍然存在。
func TestUsageRealmMarkup(t *testing.T) {
	js, err := os.ReadFile("app.js")
	if err != nil {
		t.Fatal(err)
	}
	s := string(js)
	for _, want := range []string{
		`key: 'by_model_realm'`, `withRealm: true`, `d.by_model_realm`, `realmLabel`,
		`模型按 CN / Global 拆行`, `模型·域·倍率分组`,
	} {
		if !strings.Contains(s, want) {
			t.Errorf("app.js 缺少 %q", want)
		}
	}
}
