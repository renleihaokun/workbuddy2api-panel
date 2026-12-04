package panel

import (
	"encoding/json"
	"os"
	"os/exec"
	"strings"
	"testing"
)

// 账号池 CN / Global 分域前端回归。
//
// 这组测试守的是「组头汇总与行标签必须同源」：acctStateOf / acctGroupStats 既
// 用来渲染组头，也决定行内状态标签；如果两处各写一套优先级，19 个 CN + 4 个
// Global 的池子很快就会出现「组头说可用 13、表里却有 14 个可用」。
//
// 另一个容易回归的点是「域筛选只影响表格」：筛选切换必须从 acctLastList 重渲染，
// 不能打上游、不能改顶部 KPI；Global 行不渲染签到、⋯ 菜单不出现成长任务。

// accountsRealmNodePrelude 把 app.js 的账号区块切出来，在 Node 里搭一个最小 DOM。
// 只切「const LS_ACCT_REALM」到 renderModelLocks 之间：这段包含域筛选状态、筛选
// 控件同步、renderAccounts 与所有分域 helper，且不依赖页面其它渲染函数。
const accountsRealmNodePrelude = `const fs = require('fs');
const vm = require('vm');
const src = fs.readFileSync(process.argv[2], 'utf8');
const start = src.indexOf("const LS_ACCT_REALM");
const end = src.indexOf("function renderModelLocks");
if (start < 0 || end <= start) throw new Error('accounts realm region not found');
const slice = src.slice(start, end);

function boot(initialFilter) {
  const store = {};
  if (initialFilter) store['wb2api.acctrealm.v1'] = initialFilter;
  const counts = {};
  const box = { innerHTML: '' };
  const scrollStub = { scrollTop: 42 };
  function mkBtn(realm) {
    return {
      dataset: { realm },
      attrs: {},
      classList: {
        on: false,
        toggle(name, v) { if (name === 'on') this.on = !!v; },
      },
      setAttribute(k, v) { this.attrs[k] = String(v); },
    };
  }
  const tabs = [mkBtn(''), mkBtn('cn'), mkBtn('global')];
  const ctx = {
    Date, Math, String, Number, Array, JSON, RegExp, Map, Set, Object, Boolean,
    localStorage: {
      getItem: k => (k in store ? store[k] : null),
      setItem: (k, v) => { store[k] = String(v); },
    },
    document: {
      querySelectorAll: sel => (String(sel).indexOf('accRealmTabs') >= 0 ? tabs : []),
      querySelector: sel => (sel === '.tbl-wrap.acct-tall' ? scrollStub : undefined),
    },
    $: id => {
      if (id === 'accBody') return box;
      if (id === 'accCntAll' || id === 'accCntCn' || id === 'accCntGl') {
        return counts[id] || (counts[id] = { textContent: '' });
      }
      return undefined;
    },
    esc: s => String(s == null ? '' : s),
    remarkName: (u, n) => n,
    rateLimitRowsHtml: () => '',
    dur: () => '-',
    ago: () => '-',
    creditNum: n => String(n),
    fmtTok: v => String(v == null ? 0 : v),
    fmtMs: () => '-',
    fmtRate: () => '-',
    parseAPITime: () => 0,
    matchMedia: () => ({ matches: false }),
  };
  vm.createContext(ctx);
  vm.runInContext(slice + '\n' +
    'this.renderAccounts=renderAccounts; this.setAcctRealmFilter=setAcctRealmFilter; ' +
    'this.syncAcctRealmTabs=syncAcctRealmTabs; this.acctRealmFilterValue=acctRealmFilterValue; ' +
    'this.acctStateOf=acctStateOf; this.acctCoolInfo=acctCoolInfo; ' +
    'this.acctGroupStats=acctGroupStats; this.acctRealm=acctRealm;', ctx);
  return { ctx, store, counts, box, scrollStub, tabs };
}

const fixture = {
  cnA: { uid: 'cn-a', nickname: 'cn-a', realm: 'cn', credits: 100, credits_total: 200,
    success_count: 5, err_total: 1, in_flight: 0,
    token_usage: { request_count: 5, total_tokens: 1000, last_latency_ms: 120, last_tokens_per_second: 40 },
    last_success: '2026-12-04T10:00:00Z' },
  cnB: { uid: 'cn-b', nickname: 'cn-b', realm: 'cn', credits: 50, credits_total: 100,
    cooling: true, cool_remaining_sec: 60, success_count: 1, token_usage: {} },
  glA: { uid: 'gl-a', nickname: 'gl-a', realm: 'global', credits: null, credits_total: 0,
    disabled: true, needs_relogin: true, success_count: 0, token_usage: {} },
  // 企业版不限量：credits 是上游 1<<40 哨兵，不是余额；组头汇总必须剔除。
  glB: { uid: 'gl-b', nickname: 'gl-b', realm: 'global', credits: 1099511627776, credits_total: -1,
    enterprise: true, success_count: 2, token_usage: {} },
};
const mixed = [fixture.cnA, fixture.cnB, fixture.glA, fixture.glB];
`

