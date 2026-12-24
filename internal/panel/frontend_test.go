package panel

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

// TestAppJSSyntax app.js / mobile.js 必须能通过 JS 解析器语法校验。
//
// 为什么需要：两者都是 go:embed 进二进制的静态资源，Go 编译器不检查其内容——
// 一次对象字面量键名未加引号（Model_chat_GLM5.2 被解析成属性访问 + 数字字面量）
// 就让整个面板白屏，而所有 Go 测试依然全绿。此测试把语法校验前移到 CI。
// 无 node 环境时跳过（不阻塞无 Node 的构建机）。
func TestAppJSSyntax(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not available; skipping JS syntax check")
	}
	for _, name := range []string{"app.js", "mobile.js", "controls.js"} {
		path, err := filepath.Abs(name)
		if err != nil {
			t.Fatal(err)
		}
		out, err := exec.Command(node, "--check", path).CombinedOutput()
		if err != nil {
			t.Fatalf("%s syntax error:\n%s", name, out)
		}
	}
}

// TestIndexHTMLNoInlineScript index.html 不得含内联 <script> 块：
// 严格 CSP（script-src 'self'）会拦截内联脚本，页面将完全不可用。
// 外链形式 <script src="..."> 允许。
func TestIndexHTMLNoInlineScript(t *testing.T) {
	p := newTestPanel()
	rec := httptest.NewRecorder()
	p.ServeHTTP(rec, httptest.NewRequest("GET", "/panel/", nil))
	body := rec.Body.String()

	rest := body
	for {
		idx := strings.Index(rest, "<script")
		if idx < 0 {
			break
		}
		rest = rest[idx:]
		end := strings.Index(rest, ">")
		if end < 0 {
			break
		}
		tag := rest[:end+1]
		if !strings.Contains(tag, "src=") {
			t.Fatalf("index.html contains inline <script> (blocked by CSP): %s", tag)
		}
		rest = rest[end:]
	}
}

// TestAppJSTopLevelSmoke app.js 顶层求值冒烟（v1.11.3/1.11.4 两连炸后补的运行时闸门）：
// node + DOM 桩执行 app.js（含按 hash 落到各视图的 go() 顶层调用），抓 TDZ/
// ReferenceError 类运行时错误——Go 侧 frontend_test 不执行 JS，语法层检查对此全盲。
// 无 node 的环境跳过（CI/精简机不受影响）；harness 与 app.js 同判（app.js 顶层
// start() 的 setInterval 会让 node 事件循环不退出，故成功路径显式 exit(0)）。
func TestAppJSTopLevelSmoke(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed; JS smoke skipped")
	}
	harness := `const fs = require('fs');
const vm = require('vm');
const src = fs.readFileSync(process.argv[2], 'utf8');
const inert = new Proxy(function () {}, {
  get(t, k) { if (k === Symbol.toPrimitive) return () => ''; return inert; },
  set() { return true; },
  apply() { return inert; },
  construct() { return inert; },
  has() { return true; },
});
const sandbox = new Proxy({
  location: { hash: process.env.SMOKE_HASH || '#taskscenter' },
  history: { replaceState() {}, pushState() {} },
  // go() 里会有 setTimeout(go, ...) + window.scrollTo：真实浏览器都有，沙箱也补上，
  // 否则定时器一响就 TypeError（以前的 process.exit(0) 恰好把它盖住了）。
  scrollTo() {}, scrollY: 0, pageYOffset: 0,
  localStorage: { getItem: () => null, setItem() {} },
  navigator: { clipboard: { writeText: () => Promise.resolve() } },
  document: { querySelectorAll: () => [], querySelector: () => inert, getElementById: () => inert, addEventListener() {}, documentElement: inert, head: inert, body: inert, createElement: () => inert, cookie: '' },
  fetch: () => new Promise(() => {}),
  addEventListener() {}, removeEventListener() {},
  matchMedia: () => ({ matches: false, addEventListener() {} }),
  // mobile.js 顶层直接 new MutationObserver(...)（移动端表格字段名补标签）：
  // 该文件不在本沙箱内执行，但保留此桩，将来把 mobile.js 纳入冒烟时可直接复用。
  MutationObserver: class { constructor() {} observe() {} disconnect() {} takeRecords() { return []; } },
  setInterval, clearInterval, setTimeout, clearTimeout,
  console, JSON, Math, Date, Number, String, Boolean, Object, Array, Promise, Map, Set, RegExp, Error, TypeError, isNaN, parseInt, parseFloat, encodeURIComponent, decodeURIComponent, URL, Symbol, Proxy, Reflect,
}, { get(t, k) { return t[k]; }, has() { return true; } });
sandbox.window = sandbox; sandbox.globalThis = sandbox;
vm.createContext(sandbox);
try {
  vm.runInContext(src, sandbox, { filename: 'app.js' });
  // 等 stdout 刷新完再退出：stdout 是 Go 的管道，直接 process.exit() 可能丢输出。
  // 这里保持「立刻退出」的语义（app.js 还有 pending 定时器），只是把退出挂在写完之后。
  process.stdout.write('SMOKE OK\n', function () { process.exit(0); });
} catch (e) {
  const msg = 'SMOKE FAIL: ' + (e && e.stack ? e.stack : e).toString().split('\n').slice(0, 5).join('\n') + '\n';
  process.stdout.write(msg, function () { process.exit(1); });
}
`
	hf, err := os.CreateTemp(t.TempDir(), "smoke-*.cjs")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := hf.WriteString(harness); err != nil {
		t.Fatal(err)
	}
	hf.Close()
	for _, hash := range []string{"#taskscenter", "#accounts", "#usage", "#models", "#config", "#logs", "#packages", "#channel"} {
		cmd := exec.Command(node, hf.Name(), "app.js")
		cmd.Dir = "." // 测试工作目录 = internal/panel
		cmd.Env = append(os.Environ(), "SMOKE_HASH="+hash)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("app.js 顶层求值 %s 崩溃: %v\n%s", hash, err, out)
		}
		if !bytes.Contains(out, []byte("SMOKE OK")) {
			t.Fatalf("app.js smoke %s 未通过:\n%s", hash, out)
		}
	}
}

// 积分扣除维度的格式必须稳定，且缺样本/缺匹配 Token 时不能伪造比例。
func TestAppJSCreditDimensionFormatting(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed; credit formatting test skipped")
	}
	script := `const fs = require('fs');
const vm = require('vm');
const src = fs.readFileSync(process.argv[2], 'utf8');
	const start = src.indexOf('function trimFixed');
const end = src.indexOf('function usStat');
if (start < 0 || end < 0) throw new Error('credit helpers not found');
const ctx = { Number, String, RegExp };
vm.createContext(ctx);
vm.runInContext(
  src.slice(start, end) +
  '\nthis.fmtCredit=fmtCredit; this.fmtCreditRatio=fmtCreditRatio; this.fmtModelRate=fmtModelRate;',
  ctx
);
process.stdout.write(JSON.stringify({
  credit: ctx.fmtCredit(1.25),
  zero: ctx.fmtCredit(0),
  hundred: ctx.fmtCredit(100),
  ratio: ctx.fmtCreditRatio(12.5, 2, 400),
  noSamples: ctx.fmtCreditRatio(12.5, 0, 400),
  noTokens: ctx.fmtCreditRatio(12.5, 2, 0),
  rate: ctx.fmtModelRate('0.5'),
  noRate: ctx.fmtModelRate(''),
}));`
	f, err := os.CreateTemp(t.TempDir(), "credit-format-*.cjs")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(script); err != nil {
		t.Fatal(err)
	}
	f.Close()
	out, err := exec.Command(node, f.Name(), "app.js").CombinedOutput()
	if err != nil {
		t.Fatalf("credit formatting node test failed: %v\n%s", err, out)
	}
	const want = `{"credit":"1.25","zero":"0","hundred":"100","ratio":"12.5 / 1M","noSamples":"—","noTokens":"—","rate":"x0.5","noRate":"—"}`
	if strings.TrimSpace(string(out)) != want {
		t.Fatalf("credit formatting=%s want %s", out, want)
	}
}

// 模型限流时间必须同时支持上游 reset_at、网关 until 和无重置时间三种形态。
func TestAppJSRateLimitMeta(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed; rate limit formatting test skipped")
	}
	script := `const fs = require('fs');
const vm = require('vm');
const src = fs.readFileSync(process.argv[2], 'utf8');
const start = src.indexOf('function dur(');
const end = src.indexOf('function rateLimitRowsHtml');
if (start < 0 || end < 0) throw new Error('rate limit helpers not found');
const ctx = { Date, Number, String, Math };
vm.createContext(ctx);
vm.runInContext("'use strict';\n" + src.slice(start, end) + '\nthis.rateLimitMeta=rateLimitMeta;', ctx);
const now = new Date(2026, 8, 28, 14, 0, 0).getTime();
const reset = new Date(2026, 8, 28, 16, 0, 0).getTime();
const until = new Date(2026, 8, 28, 15, 0, 0).getTime();
const rate = ctx.rateLimitMeta({ model: 'glm-5.3', kind: 'rate_limit', reset_at: new Date(reset).toISOString(), until: new Date(until).toISOString() }, now);
const unavailable = ctx.rateLimitMeta({ model: 'missing', kind: 'model_unavailable', until: new Date(until).toISOString() }, now);
const unknown = ctx.rateLimitMeta({ model: 'glm-5.3', kind: 'rate_limit' }, now);
process.stdout.write(JSON.stringify({
  rate: rate.detail,
  unavailable: unavailable.detail,
  unknown: unknown.detail,
}));`
	f, err := os.CreateTemp(t.TempDir(), "rate-limit-format-*.cjs")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(script); err != nil {
		t.Fatal(err)
	}
	f.Close()
	out, err := exec.Command(node, f.Name(), "app.js").CombinedOutput()
	if err != nil {
		t.Fatalf("rate-limit formatting node test failed: %v\n%s", err, out)
	}
	// issue #171 问题二：until < resetAt 时主文字双时刻明示、倒计时跟随 until。
	const want = `{"rate":"网关 2026-09-28 15:00 起重试（剩余 1时00分） · 上游称 2026-09-28 16:00 恢复","unavailable":"预计 1时00分 后重试","unknown":"预计解封时间未知"}`
	if strings.TrimSpace(string(out)) != want {
		t.Fatalf("rate-limit formatting=%s want %s", out, want)
	}
}

// 请求记录行必须紧凑、可读，并带上调用来源（IP / UA）；来源缺失时以 — 兜底。
func TestAppJSRequestLogFormatting(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed; request log formatting test skipped")
	}
	script := `const fs = require('fs');
const vm = require('vm');
const src = fs.readFileSync(process.argv[2], 'utf8');
const escStart = src.indexOf('function esc(');
const escEnd = src.indexOf('function ago(');
const fmtStart = src.indexOf('function fmtTok(');
const fmtEnd = src.indexOf('function usStat(');
const stampStart = src.indexOf('function fmtStampShort');
const stampEnd = src.indexOf('function dtLocalValue');
const reqStart = src.indexOf('function requestLogText');
const reqEnd = src.indexOf('function fmtBytes');
if ([escStart, escEnd, fmtStart, fmtEnd, stampStart, stampEnd, reqStart, reqEnd].some(v => v < 0)) throw new Error('request log helpers not found');
const ctx = { Date, Number, String, Math, RegExp, isNaN };
vm.createContext(ctx);
vm.runInContext(
  src.slice(stampStart, stampEnd) + src.slice(escStart, escEnd) + src.slice(fmtStart, fmtEnd) + src.slice(reqStart, reqEnd) +
  '\nthis.requestLogText=requestLogText;this.sameModel=sameModel;',
  ctx
);
const time = new Date(2026, 8, 28, 14, 5, 6).toISOString();
const good = { time, status: 200, outcome: 'success', model: 'glm-5.3', account: '账号(uid8)', duration_ms: 1250, total_tokens: 2300, credit_known: true, credit: 0.12, request_id: 'req-1', client_ip: '203.0.113.7', user_agent: 'python-requests/2.31.0' };
const noSource = { ...good, request_id: 'req-3', client_ip: '', user_agent: '' };
const cached = { ...good, request_id: 'req-2', cache_hit_tokens: 2257, cache_miss_tokens: 43 };
const routed = { ...good, request_id: 'req-4', upstream_model: 'deepseek-v4.1-flash-economy' };
process.stdout.write(JSON.stringify({
  good: ctx.requestLogText(good),
  noSource: ctx.requestLogText(noSource),
  cached: ctx.requestLogText(cached),
  routed: ctx.requestLogText(routed),
  same1: ctx.sameModel('cn/deepseek-v4.1-flash', 'deepseek-v4-1-flash-261017'),
  same2: ctx.sameModel('cn/deepseek-v4.1-flash', 'deepseek-v4.1-flash-economy'),
}));`
	f, err := os.CreateTemp(t.TempDir(), "request-log-format-*.cjs")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(script); err != nil {
		t.Fatal(err)
	}
	f.Close()
	out, err := exec.Command(node, f.Name(), "app.js").CombinedOutput()
	if err != nil {
		t.Fatalf("request log formatting node test failed: %v\n%s", err, out)
	}
	text := "09-28 14:05:06 | 200 成功 | glm-5.3 | 账号(uid8) | 203.0.113.7 | python-requests/2.31.0 | 1.25s | 2.3k tok | 0.12 credit | req-1"
	noSource := "09-28 14:05:06 | 200 成功 | glm-5.3 | 账号(uid8) | — | — | 1.25s | 2.3k tok | 0.12 credit | req-3"
	cached := "09-28 14:05:06 | 200 成功 | glm-5.3 | 账号(uid8) | 203.0.113.7 | python-requests/2.31.0 | 1.25s | 2.3k tok | 0.12 credit | 命中 98.1% | req-2"
	routed := "09-28 14:05:06 | 200 成功 | glm-5.3 | 账号(uid8) | 203.0.113.7 | python-requests/2.31.0 | 1.25s | 2.3k tok | 0.12 credit | 实际 deepseek-v4.1-flash-economy | req-4"
	want := `{"good":` + strconv.Quote(text) + `,"noSource":` + strconv.Quote(noSource) + `,"cached":` + strconv.Quote(cached) +
		`,"routed":` + strconv.Quote(routed) + `,"same1":true,"same2":false}`
	if strings.TrimSpace(string(out)) != want {
		t.Fatalf("request log formatting=%s want %s", out, want)
	}
}

// 反代劣化看板「上游模型与不一致」：两个 tab 的表头/行/空态。
func TestAppJSChannelUpstreamsRender(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed; channel upstreams render test skipped")
	}
	script := `const fs = require('fs');
const vm = require('vm');
const src = fs.readFileSync(process.argv[2], 'utf8');
const start = src.indexOf('function renderChannelUpstreams');
const end = src.indexOf('/* renderChannelHealth 看板总装');
if (start < 0 || end < 0) throw new Error('renderChannelUpstreams not found');
const els = {};
function el(id) {
  if (!els[id]) els[id] = { innerHTML: '', textContent: '', classList: { toggle() {} }, querySelectorAll() { return []; } };
  return els[id];
}
const ctx = {
  Number, String, Math, Date, RegExp, chUpTab: null,
  $: el,
  esc: s => String(s == null ? '' : s),
  fmtTok: n => String(n),
  fmtRate: r => r ? Number(r).toFixed(1) + ' tok/s' : '—',
  fmtMs: ms => ms ? Math.round(ms) + 'ms' : '—',
  fmtStampShort: () => 'ts',
  parseAPITime: v => v,
};
vm.createContext(ctx);
vm.runInContext(src.slice(start, end) + '\nthis.render=renderChannelUpstreams;', ctx);
const data = {
  upstream_totals: { total: 4, labeled: 3, unknown: 1, economy: 2 },
  model_mismatch_totals: { total: 4, mismatch: 2, economy: 2, unknown: 1, groups: 1 },
  upstreams: [
    { model: 'deepseek-v4.1-flash-economy', requests: 2, share: 50, avg_tps: 75, slow_share: 50, tps_samples: 2, avg_ttfb_ms: 1500, last_at: '2026-12-03T10:00:00+08:00' },
    { model: '', requests: 1, share: 25, avg_tps: 0, slow_share: 0, tps_samples: 0, avg_ttfb_ms: 500, last_at: '2026-12-03T10:03:00+08:00' },
  ],
  model_mismatches: [
    { requested: 'cn/deepseek-v4.1-flash', actual: 'deepseek-v4.1-flash-economy', requests: 2, share_of_requested: 66.7, avg_tps: 75, slow_share: 50, tps_samples: 2, avg_ttfb_ms: 1500, last_at: '2026-12-03T10:00:00+08:00' },
  ],
};
ctx.render(data);
const diff = { head: els.dgUpHead.innerHTML, body: els.dgUpBody.innerHTML, note: els.dgUpNote.textContent };
ctx.chUpTab = 'dist';
ctx.render(data);
const dist = { head: els.dgUpHead.innerHTML, body: els.dgUpBody.innerHTML, note: els.dgUpNote.textContent };
process.stdout.write(JSON.stringify({ diff, dist }));`
	f, err := os.CreateTemp(t.TempDir(), "channel-upstreams-*.cjs")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(script); err != nil {
		t.Fatal(err)
	}
	f.Close()
	out, err := exec.Command(node, f.Name(), "app.js").CombinedOutput()
	if err != nil {
		t.Fatalf("channel upstreams render test failed: %v\n%s", err, out)
	}
	var got struct {
		Diff struct {
			Head string `json:"head"`
			Body string `json:"body"`
			Note string `json:"note"`
		} `json:"diff"`
		Dist struct {
			Head string `json:"head"`
			Body string `json:"body"`
			Note string `json:"note"`
		} `json:"dist"`
	}
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"请求模型", "实际模型", "deepseek-v4.1-flash-economy", "75.0 tok/s", "50.0%", "66.7%", "1500ms", "降级"} {
		if !strings.Contains(got.Diff.Body+got.Diff.Head, want) {
			t.Errorf("diff tab missing %q:\nhead=%s\nbody=%s", want, got.Diff.Head, got.Diff.Body)
		}
	}
	for _, want := range []string{"不一致 2", "economy 2"} {
		if !strings.Contains(got.Diff.Note, want) {
			t.Errorf("diff note missing %q: %s", want, got.Diff.Note)
		}
	}
	for _, want := range []string{"上游模型", "未标注", "50.0%"} {
		if !strings.Contains(got.Dist.Body+got.Dist.Head, want) {
			t.Errorf("dist tab missing %q:\nhead=%s\nbody=%s", want, got.Dist.Head, got.Dist.Body)
		}
	}
}

