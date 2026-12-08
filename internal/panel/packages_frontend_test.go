package panel

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

// TestPackagesDetailStates 积分构成逐包明细的三种空态与主从布局接线：
//   - 冷缓存基线（packages:null）→ 顶部 banner + 「还没有逐包明细」+ 刷新入口；
//   - 已扫描但 0 个包（packages:[]）→ 「没有积分包记录」；
//   - 查询失败账号 → 仍可选中，详情显示失败原因 + 重新拉取；
//   - 正常包 → 表格内容存在且不出现空态。
func TestPackagesDetailStates(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed; packages detail test skipped")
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

const out = {};
const base = { baseline: true, fetched_at: '', accounts: [
  { uid: 'b1', nickname: '基线号', realm: 'cn', remain: 100, size: 200, packages: null },
  { uid: 'e1', nickname: '失败号', realm: 'cn', remain: 50, size: 100, error: 'upstream 500' },
  { uid: 'z1', nickname: '空包号', realm: 'global', remain: 0, size: 0, packages: [] }
] };
sandbox.renderPackages(base, 5);
out.baselineBanner = els.pkBanner.hidden === false && els.pkBanner.innerHTML.indexOf('基线快照') >= 0;
out.baselineDetail = els.pkDetail.innerHTML.indexOf('还没有逐包明细') >= 0;
out.baselineCard = els.pkSummary.innerHTML.indexOf('未拉取明细') >= 0;
out.baselineRefresh = els.pkDetail.innerHTML.indexOf('data-pk-refresh') >= 0;
out.errorOption = els.pkAcctSel.innerHTML.indexOf('查询失败') >= 0;
sandbox.__base = base;
vm.runInContext('lastPackages = __base; lastDetailLimit = 5; pkSelectedUid = "e1"; renderPackages(lastPackages, lastDetailLimit);', sandbox);
out.errorSelected = vm.runInContext('pkSelectedUid', sandbox) === 'e1';
out.errorDetail = els.pkDetail.innerHTML.indexOf('查询失败') >= 0 &&
  els.pkDetail.innerHTML.indexOf('重新拉取') >= 0;

sandbox.renderPackages({ baseline: false, fetched_at: '2026-12-08T18:00:00+08:00', accounts: [
  { uid: 'z1', nickname: '空包号', realm: 'global', remain: 0, size: 0, packages: [] }
] }, 5);
out.emptyBannerHidden = els.pkBanner.hidden === true;
out.emptyCard = els.pkSummary.innerHTML.indexOf('无积分包') >= 0;
out.emptyDetail = els.pkDetail.innerHTML.indexOf('没有积分包记录') >= 0;

sandbox.renderPackages({ baseline: false, fetched_at: '2026-12-08T18:00:00+08:00', accounts: [
  { uid: 'n1', nickname: '正常号', realm: 'cn', remain: 80, size: 100, packages: [
    { name: '首登赠送', package_code: 'TCACA_code_001', size: 100, remain: 80, used: 20,
      created_at: '2026-11-01T10:00:00+08:00', end_time: '2026-12-30T00:00:00+08:00' }
  ] }
] }, 5);
out.normalCard = els.pkSummary.innerHTML.indexOf('1 个包') >= 0;
out.normalDetail = els.pkDetail.innerHTML.indexOf('首登赠送') >= 0 &&
  els.pkDetail.innerHTML.indexOf('pk-empty') < 0;
process.stdout.write(JSON.stringify(out));`
	f, err := os.CreateTemp(t.TempDir(), "packages-*.cjs")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(script); err != nil {
		t.Fatal(err)
	}
	f.Close()
	out, err := exec.Command(node, f.Name(), "app.js").CombinedOutput()
	if err != nil {
		t.Fatalf("packages detail node test failed: %v\n%s", err, out)
	}
	got := decodeAccountsRealmJSON(t, string(out))
	for _, key := range []string{
		"baselineBanner", "baselineDetail", "baselineCard", "baselineRefresh",
		"errorOption", "errorSelected", "errorDetail",
		"emptyBannerHidden", "emptyCard", "emptyDetail",
		"normalCard", "normalDetail",
	} {
		if !boolField(t, got, key) {
			t.Errorf("%s = false，积分构成明细状态不符合预期", key)
		}
	}
}

// TestPackagesMasterDetailMarkup 主从布局 / 空态 / banner 的静态契约。
func TestPackagesMasterDetailMarkup(t *testing.T) {
	html := panelReadIndex(t)
	for _, want := range []string{
		`id="pkBox"`, `id="pkBanner"`, `class="pk-split"`,
		`id="pkSummary"`, `id="pkDetail"`,
		`.pk-split {`, `.pk-list {`, `.pk-detail {`, `.pk-banner {`, `.pk-empty {`,
		`@media (max-width: 1180px)`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("index.html 缺少 %q", want)
		}
	}
	js, err := os.ReadFile("app.js")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"function pkDetailHtml", "function renderPkBanner", "data-pk-refresh", "pkHasDetail"} {
		if !strings.Contains(string(js), want) {
			t.Errorf("app.js 缺少 %q", want)
		}
	}
	mobile, err := os.ReadFile("mobile.css")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{".pk-split", ".pk-list", "#pkDetail tr > td:nth-child(2)"} {
		if !strings.Contains(string(mobile), want) {
			t.Errorf("mobile.css 缺少 %q", want)
		}
	}
}