func runAccountsRealmNode(t *testing.T, body string) string {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed; accounts realm test skipped")
	}
	script := accountsRealmNodePrelude + body
	f, err := os.CreateTemp(t.TempDir(), "accounts-realm-*.cjs")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(script); err != nil {
		t.Fatal(err)
	}
	f.Close()
	out, err := exec.Command(node, f.Name(), "app.js").CombinedOutput()
	if err != nil {
		t.Fatalf("accounts realm node test failed: %v\n%s", err, out)
	}
	return strings.TrimSpace(string(out))
}

func decodeAccountsRealmJSON(t *testing.T, raw string) map[string]any {
	t.Helper()
	var got map[string]any
	if err := json.Unmarshal([]byte(raw), &got); err != nil {
		t.Fatalf("accounts realm output is not JSON: %v\n%s", err, raw)
	}
	return got
}

func boolField(t *testing.T, got map[string]any, key string) bool {
	t.Helper()
	v, ok := got[key]
	if !ok {
		t.Fatalf("accounts realm output missing %q: %v", key, got)
	}
	b, ok := v.(bool)
	if !ok {
		t.Fatalf("%q is not bool: %T", key, v)
	}
	return b
}

// TestAppJSAccountRealmGrouping 混合池必须渲染 CN → Global 两组，组头汇总正确，
// Global 行保留国际版徽标、但不渲染签到 / 成长任务入口。
func TestAppJSAccountRealmGrouping(t *testing.T) {
	body := `
const h = boot();
h.ctx.renderAccounts([fixture.cnA, fixture.cnB, fixture.glA, fixture.glB]);
const html = h.box.innerHTML;
const cnIdx = html.indexOf('grp-cn');
const glIdx = html.indexOf('grp-global');
process.stdout.write(JSON.stringify({
  order: cnIdx >= 0 && glIdx > cnIdx,
  cnGroup: html.includes('国内版') && html.includes('2 个账号') && html.includes('冷却 1'),
  cnCredits: html.includes('积分 <b>150</b>') && html.includes('/ 300'),
  glGroup: html.includes('国际版') && html.includes('Global') && html.includes('2 个账号'),
  glDisabled: html.includes('禁用 1（待重登 1）'),
  glCredits: html.includes('积分 —') && html.includes('· 1 不限量'),
  noSentinel: !html.includes('1099511627776') && !html.includes('1,099'),
  glNote: html.includes('签到 / 旅行 / 补偿不适用'),
  checkinBtns: (html.match(/data-a="checkin"/g) || []).length,
  globalTags: (html.match(/<span class="realm-tag">国际版<\/span>/g) || []).length,
  cnRow: html.includes('title="uid: cn-a"') && html.includes('data-realm="cn"'),
  glRow: html.includes('title="uid: gl-a"') && html.includes('data-realm="global"'),
  noTasksInline: !html.includes('data-a="tasks"')
}));`
	got := decodeAccountsRealmJSON(t, runAccountsRealmNode(t, body))
	for _, key := range []string{"order", "cnGroup", "cnCredits", "glGroup", "glDisabled", "glCredits", "noSentinel", "glNote", "cnRow", "glRow", "noTasksInline"} {
		if !boolField(t, got, key) {
			t.Errorf("%s = false，分域组头/行结构不符合预期", key)
		}
	}
	if n, _ := got["checkinBtns"].(float64); n != 2 {
		t.Errorf("签到按钮数 = %v，want 2（两条 CN 个人号行各一枚，Global 行不渲染）", got["checkinBtns"])
	}
	if n, _ := got["globalTags"].(float64); n != 2 {
		t.Errorf("国际版徽标数 = %v，want 2（两条 Global 行各一枚）", got["globalTags"])
	}
}