// 积分历史区块：变动列 +N / −N（U+2212）、余额千分位、空列表提示。
func TestAppJSCreditHistoryFormatting(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed; credit history formatting test skipped")
	}
	script := `const fs = require('fs');
const vm = require('vm');
const src = fs.readFileSync(process.argv[2], 'utf8');
const start = src.indexOf('function creditNum');
const end = src.indexOf('function renderCreditHistory');
const stampStart = src.indexOf('function fmtStampShort');
const stampEnd = src.indexOf('function dtLocalValue');
if (start < 0 || end < 0 || stampStart < 0 || stampEnd < 0) throw new Error('credit history helpers not found');
const ctx = { Date, Number, String, Math, RegExp, isNaN };
vm.createContext(ctx);
vm.runInContext(
  src.slice(stampStart, stampEnd) + src.slice(start, end) +
  '\nthis.creditEntryText=creditEntryText;this.creditHistoryNote=creditHistoryNote;',
  ctx
);
const time = new Date(2026, 8, 28, 14, 5, 6).toISOString();
process.stdout.write(JSON.stringify({
  gain: ctx.creditEntryText({ time, uid: '89374120', account: '小明', delta: 100, before: 1300, after: 1400 }),
  loss: ctx.creditEntryText({ time, uid: '89374120', account: '', delta: -30, before: 1400, after: 1370 }),
  note: ctx.creditHistoryNote([{ delta: 1300 }, { delta: -60 }]),
  empty: ctx.creditHistoryNote([]),
}));`
	f, err := os.CreateTemp(t.TempDir(), "credit-history-format-*.cjs")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(script); err != nil {
		t.Fatal(err)
	}
	f.Close()
	out, err := exec.Command(node, f.Name(), "app.js").CombinedOutput()
	if err != nil {
		t.Fatalf("credit history formatting node test failed: %v\n%s", err, out)
	}
	gain := "09-28 14:05:06 | 小明 | +100 | 1,400 | 余额 1,300 → 1,400"
	loss := "09-28 14:05:06 | 89374120 | −30 | 1,370 | 余额 1,400 → 1,370"
	want := `{"gain":` + strconv.Quote(gain) + `,"loss":` + strconv.Quote(loss) +
		`,"note":"2 条 · 净 +1,240","empty":"暂无积分变动记录"}`
	if strings.TrimSpace(string(out)) != want {
		t.Fatalf("credit history formatting=%s want %s", out, want)
	}
}

// 请求记录筛选：IP / UA / 模型 / 账号 / 请求 ID 的包含匹配（空格分词 AND）+ 结果精确匹配。
func TestAppJSRequestMatch(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed; request filter test skipped")
	}
	script := `const fs = require('fs');
const vm = require('vm');
const src = fs.readFileSync(process.argv[2], 'utf8');
const start = src.indexOf('function reqMatch');
const end = src.indexOf('function reqOutcomeTag');
if (start < 0 || end < 0) throw new Error('reqMatch not found');
const ctx = {};
vm.createContext(ctx);
vm.runInContext(src.slice(start, end) + '\nthis.reqMatch=reqMatch;', ctx);
const base = { outcome: 'success', client_ip: '203.0.113.7', user_agent: 'python-requests/2.31.0', model: 'cn:glm-5.3', account: '示例(uid8)', request_id: 'req-1' };
const other = { outcome: 'http_error', client_ip: '198.51.100.4', user_agent: 'Mozilla/5.0 Chrome/120', model: 'global:hy3', account: '甲(uid9)', request_id: 'req-2' };
const rows = [base, other];
const pick = f => rows.filter(e => ctx.reqMatch(e, f)).map(e => e.request_id);
process.stdout.write(JSON.stringify({
  all: pick({ q: '', outcome: '' }),
  byIP: pick({ q: '203.0.113', outcome: '' }),
  byUA: pick({ q: 'chrome/120', outcome: '' }),
  byModel: pick({ q: 'glm', outcome: '' }),
  multiKw: pick({ q: 'glm success', outcome: '' }),
  multiMiss: pick({ q: 'glm chrome', outcome: '' }),
  byOutcome: pick({ q: '', outcome: 'http_error' }),
  combined: pick({ q: '198.51', outcome: 'http_error' }),
}));`
	f, err := os.CreateTemp(t.TempDir(), "request-filter-*.cjs")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(script); err != nil {
		t.Fatal(err)
	}
	f.Close()
	out, err := exec.Command(node, f.Name(), "app.js").CombinedOutput()
	if err != nil {
		t.Fatalf("request filter node test failed: %v\n%s", err, out)
	}
	// q 对 outcome 不参与匹配（outcome 有独立下拉），multiKw 里的 success 命中不了任何字段。
	const want = `{"all":["req-1","req-2"],"byIP":["req-1"],"byUA":["req-2"],"byModel":["req-1"],"multiKw":[],"multiMiss":[],"byOutcome":["req-2"],"combined":["req-2"]}`
	if strings.TrimSpace(string(out)) != want {
		t.Fatalf("request filter=%s want %s", out, want)
	}
}

// 模型按条件查询：域 / 能力 / 档位 / 价格 / 关键词，以及倍率、上下文、输出排序。
func TestAppJSModelFilter(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed; model filter test skipped")
	}
	script := `const fs = require('fs');
const vm = require('vm');
const src = fs.readFileSync(process.argv[2], 'utf8');
const start = src.indexOf('function mdRateValue');
const end = src.indexOf('function mdItemHtml');
if (start < 0 || end < 0) throw new Error('model filter helpers not found');
const ctx = { Number, String, Array, Object, isFinite, parseFloat };
vm.createContext(ctx);
vm.runInContext(src.slice(start, end) + '\nthis.mdMatch=mdMatch; this.mdSortList=mdSortList; this.mdRateValue=mdRateValue;', ctx);
const models = [
  { id: 'cn:glm-5.2', name: 'GLM-5.2', vendor: 'Zhipu', tags: ['视觉'], supports_tool_call: true, supports_images: true, supports_reasoning: true, can_disable_thinking: true, supported_efforts: ['high', 'xhigh'], default_effort: 'high', is_default: false, credits: '0.79', promo_factor: 0.5, promo_credits: '0.40', promo_label: '夜间折扣', context_length: 1000000, max_output_tokens: 131000 },
  { id: 'cn:hy3', name: 'Hy3', supports_tool_call: true, supports_images: true, supports_reasoning: true, can_disable_thinking: false, supported_efforts: ['low', 'high'], default_effort: 'high', is_default: false, credits: '0', promo_factor: 0, promo_credits: '0', promo_label: '限时免费', context_length: 192000, max_output_tokens: 64000 },
  { id: 'global:hy3', name: 'Hy3 Global', supports_tool_call: false, supports_images: false, supports_reasoning: false, supported_efforts: [], is_default: false, credits: '0.11', context_length: 1000000, max_output_tokens: 393000 },
  { id: 'cn:auto', name: 'Auto', supports_tool_call: true, supports_images: true, supports_reasoning: true, is_default: true, credits: null, context_length: 256000, max_output_tokens: 32000 },
];
const ids = list => list.map(m => m.id);
const filter = f => ids(ctx.mdSortList(models.filter(m => ctx.mdMatch(m, f)), f));
process.stdout.write(JSON.stringify({
  all: ids(models),
  realm: filter({ realm: 'cn' }),
  tool: filter({ cap: 'tool' }),
  vision: filter({ cap: 'vision' }),
  reasoning: filter({ cap: 'reasoning' }),
  isDefault: filter({ cap: 'default' }),
  effortOff: filter({ effort: 'off' }),
  effortLow: filter({ effort: 'low' }),
  free: filter({ promo: 'free' }),
  promo: filter({ promo: 'promo' }),
  discount: filter({ promo: 'discount' }),
  q: filter({ q: 'glm zhipu' }),
  qMiss: filter({ q: 'glm nosuch' }),
  sortRate: filter({ sort: 'rate' }),
  sortContext: filter({ sort: 'context' }),
  sortOutput: filter({ sort: 'output' }),
  sortName: filter({ sort: 'name' }),
  rateFree: ctx.mdRateValue(models[1]),
  rateMissing: ctx.mdRateValue(models[3]),
}));`
	f, err := os.CreateTemp(t.TempDir(), "model-filter-*.cjs")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(script); err != nil {
		t.Fatal(err)
	}
	f.Close()
	out, err := exec.Command(node, f.Name(), "app.js").CombinedOutput()
	if err != nil {
		t.Fatalf("model filter node test failed: %v\n%s", err, out)
	}
	const want = `{"all":["cn:glm-5.2","cn:hy3","global:hy3","cn:auto"],` +
		`"realm":["cn:glm-5.2","cn:hy3","cn:auto"],` +
		`"tool":["cn:glm-5.2","cn:hy3","cn:auto"],` +
		`"vision":["cn:glm-5.2","cn:hy3","cn:auto"],` +
		`"reasoning":["cn:glm-5.2","cn:hy3","cn:auto"],` +
		`"isDefault":["cn:auto"],` +
		`"effortOff":["cn:glm-5.2"],` +
		`"effortLow":["cn:hy3"],` +
		`"free":["cn:hy3"],` +
		`"promo":["cn:glm-5.2","cn:hy3"],` +
		`"discount":["cn:glm-5.2"],` +
		`"q":["cn:glm-5.2"],` +
		`"qMiss":[],` +
		`"sortRate":["cn:hy3","global:hy3","cn:glm-5.2","cn:auto"],` +
		`"sortContext":["cn:glm-5.2","global:hy3","cn:auto","cn:hy3"],` +
		`"sortOutput":["global:hy3","cn:glm-5.2","cn:hy3","cn:auto"],` +
		`"sortName":["cn:auto","cn:glm-5.2","cn:hy3","global:hy3"],` +
		`"rateFree":0,"rateMissing":null}`
	if strings.TrimSpace(string(out)) != want {
		t.Fatalf("model filter=%s\nwant %s", out, want)
	}
}

// Global 模型可用性标签：模型锁优先于最近请求；无本地证据时保持“待验证”，
// 不能把上游目录里出现模型误判为当前账号有权限。
func TestAppJSModelAvailability(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed; model availability test skipped")
	}
	script := `const fs = require('fs');
const vm = require('vm');
const src = fs.readFileSync(process.argv[2], 'utf8');
// 切片起点用 mdSplitId：可用性判定依赖它解析 cn:/cn/ 两种写法，必须一起进沙箱。
const start = src.indexOf('function mdSplitId');
const end = src.indexOf('function mdItemHtml');
if (start < 0 || end < 0) throw new Error('model availability helpers not found');
const ctx = { esc: s => String(s) };
vm.createContext(ctx);
vm.runInContext(src.slice(start, end) + '\nthis.mdAvailabilityOf=mdAvailabilityOf; this.mdAvailabilityTag=mdAvailabilityTag;', ctx);
const model = id => ({ id });
const state = (m, locks, recent) => ctx.mdAvailabilityOf(m, locks, recent).key;
const success = [{ model: 'global:ok', status: 200, outcome: 'success', time: '2026-10-18T12:00:00Z' }];
ctx.mdLocks = [{ realm: 'global', model: 'gpt-5.6-sol', state: 'locked', reason: '11158 model not allowed for account type' }];
ctx.mdRecent = [];
const deniedTag = ctx.mdAvailabilityTag(model('global:gpt-5.6-sol'));
process.stdout.write(JSON.stringify({
  cn: ctx.mdAvailabilityOf(model('cn:glm-5.3'), [], []),
  unknown: state(model('global:unknown'), [], []),
  denied: state(model('global:gpt-5.6-sol'), [{ realm: 'global', model: 'gpt-5.6-sol', state: 'locked', reason: '11158 model not allowed for account type' }], []),
  missing: state(model('global:auto-chat'), [{ realm: 'global', model: 'auto-chat', state: 'locked', reason: '11102 service info not found' }], []),
  partial: state(model('global:glm-5.3'), [{ realm: 'global', model: 'glm-5.3', state: 'partial', reason: '6004 model rate limit' }], []),
  starved: state(model('global:glm-5.3'), [{ realm: 'global', model: 'glm-5.3', state: 'starved' }], []),
  rate: state(model('global:glm-5.3'), [], [{ model: 'global:glm-5.3', status: 429 }]),
  upstream: state(model('global:glm-5.3'), [], [{ model: 'global:glm-5.3', status: 503 }]),
  ok: state(model('global:ok'), [], success),
  deniedTag: deniedTag.includes('无权限') && deniedTag.includes('tag bad'),
}));`
	f, err := os.CreateTemp(t.TempDir(), "model-availability-*.cjs")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(script); err != nil {
		t.Fatal(err)
	}
	f.Close()
	out, err := exec.Command(node, f.Name(), "app.js").CombinedOutput()
	if err != nil {
		t.Fatalf("model availability node test failed: %v\n%s", err, out)
	}
	const want = `{"cn":null,"unknown":"unknown","denied":"denied","missing":"missing","partial":"partial","starved":"starved","rate":"rate","upstream":"upstream","ok":"ok","deniedTag":true}`
	if strings.TrimSpace(string(out)) != want {
		t.Fatalf("model availability=%s want %s", out, want)
	}
}

// 用量时序图的柱体类名不得叫 bar：账号池的积分条是 .bar{height:3px}，而 SVG2 里
// height 是 rect 的 CSS 几何属性——同名类会把每根柱子压成 3px 高，图看起来"没数据"。
// 这个坑只能在浏览器里看出来，所以在这里钉住类名。
func TestAppJSUsageChartBarClass(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed; usage chart test skipped")
	}
	script := `const fs = require('fs');
const vm = require('vm');
const src = fs.readFileSync(process.argv[2], 'utf8');
const start = src.indexOf('function parsePointTime');
const end = src.indexOf('function fmtTokTip');
const escStart = src.indexOf('function esc(');
const escEnd = src.indexOf('function ago(');
const fmtStart = src.indexOf('function fmtTok(');
const fmtEnd = src.indexOf('function usStat(');
if ([start, end, escStart, escEnd, fmtStart, fmtEnd].some(v => v < 0)) throw new Error('usage chart helpers not found');
const host = { innerHTML: '', textContent: '' };
const ctx = {
  Date, Number, String, Math, RegExp, isNaN, Set, Array, Object, Infinity,
  document: { getElementById: () => host },
  $: () => host,
};
vm.createContext(ctx);
vm.runInContext(src.slice(escStart, escEnd) + src.slice(fmtStart, fmtEnd) + src.slice(start, end) +
  '\nthis.renderUsageChart=renderUsageChart;', ctx);
const series = [
  { t: '2026-09-30T09', scope: 'hour', prompt_tokens: 35, completion_tokens: 16, total_tokens: 51, requests: 1 },
  { t: '2026-09-30T11', scope: 'hour', prompt_tokens: 978324, completion_tokens: 20621, total_tokens: 998945, requests: 39 },
  { t: '2026-09-30T13', scope: 'hour', prompt_tokens: 27400952, completion_tokens: 104913, total_tokens: 27505865, requests: 200 },
];
ctx.renderUsageChart(series);
const svg = host.innerHTML;
process.stdout.write(JSON.stringify({
  hasUsbar: svg.includes('class="usbar"'),
  hasBareBar: /class="bar"/.test(svg),
  hasGradient: svg.includes('usGradP') && svg.includes('usGradC'),
  barCount: (svg.match(/class="usbar"/g) || []).length,
  hasPeak: svg.includes('峰值'),
  hasAvg: svg.includes('均值'),
  emptyState: (function () { ctx.renderUsageChart([]); return host.innerHTML.includes('us-empty'); })(),
}));`
	f, err := os.CreateTemp(t.TempDir(), "usage-chart-*.cjs")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(script); err != nil {
		t.Fatal(err)
	}
	f.Close()
	out, err := exec.Command(node, f.Name(), "app.js").CombinedOutput()
	if err != nil {
		t.Fatalf("usage chart node test failed: %v\n%s", err, out)
	}
	const want = `{"hasUsbar":true,"hasBareBar":false,"hasGradient":true,"barCount":6,"hasPeak":false,"hasAvg":false,"emptyState":true}`
	if strings.TrimSpace(string(out)) != want {
		t.Fatalf("usage chart=%s\nwant %s", out, want)
	}
}

// 时间范围控件：预设 → 查询参数的映射。要点：
//   - 「今天」必须发浏览器本地时区的 00:00（服务端时区未必一致），且不带 to；
//   - 滚动预设 rolling=true 发 hours（服务端整点对齐），rolling=false 折算成 from；
//   - 「全部历史」两者都不发；「自定义」发用户挑的 from/to。
func TestAppJSTimeRangeQuery(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed; time range test skipped")
	}
	script := `const fs = require('fs');
const vm = require('vm');
const src = fs.readFileSync(process.argv[2], 'utf8');
const start = src.indexOf('const TRANGE_PRESETS');
const end = src.indexOf('function rateLimitMeta');
if (start < 0 || end < 0 || end < start) throw new Error('trange helpers not found');
const host = { innerHTML: '' };
const ctx = {
  Date, Number, String, Math, Map, Array, Object, isNaN, URLSearchParams,
  document: { getElementById: () => host },
  $: () => host,
  esc: s => String(s == null ? '' : s),
};
vm.createContext(ctx);
vm.runInContext(src.slice(start, end) +
  '\nthis.trangeState=trangeState; this.trangeQuery=trangeQuery; this.trangeLabel=trangeLabel; this.trangeMidnight=trangeMidnight;', ctx);
const q = (preset, rolling) => {
  ctx.trangeState('t').preset = preset;
  return ctx.trangeQuery('t', rolling).toString();
};
const secOf = d => String(Math.floor(d.getTime() / 1000));
const approx = (qs, wantSec) => {
  const m = /(?:^|&)from=(\d+)/.exec(qs);
  return m && Math.abs(Number(m[1]) - wantSec) < 120;
};
const now = Date.now();
const todayQ = q('today', true);
process.stdout.write(JSON.stringify({
  todayIsMidnight: todayQ === 'from=' + secOf(ctx.trangeMidnight()),
  todayNoTo: !/to=/.test(todayQ),
  rolling24: q('24', true),
  rolling72: q('72', true),
  rolling0: q('0', true),
  log0: q('0', false),
  log24From: approx(q('24', false), Math.floor((now - 24 * 3600e3) / 1000)),
  log24HasHours: /hours=/.test(q('24', false)),
  log7dFrom: approx(q('168', false), Math.floor((now - 168 * 3600e3) / 1000)),
  custom: (function () {
    const st = ctx.trangeState('t');
    st.preset = 'custom';
    st.from = new Date(2026, 8, 30, 9, 0, 0);
    st.to = new Date(2026, 8, 30, 18, 30, 0);
    return ctx.trangeQuery('t', true).toString();
  })(),
  labelCustom: ctx.trangeLabel('t'),
  labelToday: (function () { ctx.trangeState('t').preset = 'today'; return ctx.trangeLabel('t'); })(),
}));`
	f, err := os.CreateTemp(t.TempDir(), "trange-*.cjs")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(script); err != nil {
		t.Fatal(err)
	}
	f.Close()
	out, err := exec.Command(node, f.Name(), "app.js").CombinedOutput()
	if err != nil {
		t.Fatalf("time range node test failed: %v\n%s", err, out)
	}
	local := func(h, m int) string {
		return strconv.FormatInt(time.Date(2026, 9, 30, h, m, 0, 0, time.Local).Unix(), 10)
	}
	want := `{"todayIsMidnight":true,"todayNoTo":true,` +
		// rolling0 必须是 "hours=0"（显式全部历史）。此前期望值是空串——那恰好把
		// issue #121 的错误行为固化成了断言：空 query 会被后端的 72 小时缺省接管，
		// 于是「全部历史」显示成「近 3 天」。
		// log0 仍为空：请求记录端点没有缺省窗口，不传 from/to 就是全部历史。
		`"rolling24":"hours=24","rolling72":"hours=72","rolling0":"hours=0","log0":"",` +
		`"log24From":true,"log24HasHours":false,"log7dFrom":true,` +
		`"custom":"from=` + local(9, 0) + `&to=` + local(18, 30) + `",` +
		`"labelCustom":"9-30 09:00 → 9-30 18:30","labelToday":"今天"}`
	if strings.TrimSpace(string(out)) != want {
		t.Fatalf("time range=%s\nwant %s", out, want)
	}
}