// TestAppJSAccountRealmFilter 域筛选只重渲染表格：计数、aria-pressed、localStorage
// 同步更新，表格滚动回顶；切回「全部」两组恢复。
func TestAppJSAccountRealmFilter(t *testing.T) {
	body := `
const h = boot();
h.ctx.renderAccounts([fixture.cnA, fixture.cnB, fixture.glA, fixture.glB]);
h.ctx.setAcctRealmFilter('global');
const html = h.box.innerHTML;
const counts = [h.counts.accCntAll.textContent, h.counts.accCntCn.textContent, h.counts.accCntGl.textContent];
const pressed = h.tabs.map(b => b.attrs['aria-pressed']);
const stored = h.store['wb2api.acctrealm.v1'];
const scrollTop = h.scrollStub.scrollTop;
h.ctx.setAcctRealmFilter('');
const htmlAll = h.box.innerHTML;
const allPressed = h.tabs[0].attrs['aria-pressed'] === 'true';
h.ctx.setAcctRealmFilter('bogus');
process.stdout.write(JSON.stringify({
  counts,
  pressed,
  stored,
  scrollTop,
  onlyGlobal: html.includes('grp-global') && !html.includes('grp-cn'),
  hasCnRow: html.includes('title="uid: cn-a"'),
  hasGlRow: html.includes('title="uid: gl-a"'),
  allBack: htmlAll.includes('grp-cn') && htmlAll.includes('grp-global'),
  allPressed,
  invalidNormalized: h.ctx.acctRealmFilterValue() === '' && h.store['wb2api.acctrealm.v1'] === ''
}));`
	got := decodeAccountsRealmJSON(t, runAccountsRealmNode(t, body))
	if got["stored"] != "global" {
		t.Errorf("localStorage 记住的筛选 = %v，want global", got["stored"])
	}
	if got["scrollTop"].(float64) != 0 {
		t.Errorf("切换筛选后 scrollTop = %v，want 0", got["scrollTop"])
	}
	for _, key := range []string{"onlyGlobal", "hasGlRow", "allBack", "allPressed", "invalidNormalized"} {
		if !boolField(t, got, key) {
			t.Errorf("%s = false，筛选行为不符合预期", key)
		}
	}
	if boolField(t, got, "hasCnRow") {
		t.Error("筛选 Global 时仍渲染了 CN 行")
	}
	if counts, ok := got["counts"].([]any); !ok || len(counts) != 3 ||
		counts[0] != "4" || counts[1] != "2" || counts[2] != "2" {
		t.Errorf("筛选计数 = %v，want [4 2 2]", got["counts"])
	}
	if pressed, ok := got["pressed"].([]any); !ok || len(pressed) != 3 ||
		pressed[0] != "false" || pressed[1] != "false" || pressed[2] != "true" {
		t.Errorf("aria-pressed = %v，want [false false true]", got["pressed"])
	}
}