// 配置表单与 CFG_MAP 必须一一对应，且面板声称"可在线改"的热生效键必须真的
// 出现在表单里。
//
// 为什么需要：`logging.request_client_info` 曾经在表单里存在过，后来在某次改动中
// 被连带删掉，而 Go 侧的配置键、livecfg 热生效通路、README 的描述都还在——面板
// 少了一个开关而 Go 测试全绿，只有人肉点开配置页才会发现。这里把"表单字段 ↔
// CFG_MAP"与"关键热改键必须在表单里"两条都钉住。
func TestConfigFormMatchesCFGMap(t *testing.T) {
	src, err := os.ReadFile("app.js")
	if err != nil {
		t.Fatal(err)
	}
	js := string(src)
	htmlBytes, err := os.ReadFile("index.html")
	if err != nil {
		t.Fatal(err)
	}
	html := string(htmlBytes)

	// CFG_MAP 块（下面两条检查共用）。
	mapBlock := js[strings.Index(js, "const CFG_MAP = {"):]
	mapBlock = mapBlock[:strings.Index(mapBlock, "\n};")]
	// 不能按行首匹配：CFG_MAP 里多个键写在同一行（`a: [...], b: [...]`），只有行首
	// 那个带换行缩进。按「前面是行首或分隔符」判定才不漏。
	inMap := func(name string) bool {
		return regexp.MustCompile(`(?:^|[\s,{])` + regexp.QuoteMeta(name) + `:\s*\[`).MatchString(mapBlock)
	}

	// 1) 表单里的每个 name 都要有 CFG_MAP 条目（否则收集/回填都拿不到它）。
	cfgIdx := strings.Index(html, `<form id="cfgForm"`)
	if cfgIdx < 0 {
		t.Fatal("missing <form id=\"cfgForm\">")
	}
	form := html[cfgIdx:]
	if gt := strings.Index(form, ">"); gt >= 0 {
		form = form[gt+1:]
	}
	form = form[:strings.Index(form, "</form>")]
	names := map[string]bool{}
	for _, m := range regexp.MustCompile(`name="([a-z_0-9]+)"`).FindAllStringSubmatch(form, -1) {
		names[m[1]] = true
	}
	if len(names) == 0 {
		t.Fatal("未从配置表单解析出任何 name 字段")
	}
	for n := range names {
		if !inMap(n) {
			t.Errorf("表单字段 %q 在 CFG_MAP 里没有条目（保存时会被静默丢弃）", n)
		}
	}

	// 2) CFG_MAP 里的每个键都要在表单里有控件（否则回填/保存是空转）。
	for _, m := range regexp.MustCompile(`(?:^|[\s,{])([a-z_0-9]+):\s*\[`).FindAllStringSubmatch(mapBlock, -1) {
		if !names[m[1]] {
			t.Errorf("CFG_MAP 键 %q 在配置表单里没有对应控件", m[1])
		}
	}

	// 3) 明确断言这一个键：后端有配置项、README 说面板可改，UI 不能少。
	if !strings.Contains(js, "request_client_info: ['logging', 'request_client_info']") {
		t.Error("CFG_MAP 缺 request_client_info 条目")
	}
	if !names["request_client_info"] {
		t.Error("配置表单缺「记录调用来源」开关（logging.request_client_info）")
	}
}

// 同到期时间按面额降序；其余未用完包与零/负余额包分别聚合。
func TestAppJSDetailGroups(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed; detail groups test skipped")
	}
	script := `const fs = require('fs');
const vm = require('vm');
const src = fs.readFileSync(process.argv[2], 'utf8');
const start = src.indexOf('const PK_DEFAULT_DETAIL_LIMIT');
const end = src.indexOf('function renderPackages');
if (start < 0 || end < 0) throw new Error('detail group functions not found');
const ctx = { Date, Math, Number, String, Map, Array, Object, isFinite };
vm.createContext(ctx);
vm.runInContext(src.slice(start, end) + '\nthis.pkDetailGroups = pkDetailGroups; this.pkDetailLimit = pkDetailLimit;', ctx);
const input = [
  { id: 'small-late', size: 100, remain: 1, expires_at: 400 },
  { id: 'zero-early-b', size: 200, remain: 0, expires_at: 200 },
  { id: 'small-early', size: 100, remain: 2, expires_at: 200 },
  { id: 'large-unknown', size: 300, remain: 3, end_time: '' },
  { id: 'zero-early-a', size: 200, remain: -1, expires_at: 200 },
  { id: 'small-unknown', size: 100, remain: 1, end_time: '' },
  { id: 'large-early', size: 300, remain: 4, expires_at: 200 },
  { id: 'zero-late', size: 300, remain: 0, expires_at: 300 },
];
const before = input.map(p => p.id).join(',');
const out = ctx.pkDetailGroups(input, 2);
process.stdout.write(JSON.stringify({
  visible: out.visible.map(p => p.id),
  rest: out.rest.map(p => p.id),
  used: out.used.map(p => p.id),
  restSize: out.restSize,
  restRemain: out.restRemain,
  usedSize: out.usedSize,
  defaultLimit: ctx.pkDetailLimit({}),
  configuredLimit: ctx.pkDetailLimit({ panel: { package_detail_limit: 7 } }),
  unchanged: input.map(p => p.id).join(',') === before,
}));`
	f, err := os.CreateTemp(t.TempDir(), "detail-groups-*.cjs")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(script); err != nil {
		t.Fatal(err)
	}
	f.Close()
	out, err := exec.Command(node, f.Name(), "app.js").CombinedOutput()
	if err != nil {
		t.Fatalf("detail groups node test failed: %v\n%s", err, out)
	}
	const want = `{"visible":["large-early","small-early"],"rest":["small-late","large-unknown","small-unknown"],"used":["zero-early-b","zero-early-a","zero-late"],"restSize":500,"restRemain":5,"usedSize":700,"defaultLimit":5,"configuredLimit":7,"unchanged":true}`
	if strings.TrimSpace(string(out)) != want {
		t.Fatalf("detail groups=%s want %s", out, want)
	}
}

// 精确剩余天数聚合、账号内按总余额钳制、无到期批次不进入图表。
func TestAppJSExpirySummary(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed; expiry summary test skipped")
	}
	script := `const fs = require('fs');
const vm = require('vm');
const src = fs.readFileSync(process.argv[2], 'utf8');
const start = src.indexOf('const PK_ACCOUNT_COLORS');
const end = src.indexOf('function renderExpiryDistribution');
if (start < 0 || end < 0) throw new Error('expiry summary functions not found');
const ctx = { Date, Math, Number, String, Map, Array, Object, isFinite };
vm.createContext(ctx);
vm.runInContext(src.slice(start, end) + '\nthis.summarizeCreditDays = summarizeCreditDays; this.pkAccountColorMap = pkAccountColorMap;', ctx);
const day = 86400000, now = 100000;
const out = ctx.summarizeCreditDays([
  { uid: 'a', remain: 100, packages: [
    { name: 'soon-a', remain: 30, expires_at: now + day },
    { name: 'later', remain: 70, expires_at: now + 7 * day },
  ] },
  { uid: 'b', remain: 55, packages: [
    { name: 'soon-b', remain: 20, expires_at: now + day },
    { name: 'unknown', remain: 5, end_time: '' },
  ] },
  { uid: 'err', error: 'offline' },
], now);
process.stdout.write(JSON.stringify({
  rows: out.rows.map(row => ({ days: row.days, credits: row.credits })),
  accountCount: out.accountCount,
  unavailable: out.unavailable,
  colorA: ctx.pkAccountColorMap([{ uid: 'b' }, { uid: 'a' }]).get('a'),
  colorB: ctx.pkAccountColorMap([{ uid: 'a' }, { uid: 'b' }]).get('b'),
}));`
	f, err := os.CreateTemp(t.TempDir(), "expiry-*.cjs")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(script); err != nil {
		t.Fatal(err)
	}
	f.Close()
	out, err := exec.Command(node, f.Name(), "app.js").CombinedOutput()
	if err != nil {
		t.Fatalf("expiry summary node test failed: %v\n%s", err, out)
	}
	const want = `{"rows":[{"days":1,"credits":50},{"days":7,"credits":70}],"accountCount":3,"unavailable":1,"colorA":"var(--chart-1)","colorB":"var(--chart-2)"}`
	if strings.TrimSpace(string(out)) != want {
		t.Fatalf("expiry summary=%s want %s", out, want)
	}
}

// TestAppJSCollectConfigClearable 钉住 collectConfig 的空串语义。
//
// 覆盖型字段（user_agent / prompt_file）空串必须照发：漏发会让面板显示"已保存"
// 而 config.json 里的值没变（issue #102 附带发现 2）。
//
// 同时钉住反面：其余文本字段空串仍然不下发。这条同样重要——若哪天为了修上面那个
// 问题改成"所有空串都发"，表单里任何一个没填的框都会变成"请清空"，静默抹掉配置。
func TestAppJSCollectConfigClearable(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed; collectConfig test skipped")
	}
	script := `const fs = require('fs');
const vm = require('vm');
const src = fs.readFileSync(process.argv[2], 'utf8');
const start = src.indexOf('const CFG_MAP');
const end = src.indexOf('/* Go 时长字段即时校验');
if (start < 0 || end < 0 || end < start) throw new Error('collectConfig region not found');
const mk = v => ({ type: 'text', value: v });
const cfgForm = { elements: {
  listen: mk(''),
  user_agent: mk(''),
  prompt_file: mk(''),
  quiet_hours: mk(''),
  checkin_hours: mk(''),
}};
const ctx = {
  Date, Number, String, Math, Map, Array, Object, isNaN, URLSearchParams, Set,
  document: { getElementById: id => (id === 'cfgForm' ? cfgForm : null) },
  $: id => (id === 'cfgForm' ? cfgForm : null),
};
vm.createContext(ctx);
vm.runInContext(src.slice(start, end) + '\nthis.collectConfig = collectConfig;', ctx);
const out = ctx.collectConfig();
const has = (o, k) => Object.prototype.hasOwnProperty.call(o || {}, k);
process.stdout.write(JSON.stringify([
  has(out.upstream, 'user_agent'), (out.upstream || {}).user_agent,
  has(out.prompt, 'file'), (out.prompt || {}).file,
  has(out.schedule, 'quiet_hours'), (out.schedule || {}).quiet_hours,
  has(out, 'listen'),
  has(out.schedule, 'checkin_hours'),
  has(out, 'api_key')
]));`
	f, err := os.CreateTemp(t.TempDir(), "cfgc-*.cjs")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(script); err != nil {
		t.Fatal(err)
	}
	f.Close()
	out, err := exec.Command(node, f.Name(), "app.js").CombinedOutput()
	if err != nil {
		t.Fatalf("collectConfig node test failed: %v\n%s", err, out)
	}
	// [user_agent 已发, 其值, prompt.file 已发, 其值, quiet_hours 已发, 其值, listen 未发, checkin_hours 未发, 不含 api_key]
	const want = `[true,"",true,"",true,"",false,false,false]`
	if strings.TrimSpace(string(out)) != want {
		t.Fatalf("collectConfig=%s want %s", strings.TrimSpace(string(out)), want)
	}
}

// TestAppJSCollectConfigQuietHoursString 回归：非空 quiet_hours（如 "00:00-08:00"）
// 必须按字符串透传给后端，不能被 *_hours 整点数组分支拆成 [NaN]；整点字段仍正常转数字数组。
func TestAppJSCollectConfigQuietHoursString(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed; collectConfig quiet_hours test skipped")
	}
	script := `const fs = require('fs');
const vm = require('vm');
const src = fs.readFileSync(process.argv[2], 'utf8');
const start = src.indexOf('const CFG_MAP');
const end = src.indexOf('/* Go 时长字段即时校验');
if (start < 0 || end < 0 || end < start) throw new Error('collectConfig region not found');
const mk = v => ({ type: 'text', value: v });
const cfgForm = { elements: {
  quiet_hours: mk('00:00-08:00'),
  checkin_hours: mk('9, 21'),
}};
const ctx = {
  Date, Number, String, Math, Map, Array, Object, isNaN, URLSearchParams, Set,
  document: { getElementById: id => (id === 'cfgForm' ? cfgForm : null) },
  $: id => (id === 'cfgForm' ? cfgForm : null),
};
vm.createContext(ctx);
vm.runInContext(src.slice(start, end) + '\nthis.collectConfig = collectConfig;', ctx);
const out = ctx.collectConfig();
process.stdout.write(JSON.stringify({
  quiet_type: typeof ((out.schedule || {}).quiet_hours),
  quiet_val: (out.schedule || {}).quiet_hours,
  checkin_hours: (out.schedule || {}).checkin_hours,
}));`
	f, err := os.CreateTemp(t.TempDir(), "cfgq-*.cjs")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(script); err != nil {
		t.Fatal(err)
	}
	f.Close()
	out, err := exec.Command(node, f.Name(), "app.js").CombinedOutput()
	if err != nil {
		t.Fatalf("collectConfig quiet_hours node test failed: %v\n%s", err, out)
	}
	const want = `{"quiet_type":"string","quiet_val":"00:00-08:00","checkin_hours":[9,21]}`
	if strings.TrimSpace(string(out)) != want {
		t.Fatalf("collectConfig=%s want %s", strings.TrimSpace(string(out)), want)
	}
}

// TestAppJSExpirySortedByExpiry 到期提醒按「最近到期」升序，且不分域（issue #125）。
//
// 后端 /panel/api/packages 是按**余额降序**返回的，恰好把 CN 账号都排在前面、
// global 排在末尾，看上去像"按域分组"，实际只是余额顺序。本用例刻意按这个形态构造
// 输入（余额高的到期最晚、global 余额最低），若前端不重排就会保持该顺序而失败。
//
// 日期按「今天 +N 天」生成而不是写死：写死的话过了那天用例就会自己失效。
func TestAppJSExpirySortedByExpiry(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed; expiry sort test skipped")
	}
	script := `const fs = require('fs');
const vm = require('vm');
const src = fs.readFileSync(process.argv[2], 'utf8');
const start = src.indexOf('function expBatches');
const end = src.indexOf('async function loadExpiry');
if (start < 0 || end < 0 || end < start) throw new Error('expiry region not found');
// renderExpiry 的错误行走 shortErr，把真实实现一起切进来（不打桩），
// 顺带覆盖"上游错误体是整页 HTML 时只显示一句话"。
const sStart = src.indexOf('function shortErr');
const sEnd = src.indexOf('function ago(');
if (sStart < 0 || sEnd < 0 || sEnd < sStart) throw new Error('shortErr region not found');
const sink = { innerHTML: '', textContent: '', hidden: true };
const ctx = {
  esc: s => String(s == null ? '' : s),
  fmtTok: v => String(v == null ? 0 : v),
  $: () => sink,
  Date, Math, Number, String, Map, Array, Object, isNaN,
  lastPackages: null, lastPackagesAt: 0,
};
vm.createContext(ctx);
vm.runInContext("'use strict';\n" + src.slice(sStart, sEnd) + '\nthis.shortErr = shortErr;', ctx);
vm.runInContext(src.slice(start, end) + '\nthis.renderExpiry = renderExpiry;', ctx);
const iso = n => {
  const d = new Date(); d.setHours(0, 0, 0, 0); d.setDate(d.getDate() + n);
  const p = x => String(x).padStart(2, '0');
  return d.getFullYear() + '-' + p(d.getMonth() + 1) + '-' + p(d.getDate());
};
const pack = (days, amount) => ({ end_time: iso(days) + ' 00:00:00', remain: amount });
// 模拟后端顺序：余额降序 → CN 高余额在前且到期最晚，global 最少且最快到期。
const d = { accounts: [
  { uid: 'a', nickname: 'cn-late',  realm: 'cn',     packages: [pack(16, 900)] },
  { uid: 'b', nickname: 'cn-mid',   realm: 'cn',     packages: [pack(12, 700)] },
  { uid: 'c', nickname: 'gl-soon',  realm: 'global', packages: [pack(2, 500)] },
  { uid: 'd', nickname: 'no-expiry', realm: 'cn',    packages: [pack(-3, 100)] },
  { uid: 'e', nickname: 'broken',   realm: 'cn',     error: 'offline' },
] };
ctx.renderExpiry(d);
const names = [...sink.innerHTML.matchAll(/<span class="exp-nm"[^>]*>([^<]*)<\/span>/g)].map(m => m[1]);
process.stdout.write(JSON.stringify(names));`
	f, err := os.CreateTemp(t.TempDir(), "expsort-*.cjs")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(script); err != nil {
		t.Fatal(err)
	}
	f.Close()
	out, err := exec.Command(node, f.Name(), "app.js").CombinedOutput()
	if err != nil {
		t.Fatalf("expiry sort node test failed: %v\n%s", err, out)
	}
	// 最快到期的排最前（跨域）；无 7 天内到期的与查询失败的排最后。
	const want = `["gl-soon","cn-mid","cn-late","no-expiry","broken"]`
	if strings.TrimSpace(string(out)) != want {
		t.Fatalf("expiry order=%s\nwant %s", strings.TrimSpace(string(out)), want)
	}
}

// TestAppJSExpirySnapshotRenders 到期卡片用 overview 快照即可渲染（issue #137）。
//
// 此前的死锁：卡片在 index.html 上写死 hidden，而唯一解除隐藏的语句在
// renderExpiry() 末尾——该函数只有点「检查」才被调用。按钮本身就在隐藏卡片里，
// 用户看不见也点不到，于是"积分到期提醒"这个功能等于不存在。
//
// 修复引入 renderExpirySnapshot()：吃 /overview 响应里的 credits_earliest_expiry /
// credits_earliest_remaining（state.json 现成数据，零上游请求），并显式设
// expBox.hidden = false。本用例钉住两件事：
//  1. 只给 overview 形态的输入（没有 packages 字段）也能出内容；
//  2. 渲染后 expBox.hidden 必须为 false——把这句删掉（还原 bug）测试就必须 FAIL。
func TestAppJSExpirySnapshotRenders(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed; expiry snapshot test skipped")
	}
	script := `const fs = require('fs');
const vm = require('vm');
const src = fs.readFileSync(process.argv[2], 'utf8');
const start = src.indexOf('function renderExpirySnapshot');
const end = src.indexOf('async function loadExpiry');
if (start < 0 || end < 0 || end < start) throw new Error('expiry snapshot region not found');
// snapshotNoteText 经 parseAPITime 归一化 balance_refreshed_at，它定义在页首、
// 不在本切片内，单独带上。
const timeStart = src.indexOf('function parseAPITime');
const timeEnd = src.indexOf('function fmtLocalDateTime');
if (timeStart < 0 || timeEnd <= timeStart) throw new Error('parseAPITime not found');
const sinks = {};
const mk = id => (sinks[id] = { innerHTML: '', textContent: '', hidden: true });
const ctx = {
  esc: s => String(s == null ? '' : s),
  fmtTok: v => String(v == null ? 0 : v),
  $: id => (sinks[id] || mk(id)),
  Date, Math, Number, String, Map, Array, Object, isNaN,
};
vm.createContext(ctx);
vm.runInContext(src.slice(timeStart, timeEnd) + src.slice(start, end) + '\nthis.renderExpirySnapshot = renderExpirySnapshot;', ctx);
const day = n => {
  const d = new Date(); d.setHours(0, 0, 0, 0); d.setDate(d.getDate() + n);
  return d.toISOString();
};
// overview 形态：没有 packages 数组，只有到期快照字段。
const d = { accounts: [
  { uid: 'aaaaaaaa-1', nickname: '秋',     credits: 4099,
    credits_earliest_expiry: day(2),  credits_earliest_remaining: 499 },
  { uid: 'bbbbbbbb-2', nickname: '秋千易', credits: 3243,
    credits_earliest_expiry: day(30), credits_earliest_remaining: 43 },
  { uid: 'cccccccc-3', nickname: '长期包', credits: 900,
    credits_earliest_expiry: null,    credits_earliest_remaining: 0 },
] };
ctx.renderExpirySnapshot(d);
const html = sinks['expList'] ? sinks['expList'].innerHTML : '';
const names = [...html.matchAll(/<span class="exp-nm"[^>]*>([^<]*)<\/span>/g)].map(m => m[1]);
// 2 天到期的应排最前（红），30 天其次，无到期信息的排最后。
const wantNames = JSON.stringify(['秋', '秋千易', '长期包']);
const gotNames = JSON.stringify(names);
process.stdout.write(JSON.stringify({
  visible: sinks['expBox'] ? sinks['expBox'].hidden === false : false,
  rows: names.length,
  order: gotNames === wantNames,
  got: gotNames,
  want: wantNames,
}));`
	f, err := os.CreateTemp(t.TempDir(), "expsnap-*.cjs")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(script); err != nil {
		t.Fatal(err)
	}
	f.Close()
	out, err := exec.Command(node, f.Name(), "app.js").CombinedOutput()
	if err != nil {
		t.Fatalf("expiry snapshot node test failed: %v\n%s", err, out)
	}
	const want = `{"visible":true,"rows":3,"order":true,"got":"[\"秋\",\"秋千易\",\"长期包\"]","want":"[\"秋\",\"秋千易\",\"长期包\"]"}`
	if strings.TrimSpace(string(out)) != want {
		t.Fatalf("expiry snapshot=%s\nwant %s（visible 必须为 true，否则卡片仍隐藏）",
			strings.TrimSpace(string(out)), want)
	}
}

// TestAppJSExpirySnapshotMatchesLive 钉住「打开面板看到的」与「点检查后看到的」逐字节
// 一致（issue：首页快照与检查用了两套到期口径）。
//
// 做法：给同一逻辑数据的两条形态——packages（检查）与 credits_expiry_buckets（overview
// 快照）——分别渲染，比较 expList.innerHTML。相等意味着排序、日期、该批合计、日均
// 需耗、7 天内合计、随后批次全部一致，而不是只对齐了某一个字段。
func TestAppJSExpirySnapshotMatchesLive(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed; expiry parity test skipped")
	}
	script := `const fs = require('fs');
const vm = require('vm');
const src = fs.readFileSync(process.argv[2], 'utf8');
const start = src.indexOf('function expBatches');
const end = src.indexOf('async function loadExpiry');
if (start < 0 || end < 0 || end < start) throw new Error('expiry region not found');
// 快照分支会调 snapshotNoteText，它经 parseAPITime 归一化 balance_refreshed_at；
// 该函数定义在页首、不在切片内，单独带上。
const timeStart = src.indexOf('function parseAPITime');
const timeEnd = src.indexOf('function fmtLocalDateTime');
if (timeStart < 0 || timeEnd <= timeStart) throw new Error('parseAPITime not found');
const sinks = {};
const mk = id => (sinks[id] = { innerHTML: '', children: [], textContent: '', hidden: true });
const ctx = {
  esc: s => String(s == null ? '' : s),
  fmtTok: v => String(v == null ? 0 : v),
  $: id => (sinks[id] || mk(id)),
  Date, Math, Number, String, Map, Array, Object, isNaN,
  lastPackages: null, lastPackagesAt: 0,
};
vm.createContext(ctx);
vm.runInContext(src.slice(timeStart, timeEnd) + src.slice(start, end) + '\nthis.renderExpiry = renderExpiry; this.renderExpirySnapshot = renderExpirySnapshot;', ctx);
const iso = n => {
  const d = new Date(); d.setHours(0, 0, 0, 0); d.setDate(d.getDate() + n);
  const p = x => String(x).padStart(2, '0');
  return d.getFullYear() + '-' + p(d.getMonth() + 1) + '-' + p(d.getDate());
};
// 同一天多个包：检查侧是 3 + 100 + 80，快照侧已聚合成 180。
const live = { accounts: [
  { uid: 'a', nickname: '同日多批', packages: [
    { end_time: iso(0) + 'T09:00:00', remain: 3 },
    { end_time: iso(1) + 'T09:00:00', remain: 100 },
    { end_time: iso(1) + 'T12:00:00', remain: 80 },
    { end_time: iso(2) + 'T09:00:00', remain: 50 },
  ] },
  { uid: 'b', nickname: '远期', packages: [
    { end_time: iso(16) + 'T22:25:00', remain: 1600 },
    { end_time: iso(17) + 'T09:00:00', remain: 400 },
  ] },
  { uid: 'c', nickname: '无到期', packages: [] },
  { uid: 'd', nickname: '明天', packages: [{ end_time: iso(1) + 'T10:00:00', remain: 77 }] },
] };
const snap = { accounts: [
  { uid: 'b', nickname: '远期', credits_expiry_buckets: [
    { date: iso(16), remain: 1600 },
    { date: iso(17), remain: 400 },
  ] },
  { uid: 'a', nickname: '同日多批', credits_expiry_buckets: [
    { date: iso(2), remain: 50 },
    { date: iso(1), remain: 180 },
    { date: iso(0), remain: 3 },
  ] },
  { uid: 'c', nickname: '无到期', credits_expiry_buckets: [] },
  { uid: 'd', nickname: '明天', credits_expiry_buckets: [{ date: iso(1), remain: 77 }] },
] };
ctx.renderExpiry(live);
const liveHTML = sinks['expList'].innerHTML;
sinks['expList'].innerHTML = '';
ctx.renderExpirySnapshot(snap);
const snapHTML = sinks['expList'].innerHTML;
process.stdout.write(JSON.stringify({
  equal: liveHTML === snapHTML,
  today: liveHTML.includes('今天到期'),
  tomorrow: liveHTML.includes('明天到期'),
  weekSum: liveHTML.includes('7 天内合计'),
  len: liveHTML.length,
}));`
	f, err := os.CreateTemp(t.TempDir(), "expparity-*.cjs")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(script); err != nil {
		t.Fatal(err)
	}
	f.Close()
	out, err := exec.Command(node, f.Name(), "app.js").CombinedOutput()
	if err != nil {
		t.Fatalf("expiry parity node test failed: %v\n%s", err, out)
	}
	const want = `{"equal":true,"today":true,"tomorrow":true,"weekSum":true,"len":`
	got := strings.TrimSpace(string(out))
	if !strings.HasPrefix(got, want) {
		t.Fatalf("expiry parity=%s\nwant prefix %s（快照与检查必须逐字节一致）", got, want)
	}
}

// TestAppJSExpirySnapshotNoteCadence 到期卡片必须如实标注数据节奏与年龄。
// 界面本身 5 秒轮询一次 overview，但卡片数据只随余额后台刷新更新（默认每 5 分钟）；
// 不标注的话，5 秒级的界面刷新会让人误以为数据也是 5 秒级新鲜。
func TestAppJSExpirySnapshotNoteCadence(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed; expiry note test skipped")
	}
	script := `const fs = require('fs');
const vm = require('vm');
const src = fs.readFileSync(process.argv[2], 'utf8');
// 从 expBatches 切起：renderExpirySnapshot 的按日批次分支要调 renderExpiry，
// 只切它自己会 ReferenceError。
const start = src.indexOf('function expBatches');
const end = src.indexOf('async function loadExpiry');
if (start < 0 || end < 0 || end < start) throw new Error('expiry region not found');
// snapshotNoteText 现在经 parseAPITime 归一化 balance_refreshed_at；它定义在页首、
// 不在本切片内，单独带上（否则零值用例会 ReferenceError 而不是断言失败）。
const timeStart = src.indexOf('function parseAPITime');
const timeEnd = src.indexOf('function fmtLocalDateTime');
if (timeStart < 0 || timeEnd <= timeStart) throw new Error('parseAPITime not found');
const sinks = {};
const mk = id => (sinks[id] = { innerHTML: '', children: [], textContent: '', hidden: true });
const ctx = {
  esc: s => String(s == null ? '' : s),
  fmtTok: v => String(v == null ? 0 : v),
  $: id => (sinks[id] || mk(id)),
  Date, Math, Number, String, Map, Array, Object, isNaN,
  lastPackages: null, lastPackagesAt: 0,
};
vm.createContext(ctx);
vm.runInContext(src.slice(timeStart, timeEnd) + src.slice(start, end) + '\nthis.renderExpirySnapshot = renderExpirySnapshot;', ctx);
const refreshedAt = new Date(Date.now() - 3 * 60000).toISOString();
ctx.renderExpirySnapshot({ accounts: [
  { uid: 'a', nickname: 'n', credits_expiry_buckets: [{ date: '2099-01-01', remain: 1 }] },
], balance_refresh_sec: 300, balance_refreshed_at: refreshedAt });
const withCadence = sinks['expNote'].textContent;
ctx.renderExpirySnapshot({ accounts: [
  { uid: 'a', nickname: 'n', credits_expiry_buckets: [{ date: '2099-01-01', remain: 1 }] },
] });
const withoutCadence = sinks['expNote'].textContent;
// Go 零值时间（"0001-01-01T00:00:00Z"）：不得换算成天文数字的天数。
// 回归点：裸 new Date(零值).getTime() = -62135596800000 → 约 1.07e9 分钟前。
ctx.renderExpirySnapshot({ accounts: [
  { uid: 'a', nickname: 'n', credits_expiry_buckets: [{ date: '2099-01-01', remain: 1 }] },
], balance_refresh_sec: 300, balance_refreshed_at: '0001-01-01T00:00:00Z' });
const zeroAge = sinks['expNote'].textContent;
process.stdout.write(JSON.stringify({
  cadence: withCadence.includes('每 5 分钟后台刷新') && withCadence.includes('3 分钟前更新'),
  noCadence: withoutCadence.includes('未开启后台刷新'),
  zeroNoFakeAge: zeroAge.includes('每 5 分钟后台刷新') && !zeroAge.includes('分钟前更新'),
  note: withCadence,
}));`
	f, err := os.CreateTemp(t.TempDir(), "expnote-*.cjs")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(script); err != nil {
		t.Fatal(err)
	}
	f.Close()
	out, err := exec.Command(node, f.Name(), "app.js").CombinedOutput()
	if err != nil {
		t.Fatalf("expiry note node test failed: %v\n%s", err, out)
	}
	const want = `{"cadence":true,"noCadence":true,"zeroNoFakeAge":true,"note":`
	if !strings.HasPrefix(strings.TrimSpace(string(out)), want) {
		t.Fatalf("expiry note=%s\nwant prefix %s", strings.TrimSpace(string(out)), want)
	}
}

// TestPanelIndexExpiryBoxNotHidden 到期卡片在 HTML 骨架里不得带 hidden 属性（issue #137）。
//
// 与上一个用例互补：app.js 侧有 renderExpirySnapshot 兜底，HTML 侧若仍写死 hidden，
// 用户在首次 overview 返回前（以及 JS 加载失败时）看到的依然是空白。这个断言就是
// 那个曾经卡住整个功能的属性——把它加回去测试必须 FAIL。
func TestPanelIndexExpiryBoxNotHidden(t *testing.T) {
	b, err := os.ReadFile("index.html")
	if err != nil {
		t.Fatal(err)
	}
	// 定位到期卡片那一行，只检查它自己，避免误伤其他合法的 hidden 元素。
	idx := strings.Index(string(b), `id="expBox"`)
	if idx < 0 {
		t.Fatal(`index.html missing id="expBox"`)
	}
	lineStart := strings.LastIndex(string(b[:idx]), "\n") + 1
	lineEnd := strings.Index(string(b[idx:]), "\n")
	if lineEnd < 0 {
		lineEnd = len(b) - idx
	}
	line := string(b[lineStart : idx+lineEnd])
	if strings.Contains(line, "hidden") {
		t.Fatalf(`expBox 元素不得带 hidden（issue #137 死锁根因），实际行：%s`, strings.TrimSpace(line))
	}
}

// TestAppJSChartTooltipInsideBar 图表 tooltip 必须挂在每根柱子内部（issue #128）。
//
// <title> 在 SVG 里描述的是**父元素**。此前它被平铺在 <svg> 根下（<rect> 是自闭合的，
// 无法包含子节点），于是整张图共用一个 tooltip —— 浏览器取第一个 —— 悬停任何柱子都
// 显示同一份数据。这类问题不报错、不影响渲染，只靠肉眼看很容易漏。
//
// 断言结构：<g> 数量 == 数据点数，且每个 <g> 紧跟一个 <title>；同时确认没有
// 游离在 <g> 之外的 <title>。
func TestAppJSChartTooltipInsideBar(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed; chart tooltip test skipped")
	}
	script := `const fs = require('fs');
const vm = require('vm');
const src = fs.readFileSync(process.argv[2], 'utf8');
const start = src.indexOf('function parsePointTime');
const chartStart = src.indexOf('function renderUsageChart');
if (start < 0 || chartStart < 0) throw new Error('chart functions not found');
let end = src.indexOf('\nfunction ', chartStart + 10);
if (end < 0) end = src.length;
const sinks = {};
const mk = id => (sinks[id] = { innerHTML: '', textContent: '' });
const ctx = {
  esc: s => String(s == null ? '' : s),
  fmtTok: v => String(v == null ? 0 : v),
  $: id => (sinks[id] || mk(id)),
  Date, Math, Number, String, Map, Array, Object, isNaN, Infinity, isFinite, Set,
};
vm.createContext(ctx);
vm.runInContext(src.slice(start, end) + '\nthis.renderUsageChart = renderUsageChart;', ctx);
const series = [];
for (let h = 0; h < 5; h++) {
  const d = new Date(); d.setHours(d.getHours() - (4 - h), 0, 0, 0);
  const iso = d.getFullYear() + '-' + String(d.getMonth() + 1).padStart(2, '0') + '-' +
              String(d.getDate()).padStart(2, '0') + 'T' + String(d.getHours()).padStart(2, '0');
  series.push({ t: iso, scope: 'hour', prompt_tokens: (h + 1) * 100,
                completion_tokens: (h + 1) * 10, total_tokens: (h + 1) * 110, requests: h + 1 });
}
ctx.renderUsageChart(series);
const svg = sinks['usChart'] ? sinks['usChart'].innerHTML : '';
const groups = svg.match(/<g><title>/g) || [];
const titles = svg.match(/<title>[^<]*<\/title>/g) || [];
// 游离的 <title>：前面不是 <g>（即仍平铺在根下）
const loose = (svg.match(/(?:<rect[^>]*\/>|<\/g>)<title>/g) || []).length;
process.stdout.write(JSON.stringify({
  points: series.length, groups: groups.length, titles: titles.length, loose: loose,
}));`
	f, err := os.CreateTemp(t.TempDir(), "charttip-*.cjs")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(script); err != nil {
		t.Fatal(err)
	}
	f.Close()
	out, err := exec.Command(node, f.Name(), "app.js").CombinedOutput()
	if err != nil {
		t.Fatalf("chart tooltip node test failed: %v\n%s", err, out)
	}
	const want = `{"points":5,"groups":5,"titles":5,"loose":0}`
	if strings.TrimSpace(string(out)) != want {
		t.Fatalf("chart tooltip structure=%s\nwant %s（groups 应等于数据点数，loose 应为 0）",
			strings.TrimSpace(string(out)), want)
	}
}