// TestAppJSAccountRealmHelpers 组头汇总的状态优先级与积分边界：
// disabled > paused > cooling > available；credits 缺失不伪造 0；-1 是不限量。
func TestAppJSAccountRealmHelpers(t *testing.T) {
	body := `
const h = boot();
const now = Date.now();
const future = new Date(now + 60000).toISOString();
const states = [
  h.ctx.acctStateOf({ disabled: true, paused: true, cool_remaining_sec: 60 }, now),
  h.ctx.acctStateOf({ paused: true, cool_remaining_sec: 60 }, now),
  h.ctx.acctStateOf({ cool_remaining_sec: 60 }, now),
  h.ctx.acctStateOf({ breaker_until: future }, now),
  h.ctx.acctStateOf({ degrade_until: future }, now),
  h.ctx.acctStateOf({}, now)
];
const st = h.ctx.acctGroupStats([
  { disabled: true, needs_relogin: true, credits: 10, credits_total: 20 },
  { paused: true, credits: null, credits_total: 0 },
  { cool_remaining_sec: 60, credits: 1099511627776, credits_total: -1 },
  { credits: 5 }
], now);
process.stdout.write(JSON.stringify({ states, stats: st }));`
	got := decodeAccountsRealmJSON(t, runAccountsRealmNode(t, body))
	wantStates := []string{"disabled", "paused", "cooling", "cooling", "cooling", "available"}
	states, ok := got["states"].([]any)
	if !ok || len(states) != len(wantStates) {
		t.Fatalf("states = %v，want %v", got["states"], wantStates)
	}
	for i, want := range wantStates {
		if states[i] != want {
			t.Errorf("state[%d] = %v，want %s", i, states[i], want)
		}
	}
	stats, ok := got["stats"].(map[string]any)
	if !ok {
		t.Fatalf("stats 不是对象：%T", got["stats"])
	}
	checks := map[string]float64{
		"total": 4, "available": 1, "cooling": 1, "disabled": 1, "paused": 1,
		"relogin": 1, "rem": 15, "tot": 20, "unlimited": 1,
	}
	for k, want := range checks {
		if v, _ := stats[k].(float64); v != want {
			t.Errorf("stats.%s = %v，want %v", k, stats[k], want)
		}
	}
	if stats["hasCred"] != true {
		t.Error("stats.hasCred = false，want true（credits=0 是有效值）")
	}
}

// TestAppJSAccountRealmEmpty CN-only 池筛选 Global 时必须给域空态（带域预选 CTA）；
// 空池筛选 Global 时必须走全池空态，而不是「组头 + 空态」双层空。
func TestAppJSAccountRealmEmpty(t *testing.T) {
	body := `
const h = boot();
h.ctx.renderAccounts([fixture.cnA, fixture.cnB]);
h.ctx.setAcctRealmFilter('global');
const html = h.box.innerHTML;
h.ctx.renderAccounts([]);
const empty = h.box.innerHTML;
process.stdout.write(JSON.stringify({
  domainEmpty: html.includes('还没有国际版账号') && html.includes('data-realm="global"'),
  noCnRow: !html.includes('title="uid: cn-a"'),
  hasGroupHead: html.includes('grp-global'),
  poolEmpty: empty.includes('账号池是空的') && empty.includes('添加国际版账号') && empty.includes('data-realm="global"'),
  noDoubleEmpty: !empty.includes('grp-global')
}));`
	got := decodeAccountsRealmJSON(t, runAccountsRealmNode(t, body))
	for _, key := range []string{"domainEmpty", "noCnRow", "hasGroupHead", "poolEmpty", "noDoubleEmpty"} {
		if !boolField(t, got, key) {
			t.Errorf("%s = false，空态不符合预期", key)
		}
	}
}

// TestAppJSAccountRealmPersist 持久化值在脚本求值时生效；历史脏值回退「全部」。
func TestAppJSAccountRealmPersist(t *testing.T) {
	body := `
const g = boot('global');
g.ctx.renderAccounts([fixture.cnA, fixture.glA]);
const gHtml = g.box.innerHTML;
const b = boot('bogus');
b.ctx.renderAccounts([fixture.cnA, fixture.glA]);
process.stdout.write(JSON.stringify({
  initial: g.ctx.acctRealmFilterValue(),
  pressed: g.tabs.map(t => t.attrs['aria-pressed']),
  onlyGlobal: gHtml.includes('grp-global') && !gHtml.includes('grp-cn'),
  invalid: b.ctx.acctRealmFilterValue(),
  invalidAll: b.tabs[0].attrs['aria-pressed'] === 'true'
}));`
	got := decodeAccountsRealmJSON(t, runAccountsRealmNode(t, body))
	if got["initial"] != "global" {
		t.Errorf("持久化初值 = %v，want global", got["initial"])
	}
	if got["invalid"] != "" {
		t.Errorf("非法持久化值 = %v，want 空串", got["invalid"])
	}
	if !boolField(t, got, "onlyGlobal") || !boolField(t, got, "invalidAll") {
		t.Error("持久化筛选 / 非法值回退行为不符合预期")
	}
	if pressed, ok := got["pressed"].([]any); !ok || len(pressed) != 3 ||
		pressed[0] != "false" || pressed[1] != "false" || pressed[2] != "true" {
		t.Errorf("持久化 aria-pressed = %v，want [false false true]", got["pressed"])
	}
}