// 账号备注：键取 uid 前 8 位（与 renderUsageDim 账号维度、积分扣除表的 uid 前缀同源，
// 三个表格因此能直接 join）；有备注时备注当主标识、原昵称作浅色虚体跟随；备注来自本机
// 输入，必须转义后才能拼进 innerHTML。
func TestAppJSRemarkName(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed; remark name test skipped")
	}
	script := `const fs = require('fs');
const vm = require('vm');
const src = fs.readFileSync(process.argv[2], 'utf8');
const escStart = src.indexOf('function esc(');
const escEnd = src.indexOf('function ago(');
const start = src.indexOf('function remarkKey(');
const end = src.indexOf('function storeRemarks(');
if (escStart < 0 || escEnd < 0) throw new Error('esc helpers not found');
if (start < 0 || end < 0) throw new Error('remark helpers not found');
const ctx = { String, RegExp, Number };
vm.createContext(ctx);
vm.runInContext(
  src.slice(escStart, escEnd) + src.slice(start, end) +
  '\nconst REM = {abcdef12: "JTOL", deadbeef: "<b>x</b>"};' +
  '\nfunction remarksAll() { return REM; }' +
  '\nthis.remarkKey=remarkKey; this.remarkName=remarkName;',
  ctx
);
process.stdout.write(JSON.stringify({
  key: ctx.remarkKey('ABCDEF1234567890'),
  short: ctx.remarkKey('abc'),
  empty: ctx.remarkKey(null),
  remarked: ctx.remarkName('abcdef12', '张三'),
  plain: ctx.remarkName('zzzzzzzz', '张三'),
  escaped: ctx.remarkName('deadbeef', 'n'),
}));`
	f, err := os.CreateTemp(t.TempDir(), "remark-name-*.cjs")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(script); err != nil {
		t.Fatal(err)
	}
	f.Close()
	out, err := exec.Command(node, f.Name(), "app.js").CombinedOutput()
	if err != nil {
		t.Fatalf("remark name node test failed: %v\n%s", err, out)
	}
	const want = `{"key":"ABCDEF12","short":"abc","empty":"","remarked":"JTOL<span class=\"rm-ghost\">张三</span>","plain":"张三","escaped":"&lt;b&gt;x&lt;/b&gt;<span class=\"rm-ghost\">n</span>"}`
	if strings.TrimSpace(string(out)) != want {
		t.Fatalf("remark name=%s\nwant %s", strings.TrimSpace(string(out)), want)
	}
}

// 「积分到期提醒」折叠：默认展开（点「检查」就得能看到结果），用户收起一次后由
// localStorage 记住、重载时恢复；折叠只切列表容器的 hidden，不影响卡片与「检查」。
func TestAppJSExpiryFold(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed; expiry fold test skipped")
	}
	script := `const fs = require('fs');
const vm = require('vm');
const src = fs.readFileSync(process.argv[2], 'utf8');
const start = src.indexOf('function expFolded(');
const endMarker = 'applyExpFold();';
const end = src.lastIndexOf(endMarker);
if (start < 0 || end < 0) throw new Error('expiry fold helpers not found');
const slice = src.slice(start, end + endMarker.length);
function boot(stored) {
  const ctx = {};
  vm.createContext(ctx);
  vm.runInContext(
    "const LS_EXP_FOLD='wb2api.expfold.v1';" +
    "const store=" + JSON.stringify(stored) + ";" +
    "const pad={hidden:false};" +
    "const btn={textContent:'',attrs:{},setAttribute:function(k,v){this.attrs[k]=v;}};" +
    "function $(id){return id==='expPad'?pad:(id==='btnExpFold'?btn:null);}" +
    "const localStorage={getItem:function(k){return (k in store)?store[k]:null;},setItem:function(k,v){store[k]=v;}};" +
    slice +
    "\nthis.state=function(){return {hidden:pad.hidden,text:btn.textContent,aria:btn.attrs['aria-expanded'],raw:store['wb2api.expfold.v1']||null};};" +
    "\nthis.click=function(){btn.onclick();};",
    ctx
  );
  return ctx;
}
const a = boot({});
const fresh = a.state();
a.click();
const folded = a.state();
a.click();
const unfolded = a.state();
const restored = boot({'wb2api.expfold.v1': '1'}).state();
process.stdout.write(JSON.stringify({fresh: fresh, folded: folded, unfolded: unfolded, restored: restored}));`
	f, err := os.CreateTemp(t.TempDir(), "expiry-fold-*.cjs")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(script); err != nil {
		t.Fatal(err)
	}
	f.Close()
	out, err := exec.Command(node, f.Name(), "app.js").CombinedOutput()
	if err != nil {
		t.Fatalf("expiry fold node test failed: %v\n%s", err, out)
	}
	const want = `{"fresh":{"hidden":false,"text":"收起明细","aria":"true","raw":null},"folded":{"hidden":true,"text":"展开","aria":"false","raw":"1"},"unfolded":{"hidden":false,"text":"收起明细","aria":"true","raw":"0"},"restored":{"hidden":true,"text":"展开","aria":"false","raw":"1"}}`
	if strings.TrimSpace(string(out)) != want {
		t.Fatalf("expiry fold=%s\nwant %s", strings.TrimSpace(string(out)), want)
	}
}

// 备注与折叠的接线齐备性：少一个 id 或漏一个 localStorage 键，表现为「按钮点了没反应」，
// 而 Go 编译、JS 语法检查、顶层冒烟都发现不了（脚本能正常跑，只是挂不上）。
func TestPanelRemarkAndFoldWiring(t *testing.T) {
	html, err := os.ReadFile("index.html")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`id="btnRemarks"`, `id="remarkVeil"`, `id="remarkBody"`, `id="btnRemarkSave"`, `id="btnRemarkClear"`, `id="expPad"`, `id="btnExpFold"`} {
		if !bytes.Contains(html, []byte(want)) {
			t.Fatalf("index.html 缺少 %s", want)
		}
	}
	// 折叠容器默认必须可见：列表一旦带上 hidden，点「检查」就看不到结果了。
	for _, line := range strings.Split(string(html), "\n") {
		if strings.Contains(line, `id="expPad"`) && strings.Contains(line, "hidden") {
			t.Fatalf("index.html 的过期列表容器默认带 hidden：%s", strings.TrimSpace(line))
		}
	}
	js, err := os.ReadFile("app.js")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"LS_REMARKS = 'wb2api.remarks.v1'",
		"LS_EXP_FOLD = 'wb2api.expfold.v1'",
		"function remarkKey(",
		"function remarkName(",
		"function applyExpFold(",
	} {
		if !bytes.Contains(js, []byte(want)) {
			t.Fatalf("app.js 缺少 %s", want)
		}
	}
}

// 用实际表单函数验证地区策略回填、独立提交以及清空账号顺序。
func TestRegionSchedulingFormRoundTrip(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not available")
	}
	script := `const fs=require('fs'), vm=require('vm'), assert=require('assert');
 const src=fs.readFileSync(process.argv[2],'utf8');
 const html=fs.readFileSync('index.html','utf8');
 const elements={};
 for(const name of ['strategy_domestic','strategy_international','domestic_account_order','international_account_order']) {
   assert(html.includes('name="'+name+'"'), 'missing form field '+name);
   elements[name]={type:name.startsWith('strategy_')?'select-one':'text',value:''};
 }
 const cfg={pool:{strategy:{domestic:'round_robin',international:'sequential_exhaust'},account_order:{domestic:['c','a'],international:['y','x']}}};
 const nodes={cfgForm:{elements},cfgPath:{},cfgNote:{}};
 const ctx={cfgLoaded:null,api:async()=>({config:cfg}),$:id=>nodes[id],markDurationFields(){},toast(message){throw Error(message)}};
 vm.createContext(ctx);
 vm.runInContext(src.slice(src.indexOf('const CFG_MAP ='),src.indexOf('/* Go 时长字段即时校验')),ctx);
 (async()=>{
   await ctx.loadConfig();
   assert.equal(elements.strategy_domestic.value,'round_robin');
   assert.equal(elements.strategy_international.value,'sequential_exhaust');
   assert.equal(elements.domestic_account_order.value,'c, a');
   elements.strategy_domestic.value='weighted_random';
   elements.international_account_order.value='';
   const result=ctx.collectConfig();
   assert.equal(result.pool.strategy.domestic,'weighted_random');
   assert.equal(result.pool.strategy.international,'sequential_exhaust');
   assert.equal(JSON.stringify(result.pool.account_order.domestic),'["c","a"]');
   assert.equal(JSON.stringify(result.pool.account_order.international),'[]');
   delete cfg.pool.strategy; await ctx.loadConfig();
   assert.equal(elements.strategy_domestic.value,'weighted_random');
   assert.equal(elements.strategy_international.value,'weighted_random');
 })().catch(e=>{console.error(e);process.exitCode=1});`
	fp := filepath.Join(t.TempDir(), "region-form.cjs")
	if err = os.WriteFile(fp, []byte(script), 0600); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(node, fp, "app.js").CombinedOutput(); err != nil {
		t.Fatalf("form round trip: %v\n%s", err, out)
	}
}

// TestMobileJSChartTooltipInsideBar 手机端自绘图表的 tooltip 同样要挂在柱子内部（issue #128）。
//
// mobile.js 在窄屏另画一张图（440×230），不走 app.js 的 renderUsageChart：上游修好
// 桌面实现不会覆盖它。断言与 TestAppJSChartTooltipInsideBar 同构，只取文件里
// 「接管 renderUsageChart」之后的部分，DOM/全局用桩喂进去。
func TestMobileJSChartTooltipInsideBar(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed; mobile chart tooltip test skipped")
	}
	script := `const fs = require('fs');
const vm = require('vm');
const src = fs.readFileSync(process.argv[2], 'utf8');
const start = src.indexOf('const deskUsageChart');
if (start < 0) throw new Error('mobile chart override not found');
const sinks = {};
const mk = id => (sinks[id] = { innerHTML: '', textContent: '' });
const ctx = {
  MOBILE_MQ: { matches: true },
  renderUsageChart: () => {},
  esc: s => String(s == null ? '' : s),
  fmtTok: v => String(v == null ? 0 : v),
  fmtTokTimeLabel: p => { const d = new Date(p.t.length === 13 ? p.t + ':00:00' : p.t + 'T00:00:00');
                          return p.scope === 'day' ? (d.getMonth() + 1) + '-' + String(d.getDate()).padStart(2, '0')
                                                   : String(d.getHours()).padStart(2, '0') + ':00'; },
  chartWidth: () => 440,
  niceStep: (max, ticks) => Math.max(1, Math.ceil(Number(max || 1) / Math.max(1, ticks))),
  fmtTokTick: v => String(Math.round(Number(v) || 0)),
  fmtAxisTimeLabel: (ms, t0, t1, scope) => {
    const d = new Date(ms);
    return scope === 'day' ? (d.getMonth() + 1) + '-' + String(d.getDate()).padStart(2, '0')
                           : String(d.getHours()).padStart(2, '0') + ':00';
  },
  parsePointTime: p => { const d = new Date(p.t.length === 13 ? p.t + ':00:00' : p.t + 'T00:00:00');
                         return isNaN(d.getTime()) ? null : d.getTime(); },
  $: id => (sinks[id] || mk(id)),
  Date, Math, Number, String, Map, Array, Object, isNaN, Infinity, isFinite, Set,
};
vm.createContext(ctx);
vm.runInContext(src.slice(start) + '\nthis.renderUsageChart = renderUsageChart;', ctx);
const series = [];
for (let h = 0; h < 5; h++) {
  const d = new Date(); d.setHours(d.getHours() - (4 - h), 0, 0, 0);
  const iso = d.getFullYear() + '-' + String(d.getMonth() + 1).padStart(2, '0') + '-' +
              String(d.getDate()).padStart(2, '0') + 'T' + String(d.getHours()).padStart(2, '0');
  series.push({ t: iso, scope: 'hour', prompt_tokens: (h + 1) * 100,
                completion_tokens: (h + 1) * 10, total_tokens: (h + 1) * 110, requests: h + 1 });
}
ctx.renderUsageChart(series);
const svg = sinks['usChart'] ? sinks['usChart'].innerHTML : '';
const groups = svg.match(/<g><title>/g) || [];
const titles = svg.match(/<title>[^<]*<\/title>/g) || [];
const loose = (svg.match(/(?:<rect[^>]*\/>|<\/g>)<title>/g) || []).length;
process.stdout.write(JSON.stringify({
  points: series.length, groups: groups.length, titles: titles.length, loose: loose,
}));`
	f, err := os.CreateTemp(t.TempDir(), "mobilecharttip-*.cjs")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(script); err != nil {
		t.Fatal(err)
	}
	f.Close()
	out, err := exec.Command(node, f.Name(), "mobile.js").CombinedOutput()
	if err != nil {
		t.Fatalf("mobile chart tooltip node test failed: %v\n%s", err, out)
	}
	const want = `{"points":5,"groups":5,"titles":5,"loose":0}`
	if strings.TrimSpace(string(out)) != want {
		t.Fatalf("mobile chart tooltip structure=%s\nwant %s（groups 应等于数据点数，loose 应为 0）",
			strings.TrimSpace(string(out)), want)
	}
}

/* ══ 主题 / 视觉护栏 ═══════════════════════════════════════════════════════
   这一组把「跟随系统」「三态循环」「对比度达标」从主观判断变成可回归的指标：
   一旦退化，go test 直接红，而不是等用户发现页面又变回深色、按钮又没反馈了。 */

var (
	// 媒体查询里的浅色色板（:root 未带 data-theme 时生效）
	lightPaletteMediaRe = regexp.MustCompile(`(?s)@media\s*\(prefers-color-scheme:\s*light\)\s*\{\s*:root:not\(\[data-theme\]\)\s*\{(.*?)\}`)
	// 手动锁定浅色的显式色板
	lightPaletteAttrRe = regexp.MustCompile(`(?s)\[data-theme="light"\]\s*\{(.*?)\}`)
	// 深色色板（:root 基础块）
	darkPaletteRe = regexp.MustCompile(`(?s)\n:root\s*\{(.*?)\}`)
	cssTokenRe    = regexp.MustCompile(`(--[a-z0-9-]+)\s*:\s*([^;]+);`)
)

// cssTokens 把一段 CSS 解析成「自定义属性名 → 值」的映射（值去首尾空白）。
func cssTokens(block string) map[string]string {
	out := map[string]string{}
	for _, m := range cssTokenRe.FindAllStringSubmatch(block, -1) {
		out[m[1]] = strings.TrimSpace(m[2])
	}
	return out
}

// hexLuminance 按 WCAG 2.1 计算 #rgb / #rrggbb 的相对亮度。
func hexLuminance(s string) (float64, error) {
	s = strings.TrimSpace(s)
	if !strings.HasPrefix(s, "#") {
		return 0, fmt.Errorf("不是 hex 颜色：%q", s)
	}
	h := s[1:]
	if len(h) == 3 {
		h = string([]byte{h[0], h[0], h[1], h[1], h[2], h[2]})
	}
	if len(h) != 6 {
		return 0, fmt.Errorf("颜色长度不合法：%q", s)
	}
	v, err := strconv.ParseUint(h, 16, 32)
	if err != nil {
		return 0, fmt.Errorf("颜色解析失败 %q: %w", s, err)
	}
	lin := func(c float64) float64 {
		c /= 255
		if c <= 0.03928 {
			return c / 12.92
		}
		return math.Pow((c+0.055)/1.055, 2.4)
	}
	r := lin(float64(v >> 16 & 0xFF))
	g := lin(float64(v >> 8 & 0xFF))
	b := lin(float64(v & 0xFF))
	return 0.2126*r + 0.7152*g + 0.0722*b, nil
}

// contrastRatio 两个 hex 颜色的 WCAG 对比度（1.0 ~ 21.0）。
func contrastRatio(a, b string) (float64, error) {
	la, err := hexLuminance(a)
	if err != nil {
		return 0, err
	}
	lb, err := hexLuminance(b)
	if err != nil {
		return 0, err
	}
	hi, lo := la, lb
	if lo > hi {
		hi, lo = lo, hi
	}
	return (hi + 0.05) / (lo + 0.05), nil
}

// TestIndexHTMLThemeFollowsSystem 主题必须「默认跟随系统」：
//   - <html> 上不能写死 data-theme，否则 JS 没跑时永远是深色，
//     系统为浅色的用户还会先看到一帧深色（闪一下）；
//   - 浅色令牌必须由媒体查询提供（不依赖 JS），同时保留手动锁定的显式选择器。
func TestIndexHTMLThemeFollowsSystem(t *testing.T) {
	p := newTestPanel()
	rec := httptest.NewRecorder()
	p.ServeHTTP(rec, httptest.NewRequest("GET", "/panel/", nil))
	body := rec.Body.String()

	htmlTag := ""
	if i := strings.Index(body, "<html"); i >= 0 {
		if j := strings.Index(body[i:], ">"); j >= 0 {
			htmlTag = body[i : i+j+1]
		}
	}
	if htmlTag == "" {
		t.Fatal("index.html 找不到 <html> 标签")
	}
	if strings.Contains(htmlTag, "data-theme") {
		t.Fatalf("<html> 写死了 data-theme，会破坏「跟随系统」：%s", htmlTag)
	}
	cssRec := httptest.NewRecorder()
	p.ServeHTTP(cssRec, httptest.NewRequest("GET", "/panel/assets/styles/tokens.css", nil))
	if cssRec.Code != 200 {
		t.Fatalf("tokens.css code=%d", cssRec.Code)
	}
	css := cssRec.Body.String()
	for _, want := range []string{
		"@media (prefers-color-scheme: dark)",
		`[data-theme="light"]`,
		`[data-theme="dark"]`,
	} {
		if !strings.Contains(css, want) {
			t.Fatalf("tokens.css 缺少 %s", want)
		}
	}
}

// TestIndexHTMLLightPaletteConsistent 浅色色板在 index.html 里写了两份
// （媒体查询一份、[data-theme="light"] 一份），必须逐字一致：
// 只改一份会让「跟随系统」与「手动浅色」呈现两种不同的浅色，是最容易漏的漂移。
func TestIndexHTMLLightPaletteConsistent(t *testing.T) {
	b, err := os.ReadFile("index.html")
	if err != nil {
		t.Fatal(err)
	}
	html := string(b)
	media := lightPaletteMediaRe.FindStringSubmatch(html)
	attr := lightPaletteAttrRe.FindStringSubmatch(html)
	if media == nil || attr == nil {
		t.Fatalf("浅色色板定位失败：media=%v attr=%v", media != nil, attr != nil)
	}
	mt, at := cssTokens(media[1]), cssTokens(attr[1])
	if len(mt) == 0 || len(at) == 0 {
		t.Fatalf("浅色色板解析为空：media=%d attr=%d", len(mt), len(at))
	}
	for k, v := range mt {
		av, ok := at[k]
		if !ok {
			t.Fatalf("显式浅色缺少令牌 %s（媒体查询里有 %q）", k, v)
		}
		if av != v {
			t.Fatalf("令牌 %s 两处不一致：media=%q attr=%q", k, v, av)
		}
	}
	for k := range at {
		if _, ok := mt[k]; !ok {
			t.Fatalf("媒体查询浅色缺少令牌 %s", k)
		}
	}
}

// TestIndexHTMLNoInlineEventHandler 内联事件处理器会被严格 CSP（script-src 'self'）
// 静默拦掉：表现为「点了没反应」或「回车整页重载」。Go 编译与 node --check 都发现不了。
func TestIndexHTMLNoInlineEventHandler(t *testing.T) {
	b, err := os.ReadFile("index.html")
	if err != nil {
		t.Fatal(err)
	}
	re := regexp.MustCompile(`(?i)\son(click|change|submit|input|load|error|focus|blur|keydown|keyup|keypress|mouseover|mouseout|mousedown|mouseup|dblclick|contextmenu)\s*=`)
	if m := re.FindString(string(b)); m != "" {
		t.Fatalf("index.html 含内联事件处理器（会被 CSP 拦截）：%s", strings.TrimSpace(m))
	}
}

// TestCSSContrastTargets 对比度护栏：把「好看」落成可量化的 WCAG AA 指标。
// 深色下「卡片和背景几乎同色」「次要文字看不清」这类问题肉眼容易放过，这里直接卡阈值。
func TestCSSContrastTargets(t *testing.T) {
	b, err := os.ReadFile("index.html")
	if err != nil {
		t.Fatal(err)
	}
	html := string(b)
	dark := darkPaletteRe.FindStringSubmatch(html)
	light := lightPaletteAttrRe.FindStringSubmatch(html)
	if dark == nil || light == nil {
		t.Fatalf("色板定位失败：dark=%v light=%v", dark != nil, light != nil)
	}
	cases := []struct {
		name   string
		tokens map[string]string
		fg, bg string
		min    float64
	}{
		{"深色 次要文字/卡片", cssTokens(dark[1]), "ink-3", "surface", 4.5},
		{"浅色 次要文字/卡片", cssTokens(light[1]), "ink-3", "surface", 4.5},
		{"深色 卡片/页面", cssTokens(dark[1]), "surface", "bg", 1.12},
		{"浅色 卡片/页面", cssTokens(light[1]), "surface", "bg", 1.12},
		{"深色 分隔线/卡片", cssTokens(dark[1]), "line", "surface", 1.35},
		{"浅色 分隔线/卡片", cssTokens(light[1]), "line", "surface", 1.35},
	}
	for _, c := range cases {
		fg, ok1 := c.tokens["--"+c.fg]
		bg, ok2 := c.tokens["--"+c.bg]
		if !ok1 || !ok2 {
			t.Fatalf("%s：令牌缺失 %s=%v %s=%v", c.name, c.fg, ok1, c.bg, ok2)
		}
		r, err := contrastRatio(fg, bg)
		if err != nil {
			t.Fatalf("%s：%v", c.name, err)
		}
		if r < c.min {
			t.Fatalf("%s 对比度 %.2f < %.2f（%s on %s）", c.name, r, c.min, fg, bg)
		}
	}
}

// TestAppJSThemeCycle 主题按钮必须是「跟随系统 → 浅色 → 深色 → 跟随系统」三态循环，
// 且「跟随系统」时不写 data-theme（外观交给 CSS 媒体查询）。
// 旧实现是两态翻转：点一次就把 auto 永久覆盖，再也回不到跟随系统——本用例专防这个回归。
func TestAppJSThemeCycle(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed; theme cycle test skipped")
	}
	script := `const fs = require('fs');
const vm = require('vm');
const src = fs.readFileSync(process.argv[2], 'utf8');
const start = src.indexOf('const THEME_ORDER');
const end = src.indexOf('async function api(');
if (start < 0 || end < 0) throw new Error('theme block not found');

const store = {};
const rootAttrs = {};
let icoHtml = '', mqHandler = null;
const root = {
  removeAttribute(k) { delete rootAttrs[k]; },
  setAttribute(k, v) { rootAttrs[k] = v; },
  getAttribute(k) { return k in rootAttrs ? rootAttrs[k] : null; },
  classList: { add() {}, remove() {} },
};
const ico = { set innerHTML(v) { icoHtml = v; }, get innerHTML() { return icoHtml; } };
const btn = { title: '', setAttribute() {} };
const ctx = {
  theme: 'auto',
  LS_THEME: 'wb2api.theme',
  localStorage: {
    getItem: k => (k in store ? store[k] : null),
    setItem: (k, v) => { store[k] = String(v); },
  },
  matchMedia: () => ({ matches: false, addEventListener(ev, fn) { mqHandler = fn; } }),
  document: { documentElement: root },
  $: id => (id === 'icoTheme' ? ico : id === 'btnTheme' ? btn : null),
  setTimeout, clearTimeout,
};
vm.createContext(ctx);
vm.runInContext("'use strict';\n" + src.slice(start, end), ctx);

function snap() {
  const attr = 'data-theme' in rootAttrs ? rootAttrs['data-theme'] : '-';
  const icon = icoHtml.indexOf('0 0 1 0 11.2z') >= 0 ? 'auto'
    : (icoHtml.indexOf('M8 1v2') >= 0 ? 'sun' : 'moon');
  const stored = store['wb2api.theme'] || '-';
  return ctx.theme + '|' + attr + '|' + icon + '|' + stored;
}
const cycle = [snap()];
for (let i = 0; i < 3; i++) { btn.onclick(); cycle.push(snap()); }
ctx.theme = 'auto';
icoHtml = '';
if (mqHandler) mqHandler({ matches: true });
process.stdout.write(JSON.stringify({
  cycle,
  sysChange: {
    iconRecomputed: icoHtml.length > 0,
    attr: 'data-theme' in rootAttrs ? rootAttrs['data-theme'] : null,
  },
}));`
	f, err := os.CreateTemp(t.TempDir(), "theme-cycle-*.cjs")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(script); err != nil {
		t.Fatal(err)
	}
	f.Close()
	out, err := exec.Command(node, f.Name(), "app.js").CombinedOutput()
	if err != nil {
		t.Fatalf("theme cycle node test failed: %v\n%s", err, out)
	}
	var got struct {
		Cycle     []string `json:"cycle"`
		SysChange struct {
			IconRecomputed bool    `json:"iconRecomputed"`
			Attr           *string `json:"attr"`
		} `json:"sysChange"`
	}
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("theme cycle 输出无法解析：%v\n%s", err, out)
	}
	want := []string{"auto|-|auto|-", "light|light|sun|light", "dark|dark|moon|dark", "auto|-|auto|auto"}
	if len(got.Cycle) != len(want) {
		t.Fatalf("theme cycle 长度=%d want %d（%v）", len(got.Cycle), len(want), got.Cycle)
	}
	for i := range want {
		if got.Cycle[i] != want[i] {
			t.Fatalf("theme cycle 第 %d 步=%q want %q（完整 %v）", i, got.Cycle[i], want[i], got.Cycle)
		}
	}
	if !got.SysChange.IconRecomputed {
		t.Fatal("系统主题变化时未重绘主题图标（auto 模式下应当跟随）")
	}
	if got.SysChange.Attr != nil {
		t.Fatalf("auto 模式不应写 data-theme，实际=%q", *got.SysChange.Attr)
	}
}

// TestCSSReducedMotionOverridesThemeAnim 「减少动效」必须压得住主题切换过渡。
// html.theme-anim * 带 !important 且选择器更具体，reduced-motion 块里若只写 *，
// 两者 !important 相同时更具体的那条胜出——用户开了「减少动效」切主题仍会看到过渡。
// 这个回归肉眼几乎发现不了，只能靠断言选择器清单守住。
func TestCSSReducedMotionOverridesThemeAnim(t *testing.T) {
	b, err := os.ReadFile("index.html")
	if err != nil {
		t.Fatal(err)
	}
	html := string(b)
	start := strings.Index(html, "@media (prefers-reduced-motion: reduce)")
	if start < 0 {
		t.Fatal("index.html 缺少 prefers-reduced-motion 媒体查询")
	}
	end := strings.Index(html[start:], "\n}")
	if end < 0 {
		t.Fatalf("prefers-reduced-motion 块未闭合：%s", html[start:start+120])
	}
	block := html[start : start+end]
	if !strings.Contains(block, "html.theme-anim *") {
		t.Fatalf("reduced-motion 块没有覆盖 html.theme-anim *，主题过渡会压过「减少动效」：\n%s", block)
	}
}

// TestAppJSErrorTextSanitized shortErr 把外部错误文本压成一行：
// 上游出错时响应体常是整页 HTML，原样铺进界面既占地方又像页面自己坏了。
// 这里同时守住「去标签 / 折叠空白 / 截断 / 空值兜底」四件事。
func TestAppJSErrorTextSanitized(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed; shortErr test skipped")
	}
	script := `const fs = require('fs');
const vm = require('vm');
const src = fs.readFileSync(process.argv[2], 'utf8');
const start = src.indexOf('function shortErr');
const end = src.indexOf('function ago(');
if (start < 0 || end < 0) throw new Error('shortErr not found');
const ctx = { String };
vm.createContext(ctx);
vm.runInContext("'use strict';\n" + src.slice(start, end) + '\nthis.shortErr=shortErr;', ctx);
process.stdout.write(JSON.stringify({
  html: ctx.shortErr('<html><head><title>401 Authorization Required</title></head>'),
  ws: ctx.shortErr('  a\n\n b\t\tc  '),
  cut: ctx.shortErr('x'.repeat(200), 20),
  cutLen: ctx.shortErr('x'.repeat(200), 20).length,
  nil: ctx.shortErr(null),
  plain: ctx.shortErr('upstream client (http 401): boom'),
  dangling: ctx.shortErr('openresty Powered by <a href="https://apisix.'),
}));`
	f, err := os.CreateTemp(t.TempDir(), "shorterr-*.cjs")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(script); err != nil {
		t.Fatal(err)
	}
	f.Close()
	out, err := exec.Command(node, f.Name(), "app.js").CombinedOutput()
	if err != nil {
		t.Fatalf("shortErr node test failed: %v\n%s", err, out)
	}
	var got struct {
		HTML     string `json:"html"`
		WS       string `json:"ws"`
		Cut      string `json:"cut"`
		CutLen   int    `json:"cutLen"`
		Nil      string `json:"nil"`
		Plain    string `json:"plain"`
		Dangling string `json:"dangling"`
	}
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("shortErr 输出无法解析：%v\n%s", err, out)
	}
	if got.HTML != "401 Authorization Required" {
		t.Fatalf("HTML 未被剥掉：%q", got.HTML)
	}
	if got.WS != "a b c" {
		t.Fatalf("空白未折叠：%q", got.WS)
	}
	if got.CutLen != 20 || !strings.HasSuffix(got.Cut, "…") {
		t.Fatalf("截断不符合预期：len=%d %q", got.CutLen, got.Cut)
	}
	if got.Nil != "" {
		t.Fatalf("null 应返回空串：%q", got.Nil)
	}
	if got.Plain != "upstream client (http 401): boom" {
		t.Fatalf("正常文本被改动：%q", got.Plain)
	}
	// 后端也会截断错误文本，可能停在半个标签中间：必须一并清掉，
	// 否则界面上会露出 "<a href=" 这种残片。
	if strings.Contains(got.Dangling, "<") {
		t.Fatalf("残留半个标签：%q", got.Dangling)
	}
	if got.Dangling != "openresty Powered by" {
		t.Fatalf("半个标签清理结果不符：%q", got.Dangling)
	}
}

// TestPanelAssetsCacheNegotiation 内嵌静态资源必须带 ETag + no-cache 协商：
// 没有缓存头时浏览器会做启发式缓存，升级二进制后仍可能跑旧 app.js——
// 表现为「后端已更新，页面按钮还是老行为 / 接口 404」，且清缓存才好。
func TestPanelAssetsCacheNegotiation(t *testing.T) {
	p := newTestPanel()
	for _, path := range []string{"/panel/", "/panel/app.js", "/panel/controls.css", "/panel/controls.js", "/panel/mobile.css", "/panel/mobile.js"} {
		rec := httptest.NewRecorder()
		p.ServeHTTP(rec, httptest.NewRequest("GET", path, nil))
		if rec.Code != 200 {
			t.Fatalf("%s 首次请求状态=%d want 200", path, rec.Code)
		}
		etag := rec.Header().Get("ETag")
		if etag == "" {
			t.Fatalf("%s 缺少 ETag", path)
		}
		if cc := rec.Header().Get("Cache-Control"); cc != "no-cache" {
			t.Fatalf("%s Cache-Control=%q want no-cache", path, cc)
		}
		if rec.Body.Len() == 0 {
			t.Fatalf("%s 响应体为空", path)
		}
		// 带 If-None-Match 再来一次：应 304 且不带响应体。
		req := httptest.NewRequest("GET", path, nil)
		req.Header.Set("If-None-Match", etag)
		rec2 := httptest.NewRecorder()
		p.ServeHTTP(rec2, req)
		if rec2.Code != 304 {
			t.Fatalf("%s 协商缓存状态=%d want 304", path, rec2.Code)
		}
		if rec2.Body.Len() != 0 {
			t.Fatalf("%s 304 响应不应带 body，实际 %d 字节", path, rec2.Body.Len())
		}
	}
}

// TestPanelControlsAssetsLinked 原生控件接管层必须被页面真正引用：
// 少了 controls.css 只剩 UA 外观，少了 controls.js 点击 select 会回到系统弹层。
func TestPanelControlsAssetsLinked(t *testing.T) {
	html := string(indexHTML)
	for _, want := range []string{`href="controls.css"`, `src="controls.js"`} {
		if !strings.Contains(html, want) {
			t.Fatalf("index.html 缺少 %s（原生控件接管层未接线）", want)
		}
	}
	p := newTestPanel()
	for _, path := range []string{"/panel/controls.css", "/panel/controls.js"} {
		rec := httptest.NewRecorder()
		p.ServeHTTP(rec, httptest.NewRequest("GET", path, nil))
		if rec.Code != 200 || rec.Body.Len() == 0 {
			t.Fatalf("%s 状态=%d 长度=%d，期望 200 且非空", path, rec.Code, rec.Body.Len())
		}
	}
}

// TestPanelControlsLayerContract 原生控件接管层的静态契约：
// 1) 页面必须引用 controls.css / controls.js；
// 2) 两个文件必须包含关键组件（自绘 select、sheet、更多菜单、tooltip、confirm）；
// 3) app.js 不得回退到旧的格式化三件套或裸 confirm。
func TestPanelControlsLayerContract(t *testing.T) {
	html := string(indexHTML)
	css := string(controlsCSS)
	js := string(controlsJS)
	app := string(appJS)
	for _, want := range []string{"controls.css", "controls.js"} {
		if !strings.Contains(html, want) {
			t.Fatalf("index.html 未引用 %s", want)
		}
	}
	for _, sel := range []string{"appearance: none", ".sel-pop", ".sel-sheet", ".ctx-pop", ".wb-tip", ".btn-danger"} {
		if !strings.Contains(css, sel) {
			t.Fatalf("controls.css 缺少 %q", sel)
		}
	}
	for _, fn := range []string{"window.WBControls", "function openPop", "function openMenu", "function confirmBox", "function upgradeTitles"} {
		if !strings.Contains(js, fn) {
			t.Fatalf("controls.js 缺少 %q", fn)
		}
	}
	for _, legacy := range []string{"formatTokenCount", "formatLatency", "formatRate"} {
		if strings.Contains(app, legacy) {
			t.Fatalf("app.js 仍残留旧格式化函数 %s（应统一走 fmt*）", legacy)
		}
	}
}

// TestAppJSModelIDSeparators 模型 ID 的两种分隔符在筛选、可用性、探测键归一化上等价。
func TestAppJSModelIDSeparators(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed; model id separator test skipped")
	}
	script := `const fs = require("fs");
const vm = require("vm");
const src = fs.readFileSync(process.argv[2], "utf8");
const start = src.indexOf("function mdRateValue");
const end = src.indexOf("function mdItemHtml");
if (start < 0 || end < 0) throw new Error("model id helpers not found");
const ctx = { String, Number, Array, Object, Date, isFinite, parseFloat };
vm.createContext(ctx);
vm.runInContext(src.slice(start, end) + ";this.mdSplitId=mdSplitId; this.mdModelRealm=mdModelRealm; this.mdModelBare=mdModelBare; this.mdProbeKey=mdProbeKey; this.mdMatch=mdMatch; this.mdAvailabilityOf=mdAvailabilityOf;", ctx);
const out = {
  colon: ctx.mdSplitId("cn:glm-5.2"),
  slash: ctx.mdSplitId("global/gpt-5.6-sol"),
  bare: ctx.mdSplitId("glm-5.2"),
  matchSlashCN: ctx.mdMatch({ id: "cn/glm-5.2" }, { realm: "cn" }),
  matchSlashGlobal: ctx.mdMatch({ id: "cn/glm-5.2" }, { realm: "global" }),
  availSlashOK: ctx.mdAvailabilityOf({ id: "global/ok" }, [], [{ model: "global:ok", status: 200, outcome: "success" }]).key,
  availColonOK: ctx.mdAvailabilityOf({ id: "global:ok" }, [], [{ model: "global/ok", status: 200, outcome: "success" }]).key,
  probeA: ctx.mdProbeKey({ realm: "cn", model: "glm-5.2" }),
  probeB: ctx.mdProbeKey({ id: "cn/glm-5.2" })
};
process.stdout.write(JSON.stringify(out));`
	f, err := os.CreateTemp(t.TempDir(), "model-id-sep-*.cjs")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(script); err != nil {
		t.Fatal(err)
	}
	f.Close()
	out, err := exec.Command(node, f.Name(), "app.js").CombinedOutput()
	if err != nil {
		t.Fatalf("model id separator node test failed: %v %s", err, out)
	}
	want := `{"colon":{"realm":"cn","bare":"glm-5.2"},"slash":{"realm":"global","bare":"gpt-5.6-sol"},"bare":{"realm":"","bare":"glm-5.2"},"matchSlashCN":true,"matchSlashGlobal":false,"availSlashOK":"ok","availColonOK":"ok","probeA":"cn:glm-5.2","probeB":"cn:glm-5.2"}`
	if strings.TrimSpace(string(out)) != want {
		t.Fatalf("model id separators=%s want %s", out, want)
	}
}