// TestHTMLAccountRealmMarkup 结构契约：工具栏 / 组头 CSS 存在，账号表仍是 9 列，
// 组头用 9 个真实单元格（不用 colspan），移动端有对应的组头 / 筛选规则。
func TestHTMLAccountRealmMarkup(t *testing.T) {
	html := panelReadIndex(t)
	for _, want := range []string{
		`id="accRealmTabs"`, `class="acct-bar"`, `class="acct-actions"`,
		`data-realm=""`, `data-realm="cn"`, `data-realm="global"`,
		`id="accCntAll"`, `id="accCntCn"`, `id="accCntGl"`,
		`.acct-bar {`, `.grp-badge {`, `.gstat {`, `.grp-credits {`,
		`.acc tr.grp {`, `.acc.pool tbody tr.grp > th.grp-head {`,
		`--tbl-max-h: max(260px, calc(100vh - 380px))`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("index.html 缺少 %q", want)
		}
	}

	// 账号表仍是 9 列：组头必须用 9 个真实单元格，否则桌面固定布局会错列。
	start := strings.Index(html, `<table class="acc pool">`)
	if start < 0 {
		t.Fatal("找不到账号池表")
	}
	end := strings.Index(html[start:], `</table>`)
	if end < 0 {
		t.Fatal("账号池表没有闭合")
	}
	table := html[start : start+end]
	// 注意别用 "<th"：它会连 <thead> 一起数进去。
	if n := strings.Count(table, "<th "); n != 9 {
		t.Fatalf("账号表 thead 有 %d 个 th，want 9", n)
	}
	js, err := os.ReadFile("app.js")
	if err != nil {
		t.Fatal(err)
	}
	jsText := string(js)
	if !strings.Contains(jsText, `scope="rowgroup"`) {
		t.Fatal("组头缺少 th[scope=rowgroup] 语义")
	}
	// 组头必须是 9 个真实单元格（首列 th + 8 个空 td），不能用 colspan=9：
	// Chrome 的 table-layout:fixed 会把跨列单元格算进列宽，账号列被压成 ~49px。
	grpStart := strings.Index(jsText, "function acctGroupHeadHtml")
	grpEnd := strings.Index(jsText, "function layoutAcctGroupRows")
	if grpStart < 0 || grpEnd <= grpStart {
		t.Fatal("找不到 acctGroupHeadHtml / layoutAcctGroupRows")
	}
	grpSrc := jsText[grpStart:grpEnd]
	if strings.Contains(grpSrc, `colspan="`) {
		t.Fatal("组头仍在使用 colspan：会压窄 fixed 表格的账号列")
	}
	if !strings.Contains(grpSrc, `'<td></td>'.repeat(8)`) {
		t.Fatal("组头没有补齐 8 个空 td：表格列数会与 thead 不一致")
	}
	renderStart := strings.Index(jsText, "function renderAccounts")
	if renderStart < 0 || renderStart >= grpStart {
		t.Fatal("找不到 renderAccounts")
	}
	if !strings.Contains(jsText[renderStart:grpStart], "layoutAcctGroupRows()") {
		t.Fatal("renderAccounts 没有调用 layoutAcctGroupRows 量组头高度")
	}

	css, err := os.ReadFile("mobile.css")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`#accRealmTabs`, `.acc tr.grp`, `.acc tr.grp-empty`} {
		if !strings.Contains(string(css), want) {
			t.Errorf("mobile.css 缺少 %q", want)
		}
	}
}