// TestAppJSAccountRowKeepsRealmTag 长账号名不能把「国际版」徽标挤出可视区。
//
// 回归背景（2026-11-06 面板截图）：`.nm` 整块吃 overflow:hidden + ellipsis，
// 徽标作为 `.nm` 的兄弟文本节点跟在名字后面，长邮箱名被截断时徽标一起被裁掉。
// 修法是名字单独包 `.nm-text`（只它截断）、徽标 flex:none。这里渲染一行真实数据，
// 断言 DOM 结构保持该形状。
func TestAppJSAccountRowKeepsRealmTag(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed; account row test skipped")
	}
	script := `const fs = require('fs');
const vm = require('vm');
const src = fs.readFileSync(process.argv[2], 'utf8');
const start = src.indexOf('function renderAccounts');
const end = src.indexOf('function renderModelLocks');
if (start < 0 || end < 0) throw new Error('renderAccounts not found');
const box = { innerHTML: '' };
const ctx = {
  Date, Math, String, Number, Array, JSON, RegExp,
  esc: s => String(s),
  remarkName: (u, n) => n,
  rateLimitRowsHtml: () => '',
  dur: () => '-', ago: () => '-',
  creditNum: n => String(n),
  fmtTok: () => '-', fmtMs: () => '-', fmtRate: () => '-',
  acctRealmFilterValue: () => '',
  $: () => box,
};
vm.createContext(ctx);
vm.runInContext(src.slice(start, end) + '\nthis.renderAccounts = renderAccounts;', ctx);
ctx.renderAccounts([{
  uid: '2de5eaa8-601f-4d95-957d-fe126593a596',
  nickname: 'renleihaokun2@gmail.com',
  realm: 'global',
  credits: 10, credits_total: 20,
}]);
process.stdout.write(box.innerHTML);`
	f, err := os.CreateTemp(t.TempDir(), "acc-row-*.cjs")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(script); err != nil {
		t.Fatal(err)
	}
	f.Close()
	out, err := exec.Command(node, f.Name(), "app.js").CombinedOutput()
	if err != nil {
		t.Fatalf("account row node test failed: %v\n%s", err, out)
	}
	html := string(out)
	// 名字必须在 .nm-text 里，徽标紧随其后（同一 .nm 容器内、不被名字吞掉）。
	wantInner := `<span class="nm-text" title="renleihaokun2@gmail.com">renleihaokun2@gmail.com</span><span class="realm-tag">国际版</span></div>`
	if !strings.Contains(html, wantInner) {
		t.Fatalf("账号名与徽标结构不对，长名会挤掉「国际版」；got=%s", html)
	}
}

// 官方价折算的金额格式化：千分位 + 两位小数；非数字给 —（页面上不能出现 NaN）。
func TestAppJSMoneyFormatting(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed; money formatting test skipped")
	}
	script := `const fs = require('fs');
const vm = require('vm');
const src = fs.readFileSync(process.argv[2], 'utf8');
const start = src.indexOf('function fmtMoney');
const end = src.indexOf('function usStat');
if (start < 0 || end < 0) throw new Error('fmtMoney not found');
const ctx = { Number, String, Math };
vm.createContext(ctx);
vm.runInContext(src.slice(start, end) + '\nthis.fmtMoney=fmtMoney;', ctx);
process.stdout.write(JSON.stringify({
  zero: ctx.fmtMoney(0),
  small: ctx.fmtMoney(7.8),
  thousand: ctx.fmtMoney(1234.567),
  negative: ctx.fmtMoney(-1234.5),
  nan: ctx.fmtMoney('abc'),
  missing: ctx.fmtMoney(undefined),
}));`
	f, err := os.CreateTemp(t.TempDir(), "money-format-*.cjs")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(script); err != nil {
		t.Fatal(err)
	}
	f.Close()
	out, err := exec.Command(node, f.Name(), "app.js").CombinedOutput()
	if err != nil {
		t.Fatalf("money formatting node test failed: %v\n%s", err, out)
	}
	const want = `{"zero":"￥0.00","small":"￥7.80","thousand":"￥1,234.57","negative":"-￥1,234.50","nan":"—","missing":"￥0.00"}`
	if strings.TrimSpace(string(out)) != want {
		t.Fatalf("money formatting=%s want %s", out, want)
	}
}

// 「已省」明细行：金额/占比/未定价标记/折叠规则都要对——这块是用户看钱的地方，
// 一旦算错（比如把未定价行也按 0 元算进占比）就会误导。
func TestAppJSSaveRows(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed; save rows test skipped")
	}
	script := `const fs = require('fs');
const vm = require('vm');
const src = fs.readFileSync(process.argv[2], 'utf8');
const escStart = src.indexOf('function esc(');
const escEnd = src.indexOf('function ago(');
const fmtStart = src.indexOf('function fmtTok(');
const fmtEnd = src.indexOf('function usStat');
const saveStart = src.indexOf('const SAVE_ROWS');
const saveEnd = src.indexOf('/* renderSaveStats');
if ([escStart, escEnd, fmtStart, fmtEnd, saveStart, saveEnd].some(v => v < 0)) throw new Error('save helpers not found');
const ctx = { Number, String, Math, Array };
vm.createContext(ctx);
vm.runInContext(
  src.slice(escStart, escEnd) + src.slice(fmtStart, fmtEnd) + src.slice(saveStart, saveEnd) +
  '\nthis.saveRowsHtml = saveRowsHtml; this.saveRowHtml = saveRowHtml;',
  ctx
);
const mk = (k, req, tok, yuan, priced, note) => ({ key: k, requests: req, total_tokens: tok, saved_yuan: yuan, priced_tokens: priced, price_note: note || '' });
const rows = [];
for (let i = 0; i < 8; i++) rows.push(mk('m' + i, 2, 1000 * (i + 1), 10 * (i + 1), 1000 * (i + 1), '入 1 · 出 2 · 缓存 0.1'));
rows.push(mk('fast-model', 3, 692000, 0, 0));
rows.push(mk('gpt-6-astra', 3, 0, 0, 0));
const collapsed = ctx.saveRowsHtml(rows, 360, false);
const all = ctx.saveRowsHtml(rows, 360, true);
const count = s => (s.match(/<tr>/g) || []).length;
process.stdout.write(JSON.stringify({
  collapsedRows: count(collapsed),
  allRows: count(all),
  hasMoney: collapsed.indexOf('￥80.00') >= 0,
  hasUnit: collapsed.indexOf('入 1 · 出 2 · 缓存 0.1') >= 0,
  unpricedTag: collapsed.indexOf('未定价') >= 0,
  unpricedDash: collapsed.indexOf('>—<') >= 0,
  topPct: collapsed.indexOf('22.2%') >= 0,
  emptyRowHidden: collapsed.indexOf('gpt-6-astra') < 0,
  covNearlyFull: ctx.fmtCoverage(99.994, 611415),
  covFull: ctx.fmtCoverage(100, 0),
  covNormal: ctx.fmtCoverage(98.24, 0),
  empty: ctx.saveRowsHtml([], 0, false),
}));`
	f, err := os.CreateTemp(t.TempDir(), "save-rows-*.cjs")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(script); err != nil {
		t.Fatal(err)
	}
	f.Close()
	out, err := exec.Command(node, f.Name(), "app.js").CombinedOutput()
	if err != nil {
		t.Fatalf("save rows node test failed: %v\n%s", err, out)
	}
	var got struct {
		CollapsedRows  int    `json:"collapsedRows"`
		AllRows        int    `json:"allRows"`
		HasMoney       bool   `json:"hasMoney"`
		HasUnit        bool   `json:"hasUnit"`
		UnpricedTag    bool   `json:"unpricedTag"`
		UnpricedDash   bool   `json:"unpricedDash"`
		TopPct         bool   `json:"topPct"`
		EmptyRowHidden bool   `json:"emptyRowHidden"`
		CovNearlyFull  string `json:"covNearlyFull"`
		CovFull        string `json:"covFull"`
		CovNormal      string `json:"covNormal"`
		Empty          string `json:"empty"`
	}
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("解析 node 输出失败: %v\n%s", err, out)
	}
	// 8 个有价模型 + 1 个未定价：折叠时 6 + 1，展开时 8 + 1（未定价行永不折叠）。
	if got.CollapsedRows != 7 || got.AllRows != 9 {
		t.Fatalf("row counts = %d/%d, want 7/9", got.CollapsedRows, got.AllRows)
	}
	if !got.HasMoney || !got.HasUnit {
		t.Fatalf("行内缺金额或单价摘要: %+v", got)
	}
	if !got.UnpricedTag || !got.UnpricedDash {
		t.Fatalf("未定价行标记不对: %+v", got)
	}
	if !got.TopPct {
		t.Fatalf("占比计算不对（80/360 应为 22.2%%）: %+v", got)
	}
	if !got.EmptyRowHidden {
		t.Fatal("0 token 的模型行不该出现在明细表里（应只在页脚计数量）")
	}
	if got.CovNearlyFull != "99.99%" {
		t.Fatalf("有未定价 token 时覆盖率=%q，应为 99.99%%（不能显示成 100.0%%）", got.CovNearlyFull)
	}
	if got.CovFull != "100.0%" || got.CovNormal != "98.2%" {
		t.Fatalf("覆盖率格式化=%q/%q", got.CovFull, got.CovNormal)
	}
	if !strings.Contains(got.Empty, "暂无用量数据") {
		t.Fatalf("空态文案不对: %q", got.Empty)
	}
}

/* ══ 设计系统 v2 护栏 ═══════════════════════════════════════════════════════
   视觉改造最容易「改着改着就散了」：令牌被删、数值列忘了右对齐、原生 checkbox
   又冒出来、导航少一项。以下四条把这几件事钉住，退化直接 go test 红。 */

// TestIndexHTMLDesignTokensComplete 设计令牌骨架必须齐备：字号 / 间距 / 圆角 /
// 阴影 / 动效 / 数字字体都定义在 :root。少一个不会报错，只会让某个组件悄悄退回
// 浏览器默认值——这种退化肉眼几乎发现不了。
func TestIndexHTMLDesignTokensComplete(t *testing.T) {
	b, err := os.ReadFile("index.html")
	if err != nil {
		t.Fatal(err)
	}
	html := string(b)
	m := darkPaletteRe.FindStringSubmatch(html)
	if m == nil {
		t.Fatal("找不到 :root 深色令牌块")
	}
	tokens := cssTokens(m[1])
	want := []string{
		"--fs-page", "--fs-title", "--fs-body", "--fs-table", "--fs-label", "--fs-num",
		"--fs-ctl", "--fs-emph", "--fs-dialog",
		"--sp-3", "--sp-4", "--sp-5", "--r-sm", "--r-md", "--r-lg", "--r-xl",
		"--sh-1", "--sh-2", "--sh-3", "--dur-1", "--dur-2", "--dur-3",
		"--font-num", "--zebra", "--h-ctl", "--h-btn", "--pad-x", "--btn-pri-1", "--chart-1",
	}
	for _, k := range want {
		if _, ok := tokens[k]; !ok {
			t.Fatalf("设计令牌 %s 缺失（会被浏览器默认值兜底，层级/间距会悄悄退化）", k)
		}
	}
}

// TestCSSNumericCellsRightAligned 表格数值列必须右对齐：数字左对齐时各行位数不同，
// 视线要来回找小数点，是最显「没做完」的细节。
func TestCSSNumericCellsRightAligned(t *testing.T) {
	b, err := os.ReadFile("index.html")
	if err != nil {
		t.Fatal(err)
	}
	re := regexp.MustCompile("(?s)\\.acc\\s+th\\.num[^{]*\\{[^}]*text-align:\\s*right")
	if !re.MatchString(string(b)) {
		t.Fatal("缺少「.acc th.num … text-align: right」规则：表格数值列会退回左对齐")
	}
}

// TestCSSSwitchIsCustom 配置页的开关必须是纯 CSS 开关（appearance:none）：
// 一旦退回原生 <input type=checkbox>，14 个开关会变成一排系统小方块——
// 这是整个面板里最「不像设计」的地方，且 DOM/name 不变，改回去不会报任何错。
func TestCSSSwitchIsCustom(t *testing.T) {
	b, err := os.ReadFile("index.html")
	if err != nil {
		t.Fatal(err)
	}
	html := string(b)
	base := regexp.MustCompile("(?s)\\.switch input\\[type=checkbox\\]\\s*\\{[^}]*appearance:\\s*none")
	if !base.MatchString(html) {
		t.Fatal(".switch input[type=checkbox] 缺少 appearance:none：原生 checkbox 会重新出现")
	}
	if !strings.Contains(html, ".switch input[type=checkbox]:checked") {
		t.Fatal("缺少开关的 :checked 态：打开后滑块不会变蓝")
	}
}

// TestIndexHTMLNavGroups 导航分组标签与视图必须一一对应：
// 分组标签丢了只是少一行小字；data-view 丢了则是「点了没反应」级别的故障。
func TestIndexHTMLNavGroups(t *testing.T) {
	b, err := os.ReadFile("index.html")
	if err != nil {
		t.Fatal(err)
	}
	html := string(b)
	if got := strings.Count(html, "class=\"nav-sec\""); got < 3 {
		t.Fatalf("导航分组标签只有 %d 个，至少要有观测/运行/系统 3 段", got)
	}
	// 只在 <nav> 里数：body/CSS 里也有 data-view="accounts"（上下文动作开关），
	// 全文件计数会把它们一起数进去。
	navStart := strings.Index(html, "id=\"navDrawer\"")
	navEnd := strings.Index(html, "</nav>")
	if navStart < 0 || navEnd < navStart {
		t.Fatal("index.html 找不到导航容器 #navDrawer")
	}
	nav := html[navStart:navEnd]
	for _, v := range []string{"accounts", "usage", "packages", "channel", "taskscenter", "models", "config", "logs"} {
		if got := strings.Count(nav, "data-view=\""+v+"\""); got != 1 {
			t.Fatalf("导航项 data-view=%q 在 <nav> 里出现 %d 次（应恰好 1 次）", v, got)
		}
	}
}

/* ══ 视觉打磨 v3 护栏 ═══════════════════════════════════════════════════
   这轮把「两套指标卡 / 四种表格缩进 / 三种控件高度」收敛成一套。以下用例只钉
   最容易悄悄退化的三件事：字号令牌、吸顶表头实色、指标卡共享规格。 */

// TestCSSNoLiteralFontSizes 组件规则里不允许再出现裸 px 字号：
// 12.5/13.5/16 这类游离值一旦散落，两套组件就会慢慢长回不同的字号。
// 令牌定义本身（:root 与浅色色板）里当然有 px，故从 "* { box-sizing" 之后开始检查。
func TestCSSNoLiteralFontSizes(t *testing.T) {
	b, err := os.ReadFile("index.html")
	if err != nil {
		t.Fatal(err)
	}
	html := string(b)
	styleStart := strings.Index(html, "<style>")
	styleEnd := strings.Index(html, "</style>")
	if styleStart < 0 || styleEnd < styleStart {
		t.Fatal("index.html 找不到内联 <style>")
	}
	css := html[styleStart:styleEnd]
	bodyStart := strings.Index(css, "* { box-sizing")
	if bodyStart < 0 {
		t.Fatal("找不到组件 CSS 起点")
	}
	body := css[bodyStart:]
	sizeRe := regexp.MustCompile(`font-size:\s*[\d.]+px`)
	fontRe := regexp.MustCompile(`font:\s*[^;]*[\d.]+px`)
	for i, line := range strings.Split(body, "\n") {
		if strings.Contains(line, "clamp(") {
			continue // 流式字号 clamp(18px, 1.3vw, …) 是刻意的响应式取值
		}
		if sizeRe.MatchString(line) || fontRe.MatchString(line) {
			t.Fatalf("组件 CSS 仍有裸 px 字号（应改用 --fs-* 令牌）：第 %d 行 %s", i+1, strings.TrimSpace(line))
		}
	}
}

// TestMobileCSSFontFloor 手机/平板数据区不允许再出现 <10.5px 的字号：
// 8.5/9.5/10px 在 390 宽的实际屏幕上很难读，且会随上游同步悄悄回退。
func TestMobileCSSFontFloor(t *testing.T) {
	b, err := os.ReadFile("mobile.css")
	if err != nil {
		t.Fatal(err)
	}
	re := regexp.MustCompile(`font-size:\s*(?:[0-9]|10(?:\.0+)?)px`)
	for i, line := range strings.Split(string(b), "\n") {
		if re.MatchString(line) {
			t.Fatalf("mobile.css 仍有 <10.5px 字号：第 %d 行 %s", i+1, strings.TrimSpace(line))
		}
	}
}

// TestAppJSExpiryAutoFold 账号多时默认折叠，账号少时默认展开；用户显式选择优先。
func TestAppJSExpiryAutoFold(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed; expiry auto fold test skipped")
	}
	script := `const fs=require('fs'),vm=require('vm');
const src=fs.readFileSync(process.argv[2],'utf8');
const start=src.indexOf('function expFolded(');
const end=src.indexOf('function expSummaryText');
if(start<0||end<0) throw new Error('expFolded not found');
function boot(stored, count) {
  const ctx={overviewData:{accounts:Array(count)},String,Map,Array,Object};
  ctx.localStorage={getItem:k=>k in stored?stored[k]:null,setItem:(k,v)=>{stored[k]=v;}};
  ctx.$=()=>({querySelectorAll:()=>[]});
  vm.createContext(ctx); vm.runInContext(src.slice(start,end)+'\nthis.expFolded=expFolded;',ctx);
  return ctx.expFolded();
}
process.stdout.write(JSON.stringify({
  many:boot({},9), few:boot({},8),
  manyOpen:boot({'wb2api.expfold.v1':'0'},19),
  fewFold:boot({'wb2api.expfold.v1':'1'},1)
}));`
	f, err := os.CreateTemp(t.TempDir(), "expiry-autofold-*.cjs")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(script); err != nil {
		t.Fatal(err)
	}
	f.Close()
	out, err := exec.Command(node, f.Name(), "app.js").CombinedOutput()
	if err != nil {
		t.Fatalf("expiry auto fold node test failed: %v\n%s", err, out)
	}
	want := `{"many":true,"few":false,"manyOpen":false,"fewFold":true}`
	if strings.TrimSpace(string(out)) != want {
		t.Fatalf("expiry auto fold=%s want %s", strings.TrimSpace(string(out)), want)
	}
}

// TestAppJSAccountDisplayName 账号名消歧：重名追加 uid4，长邮箱/长名字保留区分位。
// v5：账号列从「钉死 170px」换成弹性列，所以窄档保留 local part（renleihaokun161@…），
// 宽档（≥1200px）直接给全名——以前连 1920 都截成 renleihao…61@…，列里明明放得下。
func TestAppJSAccountDisplayName(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed; display name test skipped")
	}
	script := `const fs=require('fs'),vm=require('vm');
const src=fs.readFileSync(process.argv[2],'utf8');
const start=src.indexOf('function acctNameCounts');
const end=src.indexOf('function renderAccounts');
if(start<0||end<0) throw new Error('display helpers not found');
const state={wide:false};
const ctx={String,Map,matchMedia:()=>({matches:state.wide}),Array,Object}; vm.createContext(ctx);
vm.runInContext(src.slice(start,end)+'\nthis.acctNameCounts=acctNameCounts;this.acctDisplayName=acctDisplayName;',ctx);
const list=[{uid:'uid-1111',nickname:'dup'},{uid:'uid-2222',nickname:'dup'},{uid:'uid-3333',nickname:'renleihaokun161@gmail.com'},{uid:'uid-4444',nickname:'renleihaokun2'}];
const c=ctx.acctNameCounts(list);
const narrow={dup:ctx.acctDisplayName(list[0],c),email:ctx.acctDisplayName(list[2],c),plain:ctx.acctDisplayName(list[3],c)};
state.wide=true;
const wide={email:ctx.acctDisplayName(list[2],c),plain:ctx.acctDisplayName(list[3],c)};
process.stdout.write(JSON.stringify({narrow,wide}));`
	f, err := os.CreateTemp(t.TempDir(), "acctname-*.cjs")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(script); err != nil {
		t.Fatal(err)
	}
	f.Close()
	out, err := exec.Command(node, f.Name(), "app.js").CombinedOutput()
	if err != nil {
		t.Fatalf("account display name node test failed: %v\n%s", err, out)
	}
	want := `{"narrow":{"dup":"dup · uid-","email":"renleihaokun161@…","plain":"renleihaok…2"},` +
		`"wide":{"email":"renleihaokun161@gmail.com","plain":"renleihaokun2"}}`
	if strings.TrimSpace(string(out)) != want {
		t.Fatalf("account names=%s want %s", strings.TrimSpace(string(out)), want)
	}
}

// TestAppJSAxisTimeLabelMultiDay 跨天窗口必须带 MM-DD：只写 HH:00 会把
// 「11-20 23:00 → 11-21 19:00」读成同一天内的倒序。
func TestAppJSAxisTimeLabelMultiDay(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed; axis label test skipped")
	}
	script := `const fs=require('fs'),vm=require('vm');
const src=fs.readFileSync(process.argv[2],'utf8');
const start=src.indexOf('function fmtAxisTimeLabel');
const end=src.indexOf('function renderUsageChart');
if(start<0||end<0) throw new Error('axis helper not found');
const ctx={Date,String,Number,Math,Object}; vm.createContext(ctx);
vm.runInContext(src.slice(start,end)+'\nthis.fmtAxisTimeLabel=fmtAxisTimeLabel;',ctx);
const a=new Date(2026,10,20,23,0).getTime(), b=new Date(2026,10,21,19,0).getTime();
const same0=new Date(2026,10,21,8,0).getTime(), same1=new Date(2026,10,21,19,0).getTime();
process.stdout.write(JSON.stringify({
  multi:ctx.fmtAxisTimeLabel(a,a,b,'hour'),
  same:ctx.fmtAxisTimeLabel(same0,same0,same1,'hour'),
  day:ctx.fmtAxisTimeLabel(a,a,b,'day')
}));`
	f, err := os.CreateTemp(t.TempDir(), "axistime-*.cjs")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(script); err != nil {
		t.Fatal(err)
	}
	f.Close()
	out, err := exec.Command(node, f.Name(), "app.js").CombinedOutput()
	if err != nil {
		t.Fatalf("axis label node test failed: %v\n%s", err, out)
	}
	want := `{"multi":"11-20 23:00","same":"08:00","day":"11-20"}`
	if strings.TrimSpace(string(out)) != want {
		t.Fatalf("axis labels=%s want %s", strings.TrimSpace(string(out)), want)
	}
}

// TestCSSStickyTableHeaderOpaque 吸顶表头必须是实色：半透明表头在滚动时会把
// 下面的行透出来，看起来像表头没吸住、文字重影。
func TestCSSStickyTableHeaderOpaque(t *testing.T) {
	b, err := os.ReadFile("index.html")
	if err != nil {
		t.Fatal(err)
	}
	html := string(b)
	for _, sel := range []string{".tbl-wrap.tall thead th", ".req-wrap thead th"} {
		idx := strings.Index(html, sel)
		if idx < 0 {
			t.Fatalf("缺少吸顶表头规则 %s", sel)
		}
		block := html[idx:]
		if end := strings.Index(block, "}"); end >= 0 {
			block = block[:end]
		}
		if !strings.Contains(block, "background: var(--surface-2)") {
			t.Fatalf("%s 的表头不是实色（滚动时会透出下面的行）：%s", sel, strings.TrimSpace(block))
		}
	}
}

// TestCSSMetricCardsShared 统计卡与 KPI 卡必须共用同一组基础选择器，
// 否则「数值在上 / 标签在上」「26px / 24px」这类双规格会再次分叉。
func TestCSSMetricCardsShared(t *testing.T) {
	b, err := os.ReadFile("index.html")
	if err != nil {
		t.Fatal(err)
	}
	html := string(b)
	if !regexp.MustCompile(`(?s)\.stat,\s*\.kpi\s*\{`).MatchString(html) {
		t.Fatal("缺少 '.stat, .kpi { … }' 共享规格：两套指标卡会重新分叉")
	}
	if !regexp.MustCompile(`(?s)\.stat::before,\s*\.kpi::before\s*\{`).MatchString(html) {
		t.Fatal("缺少 '.stat::before, .kpi::before' 共享语义色轨")
	}
}

// TestCSSUsageLineGrid 账号表用量列必须是 2×2 网格（v3 的密度修复）：
// 退回 inline-flex + wrap 会让四枚 chip 竖排，行高从 62px 涨回 115px。
func TestCSSUsageLineGrid(t *testing.T) {
	b, err := os.ReadFile("index.html")
	if err != nil {
		t.Fatal(err)
	}
	html := string(b)
	if !regexp.MustCompile(`(?s)\.usage-line\s*\{[^}]*display:\s*grid`).MatchString(html) {
		t.Fatal(".usage-line 不再使用 grid：四枚 chip 会竖排，账号表行高翻倍")
	}
}

/* ══ v5 桌面端列宽预算与溢出治理 ═══════════════════════════════════════
   这些测试守的是「数字不能跑出方块」这条底线。v1.24.3 面板在 1024–1920 全宽度
   都有同一类问题：auto 布局把盈余平摊给每一列，「用量」列钉死 140px 却要装下
   139px 的四枚 chip，于是「305.7 tok/s」被画到隔壁「操作」列上。 */

// panelReadIndex 读 index.html（多个 v5 测试共用）。
func panelReadIndex(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile("index.html")
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// panelCSSRule 取某条 CSS 规则的花括号内容（选择器必须精确匹配，不许带后缀）。
func panelCSSRule(t *testing.T, html, sel string) string {
	t.Helper()
	re := regexp.MustCompile(`(?s)` + regexp.QuoteMeta(sel) + `\s*\{([^}]*)\}`)
	m := re.FindStringSubmatch(html)
	if m == nil {
		t.Fatalf("找不到 CSS 规则 %s", sel)
	}
	return m[1]
}

// TestCSSAccountTableColumnBudget 账号表必须固定布局 + 给每列显式宽度预算。
// 退回 auto 布局，列宽就会重新被内容平摊：积分/成功失败/在途/最近成功 各空出
// 70–140px，而账号列被钉在 170px、用量列被钉在 140px——两端同时出问题。
func TestCSSAccountTableColumnBudget(t *testing.T) {
	html := panelReadIndex(t)
	rule := panelCSSRule(t, html, ".acc.pool")
	if !strings.Contains(rule, "table-layout: fixed") {
		t.Fatal("账号表不再是 table-layout:fixed：列宽会重新按内容平摊，数字列又会空出大片空白")
	}
	// 列宽下限：状态 100 / 积分 110 / 用量 168 / 操作 168。
	// 用量列 168 是实测值：内容区 = 168 − 24(cell padding) = 144，最坏一行需要 139。
	for _, want := range []struct {
		nth int
		min int
	}{{3, 100}, {4, 110}, {7, 168}, {9, 168}} {
		re := regexp.MustCompile(fmt.Sprintf(`\.acc\.pool th:nth-child\(%d\)\s*\{\s*width:\s*(\d+)px`, want.nth))
		m := re.FindStringSubmatch(html)
		if m == nil {
			t.Fatalf("缺少 .acc.pool th:nth-child(%d) 的宽度预算", want.nth)
		}
		w, err := strconv.Atoi(m[1])
		if err != nil {
			t.Fatal(err)
		}
		if w < want.min {
			t.Fatalf("第 %d 列宽 %dpx 低于下限 %dpx：该列内容会挤出单元格", want.nth, w, want.min)
		}
	}
	// 账号列必须是「吃余量」的那一列，不能被写死。
	if !regexp.MustCompile(`\.acc\.pool th:nth-child\(2\)\s*\{\s*width:\s*auto`).MatchString(html) {
		t.Fatal("账号列（第 2 列）必须 width:auto 吃余量，否则宽屏下名字仍被裁")
	}
	if !regexp.MustCompile(`\.acc\.pool \.who\s*\{[^}]*max-width:\s*none`).MatchString(html) {
		t.Fatal(".acc.pool .who 必须解除 170px 的 max-width 约束")
	}
}

// TestCSSUsageChipClipsInsideBox 用量 chip 必须自带溢出兜底。
// 列宽够时 chip 恰好包住文字；真出现超长值时收缩 + 省略号，绝不能画到方块外面。
func TestCSSUsageChipClipsInsideBox(t *testing.T) {
	html := panelReadIndex(t)
	item := panelCSSRule(t, html, ".usage-item")
	if !strings.Contains(item, "min-width: 0") {
		t.Fatal(".usage-item 缺少 min-width:0：grid 轨道不会收缩，文字会溢出")
	}
	if !strings.Contains(item, "overflow: hidden") {
		t.Fatal(".usage-item 缺少 overflow:hidden：超长数值会画到 chip 外面")
	}
	if !regexp.MustCompile(`(?s)\.usage-item b,\s*\.usage-item em\s*\{[^}]*text-overflow:\s*ellipsis`).MatchString(html) {
		t.Fatal("chip 内文字缺少 nowrap + ellipsis 兜底")
	}
	cell := panelCSSRule(t, html, ".usage-cell")
	if !regexp.MustCompile(`width:\s*(1[7-9]\d|2\d\d)px`).MatchString(cell) {
		t.Fatalf(".usage-cell 宽度必须 ≥176px（当前：%s）", strings.TrimSpace(cell))
	}
}

// TestCSSConfigNumberInputNarrow 配置页的数字框必须收口。
// v1.24 里「单账号明细默认展示条数」是 1112px 宽、装一个 1 位数。
func TestCSSConfigNumberInputNarrow(t *testing.T) {
	html := panelReadIndex(t)
	re := regexp.MustCompile(`#cfgForm input\[type=number\]\s*\{\s*max-width:\s*(\d+)px`)
	m := re.FindStringSubmatch(html)
	if m == nil {
		t.Fatal("缺少 '#cfgForm input[type=number] { max-width: … }'：数字框会重新撑满整行")
	}
	w, err := strconv.Atoi(m[1])
	if err != nil {
		t.Fatal(err)
	}
	if w > 240 {
		t.Fatalf("数字框上限 %dpx 太宽（>240px）", w)
	}
	hours := panelCSSRule(t, html, ".fld-hours input")
	if !regexp.MustCompile(`max-width:\s*2[0-9]\dpx`).MatchString(hours) {
		t.Fatalf(".fld-hours input 缺少 240px 级别的 max-width：时点列表会重新撑满整格")
	}
}

// TestCSSLongTableSticky 长表必须自带滚动条 + 吸顶表头。
// .box{overflow:hidden} 会让 position:sticky 相对卡片失效，页面级滚动的表吸不住
// 表头——只有自带滚动条的 .tbl-wrap.tall 能吸。账号池 / 用量明细 / 积分扣除历史
// 都靠这条规则。
func TestCSSLongTableSticky(t *testing.T) {
	html := panelReadIndex(t)
	tall := panelCSSRule(t, html, ".tbl-wrap.tall")
	if !strings.Contains(tall, "overflow: auto") {
		t.Fatal(".tbl-wrap.tall 缺少 overflow:auto：没有滚动容器，sticky 表头不会生效")
	}
	if !regexp.MustCompile(`(?s)\.tbl-wrap\.tall thead th\s*\{[^}]*position:\s*sticky`).MatchString(html) {
		t.Fatal(".tbl-wrap.tall thead th 必须是 position:sticky（表头吸顶）")
	}
	// 至少三张长表要挂上 tall：账号池（紧凑表由 app.js 动态生成）、用量明细、积分扣除历史。
	js, err := os.ReadFile("app.js")
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(html, `class="tbl-wrap tall`) + strings.Count(string(js), `class="tbl-wrap tall`); n < 3 {
		t.Fatalf("只有 %d 张表挂了 .tbl-wrap.tall，至少应为 3 张（账号池 / 用量明细 / 积分扣除历史）", n)
	}
	if !regexp.MustCompile(`(?s)\.tbl-wrap\.acct-tall\s*\{[^}]*--tbl-max-h`).MatchString(html) {
		t.Fatal("账号池缺少 .acct-tall 的高度预算（--tbl-max-h）")
	}
}

// TestCSSKpiGridNoOrphan KPI 卡不许再出现「5+1」孤儿排布。
// auto-fit + minmax(168px) 在 1280 下算成 5 列，六张卡的第二行只剩一张。
func TestCSSKpiGridNoOrphan(t *testing.T) {
	html := panelReadIndex(t)
	kpis := panelCSSRule(t, html, ".kpis")
	if strings.Contains(kpis, "auto-fit") {
		t.Fatal(".kpis 退回 auto-fit：列数随宽度漂移，会出现 5+1 孤儿卡")
	}
	if !regexp.MustCompile(`grid-template-columns:\s*repeat\(6,`).MatchString(kpis) {
		t.Fatalf("六张 KPI 卡应显式排成 6 列（当前：%s）", strings.TrimSpace(kpis))
	}
}

// TestAppJSAccountMenuOwnsTasks 「任务」入口必须在 ⋯ 菜单里，且企业版 / 国际版不出现。
// v5 把行内按钮从 5 个收到 4 个，操作列才有空间让给账号名；国际版没有 CN 成长
// 任务（taskcenter 的 D4 门控），菜单里同样不能出现，否则点开永远是错误提示。
func TestAppJSAccountMenuOwnsTasks(t *testing.T) {
	b, err := os.ReadFile("app.js")
	if err != nil {
		t.Fatal(err)
	}
	js := string(b)
	if strings.Contains(js, `data-a="tasks"`) {
		t.Fatal("行内仍然渲染 data-a=\"tasks\" 按钮：操作列会被重新撑宽（应并入 ⋯ 菜单）")
	}
	if !regexp.MustCompile(`(?s)function openAccountMenu[\s\S]*?realm === 'cn' && !s\.enterprise[\s\S]*?add\('成长任务', 'tasks'\)`).MatchString(js) {
		t.Fatal("openAccountMenu 缺少「成长任务」菜单项（且必须同时带企业版 / 国际版守卫）")
	}
}

// TestAppJSShortUid 弹窗标题里的 uid 必须带省略号，不能裸切片。
func TestAppJSShortUid(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed; shortUid test skipped")
	}
	script := `const fs=require('fs'),vm=require('vm');
const src=fs.readFileSync(process.argv[2],'utf8');
const start=src.indexOf('function shortUid');
const end=src.indexOf('function dur(', start);
if(start<0||end<0) throw new Error('shortUid not found');
const ctx={String}; vm.createContext(ctx);
vm.runInContext(src.slice(start,end)+'\nthis.shortUid=shortUid;',ctx);
process.stdout.write(JSON.stringify({long:ctx.shortUid('0ff3a47b-d495-48b7-9c1e-2f3a4b5c6d7e'),short:ctx.shortUid('abc123')}));`
	f, err := os.CreateTemp(t.TempDir(), "shortuid-*.cjs")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(script); err != nil {
		t.Fatal(err)
	}
	f.Close()
	out, err := exec.Command(node, f.Name(), "app.js").CombinedOutput()
	if err != nil {
		t.Fatalf("shortUid node test failed: %v\n%s", err, out)
	}
	want := `{"long":"0ff3a47b…6d7e","short":"abc123"}`
	if strings.TrimSpace(string(out)) != want {
		t.Fatalf("shortUid=%s want %s", strings.TrimSpace(string(out)), want)
	}
}

func TestBatchGateBannerAndHeartbeatTelemetry(t *testing.T) {
	html := panelReadIndex(t)
	for _, want := range []string{`id="batchGateBanner"`, `id="batchGateText"`, `id="btnResumeGate"`, `name="quiet_hours"`} {
		if !strings.Contains(html, want) {
			t.Fatalf("index.html 缺少 %s", want)
		}
	}
	b, err := os.ReadFile("app.js")
	if err != nil {
		t.Fatal(err)
	}
	js := string(b)
	for _, want := range []string{`d.batch_dead_gate`, `pool/resume-gate`, `function bgHeartbeatInfo`, `['key', '按密钥']`, `quiet_hours: ['schedule', 'quiet_hours']`, `'quiet_hours'`} {
		if !strings.Contains(js, want) {
			t.Fatalf("app.js 缺少 %q", want)
		}
	}

	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed; bgHeartbeatInfo test skipped")
	}
	script := `const fs=require('fs'),vm=require('vm');
const src=fs.readFileSync(process.argv[2],'utf8');
const s1=src.indexOf('function ago(');
const e1=src.indexOf('function fmtLocalDateTime(', s1);
const s2=src.indexOf('function bgHeartbeatInfo(');
const e2=src.indexOf('function acctRowHtml(', s2);
if(s1<0||e1<0||s2<0||e2<0) throw new Error('helpers not found');
const ctx={Date,String,Number,Math,isNaN}; vm.createContext(ctx);
vm.runInContext(src.slice(s1,e1)+'\n'+src.slice(s2,e2)+'\nthis.bgHeartbeatInfo=bgHeartbeatInfo;',ctx);
const now=new Date().toISOString();
const res=ctx.bgHeartbeatInfo({last_checkin_at:now,last_checkin_status:'ok',last_balance_at:now,last_keepalive_at:now,last_keepalive_status:'renewed',last_task_at:now,last_task_summary:'旅行:派出'});
process.stdout.write(JSON.stringify(res));`
	f, err := os.CreateTemp(t.TempDir(), "hb-*.cjs")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(script); err != nil {
		t.Fatal(err)
	}
	f.Close()
	out, err := exec.Command(node, f.Name(), "app.js").CombinedOutput()
	if err != nil {
		t.Fatalf("bgHeartbeatInfo node test failed: %v\n%s", err, out)
	}
	if !strings.Contains(string(out), "旅行:派出") || !strings.Contains(string(out), "签到：成功") || !strings.Contains(string(out), "保活：已续期") {
		t.Fatalf("bgHeartbeatInfo output unexpected: %s", out)
	}
}
