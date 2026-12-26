'use strict';
import { WORKSPACES, VIEW_WORKSPACE, canonicalSubview, parseRoute, routeHash } from './routes.js';
import { $, esc, shortErr, setBusy, delayMs, pollUntilIdle } from './core/dom.js';
import {
  realmLabel, ago, shortUid, dur, parseAPITime, fmtLocalDateTime, fmtStampShort,
  trimFixed, fmtTok, fmtInt, fmtMs, fmtRate, fmtCredit, fmtCreditCompact,
  fmtCreditRatio, fmtPrice, fmtPctSigned, fmtModelRate, fmtMoney, fmtCoverage,
  fmtShare, fmtShareValue,
} from './core/format.js';
import { toast } from './components/toast.js';
import { stateBlock } from './components/state.js';
import { ACCOUNTS_PAGE } from './pages/accounts.js';
import { OBSERVABILITY_PAGE } from './pages/observability.js';
import { SYSTEM_PAGE } from './pages/system.js';
import { workspaceEyebrow } from './components/shell.js';
import { createAPI } from './core/api.js';
let currentWorkspace = 'overview';
let currentSubview = 'overview';

const TITLES = {
  overview: '总览', accounts: ACCOUNTS_PAGE.title, pool: ACCOUNTS_PAGE.subviews.pool,
  packages: ACCOUNTS_PAGE.subviews.packages, taskscenter: ACCOUNTS_PAGE.subviews.tasks,
  tasks: ACCOUNTS_PAGE.subviews.tasks, usage: OBSERVABILITY_PAGE.subviews.usage,
  channel: OBSERVABILITY_PAGE.subviews.channel, models: OBSERVABILITY_PAGE.subviews.models,
  logs: OBSERVABILITY_PAGE.subviews.logs, keys: SYSTEM_PAGE.subviews.keys,
  config: SYSTEM_PAGE.subviews.config, security: SYSTEM_PAGE.subviews.security,
};
const SUBVIEW_LABEL = {
  overview: '总览', ...ACCOUNTS_PAGE.subviews, ...OBSERVABILITY_PAGE.subviews, ...SYSTEM_PAGE.subviews,
};
/* ── 状态 ─────────────────────────────────────────────────────────── */
const LS_THEME = 'wb2api.theme';
/* 旧版本把 api_key 存在 localStorage 的 key；启动时清掉，避免控制台解耦后还
   留一份可直接用的网关密钥在浏览器里。 */
const LEGACY_LS_KEY = 'wb2api.key';
/* 控制台登录状态：启动/401 时由 auth/state 填充；登录层只显示一次。 */
let authStateCache = null;
let loginShown = false;
/* 账号备注与「积分到期提醒」折叠的本机键（同上：模块级声明放顶部，避开 TDZ）。 */
const LS_REMARKS = 'wb2api.remarks.v1', LS_EXP_FOLD = 'wb2api.expfold.v1', LS_COMP_FOLD = 'wb2api.compfold.v1';
let remarksCache = null;
let theme = 'auto'; // auto | light | dark
try { theme = localStorage.getItem(LS_THEME) || 'auto'; } catch (e) { /* 隐私模式：跟随系统 */ }
let view = 'overview';
let overviewData = null, cfgLoaded = null;
/* 配置是否已成功从服务端回填。为 false 时整张表单禁用、保存按钮禁用：
   未回填就提交会把 checkbox 的 HTML 默认值（false）写回服务端，等于用空表单
   覆盖真实配置（历史事故，plan P0-A1）。 */
let cfgReady = false;
let cfgDirty = 0;
let cfgBaseline = null; // 表单回填后的快照：dirty 判定只看用户是否改过，不把 HTML 默认值算进去
let logPin = true, loginState = null, loginTimer = null, loginPollGen = 0, pollErrCount = 0, pollInFlight = false;
// reloginUID 非空 = 当前弹窗是「给这个账号重登」而不是「添加新账号」：
// realm 跟账号走（不让选）、落盘就地改写、成功后自动解禁。
let reloginUID = null;
let refTimer = null;
let authed = false, lastRefreshAt = 0, overviewLoadedAt = 0;
let overviewInFlight = false, logsInFlight = false, queueInFlight = false, channelInFlight = false;
let reqFetchSeq = 0, logFetchSeq = 0, creditFetchSeq = 0, reqUpdatedAt = 0, logUpdatedAt = 0;
let acctMenuCloseHooked = false;
/* 视图级筛选状态（模块级声明放在文件顶部，避免顶层 go() 早于声明执行时踩 TDZ）。 */
let mdFilter = { q: '', realm: '', avail: '', cap: '', effort: '', promo: '', sort: 'usage', hideDenied: false };
let mdCatalog = [], mdAll = [], mdProbes = {}, mdProbeByKey = {}, mdProbeOf = () => undefined;
let mdLocks = [], mdRecent = [], mdAvailability = {};
let mdCatalogError = '', mdCatalogMeta = null;
/* 用量快照（by_model_realm.requests 用于使用频率排序）与基准定价模型选择。 */
let mdUsage = null, mdUsageErr = '';
let mdBaseKey = '';
let mdBaseMetric = 'cache';
/* 模型价格页状态：价格账本快照 + 当前抽屉模型 + 走势指标 + 单模型曲线缓存。 */
let mdPrice = {
  models: [], byKey: new Map(), totals: null, storage: null, tz: '', tzOffset: 0,
  nowHour: 0, nowDow: 0, generated: '', windowFrom: '', windowTo: '', seriesTruncated: 0,
  error: '', loaded: false,
};
let mdSelKey = '';
let mdMetric = 'cache';
let mdSeries = null;              // { key, state, loading, error, points, profile }
const mdSeriesCache = new Map();  // 「窗口 + 模型」→ { points, profile }
let mdSeriesSeq = 0;
let mdSearchTimer = null;
let mdChartTimer = null;
let mdLoadedAt = 0;
let mdDrawerOpen = false;
let mdDrawerReturnFocus = null;
let mdDrawerTrap = null;
const LS_MD_SEL = 'wb2api.mdsel.v1';
const LS_MD_BASE = 'wb2api.mdbase.v1';
const LS_MD_BASE_METRIC = 'wb2api.mdbasemetric.v1';
const LS_MD_HIDE_DENIED = 'wb2api.mdhidedenied.v1';
const MD_DEFAULT_BASE = 'deepseek-v4.1-flash';
try { mdSelKey = localStorage.getItem(LS_MD_SEL) || ''; } catch (e) { mdSelKey = ''; }
try { mdBaseKey = localStorage.getItem(LS_MD_BASE) || ''; } catch (e) { mdBaseKey = ''; }
try {
  const savedMetric = localStorage.getItem(LS_MD_BASE_METRIC) || '';
  if (savedMetric === 'cache' || savedMetric === 'output' || savedMetric === 'input') {
    mdBaseMetric = savedMetric;
    mdMetric = savedMetric;
  }
} catch (e) { /* 忽略 */ }
try { mdFilter.hideDenied = localStorage.getItem(LS_MD_HIDE_DENIED) === '1'; } catch (e) { mdFilter.hideDenied = false; }
let reqFilter = { q: '', outcome: '', key: '', realm: '', mismatchOnly: false };
let reqEntries = [], reqTotal = 0, reqOffset = 0, reqArchiveOn = false;
let reqExpandedIds = new Set();
let reqAutoPaused = false, logAutoPaused = false;
let reqKeysCache = [], reqKeysAt = 0;
let creditOffset = 0, creditTotal = 0;
let usDim = 'account', usCreditDim = 'account', usSort = 'total', usSortDir = -1;
let usDimQ = '', usDimRealm = '', usDimPageSize = 25, usDimPage = 1;
let usCreditSort = 'credits', usCreditSortDir = -1;
let usCreditQ = '', usCreditRealm = '', usCreditPageSize = 25, usCreditPage = 1;
let usageData = null;
let reqRangeState = null; // 请求记录的时间范围（用量页的见 trangeState）
let pkSelectedUid = '';    // 积分构成：当前查看逐包明细的账号
let pkRenderCtx = null;    // 积分构成主从上下文（切换选中账号只重绘明细）
let qcScanLoaded = false;
let qcLastGroups = null, qcLastProgress = null, qcAllFolded = false;
let qcLastEmptyTitle = '', qcLastEmptyDesc = '';
let mdBaseRowsCache = null, mdUsageMap = null;
let keysLastData = null;


/* ── 主题 ─────────────────────────────────────────────────────────── */
/* 三态循环：跟随系统 → 浅色 → 深色 → 跟随系统（与按钮 title 的承诺一致）。
   「跟随系统」时**不写 data-theme 属性**——外观交给 CSS 的
   @media (prefers-color-scheme: light) 决定。这样做有两个好处：
     1. 系统换主题时浏览器自己就跟着变，连 JS 都不需要参与；
     2. app.js 尚未执行的第一帧就已经是正确配色，不会闪一下深色。
   手动锁定后才写 [data-theme]，由显式选择器覆盖媒体查询。 */
const THEME_ORDER = ['auto', 'light', 'dark'];
const THEME_LABEL = { auto: '跟随系统', light: '浅色', dark: '深色' };
const ICON_SUN = '<circle cx="8" cy="8" r="3"/><path d="M8 1v2M8 13v2M1 8h2M13 8h2M3.2 3.2l1.4 1.4M11.4 11.4l1.4 1.4M12.8 3.2l-1.4 1.4M4.6 11.4l-1.4 1.4"/>';
const ICON_MOON = '<path d="M13.2 9.6A5.6 5.6 0 0 1 6.4 2.8a5.6 5.6 0 1 0 6.8 6.8z"/>';
/* 「自动」用半填充的圆：右半实心表示"随系统明暗走"，与太阳/月亮可区分 */
const ICON_AUTO = '<circle cx="8" cy="8" r="5.6"/><path d="M8 2.4a5.6 5.6 0 0 1 0 11.2z" fill="currentColor" stroke="none"/>';
const SYS_LIGHT_MQ = matchMedia('(prefers-color-scheme: light)');
/* 存档里的值可能是历史脏数据（旧版本只有两态），不合法就退回 auto。 */
if (THEME_ORDER.indexOf(theme) < 0) theme = 'auto';

function effTheme() {
  return theme === 'auto' ? (SYS_LIGHT_MQ.matches ? 'light' : 'dark') : theme;
}
/* applyTheme 只负责「把当前状态同步到 DOM」，不读也不写 localStorage：
   系统偏好变化时可以直接复用，不会把 auto 意外固化成某个具体主题。 */
function applyTheme() {
  const root = document.documentElement;
  if (theme === 'auto') root.removeAttribute('data-theme');
  else root.setAttribute('data-theme', theme);
  const eff = effTheme();
  const ico = $('icoTheme'), btn = $('btnTheme');
  if (ico) ico.innerHTML = eff === 'light' ? ICON_SUN : (theme === 'auto' ? ICON_AUTO : ICON_MOON);
  if (btn) {
    const next = THEME_ORDER[(THEME_ORDER.indexOf(theme) + 1) % THEME_ORDER.length];
    const tip = '主题：' + THEME_LABEL[theme] + '（点击切到「' + THEME_LABEL[next] + '」）';
    btn.title = tip;
    btn.setAttribute('aria-label', tip);
  }
}
/* 系统主题变化：只有「跟随系统」时需要重绘图标（外观本身由 CSS 自动跟随）。 */
function onSystemThemeChange() { if (theme === 'auto') applyTheme(); }
if (SYS_LIGHT_MQ.addEventListener) SYS_LIGHT_MQ.addEventListener('change', onSystemThemeChange);
else if (SYS_LIGHT_MQ.addListener) SYS_LIGHT_MQ.addListener(onSystemThemeChange); // 老内核兜底

/* 切主题时给 <html> 挂一个短暂的过渡窗口类，让颜色平滑过渡而不是硬切；
   过渡结束就摘掉——不给全站元素常驻 transition，避免无谓的合成开销。 */
let themeAnimTimer = null;
function withThemeTransition(fn) {
  const root = document.documentElement;
  root.classList.add('theme-anim');
  fn();
  if (themeAnimTimer) clearTimeout(themeAnimTimer);
  themeAnimTimer = setTimeout(() => { root.classList.remove('theme-anim'); themeAnimTimer = null; }, 320);
}
$('btnTheme').onclick = () => {
  theme = THEME_ORDER[(THEME_ORDER.indexOf(theme) + 1) % THEME_ORDER.length];
  try { localStorage.setItem(LS_THEME, theme); } catch (e) { /* 隐私模式禁写：忽略 */ }
  withThemeTransition(applyTheme);
};
applyTheme();

/* ── 请求 ─────────────────────────────────────────────────────────── */
const api = createAPI({
  onUnauthorized: () => {
    stopTimers();
    showLogin(Object.assign({}, authStateCache, { authenticated: false }));
  },
});

/* askConfirm 优先使用 controls.js 的自绘确认框（同一套视觉、可键盘操作）；
   极端情况下 controls.js 没加载成功就退回原生 confirm，保证危险操作仍有确认。 */
async function askConfirm(opts) {
  if (window.WBControls && typeof window.WBControls.confirm === 'function') {
    return window.WBControls.confirm(opts);
  }
  return window.confirm((opts && (opts.body || opts.title)) || '确认操作');
}
/* ── 时间范围控件（用量 / 请求记录共用）────────────────────────────────
   预设项：今天 / 近 24 小时 / 近 3 天 / 近 7 天 / 近 30 天 / 全部历史 / 自定义。

   为什么区间一律由前端算好再发：
     - 「今天」必须是**浏览器本地时区**的 00:00 起。服务端时区未必与浏览器一致
       （容器常挂 TZ=Asia/Shanghai，而浏览器可能在任何时区），让服务端算"今天"
       会在跨时区时切错日子。
     - 「自定义」本来就是用户挑的具体时刻，没有任何服务端推导空间。

   滚动预设（近 N 小时/天）则保留 hours 参数：服务端按整点对齐的滚动窗口与旧
   行为逐位一致，前端自己减 N 小时会多算/少算一个边界桶。 */
const TRANGE_PRESETS = [
  ['today', '今天'],
  ['24', '近 24 小时'],
  ['72', '近 3 天'],
  ['168', '近 7 天'],
  ['720', '近 30 天'],
  ['0', '全部历史'],
  ['custom', '自定义…'],
];
const TRANGE_DEFAULT = '72';
const trangeStates = new Map(); // hostId → { preset, from: Date|null, to: Date|null }

// dtLocalValue / dtLocalParse 与 <input type=datetime-local> 的取值格式互转
// （YYYY-MM-DDTHH:mm，本地时区；ES 里"带时间的日期串"按本地解析，正是我们要的）。
function dtLocalValue(d) {
  const p = n => String(n).padStart(2, '0');
  return d.getFullYear() + '-' + p(d.getMonth() + 1) + '-' + p(d.getDate()) + 'T' +
    p(d.getHours()) + ':' + p(d.getMinutes());
}
function dtLocalParse(s) {
  if (!s) return null;
  const d = new Date(s);
  return isNaN(d.getTime()) ? null : d;
}

// trangeMidnight 今天 00:00（本地时区）。
function trangeMidnight() {
  const d = new Date();
  d.setHours(0, 0, 0, 0);
  return d;
}

function trangeState(id) {
  if (!trangeStates.has(id)) {
    // 「自定义」的初始值给一段有意义的默认：今天 00:00 → 现在。
    trangeStates.set(id, { preset: TRANGE_DEFAULT, from: trangeMidnight(), to: new Date() });
  }
  return trangeStates.get(id);
}

// trangeRender 画出控件骨架（幂等：重复调用会保留当前状态）。
function trangeRender(id) {
  const host = $(id);
  if (!host) return;
  const st = trangeState(id);
  const custom = st.preset === 'custom';
  host.innerHTML =
    '<select class="tr-preset" name="tr-preset" aria-label="时间范围">' +
    TRANGE_PRESETS.map(([v, label]) =>
      '<option value="' + v + '"' + (v === st.preset ? ' selected' : '') + '>' + esc(label) + '</option>').join('') +
    '</select>' +
    '<span class="tr-custom"' + (custom ? '' : ' hidden') + '>' +
    '<input type="datetime-local" class="tr-from" name="tr-from" value="' + esc(st.from ? dtLocalValue(st.from) : '') + '" aria-label="起始时间">' +
    '<span class="tr-sep">→</span>' +
    '<input type="datetime-local" class="tr-to" name="tr-to" value="' + esc(st.to ? dtLocalValue(st.to) : '') + '" aria-label="结束时间">' +
    '</span>';
  const preset = host.querySelector('.tr-preset');
  if (preset) preset.onchange = () => {
    st.preset = preset.value;
    // 从别的预设切到自定义时，把区间重置为"今天 00:00 → 现在"，
    // 免得用户上次留下的半年区间被无声沿用。
    if (st.preset === 'custom' && (!st.from || !st.to)) { st.from = trangeMidnight(); st.to = new Date(); }
    trangeRender(id);
    trangeEmit(id);
  };
  const fromEl = host.querySelector('.tr-from');
  const toEl = host.querySelector('.tr-to');
  const readCustom = () => {
    st.from = dtLocalParse(fromEl.value);
    st.to = dtLocalParse(toEl.value);
    // 起止颠倒就地标红（不静默纠正：用户可能正输到一半）。
    const bad = st.from && st.to && st.from > st.to;
    fromEl.classList.toggle('tr-bad', !!bad);
    toEl.classList.toggle('tr-bad', !!bad);
    if (bad) return;
    trangeEmit(id);
  };
  if (fromEl) fromEl.onchange = readCustom;
  if (toEl) toEl.onchange = readCustom;
}

const trangeHandlers = new Map();
// trangeBind 渲染控件并登记变化回调。**不**在绑定时触发回调：各视图的首次加载
// 由 go() 统一驱动，这里再触发一次会让打开页面时打两遍接口。
function trangeBind(id, onChange, preset) {
  trangeHandlers.set(id, onChange);
  if (preset) trangeState(id).preset = preset;
  trangeRender(id);
}
function trangeEmit(id) {
  const fn = trangeHandlers.get(id);
  if (fn) fn();
}

// trangeQuery 把当前选择翻译成查询参数。
//   rolling=true  → 滚动预设发 hours（服务端整点对齐），今天/自定义发 from/to
//   rolling=false → 一律发 from/to（归档是线性日志，前端算区间更直观）
// 「全部历史」两者都不发。
function trangeQuery(id, rolling) {
  const st = trangeState(id);
  const q = new URLSearchParams();
  const sec = d => Math.floor(d.getTime() / 1000);
  if (st.preset === 'custom') {
    if (st.from) q.set('from', sec(st.from));
    if (st.to) q.set('to', sec(st.to));
    return q;
  }
  if (st.preset === 'today') {
    q.set('from', sec(trangeMidnight()));
    return q;
  }
  // 全部历史：滚动端点（用量）必须**显式**传 hours=0。
  //
  // 后端对「什么都不给」的缺省是 72 小时（见 panel.go 的说明：
  // 「都不给：等同于 hours=72（保持旧调用方行为）」），所以这里返回空 query 会被
  // 当成「近 3 天」—— 正是 issue #121 报的现象：选了「全部历史」，数字却和
  // 「近 3 天」一模一样。
  //
  // 非滚动端点（请求记录）没有缺省窗口：不传 from/to 即"不限起点"，保持空 query。
  if (st.preset === '0') {
    if (rolling) q.set('hours', '0');
    return q;
  }
  if (rolling) { q.set('hours', st.preset); return q; }
  q.set('from', sec(new Date(Date.now() - Number(st.preset) * 3600 * 1000)));
  return q;
}

// trangeLabel 人读口径，用于「用量总览」右上角这类需要回显区间的位置。
function trangeLabel(id) {
  const st = trangeState(id);
  const found = TRANGE_PRESETS.find(p => p[0] === st.preset);
  if (st.preset !== 'custom') return found ? found[1] : '';
  if (!st.from && !st.to) return '自定义';
  const f = d => d ? (d.getMonth() + 1) + '-' + String(d.getDate()).padStart(2, '0') + ' ' +
    String(d.getHours()).padStart(2, '0') + ':' + String(d.getMinutes()).padStart(2, '0') : '…';
  return f(st.from) + ' → ' + f(st.to);
}
function rateLimitMeta(row, now) {
  const model = String(row && row.model || '未知模型');
  const kind = String(row && row.kind || 'rate_limit');
  const resetAt = parseAPITime(row && row.reset_at);
  const until = parseAPITime(row && row.until);
  const deadline = resetAt || until;
  const remaining = deadline > now ? Math.round((deadline - now) / 1000) : 0;
  if (kind === 'model_unavailable') {
    return {
      model,
      kind,
      detail: remaining ? '预计 ' + dur(remaining) + ' 后重试' : '等待重新探测',
      title: model + '\n模型当前不可用' + (deadline ? '\n最早重试：' + fmtLocalDateTime(deadline) : ''),
    };
  }
  let detail;
  const title = [model, resetAt ? '上游重置：' + fmtLocalDateTime(resetAt) : '上游重置：时间未知'];
  if (until && resetAt && until < resetAt) {
    // 双时钟（issue #171 问题二）：黄框出现/消失由 until 决定（网关为防超长
    // 限流拖死全池，把重试封顶在 now+softRateMax），主文字却按 resetAt 显示，
    // 导致「写的解封时间」与「实际掉框时刻」不一致。此时主文字同时明示两个
    // 时刻与口径，倒计时跟随 until（与实际掉框一致，也与「模型与档位」页
    // 锁池表的 until 口径对齐）。
    const retryIn = until > now ? Math.round((until - now) / 1000) : 0;
    detail = '网关 ' + fmtLocalDateTime(until) + ' 起重试' + (retryIn ? '（剩余 ' + dur(retryIn) + '）' : '') +
      ' · 上游称 ' + fmtLocalDateTime(resetAt) + ' 恢复';
    title.push('网关最早重试：' + fmtLocalDateTime(until));
  } else {
    detail = resetAt
      ? '预计 ' + fmtLocalDateTime(resetAt) + ' 解封' + (remaining ? '（剩余 ' + dur(remaining) + '）' : '')
      : (until ? '预计 ' + fmtLocalDateTime(until) + ' 恢复（剩余 ' + dur(remaining) + '）' : '预计解封时间未知');
  }
  return { model, kind, detail, title: title.join('\n') };
}
function rateLimitRowsHtml(rows, now) {
  const list = Array.isArray(rows) ? rows.filter(row => row && row.model) : [];
  if (!list.length) return '';
  return '<div class="rate-limits">' + list.map(row => {
    const m = rateLimitMeta(row, now);
    return '<div class="rate-limit ' + (m.kind === 'model_unavailable' ? 'model-unavailable' : '') +
      '" title="' + esc(m.title) + '"><b>' + esc(m.model) + '</b><span>' + esc(m.detail) + '</span></div>';
  }).join('') + '</div>';
}

/* ── 弹层管理器 ─────────────────────────────────────────────────────
   五个 .veil 以前只有 CSS 的 display 切换：读屏不知道是对话框、Tab 会跑到背后、
   Esc 关不掉、背景还能滚。这里统一补语义与行为，open/close 两个入口是唯一开关。

   - role="dialog" / aria-modal / aria-labelledby（取弹层里的 h3）
   - 打开时记录触发元素、把焦点送进弹层；关闭时归还
   - Tab 在弹层内循环；Esc 关最上层（data-lock 的密钥门除外）
   - html.lock 锁背景滚动；点遮罩关闭（密钥门除外） */
const DLG_STACK = [];
const DLG_FOCUS_SEL = 'a[href], button:not([disabled]), input:not([disabled]), select:not([disabled]), textarea:not([disabled]), [tabindex]:not([tabindex="-1"])';

function dlgFocusables(veil) {
  return [...veil.querySelectorAll(DLG_FOCUS_SEL)].filter(el => {
    const r = el.getBoundingClientRect();
    return r.width > 0 || r.height > 0;
  });
}

function openVeil(id) {
  const veil = $(id);
  if (!veil) return;
  const dlg = veil.querySelector('.dlg');
  if (dlg) {
    dlg.setAttribute('role', 'dialog');
    dlg.setAttribute('aria-modal', 'true');
    const h = dlg.querySelector('h3');
    if (h) {
      if (!h.id) h.id = id + 'Title';
      dlg.setAttribute('aria-labelledby', h.id);
    }
  }
  if (veil.classList.contains('on') && DLG_STACK.some(x => x.veil === veil)) return;
  const prev = document.activeElement;
  veil.classList.add('on');
  document.documentElement.classList.add('lock');
  DLG_STACK.push({ veil, prev });
  setTimeout(() => {
    // 初焦点策略（v5）：以前一律落在「第一个可聚焦元素」，积分任务弹窗就把焦点
    // 压在了「全部接受」上——一个批量动作默认吃 Enter，而且它的蓝色焦点环跟真正的
    // 主按钮「一键完成可自动任务」打架，看起来像两个主按钮。
    // 现在的顺序：显式 data-autofocus → 第一个文本输入（有输入框的弹窗就是来打字的）
    // → 页脚里最后一个非主色按钮（通常是「关闭」，最不具破坏性）→ 兜底第一个。
    const f = dlgFocusables(veil);
    const field = f.find(el => el.matches &&
      el.matches('input:not([type=checkbox]):not([type=radio]):not([type=hidden]), textarea, select'));
    const auto = dlg.querySelector('[data-autofocus]');
    const dismiss = dlg.querySelector('footer button:not(.primary):not(.danger):last-of-type');
    const target = auto || field || dismiss || f[0] || dlg;
    if (target && target.focus) target.focus({ preventScroll: true });
  }, 30);
}

function closeVeil(id) {
  const veil = $(id);
  const i = DLG_STACK.findIndex(x => x.veil === veil);
  if (i < 0) { if (veil) veil.classList.remove('on'); return; }
  const { prev } = DLG_STACK.splice(i, 1)[0];
  veil.classList.remove('on');
  if (!DLG_STACK.length && !document.querySelector('.account-drawer-veil, .model-drawer-veil.open, .confirm-veil')) document.documentElement.classList.remove('lock');
  if (prev && prev.focus) { try { prev.focus({ preventScroll: true }); } catch (e) { prev.focus(); } }
}

document.addEventListener('keydown', e => {
  if (!DLG_STACK.length) return;
  // 下拉候选层/行内菜单开着时，Esc 先交给它们处理（controls.js 的 capture 监听更晚注册）
  if (document.querySelector('.sel-pop, .sel-sheet, .ctx-pop, .confirm-veil')) return;
  const top = DLG_STACK[DLG_STACK.length - 1];
  if (e.key === 'Escape') {
    e.stopPropagation();
    if (top.veil.hasAttribute('data-lock')) return;
    e.preventDefault();
    closeVeil(top.veil.id);
    return;
  }
  if (e.key === 'Tab') {
    const f = dlgFocusables(top.veil);
    if (!f.length) { e.preventDefault(); return; }
    const first = f[0], last = f[f.length - 1];
    if (!top.veil.contains(document.activeElement)) { e.preventDefault(); first.focus(); return; }
    if (e.shiftKey && document.activeElement === first) { e.preventDefault(); last.focus(); }
    else if (!e.shiftKey && document.activeElement === last) { e.preventDefault(); first.focus(); }
  }
}, true);

document.querySelectorAll('.veil').forEach(v => {
  v.addEventListener('pointerdown', e => {
    if (e.target !== v || v.hasAttribute('data-lock')) return;
    e.preventDefault();
    closeVeil(v.id);
  });
});

/* ── 控制台登录 ───────────────────────────────────────────────────── */
function showLogin(state) {
  authStateCache = state || authStateCache;
  const s = authStateCache || {};
  if (s.mode === 'none') {
    // 显式无鉴权模式没有“登录”可做；退出登录后直接回到面板。
    hideLogin();
    start();
    return;
  }
  const legacy = s.mode === 'legacy_api_key';
  $('loginTitle').textContent = legacy ? '旧版兼容登录' : '控制台登录';
  $('loginHint').textContent = legacy
    ? '当前控制台仍复用网关 api_key。输入 api_key 登录后，请在「控制台安全」设置独立密码。'
    : '请输入控制台密码（与网关 API 密钥分离）。';
  $('loginInput').placeholder = legacy ? '网关 api_key（旧版兼容）' : '控制台密码';
  $('loginInput').autocomplete = legacy ? 'off' : 'current-password';
  $('loginErr').hidden = true;
  syncAuthUi();
  if (!loginShown && !s.authenticated) {
    loginShown = true;
    openVeil('loginVeil');
    setTimeout(() => $('loginInput').focus(), 60);
  }
}

function hideLogin() {
  loginShown = false;
  closeVeil('loginVeil');
}

async function loadAuthState() {
  const s = await api('auth/state');
  authStateCache = s;
  return s;
}

async function doLogin() {
  let v = $('loginInput').value;
  if (authStateCache && authStateCache.legacy) v = v.trim();
  if (!v) return;
  try {
    const s = await api('auth/login', { method: 'POST', body: JSON.stringify({ secret: v }) });
    authStateCache = Object.assign({}, authStateCache, { authenticated: true, mode: s.mode, legacy: s.mode === 'legacy_api_key' });
    $('loginInput').value = '';
    hideLogin();
    start();
  } catch (e) {
    $('loginErr').hidden = false;
    if (e.status === 429) $('loginErr').textContent = '尝试次数过多，请稍后再试。';
    else if (e.status === 403) $('loginErr').textContent = '请求被拒绝（CSRF/Origin 校验失败），请刷新页面重试。';
    else if (e.message === 'password_not_configured') $('loginErr').textContent = '控制台密码尚未配置，请在服务器上设置 panel.auth.password_hash。';
    else if (e.status >= 500) $('loginErr').textContent = '服务器错误，请查看服务端日志。';
    else if (!e.status) $('loginErr').textContent = '网络错误，请检查连接后重试。';
    else $('loginErr').textContent = '密码或密钥不正确，请重试。';
  }
}
$('btnLogin').onclick = doLogin;
$('loginForm').addEventListener('submit', e => { e.preventDefault(); doLogin(); });

/* 控制台安全：状态文案 / legacy 横幅 / 退出登录 / 改密码。 */
function syncAuthUi() {
  const s = authStateCache;
  if (!s) return;
  const legacy = s.mode === 'legacy_api_key';
  const label = s.mode === 'password' ? '独立密码' : (legacy ? '旧版 api_key' : '无鉴权');
  if ($('secMode')) $('secMode').textContent = label;
  if ($('btnLogout')) $('btnLogout').hidden = s.mode === 'none';
  if ($('btnSecurity')) $('btnSecurity').hidden = s.mode === 'none';
  if ($('legacyBanner')) $('legacyBanner').hidden = !legacy;
  if ($('secLegacyHint')) $('secLegacyHint').hidden = !legacy;
  if ($('secCurrentLabel')) $('secCurrentLabel').textContent = legacy ? '当前 API 密钥' : '当前控制台密码';
  if ($('secCurrent')) $('secCurrent').placeholder = legacy ? '当前网关 api_key' : '先验证当前控制台密码';
  if ($('btnSecSave')) $('btnSecSave').textContent = legacy ? '设置控制台密码' : '保存安全设置';
  const ttlSec = Number(s.session_ttl_sec || 0);
  const idleSec = Number(s.session_idle_sec || 0);
  const ttlText = ttlSec > 0 ? (ttlSec % 86400 === 0 ? (ttlSec / 86400) + ' 天' : dur(ttlSec)) : (s.session_ttl || '—');
  const idleText = idleSec > 0 ? dur(idleSec) : '关闭';
  if ($('secSessionInfo')) {
    $('secSessionInfo').textContent = (s.session_persistent ? '持久化会话' : '内存会话') + ' · 保持 ' + ttlText + ' · 空闲超时 ' + idleText;
  }
function parsePolicyDurSec(strVal) {
  const s = String(strVal || '').trim();
  if (!s) return NaN;
  if (s === '0') return 0;
  let total = 0;
  const rest = s.replace(/(\d+)(h|m|s)/g, (_, n, u) => {
    total += Number(n) * (u === 'h' ? 3600 : u === 'm' ? 60 : 1);
    return '';
  });
  return rest === '' ? total : NaN;
}
function formatPolicyDurValue(strVal, secVal, zeroDefault) {
  let target = String(strVal || '').trim();
  if (target === '0s') target = '0';
  if (!target && secVal != null && Number.isFinite(Number(secVal))) {
    target = Number(secVal) === 0 && zeroDefault ? '0' : (Number(secVal) + 's');
  }
  if (/^\d+h0m0s$/.test(target)) return target.replace(/0m0s$/, '');
  if (/^\d+m0s$/.test(target)) return target.replace(/0s$/, '');
  if (/^\d+h0m$/.test(target)) return target.replace(/0m$/, '');
  return target;
}
  const syncSelectVal = (id, strVal, secVal, zeroDefault) => {
    const sel = $(id);
    if (!sel) return;
    const target = formatPolicyDurValue(strVal, secVal, zeroDefault);
    if (!target) return;
    const opts = [...sel.options];
    let hit = opts.find(o => o.value === target);
    if (!hit) {
      const targetSec = parsePolicyDurSec(target);
      if (Number.isFinite(targetSec)) {
        hit = opts.find(o => parsePolicyDurSec(o.value) === targetSec);
      }
    }
    if (hit) {
      sel.value = hit.value;
      return;
    }
    const opt = document.createElement('option');
    opt.value = target;
    opt.textContent = '当前自定义：' + target;
    sel.appendChild(opt);
    sel.value = target;
  };
  syncSelectVal('secSessionTTL', s.session_ttl, s.session_ttl_sec, false);
  syncSelectVal('secSessionIdle', s.session_idle, s.session_idle_sec, true);
}

function openSecurity() {
  navigate('system', 'security', true);
  setTimeout(() => {
    const el = $('secCurrent');
    const box = el && el.closest ? el.closest('.box') : null;
    if (box && box.scrollIntoView) box.scrollIntoView({ behavior: 'smooth', block: 'start' });
    if (el) el.focus();
  }, 180);
}
$('btnSecurity').onclick = openSecurity;
$('btnLegacySetup').onclick = openSecurity;
if ($('btnResumeGate')) $('btnResumeGate').onclick = async () => {
  const ok = await askConfirm({
    title: '恢复后台调度',
    body: '批量掉号风控闸门当前已触发。确认网络/上游已恢复，解除闸门并恢复签到/保活/旅行等定时任务？',
    confirmText: '恢复调度',
  });
  if (!ok) return;
  const btn = $('btnResumeGate');
  btn.disabled = true;
  try {
    await api('pool/resume-gate', { method: 'POST' });
    toast('已解除批量掉号风控闸门，后台调度恢复', 'ok');
    await loadOverview(true);
  } catch (e) {
    toast(e.message || '恢复失败', 'bad');
  } finally {
    btn.disabled = false;
  }
};

$('btnLogout').onclick = async () => {
  try {
    await api('auth/logout', { method: 'POST' });
  } catch (e) {
    if (e.status === 401) {
      authStateCache = Object.assign({}, authStateCache, { authenticated: false });
      stopTimers();
      showLogin(authStateCache);
    } else {
      toast('退出失败：' + e.message, 'err');
    }
    return;
  }
  authStateCache = Object.assign({}, authStateCache, { authenticated: false });
  stopTimers();
  showLogin(authStateCache);
};

$('btnSecSave').onclick = async () => {
  const cur = $('secCurrent').value;
  const np = $('secNew').value;
  const np2 = $('secNew2').value;
  const ttl = $('secSessionTTL') ? $('secSessionTTL').value : '';
  const idle = $('secSessionIdle') ? $('secSessionIdle').value : '';
  if (!cur) { toast('请先输入当前凭据', 'err'); return; }
  if (np !== '' || np2 !== '') {
    if (np.length < 12) { toast('新密码至少 12 个字符', 'err'); return; }
    if (np !== np2) { toast('两次输入的新密码不一致', 'err'); return; }
  }
  const btn = $('btnSecSave');
  const prevBtnLabel = btn.textContent;
  const done = setBusy(btn, '保存中…');
  try {
    const payload = { current_secret: cur };
    if (np) payload.new_password = np;
    if (ttl) payload.session_ttl = ttl;
    if (idle !== '') payload.session_idle = idle;
    const r = await api('auth/password', {
      method: 'POST',
      body: JSON.stringify(payload),
    });
    $('secCurrent').value = '';
    $('secNew').value = '';
    $('secNew2').value = '';
    if (r.relogin_required) {
      authStateCache = Object.assign({}, authStateCache, {
        authenticated: false, mode: 'password', legacy: false, password_set: true,
      });
      toast('控制台密码已更新，请重新登录', 'ok');
      stopTimers();
      showLogin(authStateCache);
    } else {
      await loadAuthState();
      syncAuthUi();
      toast('控制台会话保持策略已更新（当前登录保持有效）', 'ok');
    }
  } catch (e) {
    toast('设置失败：' + e.message, 'err');
  } finally {
    done(prevBtnLabel);
  }
};

// 安全卡片独立表单 secForm：拦截原生提交，回车等价点击 btnSecSave，且不干扰 cfgForm。
if ($('secForm')) {
  $('secForm').onsubmit = ev => {
    ev.preventDefault();
    $('btnSecSave').click();
  };
}
[$('secCurrent'), $('secNew'), $('secNew2')].forEach(el => {
  if (!el) return;
  el.addEventListener('keydown', ev => {
    if (ev.key !== 'Enter') return;
    ev.preventDefault();
    $('btnSecSave').click();
  });
});

/* ── 路由 ─────────────────────────────────────────────────────────── */
/* 积分包明细共享缓存：「积分构成」视图与首页「积分到期提醒」卡片共用同一份
   /panel/api/packages 数据（逐账号实时查上游，能省一次是一次）。声明在路由区
   是因为 go() 的初始调用就会触发首页卡片的渲染，必须先于它就位。 */
let lastPackages = null;
let lastPackagesAt = 0;
let expFetching = false;                       // 到期卡片在途标记（防重复打上游）
const EXP_FRESH_MS = 2 * 60 * 1000;            // 缓存新鲜窗口：2 分钟内复用

function renderSubnav(ws) {
  const host = $('subnav');
  if (!host) return;
  const def = WORKSPACES[ws];
  if (!def || def.subviews.length < 2) {
    host.hidden = true;
    host.innerHTML = '';
    return;
  }
  host.hidden = false;
  host.innerHTML = def.subviews.map(sub =>
    '<a href="' + routeHash(ws, sub) + '" class="subnav-link' +
    (sub === currentSubview ? ' on' : '') + '" data-subview="' + sub + '"' +
    (sub === currentSubview ? ' aria-current="page"' : '') + '>' +
    esc(SUBVIEW_LABEL[sub] || sub) + '</a>'
  ).join('');
}
function applyWorkspace(ws) {
  currentWorkspace = ws;
  document.querySelectorAll('.workspace').forEach(s => {
    s.hidden = s.id !== 'workspace-' + ws;
  });
  document.querySelectorAll('.workspace-link').forEach(a => {
    const on = a.dataset.workspace === ws;
    a.classList.toggle('on', on);
    if (on) a.setAttribute('aria-current', 'page'); else a.removeAttribute('aria-current');
  });
  document.body.dataset.workspace = ws;
  const picker = $('mobileWorkspace');
  if (picker) picker.value = ws;
  if ($('wsEyebrow')) {
    const eyebrow = workspaceEyebrow(ws);
    $('wsEyebrow').textContent = eyebrow;
    $('wsEyebrow').hidden = !eyebrow;
  }
  renderSubnav(ws);
}
function loadCurrentSubview() {
  if (!authed) return;
  if (view === 'overview' || view === 'accounts') {
    loadOverview(true);
    if (view === 'accounts') loadCompensation();
    return;
  }
  if (view === 'models') { mdOnEnter(); return; }
  if (view === 'keys') { loadKeys(); return; }
  if (view === 'config' || view === 'security') { loadConfig(); return; }
  if (view === 'logs') { loadLogs(); return; }
  if (view === 'usage') { loadUsage(); return; }
  if (view === 'packages') { loadPackages(); loadCreditTrend(); return; }
  if (view === 'channel') { loadChannelHealth(); chStartAuto(); return; }
  if (view === 'taskscenter') { reattachQueueView(); }
}
function go(v) {
  const sub = canonicalSubview(v);
  const ws = VIEW_WORKSPACE[sub] || 'overview';
  currentSubview = sub;
  view = sub === 'pool' ? 'accounts' : (sub === 'tasks' ? 'taskscenter' : sub);
  if (view !== 'models' && mdDrawerOpen) mdCloseDetail(false);
  applyWorkspace(ws);
  window.scrollTo(0, 0);
  const viewID = sub === 'pool' ? 'accounts' : (sub === 'tasks' ? 'taskscenter' : sub);
  document.querySelectorAll('.view').forEach(s => s.hidden = s.id !== 'view-' + viewID);
  document.body.dataset.view = view;
  if (typeof window !== 'undefined' && window.dispatchEvent) {
    window.dispatchEvent(new CustomEvent('wb:route', { detail: { workspace: ws, subview: sub } }));
  }
  if ($('ttl')) $('ttl').textContent = TITLES[sub] || WORKSPACES[ws].title;
  document.title = (TITLES[sub] || WORKSPACES[ws].title) + ' · WorkBuddy2API';
  if (authed) loadCurrentSubview();
  setTimeout(() => { markScrollables(); }, 30);
}
async function navigate(ws, sub, push) {
  const def = WORKSPACES[ws];
  if (!def) return;
  const nextSub = sub && def.subviews.includes(sub) ? sub : def.default;
  const current = routeHash(currentWorkspace, currentSubview).slice(1);
  const target = routeHash(ws, nextSub).slice(1);
  if (current !== target && !(await confirmLeaveDirtyConfig())) return;
  go(nextSub);
  if (push) history.pushState({ workspace: ws, subview: nextSub }, '', '#' + target);
  else history.replaceState({ workspace: ws, subview: nextSub }, '', '#' + target);
}
async function syncFromHistory() {
  if (historyNavBusy) return;
  const next = parseRoute();
  const canonical = routeHash(next.workspace, next.subview);
  if (next.workspace === currentWorkspace && next.subview === currentSubview) {
    if (location.hash !== canonical) {
      history.replaceState({ workspace: currentWorkspace, subview: currentSubview }, '', canonical);
    }
    return;
  }
  historyNavBusy = true;
  try {
    if (!(await confirmLeaveDirtyConfig())) {
      history.replaceState({ workspace: currentWorkspace, subview: currentSubview }, '',
        routeHash(currentWorkspace, currentSubview));
      return;
    }
    go(next.subview);
    history.replaceState({ workspace: next.workspace, subview: next.subview }, '', canonical);
  } finally {
    historyNavBusy = false;
  }
}
async function confirmLeaveDirtyConfig() {
  if (currentSubview !== 'config' || !(cfgDirty > 0)) return true;
  const ok = await askConfirm({
    title: '离开配置页',
    confirmText: '放弃并离开',
    danger: true,
    body: '当前有 ' + cfgDirty + ' 项修改尚未保存，离开将丢失这些修改。',
  });
  if (ok) cfgDirty = 0;
  return !!ok;
}
document.querySelectorAll('.workspace-link').forEach(a => a.onclick = async e => {
  e.preventDefault();
  const ws = a.dataset.workspace;
  const def = WORKSPACES[ws];
  if (!def) return;
  await navigate(ws, def.default, true);
});
if ($('mobileWorkspace')) $('mobileWorkspace').addEventListener('change', async e => {
  const ws = e.target.value;
  const def = WORKSPACES[ws];
  if (def) await navigate(ws, def.default, true);
});
if ($('subnav')) $('subnav').addEventListener('click', async e => {
  const a = e.target.closest && e.target.closest('.subnav-link');
  if (!a) return;
  e.preventDefault();
  await navigate(currentWorkspace, a.dataset.subview, true);
});
document.querySelectorAll('[data-goto]').forEach(el => {
  el.onclick = async () => {
    const next = el.dataset.goto;
    if (!next) return;
    const sub = canonicalSubview(next);
    await navigate(VIEW_WORKSPACE[sub] || 'overview', sub, true);
  };
});
addEventListener('popstate', syncFromHistory);
addEventListener('hashchange', syncFromHistory);
let historyNavBusy = false;
setTimeout(() => {
  const route = parseRoute();
  go(route.subview);
  history.replaceState({ workspace: route.workspace, subview: route.subview }, '',
    routeHash(route.workspace, route.subview));
}, 0);

/* ── 账号池 ───────────────────────────────────────────────────────── */
/* 域筛选状态：默认「全部」；选择只记本机浏览器，且只影响账号表视图。
   读取失败或历史脏值一律回退全部。声明放在账号区块开头而不是文件顶部：
   go() 的首次调用在文件尾部 setTimeout(0) 里，整个脚本求值完才执行，不会踩
   TDZ；Node 前端测试也可以从这一行起切片。 */
const LS_ACCT_REALM = 'wb2api.acctrealm.v1';
const LS_ACCT_VIEW = 'wb2api.acctview.v1';
let acctRealmFilter = '';
try {
  const v = localStorage.getItem(LS_ACCT_REALM);
  if (v === 'cn' || v === 'global') acctRealmFilter = v;
} catch (e) { /* localStorage 不可用：保持全部 */ }
let acctLastList = [];
let acctView = {
  q: '',
  status: '',
  sort: '',
  pageSize: (typeof matchMedia === 'function' && matchMedia('(max-width: 1000px)').matches) ? 20 : 50,
  dense: false,
};
try {
  const raw = JSON.parse(localStorage.getItem(LS_ACCT_VIEW) || '{}');
  if (raw && typeof raw === 'object') {
    if (typeof raw.status === 'string') acctView.status = raw.status;
    if (typeof raw.sort === 'string') acctView.sort = raw.sort;
    if (raw.pageSize === 0 || raw.pageSize === 20 || raw.pageSize === 25 || raw.pageSize === 50 || raw.pageSize === 100) {
      acctView.pageSize = raw.pageSize;
    }
    if (typeof raw.dense === 'boolean') acctView.dense = raw.dense;
  }
} catch (e) { /* 忽略脏配置 */ }
const acctPages = { cn: 1, global: 1 };
let acctAutoPaused = false;
let acctDeferredOverview = null;
let acctResetScroll = false;

function saveAcctView() {
  try {
    localStorage.setItem(LS_ACCT_VIEW, JSON.stringify({
      status: acctView.status,
      sort: acctView.sort,
      pageSize: acctView.pageSize,
      dense: acctView.dense,
    }));
  } catch (e) { /* 忽略写入失败 */ }
}

function acctRealmFilterValue() {
  return (typeof acctRealmFilter !== 'undefined' && (acctRealmFilter === 'cn' || acctRealmFilter === 'global'))
    ? acctRealmFilter : '';
}
/* syncAcctRealmTabs 同步分段控件的选中态与三个计数；list=null 表示还没有
   overview 数据（只同步选中态，计数留空，避免首屏闪 0）。 */
function syncAcctRealmTabs(list) {
  if (Array.isArray(list)) {
    let cn = 0, global = 0;
    for (const s of list) {
      if (s && s.realm === 'global') global++;
      else cn++;
    }
    const counts = { '': list.length, cn, global };
    const ids = { '': 'accCntAll', cn: 'accCntCn', global: 'accCntGl' };
    for (const k of ['', 'cn', 'global']) {
      const el = $(ids[k]);
      if (el) el.textContent = String(counts[k]);
    }
  }
  if (typeof document === 'undefined' || !document.querySelectorAll) return;
  const filter = acctRealmFilterValue();
  document.querySelectorAll('#accRealmTabs button[data-realm]').forEach(b => {
    const r = b.dataset && b.dataset.realm ? b.dataset.realm : '';
    const on = r === filter;
    if (b.classList) b.classList.toggle('on', on);
    if (b.setAttribute) b.setAttribute('aria-pressed', on ? 'true' : 'false');
  });
}
/* setAcctRealmFilter 统一入口：写 localStorage → 重渲染 → 同步控件 → 表格回顶。
   opts.render=false 供「刚添加完账号、马上要拉新 overview」时避免一次旧数据重绘。 */
function setAcctRealmFilter(v, opts) {
  v = (v === 'cn' || v === 'global') ? v : '';
  acctRealmFilter = v;
  acctPages.cn = 1;
  acctPages.global = 1;
  acctResetScroll = true;
  try { localStorage.setItem(LS_ACCT_REALM, v); } catch (e) { /* 忽略写入失败 */ }
  if (!opts || opts.render !== false) renderAccounts(acctLastList);
  syncAcctRealmTabs(acctLastList);
  if (typeof document !== 'undefined' && document.querySelectorAll) {
    document.querySelectorAll('.tbl-wrap.acct-tall').forEach(wrap => { wrap.scrollTop = 0; });
  }
}
(function bindAcctRealmTabs() {
  const tabs = $('accRealmTabs');
  if (!tabs || typeof tabs.addEventListener !== 'function') return;
  tabs.addEventListener('click', ev => {
    const b = ev.target && ev.target.closest ? ev.target.closest('button[data-realm]') : null;
    if (!b || !tabs.contains(b)) return;
    setAcctRealmFilter(b.dataset.realm || '');
  });
})();
syncAcctRealmTabs(null);

function syncAcctViewControls() {
  if ($('accQ') && $('accQ').value !== acctView.q) $('accQ').value = acctView.q;
  if ($('accStatus')) $('accStatus').value = acctView.status;
  if ($('accSort')) $('accSort').value = acctView.sort;
  if ($('accPageSize')) {
    const sel = $('accPageSize');
    const want = String(acctView.pageSize);
    if (!Array.from(sel.options || []).some(o => o.value === want) && typeof document !== 'undefined' && typeof sel.insertBefore === 'function') {
      const opt = document.createElement('option');
      opt.value = want;
      opt.textContent = '每栏 ' + want + ' 条';
      sel.insertBefore(opt, sel.firstChild);
    }
    sel.value = want;
  }
  if ($('btnAccDense')) {
    $('btnAccDense').classList.toggle('on', !!acctView.dense);
    $('btnAccDense').setAttribute('aria-pressed', acctView.dense ? 'true' : 'false');
  }
  if ($('btnAccPause')) {
    $('btnAccPause').classList.toggle('on', !!acctAutoPaused);
    $('btnAccPause').setAttribute('aria-pressed', acctAutoPaused ? 'true' : 'false');
    $('btnAccPause').textContent = acctAutoPaused ? '‖ 已暂停' : '● 实时';
  }
}
function resetAcctViewFilters() {
  acctView.q = '';
  acctView.status = '';
  acctView.sort = '';
  acctPages.cn = 1;
  acctPages.global = 1;
  acctResetScroll = true;
  saveAcctView();
  syncAcctViewControls();
  renderAccounts(acctLastList);
}
(function bindAcctFilterControls() {
  if (typeof document === 'undefined') return;
  let qTimer = null;
  if ($('accQ')) {
    $('accQ').addEventListener('input', () => {
      clearTimeout(qTimer);
      qTimer = setTimeout(() => {
        acctView.q = ($('accQ').value || '').trim();
        acctPages.cn = 1;
        acctPages.global = 1;
        acctResetScroll = true;
        renderAccounts(acctLastList);
      }, 120);
    });
  }
  if ($('accStatus')) {
    $('accStatus').addEventListener('change', () => {
      acctView.status = $('accStatus').value || '';
      acctPages.cn = 1;
      acctPages.global = 1;
      acctResetScroll = true;
      saveAcctView();
      renderAccounts(acctLastList);
    });
  }
  window.addEventListener('wb:acct-filter', ev => {
    const d = ev.detail || {};
    if (d.status && $('accStatus')) {
      $('accStatus').value = d.status;
      $('accStatus').dispatchEvent(new Event('change', { bubbles: true }));
    }
    if (d.focus === 'locks') setTimeout(() => {
      const body = $('mlBody');
      const box = body && body.closest ? body.closest('.box') : null;
      if (box && box.scrollIntoView) box.scrollIntoView({ block: 'start', behavior: 'smooth' });
    }, 80);
  });
  if ($('accSort')) {
    $('accSort').addEventListener('change', () => {
      acctView.sort = $('accSort').value || '';
      acctPages.cn = 1;
      acctPages.global = 1;
      acctResetScroll = true;
      saveAcctView();
      renderAccounts(acctLastList);
    });
  }
  if ($('accPageSize')) {
    $('accPageSize').addEventListener('change', () => {
      const n = Number($('accPageSize').value);
      acctView.pageSize = Number.isFinite(n) && n >= 0 ? n : 50;
      acctPages.cn = 1;
      acctPages.global = 1;
      acctResetScroll = true;
      saveAcctView();
      renderAccounts(acctLastList);
    });
  }
  if ($('accReset')) $('accReset').addEventListener('click', resetAcctViewFilters);
  if ($('btnAccDense')) {
    $('btnAccDense').addEventListener('click', () => {
      acctView.dense = !acctView.dense;
      saveAcctView();
      syncAcctViewControls();
      if ($('accBody')) $('accBody').classList.toggle('acct-dense', acctView.dense);
    });
  }
  if ($('btnAccPause')) {
    $('btnAccPause').addEventListener('click', () => {
      acctAutoPaused = !acctAutoPaused;
      syncAcctViewControls();
      syncAutoUpdatedNotes();
      if (!acctAutoPaused && typeof loadOverview === 'function') loadOverview(true);
    });
  }
  if ($('accBody') && typeof $('accBody').addEventListener === 'function') {
    $('accBody').addEventListener('click', ev => {
      const rb = ev.target && ev.target.closest ? ev.target.closest('[data-acct-reset]') : null;
      if (rb) { resetAcctViewFilters(); return; }
      const pb = ev.target && ev.target.closest ? ev.target.closest('[data-acct-page]') : null;
      if (!pb || pb.disabled) return;
      const realm = pb.getAttribute('data-acct-realm') || 'cn';
      const p = Number(pb.getAttribute('data-acct-page')) || 1;
      acctPages[realm] = Math.max(1, p);
      acctResetScroll = true;
      renderAccounts(acctLastList);
    });
  }
  syncAcctViewControls();
})();

/* 账号名消歧：重名昵称追加 uid4；长邮箱保留 @ 前本地段，只缩域名。
   1280/1024 的账号列只有 170px，直接省略号会把 renleihaokun1..5 截成同一个
   "renleihaoku…"，用户无法分辨。备注优先（remarkName 会覆盖这里的显示名）。 */
function acctNameCounts(list) {
  const counts = new Map();
  for (const a of list || []) {
    const raw = String((a && a.nickname) || '').trim().toLowerCase();
    if (raw) counts.set(raw, (counts.get(raw) || 0) + 1);
  }
  return counts;
}
function acctDisplayName(a, counts) {
  const raw = String((a && (a.nickname || a.name)) || '').trim() ||
    String((a && a.uid) || '').slice(0, 8);
  // v5：账号列从「钉死 170px」换成弹性列（1024 下 206px / 1440 下 300px / 宽屏 600+），
  // 所以不再需要无条件把邮箱中间截断——以前连 1920 都显示成 renleihao…n2@…，
  // 而列里明明有 600px 放得下全名。现在按列宽档位给阈值，剩下的交给 CSS 省略号
  // （.nm-text），完整名字始终在 title 里。
  const wide = typeof matchMedia === 'function' && matchMedia('(min-width: 1200px)').matches;
  const emailLimit = wide ? 34 : 20;
  const nameLimit = wide ? 30 : 12;
  let short = raw;
  if (raw.indexOf('@') > 0 && raw.length > emailLimit) {
    const local = raw.split('@')[0];
    short = local.length > 18
      ? local.slice(0, 15) + '…' + local.slice(-2) + '@…'
      : local + '@…';
  } else if (raw.length > nameLimit) {
    // 非邮箱长名：保留头尾，中间省略（尾部通常是区分号的那个数字）
    short = raw.slice(0, nameLimit - 2) + '…' + raw.slice(raw.length > nameLimit + 2 ? -2 : -1);
  }
  const count = counts ? counts.get(raw.toLowerCase()) || 0 : 0;
  if (count > 1 && a && a.uid && short.indexOf(' · ') < 0) {
    short += ' · ' + String(a.uid).slice(0, 4);
  }
  return short;
}
function acctFilterAndSortRows(rows, now) {
  const av = typeof acctView !== 'undefined' ? acctView : null;
  const q = String((av && av.q) || '').trim().toLowerCase();
  const tokens = q ? q.split(/\s+/).filter(Boolean) : [];
  const status = String((av && av.status) || '');
  const sort = String((av && av.sort) || '');
  let out = rows || [];
  if (tokens.length || status) {
    out = out.filter(s => {
      if (!s) return false;
      if (status) {
        const st = acctStateOf(s, now);
        if (status === 'available' && st !== 'available') return false;
        if (status === 'cooling' && st !== 'cooling') return false;
        if (status === 'disabled' && st !== 'disabled') return false;
        if (status === 'paused' && st !== 'paused') return false;
        if (status === 'relogin' && !(s.needs_relogin || s.refresh_token_dead)) return false;
        if (status === 'zero' && !(Number(s.credits_total) !== -1 && (s.credits == null || Number(s.credits) <= 0))) return false;
        if (status === 'ratelimited' && !(Array.isArray(s.rate_limited_models) && s.rate_limited_models.length > 0)) return false;
        if (status === 'abnormal' && st === 'available' && !s.refresh_token_dead &&
            !(Array.isArray(s.rate_limited_models) && s.rate_limited_models.length > 0)) return false;
      }
      if (tokens.length) {
        const rem = typeof remarkOf === 'function' ? remarkOf(s.uid) : '';
        const hay = [s.nickname, s.name, s.uid, s.reason, rem].map(v => String(v || '').toLowerCase()).join(' ');
        for (const tk of tokens) {
          if (!hay.includes(tk)) return false;
        }
      }
      return true;
    });
  }
  if (!sort) return out;
  const credVal = (s, asc) => {
    if (Number(s.credits_total) === -1) return 1e18;
    if (s.credits == null) return asc ? -1 : -1;
    const n = Number(s.credits);
    return Number.isFinite(n) ? n : -1;
  };
  const rankAbnormal = s => {
    if (s.needs_relogin || s.refresh_token_dead) return 0;
    const st = acctStateOf(s, now);
    if (st === 'disabled') return 1;
    if (st === 'cooling') return 2;
    if (st === 'paused') return 3;
    if (Array.isArray(s.rate_limited_models) && s.rate_limited_models.length > 0) return 4;
    return 5;
  };
  return out.slice().sort((a, b) => {
    if (sort === 'abnormal') return rankAbnormal(a) - rankAbnormal(b);
    if (sort === 'cred_desc') return credVal(b, false) - credVal(a, false);
    if (sort === 'cred_asc') return credVal(a, true) - credVal(b, true);
    if (sort === 'usage_desc') {
      return Number((b.token_usage && b.token_usage.total_tokens) || 0) -
        Number((a.token_usage && a.token_usage.total_tokens) || 0);
    }
    if (sort === 'success_desc') {
      const ta = typeof parseAPITime === 'function' ? parseAPITime(a.last_success) : 0;
      const tb = typeof parseAPITime === 'function' ? parseAPITime(b.last_success) : 0;
      return tb - ta;
    }
    return 0;
  });
}

function renderAccounts(list) {
  const tb = $('accBody');
  const all = (Array.isArray(list) ? list : []).filter(s => s && typeof s === 'object');
  acctLastList = all;
  if (!tb) return;
  const filter = acctRealmFilterValue();
  if (!all.length) {
    tb.className = 'acct-split empty';
    tb.innerHTML = emptyPoolHtml(filter);
    return;
  }
  // 保存各域表格当前的纵向滚动偏移：5 秒静默轮询替换 innerHTML 时不再弹回第 1 行。
  const savedScroll = new Map();
  const doReset = typeof acctResetScroll !== 'undefined' && acctResetScroll;
  if (!doReset && typeof document !== 'undefined' && document.querySelectorAll) {
    document.querySelectorAll('#accBody .acct-pane[data-realm]').forEach(pane => {
      const realm = pane.dataset && pane.dataset.realm;
      const wrap = pane.querySelector ? pane.querySelector('.tbl-wrap.acct-tall') : null;
      if (realm && wrap) savedScroll.set(realm, wrap.scrollTop || 0);
    });
  }
  if (typeof acctResetScroll !== 'undefined') acctResetScroll = false;

  const nameCounts = typeof acctNameCounts === 'function' ? acctNameCounts(all) : new Map();
  const now = Date.now();
  // 无总额度的旧数据按「池内最高 = 100%」画量条；跨域仍用全池最高，
  // 避免切换域筛选时同一账号的进度条百分比变来变去。企业版不限量的 1<<40
  // 哨兵必须排除，否则会把所有旧数据账号的量条压成 0。
  const maxCred = Math.max(1, ...all
    .filter(s => Number(s.credits_total) !== -1)
    .map(s => Number(s.credits) || 0));
  const groups = acctGroups(all, filter);
  // 单域筛选在 <=1280px 时由下方响应式规则占满宽度；宽屏保持半栏密度，避免行被拉得过散。
  // 两域悬殊（>=3 倍）时自动非对称分屏。
  let splitCls = 'acct-split';
  if (groups.length === 1) {
    splitCls += ' one';
  } else if (groups.length === 2) {
    const c0 = (groups[0].rows || []).length;
    const c1 = (groups[1].rows || []).length;
    if (c0 >= 3 * Math.max(1, c1)) splitCls += ' asym-cn';
    else if (c1 >= 3 * Math.max(1, c0)) splitCls += ' asym-gl';
  }
  if (typeof acctView !== 'undefined' && acctView && acctView.dense) splitCls += ' acct-dense';
  tb.className = splitCls;
  tb.innerHTML = groups.map(g => acctPaneHtml(g, nameCounts, now, maxCred)).join('');
  if (savedScroll.size && typeof document !== 'undefined' && document.querySelectorAll) {
    document.querySelectorAll('#accBody .acct-pane[data-realm]').forEach(pane => {
      const realm = pane.dataset && pane.dataset.realm;
      const wrap = pane.querySelector ? pane.querySelector('.tbl-wrap.acct-tall') : null;
      if (realm && wrap && savedScroll.has(realm)) wrap.scrollTop = savedScroll.get(realm);
    });
  }
}

/* acctPaneHtml 一个域一栏：域头 + 独立滚动表格 / 域空态。
   表格只保留 5 个数据列（账号 / 状态 / 积分 / 用量 / 操作）+ 色条列；
   成功/失败、最近成功收进账号副行，在途收进状态格，操作只留主操作 + ⋯。 */
function acctPaneHtml(g, nameCounts, now, maxCred) {
  const gl = g.realm === 'global';
  const realmKey = gl ? 'global' : 'cn';
  const allRows = g.rows || [];
  const filtered = typeof acctFilterAndSortRows === 'function' ? acctFilterAndSortRows(allRows, now) : allRows;
  const pageSize = (typeof acctView !== 'undefined' && acctView) ? (Number(acctView.pageSize) || 0) : 0;
  const pagesMap = typeof acctPages !== 'undefined' ? acctPages : null;
  const totalPages = pageSize > 0 ? Math.max(1, Math.ceil(filtered.length / pageSize)) : 1;
  const curPage = Math.max(1, Math.min(totalPages, (pagesMap && Number(pagesMap[realmKey])) || 1));
  if (pagesMap) pagesMap[realmKey] = curPage;
  const pageRows = pageSize > 0
    ? filtered.slice((curPage - 1) * pageSize, curPage * pageSize)
    : filtered;
  const matchCount = filtered.length !== allRows.length ? filtered.length : -1;
  let body;
  if (!allRows.length) {
    body = '<div class="acct-pane-empty">' + acctDomainEmptyHtml(g.realm) + '</div>';
  } else if (!filtered.length) {
    body = '<div class="acct-pane-empty"><div class="empty inline">' +
      '<div class="big">当前筛选条件下无匹配账号</div>' +
      '<div class="d">该域共有 ' + allRows.length + ' 个账号，已被搜索或状态筛选过滤。</div>' +
      '<div class="cta"><button type="button" class="xs" data-acct-reset="1">清空筛选</button></div>' +
      '</div></div>';
  } else {
    const pager = typeof pagerHtml === 'function'
      ? pagerHtml({
        total: filtered.length,
        page: curPage,
        pageSize: pageSize,
        unit: '个账号',
        attr: 'data-acct-realm="' + realmKey + '" data-acct-page',
      })
      : '';
    body = '<div class="tbl-wrap tall acct-tall">' +
      '<table class="acc pool compact">' +
      '<caption class="sr-only">' + (gl ? 'Global 国际版' : 'CN 国内版') + '账号池</caption>' +
      '<thead><tr>' +
        '<th class="mark" scope="col" aria-hidden="true"></th>' +
        '<th scope="col">账号</th><th scope="col">状态</th><th scope="col" class="num">积分</th>' +
        '<th scope="col">用量</th><th scope="col" class="c-acts"><span class="sr-only">操作</span></th>' +
      '</tr></thead><tbody>' +
      pageRows.map(s => acctRowHtml(s, nameCounts, now, maxCred)).join('') +
      '</tbody></table></div>' + pager;
  }
  return '<section class="acct-pane ' + (gl ? 'grp-global' : 'grp-cn') + '" data-realm="' +
    realmKey + '" aria-label="' + (gl ? 'Global 国际版账号池' : 'CN 国内版账号池') + '">' +
    acctPaneHeadHtml(g, now, matchCount) + body + '</section>';
}

/* acctPaneHeadHtml 域头：域徽标 / 域名 / 账号数 / 状态 chips / 域内积分。
   与行标签共用 acctGroupStats + acctStateOf，避免「域头说可用 13、表里却有 14 个可用」。 */
function acctPaneHeadHtml(g, now, matchCount) {
  const st = acctGroupStats(g.rows, now);
  const gl = g.realm === 'global';
  const chips = [];
  if (st.total) {
    chips.push('<span class="gstat ' + (st.available ? 'ok' : 'bad') + '"><i></i>可用 ' + st.available + '</span>');
    if (st.cooling) chips.push('<span class="gstat warn"><i></i>冷却 ' + st.cooling + '</span>');
    if (st.disabled) {
      const label = '禁用 ' + st.disabled + (st.relogin ? '（待重登 ' + st.relogin + '）' : '');
      const title = st.relogin
        ? ' title="已禁用；其中 ' + st.relogin + ' 个只能重新登录恢复"'
        : '';
      chips.push('<span class="gstat bad"' + title + '><i></i>' + label + '</span>');
    }
    if (st.paused) chips.push('<span class="gstat warn"><i></i>暂停 ' + st.paused + '</span>');
  }
  let credText;
  if (st.total && st.unlimited === st.total) {
    credText = '积分 不限量';
  } else if (!st.hasCred) {
    // 只有不限量号（或剩余积分全缺失）时也保留「N 不限量」计数，不能只剩一个「—」。
    credText = '积分 —' +
      (st.unlimited ? ' <span class="grp-unlim">· ' + st.unlimited + ' 不限量</span>' : '');
  } else {
    credText = '积分 <b>' + creditNum(st.rem) + '</b>' +
      (st.tot > 0 ? '<span class="of"> / ' + creditNum(st.tot) + '</span>' : '') +
      (st.unlimited ? ' <span class="grp-unlim">· ' + st.unlimited + ' 不限量</span>' : '');
  }
  const note = gl
    ? '<span class="grp-note" title="国际版无 CN 签到 / 旅行巡检 / 官方补偿体系，成长任务同样不适用；活跃上报与 token 保活照常。">签到 / 旅行 / 补偿不适用</span>'
    : '';
  const matchBadge = matchCount >= 0
    ? '<span class="grp-match">命中 ' + matchCount + ' / ' + st.total + '</span>'
    : '';
  return '<div class="acct-pane-hd">' +
    '<span class="sr-only">账号分组：</span>' +
    '<span class="grp-badge realm-' + (gl ? 'global' : 'cn') + '">' + (gl ? 'Global' : 'CN') + '</span>' +
    '<span class="grp-name">' + (gl ? '国际版' : '国内版') + '</span>' +
    '<span class="grp-count">' + st.total + ' 个账号</span>' +
    matchBadge +
    (st.total ? '<span class="grp-stats">' + chips.join('') + '</span>' : '') +
    note +
    '<span class="grp-credits" title="该域账号剩余积分 / 已知总额；企业版不限量账号不计入积分合计（剩余 / 总额）">' + credText + '</span>' +
    '</div>';
}

/* ── 账号池分域：分组、组头汇总与行渲染 ─────────────────────────────
   分组只影响展示：数据仍来自同一个 overview.accounts 数组，行操作 / 选号 /
   计费完全不变。组头与行共用同一个 acctStateOf + now，避免汇总与标签漂移。 */
function acctRealm(s) { return s && s.realm === 'global' ? 'global' : 'cn'; }

/* acctCoolInfo 把常规冷却 / 熔断 / 连败降权三个截止时间归一成同一份读数。
   口径与行内原实现一致：三者取剩余最长者；b/d 同时给行标签判断「熔断/降权」。 */
function acctCoolInfo(s, now) {
  now = typeof now === 'number' ? now : Date.now();
  const base = Number(s.cool_remaining_sec) || 0;
  const bl = (new Date(s.breaker_until || 0) - now) / 1000;
  const dg = (new Date(s.degrade_until || 0) - now) / 1000;
  const sec = Math.max(base, bl > 0 ? bl : 0, dg > 0 ? dg : 0);
  return { sec, bl, dg, base };
}
/* 与后端口径一致：disabled → paused → cooling → available。 */
function acctStateOf(s, now) {
  if (s.disabled) return 'disabled';
  if (s.paused) return 'paused';
  if (acctCoolInfo(s, now).sec > 0) return 'cooling';
  return 'available';
}
/* acctGroupStats 组头汇总。积分只统计有限数字：缺失 / null 显示 —，不伪造 0；
   credits_total=-1 是「企业版不限量」透出值，单独计数且不计入积分合计（剩余 / 总额）。 */
function acctGroupStats(rows, now) {
  const st = {
    total: 0, available: 0, cooling: 0, disabled: 0, paused: 0,
    relogin: 0, rem: 0, tot: 0, hasCred: false, unlimited: 0,
  };
  for (const s of rows || []) {
    st.total++;
    const k = acctStateOf(s, now);
    if (k === 'available') st.available++;
    else if (k === 'cooling') st.cooling++;
    else if (k === 'disabled') st.disabled++;
    else if (k === 'paused') st.paused++;
    if (s.needs_relogin) st.relogin++;
    // credits_total=-1 是企业版不限量哨兵（上游 limitNum=-1）：此时 credits 是
    // 1<<40 的占位值，不是余额。只计数，不并入域级剩余/总额（与 creditline.Snapshot 同口径）。
    const unlimited = Number(s.credits_total) === -1;
    if (unlimited) st.unlimited++;
    if (!unlimited && s.credits != null) {
      const c = Number(s.credits);
      if (Number.isFinite(c)) { st.rem += c; st.hasCred = true; }
    }
    const t = Number(s.credits_total);
    if (Number.isFinite(t) && t > 0) st.tot += t;
  }
  return st;
}
/* acctGroups 按域分组：CN 在前、Global 在后；筛选到某域时即使 0 个也返回
   该组（配合域空态解释为什么没有账号）。 */
function acctGroups(list, filter) {
  const cn = [], global = [];
  for (const s of list || []) {
    if (acctRealm(s) === 'global') global.push(s); else cn.push(s);
  }
  if (filter === 'cn') return [{ realm: 'cn', rows: cn }];
  if (filter === 'global') return [{ realm: 'global', rows: global }];
  const out = [];
  if (cn.length) out.push({ realm: 'cn', rows: cn });
  if (global.length) out.push({ realm: 'global', rows: global });
  return out;
}
/* realmTag 只给 Global 加「国际版」：CN 是默认域，逐行再加「国内版」只会增加噪音。 */
function realmClass(realm) {
  return realm === 'global' ? 'realm-global' : 'realm-cn';
}
function realmBadge(realm, label) {
  const key = realm === 'global' ? 'global' : 'cn';
  return '<span class="realm-tag ' + realmClass(key) + '">' + esc(label || realmLabel(key)) + '</span>';
}
function realmTag(realm, cls) {
  if (realm !== 'global') return '';
  return '<span class="realm-tag realm-global' + (cls ? ' ' + cls : '') + '">国际版</span>';
}

/* bgHeartbeatInfo 汇总单账号最近一次后台保号任务时间戳与结果（签到 / 余额 / 保活 / 旅行·活动）。 */
function bgHeartbeatInfo(s) {
  if (!s) return { short: '', col8: '', tip: '' };
  const tips = [];
  const items = [];
  const ciLabels = { ok: '成功', already: '已签', error: '失败' };
  const kaLabels = { renewed: '已续期', skipped_fresh: '未临期跳过', skipped_rt_dead: 'RT已失效跳过', error: '失败' };
  const parseTs = ts => {
    if (typeof parseAPITime === 'function') return parseAPITime(ts);
    const text = String(ts || '');
    if (!text || text.startsWith('0001-')) return 0;
    const ms = Date.parse(text);
    return Number.isFinite(ms) ? ms : 0;
  };
  const pushItem = (shortTag, label, ts, statusText) => {
    const ms = parseTs(ts);
    if (!ms) return;
    const rel = ago(ts);
    tips.push(label + '：' + (statusText ? statusText + '（' + rel + '）' : rel));
    items.push({ ms, short: shortTag + ' ' + rel });
  };
  pushItem('签', '签到', s.last_checkin_at, ciLabels[s.last_checkin_status] || s.last_checkin_status);
  pushItem('余', '余额', s.last_balance_at, '');
  pushItem('保', '保活', s.last_keepalive_at, kaLabels[s.last_keepalive_status] || s.last_keepalive_status);
  pushItem('务', '任务', s.last_task_at, s.last_task_summary || '');
  if (!items.length) return { short: '', col8: '', tip: '' };
  items.sort((a, b) => b.ms - a.ms);
  const top = items[0];
  const shortParts = [];
  const ck = items.find(x => x.short.startsWith('签 '));
  if (ck) shortParts.push(ck.short);
  if (top && (!ck || top !== ck)) shortParts.push(top.short);
  const bal = items.find(x => x.short.startsWith('余 '));
  if (shortParts.length < 2 && bal && !shortParts.includes(bal.short)) shortParts.push(bal.short);
  return {
    short: shortParts.slice(0, 2).join(' · '),
    col8: top.short,
    tip: '后台保号心跳：\n' + tips.join('\n'),
  };
}

function acctRowHtml(s, nameCounts, now, maxCred) {
  if (!(maxCred > 0)) maxCred = 1;
  const uid = String(s.uid || '');
  const dispName = typeof acctDisplayName === 'function'
    ? acctDisplayName(s, nameCounts)
    : (s.nickname || uid.slice(0, 8));
  const ci = acctCoolInfo(s, now);
  const cool = ci.sec;
  const state = acctStateOf(s, now);
  let cls = '', tag;
  if (state === 'disabled') {
    cls = 'off';
    // needs_relogin：refresh token 已被上游作废，解冻/等时间都救不回，只能重登。
    // 必须与「封禁 / 人工停用」在标签上分开，否则运维会去点解冻、或者干等它自己好。
    tag = s.needs_relogin
      ? '<span class="tag bad" title="refresh token 已被上游作废：revive 救不回，只能重新登录">待重登</span>'
      : '<span class="tag bad">已禁用</span>';
  }
  else if (state === 'paused') {
    cls = 'cool';
    const pauseTip = s.enterprise
      ? '已暂停选号（不参与对话分配；仍照常保活 / 刷新额度）'
      : '已暂停选号（不参与对话分配；仍照常参与签到 / 活跃上报 / 保活 / 刷新余额 / 旅行）';
    tag = '<span class="tag warn" title="' + esc(pauseTip) + '">已暂停选号</span>';
  }
  else if (state === 'cooling') {
    cls = 'cool';
    const kind = ci.bl > Math.max(ci.base, ci.dg > 0 ? ci.dg : 0) ? '熔断'
      : (ci.dg > ci.base ? '连败降权' : (s.cool_kind === 'hard_credit' ? '积分冷却' : '限流冷却'));
    tag = '<span class="tag warn" title="' + esc(kind + '，剩余 ' + dur(cool)) + '">' + kind + ' · ' + dur(cool) + '</span>';
  } else tag = '<span class="tag ok">可用</span>';
  // RT 判死但 AT 还活着：号此刻仍可用（chat 不受影响），黄标提醒趁 AT 没过期赶紧重登——
  // AT 一过期这个号就真的不能用了。与「已禁用」是两个维度，所以单独一枚标签。
  let rtTag = '';
  if (!s.disabled && s.refresh_token_dead) {
    const expMs = parseAPITime(s.access_token_expires_at);
    const left = expMs ? Math.max(0, Math.round((expMs - now) / 1000)) : 0;
    rtTag = '<span class="tag warn" title="refresh token 已失效（无法续期）；access token 到期后只能重新登录">RT 已失效' +
      (left > 0 ? ' · AT 剩 ' + dur(left) : '') + '</span>';
  }
  const hb = bgHeartbeatInfo(s);
  const lastOk = s.last_success ? ago(s.last_success) : '—';
  const inFlight = Number(s.in_flight) > 0
    ? '<span class="tag mute" title="当前在途请求">在途 ' + Number(s.in_flight) + '</span>' : '';
  const rateList = Array.isArray(s.rate_limited_models) ? s.rate_limited_models.filter(r => r && r.model) : [];
  let rateSummary = '';
  let rateTitle = '';
  if (rateList.length) {
    let earliest = Infinity;
    rateTitle = rateList.map(row => {
      const m = rateLimitMeta(row, now);
      const until = parseAPITime(row.until) || parseAPITime(row.reset_at);
      if (until > now) earliest = Math.min(earliest, until - now);
      return m.model + '：' + m.detail;
    }).join('\n');
    const left = Number.isFinite(earliest) ? dur(Math.round(earliest / 1000)) : '';
    rateSummary = rateList.length + ' 个模型限流' + (left ? ' · 最早 ' + left + ' 后恢复' : '');
  }
  const pauseSub = state === 'paused' ? (hb.short ? '保号: ' + hb.short : '保号任务照常运行') : '';
  const subText = s.reason ? String(s.reason) : (rateSummary || pauseSub || ('最近成功 ' + lastOk));
  const statusTitle = [
    s.reason ? '原因：' + s.reason : '',
    rateTitle,
    hb.tip,
    '最近成功 ' + lastOk,
  ].filter(Boolean).join('\n');
  const secondaryTag = rtTag || inFlight;
  const short = uid.length > 16 ? uid.slice(0, 16) + '…' : uid;
  // 企业版不限量：上游 limitNum == -1，网关以 credits_total=-1 透出（见 upstream
  // enterpriseUnlimitedTotal）。此时剩余额度不参与展示，直接标「不限」。
  const unlimited = s.credits_total === -1;
  const cred = unlimited ? '不限'
    : (s.credits == null ? '—'
      : (fmtTok(s.credits) + (s.credits_total > 0 ? '<span class="of">/' + fmtTok(s.credits_total) + '</span>' : '')));
  // 有总额度（credits_total）→ 进度条按自身 剩余/总额 百分比；旧数据无总额 → 退回池内最高=100%
  const pct = unlimited ? 100
    : (s.credits_total > 0
      ? Math.min(100, Math.round((s.credits || 0) / s.credits_total * 100))
      : Math.round((s.credits || 0) / maxCred * 100));
  // 成本台账 tooltip（model_costs）：每模型实测单价（≤0 = 实测免费），运维据此
  // 看「为什么总选它」——免费号垄断 / 单价排序一眼可见。
  let credTip;
  if (unlimited) credTip = '企业版不限量（上游 limitNum=-1）';
  else if (s.credits_total > 0) {
    credTip = (s.enterprise ? '企业版剩余额度 ' : '剩余 ')
      + s.credits + ' / ' + (s.enterprise ? '分配 ' : '总额 ') + s.credits_total + '（' + pct + '%）';
  } else credTip = '积分（相对池内最高）';
  const costs = (s.model_costs || []).filter(c => c.model);
  if (costs.length) {
    credTip += '\n实测单价（credits/1K）：\n' + costs.map(c =>
      '  ' + c.model + '：' + (c.cost_per_1k <= 0 ? '免费' : c.cost_per_1k)).join('\n');
  }
  const tu = s.token_usage || {};
  const req = tu.request_count || 0;
  const totalTok = fmtTok(tu.total_tokens);
  const totalTokUnit = totalTok === '—' ? '' : '<em>tok</em>';
  const latency = fmtMs(tu.last_latency_ms);
  const rate = fmtRate(tu.last_tokens_per_second);
  // 双栏用量格只有一列 chip 宽度：速率在紧凑表里只显示数值，单位保留在 title；
  // 否则「64.0 tok/s」会被 chip 的 ellipsis 截成「64.0 t…」。
  const rateText = Number(tu.last_tokens_per_second) > 0
    ? Number(tu.last_tokens_per_second).toFixed(1) : '—';
  const usageTitle = '最近一次：' + req + ' 次 / ' + totalTok + ' tok / 延迟 ' + latency + ' / ' + rate;
  const success = Number(s.success_count) || 0;
  const failed = Number(s.err_total) || 0;
  // 双栏账号列只有 ~170px：可见副行只放 uid8 + 成功/失败压缩值；完整
  // 「成功 N / 失败 M / 最近成功 X」进 title，最近成功另在状态格底部给一行。
  const subLine = 'uid ' + short + ' · ' + success + '/' + failed;
  const subTitle = 'uid ' + short + ' · 成功 ' + success + ' / 失败 ' + failed +
    ' · 最近成功 ' + lastOk + (hb.tip ? ' · ' + hb.tip : '');
  const primary = acctPrimaryAction(s, now);
  // 主操作统一由 acctPrimaryAction 决定；重登保留字面 data-a="relogin"，
  // 既有前端契约/自动化直接按这个属性定位行内重登入口。
  const primaryAttr = primary && primary.a === 'relogin' ? 'data-a="relogin"' : null;
  const primaryBtn = primary
    ? '<button class="xs ' + primary.cls + '" ' + (primaryAttr || ('data-a="' + primary.a + '"')) + ' data-u="' + esc(uid) + '" title="' + esc(primary.title) + '">' + esc(primary.label) + '</button>'
    : '';
  const moreTitle = (s.enterprise || acctRealm(s) === 'global')
    ? '签到 / 余额 / 暂停 / 重登 / 禁用 / 移除'
    : '签到 / 余额 / 暂停 / 任务 / 重登 / 禁用 / 移除';
  return '<tr class="' + cls + '" data-uid="' + esc(uid) + '" data-realm="' + acctRealm(s) + '" title="uid: ' + esc(uid) + '">' +
    '<td class="mark" aria-hidden="true"><i></i></td>' +
    // 名字单独包一层 .nm-text：省略号只作用于名字，realm 徽标固定不收缩——
    // 否则长邮箱名会把徽标一起裁掉（2026-11-06 面板截图反馈）。
    '<td class="who"><div class="nm"><button type="button" class="nm-text link-btn" data-a="detail" data-u="' + esc(uid) + '" title="' + esc(s.nickname || '') + '">' + remarkName(uid, esc(dispName)) + '</button>' + realmTag(acctRealm(s)) + (s.enterprise ? '<span class="realm-tag realm-enterprise">企业版</span>' : '') + '</div><div class="id" title="' + esc(subTitle) + '">' + esc(subLine) + '</div></td>' +
    '<td class="status-cell" title="' + esc(statusTitle) + '">' + tag + secondaryTag +
      '<div class="status-sub">' + esc(subText) + '</div></td>' +
    '<td class="cred" title="' + esc(credTip) + '"><div class="n">' + cred + '</div><div class="bar"><i style="width:' + pct + '%"></i></div></td>' +
    '<td class="usage-cell" title="' + esc(usageTitle) + '"><span class="usage-line" aria-label="' + esc(usageTitle) + '">' +
      '<span class="usage-item usage-count"><b>' + req + '</b><em>次</em></span>' +
      '<span class="usage-item usage-total"><b>' + totalTok + '</b>' + totalTokUnit + '</span>' +
      '<span class="usage-item usage-latency' + (Number(tu.last_latency_ms) > 2000 ? ' slow' : '') + '"><b>' + latency + '</b></span>' +
      '<span class="usage-item usage-rate' + (Number(tu.last_tokens_per_second) > 0 && Number(tu.last_tokens_per_second) < 10 ? ' slow' : '') + '"><b>' + rateText + '</b></span>' +
    '</span></td>' +
    '<td class="acts">' + primaryBtn +
      '<button class="xs ghost more-btn" data-a="more" data-u="' + esc(uid) + '" aria-haspopup="menu" aria-expanded="false" title="更多操作：' + esc(moreTitle) + '">⋯</button>' +
    '</td></tr>';
}

/* acctPrimaryAction 每行只留一个最该点的动作：
   待重登 / RT 判死 → 重登；禁用 / 冷却 → 解冻；暂停 → 恢复；
   CN 个人号 → 签到/已签；其余 → 余额/额度。完整动作全集在 ⋯ 菜单里。 */
function acctPrimaryAction(s, now) {
  if (!s) return null;
  if (s.needs_relogin || s.refresh_token_dead) {
    return { a: 'relogin', label: '重登', cls: 'soft',
      title: '重新扫码登录该账号：凭证就地更新，保留 device_token' };
  }
  if (s.disabled) {
    return { a: 'revive', label: '解冻', cls: 'soft', title: '解冻，恢复参与选号' };
  }
  if (s.paused) {
    return { a: 'resume', label: '恢复', cls: 'soft', title: '恢复选号' };
  }
  if (acctCoolInfo(s, now).sec > 0) {
    return { a: 'revive', label: '解冻', cls: 'soft', title: '解冻，恢复参与选号' };
  }
  if (!s.enterprise && acctRealm(s) === 'cn') {
    return { a: 'checkin', label: s.checkin_done ? '已签' : '签到', cls: 'ghost',
      title: s.checkin_done ? '今日已签到；点击可重新签到并刷新余额' : '立即签到并刷新余额' };
  }
  return { a: 'balance', label: s.enterprise ? '额度' : '余额', cls: 'ghost',
    title: s.enterprise ? '刷新企业版已分配额度（上游 get-enterprise-user-usage）' : '刷新该账号余额' };
}

/* acctDomainEmptyHtml 筛选到某域但没有账号：栏头已经解释了当前域，下面给
   带域预选的 CTA；全池为空时走 emptyPoolHtml，不出现「栏头 + 空态」双层空。 */
function acctDomainEmptyHtml(realm) {
  const gl = realm === 'global';
  const name = gl ? '国际版' : '国内版';
  return '<div class="empty inline" data-realm="' + realm + '">' +
    '<div class="big">还没有' + name + '账号</div>' +
    '<div class="d">' + (gl
      ? '国际版账号独立分池，走 workbuddy.ai 上游；登录后会自动完成注册激活与试用额度领取。若配置关闭了 global.enabled，国际版账号会并入 CN 显示。'
      : '国内版账号走 CN 上游；添加后即可参与选号、签到与成长任务。') + '</div>' +
    '<div class="cta"><button class="primary" data-a="add" data-realm="' + realm + '">添加' + name + '账号</button></div>' +
    '</div>';
}

/* emptyPoolHtml 全池为空：CTA 跟随当前筛选预选域，避免用户点「添加账号」后
   在另一端找不到刚加的号。 */
function emptyPoolHtml(filter) {
  const gl = filter === 'global', cn = filter === 'cn';
  const label = gl ? '添加国际版账号' : cn ? '添加国内版账号' : '添加账号';
  const realmAttr = gl ? ' data-realm="global"' : cn ? ' data-realm="cn"' : '';
  return '<div class="acct-pool-empty"><div class="empty">' +
    '<div class="ico"><svg viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.4"><circle cx="8" cy="5.5" r="2.6"/><path d="M2.8 13.5c.6-2.6 2.7-4 5.2-4s4.6 1.4 5.2 4"/></svg></div>' +
    '<div class="big">账号池是空的</div>' +
    (gl || cn ? '<div class="d">当前只显示' + (gl ? '国际版' : '国内版') + '账号。' + (gl ? '若配置关闭了 global.enabled，国际版账号会并入 CN 显示。' : '') + '</div>' : '') +
    '添加一个 WorkBuddy 账号后，这里会显示它的可用状态、积分与用量' +
    '<div class="cta"><button class="primary" data-a="add"' + realmAttr + '>' + label + '</button></div>' +
    '</div></div>';
}

// renderModelLocks 模型锁池：哪些模型不能用、锁了几个号、还要锁多久。
// 后端 model_locks 已按「整池不可用 → 没号可用 → 部分限流」排好序，这里只做展示。
function renderModelLocks(rows) {
  const tb = $('mlBody');
  if (!tb) return;
  const note = $('mlNote');
  const wrap = tb.closest ? tb.closest('.tbl-wrap') : null;
  if (!rows || !rows.length) {
    if (wrap) wrap.hidden = true;
    tb.innerHTML = '';
    if (note) note.textContent = '当前没有模型级限流';
    return;
  }
  if (wrap) wrap.hidden = false;
  const STATE = { locked: ['bad', '整池不可用'], starved: ['warn', '没号可用'], partial: ['warn', '部分限流'] };
  const left = iso => {
    const ms = parseAPITime(iso);
    return ms ? dur(Math.max(0, Math.round((ms - Date.now()) / 1000))) : '—';
  };
  tb.innerHTML = rows.map(r => {
    const st = STATE[r.state] || ['mute', r.state || '—'];
    const realm = r.realm === 'global' ? '国际版' : '国内版';
    return '<tr>' +
      '<td>' + esc(r.model) + '</td>' +
      '<td>' + realmBadge(r.realm, realm) + '</td>' +
      '<td><span class="tag ' + st[0] + '">' + st[1] + '</span></td>' +
      '<td class="num">' + (r.servable || 0) + ' / ' + (r.total || 0) + '</td>' +
      '<td class="num">' + (r.locked || 0) + '</td>' +
      '<td class="num">' + left(r.unlock_at || r.fully_unlock_at) + '</td>' +
      '<td class="num">' + left(r.fully_unlock_at) + '</td>' +
      '<td>' + (r.reason ? '<div class="note">' + esc(r.reason) + '</div>' : '—') + '</td>' +
      '</tr>';
  }).join('');
  if (note) {
    const bad = rows.filter(r => r.state === 'locked' || r.state === 'starved').length;
    note.textContent = bad ? bad + ' 个模型整池不可用' : rows.length + ' 个模型部分限流';
  }
}

/* setStat 写入统计条数值。值为 0 时加 .zero 把颜色退成中性灰：
   一排彩色的 0（绿 0 / 红 0 / 黄 0）会把真正需要关注的数字淹没，
   而"0 个已禁用"本来就不是需要警觉的信息。 */
function setStat(id, v) {
  const el = $(id);
  if (!el) return;
  // 缺字段 / NaN 一律显示破折号：以前 undefined 会渲染成字面量 "undefined"、
  // NaN 会渲染成 "NaN"，再被当成真实统计读（plan P0-A3）。
  let shown = v;
  if (v == null || v === '') shown = '—';
  else if (typeof v === 'number' && !Number.isFinite(v)) shown = '—';
  el.textContent = shown;
  const head = String(shown).split('/')[0].trim();
  const n = Number(head);
  el.classList.toggle('zero', head !== '—' && head !== '-' && head !== '' && Number.isFinite(n) && n === 0);
  // 零值时连顶部语义色轨一起退成中性，否则数字灰了、轨道还在亮绿/亮红。
  el.closest('.stat, .kpi')?.classList.toggle('zero', head !== '—' && head !== '-' && head !== '' && Number.isFinite(n) && n === 0);
}

function flushDeferredOverview() {
  if (!acctDeferredOverview) return;
  const dd = acctDeferredOverview;
  acctDeferredOverview = null;
  renderAccounts(dd.accounts || []);
  syncAcctRealmTabs(dd.accounts || []);
}

async function loadOverview(opts) {
  const isObj = opts && typeof opts === 'object';
  const quiet = isObj ? !!opts.quiet : !!opts;
  const isPoll = isObj && !!opts.poll;
  if (isPoll && (overviewInFlight || acctAutoPaused)) return;
  if (quiet && overviewInFlight) return;
  overviewInFlight = true;
  try {
    const d = await api('overview');
    overviewData = d;
    if (typeof window !== 'undefined') window.WBOverview = d;
    overviewLoadedAt = Date.now();
    syncAutoUpdatedNotes();
    if (typeof window !== 'undefined' && window.dispatchEvent) {
      window.dispatchEvent(new CustomEvent('wb:overview', { detail: d }));
    }
    setStat('sTotal', d.total);
    setStat('sHealthy', d.healthy);
    setStat('sCooling', d.cooling);
    setStat('sDisabled', d.disabled);
    // 暂停选号单列（issue #125）：它只关选号、照常签到保活，与禁用是两种状态。
    if ($('sPaused')) setStat('sPaused', d.paused);
    // 企业版不限量账号的 credits_total = -1（上游 limitNum=-1），不是真实额度：
    // 算进「总积分」会把分母做小、剩余率算错（plan P0-A3）。
    const accts = d.accounts || [];
    const rtDead = accts.reduce((n, s) => n + (!s.disabled && s.refresh_token_dead ? 1 : 0), 0);
    const disabledSub = $('sDisabledSub');
    if (disabledSub) {
      const dParts = [];
      if (Number(d.needs_relogin) > 0) dParts.push('待重登 ' + d.needs_relogin);
      if (rtDead > 0) dParts.push('RT失效 ' + rtDead);
      disabledSub.textContent = dParts.join(' · ');
    }
    // credits_total=-1 的企业不限量账号，credits 是 1<<40 哨兵而不是余额：
    // 剩余/总额都不能把它算进去（与 creditline.Snapshot 同口径）。
    const unlimitedCount = accts.reduce((n, s) => n + (Number(s.credits_total) === -1 ? 1 : 0), 0);
    const allUnlimited = accts.length > 0 && unlimitedCount === accts.length;
    const remSum = accts.reduce((a, s) => a + (Number(s.credits_total) === -1 ? 0 : (Number(s.credits) || 0)), 0);
    const totSum = accts.reduce((a, s) => a + (Number(s.credits_total) > 0 ? Number(s.credits_total) : 0), 0);
    const fullCredText = allUnlimited ? '不限量'
      : (totSum > 0 ? creditNum(remSum) + ' / ' + creditNum(totSum) : (accts.length ? creditNum(remSum) : '—'));
    const compactCredText = allUnlimited ? '不限量'
      : (totSum > 0 ? fmtCreditCompact(remSum) + ' / ' + fmtCreditCompact(totSum) : (accts.length ? fmtCreditCompact(remSum) : '—'));
    setStat('sCredits', compactCredText);
    if ($('sCredits')) $('sCredits').title = fullCredText;
    const healthySub = $('sHealthySub');
    if (healthySub) {
      healthySub.textContent = Number(d.total) > 0
        ? '可用率 ' + (Number(d.healthy || 0) / Number(d.total) * 100).toFixed(1) + '%'
        : '可用率 —';
    }
    const creditsSub = $('sCreditsSub');
    if (creditsSub) {
      if (allUnlimited) {
        creditsSub.textContent = '全部为不限量账号';
      } else if (totSum > 0) {
        const pct = Math.max(0, Math.min(100, remSum / totSum * 100));
        creditsSub.textContent = '剩余 ' + pct.toFixed(1) + '% · 已用 ' + creditNum(Math.max(0, totSum - remSum));
      } else {
        creditsSub.textContent = accts.length ? '未返回总额度' : '—';
      }
    }
    setStat('sSticky', d.sticky_sessions);
    $('navSub').textContent = d.version ? 'v' + d.version : 'v—';
    $('navRedis').textContent = d.redis_mode === 'upstash' ? 'Redis 镜像' : '本地内存';
    // 缺 total 说明响应不完整（旧版本/代理截断）：不要当成「待添加账号」去误导用户。
    const known = Number.isFinite(Number(d.total));
    $('navState').textContent = !known ? '数据异常' : (d.healthy > 0 ? '服务正常' : (Number(d.total) > 0 ? '无可用账号' : '待添加账号'));
    const p = $('navPulse');
    p.className = 'pulse' + (!known ? ' bad' : (d.healthy > 0 ? '' : (Number(d.total) > 0 ? ' warn' : ' bad')));
    $('accNote').textContent = [
      d.in_flight_full ? d.in_flight_full + ' 个账号在途占满' : '',
      // 待重登单独提示：这是唯一「程序救不了、必须人工扫码」的状态，混在禁用数里
      // 看不出该做什么。
      Number(d.needs_relogin) > 0 ? d.needs_relogin + ' 个待重登（需重新登录）' : '',
    ].filter(Boolean).join(' · ');
    const up = Number(d.uptime_sec);
    const metaText = Number.isFinite(up)
      ? '运行 ' + (up >= 86400 ? Math.floor(up / 86400) + ' 天 ' : '') + Math.floor(up % 86400 / 3600) + ' 时 ' + Math.floor(up % 3600 / 60) + ' 分'
      : '';
    $('subMeta').textContent = metaText;
    // 没有副标题时把前面的「/」分隔符一起收掉，别在标题右边留一个孤零零的斜杠。
    const sep = $('subMeta').previousElementSibling;
    if (sep && sep.classList.contains('sep')) sep.hidden = !metaText;
    if (isPoll && typeof window !== 'undefined' && window.WBControls && window.WBControls.hasOpenMenu && window.WBControls.hasOpenMenu()) {
      acctDeferredOverview = d;
      if (!acctMenuCloseHooked && window.WBControls.onMenuClose) {
        acctMenuCloseHooked = true;
        window.WBControls.onMenuClose(() => {
          acctMenuCloseHooked = false;
          setTimeout(flushDeferredOverview, 0);
        });
      }
    } else {
      acctDeferredOverview = null;
      renderAccounts(d.accounts || []);
      syncAcctRealmTabs(d.accounts || []);
    }
    renderModelLocks(d.model_locks);
    const gate = d.batch_dead_gate;
    if ($('batchGateBanner')) {
      const tripped = !!(gate && gate.tripped);
      $('batchGateBanner').hidden = !tripped;
      if (tripped && $('batchGateText')) {
        const parts = [];
        if (gate.recent_count && gate.threshold) {
          const win = gate.window_seconds ? Math.round(gate.window_seconds / 60) + 'm' : '';
          parts.push((win ? win + ' 内 ' : '') + gate.recent_count + '/' + gate.threshold + ' 个账号判 session_dead');
        }
        if (gate.tripped_at) parts.push('触发于 ' + ago(gate.tripped_at));
        $('batchGateText').textContent = '批量掉号风控闸门已触发，后台定时任务已自动暂停' +
          (parts.length ? '（' + parts.join(' · ') + '）' : '') + '。';
      }
    }
    // 到期卡片跟随首页统计同步刷新（用同一份响应里的按日批次，不额外发请求）。
    // 2 分钟内的实时明细最新且更全，保留；过期后由 state 快照接管，避免点过一次
    // 「检查」之后卡片永远停在那一刻的旧数据。
    const liveFresh = lastPackages && (Date.now() - lastPackagesAt) < EXP_FRESH_MS;
    if ($('expBox') && !liveFresh) renderExpirySnapshot(d);
    syncOverviewTaskButtons(d);
    markScrollables();
  } catch (e) {
    // 轮询失败不能装没事：顶栏状态切到「连接中断」，下一次成功会自动恢复。
    $('navState').textContent = '连接中断';
    $('navPulse').className = 'pulse warn';
    if (!quiet) toast(e.message, 'err');
  } finally {
    overviewInFlight = false;
  }
}

/* runAccountAction 统一执行单个账号的操作：确认 → busy → 请求 → toast → 刷新。
   行内按钮与「⋯」菜单共用这一条路径，避免两套 confirm / busy 逻辑分叉。 */
async function runAccountAction(a, u, triggerBtn) {
  if (a === 'remove' && !(await askConfirm({
    title: '移除账号', confirmText: '移除', danger: true,
    body: '移除账号将删除池状态与 auths/ 下的凭证文件，且不可恢复。\n确认移除？'
  }))) return;
  if (a === 'disable' && !(await askConfirm({
    title: '禁用账号', confirmText: '禁用', danger: true,
    body: '禁用后该账号不再参与选号（保号任务默认也跳过），需手动解冻才能恢复。\n若只是想临时让位、仍要保号，请改用「暂停选号」。'
  }))) return;
  const done = setBusy(triggerBtn);
  try {
    if (a === 'checkin') {
      const r = await api('accounts/' + encodeURIComponent(u) + '/checkin', { method: 'POST' });
      toast('签到完成' + (r.credits != null ? '，积分 ' + r.credits + (r.credits_total > 0 ? '/' + r.credits_total : '') : '') + (r.checkin_message ? '（' + r.checkin_message + '）' : ''), 'ok');
    } else if (a === 'balance') {
      const r = await api('accounts/' + encodeURIComponent(u) + '/balance', { method: 'POST' });
      toast('余额已更新：' + r.credits + (r.credits_total > 0 ? ' / ' + r.credits_total : ''), 'ok');
    } else if (a === 'revive') {
      await api('accounts/' + encodeURIComponent(u) + '/revive', { method: 'POST' });
      toast('已解冻', 'ok');
    } else if (a === 'disable') {
      await api('accounts/' + encodeURIComponent(u) + '/disable', { method: 'POST' });
      toast('已禁用', 'ok');
    } else if (a === 'pause') {
      await api('accounts/' + encodeURIComponent(u) + '/pause', { method: 'POST' });
      toast('已暂停选号（签到 / 保活照常）', 'ok');
    } else if (a === 'resume') {
      await api('accounts/' + encodeURIComponent(u) + '/resume', { method: 'POST' });
      toast('已恢复选号', 'ok');
    } else if (a === 'tasks') {
      openTasks(u);
    } else if (a === 'refresh') {
      const r = await api('accounts/' + encodeURIComponent(u) + '/refresh', { method: 'POST' });
      toast(r.message || (r.ok ? '刷新成功' : '刷新失败'), r.ok ? 'ok' : 'err');
    } else if (a === 'remove') {
      let r;
      try {
        r = await api('accounts/' + encodeURIComponent(u) + '/remove', { method: 'POST' });
      } catch (e) {
        // 后端对「凭证看起来仍有效」的号要求 force=1（删除不可逆）。这里给一次
        // 显式确认，而不是把 409 文案原样丢给用户。
        if (!/force=1/.test(e.message || '')) throw e;
        if (!(await askConfirm({
          title: '强制移除？', confirmText: '仍然移除', danger: true,
          body: '该账号的凭证看起来仍有效（未禁用、也未判 RT 失效）。移除会永久删除 auths/ 下的凭证文件，只能重新扫码恢复。'
        }))) return;
        r = await api('accounts/' + encodeURIComponent(u) + '/remove?force=1', { method: 'POST' });
      }
      toast(r.file_error ? '已移除（凭证文件删除失败：' + r.file_error + '）' : '已移除', 'ok');
    }
  } catch (e) { toast(e.message, 'err'); }
  finally { done(); loadOverview(true); }
}

/* 新前端壳层通过这个只读桥接复用旧面板的动作实现，避免另写一套业务路径。 */
function accountMenuItems(s, uid, btn) {
  const items = [];
  const realm = acctRealm(s);
  const add = (label, action, opts) => {
    items.push(Object.assign({
      label, action,
      onPick: trigger => runAccountAction(action, uid, trigger || btn),
    }, opts || {}));
  };
  // 企业版无个人成长体系（签到 400 / 成长任务 403）；国际版同样没有 CN 签到与成长任务。
  if (realm === 'cn' && !s.enterprise) add('签到', 'checkin');
  add(s.enterprise ? '刷新额度' : '刷新余额', 'balance');
  if (!s.disabled && !s.paused) add('暂停选号', 'pause');
  else if (s.paused) add('恢复选号', 'resume');
  else if (s.disabled) add('解冻', 'revive');
  if (s.needs_relogin || s.refresh_token_dead) {
    items.push({ label: '重新登录', action: 'relogin', onPick: () => openRelogin(uid) });
  }
  // 刷新令牌：手动问一次上游，立刻知道「还能不能自愈」（回包带 needs_relogin）。
  add('刷新令牌', 'refresh');
  if (realm === 'cn' && !s.enterprise) add('成长任务', 'tasks');
  if (!s.disabled) add('禁用账号', 'disable', { danger: true });
  add('移除账号', 'remove', { danger: true });
  return items;
}

/* 新前端壳层通过这个只读桥接复用旧面板的动作实现，避免另写一套业务路径。 */
if (typeof window !== 'undefined') {
  window.WBAccountActions = {
    run: runAccountAction,
    menu: openAccountMenu,
    relogin: openRelogin,
    tasks: openTasks,
    items: uid => {
      const s = ((overviewData && overviewData.accounts) || []).find(x => String(x.uid) === String(uid)) || {};
      return accountMenuItems(s, uid, null);
    },
    rateLimitHtml: uid => {
      const s = ((overviewData && overviewData.accounts) || []).find(x => String(x.uid) === String(uid));
      return s ? rateLimitRowsHtml(s.rate_limited_models, Date.now()) : '';
    },
  };
}

/* openAccountMenu 行内「⋯」：双栏操作列只留一个主操作，其余动作全部收进这里。
   按域 / 企业版 / 当前状态动态给项；所有条目仍走 runAccountAction / openRelogin，
   不新开执行路径。controls.js 不可用时退回原生 confirm，至少保留移除入口。 */
function openAccountMenu(btn, uid) {
  const s = ((overviewData && overviewData.accounts) || []).find(x => String(x.uid) === String(uid)) || {};
  if (window.WBControls && typeof WBControls.menu === 'function') {
    WBControls.menu(btn, accountMenuItems(s, uid, btn));
    return;
  }
  if (window.confirm('移除账号将删除池状态与凭证文件，且不可恢复。确认移除？')) {
    runAccountAction('remove', uid, btn);
  }
}

$('accBody').addEventListener('click', async ev => {
  const b = ev.target.closest('button[data-a]');
  if (!b) return;
  const u = b.dataset.u, a = b.dataset.a;
  if (a === 'detail') return;
  if (a === 'add') { openAdd(b.dataset.realm || ''); return; }
  if (a === 'relogin') { openRelogin(u); return; }
  if (a === 'more') { openAccountMenu(b, u); return; }
  await runAccountAction(a, u, b);
});

const OVERVIEW_TASK_BUTTONS = [
  ['checkin', 'btnCheckinAll', '全部签到', '签到中'],
  ['travel', 'btnTravelAll', '旅行巡检', '巡检中'],
  ['activity', 'btnActivityAll', '活跃上报', '上报中'],
  ['keepalive', 'btnKeepaliveAll', '全部保活', '保活中'],
  ['balance', 'btnRefresh', '刷新余额', '刷新中'],
];
function syncOverviewTaskButtons(d) {
  const tasks = d && d.tasks;
  if (tasks) {
    for (const [key, id, idleLabel, busyLabel] of OVERVIEW_TASK_BUTTONS) {
      const btn = $(id);
      if (!btn || btn._localBusy) continue;
      const st = tasks[key];
      if (st && st.running) {
        btn.disabled = true;
        if (btn.setAttribute) btn.setAttribute('aria-busy', 'true');
        btn.textContent = busyLabel + (st.total ? ' (' + (st.done || 0) + '/' + st.total + ')' : '') + '…';
      } else {
        btn.disabled = false;
        if (btn.removeAttribute) btn.removeAttribute('aria-busy');
        btn.textContent = idleLabel;
      }
    }
  }
  const nb = $('btnNickSync');
  if (nb && !nb._localBusy && d && d.nicknames_sync) {
    if (d.nicknames_sync.scanning) {
      nb.disabled = true;
      if (nb.setAttribute) nb.setAttribute('aria-busy', 'true');
      nb.textContent = '同步中…';
    } else {
      nb.disabled = false;
      if (nb.removeAttribute) nb.removeAttribute('aria-busy');
      nb.textContent = '同步昵称';
    }
  }
}
function bindBatchActionBtn(id, endpoint, busyLabel, idleLabel, startMsg, skipMsg) {
  const btn = $(id);
  if (!btn) return;
  btn.onclick = async () => {
    if (btn._localBusy) return;
    btn._localBusy = true;
    const done = setBusy(btn, busyLabel);
    try {
      const d = await api(endpoint, { method: 'POST' });
      const skipped = d && d.started === false;
      toast(skipped ? skipMsg : startMsg, skipped ? '' : 'ok');
      await loadOverview(true);
    } catch (e) {
      toast(e.message, 'err');
      done(idleLabel);
    } finally {
      btn._localBusy = false;
    }
  };
}
bindBatchActionBtn('btnCheckinAll', 'checkin_all', '签到中…', '全部签到', '全部签到已开始（串行防探测），结果见日志', '上一轮签到仍在执行，本次已跳过');
bindBatchActionBtn('btnKeepaliveAll', 'keepalive_all', '保活中…', '全部保活', '全部保活已开始（仅刷临期且串行），结果见日志', '上一轮保活仍在执行，本次已跳过');
bindBatchActionBtn('btnTravelAll', 'travel_all', '巡检中…', '旅行巡检', '旅行巡检已开始（串行防探测），结果见日志', '上一轮旅行巡检仍在执行，本次已跳过');
bindBatchActionBtn('btnActivityAll', 'activity_all', '上报中…', '活跃上报', '活跃上报已开始（串行防探测），结果见日志', '上一轮活跃上报仍在执行，本次已跳过');

/* ── 模型与价格（v8 账本全宽表 + 右侧详情抽屉）─────────────────────────
   设计口径：
     1) 主表全宽展示完整模型 ID，绝不截断；
     2) 彻底移除「牌价比值」与主表「有效价」，面向长程 Agent 任务默认以
        实测缓存命中价（cache）作主价格与相对基准维度，支持一键切换
        「缓存价 | 输出价 | 输入价」；
     3) 基准模型严格按用户所选（CN / Global 统一标尺，不再自动切同域）；
     4) Global 可用性融合后端持久台账（modelavail）+ 实时锁池 + 窗口用量，
        区分可用 / 无权限(11158) / 已下架(11102) / 不可用 / 限流 / 未测，
        并支持一键隐藏无权限模型与抽屉内重置观测状态。 */

function mdKeyOf(realm, model) { return String(realm || 'cn') + '\x00' + String(model || ''); }
function mdKeyFromModel(m) { return mdKeyOf(mdModelRealm(m), mdModelBare(m)); }
function mdDataKey(key) { const i = String(key).indexOf('\x00'); return i < 0 ? String(key) : key.slice(0, i) + '|' + key.slice(i + 1); }
function mdFromDataKey(s) { const i = String(s).indexOf('|'); return i < 0 ? String(s) : s.slice(0, i) + '\x00' + s.slice(i + 1); }
function mdPad2(n) { return String(n).padStart(2, '0'); }
function mdMetricLabel(metric) {
  return ({ cache: '缓存价', input: '输入价', output: '输出价', effective: '均摊价' })[metric] || '缓存价';
}
function mdMetricShort(metric) {
  return ({ cache: '缓存', input: '输入', output: '输出', effective: '均摊' })[metric] || '缓存';
}
function mdRatioText(v) {
  const n = Number(v);
  if (!Number.isFinite(n) || n <= 0) return '—';
  return trimFixed(n.toFixed(2));
}
function mdCreditShort(n) {
  const v = Number(n);
  if (!Number.isFinite(v)) return '—';
  if (v >= 1e6) return trimFixed((v / 1e6).toFixed(2)) + 'M';
  if (v >= 1e3) return trimFixed((v / 1e3).toFixed(1)) + 'k';
  return trimFixed(v.toFixed(2));
}
function mdRatePart(v) {
  let s = String(v == null ? '' : v).trim();
  if (!s) return '—';
  s = s.replace(/^[x×]\s*/i, '').replace(/\s*[x×]$/i, '').replace(/\s*credits?$/i, '').trim();
  if (!s || !/[0-9]/.test(s)) return '—';
  return '×' + s;
}
function mdTimeText(v) {
  const s = String(v || '').replace('T', ' ');
  return s ? s.slice(0, 16) : '—';
}
function mdTzOffsetLabel() {
  const mins = Math.round(Number(mdPrice.tzOffset || 0) / 60);
  if (!Number.isFinite(mins) || mins === 0) return 'UTC';
  const a = Math.abs(mins);
  return 'UTC' + (mins > 0 ? '+' : '-') + mdPad2(Math.floor(a / 60)) + ':' + mdPad2(a % 60);
}
function mdTzLabel() {
  const name = String(mdPrice.tz || '');
  return (name && name !== 'Local' ? name + ' ' : '') + mdTzOffsetLabel();
}
function mdNowClockText() {
  const days = ['周一', '周二', '周三', '周四', '周五', '周六', '周日'];
  const g = String(mdPrice.generated || '');
  const hm = g.length >= 16 ? g.slice(11, 16) : '';
  const dow = Number(mdPrice.nowDow) || 0;
  const hour = Number(mdPrice.nowHour) || 0;
  return mdTzLabel() + ' · ' + days[dow] + ' ' + (hm || (mdPad2(hour) + ':00'));
}
function mdTierLabel(t) { return t === 'peak' ? '峰时' : t === 'off' ? '谷时' : t === 'free' ? '免费' : '未知'; }
function mdMultText(v) {
  const n = Number(v);
  if (!Number.isFinite(n) || n < 0) return '—';
  if (n === 0) return '免费';
  if (n >= 100) return '×' + Math.round(n);
  if (n >= 10) return '×' + trimFixed(n.toFixed(1));
  if (n >= 1) return '×' + trimFixed(n.toFixed(2));
  if (n >= 0.01) return '×' + trimFixed(n.toFixed(2));
  return '×' + n.toExponential(1);
}

/* ── 实测上限标注 ─────────────────────────────────────────────────────── */
function fmtK(n) { n = Number(n || 0); return n >= 1000 ? Math.round(n / 1000) + 'K' : String(n); }
function probeDays(ts) {
  if (!ts) return null;
  const t = new Date(String(ts).replace(' ', 'T'));
  const d = (Date.now() - t.getTime()) / 86400000;
  return isNaN(d) ? null : Math.floor(d);
}
function mdOutBadge(m, pr) {
  if (!pr) return esc(m.max_output_tokens ? fmtK(m.max_output_tokens) : '—');
  const tip = '声称 ' + (pr.claimed ? fmtK(pr.claimed) : '?') + ' · 实测 ' + (pr.measured ? fmtK(pr.measured) : '?') +
    (pr.note ? ' · ' + pr.note : '') + (pr.tested_at ? ' · 探测于 ' + pr.tested_at : '');
  const days = probeDays(pr.tested_at);
  const stale = days !== null && days > 30 ? ' · ' + days + ' 天前' : '';
  if (pr.verdict === 'clamped' && pr.measured) {
    if (pr.claimed && pr.measured < pr.claimed) {
      const x = pr.claimed / pr.measured;
      const xs = (x >= 10 ? Math.round(x) : Math.round(x * 10) / 10) + '×';
      return '<span class="txt-warn fw-600" title="' + esc(tip) + '">' + fmtK(pr.measured) + ' ⚠</span> <span class="note">钳制 ' + xs + esc(stale) + '</span>';
    }
    return '<span class="txt-ok" title="' + esc(tip) + '">' + fmtK(pr.measured) + (pr.claimed && pr.measured > pr.claimed ? ' ↑' : ' ✓') + '</span>';
  }
  if (pr.verdict === 'at_least' && pr.measured) {
    return '<span class="muted" title="' + esc(tip) + '">≥' + fmtK(pr.measured) + '</span>';
  }
  return '<span class="muted" title="' + esc(tip) + '">?</span> <span class="note">未测出' + esc(stale) + '</span>';
}

/* rateCell 仅用于详情抽屉「上游标签」参考展示，不参与任何比值计算。 */
function rateCell(m) {
  const tipText = m.promo_note || (m.credits_reference ? '上游未下发实时倍率，显示 2026-11-20 官方快照参考价' : '');
  const tip = tipText ? ' title="' + esc(tipText) + '"' : '';
  if (m.promo_factor != null && m.promo_credits) {
    const base = (m.credits && String(m.credits) !== String(m.promo_credits))
      ? ' <s class="price-was">' + esc(mdRatePart(m.credits)) + '</s>' : '';
    const label = m.promo_label ? ' <span class="tag ok sm">' + esc(m.promo_label) + '</span>' : '';
    return '<span class="help"' + tip + '><b>' + esc(mdRatePart(m.promo_credits)) + '</b>' + label + base + '</span>';
  }
  if (m.promo_label) {
    return '<span class="help"' + tip + '>' + (m.credits ? esc(mdRatePart(m.credits)) : '—') +
      ' <span class="tag warn sm">' + esc(m.promo_label) + '</span></span>';
  }
  return m.credits ? '<span class="help"' + tip + '>' + esc(mdRatePart(m.credits)) + '</span>' : '<span class="muted">—</span>';
}

/* ── 模型目录与价格账本加载 ───────────────────────────────────────────── */
let modelsInFlight = null;
let modelsInFlightKey = '';
let modelsQueueReload = false;

async function loadModels(force) {
  if (modelsInFlight) {
    if (modelsInFlightKey !== (mdRangeKey() + (force ? '|f' : ''))) modelsQueueReload = true;
    await modelsInFlight.catch(() => {});
    if (modelsQueueReload) { modelsQueueReload = false; return loadModels(force); }
    return;
  }
  const btn = $('btnMdReload');
  const done = btn ? setBusy(btn, '刷新中…') : null;
  if (!mdAll.length && $('mdList')) {
    $('mdList').innerHTML = '<tr><td colspan="8" class="mdv-empty">正在读取模型目录与价格账本…</td></tr>';
  }
  modelsInFlightKey = mdRangeKey() + (force ? '|f' : '');
  modelsInFlight = (async () => {
    const q = trangeQuery('mdRange', true);
    const priceP = api('credit_prices?' + q.toString() + '&series=none')
      .then(d => ({ data: d }))
      .catch(e => ({ error: e.message }));
    const probesP = api('model_probes').catch(() => ({ probes: {} }));
    const overviewFresh = !force && typeof overviewData !== 'undefined' && overviewData &&
      Array.isArray(overviewData.model_locks) && typeof overviewLoadedAt !== 'undefined' &&
      overviewLoadedAt && (Date.now() - overviewLoadedAt < 30000);
    const overviewP = overviewFresh ? Promise.resolve(overviewData) : api('overview').catch(() => ({}));
    const metricsP = api('request_metrics').catch(() => ({ recent: [] }));
    const usageP = api('usage?' + q.toString())
      .then(d => ({ data: d }))
      .catch(e => ({ error: e.message }));

    let catalog = null, catalogErr = '';
    try {
      catalog = force ? await api('models/refresh', { method: 'POST' }) : await api('models');
    } catch (e) {
      catalogErr = e.message || '读取模型目录失败';
      try { catalog = await api('models'); } catch (e2) { /* 缓存也不可用 */ }
    }
    const [price, probes, overview, metrics, usage] = await Promise.all([priceP, probesP, overviewP, metricsP, usageP]);
    if (modelsQueueReload) return;
    mdApply(catalog, catalogErr, price, probes, overview, metrics, usage);
  })();
  try {
    await modelsInFlight;
  } finally {
    modelsInFlight = null;
    modelsInFlightKey = '';
    if (done) done('刷新');
  }
}

function mdApply(catalog, catalogErr, price, probes, overview, metrics, usage) {
  if (catalog && Array.isArray(catalog.models)) {
    mdCatalog = catalog.models;
    mdCatalogMeta = {
      fetchedAt: parseAPITime(catalog.fetched_at),
      hidden: Number(catalog.hidden_count) || 0,
      cached: catalog.cached !== false,
    };
  }
  if (catalog && catalog.availability && typeof catalog.availability === 'object') {
    mdAvailability = catalog.availability;
  } else if (catalog) {
    mdAvailability = {};
  }
  mdCatalogError = catalogErr || '';
  mdUsage = (usage && usage.data) ? usage.data : null;
  mdUsageErr = (usage && usage.error) ? String(usage.error) : '';
  mdUsageMap = null;
  if (mdUsage && !Array.isArray(mdUsage.by_model_realm) && !Array.isArray(mdUsage.by_model)) {
    mdUsage = null;
    mdUsageErr = mdUsageErr || '用量接口未返回模型维度';
  }
  mdProbes = (probes && probes.probes) || {};
  mdLocks = (overview && Array.isArray(overview.model_locks)) ? overview.model_locks : [];
  mdRecent = (metrics && Array.isArray(metrics.recent)) ? metrics.recent : [];
  mdProbeByKey = {};
  for (const [k, v] of Object.entries(mdProbes || {})) {
    const s = mdSplitId(k);
    mdProbeByKey[s.realm + ':' + s.bare] = v;
  }
  mdProbeOf = m => mdProbeByKey[mdProbeKey(m)] || mdProbes[mdModelBare(m)] || undefined;

  if (price && price.data && !price.error) {
    const d = price.data;
    const by = new Map();
    for (const row of (d.models || [])) {
      if (row && row.model) by.set(mdKeyOf(row.realm, row.model), row);
    }
    mdPrice = {
      models: d.models || [], byKey: by, totals: d.totals || null, storage: d.storage || null,
      tz: d.tz || '', tzOffset: Number(d.tz_offset) || 0,
      nowHour: Number(d.now_hour) || 0, nowDow: Number(d.now_dow) || 0,
      generated: d.generated || '', windowFrom: d.window_from || '', windowTo: d.window_to || '',
      seriesTruncated: Number(d.series_truncated) || 0,
      error: '', loaded: true,
    };
  } else {
    mdPrice = Object.assign(mdEmptyPrice(), { error: (price && price.error) || '接口不可用', loaded: true });
  }
  mdRebuildModels();
  mdRenderAll();
  mdLoadedAt = Date.now();
}

function mdEmptyPrice() {
  return {
    models: [], byKey: new Map(), totals: null, storage: null, tz: '', tzOffset: 0,
    nowHour: 0, nowDow: 0, generated: '', windowFrom: '', windowTo: '',
    seriesTruncated: 0, error: '', loaded: false,
  };
}

function mdRebuildModels() {
  const by = mdPrice.byKey || new Map();
  const seen = new Set();
  mdAll = [];
  for (const m of mdCatalog) {
    const copy = Object.assign({}, m);
    const k = mdKeyFromModel(copy);
    copy.px = by.get(k) || null;
    seen.add(k);
    mdAll.push(copy);
  }
  for (const [k, row] of by) {
    if (seen.has(k)) continue;
    mdAll.push({
      id: String(row.realm || 'cn') + ':' + row.model, realm: row.realm || 'cn',
      model: row.model, name: '', px: row, pxOnly: true,
    });
  }
  mdBaseRowsCache = null;
}

/* ── 标识解析、实测单价提取与用量索引 ─────────────────────────────────── */
function mdRateValue(m) {
  const raw = (m.promo_credits != null && m.promo_credits !== '') ? m.promo_credits : m.credits;
  const n = parseFloat(String(raw == null ? '' : raw).replace(/[^\d.]/g, ''));
  return Number.isFinite(n) ? n : Infinity;
}
function mdPxOf(m) { return m && m.px ? m.px : null; }
const MD_VENDOR_CANON = {
  deepseek: { name: 'DeepSeek', alias: '深度求索' },
  moonshot: { name: 'Moonshot', alias: '月之暗面 kimi' },
  kimi: { name: 'Moonshot', alias: '月之暗面 kimi' },
  zhipu: { name: 'Zhipu', alias: '智谱 glm' },
  zhipuai: { name: 'Zhipu', alias: '智谱 glm' },
  zai: { name: 'Zhipu', alias: '智谱 glm' },
  'z.ai': { name: 'Zhipu', alias: '智谱 glm' },
  glm: { name: 'Zhipu', alias: '智谱 glm' },
  minimax: { name: 'MiniMax', alias: '稀宇' },
  qwen: { name: 'Qwen', alias: '阿里 通义千问' },
  alibaba: { name: 'Qwen', alias: '阿里 通义千问' },
  aliyun: { name: 'Qwen', alias: '阿里 通义千问' },
  dashscope: { name: 'Qwen', alias: '阿里 通义千问' },
  openai: { name: 'OpenAI', alias: 'gpt' },
  google: { name: 'Google', alias: '谷歌 gemini' },
  gemini: { name: 'Google', alias: '谷歌 gemini' },
  anthropic: { name: 'Anthropic', alias: 'claude' },
  claude: { name: 'Anthropic', alias: 'claude' },
  tencent: { name: 'Tencent', alias: '腾讯 混元' },
  hunyuan: { name: 'Tencent', alias: '腾讯 混元' },
  stepfun: { name: 'StepFun', alias: '阶跃星辰' },
  xiaomi: { name: 'Xiaomi', alias: '小米 mimo' },
  mimo: { name: 'Xiaomi', alias: '小米 mimo' },
  bytedance: { name: 'ByteDance', alias: '字节 豆包' },
  doubao: { name: 'ByteDance', alias: '字节 豆包' },
  volcengine: { name: 'ByteDance', alias: '字节 豆包' },
  xai: { name: 'xAI', alias: 'grok' },
  grok: { name: 'xAI', alias: 'grok' },
  meta: { name: 'Meta', alias: 'llama' },
  llama: { name: 'Meta', alias: 'llama' },
  mistral: { name: 'Mistral', alias: '' },
  workbuddy: { name: 'WorkBuddy', alias: '内置路由' },
};
const MD_VENDOR_PREFIXES = [
  [/^deepseek(\b|-)/i, MD_VENDOR_CANON.deepseek],
  [/^(kimi|moonshot)(\b|-)/i, MD_VENDOR_CANON.moonshot],
  [/^glm(-|\d)/i, MD_VENDOR_CANON.zhipu],
  [/^(minimax(\b|-)|space-bunny$)/i, MD_VENDOR_CANON.minimax],
  [/^qwen/i, MD_VENDOR_CANON.qwen],
  [/^(gpt-|chatgpt-|o[134](-|$))/i, MD_VENDOR_CANON.openai],
  [/^gemini(\b|-)/i, MD_VENDOR_CANON.google],
  [/^claude(\b|-)/i, MD_VENDOR_CANON.anthropic],
  [/^(hy[34]|hunyuan|wb-)/i, MD_VENDOR_CANON.tencent],
  [/^step(-|\d)/i, MD_VENDOR_CANON.stepfun],
  [/^mimo(\b|-)/i, MD_VENDOR_CANON.xiaomi],
  [/^(doubao|seed-)/i, MD_VENDOR_CANON.bytedance],
  [/^grok(\b|-)/i, MD_VENDOR_CANON.xai],
  [/^(llama|meta-)/i, MD_VENDOR_CANON.meta],
  [/^(mistral|codestral|pixtral)/i, MD_VENDOR_CANON.mistral],
  [/^(auto(-|$)|fast-model$|balanced-model$|deep-model$|primary-model$|default-)/i, MD_VENDOR_CANON.workbuddy],
];
function mdVendorInfo(m) {
  const raw = String((m && m.vendor) || '').trim();
  const key = raw.toLowerCase();
  if (raw && MD_VENDOR_CANON[key]) return MD_VENDOR_CANON[key];
  const bare = mdModelBare(m);
  const opaque = !raw || raw.length <= 2 || /^[0-9_-]+$/.test(raw);
  if (!opaque) return { name: raw, alias: '' };
  for (const [re, info] of MD_VENDOR_PREFIXES) {
    if (re.test(bare)) return info;
  }
  return { name: '', alias: '' };
}
function mdVendorLabel(m) { return mdVendorInfo(m).name; }
function mdSearchText(m) {
  const v = mdVendorInfo(m);
  return [m.id, m.model, m.name, v.name, v.alias, m.description, (m.tags || []).join(' ')]
    .filter(Boolean).join(' ').toLowerCase();
}
function mdSplitId(id) {
  const s = String(id || '');
  const m = s.match(/^(cn|global)[:\/]/);
  return m ? { realm: m[1], bare: s.slice(m[0].length) } : { realm: '', bare: s };
}
function mdModelRealm(m) { return (m && m.realm) || mdSplitId(m && m.id).realm || 'cn'; }
function mdModelBare(m) { return (m && m.model) || mdSplitId(m && m.id).bare; }
function mdProbeKey(m) { return mdModelRealm(m) + ':' + mdModelBare(m); }
function mdLevelMetric(px) {
  const v = px && px.levels && px.levels.metric;
  return (v === 'input' || v === 'cache' || v === 'output') ? v : 'output';
}

/* mdUnitPrices 提取模型的实测三档单价（缓存 / 输入 / 输出，积分/1M token）。
   峰谷模型以 peak 价作主值、off_peak 价作谷时副值；free 档全为 0；1p 样本不足时
   三档均为 null（不把受缓存命中率影响的 effective 伪装成单价）。 */
function mdUnitPrices(px) {
  const empty = {
    mode: 'none', isFree: false, isSplit: false, splitRatio: null, splitMetric: 'output',
    cache: null, cacheOff: null, input: null, inputOff: null, output: null, outputOff: null,
    avg: null,
  };
  if (!px || px.mode === 'none') return empty;
  const avg = (px.effective != null && Number.isFinite(Number(px.effective))) ? Number(px.effective) : null;
  if (px.mode === 'free') {
    return {
      mode: 'free', isFree: true, isSplit: false, splitRatio: null, splitMetric: 'output',
      cache: 0, cacheOff: null, input: 0, inputOff: null, output: 0, outputOff: null, avg: 0,
    };
  }
  const isSplit = !!(px.levels && px.levels.detected);
  const numOrNull = v => (v != null && Number.isFinite(Number(v)) && Number(v) >= 0) ? Number(v) : null;
  const pick = key => {
    if (isSplit) {
      const p = px.peak ? numOrNull(px.peak[key]) : null;
      const o = px.off_peak ? numOrNull(px.off_peak[key]) : null;
      return { val: p != null ? p : numOrNull(px[key]), off: o };
    }
    return { val: numOrNull(px[key]), off: null };
  };
  const c = pick('cache');
  const inp = pick('input');
  const out = pick('output');
  return {
    mode: px.mode || '1p',
    isFree: false,
    isSplit,
    splitRatio: isSplit ? numOrNull(px.levels.ratio) : null,
    splitMetric: mdLevelMetric(px),
    cache: c.val, cacheOff: c.off,
    input: inp.val, inputOff: inp.off,
    output: out.val, outputOff: out.off,
    avg,
  };
}

function mdMetricVal(px, metric) {
  const u = mdUnitPrices(px);
  const k = (metric === 'output' || metric === 'input') ? metric : 'cache';
  const val = u[k];
  const off = u[k + 'Off'];
  return {
    metric: k,
    mode: u.mode,
    isFree: u.isFree,
    isSplit: u.isSplit,
    splitRatio: u.splitRatio,
    value: val,
    off,
    hasValue: u.isFree || (val != null && Number.isFinite(val)),
    positive: !u.isFree && val != null && Number.isFinite(val) && val > 0,
    avg: u.avg,
  };
}

/* mdUsageStatsOf 返回当前时间窗内的 { requests, errors }。 */
function mdUsageStatsOf(m) {
  const zero = { requests: 0, errors: 0 };
  if (typeof mdUsage === 'undefined' || !mdUsage) return zero;
  const realm = mdModelRealm(m);
  const bare = mdModelBare(m);
  const num = v => { const n = Number(v); return Number.isFinite(n) ? n : 0; };
  if (!mdUsageMap || mdUsageMap.src !== mdUsage) {
    const idx = Object.create(null);
    if (Array.isArray(mdUsage.by_model_realm)) {
      for (const x of mdUsage.by_model_realm) {
        if (!x) continue;
        idx[String(x.realm || 'cn') + ':' + String(x.key || '')] = {
          requests: num(x.requests), errors: num(x.errors),
        };
      }
      mdUsageMap = { src: mdUsage, realmMode: true, idx };
    } else if (Array.isArray(mdUsage.by_model)) {
      for (const x of mdUsage.by_model) {
        if (!x) continue;
        const s = mdSplitId(String(x.key || ''));
        const b = (s && s.bare) ? s.bare : String(x.key || '');
        const xr = x.realm ? String(x.realm) : '';
        const k = xr + ':' + b;
        if (!(k in idx)) idx[k] = { requests: num(x.requests), errors: num(x.errors) };
      }
      mdUsageMap = { src: mdUsage, realmMode: false, idx };
    } else {
      mdUsageMap = { src: mdUsage, realmMode: false, idx };
    }
  }
  if (mdUsageMap.realmMode) {
    return mdUsageMap.idx[realm + ':' + bare] || zero;
  }
  return mdUsageMap.idx[realm + ':' + bare] || mdUsageMap.idx[':' + bare] || zero;
}
function mdFreqOf(m) { return mdUsageStatsOf(m).requests; }

/* ── 可用性状态合成（持久台账 + 实时锁池 + 窗口用量回退）──────────────── */
function mdAvailabilityOf(m, locks, recent) {
  const realm = mdModelRealm(m);
  const bare = mdModelBare(m);
  const avKey = realm + ':' + bare;
  const rec = (mdAvailability && typeof mdAvailability === 'object') ? mdAvailability[avKey] : null;
  if (rec && rec.state) {
    const reason = String(rec.reason || '').trim();
    const okN = Number(rec.success_count) || 0;
    const denN = Number(rec.denied_count) || 0;
    const missN = Number(rec.missing_count) || 0;
    const blkN = Number(rec.blocked_count) || 0;
    const lastOk = rec.last_success_at ? ago(rec.last_success_at) : '';
    const lastBlk = rec.last_blocked_at ? ago(rec.last_blocked_at) : '';
    const unlockMs = parseAPITime(rec.unlock_at);
    const unlockIn = unlockMs > Date.now() ? dur(Math.round((unlockMs - Date.now()) / 1000)) : '';
    if (rec.state === 'partial') {
      return {
        key: 'partial', label: '部分可用', cls: 'warn', unavailable: false, canClear: false,
        detail: '仍有 ' + Number(rec.servable || 0) + ' / ' + Number(rec.total || 0) + ' 个账号可服务，已锁 ' + Number(rec.locked || 0) + ' 个' + (reason ? ' · ' + reason : ''),
        tip: '仍有 ' + Number(rec.servable || 0) + ' 个账号可服务；已锁 ' + Number(rec.locked || 0) + ' 个' + (reason ? '；' + reason : ''),
        raw: rec,
      };
    }
    if (rec.state === 'starved') {
      return {
        key: 'starved', label: '账号暂不可用', cls: 'mute', unavailable: false, canClear: false,
        detail: '当前域没有空闲健康账号，与模型本身无关',
        tip: '没有账号能服务该模型，但并非该模型自身被锁；请检查账号冷却或并发占用',
        raw: rec,
      };
    }
    if (rec.state === 'denied') {
      const sub = [denN ? '累计拒答 ' + denN + ' 次' : '', lastBlk ? '最近 ' + lastBlk : '', reason].filter(Boolean).join(' · ');
      return {
        key: 'denied', label: '无权限', cls: 'bad', unavailable: true, canClear: true,
        detail: '免费/当前账号类型不支持该模型（11158）' + (sub ? ' · ' + sub : ''),
        tip: '当前账号类型无权使用该模型（11158）' + (sub ? '；' + sub : ''),
        raw: rec,
      };
    }
    if (rec.state === 'missing') {
      const sub = [missN ? '累计缺失 ' + missN + ' 次' : '', lastBlk ? '最近 ' + lastBlk : '', reason].filter(Boolean).join(' · ');
      return {
        key: 'missing', label: '已下架', cls: 'bad', unavailable: true, canClear: true,
        detail: '上游目录残留，实际请求返回模型不存在（11102）' + (sub ? ' · ' + sub : ''),
        tip: '上游返回模型不存在（11102）' + (sub ? '；' + sub : ''),
        raw: rec,
      };
    }
    if (rec.state === 'blocked') {
      const sub = [blkN ? '归档命中 ' + blkN + ' 次' : '', lastBlk ? '最近 ' + lastBlk : ''].filter(Boolean).join(' · ');
      return {
        key: 'blocked', label: '不可用', cls: 'bad', unavailable: true, canClear: true,
        detail: '历史请求命中确定性模型拒绝（11102 / 11158）' + (sub ? ' · ' + sub : ''),
        tip: '历史请求命中模型拒绝（11102/11158）' + (sub ? '；' + sub : ''),
        raw: rec,
      };
    }
    if (rec.state === 'limited') {
      const sub = [unlockIn ? '预计 ' + unlockIn + ' 后重试' : '', reason].filter(Boolean).join(' · ');
      return {
        key: 'limited', label: '限流中', cls: 'warn', unavailable: false, canClear: false,
        detail: '模型级冷却中' + (sub ? ' · ' + sub : ''),
        tip: '模型级限流冷却' + (sub ? '；' + sub : ''),
        raw: rec,
      };
    }
    if (rec.state === 'ok') {
      const sub = [okN ? '累计成功 ' + fmtTok(okN) + ' 次' : '', lastOk ? '最近成功 ' + lastOk : ''].filter(Boolean).join(' · ');
      return {
        key: 'ok', label: '可用', cls: 'ok', unavailable: false, canClear: false,
        detail: sub || '已通过真实请求验证可用',
        tip: '实测可用' + (sub ? ' · ' + sub : ''),
        raw: rec,
      };
    }
  }

  // 回退路径：实时锁池 → 窗口用量/价格样本 → 最近 100 条请求
  locks = Array.isArray(locks) ? locks : mdLocks;
  const lock = locks.find(r => r && r.realm === realm && r.model === bare);
  if (lock) {
    const reason = String(lock.reason || '').trim();
    const lower = reason.toLowerCase();
    if (lock.state === 'partial') {
      return { key: 'partial', label: '部分可用', cls: 'warn', unavailable: false, canClear: false,
        detail: '仍有 ' + Number(lock.servable || 0) + ' 个账号可服务；已锁 ' + Number(lock.locked || 0) + ' 个' + (reason ? ' · ' + reason : ''),
        tip: '仍有 ' + Number(lock.servable || 0) + ' 个账号可服务；已锁 ' + Number(lock.locked || 0) + ' 个' + (reason ? '；' + reason : '') };
    }
    if (lock.state === 'starved') {
      return { key: 'starved', label: '账号暂不可用', cls: 'mute', unavailable: false, canClear: false,
        detail: '没有账号能服务该模型，与模型本身无关',
        tip: '没有账号能服务该模型，但并非该模型自身被锁' };
    }
    if (lower.startsWith('11158') || lower.includes('not allowed for user type')) {
      return { key: 'denied', label: '无权限', cls: 'bad', unavailable: true, canClear: true,
        detail: '当前账号类型不支持该模型（11158）' + (reason ? ' · ' + reason : ''),
        tip: '当前账号类型不支持该模型' + (reason ? '；' + reason : '') };
    }
    if (lower.startsWith('11102') || lower.includes('service info not found')) {
      return { key: 'missing', label: '已下架', cls: 'bad', unavailable: true, canClear: true,
        detail: '上游目录残留，实际请求返回模型不存在（11102）' + (reason ? ' · ' + reason : ''),
        tip: '上游目录残留，实际请求返回模型不存在' + (reason ? '；' + reason : '') };
    }
    return { key: 'limited', label: '限流中', cls: 'warn', unavailable: false, canClear: false,
      detail: '模型级冷却中' + (reason ? ' · ' + reason : ''),
      tip: '模型级冷却中' + (reason ? '；' + reason : '') };
  }

  const px = mdPxOf(m);
  const us = mdUsageStatsOf(m);
  const okCount = Math.max(0, us.requests - us.errors);
  if ((px && Number(px.samples) > 0) || okCount > 0) {
    const n = okCount || Number(px.samples) || 0;
    return { key: 'ok', label: '可用', cls: 'ok', unavailable: false, canClear: false,
      detail: '当前时间窗内实测成功 ' + fmtTok(n) + ' 次',
      tip: '当前时间窗内已有真实成功调用（' + fmtTok(n) + ' 次）' };
  }

  recent = Array.isArray(recent) ? recent : mdRecent;
  const ev = recent.find(e => e && e.model != null && mdModelRealm({ id: e.model }) === realm && mdModelBare({ id: e.model }) === bare);
  if (ev) {
    const status = Number(ev.status || 0);
    const evTs = ev.time ? parseAPITime(ev.time) : 0;
    const when = evTs > 0 ? fmtLocalDateTime(evTs) : '';
    if (ev.outcome === 'success' || (status >= 200 && status < 300)) {
      return { key: 'ok', label: '可用', cls: 'ok', unavailable: false, canClear: false,
        detail: '最近一次真实请求成功' + (when ? ' · ' + when : ''),
        tip: '最近一次真实请求成功' + (when ? ' · ' + when : '') };
    }
    if (status === 429) {
      return { key: 'limited', label: '限流', cls: 'warn', unavailable: false, canClear: false,
        detail: '最近一次请求被限流' + (when ? ' · ' + when : ''),
        tip: '最近一次请求被限流' + (when ? ' · ' + when : '') };
    }
    return { key: 'failed', label: '最近失败', cls: 'bad', unavailable: false, canClear: false,
      detail: '最近一次请求失败 HTTP ' + (status || '—') + (when ? ' · ' + when : ''),
      tip: '最近一次请求失败 HTTP ' + (status || '—') + (when ? ' · ' + when : '') };
  }

  if (us.requests > 0 && us.errors >= us.requests) {
    return { key: 'failed', label: '调用均失败', cls: 'bad', unavailable: false, canClear: false,
      detail: '本区间 ' + fmtTok(us.requests) + ' 次请求全部失败',
      tip: '本区间 ' + fmtTok(us.requests) + ' 次请求均失败（无成功记录）' };
  }

  if (realm === 'global') {
    return { key: 'unknown', label: '未测', cls: 'mute', unavailable: false, canClear: false,
      detail: '尚未观测到成功或拒答记录；Global 免费账号仅开放部分模型',
      tip: '尚无本地实测记录；目录存在不代表免费账号有权限' };
  }
  return { key: 'catalog', label: '常规', cls: 'mute', unavailable: false, canClear: false,
    detail: 'CN 域目录模型，当前无异常记录',
    tip: 'CN 域目录模型，当前无异常或限流记录' };
}

function mdAvailCellHtml(av) {
  if (!av) return '<span class="mdv-avail-untested">—</span>';
  if (av.key === 'ok') {
    return '<span class="gstat ok" title="' + esc(av.tip) + '"><i></i>' + esc(av.label) + '</span>';
  }
  if (av.key === 'unknown' || av.key === 'catalog') {
    return '<span class="mdv-avail-untested" title="' + esc(av.tip) + '">' + esc(av.label) + '</span>';
  }
  return '<span class="tag ' + esc(av.cls) + ' sm" title="' + esc(av.tip) + '">' + esc(av.label) + '</span>';
}

/* ── 基准定价模型与实测三档比值（零牌价比值、零有效价、CN/Global 同尺）── */
function mdBaseRows() {
  if (mdBaseRowsCache && mdBaseRowsCache.src === mdAll) return mdBaseRowsCache.rows;
  const seen = new Set();
  const out = [];
  for (const m of mdAll) {
    if (!m) continue;
    const key = mdKeyFromModel(m);
    if (!seen.has(key)) { seen.add(key); out.push(m); }
  }
  mdBaseRowsCache = { src: mdAll, rows: out };
  return out;
}

function mdBaseLabel(m) {
  return realmLabel(mdModelRealm(m)) + ' · ' + String(mdModelBare(m) || '—');
}

function mdResolveBase() {
  const rows = mdBaseRows();
  if (!rows.length) return null;
  if (mdBaseKey) {
    const hit = rows.find(m => mdKeyFromModel(m) === mdBaseKey);
    if (hit) return hit;
  }
  const hasPos = m => mdMetricVal(mdPxOf(m), mdBaseMetric).positive;
  const defCN = rows.find(m => mdModelRealm(m) === 'cn' && mdModelBare(m) === MD_DEFAULT_BASE && hasPos(m));
  if (defCN) return defCN;
  const priced = rows.filter(hasPos).sort((a, b) => mdFreqOf(b) - mdFreqOf(a));
  if (priced.length) return priced[0];
  const anyDef = rows.find(m => mdModelRealm(m) === 'cn' && mdModelBare(m) === MD_DEFAULT_BASE) ||
    rows.find(m => mdModelBare(m) === MD_DEFAULT_BASE);
  return anyDef || rows[0];
}

/* mdBaseInfo 严格以用户选中的基准模型为分母（不按域偷换！），计算三档实测比值。 */
function mdBaseInfo(m) {
  const base = mdResolveBase();
  const metric = (mdBaseMetric === 'output' || mdBaseMetric === 'input') ? mdBaseMetric : 'cache';
  const baseU = base ? mdUnitPrices(mdPxOf(base)) : mdUnitPrices(null);
  const curU = mdUnitPrices(mdPxOf(m));
  const tierRatio = (curVal, baseVal) => {
    if (curU.isFree) return 0;
    if (baseVal == null || !(baseVal > 0) || curVal == null || !(curVal >= 0)) return null;
    return curVal / baseVal;
  };
  const ratios = {
    cache: tierRatio(curU.cache, baseU.cache),
    cacheOff: curU.cacheOff != null ? tierRatio(curU.cacheOff, baseU.cache) : null,
    input: tierRatio(curU.input, baseU.input),
    inputOff: curU.inputOff != null ? tierRatio(curU.inputOff, baseU.input) : null,
    output: tierRatio(curU.output, baseU.output),
    outputOff: curU.outputOff != null ? tierRatio(curU.outputOff, baseU.output) : null,
  };
  const baseVal = baseU[metric];
  const baseOffVal = baseU[metric + 'Off'];
  return {
    base,
    metric,
    baseUnits: baseU,
    curUnits: curU,
    baseVal: (baseVal != null && baseVal > 0) ? baseVal : null,
    baseOffVal,
    baseIsFree: baseU.isFree,
    isFree: curU.isFree,
    isSelf: !!(base && mdKeyFromModel(m) === mdKeyFromModel(base)),
    ratios,
    primaryRatio: ratios[metric],
    primaryOffRatio: ratios[metric + 'Off'],
  };
}

function mdSyncBase() {
  const rows = mdBaseRows();
  if (!rows.length) { mdBaseKey = ''; return; }
  if (mdBaseKey && rows.some(m => mdKeyFromModel(m) === mdBaseKey)) return;
  const base = mdResolveBase();
  mdBaseKey = base ? mdKeyFromModel(base) : '';
  try { localStorage.setItem(LS_MD_BASE, mdBaseKey); } catch (e) { /* 忽略 */ }
}

function mdRenderBaseSelect() {
  const sel = $('mdBase');
  if (!sel) return;
  const rows = mdBaseRows().slice();
  if (!rows.length) {
    sel.innerHTML = '<option value="">目录为空</option>';
    sel.value = '';
    return;
  }
  const mtr = mdBaseMetric;
  const mShort = mdMetricShort(mtr);
  const priced = [];
  const other = [];
  for (const m of rows) {
    const mv = mdMetricVal(mdPxOf(m), mtr);
    if (mv.positive) priced.push({ m, mv });
    else other.push({ m, mv });
  }
  const byFreq = (a, b) => {
    const df = mdFreqOf(b.m) - mdFreqOf(a.m);
    if (df !== 0) return df;
    const dr = (mdModelRealm(a.m) === 'global' ? 1 : 0) - (mdModelRealm(b.m) === 'global' ? 1 : 0);
    if (dr !== 0) return dr;
    return String(mdModelBare(a.m)).localeCompare(String(mdModelBare(b.m)));
  };
  priced.sort(byFreq);
  other.sort(byFreq);

  const optHtml = ({ m, mv }) => {
    const key = mdKeyFromModel(m);
    let suffix;
    if (mv.isFree) suffix = '（免费）';
    else if (mv.positive) {
      suffix = '（' + mShort + ' ' + fmtPrice(mv.value) + '）';
    } else if (mdPxOf(m) && mdPxOf(m).mode !== 'none') {
      suffix = '（缺' + mShort + '）';
    } else {
      suffix = '（无样本）';
    }
    return '<option value="' + esc(mdDataKey(key)) + '"' + (key === mdBaseKey ? ' selected' : '') + '>' +
      esc(mdBaseLabel(m) + suffix) + '</option>';
  };

  let html = '';
  if (priced.length) html += '<optgroup label="有实测' + esc(mShort) + '价">' + priced.map(optHtml).join('') + '</optgroup>';
  if (other.length) html += '<optgroup label="免费 / 暂缺' + esc(mShort) + '价">' + other.map(optHtml).join('') + '</optgroup>';
  sel.innerHTML = html;
  sel.value = mdBaseKey ? mdDataKey(mdBaseKey) : '';
}

function mdRenderBaseNote() {
  const el = $('mdBaseNote');
  if (!el) return;
  const base = mdResolveBase();
  if (!base) {
    el.textContent = '目录为空，暂时无法选择基准模型';
    el.className = 'note mdv-base-note';
    return;
  }
  const u = mdUnitPrices(mdPxOf(base));
  const mv = mdMetricVal(mdPxOf(base), mdBaseMetric);
  const mLabel = mdMetricLabel(mdBaseMetric);
  if (!mv.positive) {
    const why = mv.isFree ? '当前实测免费（无法作分母）' : '缺少实测' + mLabel + '拟合';
    el.textContent = mdBaseLabel(base) + ' ' + why + '，建议换选有实测' + mLabel + '的收费模型';
    el.className = 'note mdv-base-note is-warn';
    return;
  }
  const bits = [];
  if (u.cache != null) bits.push('缓存 ' + fmtPrice(u.cache) + (u.isSplit && u.cacheOff != null ? '（谷 ' + fmtPrice(u.cacheOff) + '）' : ''));
  if (u.input != null) bits.push('输入 ' + fmtPrice(u.input));
  if (u.output != null) bits.push('输出 ' + fmtPrice(u.output));
  el.textContent = '基准实测：' + bits.join(' · ') + ' 积分/1M';
  el.className = 'note mdv-base-note';
}

/* ── 筛选与排序 ──────────────────────────────────────────────────────── */
function mdMatch(m, f) {
  f = f || mdFilter;
  if (f.q) {
    const text = mdSearchText(m);
    for (const kw of f.q.toLowerCase().split(/\s+/).filter(Boolean)) {
      if (!text.includes(kw)) return false;
    }
  }
  if (f.realm && mdModelRealm(m) !== f.realm) return false;
  const av = mdAvailabilityOf(m);
  if (f.hideDenied && f.avail !== 'unavailable' && av && av.unavailable) return false;
  if (f.avail) {
    if (f.avail === 'ok' && !(av && (av.key === 'ok' || av.key === 'catalog'))) return false;
    if (f.avail === 'unavailable' && !(av && av.unavailable)) return false;
    if (f.avail === 'limited' && !(av && (av.key === 'limited' || av.key === 'partial' || av.key === 'starved' || av.key === 'failed'))) return false;
    if (f.avail === 'unknown' && !(av && av.key === 'unknown')) return false;
  }
  if (f.cap === 'tool' && !m.supports_tool_call) return false;
  if (f.cap === 'vision' && !m.supports_images) return false;
  if (f.cap === 'reasoning' && !m.supports_reasoning) return false;
  if (f.cap === 'default' && !m.is_default) return false;
  if (f.effort === 'off') {
    if (!m.can_disable_thinking) return false;
  } else if (f.effort && !(m.supported_efforts || []).includes(f.effort)) {
    return false;
  }
  const factor = m.promo_factor == null ? null : Number(m.promo_factor);
  const px = mdPxOf(m);
  const mv = mdMetricVal(px, mdBaseMetric);
  if (f.promo === 'promo' && factor == null && !m.promo_label) return false;
  if (f.promo === 'free' && !(factor === 0 || (px && px.mode === 'free'))) return false;
  if (f.promo === 'discount' && !(factor != null && factor > 0) && !m.promo_label) return false;
  if (f.promo === 'priced' && !mv.positive) return false;
  if (f.promo === 'split' && !(px && px.levels && px.levels.detected)) return false;
  if (f.promo === 'none' && px && px.mode !== 'none') return false;
  return true;
}

function mdSortList(list, f) {
  f = f || mdFilter;
  const out = list.slice();
  const num = v => { const n = Number(v || 0); return Number.isFinite(n) ? n : 0; };
  const tierVal = (m, metric) => {
    const mv = mdMetricVal(mdPxOf(m), metric);
    if (mv.isFree) return 0;
    return mv.hasValue ? mv.value : NaN;
  };
  const asc = get => out.sort((a, b) => {
    const av = get(a), bv = get(b);
    const an = Number.isFinite(av), bn = Number.isFinite(bv);
    if (!an && !bn) return mdFreqOf(b) - mdFreqOf(a) || String(a.model || a.id || '').localeCompare(String(b.model || b.id || ''));
    if (!an) return 1;
    if (!bn) return -1;
    return av - bv || mdFreqOf(b) - mdFreqOf(a) || String(a.model || a.id || '').localeCompare(String(b.model || b.id || ''));
  });
  const desc = get => out.sort((a, b) => {
    const av = get(a), bv = get(b);
    const an = Number.isFinite(av), bn = Number.isFinite(bv);
    if (!an && !bn) return String(a.model || a.id || '').localeCompare(String(b.model || b.id || ''));
    if (!an) return 1;
    if (!bn) return -1;
    return bv - av || String(a.model || a.id || '').localeCompare(String(b.model || b.id || ''));
  });
  if (f.sort === 'usage') {
    out.sort((a, b) => {
      const df = mdFreqOf(b) - mdFreqOf(a);
      if (df !== 0) return df;
      const aUn = mdAvailabilityOf(a).unavailable ? 1 : 0;
      const bUn = mdAvailabilityOf(b).unavailable ? 1 : 0;
      if (aUn !== bUn) return aUn - bUn;
      return String(a.model || a.id || '').localeCompare(String(b.model || b.id || ''));
    });
  } else if (f.sort === 'pricecache') asc(m => tierVal(m, 'cache'));
  else if (f.sort === 'priceout') asc(m => tierVal(m, 'output'));
  else if (f.sort === 'pricein') asc(m => tierVal(m, 'input'));
  else if (f.sort === 'baseratio') asc(m => {
    const bi = mdBaseInfo(m);
    if (bi.isFree) return 0;
    return bi.primaryRatio != null ? bi.primaryRatio : NaN;
  });
  else if (f.sort === 'spend') desc(m => {
    const px = mdPxOf(m);
    return px && Number(px.tokens) > 0 && Number.isFinite(Number(px.credits)) ? Number(px.credits) : NaN;
  });
  else if (f.sort === 'rate') out.sort((a, b) => mdRateValue(a) - mdRateValue(b));
  else if (f.sort === 'context') desc(m => num(m.context_length));
  else if (f.sort === 'output') desc(m => num(m.max_output_tokens));
  else if (f.sort === 'name') out.sort((a, b) => String(a.model || a.id || '').localeCompare(String(b.model || b.id || '')));
  return out;
}

/* ── KPI 摘要带与表头 ────────────────────────────────────────────────── */
function mdRenderStats() {
  const host = $('mdStats');
  if (!host) return;
  const cnN = mdAll.filter(m => mdModelRealm(m) !== 'global').length;
  const glList = mdAll.filter(m => mdModelRealm(m) === 'global');
  let glOk = 0, glDenied = 0, glLim = 0, glErr = 0, glUnk = 0;
  for (const m of glList) {
    const av = mdAvailabilityOf(m);
    if (av.key === 'ok') glOk++;
    else if (av.unavailable) glDenied++;
    else if (av.key === 'unknown') glUnk++;
    else if (av.key === 'failed') glErr++;
    else glLim++;
  }
  const mShort = mdMetricShort(mdBaseMetric);
  let hasPrimary = 0, freeN = 0, splitN = 0, totalCredits = 0;
  for (const m of mdAll) {
    const px = mdPxOf(m);
    if (!px) continue;
    if (px.mode === 'free') freeN++;
    if (px.levels && px.levels.detected) splitN++;
    if (mdMetricVal(px, mdBaseMetric).positive) hasPrimary++;
    if (Number(px.tokens) > 0 && Number.isFinite(Number(px.credits))) totalCredits += Number(px.credits);
  }
  const t = mdPrice.totals || {};
  const cov = t.coverage_pct != null ? Number(t.coverage_pct).toFixed(1) + '%' : '—';
  const samples = Number(t.samples) || 0;
  host.innerHTML =
    '<div class="stat"><div class="k">目录模型</div><div class="v">' + esc(String(mdAll.length)) + '</div>' +
      '<div class="s">CN ' + cnN + ' · Global ' + glList.length + '</div></div>' +
    '<div class="stat' + (glOk > 0 ? ' good' : '') + '"><div class="k">Global 免费可用</div><div class="v">' +
      esc(glList.length ? (glOk + ' / ' + glList.length) : '—') + '</div>' +
      '<div class="s">' + (glList.length
        ? ('无权限/下架 ' + glDenied + (glLim ? ' · 限流 ' + glLim : '') + (glErr ? ' · 失败 ' + glErr : '') + ' · 未测 ' + glUnk)
        : '当前无 Global 目录') + '</div></div>' +
    '<div class="stat"><div class="k">有实测' + esc(mShort) + '价</div><div class="v">' + esc(String(hasPrimary)) + '</div>' +
      '<div class="s">' + (splitN ? splitN + ' 个有峰谷 · ' : '') + freeN + ' 个实测免费</div></div>' +
    '<div class="stat"><div class="k">区间总扣费</div><div class="v">' + esc(mdCreditShort(totalCredits)) + '</div>' +
      '<div class="s">' + (samples ? fmtTok(samples) + ' 样本 · 覆盖 ' + cov : '尚无积分样本') + '</div></div>';
}

function mdRenderSummary() {
  const el = $('mdSum');
  if (!el) return;
  const t = mdPrice.totals || {};
  const bits = [];
  const range = trangeLabel('mdRange');
  if (range) bits.push(range);
  bits.push(mdAll.length ? mdAll.length + ' 个模型' : '目录为空');
  const base = mdResolveBase();
  if (base) bits.push('基准 ' + mdBaseLabel(base) + '（' + mdMetricLabel(mdBaseMetric) + '）');
  if (mdPrice.loaded && !mdPrice.error) {
    const priced = Number(t.models) || 0;
    if (priced) {
      if (Number(t.changes_7d)) bits.push('近 7 天调价 ' + Number(t.changes_7d) + ' 次');
      if (mdPrice.storage && mdPrice.storage.since) bits.push('账本自 ' + String(mdPrice.storage.since).replace('T', ' '));
    } else {
      bits.push('尚无积分样本：发起带 usage.credit 的对话后自动生成实测单价');
    }
  } else if (mdPrice.error) {
    bits.push('价格读取失败：' + mdPrice.error);
  }
  if (mdCatalogError) bits.push('目录读取失败：' + mdCatalogError);
  el.textContent = bits.filter(Boolean).join(' · ');
  el.title = el.textContent;
}

function mdRenderTableHead() {
  const thP = $('mdThPrimary');
  const thR = $('mdThRatio');
  const thO = $('mdThOther');
  const mtr = mdBaseMetric;
  if (thP) {
    thP.innerHTML = '实测' + esc(mdMetricLabel(mtr)) + ' <span class="th-unit">积分/1M</span>';
    thP.classList.add('is-active-metric');
  }
  if (thR) {
    thR.innerHTML = '相对基准 <span class="th-unit">' + esc(mdMetricShort(mtr)) + '</span>';
    thR.classList.add('is-active-metric');
  }
  if (thO) {
    const pair = mtr === 'cache' ? '输入 / 输出' : (mtr === 'output' ? '缓存 / 输入' : '缓存 / 输出');
    thO.innerHTML = esc(pair) + ' <span class="th-unit">积分/1M</span>';
  }
  const promoOpt = $('mdPromo') && $('mdPromo').querySelector('option[value="priced"]');
  if (promoOpt) promoOpt.textContent = '有实测' + mdMetricLabel(mtr);
  if ($('mdBaseMetric')) {
    for (const b of $('mdBaseMetric').querySelectorAll('button[data-basemetric]')) {
      const on = b.dataset.basemetric === mtr;
      b.classList.toggle('on', on);
      b.setAttribute('aria-pressed', on ? 'true' : 'false');
    }
  }
}

/* ── 全宽账本表格渲染 ────────────────────────────────────────────────── */
function mdPrimaryCellHtml(m) {
  const px = mdPxOf(m);
  const mv = mdMetricVal(px, mdBaseMetric);
  const mShort = mdMetricShort(mdBaseMetric);
  if (mv.isFree) {
    return '<div class="mdv-cell-main is-free">免费</div><div class="mdv-cell-sub sans">实测 0 积分</div>';
  }
  if (mv.hasValue) {
    if (mv.isSplit && mv.off != null) {
      const nowTier = px && px.now && px.now.tier && !mdNowIsStale() ? ' · 现' + mdTierLabel(px.now.tier) : '';
      const tip = '峰时' + mShort + '价 ' + fmtPrice(mv.value) + ' · 谷时 ' + fmtPrice(mv.off) + ' 积分/1M';
      return '<div class="mdv-cell-main" title="' + esc(tip) + '">' + esc(fmtPrice(mv.value)) + '</div>' +
        '<div class="mdv-cell-sub" title="' + esc(tip) + '">谷 ' + esc(fmtPrice(mv.off)) + esc(nowTier) + '</div>';
    }
    return '<div class="mdv-cell-main">' + esc(fmtPrice(mv.value)) + '</div>' +
      (px && px.samples ? '<div class="mdv-cell-sub">' + esc(fmtTok(px.samples)) + ' 样本</div>' : '');
  }
  if (px && px.mode !== 'none') {
    const why = px.mode === '1p' ? '样本不足' : '无' + mShort + '拟合';
    const tip = why + (px.samples ? '（' + px.samples + ' 样本）' : '') + '；可切换比价维度查看其它档位';
    return '<div class="mdv-cell-main is-muted" title="' + esc(tip) + '">—</div>' +
      '<div class="mdv-cell-sub sans" title="' + esc(tip) + '">' + esc(why) + '</div>';
  }
  return '<div class="mdv-cell-main is-muted">—</div>';
}

function mdRatioCellHtml(m) {
  const bi = mdBaseInfo(m);
  const mLabel = mdMetricLabel(bi.metric);
  if (!bi.base) return '<div class="mdv-ratio is-miss">—</div>';
  if (bi.isFree) {
    return '<div class="mdv-ratio is-free" title="实测免费（0 积分）">免费</div>';
  }
  if (bi.baseVal == null) {
    const why = bi.baseIsFree
      ? '所选基准当前免费，无法作分母'
      : '所选基准缺少实测' + mLabel + '拟合';
    return '<div class="mdv-ratio is-miss" title="' + esc(why) + '">—</div>';
  }
  if (bi.isSelf) {
    const sub = bi.primaryOffRatio != null
      ? '<div class="mdv-cell-sub">谷 ' + esc(mdMultText(bi.primaryOffRatio)) + '</div>' : '';
    return '<div class="mdv-ratio is-self" title="当前所选基准定价模型">基准 ×1</div>' + sub;
  }
  if (bi.primaryRatio == null) {
    const tip = '本模型暂缺实测' + mLabel + '拟合；' +
      [bi.ratios.cache != null ? '缓存 ' + mdMultText(bi.ratios.cache) : '',
       bi.ratios.output != null ? '输出 ' + mdMultText(bi.ratios.output) : '',
       bi.ratios.input != null ? '输入 ' + mdMultText(bi.ratios.input) : ''].filter(Boolean).join(' · ');
    return '<div class="mdv-ratio is-miss" title="' + esc(tip) + '">—</div>';
  }
  const r = bi.primaryRatio;
  const cls = r < 0.8 ? 'is-cheap' : (r > 1.5 ? 'is-expensive' : '');
  const tipBits = [
    '按实测' + mLabel + '：本模型 ' + fmtPrice(bi.curUnits[bi.metric]) +
      ' ÷ 基准 ' + mdBaseLabel(bi.base) + ' ' + fmtPrice(bi.baseVal) + ' = ' + mdMultText(r),
  ];
  if (bi.ratios.cache != null && bi.metric !== 'cache') tipBits.push('缓存 ' + mdMultText(bi.ratios.cache));
  if (bi.ratios.input != null && bi.metric !== 'input') tipBits.push('输入 ' + mdMultText(bi.ratios.input));
  if (bi.ratios.output != null && bi.metric !== 'output') tipBits.push('输出 ' + mdMultText(bi.ratios.output));
  const sub = bi.primaryOffRatio != null
    ? '<div class="mdv-cell-sub">谷 ' + esc(mdMultText(bi.primaryOffRatio)) + '</div>' : '';
  return '<div class="mdv-ratio ' + cls + '" title="' + esc(tipBits.join('；')) + '">' + esc(mdMultText(r)) + '</div>' + sub;
}

function mdOtherTiersCellHtml(m) {
  const u = mdUnitPrices(mdPxOf(m));
  if (u.mode === 'none') return '<div class="mdv-cell-main is-muted">—</div>';
  if (u.isFree) return '<div class="mdv-cell-main is-free">0 / 0</div>';
  const pair = mdBaseMetric === 'cache' ? ['input', 'output']
    : (mdBaseMetric === 'output' ? ['cache', 'input'] : ['cache', 'output']);
  const a = u[pair[0]], b = u[pair[1]];
  if (a == null && b == null) return '<div class="mdv-cell-main is-muted">—</div>';
  const main = (a == null ? '—' : fmtPrice(a)) + ' / ' + (b == null ? '—' : fmtPrice(b));
  const aOff = u[pair[0] + 'Off'], bOff = u[pair[1] + 'Off'];
  const sub = (u.isSplit && (aOff != null || bOff != null))
    ? '<div class="mdv-cell-sub">谷 ' + esc((aOff == null ? '—' : fmtPrice(aOff)) + ' / ' + (bOff == null ? '—' : fmtPrice(bOff))) + '</div>'
    : '';
  return '<div class="mdv-cell-main">' + esc(main) + '</div>' + sub;
}

function mdSpecCellHtml(m) {
  const ctx = m.context_length ? fmtK(m.context_length) : '—';
  const pr = mdProbeOf(m);
  let outStr = m.max_output_tokens ? fmtK(m.max_output_tokens) : '—';
  let clampMark = '';
  if (pr && pr.verdict === 'clamped' && pr.measured && pr.claimed && pr.measured < pr.claimed) {
    outStr = fmtK(pr.measured);
    clampMark = ' ⚠';
  }
  const caps = [];
  if (m.supports_tool_call) caps.push('工具');
  if (m.supports_images) caps.push('视觉');
  if (m.supports_reasoning) caps.push(m.default_effort ? '思考 ' + m.default_effort : '思考');
  return '<div class="mdv-cell-main">' + esc(ctx + ' / ' + outStr + clampMark) + '</div>' +
    '<div class="mdv-cell-sub sans">' + esc(caps.length ? caps.join(' · ') : '—') + '</div>';
}

function mdItemHtml(m) {
  const key = mdKeyFromModel(m);
  const realmKey = mdModelRealm(m);
  const realm = realmLabel(realmKey);
  const av = mdAvailabilityOf(m);
  const px = mdPxOf(m);
  const bare = mdModelBare(m) || '（目录外）';
  const freq = mdFreqOf(m);
  const hasSpend = !!(px && Number(px.tokens) > 0);
  const spendText = hasSpend ? (mdCreditShort(px.credits != null ? px.credits : 0) + ' 积分') : '';
  const freqText = mdUsage && freq > 0 ? (fmtTok(freq) + ' 次') : (hasSpend && px.requests ? fmtTok(px.requests) + ' 次' : '');
  const on = mdDrawerOpen && key === mdSelKey;
  const rowCls = 'mdv-row' + (on ? ' on' : '') + (av && av.unavailable ? ' is-unavailable' : '');

  const subBits = [];
  const vendor = mdVendorLabel(m);
  if (vendor) subBits.push('<span>' + esc(vendor) + '</span>');
  if (m.promo_label) {
    const promoCls = m.promo_factor === 0 ? 'ok' : 'warn';
    subBits.push('<span class="tag ' + promoCls + ' sm"' + (m.promo_note ? ' title="' + esc(m.promo_note) + '"' : '') + '>' + esc(m.promo_label) + '</span>');
  }
  if (m.is_default) subBits.push('<span class="tag mute sm">默认</span>');
  if (m.pxOnly) subBits.push('<span class="tag warn sm">目录外</span>');

  return '<tr class="' + rowCls + '" data-key="' + esc(mdDataKey(key)) + '"' + (on ? ' aria-current="true"' : '') + '>' +
    '<td class="col-model">' +
      '<div class="mdv-row-title">' +
        '<button type="button" class="link-btn mdv-row-btn" data-md-open="' + esc(mdDataKey(key)) + '" title="' + esc(String(m.id || bare)) + '">' + esc(bare) + '</button>' +
      '</div>' +
      (subBits.length ? '<div class="mdv-row-sub">' + subBits.join('') + '</div>' : '') +
    '</td>' +
    '<td class="col-realm">' + realmBadge(realmKey, realm) + '</td>' +
    '<td class="col-avail">' + mdAvailCellHtml(av) + '</td>' +
    '<td class="col-primary num">' + mdPrimaryCellHtml(m) + '</td>' +
    '<td class="col-ratio num">' + mdRatioCellHtml(m) + '</td>' +
    '<td class="col-tiers num">' + mdOtherTiersCellHtml(m) + '</td>' +
    '<td class="col-usage num">' +
      (freqText
        ? '<div class="mdv-cell-main">' + esc(freqText) + '</div>' + (spendText ? '<div class="mdv-cell-sub">' + esc(spendText) + '</div>' : '')
        : '<div class="mdv-cell-main is-muted">—</div>') +
    '</td>' +
    '<td class="col-spec">' + mdSpecCellHtml(m) + '</td>' +
  '</tr>';
}

function mdRenderList() {
  const tbody = $('mdList');
  if (!tbody) return;
  const list = mdVisibleModels();
  tbody.innerHTML = list.length
    ? list.map(mdItemHtml).join('')
    : '<tr><td colspan="8" class="mdv-empty">没有符合当前筛选条件的模型</td></tr>';
  const filtered = list.length !== mdAll.length;
  const count = $('mdCount');
  if (count) {
    count.textContent = filtered ? '命中 ' + list.length + ' / ' + mdAll.length : mdAll.length + ' 个模型';
    count.className = filtered ? 'note src-off' : 'note';
  }
  const note = $('mdListNote');
  if (note) note.textContent = '显示 ' + list.length + ' / ' + mdAll.length + ' 个模型';
  const cntAll = $('mdCntAll'), cntCn = $('mdCntCn'), cntGl = $('mdCntGl');
  const cn = mdAll.filter(m => mdModelRealm(m) !== 'global').length;
  const gl = mdAll.length - cn;
  if (cntAll) cntAll.textContent = mdAll.length ? ' ' + mdAll.length : '';
  if (cntCn) cntCn.textContent = cn ? ' ' + cn : '';
  if (cntGl) cntGl.textContent = gl ? ' ' + gl : '';
  const deniedN = mdAll.filter(m => mdAvailabilityOf(m).unavailable).length;
  const denEl = $('mdDeniedCnt');
  if (denEl) denEl.textContent = deniedN ? '(' + deniedN + ')' : '';
  const hideEl = $('mdHideDenied');
  if (hideEl) hideEl.checked = !!mdFilter.hideDenied;

  const foot = $('mdListFoot');
  if (foot) {
    const bits = [];
    if (mdCatalogMeta && mdCatalogMeta.fetchedAt) bits.push('目录更新于 ' + ago(mdCatalogMeta.fetchedAt));
    if (mdCatalogMeta && mdCatalogMeta.hidden) bits.push('配置已隐藏 ' + mdCatalogMeta.hidden + ' 个');
    if (mdUsageErr) bits.push('使用频率不可用');
    if (mdPrice.error) bits.push('价格读取失败');
    bits.push('点击任意行展开三档对比、7×24 热力图与走势');
    foot.textContent = bits.join(' · ');
  }
}

function mdVisibleModels() { return mdSortList(mdAll.filter(m => mdMatch(m)), mdFilter); }
function mdSelectedModel() { return mdAll.find(m => mdKeyFromModel(m) === mdSelKey) || null; }

/* ── 抽屉详情：可用性横幅 + 实测三档基准对照 + 热力图 + 走势 + 规格 + 口径 ── */
function mdEffortChips(m) {
  const order = ['off', 'low', 'medium', 'high', 'xhigh', 'max'];
  const eff = Array.isArray(m.supported_efforts) ? m.supported_efforts.slice() : [];
  const def = String(m.default_effort || '');
  const bits = [];
  for (const e of order) {
    if (e === 'off') {
      if (m.can_disable_thinking) bits.push('<span class="tag mute sm">off（可关）</span>');
      continue;
    }
    if (eff.indexOf(e) < 0) continue;
    bits.push('<span class="tag ' + (e === def ? 'ok' : 'mute') + ' sm">' + esc(e) + (e === def ? ' · 默认' : '') + '</span>');
  }
  for (const e of eff) {
    if (order.indexOf(e) < 0) bits.push('<span class="tag mute sm">' + esc(e) + '</span>');
  }
  if (bits.length) return bits.join(' ');
  if (m.supports_reasoning) return '<span class="muted">固定档 · 默认 ' + esc(def || '?') + '</span>';
  return '<span class="muted">不支持思考</span>';
}

function mdAvailBannerHtml(m) {
  const av = mdAvailabilityOf(m);
  if (!av || av.key === 'catalog') return '';
  if (av.key === 'ok' && mdModelRealm(m) !== 'global') return '';
  const cls = av.cls === 'bad' ? 'bad' : (av.cls === 'warn' ? 'warn' : (av.cls === 'ok' ? 'ok' : ''));
  return '<div class="mdv-avail-banner ' + cls + '"><div><b>' + esc(av.label) + '</b>' +
    '<span>' + esc(av.detail || av.tip || '') + '</span></div></div>';
}

function mdConfTag(confidence, mode) {
  if (mode === 'free') return '<span class="tag ok sm">免费</span>';
  const map = { high: ['ok', '置信度 高'], mid: ['warn', '置信度 中'], low: ['mute', '置信度 低'], none: ['mute', '无置信度'] };
  const v = map[confidence] || map.none;
  return '<span class="tag ' + v[0] + ' sm">' + v[1] + '</span>';
}

function mdChangeBits(px) {
  const bits = [];
  const ch = px && px.change;
  const chVal = ch && (ch[mdBaseMetric] != null ? ch[mdBaseMetric] : ch.output);
  const chName = ch && ch[mdBaseMetric] != null ? mdMetricLabel(mdBaseMetric) : '输出价';
  if (chVal != null) {
    const cls = Number(chVal) > 0 ? 'up' : (Number(chVal) < 0 ? 'down' : 'sub');
    bits.push('<span class="' + cls + '">' + esc(chName) + '较上期 ' + esc(fmtPctSigned(chVal)) + '</span>');
  }
  const lc = px && px.last_change;
  if (lc && lc.at) {
    bits.push('<span class="sub">最近调价 ' + esc(mdTimeText(lc.at)) + ' ' + esc(fmtPctSigned(lc.pct)) + '</span>');
  }
  return bits;
}

function mdCompareTableHtml(m, px) {
  const bi = mdBaseInfo(m);
  const u = bi.curUnits;
  const bu = bi.baseUnits;
  const baseTitle = bi.base ? ('基准 · ' + mdBaseLabel(bi.base)) : '基准模型';
  const rows = [
    ['cache', '缓存命中价'],
    ['input', '输入未命中价'],
    ['output', '输出价'],
  ];
  const fmtCol = (units, key) => {
    if (units.mode === 'none') return '<span class="muted">—</span>';
    if (units.isFree) return '<span class="txt-ok">免费</span>';
    const val = units[key];
    const off = units[key + 'Off'];
    if (val == null) return '<span class="muted">—</span>';
    if (units.isSplit && off != null) {
      return esc(fmtPrice(val)) + '<span class="mdv-cmp-sub">谷 ' + esc(fmtPrice(off)) + '</span>';
    }
    return esc(fmtPrice(val));
  };
  let html = '<div class="mdv-cmp-wrap"><table class="mdv-cmp-tbl"><thead><tr>' +
    '<th>实测单价（积分/1M）</th><th class="num">本模型</th>' +
    '<th class="num">' + esc(baseTitle) + '</th><th class="num">相对基准</th></tr></thead><tbody>';
  for (const [k, label] of rows) {
    const active = k === mdBaseMetric;
    const r = bi.ratios[k];
    const rOff = bi.ratios[k + 'Off'];
    let rHtml;
    if (bi.isFree) rHtml = '<span class="txt-ok">免费</span>';
    else if (bi.isSelf && bu[k] != null && bu[k] > 0) {
      rHtml = '基准 ×1' + (rOff != null ? '<span class="mdv-cmp-sub">谷 ' + esc(mdMultText(rOff)) + '</span>' : '');
    } else if (r != null) {
      const cls = r < 0.8 ? 'txt-ok' : (r > 1.5 ? 'txt-warn' : '');
      rHtml = '<span class="' + cls + '">' + esc(mdMultText(r)) + '</span>' +
        (rOff != null ? '<span class="mdv-cmp-sub">谷 ' + esc(mdMultText(rOff)) + '</span>' : '');
    } else {
      rHtml = '<span class="muted">—</span>';
    }
    html += '<tr' + (active ? ' class="is-active-row"' : '') + '>' +
      '<td>' + esc(label) + (active ? ' <span class="tag mute sm">主比价</span>' : '') + '</td>' +
      '<td class="num">' + fmtCol(u, k) + '</td>' +
      '<td class="num">' + fmtCol(bu, k) + '</td>' +
      '<td class="num">' + rHtml + '</td></tr>';
  }
  html += '</tbody></table></div>';
  if (px && px.mode === '1p') {
    html += '<div class="note mdv-price-foot">当前样本不足或缓存比例单一，尚未分离出三档单价；可在下方「口径与样本」查看实际均摊。</div>';
  }
  return html;
}

function mdNextSwitchText(m, px) {
  const st = (mdSeries && mdSeries.key === mdKeyFromModel(m)) ? mdSeries : null;
  const prof = st && st.profile;
  const now = px && px.now;
  if (mdPrice && mdPrice.error) return '下次切换：价格账本读取失败';
  if (!prof) {
    if (!mdPxOf(m)) return '下次切换：本区间没有价格样本';
    if (st && st.error) return '下次切换：时段表读取失败，可刷新重试';
    if (st && st.state === 'empty') return '下次切换：本区间没有时段样本';
    return '下次切换：正在读取时段表…';
  }
  if (!now || !now.tier) return '下次切换：当前时段未定档';
  if (prof.length < 4) return '下次切换：时段表样本不足，暂不给切换时间';
  const days = ['周一', '周二', '周三', '周四', '周五', '周六', '周日'];
  const by = new Map(prof.map(c => [c.dow * 24 + c.hour, c]));
  for (let i = 1; i <= 168; i++) {
    const abs = (now.dow * 24 + now.hour + i) % 168;
    const c = by.get(abs);
    if (c && c.tier && c.tier !== now.tier) {
      const dayOff = Math.floor((now.hour + i) / 24);
      const when = dayOff === 0 ? '今天 ' : (dayOff === 1 ? '明天 ' : days[Math.floor(abs / 24)] + ' ');
      return '下次切换：' + when + mdPad2(abs % 24) + ':00 转' + mdTierLabel(c.tier);
    }
  }
  return '7 天内不再切换';
}

function mdRuns(arr, want) {
  const out = [];
  let start = -1;
  for (let i = 0; i <= arr.length; i++) {
    const ok = i < arr.length && arr[i] === want;
    if (ok && start < 0) start = i;
    if (!ok && start >= 0) { out.push([start, i - 1]); start = -1; }
  }
  return out;
}

function mdTodayRanges(m) {
  const st = (mdSeries && mdSeries.key === mdKeyFromModel(m)) ? mdSeries : null;
  const prof = st && st.profile;
  if (!prof || !prof.length) return '';
  const dow = Number(mdPrice.nowDow) || 0;
  const row = [];
  const by = new Map(prof.map(c => [c.dow * 24 + c.hour, c]));
  for (let h = 0; h < 24; h++) {
    const c = by.get(dow * 24 + h);
    row.push(c ? (c.tier || '') : '');
  }
  const peaks = mdRuns(row, 'peak');
  const offs = mdRuns(row, 'off');
  if (!peaks.length && offs.length) return '今天全谷时';
  if (!peaks.length) return '今天没有可用时段样本';
  const peakText = peaks.map(r => mdPad2(r[0]) + '–' + mdPad2((r[1] + 1) % 24)).join('、');
  return '今天峰时 ' + peakText + (offs.length ? '；其余谷时' : '');
}

function mdNowIsStale() {
  const wt = parseAPITime(mdPrice.windowTo);
  const gen = parseAPITime(mdPrice.generated);
  if (!wt || !gen) return false;
  return gen - wt > 2 * 3600000;
}

function mdNowHtml(m, px) {
  const now = px && px.now;
  if (mdNowIsStale()) {
    return '<div class="mdv-now tier-none"><div class="mdv-now-rail"></div><div class="mdv-now-body">' +
      '<div class="mdv-now-hd"><b>历史区间</b><span>' + esc(mdNowClockText()) + '</span></div>' +
      '<div class="mdv-now-sub">' + esc('所选范围结束于 ' + mdTimeText(mdPrice.windowTo) + '，不套用「现在」时段。') + '</div>' +
      '</div></div>';
  }
  if (!now) {
    const err = mdPrice && mdPrice.error;
    return '<div class="mdv-now tier-none"><div class="mdv-now-rail"></div><div class="mdv-now-body">' +
      '<div class="mdv-now-hd"><b>' + esc(err ? '价格账本读取失败' : '当前时段无样本') + '</b><span>' + esc(mdNowClockText()) + '</span></div>' +
      '<div class="mdv-now-sub">' + esc(err ? shortErr(err) : (mdTodayRanges(m) || '当前小时样本不足；下表为整个识别窗口的峰谷价。')) + '</div>' +
      '</div></div>';
  }
  const tier = now.tier || '';
  const lv = (px.levels && px.levels.detected) ? px.levels : null;
  const heroMetric = (mdBaseMetric === 'output' || mdBaseMetric === 'input') ? mdBaseMetric : 'cache';
  const heroVal = now[heroMetric] != null ? now[heroMetric] : (now.cache != null ? now.cache : now.output);
  const heroLabel = now[heroMetric] != null ? mdMetricLabel(heroMetric) : (now.cache != null ? '缓存价' : '输出价');
  const mtr = mdLevelMetric(px);
  const nowV = now[mtr];
  const cut = (lv && Number(lv.peak) > 0 && nowV != null) ? Math.max(0, 1 - Number(nowV) / Number(lv.peak)) : null;
  const wdays = ['周一', '周二', '周三', '周四', '周五', '周六', '周日'];
  const refDow = now.ref_dow != null ? Number(now.ref_dow) : Number(now.dow) || 0;
  const refHour = now.ref_hour != null ? Number(now.ref_hour) : (Number(now.hour) || 0);
  const fallback = now.fallback ? '（按最近 ' + wdays[refDow] + ' ' + mdPad2(refHour) + ':00 估算）' : '';
  const lowTag = now.low_sample ? '<span class="tag mute sm">样本 ' + Number(now.samples || 0) + ' · 样本偏少</span>' : '';
  return '<div class="mdv-now tier-' + esc(tier || 'none') + '"><div class="mdv-now-rail"></div><div class="mdv-now-body">' +
    '<div class="mdv-now-hd"><b>现在' + (tier ? ' · ' + esc(mdTierLabel(tier)) : ' · 未定档') + '</b><span>' + esc(mdNowClockText()) + esc(fallback) + '</span>' +
      (cut != null && cut > 0.01 ? '<span class="tag ok sm">比峰时低 ' + Math.round(cut * 100) + '%</span>' : '') + lowTag + '</div>' +
    '<div class="mdv-now-num"><span class="lb">' + esc(heroLabel) + '</span><b>' + esc(fmtPrice(heroVal)) + '</b><span class="unit">积分 / 百万 token</span></div>' +
    '<div class="mdv-now-sub">缓存 ' + esc(fmtPrice(now.cache)) + ' · 输入 ' + esc(fmtPrice(now.input)) + ' · 输出 ' + esc(fmtPrice(now.output)) + '</div>' +
    '<div class="mdv-now-next">' + esc(mdNextSwitchText(m, px)) + '</div>' +
    '</div></div>';
}

function mdHeatCellLabel(c, dow, hour) {
  const days = ['周一', '周二', '周三', '周四', '周五', '周六', '周日'];
  const base = days[dow] + ' ' + mdPad2(hour) + ':00 ' + (c ? (c.tier ? mdTierLabel(c.tier) : '未定档（样本不足）') : '无样本');
  if (!c) return base;
  const bits = [];
  if (c.cache != null) bits.push('缓存 ' + fmtPrice(c.cache));
  if (c.input != null) bits.push('输入 ' + fmtPrice(c.input));
  if (c.output != null) bits.push('输出 ' + fmtPrice(c.output));
  return base + (bits.length ? ' · ' + bits.join(' · ') : '') + ' · 样本 ' + fmtTok(c.n);
}

function mdHeatInfoHtml(m, dow, hour) {
  const days = ['周一', '周二', '周三', '周四', '周五', '周六', '周日'];
  const st = (mdSeries && mdSeries.key === mdKeyFromModel(m)) ? mdSeries : null;
  const prof = st && st.profile;
  if (!prof) {
    if (!mdPxOf(m)) return '本区间没有价格样本，没有时段表。';
    if (st && st.error) return '时段表读取失败：' + esc(shortErr(st.error));
    if (st && st.loading) return '时段表加载中…';
    return '点击格子查看该小时三档单价';
  }
  const c = prof.find(x => x.dow === dow && x.hour === hour) || null;
  if (!c) return days[dow] + ' ' + mdPad2(hour) + ':00 · 无样本';
  const bits = [];
  if (c.cache != null) bits.push('缓存 ' + fmtPrice(c.cache));
  if (c.input != null) bits.push('输入 ' + fmtPrice(c.input));
  if (c.output != null) bits.push('输出 ' + fmtPrice(c.output));
  return '<b>' + days[dow] + ' ' + mdPad2(hour) + ':00 · ' + esc(c.tier ? mdTierLabel(c.tier) : '未定档（样本不足）') + '</b>' +
    (bits.length ? ' · ' + esc(bits.join(' · ')) : ' · 三档样本不足') + ' · 样本 ' + esc(fmtTok(c.n));
}

function mdHeatHtml(m, px) {
  const st = (mdSeries && mdSeries.key === mdKeyFromModel(m)) ? mdSeries : null;
  const head = '<div class="mdv-heat-title"><span>7×24 时段价差（星期 × 小时）</span><span class="note">' +
    esc(mdTodayRanges(m)) + '</span></div>';
  if (!st || (st.loading && !st.profile)) {
    const msg = mdPxOf(m) ? '正在读取时段样本…' : '本区间没有价格样本，没有时段表。';
    return '<div class="mdv-heat">' + head + '<div class="us-empty">' + esc(msg) + '</div></div>';
  }
  if (st.state === 'empty') {
    return '<div class="mdv-heat">' + head + '<div class="us-empty">本区间没有价格样本，没有时段表。</div></div>';
  }
  if (st.error) {
    return '<div class="mdv-heat">' + head + '<div class="us-empty">时段表读取失败：' + esc(shortErr(st.error)) + '</div></div>';
  }
  const prof = st.profile;
  if (!prof || !prof.length) {
    return '<div class="mdv-heat">' + head + '<div class="us-empty">本区间没有可用的时段样本。</div></div>';
  }
  const by = new Map(prof.map(c => [c.dow * 24 + c.hour, c]));
  const days = ['周一', '周二', '周三', '周四', '周五', '周六', '周日'];
  const nowDow = Number(mdPrice.nowDow) || 0;
  const nowHour = Number(mdPrice.nowHour) || 0;
  let out = '<div class="mdv-heat">' + head;
  for (let d = 0; d < 7; d++) {
    out += '<div class="mdv-heat-grid">';
    out += '<span class="mdv-heat-day' + (d === nowDow ? ' today' : '') + '">' + days[d] + '</span>';
    for (let h = 0; h < 24; h++) {
      const c = by.get(d * 24 + h) || null;
      const tier = c && c.tier ? c.tier : 'none';
      const label = mdHeatCellLabel(c, d, h);
      out += '<button type="button" class="mdv-heat-cell tier-' + esc(tier) +
        (d === nowDow && h === nowHour ? ' now' : '') + '" data-dow="' + d + '" data-hour="' + h +
        '" aria-label="' + esc(label) + '" title="' + esc(label) + '"></button>';
    }
    out += '</div>';
  }
  out += '<div class="mdv-heat-grid mdv-heat-x"><span></span>';
  for (let h = 0; h < 24; h++) out += '<span class="mdv-heat-hour">' + (h % 3 === 0 ? mdPad2(h) : '') + '</span>';
  out += '</div>';
  out += '<div class="mdv-heat-legend">' +
    '<span><i class="lg-peak"></i>峰时</span>' +
    '<span><i class="lg-off"></i>谷时</span>' +
    '<span><i class="lg-free"></i>免费</span>' +
    '<span><i class="lg-none"></i>无样本</span>' +
    '<span>点格子看该小时三档价</span></div>';
  out += '<div class="mdv-heat-info" id="mdHourInfo">' + mdHeatInfoHtml(m, nowDow, nowHour) + '</div>';
  out += '</div>';
  return out;
}

function mdValsWindow(px) {
  const lv = px && px.levels;
  if (!lv || !lv.from || !lv.to) return '最近 14 天';
  return mdTimeText(lv.from) + ' → ' + mdTimeText(lv.to);
}

function mdDrawerPriceSection(m) {
  const px = mdPxOf(m);
  const err = mdPrice && mdPrice.error;
  const conf = px ? mdConfTag(px.confidence, px.mode) : '';
  const bits = mdChangeBits(px);
  let body = '';
  if (err) {
    body = '<div class="mdv-empty">价格账本读取失败：' + esc(shortErr(err)) + '</div>';
  } else if (!px || px.mode === 'none') {
    body = '<div class="mdv-empty">本区间暂无带 usage.credit 的样本；切换更长时间范围或发起调用后显示实测三档价。</div>';
  } else if (px.mode === 'free') {
    body = '<div class="mdv-now tier-free"><div class="mdv-now-rail"></div><div class="mdv-now-body">' +
      '<div class="mdv-now-hd"><b>实测免费</b><span>本区间所有样本的 usage.credit 均为 0</span></div>' +
      '<div class="mdv-now-sub">缓存 / 输入 / 输出单价均为 0，免费时段不扣积分。</div></div></div>' +
      mdCompareTableHtml(m, px);
  } else {
    const hasSplit = !!(px.levels && px.levels.detected);
    body = (hasSplit ? mdNowHtml(m, px) : '') + mdCompareTableHtml(m, px) + (hasSplit ? mdHeatHtml(m, px) : '');
  }
  const foot = bits.length
    ? bits.join(' · ') + (px && px.levels && px.levels.detected ? ' · 峰谷识别窗 ' + esc(mdValsWindow(px)) : '')
    : (px && px.levels && px.levels.detected ? '峰谷识别窗 ' + esc(mdValsWindow(px)) : '单位：积分 / 百万 token · 实测反推，与上游倍率无关');
  return '<div class="drawer-section">' +
    '<div class="mdv-chart-hd"><h4>实测单价与基准对比</h4>' + conf +
    '<span class="grow"></span><span class="note">' + esc(trangeLabel('mdRange')) + ' · ' + esc(mdTzLabel()) + '</span></div>' +
    body +
    '<div class="mdv-price-foot">' + foot + '</div>' +
  '</div>';
}

function mdChartCard(m) {
  const tabs = [['cache', '缓存'], ['input', '输入'], ['output', '输出'], ['effective', '均摊']]
    .map(p => '<button type="button" data-metric="' + p[0] + '" aria-pressed="' + (p[0] === mdMetric ? 'true' : 'false') +
      '" class="' + (p[0] === mdMetric ? 'on' : '') + '"' +
      (p[0] === 'effective' ? ' title="均摊 = Σ积分 ÷ Σtoken，受缓存命中率影响，不作跨模型比价"' : '') +
      '>' + p[1] + '</button>').join('');
  return '<div class="drawer-section">' +
    '<div class="mdv-chart-hd"><h4>价格走势</h4><span class="note" id="mdChartNote">—</span><span class="grow"></span>' +
    '<span class="vtabs mdv-metrics" id="mdMetrics" role="group" aria-label="价格指标">' + tabs + '</span></div>' +
    '<div class="uschart-body mdv-chart-body" id="mdChart"></div>' +
  '</div>';
}

function mdSpecSection(m) {
  const realm = mdModelRealm(m);
  const bare = mdModelBare(m);
  const fullId = m.id || ((realm === 'global' ? 'global:' : 'cn:') + bare);
  const pr = mdProbeOf(m);
  const px = mdPxOf(m);
  const freq = mdFreqOf(m);
  const spend = (px && Number(px.tokens) > 0) ? (mdCreditShort(px.credits != null ? px.credits : 0) + ' 积分') : '—';
  const caps = [];
  if (m.is_default) caps.push('<span class="tag ok sm">默认模型</span>');
  if (m.supports_tool_call) caps.push('<span class="tag mute sm">工具调用</span>');
  if (m.supports_images) caps.push('<span class="tag mute sm">视觉</span>');
  if (m.supports_reasoning) {
    caps.push('<span class="tag ' + (m.can_disable_thinking ? 'mute' : 'warn') + ' sm">' +
      (m.can_disable_thinking ? '思考可关' : '思考常开') + '</span>');
  }
  const usageText = [freq ? fmtTok(freq) + ' 次' : '', spend !== '—' ? spend : ''].filter(Boolean).join(' · ') || '—';
  const cells = [
    ['上下文', m.context_length ? esc(fmtK(m.context_length)) : '<span class="muted">—</span>'],
    ['最大输出', mdOutBadge(m, pr)],
    ['默认思考档', m.default_effort ? '<span class="tag ok sm">' + esc(m.default_effort) + '</span>' : '<span class="muted">—</span>'],
    ['区间调用 / 扣费', esc(usageText)],
    ['上游标签（参考）', rateCell(m)],
    ['厂商', mdVendorLabel(m) ? esc(mdVendorLabel(m)) : '<span class="muted">—</span>'],
    ['调用 ID', '<span class="mono">' + esc(fullId) + '</span>', true],
    ['支持档位', mdEffortChips(m), true],
    ['能力', caps.length ? caps.join(' ') : '<span class="muted">目录未标注</span>', true],
  ];
  if (m.description) cells.push(['描述', esc(m.description), true]);
  return '<div class="drawer-section"><h4>规格与能力</h4><dl class="drawer-grid">' +
    cells.map(c => '<div' + (c[2] ? ' class="mdv-spec-full"' : '') + '><dt>' + esc(c[0]) + '</dt><dd>' + c[1] + '</dd></div>').join('') +
    '</dl></div>';
}

function mdMetaCard(m) {
  const px = mdPxOf(m) || {};
  const st = mdSeries && mdSeries.key === mdKeyFromModel(m) ? mdSeries : null;
  const lvCount = st && st.profile ? String(st.profile.length) + ' 个有样本的时段格' : '—';
  const rows = [
    ['样本 / 请求', fmtTok(px.samples) + ' / ' + (px.requests != null ? fmtTok(px.requests) : '—')],
    ['覆盖率', px.coverage_pct != null ? Number(px.coverage_pct).toFixed(1) + '%' : '—'],
    ['缓存命中率', px.cache_hit_rate != null ? Number(px.cache_hit_rate).toFixed(1) + '%' : '—'],
    ['拟合模式', (px.mode || '—') + (px.r2 != null ? ' · R² ' + Number(px.r2).toFixed(3) : '')],
    ['实际均摊（受缓存影响）', px.effective != null ? fmtPrice(px.effective) + ' 积分/1M' : '—'],
    ['时段表', lvCount],
    ['价格窗口', mdTimeText(px.price_from) + ' → ' + mdTimeText(px.price_to)],
    ['首 / 末观测', mdTimeText(px.first_seen) + ' / ' + mdTimeText(px.last_seen)],
    ['账本起点', mdPrice.storage && mdPrice.storage.since ? String(mdPrice.storage.since).replace('T', ' ') : '—'],
  ];
  return '<details class="mdv-meta"><summary>口径与样本详情</summary><div class="pad">' +
    '<dl class="drawer-grid">' + rows.map(r => '<div><dt>' + esc(r[0]) + '</dt><dd>' + esc(r[1]) + '</dd></div>').join('') + '</dl>' +
    '<div class="note mdv-meta-note mt-2">三档单价通过非负最小二乘从真实 usage.credit 反推（y ≈ 输入×未命中 + 缓存×命中 + 输出×completion）。' +
    '主表与相对基准默认按缓存命中价对比（可切换输出价/输入价），不使用上游牌价倍率，也不使用受缓存命中率扭曲的实际均摊（Σcredit ÷ Σtoken）。</div>' +
    '</div></details>';
}

function mdRenderDetail(m) {
  const titleEl = $('mdDrawerTitle');
  const metaEl = $('mdDrawerMeta');
  const actsEl = $('mdDrawerActs');
  const body = $('mdDetailBody');
  if (!body) return;
  if (!m) {
    if (titleEl) titleEl.textContent = '模型详情';
    if (metaEl) metaEl.innerHTML = '';
    if (actsEl) actsEl.innerHTML = '';
    body.innerHTML = '<div class="mdv-empty">没有可显示的模型。</div>';
    return;
  }
  const realm = mdModelRealm(m);
  const bare = mdModelBare(m) || '（目录外模型）';
  const fullId = m.id || ((realm === 'global' ? 'global:' : 'cn:') + bare);
  const av = mdAvailabilityOf(m);
  if (titleEl) titleEl.textContent = bare;
  if (metaEl) {
    metaEl.innerHTML = realmBadge(realm, realmLabel(realm)) +
      mdAvailCellHtml(av) +
      (m.pxOnly ? '<span class="tag warn sm">目录外</span>' : '');
  }
  if (actsEl) {
    let acts = '<button type="button" class="xs ghost" data-md-copy="' + esc(fullId) + '" title="复制完整调用模型 ID">复制 ID</button>';
    if (av && av.canClear) {
      acts += '<button type="button" class="xs soft" data-md-clear-avail="' + esc(mdDataKey(mdKeyFromModel(m))) +
        '" title="清除持久化的 11158/11102 拒答记录与负缓存，允许立即重新试探">重置状态</button>';
    }
    actsEl.innerHTML = acts;
  }
  body.innerHTML = mdAvailBannerHtml(m) + mdDrawerPriceSection(m) + mdChartCard(m) + mdSpecSection(m) + mdMetaCard(m);
  mdRenderChart(m);
}

/* ── 走势图 ──────────────────────────────────────────────────────────── */
function mdLevelValue(m, metric, which) {
  const px = mdPxOf(m);
  if (!px || !px.levels || !px.levels.detected) return null;
  const lv = which === 'peak' ? px.peak : px.off_peak;
  if (!lv) return null;
  const v = metric === 'effective' ? lv.effective : lv[metric];
  return (v == null || !Number.isFinite(Number(v))) ? null : Number(v);
}

function mdAxisLabel(p, t0, t1) {
  const off = (Number(mdPrice.tzOffset) || 0) * 1000;
  const p2 = n => String(n).padStart(2, '0');
  const d = new Date(Number(p.t) + off);
  const stamp = p2(d.getUTCMonth() + 1) + '-' + p2(d.getUTCDate());
  if (p.scope === 'day') return stamp;
  const day0 = new Date(Number(t0) + off).toISOString().slice(0, 10);
  const day1 = new Date(Number(t1) + off).toISOString().slice(0, 10);
  const short = day0 === day1 && (Number(t1) - Number(t0)) <= 20 * 3600000;
  return (short ? '' : stamp + ' ') + p2(d.getUTCHours()) + ':00';
}

function mdPointTip(p, label) {
  const tier = p.tier ? mdTierLabel(p.tier) : '';
  return String(p.raw).replace('T', ' ') + '  ' + label + ' ' + fmtPrice(p.v) +
    (tier ? ' · ' + tier : '') + ' · 样本 ' + fmtTok(p.samples);
}

function mdRenderChart(m) {
  const host = $('mdChart');
  if (!host || !m) return;
  const noteEl = $('mdChartNote');
  const st = (mdSeries && mdSeries.key === mdKeyFromModel(m)) ? mdSeries : null;
  if (mdPrice && mdPrice.error) {
    host.innerHTML = '<div class="us-empty">价格账本读取失败：' + esc(shortErr(mdPrice.error)) + '，暂时画不出走势。</div>';
    if (noteEl) noteEl.textContent = '读取失败';
    return;
  }
  if (!mdPxOf(m)) {
    host.innerHTML = '<div class="us-empty">本区间没有价格样本，画不出走势。</div>';
    if (noteEl) noteEl.textContent = '无样本';
    return;
  }
  if (st && st.state === 'empty') {
    host.innerHTML = '<div class="us-empty">本区间没有价格样本，画不出走势。</div>';
    if (noteEl) noteEl.textContent = '无样本';
    return;
  }
  if (!st || (st.loading && !(st.points || []).length)) {
    host.innerHTML = '<div class="us-empty">正在读取价格走势…</div>';
    if (noteEl) noteEl.textContent = '—';
    return;
  }
  if (st.error) {
    host.innerHTML = '<div class="us-empty">读取走势失败：' + esc(shortErr(st.error)) + '</div>';
    if (noteEl) noteEl.textContent = '读取失败';
    return;
  }
  const pts = [];
  const mRealm = mdModelRealm(m);
  const mBare = mdModelBare(m);
  for (const p of st.points || []) {
    if (!p || String(p.model) !== mBare) continue;
    if (String(p.realm || 'cn') !== mRealm) continue;
    const v = mdMetric === 'effective' ? p.effective : p[mdMetric];
    const t = parsePointTime(p);
    if (t === null || v == null || !Number.isFinite(Number(v))) continue;
    pts.push({ t, raw: p.t, scope: p.scope, v: Number(v), tier: p.tier || '', samples: p.samples });
  }
  const label = mdMetricLabel(mdMetric);
  if (!pts.length) {
    host.innerHTML = '<div class="us-empty">该模型在区间内没有「' + esc(label) + '」的可绘制点，可切换至输出价或输入价查看。</div>';
    if (noteEl) noteEl.textContent = '—';
    return;
  }
  pts.sort((a, b) => a.t - b.t);
  const W = typeof chartWidth === 'function' ? chartWidth(host, 660, 300, 900) : 660;
  const H = 220, PL = 56, PR = 14, PT = 18, PB = 28;
  const iw = W - PL - PR, ih = H - PT - PB, yBase = PT + ih;
  const t0 = pts[0].t, t1 = pts[pts.length - 1].t;
  const span = Math.max(1, t1 - t0);
  const lvPeak = mdMetric === 'effective' ? null : mdLevelValue(m, mdMetric, 'peak');
  const lvOff = mdMetric === 'effective' ? null : mdLevelValue(m, mdMetric, 'off');
  const max = Math.max(0, ...pts.map(p => p.v), lvPeak || 0, lvOff || 0);
  const step = typeof niceStep === 'function' ? niceStep(max || 1, 4) : (max || 1);
  const axisMax = Math.max(step * 4, max || 1);
  const xOf = t => pts.length === 1 ? PL + iw / 2 : PL + (t - t0) / span * iw;
  const yOf = v => yBase - ih * Math.max(0, Math.min(1, v / axisMax));

  let out = '<svg viewBox="0 0 ' + W + ' ' + H + '" role="img" aria-label="' +
    esc((m.model || '') + ' ' + label + '走势') + '" preserveAspectRatio="xMidYMid meet">';
  for (let i = 0; i <= 4; i++) {
    const y = yBase - ih * i / 4;
    out += '<line class="gl" x1="' + PL + '" y1="' + y.toFixed(1) + '" x2="' + (W - PR) + '" y2="' + y.toFixed(1) + '"/>';
    out += '<text class="tk" x="' + (PL - 6) + '" y="' + (y + 3.5).toFixed(1) + '" text-anchor="end">' + esc(fmtPrice(axisMax * i / 4)) + '</text>';
  }
  const half = pts.length > 1 ? Math.min(26, (xOf(pts[1].t) - xOf(pts[0].t)) / 2) : 6;
  let bStart = null, bEnd = null;
  const flushBand = () => {
    if (bStart === null) return;
    const x = Math.max(PL, bStart);
    const w = Math.max(1, Math.min(W - PR, bEnd) - x);
    if (w > 0) out += '<rect class="peakband" x="' + x.toFixed(1) + '" y="' + PT + '" width="' + w.toFixed(1) + '" height="' + ih + '"/>';
    bStart = null; bEnd = null;
  };
  for (const p of pts) {
    if (p.tier === 'peak') {
      const x = xOf(p.t);
      if (bStart === null) bStart = x - half;
      bEnd = x + half;
    } else flushBand();
  }
  flushBand();
  const levelLine = (v, cls, text) => {
    if (v == null || !Number.isFinite(v) || v > axisMax) return;
    const y = yOf(v);
    out += '<line class="lvl ' + cls + '" x1="' + PL + '" y1="' + y.toFixed(1) + '" x2="' + (W - PR) + '" y2="' + y.toFixed(1) + '"/>';
    out += '<text class="lvl-label ' + cls + '" x="' + (W - PR) + '" y="' + (y - 4).toFixed(1) + '" text-anchor="end">' + esc(text) + '</text>';
  };
  levelLine(lvPeak, 'lvl-peak', '峰 ' + fmtPrice(lvPeak));
  levelLine(lvOff, 'lvl-off', '谷 ' + fmtPrice(lvOff));
  const gapLimit = (pts[0].scope === 'day' ? 36 : 3) * 3600 * 1000;
  const segs = [];
  let cur = [];
  for (const p of pts) {
    if (cur.length && p.t - cur[cur.length - 1].t > gapLimit) { segs.push(cur); cur = []; }
    cur.push(p);
  }
  if (cur.length) segs.push(cur);
  for (const seg of segs) {
    if (seg.length < 2) continue;
    let area = 'M' + xOf(seg[0].t).toFixed(1) + ',' + yBase.toFixed(1);
    for (const p of seg) area += ' L' + xOf(p.t).toFixed(1) + ',' + yOf(p.v).toFixed(1);
    area += ' L' + xOf(seg[seg.length - 1].t).toFixed(1) + ',' + yBase.toFixed(1) + ' Z';
    out += '<path class="mdarea" d="' + area + '"/>';
    out += '<polyline class="mdline" points="' + seg.map(p => xOf(p.t).toFixed(1) + ',' + yOf(p.v).toFixed(1)).join(' ') + '"/>';
  }
  if (pts.length <= 60) {
    for (const p of pts) {
      out += '<g><title>' + esc(mdPointTip(p, label)) + '</title>' +
        '<circle class="mddot" cx="' + xOf(p.t).toFixed(1) + '" cy="' + yOf(p.v).toFixed(1) + '" r="2.6"/></g>';
    }
  } else if (pts.length <= 400) {
    for (const p of pts) {
      const x = xOf(p.t) - half;
      out += '<rect class="mdhit" x="' + x.toFixed(1) + '" y="' + PT + '" width="' + (half * 2).toFixed(1) +
        '" height="' + ih + '"><title>' + esc(mdPointTip(p, label)) + '</title></rect>';
    }
  }
  const lc = mdPxOf(m) && mdPxOf(m).last_change;
  const lcAt = lc && lc.at ? parseAPITime(lc.at) : 0;
  if (lcAt && lcAt >= t0 && lcAt <= t1) {
    const x = xOf(lcAt);
    out += '<line class="mdmark" x1="' + x.toFixed(1) + '" y1="' + PT + '" x2="' + x.toFixed(1) + '" y2="' + yBase + '"/>';
    const anchor = x > W - PR - 90 ? 'end' : 'start';
    out += '<text class="mdmark-label" x="' + (anchor === 'end' ? x - 4 : x + 4).toFixed(1) +
      '" y="' + (PT + 10) + '" text-anchor="' + anchor + '">调价 ' + esc(fmtPctSigned(lc.pct)) + '</text>';
  }
  out += '<line class="ax" x1="' + PL + '" y1="' + yBase + '" x2="' + (W - PR) + '" y2="' + yBase + '"/>';
  const TICKS = Math.min(W < 420 ? 2 : (W < 620 ? 3 : 5), pts.length);
  const used = new Set();
  for (let k = 0; k < TICKS; k++) {
    const target = t0 + span * (TICKS === 1 ? 0.5 : k / (TICKS - 1));
    let bi = 0, best = Infinity;
    for (let i = 0; i < pts.length; i++) {
      const dd = Math.abs(pts[i].t - target);
      if (dd < best) { best = dd; bi = i; }
    }
    if (used.has(bi)) continue;
    used.add(bi);
    const p = pts[bi];
    const cx = xOf(p.t);
    const anchor = cx < PL + 14 ? 'start' : (cx > W - PR - 14 ? 'end' : 'middle');
    out += '<text class="tk" x="' + Math.max(PL, Math.min(W - PR, cx)).toFixed(1) + '" y="' + (PT + ih + 15) +
      '" text-anchor="' + anchor + '">' + esc(mdAxisLabel(p, t0, t1)) + '</text>';
  }
  out += '</svg>';
  host.innerHTML = out;
  const last = pts[pts.length - 1];
  if (noteEl) {
    noteEl.textContent = pts.length + ' 点 · ' + (last.scope === 'day' ? '按日' : '按小时') + ' · 积分/1M';
  }
}

/* ── 单模型曲线与 7×24 时段表按需加载 ─────────────────────────────────── */
function mdRangeKey() { return trangeQuery('mdRange', true).toString(); }
function mdSeriesCacheKey(key) { return mdRangeKey() + '|' + key; }
const MD_SERIES_DAY_HOURS = 30 * 24;
function mdSeriesMode() {
  const wf = parseAPITime(mdPrice.windowFrom);
  const wt = parseAPITime(mdPrice.windowTo);
  if (!wf || !wt || wt <= wf) return 'day';
  return (wt - wf) / 3600000 > MD_SERIES_DAY_HOURS ? 'day' : 'hour';
}

async function mdLoadSeries(m) {
  if (!m) return;
  const key = mdKeyFromModel(m);
  const isCurrent = () => mdDrawerOpen && mdSelKey === key;
  if (mdSeries && mdSeries.key === key && mdSeries.loading) return;
  const seq = ++mdSeriesSeq;
  if (!mdPxOf(m)) {
    mdSeries = { key, state: 'empty', loading: false, points: [], profile: null, error: '' };
    if (isCurrent()) mdRenderDetail(mdSelectedModel() || m);
    return;
  }
  const ck = mdSeriesCacheKey(key);
  if (mdSeriesCache.has(ck)) {
    mdSeries = Object.assign({ key, state: 'ready', loading: false }, mdSeriesCache.get(ck));
    if (isCurrent()) mdRenderDetail(mdSelectedModel() || m);
    return;
  }
  mdSeries = { key, state: 'loading', loading: true, points: [], profile: null, error: '' };
  if (isCurrent()) mdRenderDetail(mdSelectedModel() || m);
  const q = trangeQuery('mdRange', true);
  q.set('model', mdModelRealm(m) + ':' + mdModelBare(m));
  q.set('series', mdSeriesMode());
  q.set('profile', '1');
  try {
    const d = await api('credit_prices?' + q.toString());
    if (seq !== mdSeriesSeq) return;
    const matched = (d && Array.isArray(d.models))
      ? d.models.find(r => r && String(r.realm || 'cn') === mdModelRealm(m) && String(r.model) === mdModelBare(m))
      : null;
    const row = matched || ((d && Array.isArray(d.models) && d.models.length === 1) ? d.models[0] : null);
    const st = { state: 'ready', loading: false, error: '', points: (d && d.series) || [], profile: row && row.profile ? row.profile : null };
    mdSeriesCache.set(ck, st);
    mdSeries = Object.assign({ key }, st);
    const curM = mdAll.find(x => mdKeyFromModel(x) === key) || m;
    if (row) curM.px = row;
    if (isCurrent()) mdRenderDetail(curM);
  } catch (e) {
    if (seq !== mdSeriesSeq) return;
    mdSeries = { key, state: 'error', loading: false, points: [], profile: null, error: e.message };
    if (isCurrent()) mdRenderDetail(mdSelectedModel() || m);
  }
}

/* ── 抽屉打开 / 关闭 / 无障碍焦点圈闭 ─────────────────────────────────── */
function mdSetShellInert(on) {
  const shell = document.querySelector('.app-shell');
  if (!shell) return;
  if ('inert' in shell) shell.inert = on;
  if (on) shell.setAttribute('aria-hidden', 'true');
  else shell.removeAttribute('aria-hidden');
}

function mdSyncRowSelection() {
  const tb = $('mdList');
  if (!tb) return;
  const activeDataKey = mdDrawerOpen ? mdDataKey(mdSelKey) : '';
  for (const tr of tb.querySelectorAll('tr.mdv-row[data-key]')) {
    const on = !!activeDataKey && tr.dataset.key === activeDataKey;
    tr.classList.toggle('on', on);
    if (on) tr.setAttribute('aria-current', 'true');
    else tr.removeAttribute('aria-current');
  }
}

function mdSelectKey(key, open) {
  const m = mdAll.find(x => mdKeyFromModel(x) === key);
  if (!m) return;
  mdSelKey = key;
  try { localStorage.setItem(LS_MD_SEL, key); } catch (e) { /* 忽略 */ }
  if (open) mdOpenDetail();
  else mdSyncRowSelection();
}

function mdOpenDetail() {
  const m = mdSelectedModel();
  const veil = $('mdDetail');
  if (!m || !veil) return;
  if (!mdDrawerOpen) mdDrawerReturnFocus = document.activeElement;
  mdDrawerOpen = true;
  veil.hidden = false;
  veil.classList.add('open');
  document.documentElement.classList.add('lock');
  mdSetShellInert(true);
  mdSyncRowSelection();
  mdRenderDetail(m);
  mdLoadSeries(m);
  if (mdDrawerTrap) veil.removeEventListener('keydown', mdDrawerTrap);
  const trapSel = DLG_FOCUS_SEL + ',summary';
  mdDrawerTrap = ev => {
    if (document.querySelector('.confirm-veil, .veil.on, .ctx-pop')) return;
    if (ev.key === 'Escape') {
      ev.preventDefault();
      ev.stopPropagation();
      mdCloseDetail(true);
      return;
    }
    if (ev.key !== 'Tab') return;
    const focusables = Array.from(veil.querySelectorAll(trapSel)).filter(el => {
      const r = el.getBoundingClientRect();
      return r.width > 0 || r.height > 0;
    });
    if (!focusables.length) return;
    const first = focusables[0], last = focusables[focusables.length - 1];
    if (ev.shiftKey && document.activeElement === first) { ev.preventDefault(); last.focus(); }
    else if (!ev.shiftKey && document.activeElement === last) { ev.preventDefault(); first.focus(); }
  };
  veil.addEventListener('keydown', mdDrawerTrap);
  setTimeout(() => { const b = $('mdBack'); if (b && b.focus) b.focus({ preventScroll: true }); }, 0);
}

function mdCloseDetail(restore = true) {
  const veil = $('mdDetail');
  if (veil) {
    if (mdDrawerTrap) veil.removeEventListener('keydown', mdDrawerTrap);
    veil.classList.remove('open');
    veil.hidden = true;
  }
  mdDrawerTrap = null;
  mdDrawerOpen = false;
  const stillLocked = !!document.querySelector('.account-drawer-veil, .confirm-veil, .veil.on');
  const stillInert = !!document.querySelector('.account-drawer-veil, .confirm-veil');
  if (!stillInert) mdSetShellInert(false);
  if (!stillLocked) document.documentElement.classList.remove('lock');
  mdSyncRowSelection();
  if (restore) {
    let target = (mdDrawerReturnFocus && mdDrawerReturnFocus.isConnected && typeof mdDrawerReturnFocus.focus === 'function')
      ? mdDrawerReturnFocus : null;
    if (!target && $('mdList') && mdSelKey) {
      const want = mdDataKey(mdSelKey);
      for (const b of $('mdList').querySelectorAll('button[data-md-open]')) {
        if (b.dataset.mdOpen === want) { target = b; break; }
      }
    }
    if (target && typeof target.focus === 'function') {
      try { target.focus({ preventScroll: true }); } catch (e) { /* 忽略 */ }
    }
  }
  mdDrawerReturnFocus = null;
}

/* ── 交互与事件绑定 ──────────────────────────────────────────────────── */
function mdResetFilterState() {
  mdFilter = { q: '', realm: '', avail: '', cap: '', effort: '', promo: '', sort: 'usage', hideDenied: false };
  try { localStorage.setItem(LS_MD_HIDE_DENIED, '0'); } catch (e) { /* 忽略 */ }
  if ($('mdQ')) $('mdQ').value = '';
  if ($('mdAvail')) $('mdAvail').value = '';
  if ($('mdCap')) $('mdCap').value = '';
  if ($('mdEffort')) $('mdEffort').value = '';
  if ($('mdPromo')) $('mdPromo').value = '';
  if ($('mdSort')) $('mdSort').value = 'usage';
  if ($('mdHideDenied')) $('mdHideDenied').checked = false;
  if ($('mdRealmTabs')) {
    for (const b of $('mdRealmTabs').querySelectorAll('button[data-realm]')) {
      const on = b.dataset.realm === '';
      b.classList.toggle('on', on);
      b.setAttribute('aria-pressed', on ? 'true' : 'false');
    }
  }
}

function mdOnFilterChange() {
  mdRenderList();
}

function mdOnEnter() {
  if (!mdAll.length || Date.now() - mdLoadedAt > 30000) { loadModels(false); return; }
  mdRenderAll();
}

function mdRenderAll() {
  mdRebuildModels();
  mdSyncBase();
  mdRenderStats();
  mdRenderTableHead();
  mdRenderBaseSelect();
  mdRenderBaseNote();
  mdRenderSummary();
  mdRenderList();
  if (mdDrawerOpen) {
    const m = mdSelectedModel();
    if (m) {
      mdRenderDetail(m);
      mdLoadSeries(m);
    } else {
      mdCloseDetail(false);
    }
  }
}

if ($('mdQ')) $('mdQ').oninput = () => {
  clearTimeout(mdSearchTimer);
  mdSearchTimer = setTimeout(() => { mdFilter.q = $('mdQ').value.trim(); mdOnFilterChange(); }, 120);
};
for (const [id, key] of [['mdAvail', 'avail'], ['mdCap', 'cap'], ['mdEffort', 'effort'], ['mdPromo', 'promo'], ['mdSort', 'sort']]) {
  const el = $(id);
  if (!el) continue;
  el.onchange = () => { mdFilter[key] = el.value; mdOnFilterChange(); };
}
if ($('mdHideDenied')) $('mdHideDenied').onchange = () => {
  mdFilter.hideDenied = !!$('mdHideDenied').checked;
  try { localStorage.setItem(LS_MD_HIDE_DENIED, mdFilter.hideDenied ? '1' : '0'); } catch (e) { /* 忽略 */ }
  mdOnFilterChange();
};
if ($('mdBase')) $('mdBase').onchange = () => {
  mdBaseKey = mdFromDataKey($('mdBase').value || '');
  try { localStorage.setItem(LS_MD_BASE, mdBaseKey); } catch (e) { /* 忽略 */ }
  mdSyncBase();
  mdRenderBaseSelect();
  mdRenderBaseNote();
  mdRenderSummary();
  mdRenderList();
  if (mdDrawerOpen) {
    const m = mdSelectedModel();
    if (m) mdRenderDetail(m);
  }
};
if ($('mdBaseMetric')) $('mdBaseMetric').addEventListener('click', ev => {
  const b = ev.target.closest('button[data-basemetric]');
  if (!b) return;
  const next = b.dataset.basemetric;
  if (next !== 'cache' && next !== 'output' && next !== 'input') return;
  mdBaseMetric = next;
  mdMetric = next;
  try { localStorage.setItem(LS_MD_BASE_METRIC, mdBaseMetric); } catch (e) { /* 忽略 */ }
  mdRenderStats();
  mdRenderTableHead();
  mdRenderBaseSelect();
  mdRenderBaseNote();
  mdRenderSummary();
  mdRenderList();
  if (mdDrawerOpen) {
    const m = mdSelectedModel();
    if (m) mdRenderDetail(m);
  }
});
if ($('mdRealmTabs')) $('mdRealmTabs').addEventListener('click', ev => {
  const b = ev.target.closest('button[data-realm]');
  if (!b) return;
  mdFilter.realm = b.dataset.realm || '';
  for (const x of $('mdRealmTabs').querySelectorAll('button[data-realm]')) {
    x.classList.toggle('on', x === b);
    x.setAttribute('aria-pressed', x === b ? 'true' : 'false');
  }
  mdOnFilterChange();
});
if ($('mdReset')) $('mdReset').onclick = () => { mdResetFilterState(); mdOnFilterChange(); };
if ($('btnMdReload')) $('btnMdReload').onclick = () => {
  mdSeriesCache.clear();
  mdSeriesSeq++;
  mdSeries = null;
  loadModels(false);
};
if ($('btnModels')) $('btnModels').onclick = () => {
  mdSeriesCache.clear();
  mdSeriesSeq++;
  mdSeries = null;
  loadModels(true);
};
if ($('mdBack')) $('mdBack').onclick = () => mdCloseDetail(true);
if ($('mdList')) $('mdList').addEventListener('click', ev => {
  const btn = ev.target.closest('[data-md-open]');
  if (btn) {
    mdSelectKey(mdFromDataKey(btn.dataset.mdOpen), true);
    return;
  }
  if (ev.target.closest('a, input, select, textarea')) return;
  const tr = ev.target.closest('tr.mdv-row[data-key]');
  if (tr) mdSelectKey(mdFromDataKey(tr.dataset.key), true);
});
if ($('mdDetail')) $('mdDetail').addEventListener('click', async ev => {
  if (ev.target === $('mdDetail')) { mdCloseDetail(true); return; }
  const copyBtn = ev.target.closest('[data-md-copy]');
  if (copyBtn) {
    const text = copyBtn.dataset.mdCopy || '';
    try {
      await navigator.clipboard.writeText(text);
      toast('已复制模型 ID：' + text, 'ok');
    } catch (e) {
      toast('复制失败，请手动选中复制', 'err');
    }
    return;
  }
  const clearBtn = ev.target.closest('[data-md-clear-avail]');
  if (clearBtn) {
    const key = mdFromDataKey(clearBtn.dataset.mdClearAvail || '');
    const m = mdAll.find(x => mdKeyFromModel(x) === key);
    if (!m) return;
    const mRealm = mdModelRealm(m);
    const mBare = mdModelBare(m);
    const done = setBusy(clearBtn, '重置中…');
    try {
      const res = await api('models/availability/clear', {
        method: 'POST',
        body: JSON.stringify({ realm: mRealm, model: mBare }),
      });
      if (res && res.availability && typeof res.availability === 'object') {
        mdAvailability = res.availability;
      } else {
        delete mdAvailability[mRealm + ':' + mBare];
      }
      const isClearedLock = r => r && r.realm === mRealm && r.model === mBare &&
        (String(r.reason || '').startsWith('11158') || String(r.reason || '').startsWith('11102'));
      mdLocks = mdLocks.filter(r => !isClearedLock(r));
      if (overviewData && Array.isArray(overviewData.model_locks)) {
        overviewData.model_locks = overviewData.model_locks.filter(r => !isClearedLock(r));
      }
      overviewLoadedAt = 0;
      mdRenderStats();
      mdRenderList();
      if (mdDrawerOpen && mdSelKey === key) {
        const curM = mdAll.find(x => mdKeyFromModel(x) === key) || m;
        mdRenderDetail(curM);
        const backBtn = $('mdBack');
        if (backBtn && backBtn.focus) backBtn.focus({ preventScroll: true });
      }
      toast('已重置 ' + mBare + ' 的观测状态，可重新试探调用', 'ok');
    } catch (e) {
      toast('重置状态失败：' + shortErr(e.message), 'err');
    } finally {
      done('重置状态');
    }
    return;
  }
  const cell = ev.target.closest('.mdv-heat-cell');
  if (cell) {
    const m = mdSelectedModel();
    const info = $('mdHourInfo');
    if (m && info) info.innerHTML = mdHeatInfoHtml(m, Number(cell.dataset.dow), Number(cell.dataset.hour));
    return;
  }
  const mb = ev.target.closest('[data-metric]');
  if (mb) {
    mdMetric = mb.dataset.metric || 'cache';
    for (const x of $('mdDetailBody').querySelectorAll('[data-metric]')) {
      const active = x === mb;
      x.classList.toggle('on', active);
      x.setAttribute('aria-pressed', active ? 'true' : 'false');
    }
    const m = mdSelectedModel();
    if (m) mdRenderChart(m);
  }
});
addEventListener('keydown', ev => {
  if (ev.key !== 'Escape' || !mdDrawerOpen) return;
  if (document.querySelector('.confirm-veil, .veil.on, .ctx-pop')) return;
  mdCloseDetail(true);
});

addEventListener('resize', () => {
  clearTimeout(mdChartTimer);
  mdChartTimer = setTimeout(() => {
    if (!mdDrawerOpen) return;
    const m = mdSelectedModel();
    if (m && $('mdChart')) mdRenderChart(m);
  }, 150);
});
if ($('mdRange')) trangeBind('mdRange', () => {
  mdSeriesCache.clear();
  mdSeriesSeq++;
  mdSeries = null;
  loadModels(false);
}, '168');

/* ── 日志（全端三子页签：请求记录 / 服务日志 / 积分历史）─────────────── */
let logCh = 'all';
let logTab = 'req';
try {
  const savedTab = localStorage.getItem('wb2api.logtab.v1');
  if (savedTab === 'req' || savedTab === 'log' || savedTab === 'credit') logTab = savedTab;
} catch (e) {}

function applyLogTab(tab, opts) {
  const prev = logTab;
  if (tab) {
    logTab = tab;
    try { localStorage.setItem('wb2api.logtab.v1', logTab); } catch (e) {}
  }
  document.querySelectorAll('#logTabs button').forEach(b => {
    const on = b.dataset.logtab === logTab;
    b.classList.toggle('on', on);
    b.setAttribute('aria-pressed', on ? 'true' : 'false');
  });
  document.querySelectorAll('#view-logs .log-sec').forEach(sec => {
    sec.hidden = sec.dataset.logsec !== logTab;
  });
  if (opts && opts.fetch && (tab !== prev || opts.force)) loadLogs();
}
if ($('logTabs')) $('logTabs').addEventListener('click', ev => {
  const b = ev.target.closest('button[data-logtab]');
  if (b) applyLogTab(b.dataset.logtab, { fetch: true });
});
applyLogTab();

function syncLogPauseButtons() {
  if ($('btnReqPause')) {
    $('btnReqPause').classList.toggle('on', reqAutoPaused);
    $('btnReqPause').setAttribute('aria-pressed', reqAutoPaused ? 'true' : 'false');
    $('btnReqPause').textContent = reqAutoPaused ? '‖ 已暂停' : '● 实时';
  }
  if ($('btnLogPause')) {
    $('btnLogPause').classList.toggle('on', logAutoPaused);
    $('btnLogPause').setAttribute('aria-pressed', logAutoPaused ? 'true' : 'false');
    $('btnLogPause').textContent = logAutoPaused ? '‖ 已暂停' : '● 实时';
  }
}
function autoUpdatedText(ts) {
  if (!ts) return '—';
  const sec = Math.max(0, Math.floor((Date.now() - ts) / 1000));
  return sec < 60 ? sec + ' 秒前更新' : Math.floor(sec / 60) + ' 分钟前更新';
}
function syncAutoUpdatedNotes() {
  if ($('accUpdated')) $('accUpdated').textContent = autoUpdatedText(overviewLoadedAt);
  if ($('reqUpdated')) $('reqUpdated').textContent = autoUpdatedText(reqUpdatedAt);
  if ($('logUpdated')) $('logUpdated').textContent = autoUpdatedText(logUpdatedAt);
}
setInterval(() => { if (!document.hidden) syncAutoUpdatedNotes(); }, 1000);
document.addEventListener('visibilitychange', () => { if (!document.hidden) syncAutoUpdatedNotes(); });
syncAutoUpdatedNotes();

if ($('btnReqPause')) $('btnReqPause').onclick = () => {
  reqAutoPaused = !reqAutoPaused;
  syncLogPauseButtons();
  if (!reqAutoPaused) loadReqLogs();
};
if ($('btnLogPause')) $('btnLogPause').onclick = () => {
  logAutoPaused = !logAutoPaused;
  syncLogPauseButtons();
  if (!logAutoPaused) loadServiceLogs();
};
syncLogPauseButtons();

$('logChips').addEventListener('click', ev => {
  const b = ev.target.closest('button[data-ch]');
  if (!b) return;
  logCh = b.dataset.ch;
  document.querySelectorAll('#logChips .chip').forEach(c => { const on = c === b; c.classList.toggle('on', on); c.setAttribute('aria-pressed', on ? 'true' : 'false'); });
  loadServiceLogs();
});
let logQTimer = null;
if ($('logQ')) $('logQ').oninput = () => {
  clearTimeout(logQTimer);
  logQTimer = setTimeout(() => loadServiceLogs(), 250);
};
if ($('logLevel')) $('logLevel').onchange = () => loadServiceLogs();

function hasTextSelection() {
  try {
    return typeof window !== 'undefined' && window.getSelection && String(window.getSelection()).trim().length > 0;
  } catch (e) { return false; }
}

async function loadServiceLogs(opts) {
  const box = $('logBox');
  if (!box) return;
  if (opts && opts.quiet && (logAutoPaused || hasTextSelection())) return;
  const seq = ++logFetchSeq;
  const atEnd = box.scrollTop + box.clientHeight >= box.scrollHeight - 24;
  const q = new URLSearchParams();
  if (logCh && logCh !== 'all') q.set('ch', logCh);
  const kw = ($('logQ') && $('logQ').value || '').trim();
  const lvl = ($('logLevel') && $('logLevel').value) || '';
  if (kw) q.set('q', kw);
  if (lvl) q.set('level', lvl);
  const d = await api('logs' + (q.toString() ? '?' + q.toString() : ''));
  if (seq !== logFetchSeq) return;
  logUpdatedAt = Date.now();
  const entries = d.entries || [];
  box.innerHTML = entries.length
    ? entries.map(e => {
      const lvlCls = /error|failed|失败|错误|panic|fatal/i.test(e.text) ? ' e' : /warn|冷却|熔断|限流|429|timeout|超时/i.test(e.text) ? ' w' : '';
      const t = e.ts ? fmtStampShort(e.ts) : '';
      const ch = logCh === 'all' ? '<i class="lch c-' + esc(e.ch) + '">' + ({ task: '任务', chat: '对话', sys: '系统' }[e.ch] || esc(e.ch)) + '</i>' : '';
      return '<span class="ln' + lvlCls + '">' + ch +
        '<time>' + esc(t) + '</time><span class="lmsg">' + esc(e.text) + '</span></span>';
    }).join('')
    : '<span class="muted">' + (kw || lvl ? '无匹配日志' : '暂无日志') + '</span>';
  if (logPin && atEnd) box.scrollTop = box.scrollHeight;
  const counts = d.counts || {};
  const totalLines = (counts.task || 0) + (counts.chat || 0) + (counts.sys || 0);
  const chLabels = { all: '全部', task: '任务', chat: '对话', sys: '系统' };
  document.querySelectorAll('#logChips .chip[data-ch]').forEach(c => {
    const k = c.dataset.ch;
    const cnt = k === 'all' ? totalLines : (counts[k] || 0);
    c.textContent = (chLabels[k] || k) + (cnt > 0 ? ' ' + cnt : '');
  });
  if ($('logTabCntLog')) $('logTabCntLog').textContent = totalLines ? ' ' + totalLines : '';
  $('logNote').textContent = logCh === 'all'
    ? '任务 ' + (counts.task || 0) + ' · 对话 ' + (counts.chat || 0) + ' · 系统 ' + (counts.sys || 0) + (kw || lvl ? '（命中 ' + entries.length + '）' : '')
    : (chLabels[logCh] || logCh) + ' ' + entries.length + ' 行';
}

function reqLimitValue() {
  const n = Number($('reqLimit') && $('reqLimit').value);
  return n === 50 || n === 100 || n === 200 ? n : 50;
}

async function warmReqKeys() {
  if (reqKeysAt && Date.now() - reqKeysAt < 60000) return;
  try {
    const res = await api('keys');
    if (res && Array.isArray(res.keys)) {
      reqKeysCache = res.keys;
      reqKeysAt = Date.now();
    }
  } catch (e) { /* 密钥列表非关键路径 */ }
}

async function loadReqLogs(opts) {
  if (opts && opts.quiet) {
    if (reqAutoPaused || reqOffset > 0 || reqExpandedIds.size > 0 || hasTextSelection()) {
      const noteEl = $('reqNote');
      if (noteEl && noteEl.dataset && noteEl.dataset.base) {
        noteEl.textContent = noteEl.dataset.base + ' · 自动刷新已暂停';
      }
      return;
    }
  }
  const seq = ++reqFetchSeq;
  const limit = reqLimitValue();
  const rq = trangeQuery('reqRange', false);
  rq.set('limit', String(limit));
  rq.set('offset', String(reqOffset));
  if (reqFilter.q) rq.set('q', reqFilter.q);
  if (reqFilter.key) rq.set('key', reqFilter.key);
  if (reqFilter.outcome) rq.set('outcome', reqFilter.outcome);
  if (reqFilter.realm) rq.set('realm', reqFilter.realm);
  if (reqFilter.mismatchOnly) rq.set('model_mismatch', '1');
  const [metrics, requestRows] = await Promise.all([
    api('request_metrics').catch(() => ({})),
    api('request_logs?' + rq.toString()).catch(() => ({ entries: [], total: 0, limit, offset: reqOffset })),
    warmReqKeys(),
  ]);
  if (seq !== reqFetchSeq) return;
  reqUpdatedAt = Date.now();
  const archiveOn = !!(metrics && metrics.archive && metrics.archive.enabled);
  reqArchiveOn = archiveOn;
  if (archiveOn) {
    reqTotal = Number(requestRows.total != null ? requestRows.total : (requestRows.entries || []).length);
    if (reqTotal > 0 && reqOffset >= reqTotal && !(opts && opts._clamped)) {
      reqOffset = Math.max(0, (Math.ceil(reqTotal / limit) - 1) * limit);
      return loadReqLogs(Object.assign({}, opts, { _clamped: true }));
    }
    renderRequestMetrics(metrics, requestRows.entries || []);
  } else {
    // 归档关闭时只能回落到内存 recent；这里仍要按当前时间范围过滤，不能把
    // 已选窗口外的记录混进来（否则分页总数和表格都会与筛选器不一致）。
    const rangeQ = trangeQuery('reqRange', false);
    const rangeFrom = Number(rangeQ.get('from') || 0) * 1000;
    const rangeTo = Number(rangeQ.get('to') || 0) * 1000;
    const allRecent = (metrics.recent || []).filter(e => {
      if (!reqMatch(e)) return false;
      const t = parseAPITime(e && e.time);
      if (rangeFrom && (!t || t < rangeFrom)) return false;
      if (rangeTo && (!t || t > rangeTo)) return false;
      return true;
    });
    reqTotal = allRecent.length;
    if (reqTotal > 0 && reqOffset >= reqTotal && !(opts && opts._clamped)) {
      reqOffset = Math.max(0, (Math.ceil(reqTotal / limit) - 1) * limit);
      return loadReqLogs(Object.assign({}, opts, { _clamped: true }));
    }
    renderRequestMetrics(metrics, allRecent.slice(reqOffset, reqOffset + limit));
  }
}

async function loadLogs(opts) {
  const quiet = !!(opts && opts.quiet);
  if (quiet && logsInFlight) return;
  logsInFlight = true;
  try {
    if (logTab === 'req') await loadReqLogs({ quiet });
    else if (logTab === 'log') await loadServiceLogs({ quiet });
    else if (logTab === 'credit') await loadCreditHistory({ quiet });
  } catch (e) { /* 概览已提示 */ } finally {
    logsInFlight = false;
  }
  applyLogTab();
}

function renderRequestMetrics(m, entries) {
  m = m || {};
  const a = m.archive || {};
  // 指标是**本次进程启动以来**的内存计数，而下面的请求记录读自 JSONL 归档
  // （含重启前的历史）。不写清楚的话，"已完成 0" 与几十行记录并排出现，
  // 看起来像统计坏了。
  $('reqSummary').textContent =
    '本次启动以来 · 已完成 ' + fmtTok(m.completed) +
    ' · 成功 ' + (m.success_rate == null ? '—' : Number(m.success_rate).toFixed(1) + '%') +
    ' · HTTP ' + (m.http_success_rate == null ? '—' : Number(m.http_success_rate).toFixed(1) + '%') +
    ' · 平均 ' + fmtMs(m.avg_duration_ms) +
    ' · 进行中 ' + fmtInt(m.in_flight || 0);
  const baseNote = a.enabled
    ? 'JSONL 归档 ' + fmtBytes(a.bytes) + (a.dropped_writes ? ' · 丢弃 ' + fmtInt(a.dropped_writes) + ' 条' : '') +
      (a.last_error ? ' · 错误：' + a.last_error : '')
    : '仅内存指标，JSONL 归档已关闭';
  if ($('reqNote')) {
    $('reqNote').dataset.base = baseNote;
    $('reqNote').textContent = baseNote;
  }
  if ($('logTabCntReq')) {
    $('logTabCntReq').textContent = reqTotal > 0 ? ' ' + fmtTok(reqTotal) : '';
  }

  reqEntries = entries || [];
  renderRequestTable();
}

/* ── 积分历史（每次真实查到余额与上次比对，变动即留痕）─────────────────
   纯格式化函数集中在此，便于前端测试按切片断言；变动列 +N / −N（U+2212，
   与请求记录一致），余额用千分位。 */
function creditNum(n) {
  return Number(n || 0).toLocaleString('zh-CN');
}
function creditDeltaText(delta) {
  const d = Number(delta || 0);
  if (d > 0) return '+' + creditNum(d);
  if (d < 0) return '−' + creditNum(-d);
  return '0';
}
function creditTimeText(e) {
  if (!e || !e.time) return '—';
  const d = new Date(e.time);
  // 正常链路 time 由 Go 的 time.Time 序列化，恒为 RFC3339；这里挡的是手工改文件/
  // 将来换格式等脏数据——toLocaleTimeString 遇到非法日期不抛异常，只会渲染出
  // "Invalid Date" 这种没意义的字样。
  return isNaN(d.getTime()) ? '—' : fmtStampShort(e.time);
}
function creditAccountText(e) {
  e = e || {};
  return e.account ? String(e.account) : (e.uid || '—');
}
function creditBalanceText(e) {
  return creditNum(e && e.after);
}
function creditDescText(e) {
  return '余额 ' + creditNum(e && e.before) + ' → ' + creditNum(e && e.after);
}
function creditEntryText(e) {
  return creditTimeText(e) + ' | ' + creditAccountText(e) + ' | ' + creditDeltaText(e && e.delta) +
    ' | ' + creditBalanceText(e) + ' | ' + creditDescText(e);
}
function creditHistoryNote(entries) {
  entries = entries || [];
  if (!entries.length) return '暂无积分变动记录';
  let net = 0;
  for (const e of entries) net += Number(e && e.delta || 0);
  return entries.length + ' 条 · 净 ' + (net > 0 ? '+' : net < 0 ? '−' : '') + creditNum(Math.abs(net));
}
function renderCreditHistory(d) {
  const body = $('creditBody'), note = $('creditNote');
  if (!body) return;
  if (!d) {
    if (note) note.textContent = '积分历史不可用';
    body.innerHTML = '<tr><td colspan="5"><div class="empty inline">积分历史不可用</div></td></tr>';
    if ($('creditPager')) $('creditPager').innerHTML = '';
    return;
  }
  const entries = d.entries || [];
  const total = Number(d.total != null ? d.total : entries.length);
  const limit = Number(d.limit || (typeof creditLimitValue === 'function' ? creditLimitValue() : 50));
  const offset = Number(d.offset || 0);
  if (note) {
    note.textContent = entries.length && total > entries.length
      ? creditHistoryNote(entries) + '（共 ' + total + ' 条）'
      : creditHistoryNote(entries);
  }
  if ($('logTabCntCredit')) $('logTabCntCredit').textContent = total > 0 ? ' ' + total : '';
  body.innerHTML = entries.length
    ? entries.map(e => {
      const delta = Number(e && e.delta || 0);
      const dCls = delta > 0 ? ' txt-ok' : (delta < 0 ? ' txt-warn' : '');
      const acctBase = esc(creditAccountText(e));
      const acctHtml = typeof remarkName === 'function' ? remarkName(e && e.uid, acctBase) : acctBase;
      const uidSub = e && e.account && e.uid ? '<div class="note">' + esc(String(e.uid).slice(0, 8)) + '</div>' : '';
      return '<tr>' +
        '<td>' + esc(creditTimeText(e)) + '</td>' +
        '<td>' + acctHtml + uidSub + '</td>' +
        '<td class="num' + dCls + '">' + esc(creditDeltaText(e && e.delta)) + '</td>' +
        '<td class="num">' + esc(creditBalanceText(e)) + '</td>' +
        '<td>' + esc(creditDescText(e)) + '</td>' +
        '</tr>';
    }).join('')
    : '<tr><td colspan="5"><div class="empty inline">暂无积分变动记录</div></td></tr>';
  if ($('creditPager') && typeof pagerHtml === 'function') {
    $('creditPager').innerHTML = pagerHtml({
      total,
      page: Math.floor(offset / limit) + 1,
      pageSize: limit,
      unit: '条流水',
      attr: 'data-credit-page',
    });
  }
}
function creditLimitValue() {
  const el = $('creditLimit');
  const n = el ? Number(el.value) : 50;
  return n === 50 || n === 100 || n === 200 || n === 300 || n === 1000 ? n : 50;
}
async function loadCreditHistory(opts) {
  if (opts && opts.quiet && (creditOffset > 0 || hasTextSelection())) return;
  const seq = ++creditFetchSeq;
  const limit = creditLimitValue();
  const q = new URLSearchParams();
  q.set('limit', String(limit));
  q.set('offset', String(creditOffset));
  const kw = ($('creditQ') && $('creditQ').value || '').trim();
  const dir = ($('creditDir') && $('creditDir').value) || '';
  if (kw) q.set('q', kw);
  if (dir) q.set('dir', dir);
  let d = null;
  try { d = await api('credit_history?' + q.toString()); } catch (e) { d = null; }
  if (seq !== creditFetchSeq) return;
  if (d && d.total != null) {
    creditTotal = Number(d.total) || 0;
    if (creditTotal > 0 && creditOffset >= creditTotal && !(opts && opts._clamped)) {
      creditOffset = Math.max(0, (Math.ceil(creditTotal / limit) - 1) * limit);
      return loadCreditHistory(Object.assign({}, opts, { _clamped: true }));
    }
  }
  renderCreditHistory(d);
}

/* reqMatch 请求记录筛选：q 对 IP/UA/模型/账号/请求 ID 做空格分词的 AND 包含匹配，
   outcome 精确匹配。两者都在已拉取的条目上做（最多 1000 条），不发新请求。 */
function reqMatch(e, f) {
  f = f || reqFilter;
  if (f.outcome && String(e && e.outcome || '') !== f.outcome) return false;
  if (f.realm && String(e && e.realm || '').toLowerCase() !== String(f.realm).toLowerCase()) return false;
  if (f.key) {
    const k = String(e && (e.key_id || e.key_name) || '');
    if (k !== f.key) return false;
  }
  if (f.mismatchOnly && !modelMismatch(e)) return false;
  if (f.q) {
    const text = [e && e.client_ip, e && e.user_agent, e && e.model, e && e.upstream_model, e && e.account, e && e.key_name, e && e.key_id, e && e.request_id, e && e.err_kind]
      .filter(Boolean).join(' ').toLowerCase();
    for (const kw of f.q.toLowerCase().split(/\s+/).filter(Boolean)) {
      if (!text.includes(kw)) return false;
    }
  }
  return true;
}

function reqOutcomeTag(e) {
  const outcome = String(e && e.outcome || '');
  const label = { success: '成功', http_error: 'HTTP 错误', stream_error: '流错误', interrupted: '中断' }[outcome] || outcome || '—';
  const cls = outcome === 'success' ? 'ok'
    : outcome === 'interrupted' ? 'warn'
    : outcome ? 'bad' : 'mute';
  return '<span class="tag ' + cls + '">' + esc(String(e && e.status || '—') + ' ' + label) + '</span>';
}

function reqTokenCell(e) {
  const total = Number(e && e.total_tokens || 0) ||
    (Number(e && e.prompt_tokens || 0) + Number(e && e.completion_tokens || 0));
  return total ? fmtTok(total) : '—';
}

function reqCreditCell(e) {
  if (!e || !e.credit_known) return '<span class="muted">—</span>';
  const v = Number(e.credit);
  return Number.isFinite(v) ? trimFixed(v.toFixed(2)) : '<span class="muted">—</span>';
}

function syncReqKeySelect() {
  const sel = $('reqKey');
  if (!sel) return;
  const seen = new Map();
  for (const k of reqKeysCache) {
    if (!k || !k.id) continue;
    seen.set(k.id, k.name || k.id);
  }
  for (const e of reqEntries) {
    const kid = e && (e.key_id || e.key_name);
    if (!kid) continue;
    if (!seen.has(kid)) seen.set(kid, e.key_name || e.key_id);
  }
  const cur = reqFilter.key || '';
  const opts = ['<option value="">全部密钥</option>'];
  for (const [k, label] of seen.entries()) {
    opts.push('<option value="' + esc(k) + '"' + (k === cur ? ' selected' : '') + '>' + esc(label) + '</option>');
  }
  if (cur && !seen.has(cur)) {
    opts.push('<option value="' + esc(cur) + '" selected>' + esc(cur) + '</option>');
  }
  sel.innerHTML = opts.join('');
}

function reqRowKey(e, idx) {
  if (e && e.request_id) return String(e.request_id);
  return String((e && e.time) || '') + '#' + idx;
}

function reqDetailRowHtml(e) {
  const pt = Number(e && e.prompt_tokens || 0);
  const ct = Number(e && e.completion_tokens || 0);
  const ch = Number(e && e.cache_hit_tokens || 0);
  const cm = Number(e && e.cache_miss_tokens || 0);
  const cRate = cacheRateText(ch, cm);
  const flags = [
    e && e.fallback ? '跨域回退' : '',
    e && e.degraded ? '降级提示词' : '',
    e && e.sys_as_user ? 'system→user 搬移' : '',
    e && e.stream ? '流式 SSE' : '非流式',
  ].filter(Boolean).join(' · ');
  const kv = (k, v) => '<div class="req-kv"><div class="k">' + esc(k) + '</div><div class="v">' + esc(v || '—') + '</div></div>';
  return '<tr class="req-detail-row"><td colspan="10">' +
    '<div class="req-detail-top">' +
      reqOutcomeTag(e) +
      '<span class="mono-sm">Request ID: ' + esc((e && e.request_id) || '—') + '</span>' +
      (e && e.request_id ? '<button type="button" class="xs" data-copy-rid="' + esc(e.request_id) + '">复制 ID</button>' : '') +
      '<span class="note">' + esc((e && e.time) || '') + '</span>' +
    '</div>' +
    '<div class="req-detail-grid">' +
      kv('域 / 路由', ((e && e.realm) || '—') + ' · ' + ((e && e.path) || '—')) +
      kv('HTTP 状态 / 错误类型', String((e && e.status) || '—') + ' · ' + ((e && e.err_kind) || '无')) +
      kv('重试 / TTFB / 总耗时', String((e && e.attempts) || 1) + ' 次 · ' + fmtMs(e && e.ttfb_ms) + ' / ' + fmtMs(e && e.duration_ms)) +
      kv('请求模型 → 实际模型', ((e && e.model) || '—') + ' → ' + ((e && e.upstream_model) || '未标注')) +
      kv('Token 与缓存', 'P ' + fmtTok(pt) + ' / C ' + fmtTok(ct) + ' · 缓存 ' + fmtTok(ch) + '/' + fmtTok(cm) + ' (' + cRate + ')') +
      kv('路由策略标记', flags) +
      kv('账号 / API 密钥', ((e && e.account) || '—') + ' · ' + ((e && (e.key_name || e.key_id)) || '—')) +
      kv('来源 IP', (e && e.client_ip) || '—') +
      kv('User-Agent', (e && e.user_agent) || '—') +
    '</div>' +
    '</td></tr>';
}

/* renderRequestTable 渲染请求记录表。来源列是这一版的重点：IP 用等宽字体方便扫，
   UA 单行截断（点击任意行展开完整取证详情，不再依赖会被 controls.js 清掉的 tr title）。 */
function renderRequestTable() {
  syncReqKeySelect();
  const list = reqEntries;
  const tb = $('reqBody');
  if (!tb) return;
  const wrap = tb.closest ? tb.closest('.req-wrap') : null;
  const prevTop = wrap ? (wrap.scrollTop || 0) : 0;
  tb.innerHTML = list.map((e, idx) => {
    const rKey = reqRowKey(e, idx);
    const open = reqExpandedIds.has(rKey);
    const when = e && e.time ? fmtStampShort(e.time) : '—';
    const ip = e && e.client_ip ? e.client_ip : '';
    const ua = e && e.user_agent ? e.user_agent : '';
    const rid = e && e.request_id ? e.request_id : '';
    const diff = modelMismatch(e);
    const up = diff
      ? '<div class="note ' + (/economy/i.test(e.upstream_model) ? 'up-eco' : '') + '">实际 ' + esc(e.upstream_model) + '</div>'
      : '';
    const keyLine = e && (e.key_name || e.key_id)
      ? '<div class="note">密钥 ' + esc(e.key_name || e.key_id) + '</div>'
      : '';
    return '<tr class="req-row' + (open ? ' open' : '') + '" data-req-key="' + esc(rKey) + '">' +
      '<td class="num">' + esc(when) + '</td>' +
      '<td>' + reqOutcomeTag(e) + '</td>' +
      '<td>' + (e && e.model
        ? '<span class="clip" title="' + esc(e.model) + '">' + esc(e.model) + '</span>'
        : '<span class="muted">—</span>') + up + '</td>' +
      '<td>' + esc(e && e.account || '—') + keyLine + '</td>' +
      '<td>' + (ip ? '<span class="clip ip" title="' + esc(ip) + '">' + esc(ip) + '</span>' : '<span class="muted">—</span>') + '</td>' +
      '<td>' + (ua ? '<span class="clip" title="' + esc(ua) + '">' + esc(ua) + '</span>' : '<span class="muted">—</span>') + '</td>' +
      '<td class="num">' + fmtMs(e && e.duration_ms) + '</td>' +
      '<td class="num">' + reqTokenCell(e) + '</td>' +
      '<td class="num">' + reqCreditCell(e) + '</td>' +
      '<td>' + (rid ? '<span class="clip rid" title="' + esc(rid) + '">' + esc(rid) + '</span>' : '<span class="muted">—</span>') + '</td>' +
      '</tr>' + (open ? reqDetailRowHtml(e) : '');
  }).join('') || '<tr><td colspan="10"><div class="empty inline">' +
      ((reqFilter.q || reqFilter.outcome || reqFilter.key || reqFilter.realm || reqFilter.mismatchOnly)
        ? '没有符合当前筛选条件的请求记录' : '暂无请求记录') + '</div></td></tr>';
  if (wrap) wrap.scrollTop = prevTop;

  const diffCount = list.filter(modelMismatch).length;
  if ($('reqMismatchCount')) $('reqMismatchCount').textContent = diffCount ? diffCount + ' 条' : '';
  const hasSource = list.some(e => e && (e.client_ip || e.user_agent));
  const limit = reqLimitValue();
  const shown = list.length;
  $('reqCount').textContent = !reqTotal && !shown ? '0 条'
    : '命中 ' + fmtInt(reqTotal || shown) + ' 条 · 本页 ' + shown + ' 条' + (hasSource || !shown ? '' : ' · 来源未记录');
  $('reqCount').className = (!hasSource && shown > 0) ? 'note src-off' : 'note';
  if ($('reqPager') && typeof pagerHtml === 'function') {
    $('reqPager').innerHTML = pagerHtml({
      total: reqTotal,
      page: Math.floor(reqOffset / limit) + 1,
      pageSize: limit,
      unit: '条匹配',
      attr: 'data-req-page',
    });
  }
  const more = $('btnReqMore');
  if (more) more.hidden = true;
}

/* 请求记录筛选控件：全部走服务端筛选与分页，确保高流量下能翻出归档旧记录。 */
let reqQTimer = null;
function reloadReqFromStart() { reqOffset = 0; reqExpandedIds.clear(); loadReqLogs(); }
if ($('reqQ')) $('reqQ').oninput = () => {
  clearTimeout(reqQTimer);
  reqQTimer = setTimeout(() => { reqFilter.q = $('reqQ').value.trim(); reloadReqFromStart(); }, 300);
};
if ($('reqOutcome')) $('reqOutcome').onchange = () => {
  reqFilter.outcome = $('reqOutcome').value;
  reloadReqFromStart();
};
if ($('reqRealm')) $('reqRealm').onchange = () => {
  reqFilter.realm = $('reqRealm').value;
  reloadReqFromStart();
};
if ($('reqKey')) $('reqKey').onchange = () => {
  reqFilter.key = $('reqKey').value;
  reloadReqFromStart();
};
if ($('reqMismatch')) $('reqMismatch').onchange = () => {
  reqFilter.mismatchOnly = $('reqMismatch').checked;
  reloadReqFromStart();
};
if ($('reqLimit')) $('reqLimit').onchange = reloadReqFromStart;
if ($('btnReqReload')) $('btnReqReload').onclick = () => loadReqLogs();
if ($('reqRange')) trangeBind('reqRange', reloadReqFromStart, '0');
if ($('reqPager')) $('reqPager').addEventListener('click', ev => {
  const b = ev.target.closest('[data-req-page]');
  if (!b || b.disabled) return;
  const p = Math.max(1, Number(b.getAttribute('data-req-page')) || 1);
  reqOffset = (p - 1) * reqLimitValue();
  reqExpandedIds.clear();
  loadReqLogs();
});
if ($('reqBody')) $('reqBody').addEventListener('click', ev => {
  const copyBtn = ev.target.closest('[data-copy-rid]');
  if (copyBtn) {
    ev.stopPropagation();
    const rid = copyBtn.getAttribute('data-copy-rid') || '';
    if (rid && navigator.clipboard && navigator.clipboard.writeText) {
      navigator.clipboard.writeText(rid).then(() => toast('已复制 Request ID', 'ok')).catch(() => toast(rid, ''));
    } else if (rid) toast(rid, '');
    return;
  }
  if (hasTextSelection()) return;
  const row = ev.target.closest('tr.req-row[data-req-key]');
  if (!row) return;
  const k = row.getAttribute('data-req-key');
  if (!k) return;
  if (reqExpandedIds.has(k)) reqExpandedIds.delete(k);
  else reqExpandedIds.add(k);
  if (reqExpandedIds.size === 0 && reqOffset === 0 && !reqAutoPaused) {
    const noteEl = $('reqNote');
    if (noteEl && noteEl.dataset && noteEl.dataset.base) noteEl.textContent = noteEl.dataset.base;
  }
  renderRequestTable();
});

let creditQTimer = null;
function reloadCreditFromStart() { creditOffset = 0; loadCreditHistory(); }
if ($('creditQ')) $('creditQ').oninput = () => {
  clearTimeout(creditQTimer);
  creditQTimer = setTimeout(reloadCreditFromStart, 300);
};
if ($('creditDir')) $('creditDir').onchange = reloadCreditFromStart;
if ($('creditLimit')) $('creditLimit').onchange = reloadCreditFromStart;
if ($('btnCreditReload')) $('btnCreditReload').onclick = () => loadCreditHistory();
if ($('creditPager')) $('creditPager').addEventListener('click', ev => {
  const b = ev.target.closest('[data-credit-page]');
  if (!b || b.disabled) return;
  const p = Math.max(1, Number(b.getAttribute('data-credit-page')) || 1);
  creditOffset = (p - 1) * creditLimitValue();
  loadCreditHistory();
});

function requestLogText(e) {
  const when = e && e.time ? fmtStampShort(e.time) : '—';
  const outcomeLabel = { success: '成功', http_error: 'HTTP 错误', stream_error: '流错误', interrupted: '中断' };
  const token = Number(e && e.total_tokens || 0) ||
    (Number(e && e.prompt_tokens || 0) + Number(e && e.completion_tokens || 0));
  let credit = 'credit —';
  if (e && e.credit_known) {
    const value = Number(e.credit);
    if (Number.isFinite(value)) credit = String(Number(value.toFixed(2))) + ' credit';
  }
  return [
    when,
    String(e && e.status || '—') + ' ' + (outcomeLabel[e && e.outcome] || (e && e.outcome) || '—'),
    e && e.model || '—',
    e && e.account || '—',
    e && e.client_ip || '—',
    e && e.user_agent || '—',
    fmtMs(e && e.duration_ms),
    fmtTok(token) + ' tok',
    credit,
    cacheRateText(e && e.cache_hit_tokens, e && e.cache_miss_tokens) === '—' ? '' : '命中 ' + cacheRateText(e && e.cache_hit_tokens, e && e.cache_miss_tokens),
    // 服务域 / 密钥 / 跨域回退：只有归档里存在该字段时才追加（旧归档与既有断言输出不变）。
    e && e.realm ? '域 ' + e.realm : '',
    e && (e.key_name || e.key_id) ? '密钥 ' + (e.key_name || e.key_id) : '',
    e && e.fallback ? '跨域回退' : '',
    modelMismatch(e) ? '实际 ' + e.upstream_model : '',
    e && e.request_id || '—',
  ].filter(Boolean).join(' | ');
}

/* sameModel 与 Go internal/modelid.Normalize 同规则：realm 前缀、大小写、
   '.'/'_'、连续 '-'、结尾 checkpoint 后缀都不算换模型；economy 仍算不同。 */
function sameModel(a, b) {
  const norm = s => {
    s = String(s || '').trim().toLowerCase();
    for (const p of ['cn:', 'cn/', 'global:', 'global/']) {
      if (s.startsWith(p)) { s = s.slice(p.length); break; }
    }
    return s.replace(/[._]/g, '-').replace(/-+/g, '-').replace(/-\d{4,}$/, '').replace(/^-+|-+$/g, '');
  };
  return norm(a) === norm(b);
}

function modelMismatch(e) {
  return !!(e && e.model && e.upstream_model && !sameModel(e.model, e.upstream_model));
}

/* 缓存命中率纯文本（issue #92）：requestLogText 与积分表/kpi 卡共用。
   自包含（不依赖 trimFixed）：前端纯函数切片测试只截取本段。 */
function cacheRateText(hit, miss) {
  const h = Number(hit || 0), m = Number(miss || 0), total = h + m;
  if (!total) return '—';
  return String(Math.round(h / total * 1000) / 10) + '%';
}

function fmtBytes(bytes) {
  const n = Number(bytes || 0);
  if (n < 1024) return n + ' B';
  if (n < 1024 * 1024) return (n / 1024).toFixed(1) + ' KB';
  return (n / 1024 / 1024).toFixed(1) + ' MB';
}
$('btnLogPin').onclick = () => {
  logPin = !logPin;
  $('btnLogPin').textContent = '自动滚动：' + (logPin ? '开' : '关');
};

/* ── 配置 ─────────────────────────────────────────────────────────── */
const CFG_MAP = {
  strategy_domestic: ['pool', 'strategy', 'domestic'],
  strategy_international: ['pool', 'strategy', 'international'],
  domestic_account_order: ['pool', 'account_order', 'domestic'],
  international_account_order: ['pool', 'account_order', 'international'],
  listen: ['listen'],
  package_detail_limit: ['panel', 'package_detail_limit'],
  checkin_hours: ['schedule', 'checkin_hours'], checkin_enabled: ['schedule', 'checkin_enabled'], growth_hours: ['schedule', 'growth_hours'], growth_enabled: ['schedule', 'growth_enabled'],
  travel_hours: ['schedule', 'travel_hours'], travel_enabled: ['schedule', 'travel_enabled'],
  activity_hours: ['schedule', 'activity_hours'], activity_enabled: ['schedule', 'activity_enabled'],
  keepalive_hours: ['schedule', 'keepalive_hours'], keepalive_enabled: ['schedule', 'keepalive_enabled'],
  keepalive_renew_before: ['schedule', 'keepalive_renew_before'],
  balance_refresh_enabled: ['schedule', 'balance_refresh_enabled'], balance_refresh_minutes: ['schedule', 'balance_refresh_minutes'],
  task_sweep_enabled: ['schedule', 'task_sweep_enabled'], task_sweep_minutes: ['schedule', 'task_sweep_minutes'],
  quiet_hours: ['schedule', 'quiet_hours'],
  include_disabled_in_tasks: ['schedule', 'include_disabled_in_tasks'],
  max_in_flight: ['pool', 'max_in_flight'], max_in_flight_global: ['pool', 'max_in_flight_global'],
  batch_concurrency: ['pool', 'batch_concurrency'],
  batch_delay_min_ms: ['pool', 'batch_delay_min_ms'],
  batch_delay_max_ms: ['pool', 'batch_delay_max_ms'],
  breaker_threshold: ['pool', 'breaker_threshold'],
  degrade_threshold: ['pool', 'degrade_threshold'], degrade_cooldown: ['pool', 'degrade_cooldown'],
  degrade_cooldown_max: ['pool', 'degrade_cooldown_max'],
  cost_explore_interval: ['pool', 'cost_explore_interval'],
  credit_floor: ['pool', 'credit_floor'],
  prefer_expiring: ['pool', 'prefer_expiring'], expiring_soon: ['pool', 'expiring_soon'],
  cross_domain_fallback: ['pool', 'cross_domain_fallback'],
  cross_domain_model_fallback: ['pool', 'cross_domain_model_fallback'],
  soft_rate: ['cooldown', 'soft_rate'], soft_rate_max: ['cooldown', 'soft_rate_max'],
  batch_dead_threshold: ['pool', 'batch_dead_threshold'],
  batch_dead_window: ['pool', 'batch_dead_window'],
  breaker_cooldown: ['pool', 'breaker_cooldown'], breaker_cooldown_max: ['pool', 'breaker_cooldown_max'],
  idle_weight_per_hour: ['pool', 'idle_weight_per_hour'], idle_weight_max: ['pool', 'idle_weight_max'],
  ttl: ['session_sticky', 'ttl'],
  timeout_seconds: ['upstream', 'timeout_seconds'], header_timeout_seconds: ['upstream', 'header_timeout_seconds'],
  idle_timeout_seconds: ['upstream', 'idle_timeout_seconds'], user_agent: ['upstream', 'user_agent'],
  client_version: ['upstream', 'client_version'], cli_version: ['upstream', 'cli_version'],
  identity_mode: ['upstream', 'identity_mode'],
  legacy_catalog_probe: ['upstream', 'legacy_catalog_probe'],
  jitter_minutes: ['schedule', 'jitter_minutes'],
  prompt_mode: ['prompt', 'mode'], prompt_file: ['prompt', 'file'],
  sanitize_blacklist_fingerprints: ['features', 'sanitize_blacklist_fingerprints'],
  system_as_user_fallback: ['features', 'system_as_user_fallback'],
  session_sticky_enabled: ['session_sticky', 'enabled'],
  request_client_info: ['logging', 'request_client_info'],
  id_style: ['models', 'id_style'], realm_name_prefix: ['models', 'realm_name_prefix'],
};
/* 「覆盖型」文本字段：空串本身是有意义的取值（= 回落到内置默认），必须照发。
 *
 * 其余文本字段保持「空 = 不下发」的既有语义——那是防误清空的保护，不是 bug：
 * 表单里某个框没填，通常意味着"没改"，把它当成"请清空"会静默抹掉配置。
 *
 * 但覆盖型字段正好相反：清空 = 明确要求回到默认。漏发它们会让面板显示"已保存"
 * 而值其实没变（issue #102 附带发现 2：user_agent 清空后 config.json 里仍是旧值）。
 *
 * 刻意不含 api_key：清空它 = 关闭整个鉴权，误触代价是网关变成无鉴权公开服务。
 * 该字段（以及提示文案"留空 = 不鉴权"与现状不符的问题）单独处理。
 */
const CLEARABLE_CFG = new Set(['user_agent', 'client_version', 'cli_version', 'prompt_file', 'quiet_hours']);
// HOUR_LIST_CFG 显式列出「整点小时数组」字段；不能用 endsWith('_hours') 泛匹配，
// 否则 quiet_hours（字符串区间，如 "00:00-08:00"）在非空时会被误拆成 [NaN] 导致保存失败。
const HOUR_LIST_CFG = new Set(['checkin_hours', 'growth_hours', 'travel_hours', 'activity_hours', 'keepalive_hours', 'blackcat_hours']);

function dig(obj, path) { return path.reduce((o, k) => (o == null ? undefined : o[k]), obj); }
function put(obj, path, val) {
  let o = obj;
  for (let i = 0; i < path.length - 1; i++) { if (typeof o[path[i]] !== 'object' || o[path[i]] === null) o[path[i]] = {}; o = o[path[i]]; }
  o[path[path.length - 1]] = val;
}

/* setConfigReady 切换配置表单的「可编辑/可提交」状态。
   加载期与失败期一律禁用，只留「放弃修改」= 重试入口可用；cfgNote 常驻说明原因。 */
function cfgChangedPathsBetween(before, after) {
  const prev = before || {}, next = after || {};
  const norm = v => Array.isArray(v) ? v.join(',') : (v == null ? '' : String(v));
  const out = [];
  for (const path of Object.values(CFG_MAP)) {
    const a = dig(prev, path), b = dig(next, path);
    if (a === undefined && b === undefined) continue;
    if (norm(a) !== norm(b)) out.push(path.join('.'));
  }
  return out;
}
function syncCfgDirty() {
  if (!cfgReady || !cfgBaseline) return;
  const changed = cfgChangedPathsBetween(cfgBaseline, collectConfig());
  const changedSet = new Set(changed);
  const n = changed.length;
  cfgDirty = n;
  let needRestart = 0;
  const form = $('cfgForm');
  for (const [name, path] of Object.entries(CFG_MAP)) {
    const el = form && form.elements ? form.elements[name] : null;
    const field = el && el.closest ? el.closest('.fld, .switch') : null;
    if (!field) continue;
    const key = path.join('.');
    const dirty = changedSet.has(key);
    field.classList.toggle('dirty', dirty);
    if (dirty && field.querySelector('.tag.warn')) needRestart++;
  }
  const bar = $('cfgSavebar'), save = $('btnCfgSave'), note = $('cfgNote');
  if (bar) bar.hidden = n === 0;
  if (save) save.disabled = n === 0;
  if (note) note.textContent = n ? n + ' 项未保存 · 其中 ' + needRestart + ' 项需重启' : '';
}
function setConfigReady(ready, note, retryLabel) {
  cfgReady = !!ready;
  const f = $('cfgForm');
  if (f) {
    // 真实表单：DOM 查询；测试里的迷你表单桩只有 elements 映射，两条路径都支持。
    let fields = [];
    if (typeof f.querySelectorAll === 'function') {
      fields = [...f.querySelectorAll('input, select, textarea'),
                ...f.querySelectorAll('button:not(#btnCfgReload)')];
    } else if (f.elements) {
      fields = Object.values(f.elements).filter(Boolean);
    }
    fields.forEach(el => { el.disabled = !ready; });
    if (f.classList && f.classList.toggle) f.classList.toggle('cfg-loading', !ready);
    if (f.setAttribute) f.setAttribute('aria-busy', ready ? 'false' : 'true');
  }
  const save = $('btnCfgSave');
  if (save) save.disabled = !ready || cfgDirty === 0;
  const reload = $('btnCfgReload');
  if (reload) reload.textContent = (ready || !retryLabel) ? '放弃修改' : retryLabel;
  const noteEl = $('cfgNote');
  if (noteEl) noteEl.textContent = note || '';
  const bar = $('cfgSavebar');
  if (!ready) {
    // 加载期不显示操作条；读取失败时保留「重试读取」入口。
    cfgDirty = 0;
    if (bar) bar.hidden = !retryLabel;
  } else {
    syncCfgDirty();
  }
}

async function loadConfig() {
  setConfigReady(false, '正在读取配置…');
  try {
    const d = await api('config');
    // 响应形状校验：只有 200 但没有 config（网关截断/版本不匹配/脚本注入的桩）
    // 时，dig() 会把 undefined 摊平成空值，表单看起来"加载成功"却全是空的。
    // 必须当成失败处理，否则同样会走「空表单保存覆盖线上配置」。
    if (!d || !d.config || typeof d.config !== 'object') throw new Error('配置响应缺少 config 字段');
    cfgLoaded = d.config;
    $('cfgPath').textContent = d.path || '';
    const f = $('cfgForm');
    for (const [name, path] of Object.entries(CFG_MAP)) {
      const el = f.elements[name];
      if (!el) continue;
      const v = dig(cfgLoaded, path);
      if (el.type === 'checkbox') el.checked = !!v;
      else if (Array.isArray(v)) el.value = v.join(', ');
      else el.value = v == null ? (name.startsWith('strategy_') ? 'weighted_random' : '') : v;
    }
    markDurationFields(); // 回填后重置校验态（清掉残留红框；现值来自后端必然合法）
    cfgBaseline = collectConfig();
    setConfigReady(true, '');
  } catch (e) {
    // 读不到配置绝不能保持"可编辑"：此时表单里全是 HTML 默认值，一提交就会把它们
    // 当成用户修改写回服务端。锁死表单，并把「放弃修改」变成重试入口。
    cfgLoaded = null;
    cfgBaseline = null;
    setConfigReady(false, '读取配置失败：' + shortErr(e.message), '重试读取');
    toast('读取配置失败：' + e.message, 'err');
  }
}
/* cfgChangedPaths 对比「表单将要提交的值」与「上次从服务端读到的值」，
   返回真正发生变化的字段路径（"listen" / "upstream.timeout_seconds" 这类）。
   用途：保存后只对**确实改过**的装配期字段提示"需重启"。 */
function cfgChangedPaths(submitted) {
  const prev = cfgLoaded || {};
  // 数组按逗号拼平、其余一律转字符串：表单里 "9, 21" 与 JSON 的 [9,21] 是同一个值。
  const norm = v => Array.isArray(v) ? v.join(',') : (v == null ? '' : String(v));
  const out = [];
  for (const path of Object.values(CFG_MAP)) {
    const after = dig(submitted, path);
    if (after === undefined) continue;   // 空值不下发 = 视为未改动（见 CLEARABLE_CFG 注释）
    if (norm(dig(prev, path)) !== norm(after)) out.push(path.join('.'));
  }
  return out;
}
function collectConfig() {
  const f = $('cfgForm'), out = {};
  for (const [name, path] of Object.entries(CFG_MAP)) {
    const el = f.elements[name];
    if (!el) continue;
    let v;
    if (el.type === 'checkbox') v = el.checked;
    else if (el.type === 'number') { v = el.value.trim() === '' ? undefined : Number(el.value); }
    else {
      const raw = el.value.trim();
      // 覆盖型字段空串照发（见 CLEARABLE_CFG）；其余空 = 不下发。
      if (name.endsWith('_account_order')) v = raw.split(/[,，\s]+/).filter(Boolean);
      else if (raw === '') v = CLEARABLE_CFG.has(name) ? '' : undefined;
      else if (HOUR_LIST_CFG.has(name)) v = raw.split(/[,，\s]+/).filter(Boolean).map(Number);
      else v = raw;
    }
    if (v !== undefined) put(out, path, v);
  }
  return out;
}
/* Go 时长字段即时校验：空 = 沿用现值（collectConfig 跳过发送）；非空必须是
   ParseDuration 语法（30m / 2h / 600s / 1h30m，可组合可带小数）。与后端
   config.go normalize() 的 time.ParseDuration 同口径，脏值在前端就地标红，
   不再等到保存被拒。 */
const DURATION_RE = /^(\d+(\.\d+)?(ns|us|µs|ms|s|m|h))+$/;
const DURATION_FIELDS = ['soft_rate', 'soft_rate_max', 'breaker_cooldown', 'breaker_cooldown_max',
  'degrade_cooldown', 'degrade_cooldown_max', 'cost_explore_interval', 'expiring_soon', 'ttl',
  'keepalive_renew_before', 'batch_dead_window'];
const DURATION_TIP = '格式应为 Go 时长：30m / 2h / 600s / 1h30m';
function durationBad(name) {
  const el = $('cfgForm').elements[name];
  if (!el) return false;
  const v = el.value.trim();
  return v !== '' && !DURATION_RE.test(v);
}
function markDurationFields() {
  for (const name of DURATION_FIELDS) {
    const el = $('cfgForm').elements[name];
    if (!el) continue;
    const bad = durationBad(name);
    el.classList.toggle('invalid', bad);
    el.title = bad ? DURATION_TIP : '';
  }
}
$('cfgForm').addEventListener('input', ev => {
  if (DURATION_FIELDS.includes(ev.target.name)) markDurationFields();
  syncCfgDirty();
});
$('cfgForm').addEventListener('change', syncCfgDirty);
$('btnCfgReload').onclick = async () => {
  if (cfgDirty && !(await askConfirm({
    title: '放弃未保存修改',
    confirmText: '放弃修改',
    danger: true,
    body: '当前有 ' + cfgDirty + ' 项修改尚未保存，继续将丢弃这些修改并重新读取配置。'
  }))) return;
  loadConfig();
};
addEventListener('beforeunload', ev => {
  if (!cfgDirty) return;
  ev.preventDefault();
  ev.returnValue = '';
});
$('cfgForm').onsubmit = async ev => {
  ev.preventDefault();
  /* 硬门禁：配置没回填成功时，表单里的值全是 HTML 默认值，提交等于清空线上配置。
     按钮已 disabled，这里再兜一层（回车隐式提交 / 脚本触发都能拦住）。 */
  if (!cfgReady) { toast('配置尚未加载完成，请稍候', 'err'); return; }
  // 时长字段脏值拦截：标红 + toast 点名，不发保存请求（后端同样会拒，这里前置）。
  markDurationFields();
  const firstBad = DURATION_FIELDS.find(durationBad);
  if (firstBad) {
    const el = $('cfgForm').elements[firstBad];
    el.focus();
    toast('「' + (el.closest('.fld')?.querySelector('.lb')?.textContent || firstBad) + '」' + DURATION_TIP, 'err');
    return;
  }
  const btn = $('btnCfgSave');
  // 先算出"这次真正改了哪些字段"：后端返回的 restart_required 是**恒定的完整清单**
  // （它只说明哪些字段属于装配期依赖），拿它的长度当"本次改了几项"会误导——
  // 什么都没改点一下保存也会显示"14 项需重启"。
  const submitted = collectConfig();
  const changed = cfgChangedPaths(submitted);
  const done = setBusy(btn, '保存中…');
  try {
    const r = await api('config', { method: 'POST', body: JSON.stringify(submitted) });
    const restart = r.restart_required || [];
    const needRestart = changed.filter(p => restart.some(k => k === p || p.startsWith(k + '.') || k.startsWith(p + '.')));
    if (!changed.length) toast('配置没有改动', '');
    else if (!needRestart.length) toast('配置已保存并立即生效', 'ok');
    else toast('配置已保存，其中 ' + needRestart.length + ' 项需重启进程生效：' + needRestart.join('、'), 'ok');
    loadConfig();
    loadOverview(true);
  } catch (e) { toast('保存失败：' + e.message, 'err'); }
  finally { done('保存配置'); }
};

/* ── 多 API 密钥管理 ─────────────────────────────────────────────── */
let keysCache = [];
function fmtKeyTime(iso) {
  const ms = parseAPITime(iso);
  return ms ? fmtLocalDateTime(ms) : '—';
}
function renderKeys(d) {
  if (typeof keysLastData !== 'undefined') keysLastData = d;
  const rows = (d && Array.isArray(d.keys)) ? d.keys : [];
  keysCache = rows;
  const tb = $('keysBody');
  const blocked = !!(d && d.persist_blocked);
  if ($('btnKeyAdd')) $('btnKeyAdd').disabled = blocked;
  const q = ($('keysQ') && $('keysQ').value || '').trim().toLowerCase();
  const st = ($('keysStatus') && $('keysStatus').value) || '';
  const sortMode = ($('keysSort') && $('keysSort').value) || 'default';
  const filtered = rows.filter(k => {
    if (st === 'enabled' && !k.enabled) return false;
    if (st === 'disabled' && k.enabled) return false;
    if (q) {
      const hay = [k.name, k.note, k.prefix, k.id].filter(Boolean).join(' ').toLowerCase();
      if (!hay.includes(q)) return false;
    }
    return true;
  });
  const shown = filtered.slice();
  if (sortMode === 'requests_desc') {
    shown.sort((a, b) => Number(b.request_count || 0) - Number(a.request_count || 0));
  } else if (sortMode === 'last_used_desc') {
    shown.sort((a, b) => parseAPITime(b.last_used_at) - parseAPITime(a.last_used_at));
  } else if (sortMode === 'created_desc') {
    shown.sort((a, b) => parseAPITime(b.created_at) - parseAPITime(a.created_at));
  }
  const note = $('keysNote');
  if (note) {
    note.textContent = blocked
      ? '密钥文件受损（已锁定写入 · fail-closed）'
      : (rows.length
        ? (shown.length !== rows.length ? '筛选 ' + shown.length + ' / ' : '') +
          '共 ' + (d.total || rows.length) + ' 把 · 启用 ' + (d.enabled || 0) + ' 把'
        : '尚无托管密钥');
  }
  const leg = $('keysLegacyCard');
  if (leg) {
    const hasLegacy = !!(d && (d.legacy_config_key_set || d.env_key_override));
    leg.hidden = !hasLegacy;
    if (hasLegacy) {
      $('keysLegacyTag').textContent = d.env_key_override ? 'WB2A_API_KEY 环境变量生效中' : 'config.json 旧单密钥兼容中';
      $('keysLegacyDesc').textContent = d.env_key_override
        ? '运行环境已配置 WB2A_API_KEY：它将继续作为兼容网关密钥校验 /v1/* 与 /status（不可用于独立密码模式的控制台）。如需完全切换，请在移除环境变量并确认客户端均已换用下方多密钥后生效。'
        : 'config.json 中仍配置了顶层单把 api_key：升级过渡期间它与下方托管密钥均可调用 /v1/* 与 /status。建议在下方建好分端密钥并迁移客户端后清空旧密钥。';
      const clrBtn = $('btnClearLegacyKey');
      if (clrBtn) {
        clrBtn.hidden = !!d.env_key_override;
        clrBtn.disabled = !d.can_clear_legacy;
        clrBtn.title = d.can_clear_legacy
          ? '安全清空 config.json 的单把 api_key（后续网关鉴权完全由多密钥仓库接管）'
          : (d.panel_auth_mode === 'legacy_api_key'
            ? '请先在「配置 → 控制台安全」设置独立控制台密码'
            : '请先新建并启用至少一把托管密钥，再清空旧密钥');
      }
    }
  }
  if (!tb) return;
  if (!rows.length) {
    if (blocked) {
      tb.innerHTML = '<tr><td colspan="7"><div class="empty inline"><div class="big txt-bad">密钥文件读取或解析失败</div>' +
        '<div class="d">当前已进入写入保护与 fail-closed 模式（托管密钥请求一律拒绝 401，防止误判为无密钥开放）。请检查或从备份恢复 data/api-keys.json 后再重启/管理密钥。</div>' +
        '</div></td></tr>';
      return;
    }
    const openMode = !(d && (d.legacy_config_key_set || d.env_key_override));
    tb.innerHTML = '<tr><td colspan="7"><div class="empty inline"><div class="big">还没有托管 API 密钥</div>' +
      '<div class="d">' + (openMode
        ? '当前网关没有任何密钥（处于开放模式）。点击「新建密钥」后即可为不同客户端分配独立凭证；一旦创建密钥，即使全部停用也会严格拒绝无密钥请求。'
        : '当前仅由旧配置/环境变量的单个兼容密钥保护网关。点击右上角「新建密钥」为每个客户端分配可独立启停和统计的密钥。') +
      '</div></div></td></tr>';
    return;
  }
  tb.innerHTML = shown.map(k => {
    const id = esc(k.id);
    const stTag = k.enabled ? '<span class="tag ok">启用中</span>' : '<span class="tag bad">已停用</span>';
    const noteHtml = k.note ? '<div class="sub-note">' + esc(k.note) + '</div>' : '';
    const toggleTxt = k.enabled ? '停用' : '启用';
    const reqCnt = typeof fmtInt === 'function' ? fmtInt(k.request_count || 0) : Number(k.request_count || 0);
    return '<tr>' +
      '<td><div class="nm">' + esc(k.name) + '</div>' + noteHtml + '<div class="id">' + id + '</div></td>' +
      '<td><code class="mono-sm">' + esc(k.prefix) + '</code></td>' +
      '<td>' + stTag + '</td>' +
      '<td class="num">' + reqCnt + '</td>' +
      '<td class="num muted">' + ago(k.last_used_at) + '</td>' +
      '<td class="num muted">' + esc(fmtKeyTime(k.created_at)) + '</td>' +
      '<td class="acts">' +
        '<button type="button" class="xs ghost" data-ka="logs" data-id="' + id + '">日志</button>' +
        '<button type="button" class="xs ghost" data-ka="toggle" data-id="' + id + '">' + toggleTxt + '</button>' +
        '<button type="button" class="xs ghost" data-ka="edit" data-id="' + id + '">编辑</button>' +
        '<button type="button" class="xs ghost danger" data-ka="delete" data-id="' + id + '">吊销</button>' +
      '</td></tr>';
  }).join('') || '<tr><td colspan="7"><div class="empty inline">没有符合筛选条件的密钥</div></td></tr>';
}
async function loadKeys() {
  try {
    const d = await api('keys');
    renderKeys(d);
  } catch (e) {
    toast('读取 API 密钥失败：' + e.message, 'err');
  }
}
if ($('btnKeysRefresh')) $('btnKeysRefresh').onclick = loadKeys;
if ($('btnKeyAdd')) $('btnKeyAdd').onclick = () => {
  $('keyInName').value = '';
  $('keyInNote').value = '';
  $('keyInSecret').value = '';
  openVeil('keyCreateVeil');
  setTimeout(() => $('keyInName').focus(), 40);
};
if ($('btnKeyCreateClose')) $('btnKeyCreateClose').onclick = () => closeVeil('keyCreateVeil');
if ($('btnKeyEditClose')) $('btnKeyEditClose').onclick = () => closeVeil('keyEditVeil');
if ($('btnKeySecretDone')) $('btnKeySecretDone').onclick = () => {
  $('keySecretOut').textContent = '';
  closeVeil('keySecretVeil');
};
if ($('btnKeySecretCopy')) $('btnKeySecretCopy').onclick = () => copyText($('keySecretOut').textContent)
  .then(() => toast('密钥已复制', 'ok'), () => toast('复制失败，请手动选中复制', 'err'));
async function submitKeyCreate() {
  const name = $('keyInName').value.trim();
  const note = $('keyInNote').value.trim();
  const secret = $('keyInSecret').value;
  if (!name) { toast('请填写密钥名称', 'err'); $('keyInName').focus(); return; }
  if (secret && secret.trim().length < 16) { toast('自定义密钥至少 16 位（或留空自动生成）', 'err'); $('keyInSecret').focus(); return; }
  const btn = $('btnKeyCreateSubmit');
  const done = setBusy(btn, '创建中…');
  try {
    const r = await api('keys', { method: 'POST', body: JSON.stringify({ name, note, secret }) });
    closeVeil('keyCreateVeil');
    $('keyInSecret').value = '';
    $('keySecretLabel').textContent = (r.key && r.key.name ? r.key.name : name) + '（' + (r.key && r.key.prefix ? r.key.prefix : '') + '）';
    $('keySecretOut').textContent = r.secret || '';
    openVeil('keySecretVeil');
    loadKeys();
  } catch (e) {
    toast('创建失败：' + e.message, 'err');
  } finally {
    done('创建密钥');
  }
}
if ($('btnKeyCreateSubmit')) $('btnKeyCreateSubmit').onclick = submitKeyCreate;
if ($('keyCreateForm')) $('keyCreateForm').onsubmit = ev => { ev.preventDefault(); submitKeyCreate(); };
async function submitKeyEdit() {
  const id = $('keyEditID').value;
  const name = $('keyEditName').value.trim();
  const note = $('keyEditNote').value.trim();
  if (!name) { toast('名称不能为空', 'err'); $('keyEditName').focus(); return; }
  const btn = $('btnKeyEditSubmit');
  const done = setBusy(btn, '保存中…');
  try {
    await api('keys/' + encodeURIComponent(id) + '/update', { method: 'POST', body: JSON.stringify({ name, note }) });
    closeVeil('keyEditVeil');
    toast('已更新密钥信息', 'ok');
    loadKeys();
  } catch (e) {
    toast('更新失败：' + e.message, 'err');
  } finally {
    done('保存');
  }
}
if ($('btnKeyEditSubmit')) $('btnKeyEditSubmit').onclick = submitKeyEdit;
if ($('keyEditForm')) $('keyEditForm').onsubmit = ev => { ev.preventDefault(); submitKeyEdit(); };
let keysQTimer = null;
if ($('keysQ')) $('keysQ').oninput = () => {
  clearTimeout(keysQTimer);
  keysQTimer = setTimeout(() => { if (keysLastData) renderKeys(keysLastData); }, 120);
};
if ($('keysStatus')) $('keysStatus').onchange = () => { if (keysLastData) renderKeys(keysLastData); };
if ($('keysSort')) $('keysSort').onchange = () => { if (keysLastData) renderKeys(keysLastData); };
if ($('keysBody')) $('keysBody').onclick = async ev => {
  const btn = ev.target.closest('button[data-ka]');
  if (!btn) return;
  const action = btn.dataset.ka, id = btn.dataset.id;
  const item = keysCache.find(x => x.id === id);
  if (!item) return;
  if (action === 'logs') {
    reqFilter = { q: '', outcome: '', key: item.id, realm: '', mismatchOnly: false };
    reqOffset = 0;
    reqExpandedIds.clear();
    if ($('reqQ')) $('reqQ').value = '';
    if ($('reqOutcome')) $('reqOutcome').value = '';
    if ($('reqRealm')) $('reqRealm').value = '';
    if ($('reqMismatch')) $('reqMismatch').checked = false;
    const reqKeySel = $('reqKey');
    if (reqKeySel) {
      if (!Array.from(reqKeySel.options || []).some(o => o.value === item.id) && typeof document !== 'undefined') {
        const opt = document.createElement('option');
        opt.value = item.id;
        opt.textContent = (item.name || item.id) + (item.prefix ? ' (' + item.prefix + ')' : '');
        reqKeySel.appendChild(opt);
      }
      reqKeySel.value = item.id;
    }
    applyLogTab('req', { fetch: false });
    go('logs');
    history.pushState({ view: 'logs' }, '', '#logs');
  } else if (action === 'toggle') {
    const next = !item.enabled;
    const done = setBusy(btn, next ? '启用中…' : '停用中…');
    try {
      await api('keys/' + encodeURIComponent(id) + '/update', { method: 'POST', body: JSON.stringify({ enabled: next }) });
      toast(next ? '已启用密钥「' + item.name + '」' : '已停用密钥「' + item.name + '」', 'ok');
      await loadKeys();
    } catch (e) { toast(e.message, 'err'); }
    finally { done(item.enabled ? '停用' : '启用'); }
  } else if (action === 'edit') {
    $('keyEditID').value = item.id;
    $('keyEditName').value = item.name || '';
    $('keyEditNote').value = item.note || '';
    openVeil('keyEditVeil');
    setTimeout(() => $('keyEditName').focus(), 40);
  } else if (action === 'delete') {
    if (!(await askConfirm({
      title: '吊销并删除密钥',
      confirmText: '确认吊销',
      danger: true,
      body: '确定吊销「' + item.name + '（' + item.prefix + '）」？\n删除后使用该密钥的客户端将立即收到 401，且不可恢复。',
    }))) return;
    const done = setBusy(btn, '吊销中…');
    try {
      await api('keys/' + encodeURIComponent(id) + '/delete', { method: 'POST' });
      toast('已吊销密钥「' + item.name + '」', 'ok');
      await loadKeys();
    } catch (e) { toast(e.message, 'err'); }
    finally { done('吊销'); }
  }
};
if ($('btnClearLegacyKey')) $('btnClearLegacyKey').onclick = async () => {
  if (!(await askConfirm({
    title: '清空旧配置单密钥',
    confirmText: '确认清空',
    danger: true,
    body: '将清除 config.json 顶层的旧 api_key，后续 /v1/* 与 /status 仅认多密钥仓库中的密钥。\n请确保所有客户端已改用新建的独立密钥。确认继续？',
  }))) return;
  const btn = $('btnClearLegacyKey');
  const done = setBusy(btn, '清理中…');
  try {
    await api('keys/clear_legacy', { method: 'POST' });
    toast('已清空旧兼容 api_key，多密钥已完全接管', 'ok');
    await loadKeys();
  } catch (e) { toast(e.message, 'err'); }
  finally { done('清空 config.json 中的旧 api_key'); }
};

/* ── 添加账号 ─────────────────────────────────────────────────────── */
function syncAddSiteRow() {
  const realm = (document.querySelector('input[name="addRealm"]:checked') || {}).value || 'cn';
  const row = $('addSiteRow'); if (row) row.hidden = realm !== 'global';
  const hint = $('addGlobalHint'); if (hint) hint.hidden = realm !== 'global';
}
document.querySelectorAll('input[name="addRealm"]').forEach(el => {
  el.onchange = syncAddSiteRow;
});
function openAdd(presetRealm) {
  reloginUID = null;
  pollErrCount = 0;
  const t = $('addTitle'); if (t) t.textContent = '添加账号';
  const tabs = $('addTabs'); if (tabs) tabs.hidden = false;
  // 从域筛选 / 域空态进来时预选对应域；顶部「添加账号」在筛选为全部时不改
  // 用户上一次的选择（radio 的 checked 由浏览器保留）。
  if (presetRealm === 'cn' || presetRealm === 'global') {
    const r = document.querySelector('input[name="addRealm"][value="' + presetRealm + '"]');
    if (r) r.checked = true;
  }
  syncAddSiteRow();
  openVeil('addVeil');
  // 重置到登录标签
  switchAddTab('login');
  $('addPick').hidden = false;
  $('addLoad').hidden = true; $('addReady').hidden = true;
  $('addDone').hidden = true; $('addErr').hidden = true;
  $('importDone').hidden = true; $('importErr').hidden = true;
  $('btnCopyUrl').hidden = true; $('btnOpenUrl').hidden = true;
  $('btnStartLogin').hidden = false; $('btnStartLogin').disabled = false;
  stopPoll();
}
/* openRelogin 单号重登：复用添加账号弹窗的设备授权流程，差别只在「目标已定」——
   realm 由账号决定（选错域会把国际版号写成 cn，下一发请求就 401），并且不允许
   切到导入标签（那条路会绕开 uid 校验）。 */
function openRelogin(uid) {
  openAdd();
  reloginUID = uid;
  const t = $('addTitle'); if (t) t.textContent = '重登账号';
  const tabs = $('addTabs'); if (tabs) tabs.hidden = true;
  // realm 跟账号走：不展示选择器，直接从账号的 realm 发起。
  $('addPick').hidden = true;
  $('addErr').hidden = true;
  startAddLogin();
}
function switchAddTab(tab) {
  document.querySelectorAll('#addTabs .tab').forEach(b => { const on = b.dataset.tab === tab; b.classList.toggle('on', on); b.setAttribute('aria-pressed', on ? 'true' : 'false'); });
  $('addTabLogin').hidden = tab !== 'login';
  $('addTabImport').hidden = tab !== 'import';
}
document.querySelectorAll('#addTabs .tab').forEach(b => {
  b.onclick = () => switchAddTab(b.dataset.tab);
});
function schedulePoll() {
  if (!loginState) return;
  if (loginTimer) clearTimeout(loginTimer);
  const gen = loginPollGen;
  loginTimer = setTimeout(() => {
    if (gen !== loginPollGen) return;
    pollLogin();
  }, 3000);
}
function startAddLogin() {
  const realm = (document.querySelector('input[name="addRealm"]:checked') || {}).value || 'cn';
  const site = realm === 'global'
    ? ((document.querySelector('input[name="addSite"]:checked') || {}).value || 'workbuddy')
    : 'cn';
  const relogin = !!reloginUID;
  const url = relogin
    ? 'accounts/' + encodeURIComponent(reloginUID) + '/relogin/start'
    : 'login/start';
  const body = relogin ? '{}' : JSON.stringify({ realm, site });
  stopPoll();
  pollErrCount = 0;
  $('btnStartLogin').disabled = true;
  $('addLoad').hidden = false; $('addErr').hidden = true;
  api(url, { method: 'POST', body }).then(r => {
    loginState = r.state;
    loginPollGen++;
    $('addUrl').textContent = r.url;
    $('addPick').hidden = true; // 选域锁定（会话已按该域发起）
    $('addLoad').hidden = true; $('addReady').hidden = false;
    $('btnStartLogin').hidden = true;
    $('btnCopyUrl').hidden = false; $('btnOpenUrl').hidden = false;
    schedulePoll();
  }).catch(e => {
    $('addLoad').hidden = true;
    $('btnStartLogin').disabled = false;
    $('addErr').hidden = false;
    $('addErr').textContent = shortErr(e.message);
  });
}
function stopPoll() {
  loginPollGen++;
  if (loginTimer) { clearTimeout(loginTimer); loginTimer = null; }
}
function hideLoginUrlActions() {
  $('btnCopyUrl').hidden = true;
  $('btnOpenUrl').hidden = true;
}
async function pollLogin() {
  if (!loginState || pollInFlight) return;
  const gen = loginPollGen;
  pollInFlight = true;
  try {
    const r = await api('login/poll?state=' + encodeURIComponent(loginState));
    if (gen !== loginPollGen) return;
    pollErrCount = 0;
    if (r.fatal) {
      stopPoll();
      hideLoginUrlActions();
      $('addReady').hidden = true;
      $('addErr').hidden = false;
      $('addErr').textContent = shortErr(r.message || '登录被上游拒绝');
      return;
    }
    if (r.done) {
      stopPoll();
      hideLoginUrlActions();
      $('addReady').hidden = true;
      $('addDone').hidden = false;
      $('addDone').textContent = r.relogin
        ? '已重登 ' + (r.nickname || r.uid) + (r.realm === 'global' ? '（国际版）' : '')
          + (r.credits >= 0 ? ' · 积分 ' + r.credits + (r.credits_total > 0 ? '/' + r.credits_total : '') : '')
          + '，凭证已就地更新，账号已回到池中'
        : '已添加 ' + (r.nickname || r.uid) + (r.realm === 'global' ? '（国际版）' : '') + (r.credits >= 0 ? ' · 积分 ' + r.credits + (r.credits_total > 0 ? '/' + r.credits_total : '') : '') + '，账号已载入池中';
      setTimeout(() => {
        // 新号落在当前筛选之外时切到它的域：刚添加完却在表里找不到最让人困惑。
        // render:false → 等紧接着的 overview 一起画，避免先闪一帧旧数据。
        if (!r.relogin && (r.realm === 'cn' || r.realm === 'global') &&
            acctRealmFilterValue() && acctRealmFilterValue() !== r.realm) {
          setAcctRealmFilter(r.realm, { render: false });
        }
        closeAdd();
        loadOverview(true);
      }, 1600);
      return;
    }
    schedulePoll();
  } catch (e) {
    if (gen !== loginPollGen) return;
    pollErrCount++;
    const terminal = e && (e.status === 410 || e.status === 404 || e.status === 409 || e.status === 400);
    if (!terminal && pollErrCount < 5) {
      schedulePoll();
      return;
    }
    stopPoll();
    hideLoginUrlActions();
    $('addReady').hidden = true;
    $('addErr').hidden = false;
    $('addErr').textContent = shortErr(e.message) + (e && e.status === 409 ? '' : '（关闭后重新添加）');
  } finally {
    pollInFlight = false;
  }
}
function closeAdd() { stopPoll(); loginState = null; reloginUID = null; closeVeil('addVeil'); }
$('btnCloseAdd').onclick = closeAdd;
$('btnStartLogin').onclick = startAddLogin;
$('btnOpenUrl').onclick = () => open($('addUrl').textContent, '_blank');
$('btnCopyUrl').onclick = () => copyText($('addUrl').textContent)
  .then(() => toast('链接已复制', 'ok'), () => toast('复制失败，请手动选择复制', 'err'));
$('importFile').onchange = async () => {
  const file = $('importFile').files[0];
  if (!file) return;
  $('importDone').hidden = true; $('importErr').hidden = true;
  const fd = new FormData();
  fd.append('file', file);
  try {
    const r = await fetch('/panel/api/import/cockpit', {
      method: 'POST',
      body: fd,
      headers: { 'X-WB2A-CSRF': '1' },
      credentials: 'same-origin',
      cache: 'no-store',
    });
    if (r.status === 401) { showLogin(authStateCache); throw new Error('登录已失效，请重新登录'); }
    const d = await r.json();
    if (!r.ok) throw new Error(d.error || ('HTTP ' + r.status));
    $('importDone').hidden = false;
    $('importDone').textContent = '导入完成：成功 ' + d.imported + ' 个' + (d.skipped ? '，跳过 ' + d.skipped + ' 个' : '');
    if (d.errors && d.errors.length) {
      console.warn('import errors:', d.errors);
    }
    loadOverview(true);
  } catch (e) {
    $('importErr').hidden = false;
    $('importErr').textContent = '导入失败：' + shortErr(e.message);
  }
  $('importFile').value = '';
};

/* ── 顶部动作 ─────────────────────────────────────────────────────── */
$('btnAdd').onclick = () => openAdd(acctRealmFilterValue());
$('btnRefresh').onclick = async () => {
  const b = $('btnRefresh');
  if (b._localBusy) return;
  b._localBusy = true;
  const done = setBusy(b, '刷新中…');
  try {
    const r = await api('balance_all', { method: 'POST' });
    toast(r && r.started === false ? '余额刷新正在进行中，已合并到当前轮次' : '全量余额刷新已开始（串行防探测）', r && r.started === false ? '' : 'ok');
    b._localBusy = false;
    await pollUntilIdle(
      () => api('overview'),
      st => st && st.tasks && st.tasks.balance && st.tasks.balance.running,
      st => {
        if (st && st.tasks && st.tasks.balance && st.tasks.balance.running) {
          const bal = st.tasks.balance;
          b.textContent = '刷新中' + (bal.total ? ' (' + (bal.done || 0) + '/' + bal.total + ')' : '') + '…';
        }
      },
      { interval: 1200, maxAttempts: 240 }
    );
    await loadOverview(true);
    toast('全量余额已从上游刷新', 'ok');
  } catch (e) {
    toast('刷新失败：' + e.message, 'err');
    await loadOverview(true);
  } finally {
    b._localBusy = false;
    done('刷新余额');
  }
  if (view === 'logs') loadLogs();
};
if ($('btnNickSync')) $('btnNickSync').onclick = async () => {
  const b = $('btnNickSync');
  if (b._localBusy) return;
  b._localBusy = true;
  const done = setBusy(b, '同步中…');
  try {
    const r = await api('nicknames/sync', { method: 'POST' });
    toast(r && r.started === false ? '昵称同步正在进行中' : '昵称同步已开始（跳过 24h 内已同步账号）', r && r.started === false ? '' : 'ok');
    b._localBusy = false;
    await pollUntilIdle(
      () => api('overview'),
      st => st && st.nicknames_sync && st.nicknames_sync.scanning,
      null,
      { interval: 1500, maxAttempts: 200 }
    );
    await loadOverview(true);
    toast('昵称同步完成', 'ok');
  } catch (e) {
    toast('昵称同步失败：' + e.message, 'err');
  } finally {
    b._localBusy = false;
    done('同步昵称');
  }
};

/* ── 官方补偿（issue #189）─────────────────────────────────────────
   「查状态 → 待领才领」。

   取数与呈现刻意分开：
     - 取数只有手动触发（进页面一次 + 「检查」/「领取」后）。补偿状态没有
       overview 快照可吃，必须逐号打上游，挂进 5s 轮询就是每 5 秒轰炸上游。
     - 呈现走 compCache 的本地重渲染（refreshVisible 每轮调一次），只为让
       倒计时走动 —— 不发任何请求。
   之前这里有个「5 分钟新鲜窗口」分支，但它唯一的非强制调用点是 start()，
   而那里 compCache 必为 null，所以该分支永远不会命中：注释宣称「防轰炸」，
   实际是「根本不刷新」。现已删除，别再加回来。

   声明位置在本段（轮询区之前）是必需的：start() 会调用 loadCompensation()，
   若这些 let 写在 start() 之后，顶层求值会在 TDZ 上炸——
   TestAppJSTopLevelSmoke 正是为这类问题设的闸门。 */
let compCache = null;
let compInFlight = null;   // 在途请求的 promise（非布尔标志：布尔标志配 force 刷新会静默空转）

// compPending 挑出「可领未领」的账号。
// 纯函数：判据独立于渲染，node 侧单测单独钉住。
// 判据与后端 upstream.CompensationStatus.Pending() 对齐——两端各留一份实现是
// 有意为之（前端要在渲染前先算总数），但**必须同步**，改一处就要改另一处。
function compPending(rows) {
  return (rows || []).filter(r => r && !r.skip && !r.error && r.status &&
    r.status.active && !r.status.claimed && (r.status.credit_num || 0) > 0);
}

// compErrored 挑出「查询失败」的账号。
// 单独拎出来，是因为它们**必须显形**：上游 5xx / token 过期时所有账号都会落到
// 这里，若和「没有补偿」一起被过滤掉，卡片就会整块消失，用户看到的是「什么都没有」
// ——而真相是「一个都没查成」。这正是本 PR 要消灭的静默失败。
function compErrored(rows) {
  return (rows || []).filter(r => r && r.error);
}

// compTotalPending 待领总额。
function compTotalPending(rows) {
  return compPending(rows).reduce((s, r) => s + (r.status.credit_num || 0), 0);
}

// compDeadlineText 领取截止倒计时文案。
// 上游 end_time 形如 "2026-10-22 23:59:59" 且**不带时区**，按浏览器本地时区解析
// （与后端积分到期的处理同口径）。urgent=true 表示距截止 <=48h，前端据此染色告警。
function compDeadlineText(endTime, now) {
  const raw = String(endTime == null ? '' : endTime).trim();
  if (!raw) return { text: '无截止信息', urgent: false };
  const t = new Date(raw.replace(' ', 'T')).getTime();
  if (!isFinite(t)) return { text: raw, urgent: false };
  const ms = t - (now || Date.now());
  if (ms <= 0) return { text: '已截止', urgent: true };
  const d = Math.floor(ms / 86400000);
  const h = Math.floor(ms % 86400000 / 3600000);
  const text = d > 0 ? (d + ' 天 ' + h + ' 小时') : (Math.max(1, h) + ' 小时');
  return { text: '剩 ' + text, urgent: ms <= 2 * 86400000 };
}

function renderCompensation(d) {
  const rows = (d && d.accounts) || [];
  const box = $('compBox');
  if (!box) return;
  const active = rows.filter(r => r && !r.error && r.status && r.status.active);
  const failed = compErrored(rows);
  // 「有失败就必须显形」——哪怕一条有效数据都没有。
  if (!active.length && !failed.length) { box.hidden = true; return; }
  box.hidden = false;

  const actCb = $('compActionableOnly');
  const onlyAct = !!(actCb && actCb.checked);
  const shownActive = onlyAct ? active.filter(r => !(r.status && r.status.claimed)) : active;
  const now = Date.now();
  const okRows = shownActive.map(r => {
    const s = r.status || {};
    const done = !!s.claimed;
    const dl = compDeadlineText(s.end_time, now);
    const name = esc(r.nickname || String(r.uid).slice(0, 8));
    return '<div class="comp-row"><span title="' + name + '">' + name + '</span>' +
      (done
        ? '<span class="tag ok">已领取</span>'
        : '<span class="tag warn">待领取</span>' +
          '<span class="tag' + (dl.urgent ? ' bad' : ' mute') + '">' + esc(dl.text) + '</span>') +
      '<span class="tag mute">' + esc(fmtTok(s.credit_num || 0)) + ' 积分</span>' +
      (done ? '' : '<button class="xs" data-comp-uid="' + esc(r.uid) + '">领取</button>') +
      '</div>';
  }).join('');
  // err 文本来自上游响应体，是外部可控字符串，必须 esc。
  const errRows = failed.map(r =>
    '<div class="comp-row"><span>' + esc(r.nickname || String(r.uid).slice(0, 8)) + '</span>' +
    '<span class="tag bad">查询失败</span>' +
    '<span class="tag mute">' + esc(shortErr(r.error, 120)) + '</span></div>'
  ).join('');

  const listEl = $('compList');
  if (listEl) {
    const prevTop = listEl.scrollTop || 0;
    const html = okRows + errRows;
    listEl.innerHTML = html || (onlyAct ? '<div class="empty inline">当前无待领或失败账号（已过滤已领取）</div>' : '');
    listEl.scrollTop = prevTop;
  }
  const fNote = $('compFilterNote');
  if (fNote) {
    const tot = active.length + failed.length;
    const shown = shownActive.length + failed.length;
    fNote.textContent = onlyAct ? '显示 ' + shown + ' / ' + tot + ' 项' : tot + ' 项明细';
  }

  const n = compPending(rows).length;
  let note = n ? (n + ' 个账号待领 · 共 ' + fmtTok(compTotalPending(rows)) + ' 积分') : '当前无待领补偿';
  // 混合态下也要把失败数说出来，否则 note 仍读作「没事」。
  if (failed.length) note += ' · ' + failed.length + ' 个账号查询失败';
  $('compNote').textContent = note;
  if (typeof applyCompFold === 'function') applyCompFold(rows);
}

let compFoldState = null; // null = 本机没有记忆，默认折叠
try {
  const v = localStorage.getItem(LS_COMP_FOLD);
  if (v === '1') compFoldState = true;
  else if (v === '0') compFoldState = false;
} catch (e) { /* localStorage 不可用时仍默认折叠 */ }
function compRowCount(rows) {
  const active = (rows || []).filter(r => r && !r.error && r.status && r.status.active);
  return active.length + compErrored(rows || []).length;
}
function applyCompFold(rows) {
  const pad = $('compPad'), btn = $('btnCompFold');
  if (!pad || !btn) return;
  const n = rows ? compRowCount(rows) : (compCache ? compRowCount(compCache.accounts || []) : 0);
  const folded = compFoldState !== null ? compFoldState : true;
  pad.hidden = folded;
  btn.textContent = folded ? '展开 (' + n + ')' : '收起明细';
  if (typeof btn.setAttribute === 'function') btn.setAttribute('aria-expanded', folded ? 'false' : 'true');
}
if ($('btnCompFold')) {
  $('btnCompFold').onclick = () => {
    const pad = $('compPad');
    compFoldState = !(pad && pad.hidden);
    try { localStorage.setItem(LS_COMP_FOLD, compFoldState ? '1' : '0'); } catch (e) {}
    applyCompFold();
  };
}
if ($('compActionableOnly')) {
  $('compActionableOnly').onchange = () => {
    if (compCache) renderCompensation(compCache);
  };
}

// renderCachedCompensation 从缓存重渲染（不发请求），让倒计时走动。
// 由 refreshVisible 每轮调用；无缓存（还没查过）时什么都不做。
function renderCachedCompensation() {
  if (compCache) renderCompensation(compCache);
}

async function loadCompensation() {
  // 纯只读服务端补偿缓存快照（零上游请求）；已有在途请求则合流等待。
  if (compInFlight) { await compInFlight; return compCache; }
  compInFlight = (async () => {
    try {
      const d = await api('compensation');
      compCache = d;
      renderCompensation(d);
      if (d && d.scanning && $('compNote')) {
        $('compBox').hidden = false;
        $('compNote').textContent = '检查中 (' + (d.done || 0) + '/' + (d.total || 0) + ')…';
      }
      return d;
    } catch (e) {
      const box = $('compBox');
      if (box) box.hidden = false;
      if ($('compList')) $('compList').innerHTML =
        '<div class="empty">读取缓存失败：' + esc(shortErr(e.message)) + '</div>';
      if ($('compNote')) $('compNote').textContent = '';
      return null;
    }
  })();
  try {
    return await compInFlight;
  } finally {
    compInFlight = null;   // 必须 finally：否则一次异常就让此后所有刷新永久失效
  }
}

let compScanInFlight = null;
async function triggerCompensationScan(btn) {
  if (compScanInFlight) { await compScanInFlight; return; }
  const done = setBusy(btn, '检查中…');
  compScanInFlight = (async () => {
    try {
      const first = await api('compensation/scan', { method: 'POST' });
      compCache = first;
      renderCompensation(first);
      let cur = first;
      if (cur && cur.scanning) {
        cur = await pollUntilIdle(
          () => api('compensation'),
          d => d && d.scanning,
          d => {
            compCache = d;
            renderCompensation(d);
            if (btn) btn.textContent = '检查中' + (d && d.total ? ' (' + (d.done || 0) + '/' + d.total + ')' : '') + '…';
          },
          { interval: 1200, maxAttempts: 240 }
        );
      }
      compCache = cur;
      renderCompensation(cur);
      const rows = (cur && cur.accounts) || [];
      const active = rows.filter(r => r && !r.error && r.status && r.status.active);
      const failed = compErrored(rows);
      if (!active.length && !failed.length) {
        toast('全池 CN 个人号当前无待领补偿', '');
      }
    } catch (e) {
      toast('补偿检查失败：' + e.message, 'err');
    }
  })();
  try {
    await compScanInFlight;
  } finally {
    compScanInFlight = null;
    done();
  }
}

// 领取按钮走事件委托：列表每次重渲染都整块换 innerHTML，绑在具体节点上必丢。
if ($('compList')) $('compList').addEventListener('click', async e => {
  const b = e.target.closest('[data-comp-uid]');
  if (!b) return;
  const done = setBusy(b);
  try {
    const r = await api('accounts/' + encodeURIComponent(b.dataset.compUid) + '/compensation', { method: 'POST' });
    const res = r.result || {};
    if (res.claimed) toast('已领取 ' + fmtTok(res.credit || 0) + ' 积分', 'ok');
    else if (res.error) toast('查询失败，未能确认是否有补偿', 'err');
    else if (res.skip) toast(res.skip_msg || '无需领取', '');
    else toast('领取失败：未知结果', 'err');
    await loadCompensation();
    loadOverview(true);
  } catch (err) {
    toast('领取失败：' + err.message, 'err');
  } finally {
    done();   // 原先没有 finally：请求失败时按钮会一直灰着，直到列表重渲染
  }
});

if ($('btnCompRefresh')) $('btnCompRefresh').onclick = () => triggerCompensationScan($('btnCompRefresh'));
if ($('btnCompCheck')) $('btnCompCheck').onclick = () => triggerCompensationScan($('btnCompCheck'));

const ACCOUNT_BATCH_ACTIONS = [
  ['检查补偿', 'btnCompCheck'],
  ['同步昵称', 'btnNickSync'],
  ['全部签到', 'btnCheckinAll'],
  ['旅行巡检', 'btnTravelAll'],
  ['活跃上报', 'btnActivityAll'],
  ['全部保活', 'btnKeepaliveAll'],
];
if ($('btnAccBatch') && window.WBControls && typeof WBControls.menu === 'function') {
  $('btnAccBatch').addEventListener('click', () => {
    WBControls.menu($('btnAccBatch'), ACCOUNT_BATCH_ACTIONS.map(([label, id]) => ({
      label,
      onPick: () => { const target = $(id); if (target) target.click(); },
    })));
  });
  document.body.classList.add('batch-menu-ready');
}

if ($('btnCompClaimAll')) $('btnCompClaimAll').onclick = async () => {
  const b = $('btnCompClaimAll');
  const done = setBusy(b);
  try {
    const r = await api('compensation_all', { method: 'POST' });
    const s = r.summary || {};
    // 顺序要紧：先看有没有账号没拿到结论，再看有没有领到。
    // 只按 claimed 判定的话，「全部查询失败」会被说成「当前没有待领补偿」，
    // 把故障说成了「没活动」——比不说更糟。
    if (s.errored) {
      toast(s.errored + ' 个账号查询失败，未能确认是否有补偿', 'err');
    } else if (s.claimed) {
      toast('已领取 ' + s.claimed + ' 个账号，共 ' + fmtTok(s.credit || 0) + ' 积分', 'ok');
    } else {
      toast('当前没有待领补偿', '');
    }
    await loadCompensation();
    loadOverview(true);
  } catch (e) {
    toast('领取失败：' + e.message, 'err');
  } finally {
    done();
  }
};

/* ── 轮询 ─────────────────────────────────────────────────────────── */
/* markScrollables 给「内容比容器宽」的表格加一条 sticky 提示：
   1025–1199 这类窄桌面档仍然需要横向滚动，但滚动条在触控板/隐藏滚动条下不可见，
   用户会以为最右边的操作列不存在。提示用 ::before 渲染，不额外造 DOM。 */
function markScrollables() {
  document.querySelectorAll('.tbl-wrap').forEach(w => {
    w.classList.toggle('scroll-x', w.scrollWidth > w.clientWidth + 4);
  });
}
addEventListener('resize', () => {
  clearTimeout(markScrollables._t);
  markScrollables._t = setTimeout(markScrollables, 150);
});

function refreshVisible() {
  if (typeof document !== 'undefined' && document.hidden) return;
  if (!authed) return;
  lastRefreshAt = Date.now();
  if (view === 'accounts' || view === 'overview') { loadOverview({ quiet: true, poll: true }); renderCachedCompensation(); }
  else if (view === 'logs') loadLogs({ quiet: true });
  else if (view === 'taskscenter') reattachQueueView();
}
function start() {
  authed = true;
  lastRefreshAt = Date.now();
  // 登录完成后再按当前 hash 拉起视图数据；深链不能在未鉴权阶段提前请求。
  loadCurrentSubview();
  if (refTimer) clearInterval(refTimer);
  refTimer = setInterval(refreshVisible, 5000);
  syncAuthUi();
}
function stopTimers() {
  authed = false;
  if (refTimer) { clearInterval(refTimer); refTimer = null; }
  try { if (queueTimer) { clearInterval(queueTimer); queueTimer = null; } } catch (e) { /* TDZ 兜底 */ }
  try { if (chTimer) { clearInterval(chTimer); chTimer = null; } } catch (e) { /* TDZ 兜底 */ }
}
if (typeof document !== 'undefined' && document.addEventListener) {
  document.addEventListener('visibilitychange', () => {
    if (!document.hidden && authed && Date.now() - lastRefreshAt > 5000) refreshVisible();
  });
}
async function boot() {
  // 旧版本把网关密钥写进 localStorage；升级后立即清掉，不再保留可直接使用的凭据。
  try { localStorage.removeItem(LEGACY_LS_KEY); } catch (e) { /* 隐私模式/测试桩 */ }
  try {
    const s = await loadAuthState();
    syncAuthUi();
    if (s.mode === 'none' || s.authenticated) start();
    else showLogin(s);
  } catch (e) {
    showLogin(null);
  }
}

/* ── 积分任务 ─────────────────────────────────────────────────────── */
let taskUID = null;

// 可自动完成的任务（与后端 autoActions 表一致）：判据为行为事件、可经网关复现。
// 其余任务需在官方客户端内交互，面板只展示指引（行 title 提示）。
// 注意：键含点号（Model_chat_GLM5.2）必须加引号，否则会被解析成属性访问 + 数字字面量。
const AUTO_TASKS = {
  'chat_5': '上报 5 条对话活跃事件（自动补足差额）',
  'first_buddy': '上报解锁 → 同意协议 → 领取第一只 Buddy',
  'Model_chat_GLM5.2': '接受任务 → glm-5.2 真实对话一次 → 对齐模型上报',
  'RichMeow_Chat': '桌面指纹事件链上报（已验证可点亮）',
  'Buddy_App': '上报「进入 Buddy 应用」事件链（已验证可点亮）',
  'Buddy_App_QQ': '上报「进入企鹅教师助手」事件链（已验证可点亮）',
  'automation_1': '上报「定时任务创建」事件（已验证可点亮）',
  'Library_read': '上报「读资料库介绍」事件（已验证可点亮）',
  'template_5': '上报「使用模板创建任务」事件组 ×5（三账号实测点亮）',
  'playbook_prompt': '上报「灵感案例做同款发送 Prompt」事件组（三账号实测点亮）',
  'create_canvas': '上报「设计创意画布创建」事件组（三账号实测点亮，+300 分）',
  'expert_5': '真实专家召唤+使用链 ×5（专家市场+真实 chat，三账号实测点亮）',
  'Expert_team_use_3': '真实专家团召唤+使用链 ×3（三账号实测点亮）',
  'Hp_Appearance': '设置主题 API + 皮肤生效事件（两账号实测点亮）',
  'black_cat': '夜猫子：23:00–08:00 窗口内 glm-5.2 对话补足（窗口外提示等 23 点排程）',
  'Expert_lighthouse': '真实轻量云专家召唤+使用链（真实对话 requestId，两账号实测点亮）',
  'skill_1': '真实对话 + skill_info 技能加载事件（实测点亮）',
  'school_season': '校园日（小程序口径）：accept → mini 对话+activityId 上报 → 领奖（+100c+5e）',
  'Sequential_Tasks_1': '小程序首对话（小程序口径）：accept → mini 对话上报 → 领奖（+100c+5e）',
  'Sequential_Tasks_2': '小程序选专家对话（小程序口径）：市场专家 id → accept → expert_actual_use 上报 → 领奖（+200c+5e）',
  'Sequential_Tasks_3': '小程序五次对话（小程序口径）：accept → mini 对话上报 ×5（自动补差额）→ 领奖（+300c+5e）',
  'Sequential_Tasks_4': '小程序定时任务（预留，每日零点解锁一环）：accept → 定时任务创建事件 → 领奖（判据待解锁验证）',
  'Sequential_Tasks_5': '小程序使用 GLM5.2（预留）：accept → 带模型字段的 mini 对话上报 → 领奖（判据待解锁验证）',
  'Sequential_Tasks_6': '小程序十次对话（预留）：accept → mini 对话上报 ×target（自动补差额）→ 领奖',
  'Sequential_Tasks_7': '体验灵感功能（预留，疑 PC 口径）：accept → 灵感事件组（PC+mp 双形态）→ 领奖（判据待解锁验证）',
  'expert_use_maidehao': '体验「中国电商运营专家」：真实召唤 + 一次真实对话 + expert_actual_use 上报',
  'expert_use_douyinyin': '体验「抖音策略师」：真实召唤 + 一次真实对话 + expert_actual_use 上报',
  'expert_use_shangjia_xuanchuan': '体验「商家宣传页与海报设计师」：真实召唤 + 一次真实对话 + expert_actual_use 上报',
  'expert_use_bowangwang': '体验「直播电商教练」：真实召唤 + 一次真实对话 + expert_actual_use 上报',
  'WorkBuddy_Valorant': '体验「无畏契约拼豆专家」：按名查专家市场 → 真实召唤 + 对话 + 上报'
};

function openTasks(uid) {
  taskUID = uid;
  $('taskWho').textContent = shortUid(uid);
  $('taskWho').title = uid;
  openVeil('taskVeil');
  $('btnTaskReload').hidden = false;
  loadTasks();
}
function closeTasks() { closeVeil('taskVeil'); taskUID = null; }
$('btnCloseTask').onclick = closeTasks;
$('btnTaskReload').onclick = loadTasks;

// 全部接受：把该账号未接受的任务一次性报名（幂等，跳过已接受/已领取）。
$('btnTaskAcceptAll').onclick = async () => {
  if (!taskUID) return;
  const btn = $('btnTaskAcceptAll');
  const done = setBusy(btn, '接受中…');
  try {
    const r = await api('accounts/' + encodeURIComponent(taskUID) + '/tasks/accept_all', { method: 'POST' });
    const n = r.accepted || 0;
    if (r.failed && r.failed.length) {
      toast(`已接受 ${n} 个，${r.failed.length} 个被上游拒绝（可重试）`, 'err');
    } else {
      toast(n ? `已接受 ${n} 个任务` : (r.message || '所有任务均已接受'), 'ok');
    }
  } catch (e) { toast(e.message, 'err'); }
  finally { done('全部接受'); loadTasks(); }
};

// 一键完成全部可自动任务（耗时较长：含真实对话，逐项回读验证）。
$('btnTaskAutoAll').onclick = async () => {
  if (!taskUID) return;
  const btn = $('btnTaskAutoAll');
  if (!(await askConfirm({
    title: '一键完成可自动任务', confirmText: '开始执行',
    body: '将依次执行：补报对话事件、领取 Buddy、glm-5.2 对话、尝试上报。\n过程约 1–2 分钟（含真实对话），确认继续？'
  }))) return;
  const done = setBusy(btn, '执行中…');
  try {
    const r = await api('accounts/' + encodeURIComponent(taskUID) + '/tasks/auto_all', { method: 'POST' });
    const okN = (r.results || []).filter(x => x.status === 'done').length;
    const skipN = (r.results || []).filter(x => x.status === 'skipped').length;
    const errN = (r.results || []).filter(x => x.status === 'error').length;
    toast(`执行完成：成功 ${okN} 项，跳过 ${skipN} 项${errN ? '，失败 ' + errN + ' 项' : ''}`, errN ? 'err' : 'ok');
    console.log('auto_all results:', r.results);
  } catch (e) { toast(e.message, 'err'); }
  finally { done('一键完成可自动任务'); loadTasks(); }
};

async function loadTasks() {
  if (!taskUID) return;
  const st = $('taskState'), tb = $('taskTable');
  st.hidden = false;
  st.className = 'state';
  st.innerHTML = '<span class="dots">查询中</span>';
  tb.hidden = true;
  try {
    const d = await api('accounts/' + encodeURIComponent(taskUID) + '/tasks');
    const list = d.tasks || [];
    if (!list.length) {
      st.className = 'state';
      st.textContent = '该账号暂无任务';
      return;
    }
    // 有进度或可领取的排前面，已领取沉底——一眼看到"现在该做什么"。
    list.sort((a, b) => (a.claimed - b.claimed) || (b.claimable - a.claimable) || String(a.task_code).localeCompare(String(b.task_code)));
    $('taskBody').innerHTML = list.map(t => {
      // 进度：current 可能缺失（0 或被上游省略）——用 ?? 兜底，避免渲染成 "undefined / N"
      const cur = t.current ?? 0, tgt = t.target ?? 0;
      const prog = tgt ? cur + ' / ' + tgt : (tgt === 0 && cur > 0 ? String(cur) : '—');
      const parts = [];
      // 「+300 分 +8 能 Buddy」这种缩写既看不出单位也看不出对象：补全成
      // 「+300 积分 · +8 能量 · Buddy」，分隔符用中点而不是空格。
      if (t.credit) parts.push('+' + t.credit + ' 积分');
      if (t.energy) parts.push('+' + t.energy + ' 能量');
      if (t.reward_buddy) parts.push('Buddy');
      const reward = parts.length ? parts.join(' · ') : '—';
      const badge = t.claimed ? '<span class="tag ok">已领取</span>'
        : t.claimable ? '<span class="tag warn">可领取</span>'
        : t.locked ? '<span class="tag mute">未解锁</span>'
        : t.accept_status === 'accepted' ? '<span class="tag mute">进行中</span>'
        : '<span class="tag mute">未接受</span>';
      const acted = t.claimed || t.locked ? ''
        : t.claimable ? '<button class="xs primary" data-t="claim" data-c="' + esc(t.task_code) + '">领取</button>'
        : AUTO_TASKS[t.task_code] ? '<button class="xs primary" data-t="auto" data-c="' + esc(t.task_code) + '" title="' + esc(AUTO_TASKS[t.task_code]) + '">一键完成</button>'
        : t.accept_status === 'accepted' ? ''
        : '<button class="xs" data-t="accept" data-c="' + esc(t.task_code) + '">接受</button>';
      // 操作指引（description/task_desc）挂 title 提示：如何完成交给用户看
      const tip = [t.title, t.task_desc || t.description, t.jump_url ? '跳转：' + t.jump_url : ''].filter(Boolean).join('\n');
      return '<tr title="' + esc(tip) + '"><td class="mark" aria-hidden="true"><i></i></td>' +
        '<td class="who"><div class="nm">' + esc(t.title || t.task_code) + '</div><div class="id">' + esc(t.task_code) + (t.tag ? ' · ' + esc(t.tag) : '') + '</div></td>' +
        '<td class="num">' + esc(prog) + '</td>' +
        '<td class="num">' + esc(reward) + '</td>' +
        '<td>' + badge + '</td>' +
        '<td class="acts">' + acted + '</td></tr>';
    }).join('');
    st.hidden = true;
    tb.hidden = false;
  } catch (e) {
    st.className = 'state err';
    st.textContent = e.message;
  }
}

$('taskBody').addEventListener('click', async ev => {
  const b = ev.target.closest('button[data-t]');
  if (!b || !taskUID) return;
  const kind = b.dataset.t, code = b.dataset.c;
  const done = setBusy(b);
  try {
    if (kind === 'auto') {
      // 一键完成：后端执行动作 → 回读进度 → 汇报（耗时可到分钟级，含真实对话）
      b.textContent = '执行中…';
      const r = await api('accounts/' + encodeURIComponent(taskUID) + '/tasks/auto', {
        method: 'POST', body: JSON.stringify({ task_code: code })
      });
      if (r.skipped) {
        toast(r.message || '已跳过', 'ok');
      } else {
        const advanced = r.progress_before !== r.progress_after;
        let msg = r.message || '已执行';
        if (r.progress_after) msg += `（进度 ${r.progress_before} → ${r.progress_after}）`;
        if (r.claimed) msg += '，奖励已自动到账';
        else if (r.claimable) msg += r.claim_error ? '，可点「领取」重试' : '';
        else if (r.attempt && !advanced) msg += '；进度未动，该任务可能需要官方客户端';
        toast(msg, (r.claimed || advanced) ? 'ok' : 'err');
      }
      loadOverview(true);
    } else {
      const path = 'accounts/' + encodeURIComponent(taskUID) + '/tasks/' + (kind === 'claim' ? 'claim' : 'accept');
      const body = kind === 'claim' ? { task_code: code } : { task_codes: [code] };
      await api(path, { method: 'POST', body: JSON.stringify(body) });
      toast(kind === 'claim' ? '已领取奖励' : '已接受任务', 'ok');
      if (kind === 'claim') loadOverview(true);
    }
  } catch (e) { toast(e.message, 'err'); }
  finally { done(); loadTasks(); }
});

/* ── 任务中心：开学季 + 全账号扫描/队列 ──────────────────────────── */
const SCHOOL_TITLES = {
  share_invite: '分享活动 +100c', desktop_chat_1_time: '桌面端体验 +100c（单次）',
  chat_3_times: '和 AI 对话 3 次 +50c', expert_use: '召唤开学季专家 +50c',
  task_student_verify: '学生认证 +100c（需真实认证，不做）',
};

/* ── 精简 QR 编码器（券码二维码用）────────────────────────────────────
   规格子集：byte 模式、ECC L、版本 1-5（全部单纠错块，免块交织）、固定掩码 0。
   完整性：规范允许任选掩码（解码器按格式信息位自行去掩码），固定掩码不影响
   可扫描性；已用 python qrcode 库对多输入多版本做逐像素交叉验证（强制 byte
   模式 + mask 0，5/5 全部 diff=0）。面板 CSP 只允许 self，外链 QR 服务不可用。 */
// qr_gen.js —— 精简 QR 编码器（浏览器用 + node 可跑交叉验证）
// 规格子集：byte 模式、ECC L、版本 1-5（全部单纠错块，免块交织）、固定掩码 0。
// 完整性说明：规范允许编码器任选掩码（解码器按格式信息位自行去掩码），
// 固定掩码不影响可扫描性；券码为短文本，v1-5（26 字节起）绰绰有余。

// GF(256) 对数/指数表（本原多项式 0x11d）
const QR_EXP = new Array(512), QR_LOG = new Array(256);
(() => {
  let x = 1;
  for (let i = 0; i < 255; i++) { QR_EXP[i] = x; QR_LOG[x] = i; x <<= 1; if (x & 0x100) x ^= 0x11d; }
  for (let i = 255; i < 512; i++) QR_EXP[i] = QR_EXP[i - 255];
})();
const gmul = (a, b) => (a && b) ? QR_EXP[QR_LOG[a] + QR_LOG[b]] : 0;

// 各版本参数（下标 = 版本-1）：[数据码字数, 纠错码字数]，ECC L 单块
const QR_V = [[19, 7], [34, 10], [55, 15], [80, 20], [108, 26]];
// 对齐图案中心坐标（v2+；与定位图案重叠的位置在放置时跳过）
const QR_ALIGN = [[], [6, 18], [6, 22], [6, 26], [6, 30]];
const QR_MASK = (r, c) => (r + c) % 2 === 0; // 掩码模式 0

// 生成多项式（最高次系数在前，g[0] 恒为 1）
function qrGenPoly(deg) {
  let g = [1];
  for (let i = 0; i < deg; i++) {
    const a = QR_EXP[i], ng = new Array(g.length + 1).fill(0);
    ng[0] = g[0];
    for (let j = 1; j < g.length; j++) ng[j] = g[j] ^ gmul(a, g[j - 1]);
    ng[g.length] = gmul(a, g[g.length - 1]);
    g = ng;
  }
  return g;
}

// Reed-Solomon 求余（综合除法），返回 deg 个纠错码字
function rsRem(data, deg) {
  const g = qrGenPoly(deg);
  const res = data.concat(new Array(deg).fill(0));
  for (let i = 0; i < data.length; i++) {
    const f = res[i];
    if (f) for (let j = 0; j < g.length; j++) res[i + j] ^= gmul(g[j], f);
  }
  return res.slice(data.length);
}

// 文本 → 码字流（byte 模式：0100 + 8 位计数 + 数据 + 终止符 + 0xEC/0x11 填充）
function qrDataCodewords(text, dataCap) {
  const bytes = Array.from(new TextEncoder().encode(text));
  const bits = [];
  const push = (val, n) => { for (let i = n - 1; i >= 0; i--) bits.push((val >> i) & 1); };
  push(4, 4);            // byte 模式
  push(bytes.length, 8); // v1-9 计数 8 位
  for (const b of bytes) push(b, 8);
  const cap = dataCap * 8;
  push(0, Math.min(4, cap - bits.length));   // 终止符
  while (bits.length % 8) bits.push(0);
  const out = [];
  for (let i = 0; i < bits.length; i += 8) {
    let v = 0; for (const b of bits.slice(i, i + 8)) v = (v << 1) | b;
    out.push(v);
  }
  for (let p = 0; out.length < dataCap; p ^= 1) out.push(p ? 0x11 : 0xEC);
  return out;
}

// 主入口：text → 布尔矩阵（true=深色模块）
function qrMatrix(text) {
  const bytes = Array.from(new TextEncoder().encode(text));
  // 版本选择：需求 ≈ 2 码字头 + 文本长度，取首个放得下的版本
  let ver = 0;
  for (let v = 0; v < QR_V.length; v++) { if (bytes.length + 2 <= QR_V[v][0]) { ver = v + 1; break; } }
  if (!ver) throw new Error('QR: text too long (>' + QR_V[4][0] + ' bytes)');
  const [dataCap, ecCap] = QR_V[ver - 1];
  const n = 17 + 4 * ver;

  const M = Array.from({ length: n }, () => new Array(n).fill(false));
  const F = Array.from({ length: n }, () => new Array(n).fill(false)); // 功能模块占位

  const setF = (r, c, v) => { M[r][c] = v; F[r][c] = true; };
  // 定位图案 + 分隔带
  const finder = (r0, c0) => {
    for (let r = -1; r <= 7; r++) for (let c = -1; c <= 7; c++) {
      const rr = r0 + r, cc = c0 + c;
      if (rr < 0 || cc < 0 || rr >= n || cc >= n) continue;
      const dark = r >= 0 && r <= 6 && c >= 0 && c <= 6 && (r === 0 || r === 6 || c === 0 || c === 6 || (r >= 2 && r <= 4 && c >= 2 && c <= 4));
      setF(rr, cc, dark);
    }
  };
  finder(0, 0); finder(0, n - 7); finder(n - 7, 0);
  // 校正图形（仅贯穿两定位图案之间：8..n-9，不得覆盖定位图案本体）
  for (let r = 8; r <= n - 9; r++) setF(r, 6, r % 2 === 0);
  for (let c = 8; c <= n - 9; c++) setF(6, c, c % 2 === 0);
  // 对齐图案（v2+，跳过与定位重叠处）
  const align = QR_ALIGN[ver - 1] || [];
  for (const ar of align) for (const ac of align) {
    if (F[ar][ac]) continue;
    for (let r = -2; r <= 2; r++) for (let c = -2; c <= 2; c++)
      setF(ar + r, ac + c, Math.max(Math.abs(r), Math.abs(c)) !== 1);
  }
  // 暗模块 + 格式信息（ECC L=01，掩码 0）——BCH(15,5) + 0x5412 异或。
  // 位序遵循规范（与 python qrcode 逐位对齐验证）：bit i 从 LSB 起数，
  // 副本一走左上角 L 形、副本二走右下 L 形。
  let fmt = (1 << 3) | 0; // L<<3 | mask
  let rem = fmt << 10;
  for (let i = 14; i >= 10; i--) if ((rem >> i) & 1) rem ^= 0x537 << (i - 10);
  fmt = ((fmt << 10) | rem) ^ 0x5412; // 15 位
  const fb = i => (fmt >> i) & 1;
  // 副本一（左上）：位 0..5 → (i,8)；6 → (7,8)；7 → (8,8)
  for (let i = 0; i <= 5; i++) setF(i, 8, !!fb(i));
  setF(7, 8, !!fb(6)); setF(8, 8, !!fb(7));
  // 副本一续 + 副本二（右下）：位 8..14 → (n-15+i, 8)；位 0..7 → (8, n-1-i)；8 → (8,7)；9..14 → (8,14-i)
  for (let i = 8; i <= 14; i++) setF(n - 15 + i, 8, !!fb(i));
  for (let i = 0; i <= 7; i++) setF(8, n - 1 - i, !!fb(i));
  setF(8, 7, !!fb(8));
  for (let i = 9; i <= 14; i++) setF(8, 14 - i, !!fb(i));
  // 暗模块（恒为深色，位于副本一垂直段末端）
  setF(n - 8, 8, true);


  // 数据码字 + 纠错码字 → 位流
  const dcw = qrDataCodewords(text, dataCap);
  const cw = dcw.concat(rsRem(dcw, ecCap));
  const bits = [];
  for (const b of cw) for (let i = 7; i >= 0; i--) bits.push((b >> i) & 1);

  // 蛇形放置（成对列，从右向左，跳过第 6 列），写数据时直接异或掩码
  let bi = 0, up = true;
  for (let x = n - 1; x > 0; x -= 2) {
    if (x === 6) x--;
    for (let i = 0; i < n; i++) {
      const r = up ? n - 1 - i : i;
      for (const c of [x, x - 1]) {
        if (F[r][c]) continue;
        const bit = bi < bits.length ? bits[bi++] : 0;
        M[r][c] = bit ? !QR_MASK(r, c) : QR_MASK(r, c);
      }
    }
    up = !up;
  }
  return M;
}

// 矩阵 → SVG（quiet zone 4 模块）
function qrSVG(M, px) {
  const n = M.length, q = 4, total = n + q * 2;
  let s = '<svg viewBox="0 0 ' + total + ' ' + total + '" width="' + px + '" height="' + px + '" shape-rendering="crispEdges" role="img" style="background:#fff">';
  for (let r = 0; r < n; r++) for (let c = 0; c < n; c++)
    if (M[r][c]) s += '<rect x="' + (c + q) + '" y="' + (r + q) + '" width="1" height="1"/>';
  return s + '</svg>';
}

/* ── 开学季券码查询（弹窗，仿活动页 #/prizes?tab=vouchers）──────────── */
/* copyText：clipboard API 只在 secure context（https/localhost）可用，
   远程 http 面板会拿不到 navigator.clipboard → 降级 execCommand。 */
function copyText(text) {
  if (navigator.clipboard && window.isSecureContext) return navigator.clipboard.writeText(text);
  return new Promise((resolve, reject) => {
    const ta = document.createElement('textarea');
    ta.value = text;
    ta.style.cssText = 'position:fixed;opacity:0';
    document.body.appendChild(ta);
    ta.select();
    try { document.execCommand('copy') ? resolve() : reject(new Error('copy failed')); }
    catch (e) { reject(e); }
    finally { ta.remove(); }
  });
}

function vcCard(v) {
  const expired = v.valid_to && new Date(v.valid_to) < new Date();
  return '<div class="vc' + (expired ? ' expired' : '') + '">' +
    '<div class="hd"><span class="nm">' + esc(v.prize_name || v.sku_code || '券') + '</span>' +
    (expired ? '<span class="tag bad">已过期</span>' : '<span class="tag ok">可使用</span>') + '</div>' +
    '<div class="meta">' +
      (v.valid_to ? '有效期至 ' + esc(v.valid_to) : '长期有效') +
      (v.granted_at ? ' · ' + esc(v.granted_at.slice(0, 10)) + ' 抽中' : '') +
    '</div>' +
    '<div class="sep"></div>' +
    '<div class="ft"><span class="lab">券码</span><code>' + esc(v.code || '-') + '</code>' +
    '<span class="acts">' +
      (v.code ? '<button class="xs ghost" data-qr="' + esc(v.code) + '">二维码</button>' : '') +
      '<button class="xs ghost" data-copy="' + esc(v.code || '') + '">复制</button>' +
    '</span></div>' +
    '</div>';
}

function renderVouchers(d) {
  const body = $('vcBody');
  const arr = (d && d.accounts) || [];
  if (d && d.scanning && !arr.length) {
    body.innerHTML = '<div class="state"><span class="dots">串行查询中 (' + (d.done || 0) + '/' + (d.total || 0) + ')</span></div>';
    $('vcNote').textContent = '扫描中 (' + (d.done || 0) + '/' + (d.total || 0) + ')…';
    return;
  }
  if (!d || (!parseAPITime(d.fetched_at) && !arr.length)) {
    body.innerHTML = '<div class="empty"><div class="big">🎟️</div>尚未查询券码<div class="d">点击右下角「刷新」按串行防探测节奏查询全部 CN 账号</div></div>';
    $('vcNote').textContent = '尚未查询（仅展示缓存）';
    return;
  }
  const ok = arr.filter(a => !a.error);
  const total = ok.reduce((n, a) => n + (a.vouchers || []).length, 0);
  body.innerHTML = ok.filter(a => (a.vouchers || []).length).map(a =>
    '<div class="vc-acct"><span class="nm">' + esc(a.nickname || a.uid) + '</span>' +
    '<span>' + a.vouchers.length + ' 张</span></div>' +
    a.vouchers.map(vcCard).join('')
  ).join('') || '<div class="empty"><div class="big">🎟️</div>还没有抽到券</div>';
  const age = parseAPITime(d.fetched_at) ? ' · 更新于 ' + ago(d.fetched_at) : '';
  $('vcNote').textContent = (total ? total + ' 张券 · ' + ok.filter(a => !(a.vouchers || []).length).length + ' 个账号未抽中' : '0 张券') + age;
  const errs = arr.filter(a => a.error);
  if (errs.length) {
    body.insertAdjacentHTML('beforeend', '<div class="note txt-warn mt-2">查询失败：' +
      errs.map(a => esc(a.nickname || a.uid.slice(0, 8)) + '（' + esc(shortErr(a.error)) + '）').join('、') + '</div>');
  }
  body.querySelectorAll('button[data-copy]').forEach(b => b.onclick = async () => {
    try { await copyText(b.dataset.copy); toast('券码已复制', 'ok'); }
    catch (e) { toast('复制失败，请手动选择券码', 'err'); }
  });
  // 二维码：券码本体编码为 QR（到店出示扫描），点击切换显示/隐藏
  body.querySelectorAll('button[data-qr]').forEach(b => b.onclick = () => {
    const card = b.closest('.vc');
    const old = card.querySelector('.vc-qr');
    if (old) { old.remove(); return; }
    const box = document.createElement('div');
    box.className = 'vc-qr';
    try { box.innerHTML = qrSVG(qrMatrix(b.dataset.qr), 148); }
    catch (e) { box.innerHTML = '<span class="note">二维码生成失败：' + esc(shortErr(e.message)) + '</span>'; }
    card.appendChild(box);
  });
}

let vouchersInFlight = null;
async function loadSchoolVouchers(force) {
  if (vouchersInFlight) { await vouchersInFlight; return; }
  openVeil('vcVeil');
  const body = $('vcBody');
  const btn = force ? $('btnVcRefresh') : $('btnSchoolVouchers');
  const done = setBusy(btn, force ? '查询中…' : '读取中…');
  if (force) {
    body.innerHTML = '<div class="state"><span class="dots">正在启动串行查询</span></div>';
    $('vcNote').textContent = '';
  }
  vouchersInFlight = (async () => {
    try {
      let d;
      if (force) {
        d = await api('school/vouchers/refresh', { method: 'POST' });
        renderVouchers(d);
        if (d && d.scanning) {
          d = await pollUntilIdle(
            () => api('school/vouchers'),
            res => res && res.scanning,
            res => {
              renderVouchers(res);
              if (btn && res && res.total) btn.textContent = '查询中 (' + (res.done || 0) + '/' + res.total + ')…';
            },
            { interval: 1200, maxAttempts: 240 }
          );
        }
      } else {
        d = await api('school/vouchers');
      }
      renderVouchers(d);
    } catch (e) {
      body.innerHTML = '<div class="state err">' + esc(shortErr(e.message)) + '</div>';
    }
  })();
  try {
    await vouchersInFlight;
  } finally {
    vouchersInFlight = null;
    done(force ? '刷新' : '查询券码');
  }
}
$('btnSchoolVouchers').onclick = () => loadSchoolVouchers(false);
$('btnVcClose').onclick = () => closeVeil('vcVeil');
$('btnVcRefresh').onclick = () => loadSchoolVouchers(true);

/* 成长任务队列。lastQueueSeq 记录本页启动过的队列代次：执行结束后的残留 items
   （running=false 但 seq 停在旧值）不再回写视图——否则扫描结果 3 秒后被上一轮
   队列状态覆盖。 */
let queueTimer = null, lastQueueSeq = 0, scanInFlight = null;
const GROWTH_TITLES = {}; // code → 展示名（扫描时从任务列表带出）
function applyScanView(d) {
  qcScanLoaded = true;
  const errBox = $('qcErrBox');
  if (errBox) {
    const errs = ((d && d.accounts) || []).filter(a => a && a.growth_error);
    if (errs.length) {
      const sample = errs.slice(0, 3).map(a => esc(a.nickname || String(a.uid || '').slice(0, 8)) + '（' + esc(shortErr(a.growth_error, 60)) + '）').join('；');
      errBox.innerHTML = '<b>有 ' + errs.length + ' 个账号扫描成长任务失败</b>：' + sample + (errs.length > 3 ? ' 等' : '');
      errBox.hidden = false;
    } else {
      errBox.hidden = true;
      errBox.textContent = '';
    }
  }
  const items = groupItems(d || {});
  if (!items.length && !((d && d.accounts) || []).length) {
    renderQueue([], null, '账号池是空的', '先去「账号池」用浏览器登录一个账号，再回来扫描成长任务。');
  } else {
    renderQueue(items, null, '没有待办任务 🎉', '全部账号的成长任务与开学季活动都已完成，明日再来。');
  }
}
$('btnScanAll').onclick = async () => {
  if (scanInFlight) { await scanInFlight; return; }
  const b = $('btnScanAll');
  if (queueTimer) { clearInterval(queueTimer); queueTimer = null; }
  const done = setBusy(b, '扫描中…');
  scanInFlight = (async () => {
    try {
      let d = await api('tasks/scan_all', { method: 'POST' });
      if (d && d.scanning) {
        d = await pollUntilIdle(
          () => api('tasks/scan'),
          res => res && res.scanning,
          res => {
            if (res && res.total) b.textContent = '扫描中 (' + (res.done || 0) + '/' + res.total + ')…';
          },
          { interval: 1200, maxAttempts: 240 }
        );
      }
      applyScanView(d);
    } catch (e) { toast(e.message, 'err'); }
  })();
  try {
    await scanInFlight;
  } finally {
    scanInFlight = null;
    done('扫描待办');
  }
};
$('btnRunQueue').onclick = async () => {
  const conc = Number($('qcConc').value) || 1;
  if (!(await askConfirm({
    title: '执行全部待办', confirmText: '开始执行',
    body: '扫描全部账号待办并排队执行（账号并发 ' + conc + '，账号内串行）。\n含真实对话的任务耗时较长，确认继续？'
  }))) return;
  const b = $('btnRunQueue');
  const done = setBusy(b, '启动中…');
  try {
    const r = await api('tasks/run_queue', { method: 'POST', body: JSON.stringify({ concurrency: conc }) });
    if (!r.started) { toast(r.message || '没有待办任务', 'ok'); return; }
    lastQueueSeq = r.seq || 0;
    toast('队列已启动：' + r.total + ' 项（并发 ' + conc + '）', 'ok');
    startQueuePolling();
  } catch (e) { toast(e.message, 'err'); }
  finally { done('执行全部待办'); }
};
// 扫描结果 → 分组条目（无执行状态）
function groupItems(d) {
  const groups = [];
  for (const a of (d.accounts || [])) {
    const rows = [];
    for (const t of (a.growth || [])) {
      GROWTH_TITLES[t.task_code] = t.title || t.task_code;
      rows.push({ kind: 'growth', code: t.task_code, prog: t.target ? t.current + '/' + t.target : '—', status: 'scan' });
    }
    if (rows.length) groups.push({ uid: a.uid, nick: a.nickname, rows });
  }
  return groups;
}
const ST_WORDS = { done: '完成', running: '执行中', error: '失败', skipped: '跳过', pending: '排队', scan: '待执行' };
function qrowHTML(it) {
  const isSchool = it.kind === 'school';
  const title = isSchool ? '开学季闭环' : (GROWTH_TITLES[it.code] || it.code);
  const dotCls = it.status === 'scan' ? 'wait' : it.status === 'running' ? 'run' : it.status === 'error' ? 'err' : it.status === 'skipped' ? 'skip' : it.status === 'done' ? 'done' : 'wait';
  const stWord = it.status === 'scan' ? '待执行' : (ST_WORDS[it.status] || it.status);
  return '<div class="qrow" title="' + esc(it.message || '') + '">' +
    '<span class="code">' + esc(it.code) + '</span>' +
    '<span class="name"><span class="t">' + esc(title) + '</span>' + (isSchool ? '<span class="tag mute">开学季</span>' : '') + '</span>' +
    '<span class="prog">' + esc(it.prog || '') + '</span>' +
    '<span class="st"><span class="qdot ' + dotCls + '"></span>' + stWord + '</span>' +
    '<span class="msg">' + esc(it.message || '') + '</span>' +
    '</div>';
}
function qcSyncFoldBtn() {
  if ($('btnQcFoldAll')) $('btnQcFoldAll').textContent = qcAllFolded ? '展开全部' : '全部折叠';
}
function renderQueue(groups, progress, emptyTitle, emptyDesc) {
  qcLastGroups = groups || [];
  qcLastProgress = progress;
  if (emptyTitle !== undefined) qcLastEmptyTitle = emptyTitle;
  if (emptyDesc !== undefined) qcLastEmptyDesc = emptyDesc;
  const empty = $('tcEmpty'), list = $('qcList');
  if (!groups.length) {
    empty.style.display = '';
    // v3 把空态标题从 .t 换成了 .big，这里漏改会让「扫描完没有待办」直接抛
    // TypeError（用户看到错误 toast，而不是「没有待办任务 🎉」）。
    const titleEl = empty.querySelector('.big');
    if (emptyTitle && titleEl) titleEl.textContent = emptyTitle;
    if (emptyDesc) empty.querySelector('.d').textContent = emptyDesc;
    list.innerHTML = '';
    $('qProg').hidden = true; $('qcSummary').textContent = '';
    $('btnRunQueue').disabled = true;
    return;
  }
  $('btnRunQueue').disabled = false;
  empty.style.display = 'none';
  const q = ($('qcQ') && $('qcQ').value || '').trim().toLowerCase();
  const stF = ($('qcStatus') && $('qcStatus').value) || '';
  const filteredGroups = [];
  let totalAll = 0, totalShown = 0;
  for (const g of groups) {
    totalAll += g.rows.length;
    const gMatch = q && (String(g.nick || '').toLowerCase().includes(q) || String(g.uid || '').toLowerCase().includes(q));
    const rows = g.rows.filter(it => {
      if (stF && it.status !== stF) return false;
      if (q && !gMatch) {
        const title = it.kind === 'school' ? '开学季闭环' : (GROWTH_TITLES[it.code] || it.code);
        const hay = [it.code, title, it.message].filter(Boolean).join(' ').toLowerCase();
        if (!hay.includes(q)) return false;
      }
      return true;
    });
    if (rows.length) {
      totalShown += rows.length;
      filteredGroups.push({ uid: g.uid, nick: g.nick, rows });
    }
  }
  if (!filteredGroups.length) {
    list.innerHTML = '<div class="empty inline">没有符合当前筛选条件的待办项</div>';
  } else {
    const autoCollapse = filteredGroups.length > 15;
    list.innerHTML = filteredGroups.map((g, idx) => {
      const hasHot = g.rows.some(r => r.status === 'running' || r.status === 'error');
      const folded = !hasHot && (qcAllFolded || (autoCollapse && idx >= 15));
      return '<div class="qgroup' + (folded ? ' folded' : '') + '"><header><span class="nm">' + esc(g.nick || g.uid.slice(0, 12)) + '</span><span class="cnt">' + g.rows.length + ' 项待办</span><span class="fold-tag">' + (folded ? '展开 ▸' : '收起 ▾') + '</span></header>' +
        g.rows.map(qrowHTML).join('') + '</div>';
    }).join('');
  }
  $('qcSummary').textContent = (totalShown !== totalAll ? '显示 ' + totalShown + ' / ' : '') + totalAll + ' 项';
  qcSyncFoldBtn();
  updateProgress(progress);
}
let qcQTimer = null;
if ($('qcQ')) $('qcQ').oninput = () => {
  clearTimeout(qcQTimer);
  qcQTimer = setTimeout(() => { if (qcLastGroups) renderQueue(qcLastGroups, qcLastProgress, qcLastEmptyTitle, qcLastEmptyDesc); }, 120);
};
if ($('qcStatus')) $('qcStatus').onchange = () => {
  if (qcLastGroups) renderQueue(qcLastGroups, qcLastProgress, qcLastEmptyTitle, qcLastEmptyDesc);
};
if ($('btnQcFoldAll')) $('btnQcFoldAll').onclick = () => {
  qcAllFolded = !qcAllFolded;
  if (qcLastGroups) renderQueue(qcLastGroups, qcLastProgress, qcLastEmptyTitle, qcLastEmptyDesc);
  else qcSyncFoldBtn();
};
if ($('qcList')) $('qcList').addEventListener('click', ev => {
  const hd = ev.target.closest('.qgroup > header');
  if (!hd) return;
  const grp = hd.closest('.qgroup');
  if (!grp) return;
  const folded = grp.classList.toggle('folded');
  const tag = hd.querySelector('.fold-tag');
  if (tag) tag.textContent = folded ? '展开 ▸' : '收起 ▾';
});
function updateProgress(q) {
  if (!q || !q.items) { $('qProg').hidden = true; return; }
  const total = q.items.length;
  const done = q.items.filter(it => it.status === 'done' || it.status === 'error' || it.status === 'skipped').length;
  $('qProg').hidden = false;
  $('qBarFill').style.width = (total ? Math.round(done / total * 100) : 0) + '%';
  $('qProgText').textContent = (q.running ? '执行中 ' : '已结束 ') + done + ' / ' + total;
}
// 队列状态 → 分组（执行时轮询）
function groupsFromQueue(items) {
  const by = new Map();
  for (const it of items) {
    if (!by.has(it.uid)) by.set(it.uid, { uid: it.uid, nick: it.nickname, rows: [] });
    by.get(it.uid).rows.push({
      kind: it.kind, code: it.code,
      prog: it.kind === 'school' ? '—' : '',
      status: it.status, message: it.message,
    });
  }
  return Array.from(by.values());
}
function startQueuePolling() {
  if (queueTimer) clearInterval(queueTimer);
  queueTimer = setInterval(async () => {
    if ((typeof document !== 'undefined' && document.hidden) || queueInFlight) return;
    queueInFlight = true;
    let q;
    try { q = await api('tasks/queue'); } catch (e) { return; } finally { queueInFlight = false; }
    if (!q.started) return;
    // 只渲染本页启动过的那轮队列（刷新页面后不再接管旧队列）。
    if (lastQueueSeq && q.seq !== lastQueueSeq) return;
    if (q.running) {
      renderQueue(groupsFromQueue(q.items || []), q);
      return;
    }
    // 结束：终态只渲染这一次，随即停表。此后残留的 items（running=false）不再
    // 回写视图——曾把用户刚点开的「扫描待办」结果在下一个 tick 冲掉。
    renderQueue(groupsFromQueue(q.items || []), q);
    clearInterval(queueTimer); queueTimer = null;
    toast('任务队列执行结束', 'ok');
  }, 3000);
}
// reattachQueueView 切回任务中心视图时恢复队列进度：仅当本页启动的队列仍在
// 执行才重新开轮询（残留态/别页队列不接管——视图不被旧结果冲掉）。
function reattachQueueView() {
  if (queueInFlight) return;
  queueInFlight = true;
  // 全程异步：go() 在顶层被调用时，本文件下方 let/const 尚未初始化——await 之后才碰它们。
  (async () => {
    try {
      const q = await api('tasks/queue');
      if (queueTimer) return; // 轮询已在跑（跨视图不中断）
      if (q.started && q.running && (!lastQueueSeq || q.seq === lastQueueSeq)) {
        startQueuePolling();
        return;
      }
      // 队列没在跑且当前清单为空时，尝试只读缓存的扫描结果（零上游请求）。
      if (!$('qcList').children.length && !qcScanLoaded) {
        const s = await api('tasks/scan').catch(() => null);
        if (s && parseAPITime(s.fetched_at) > 0) applyScanView(s);
      }
    } catch (e) { /* 静默 */ } finally {
      queueInFlight = false;
    }
  })();
}

/* ── 用量 ─────────────────────────────────────────────────────────── */
/* 图表用原生 SVG 手绘：面板是 go:embed 单文件、无构建步骤，引入图表库
   就得带上打包器，得不偿失。这里只需要堆叠柱状图，二十行足够。 */

function usStat(v, k, cls) {
  // v3：与 usKpi 同序（标签在上、数值在下）。当前没有调用点，但保留函数名——
  // 前端测试按它切分 app.js，删掉会让 TestAppJSSaveRows 找不到边界。
  return '<div class="stat ' + (cls || '') + '"><div class="k">' + esc(k) +
         '</div><div class="v">' + esc(v) + '</div></div>';
}

/* usKpi 用量页的指标卡。比账号池的 .stat 多两样：语义色轨（cls）与副标题（sub，
   放"占比 / 均速率"这类解释性数字）；bar 是卡片内的构成条 HTML，只有需要时才传。
   sub 传数组时每个元素单独包一层 nowrap 的 .s-pair：断行只发生在片段之间，
   不会再出现「completion」和「0.3%」被拆到两行的断法。 */
function usKpi(v, k, cls, sub, bar) {
  const subHtml = Array.isArray(sub)
    ? sub.filter(Boolean).map(s => '<span class="s-pair">' + esc(s) + '</span>').join('')
    : (sub ? esc(sub) : '');
  return '<div class="kpi ' + (cls || '') + '">' +
    '<div class="k">' + esc(k) + '</div>' +
    '<div class="v">' + esc(v) + '</div>' +
    (bar || '') +
    (subHtml ? '<div class="s">' + subHtml + '</div>' : '') +
    '</div>';
}

/* usMixBar prompt/completion 占比条。宽度按百分比而不是固定像素：表列宽随窗口变化，
   像素宽度在窄屏会溢出、宽屏又显得没信息。 */
function usMixBar(prompt, completion, total) {
  const t = Number(total || 0);
  if (!t) return '';
  const pp = Math.max(0, Math.min(100, Number(prompt || 0) / t * 100));
  const pc = Math.max(0, Math.min(100, Number(completion || 0) / t * 100));
  return '<span class="us-mix" title="prompt ' + pp.toFixed(1) + '% · completion ' + pc.toFixed(1) + '%">' +
    '<i class="p" style="width:' + pp.toFixed(2) + '%"></i>' +
    '<i class="c" style="width:' + pc.toFixed(2) + '%"></i>' +
    '</span>';
}

/* usPct 占比文案（0 值不显示 "0.0%"，直接 —，避免一行全是零）。 */
function usPct(part, total) {
  const t = Number(total || 0);
  if (!t) return '—';
  return (Number(part || 0) / t * 100).toFixed(1) + '%';
}

/* usCostCell「官方价」单元格：只有确实计过价的 token 才显示金额；
   未定价行给 —（显示 0.00 会被读成"这个模型不要钱"）。 */
function usCostCell(a) {
  if (!Number(a && a.priced_tokens ? a.priced_tokens : 0)) return '<span class="muted">—</span>';
  return '<span title="按官方 API 牌价折算（元）">' + esc(fmtMoney(a.saved_yuan)) + '</span>';
}

/* ── 已省：一张账单 ─────────────────────────────────────────────────
   左边大字金额 + 覆盖率细条，右边按模型列出「请求 / token / 折算 / 占比」。
   未定价模型永远排在末尾（不计金额，但要让人看见），有价行默认只显示前 SAVE_ROWS 个。 */
const SAVE_ROWS = 6;
let usSaveAll = false;

/* saveRowHtml 一行：模型名 + 单价摘要 / 请求 / Token / 金额 / 占比条。
   priced 看 priced_tokens：0 元也可能是"缓存全命中"，不能按金额判断有没有定价。 */
function saveRowHtml(r, total) {
  const priced = Number(r.priced_tokens || 0) > 0;
  const amount = Number(r.saved_yuan || 0);
  const pct = priced && total > 0 ? Math.max(0, Math.min(100, amount / total * 100)) : 0;
  const note = String(r.price_note || '').trim();
  const realm = r.realm ? ' ' + realmBadge(r.realm, realmLabel(r.realm)) : '';
  return '<tr>' +
    '<td class="who"><div class="sv-name" title="' + esc(r.key || '') + '">' + esc(r.key || '—') + realm +
      (priced ? '' : ' <span class="tag mute">未定价</span>') + '</div>' +
      (note ? '<div class="sv-price">' + esc(note) + '</div>' : '') + '</td>' +
    '<td class="num">' + fmtTok(r.requests) + '</td>' +
    '<td class="num">' + fmtTok(r.total_tokens) + '</td>' +
    '<td class="num sv-amt' + (priced ? '' : ' zero') + '">' + (priced ? fmtMoney(amount) : '—') + '</td>' +
    '<td><div class="sv-share">' + (priced
      ? '<span class="bar"><i style="width:' + pct.toFixed(2) + '%"></i></span>' +
        '<span class="pct">' + pct.toFixed(1) + '%</span>'
      : '<span class="pct">—</span>') + '</div></td>' +
    '</tr>';
}

/* saveRowsHtml 行集合：有价行按金额降序（同额按 token），未定价行按 token 降序垫底。
   all=false 时只截断**有价行**，未定价行始终全显 —— 覆盖率缺口不能靠折叠藏起来。 */
/* isEmptyUsageRow 只有请求、没有任何 token 的模型行（多为失败尝试）：
   进表只占行没有信息，改为在页脚记数量。 */
function isEmptyUsageRow(r) {
  return !Number(r.total_tokens || 0) && !Number(r.saved_yuan || 0) && !Number(r.priced_tokens || 0);
}

function saveRowsHtml(rows, total, all) {
  const list = (Array.isArray(rows) ? rows.slice() : []).filter(r => !isEmptyUsageRow(r));
  const priced = list.filter(r => Number(r.priced_tokens || 0) > 0)
    .sort((a, b) => (Number(b.saved_yuan || 0) - Number(a.saved_yuan || 0)) ||
                    (Number(b.total_tokens || 0) - Number(a.total_tokens || 0)));
  const unpriced = list.filter(r => !(Number(r.priced_tokens || 0) > 0))
    .sort((a, b) => Number(b.total_tokens || 0) - Number(a.total_tokens || 0));
  const shown = all ? priced : priced.slice(0, SAVE_ROWS);
  const out = shown.concat(unpriced);
  if (!out.length) return '<tr><td colspan="5">' + stateBlock({ kind: 'empty', title: '暂无用量数据', desc: '发起一次对话后再查看。' }) + '</td></tr>';
  return out.map(r => saveRowHtml(r, total)).join('');
}

/* renderSaveStats 把整份用量快照画成「已省」区块。入参是 usageData 本身：
   金额与明细来自 by_model，牌价元信息来自 pricing。 */
function renderSaveStats(d) {
  d = d || {};
  const p = d.pricing || {};
  const t = d.totals || {};
  const on = !!p.enabled;
  const saved = Number(p.saved_yuan != null ? p.saved_yuan : (t.saved_yuan || 0));
  const life = Number(p.lifetime_saved_yuan || 0);
  const cov = Number(p.coverage_pct || 0);
  const unpriced = Number(t.unpriced_tokens || 0);
  // 优先用按域拆分的模型行（同一模型 CN/Global 两行各自有牌价摘要），
  // 旧服务端没有 by_model_realm 时回退合并口径。
  const rows = (Array.isArray(d.by_model_realm) && d.by_model_realm.length)
    ? d.by_model_realm : (d.by_model || []);
  const range = trangeLabel('usRange');

  const num = $('usSaveNum');
  num.textContent = on ? fmtMoney(saved) : '—';
  num.classList.toggle('off', !on);
  const reqs = Number(t.requests || 0);
  $('usSaveSub').textContent = on
    ? (range ? range + ' · ' : '') + (reqs > 0 ? fmtTok(reqs) + ' 次请求 · ' : '') + '累计 ' + fmtMoney(life)
    : '牌价表未启用，本区不折算金额';
  $('usSaveCovBar').style.width = (on ? Math.max(0, Math.min(100, cov)) : 0).toFixed(1) + '%';
  $('usSaveCovTxt').textContent = on
    ? '牌价覆盖 ' + fmtCoverage(cov, unpriced) + (unpriced > 0 ? ' · 未定价 ' + fmtTok(unpriced) : '')
    : '—';

  const peak = p.peak_models || [];
  const meta = on
    ? ['牌价 ' + (p.updated || '—'), String(p.models || 0) + ' 个模型',
       p.source === 'seed+file' ? '种子+本地覆盖' : '内置种子']
    : ['未启用'];
  $('usSaveMeta').textContent = meta.join(' · ');
  const tip = [];
  if (on) {
    tip.push('来源：' + (p.source === 'seed+file' ? '内置种子 + data/prices.json' : '内置种子（没读到 data/prices.json）'));
    if (peak.length) tip.push('峰谷价模型：' + peak.join('、'));
    const un = p.unpriced_models || [];
    if (un.length) {
      tip.push('未定价：' + un.join('、') +
        (Number(p.unpriced_model_count || 0) > un.length ? ' 等 ' + p.unpriced_model_count + ' 个' : ''));
    }
    if (p.error) tip.push('价格文件读取失败：' + p.error + '（沿用上一版）');
  }
  $('usSaveMeta').title = tip.join('\n');

  const pricedCount = rows.filter(r => Number(r.priced_tokens || 0) > 0).length;
  const btn = $('usSaveMore');
  if (btn) {
    btn.hidden = pricedCount <= SAVE_ROWS;
    if (!btn.hidden) btn.textContent = usSaveAll ? '收起' : '展开全部 ' + pricedCount + ' 个';
  }
  $('usSaveRows').innerHTML = saveRowsHtml(rows, saved, usSaveAll);

  const bits = [];
  if (!on) bits.push('牌价表未接线，本区不折算金额');
  else {
    bits.push('按厂商官网牌价（元/百万 tokens）折算，只统计不参与计费');
    if (peak.length) bits.push('峰谷价：工作日 9–12、14–18 高峰原价，其余时段与周末半价');
    bits.push('未上报缓存命中按未命中价计（偏高）');
    const empties = rows.filter(isEmptyUsageRow).length;
    if (empties > 0) bits.push('另有 ' + empties + ' 个模型·域组合无 token 记录（多为失败请求）');
  }
  $('usSaveFoot').textContent = bits.join(' · ');
  $('usSaveFoot').title = bits.join(' · ');
}

/* usRow 生成一行。mid 是插在「名称」之后、请求数之前的额外单元格（如「域」列）。
   withPerf 控制延迟/速率两列；列开关显式传入，避免调用方改动后与表头错列。 */
/* nameHtml 非空时替代 esc(name)（已转义的富文本，见 remarkName）：账号维度的第一列
   需要把备注渲染成主标识、uid8 作为浅色虚体跟随，其余维度仍走纯文本转义。 */
function usRow(name, sub, a, mid, withPerf, nameHtml) {
  return '<tr>' +
    '<td class="mark" aria-hidden="true"></td>' +
    '<td>' + (nameHtml || esc(name)) + (sub ? '<div class="note">' + esc(sub) + '</div>' : '') + '</td>' +
    (mid || '') +
    '<td class="num">' + fmtTok(a.requests) + '</td>' +
    '<td class="num">' + (a.errors ? '<span class="txt-warn">' + fmtTok(a.errors) + '</span>' : '—') + '</td>' +
    '<td class="num">' + fmtTok(a.prompt_tokens) + '</td>' +
    '<td class="num">' + fmtTok(a.completion_tokens) + '</td>' +
    '<td class="num">' + fmtTok(a.total_tokens) +
      usMixBar(a.prompt_tokens, a.completion_tokens, a.total_tokens) + '</td>' +
    (withPerf
      ? '<td class="num">' + fmtMs(a.avg_latency_ms) + '</td>' +
        '<td class="num">' + fmtRate(a.avg_tokens_per_second) + '</td>'
      : '') +
    '<td class="num">' + usCostCell(a) + '</td>' +
    '</tr>';
}

/* ── 用量明细：三个维度共用一张表 + 页内切换 ──────────────────────────
   账号 / 模型 / 域三张表此前各自占一个 box，页面纵向拉得很长且表头结构几乎一样。
   现在合成一个 box：表头由维度定义生成，行渲染复用 usRow，切换零请求。 */
const US_DIMS = {
  // span = 该维度表格的列数（含新增的「官方价」列），空行 colspan 用它。
  account: { key: 'by_account', title: '账号', withRealm: true, withPerf: true, span: 11 },
  model: { key: 'by_model_realm', title: '模型', withRealm: true, withPerf: false, span: 9 },
  realm: { key: 'by_realm', title: '域', withRealm: false, withPerf: false, span: 8 },
  key: { key: 'by_key', title: 'API 密钥', withRealm: false, withPerf: true, span: 10 },
};

function usSortRows(rows, sort, dir) {
  const out = rows.slice();
  const d = dir === 1 ? 1 : -1;
  const num = v => { const n = Number(v || 0); return Number.isFinite(n) ? n : 0; };
  if (sort === 'name' || sort === 'realm') {
    out.sort((a, b) => {
      const av = sort === 'realm' ? String(a.realm || '') : String(a.extra || a.key || '');
      const bv = sort === 'realm' ? String(b.realm || '') : String(b.extra || b.key || '');
      const cmp = av.localeCompare(bv, 'zh-Hans-CN');
      return cmp ? cmp * d : num(b.total_tokens) - num(a.total_tokens);
    });
    return out;
  }
  const val = a => sort === 'requests' ? num(a.requests)
    : sort === 'errors' ? num(a.errors)
    : sort === 'prompt' ? num(a.prompt_tokens)
    : sort === 'completion' ? num(a.completion_tokens)
    : sort === 'latency' ? num(a.avg_latency_ms)
    : sort === 'tps' ? num(a.avg_tokens_per_second)
    : sort === 'saved' ? num(a.saved_yuan)
    : num(a.total_tokens);
  out.sort((a, b) => (val(a) - val(b)) * d);
  return out;
}

function usAriaSort(curKey, curDir, key) {
  return curKey === key ? ' aria-sort="' + (curDir > 0 ? 'ascending' : 'descending') + '"' : '';
}

function usDimHead(dim) {
  const m = US_DIMS[dim] || US_DIMS.account;
  const sk = typeof usSort === 'string' ? usSort : 'total';
  const sd = typeof usSortDir === 'number' ? usSortDir : -1;
  return '<tr><th class="mark" aria-hidden="true"></th><th data-sort="name"' + usAriaSort(sk, sd, 'name') + '>' + esc(m.title) + '</th>' +
    (m.withRealm ? '<th data-sort="realm"' + usAriaSort(sk, sd, 'realm') + '>域</th>' : '') +
    '<th class="num" data-sort="requests"' + usAriaSort(sk, sd, 'requests') + '>请求</th>' +
    '<th class="num" data-sort="errors"' + usAriaSort(sk, sd, 'errors') + '>失败</th>' +
    '<th class="num" data-sort="prompt"' + usAriaSort(sk, sd, 'prompt') + '>Prompt</th>' +
    '<th class="num" data-sort="completion"' + usAriaSort(sk, sd, 'completion') + '>Completion</th>' +
    '<th class="num" data-sort="total"' + usAriaSort(sk, sd, 'total') + '>合计</th>' +
    (m.withPerf ? '<th class="num" data-sort="latency"' + usAriaSort(sk, sd, 'latency') + '>均延迟</th>' +
      '<th class="num" data-sort="tps"' + usAriaSort(sk, sd, 'tps') + '>均速率</th>' : '') +
    '<th class="num" data-sort="saved"' + usAriaSort(sk, sd, 'saved') + ' title="按官方 API 牌价折算（元）">官方价</th>' +
    '</tr>';
}

/* usTabsHtml 维度切换按钮（带条数徽标）。整段 innerHTML 重写而不是逐个改 class：
   容器的 click 监听是委托式的，换掉子节点不会丢事件，代码也更短。 */
function usTabsHtml(dims, active, counts) {
  return dims.map(([k, label]) => {
    const n = counts ? counts[k] : null;
    return '<button data-dim="' + k + '"' + (k === active ? ' class="on"' : '') + ' aria-pressed="' + (k === active ? 'true' : 'false') + '">' +
      esc(label) + (n == null ? '' : '<span class="cnt">' + n + '</span>') + '</button>';
  }).join('');
}

const US_DIM_TABS = [['account', '按账号'], ['model', '按模型'], ['realm', '按域'], ['key', '按密钥']];

function renderUsageDim() {
  const d = usageData || {};
  const m = US_DIMS[usDim] || US_DIMS.account;
  // 模型维度优先按域拆分的 by_model_realm；旧服务端没有该字段时回退合并口径。
  const modelRows = (Array.isArray(d.by_model_realm) && d.by_model_realm.length)
    ? d.by_model_realm : (d.by_model || []);
  const modelSplit = usDim === 'model' && Array.isArray(d.by_model_realm) && d.by_model_realm.length > 0;
  const rawRows = usDim === 'model' ? modelRows : (d[m.key] || []);
  const q = (typeof usDimQ === 'string' ? usDimQ : '').trim().toLowerCase();
  const realmF = (typeof usDimRealm === 'string' ? usDimRealm : '').trim().toLowerCase();
  const realmEl = $('usDimRealm');
  if (realmEl) realmEl.disabled = (usDim === 'key');
  const filtered = rawRows.filter(x => {
    if (realmF && usDim !== 'key') {
      const r = String(usDim === 'realm' ? (x.key || '') : (x.realm || 'cn')).toLowerCase();
      if (r !== realmF) return false;
    }
    if (!q) return true;
    const rem = usDim === 'account' && typeof remarkOf === 'function' ? String(remarkOf(x.key) || '') : '';
    const hay = [x.key, x.extra, x.price_note, x.realm, realmLabel(x.realm), rem].join(' ').toLowerCase();
    return hay.includes(q);
  });
  const sorted = usSortRows(filtered, usSort, typeof usSortDir === 'number' ? usSortDir : -1);
  const pageSize = typeof usDimPageSize === 'number' ? usDimPageSize : 0;
  const totalPages = pageSize > 0 ? Math.max(1, Math.ceil(sorted.length / pageSize)) : 1;
  const curPage = Math.max(1, Math.min(typeof usDimPage === 'number' ? usDimPage : 1, totalPages));
  if (typeof usDimPage === 'number') usDimPage = curPage;
  const pageRows = pageSize > 0 ? sorted.slice((curPage - 1) * pageSize, curPage * pageSize) : sorted;
  $('usDimTabs').innerHTML = usTabsHtml(US_DIM_TABS, usDim, {
    account: (d.by_account || []).length,
    model: modelRows.length,
    realm: (d.by_realm || []).length,
    key: (d.by_key || []).length,
  });
  $('usDimHead').innerHTML = usDimHead(usDim);
  $('usDimBody').innerHTML = pageRows.map(x => {
    const isAcct = usDim === 'account';
    const isKey = usDim === 'key';
    const isModel = usDim === 'model';
    const isRealm = usDim === 'realm';
    // 账号行以「昵称」为主标识、uid8 为副标识——与账号池那张表保持一致。
    // 旧实现反过来（把 uid 截 8 位当主标识、昵称塞进副行），uid 前缀相同的账号
    // 在表里会全部显示成同一个 "u_demo_0"，根本分不出谁是谁。
    const uidFull = isAcct ? String(x.key || '') : '';
    const nick = isAcct ? String(x.extra || '').trim() : '';
    const keyName = isKey ? String(x.extra || '').trim() : '';
    const primary = isAcct ? (nick || uidFull)
      : (isKey ? (keyName || x.key) : (isRealm ? realmLabel(x.key) : x.key));
    const sub = isAcct && nick ? uidFull
      : (isKey && keyName && x.key && x.key !== keyName ? x.key
        : (isModel ? String(x.price_note || '') : ''));
    const mid = (isAcct || isModel)
      ? '<td>' + (x.realm
        ? realmBadge(x.realm, realmLabel(x.realm))
        : '<span class="muted">—</span>') + '</td>'
      : '';
    return usRow(primary,
      sub,
      x,
      mid,
      m.withPerf,
      isAcct ? remarkName(x.key, esc(primary)) : '');
  }).join('') || '<tr><td colspan="' + m.span + '">' + stateBlock({ kind: 'empty', title: (q || (realmF && usDim !== 'key')) ? '没有匹配的用量明细' : '暂无数据', desc: (q || realmF) ? '换个关键词或筛选条件试试。' : '发起一次对话后这里会出现统计。' }) + '</td></tr>';
  if ($('usDimPager') && typeof pagerHtml === 'function') {
    $('usDimPager').innerHTML = pagerHtml({
      total: sorted.length,
      pageSize,
      page: curPage,
      attr: 'data-usdim-page',
      unit: '行',
    });
  }
  const countTxt = filtered.length !== rawRows.length
    ? '筛选 ' + fmtInt(filtered.length) + ' / 共 ' + fmtInt(rawRows.length) + ' 行'
    : fmtInt(rawRows.length) + ' 行';
  $('usDimNote').textContent = countTxt + ' · 请求数含失败尝试 · 官方价按牌价折算' +
    (modelSplit ? ' · 模型按 CN / Global 拆行' : (usDim === 'model' ? ' · 旧接口无域明细，模型行为合并口径' : ''));
}

/* 积分扣除：按账号 / 按模型两个维度共用一张表（同上，两个 box 合成一个）。 */
function usCreditHead(dim) {
  const sk = typeof usCreditSort === 'string' ? usCreditSort : 'credits';
  const sd = typeof usCreditSortDir === 'number' ? usCreditSortDir : -1;
  return dim === 'model'
    ? '<tr><th class="mark" aria-hidden="true"></th><th data-sort="name"' + usAriaSort(sk, sd, 'name') + '>模型</th>' +
      '<th data-sort="rate"' + usAriaSort(sk, sd, 'rate') + '>积分倍率</th>' +
      '<th class="num" data-sort="requests"' + usAriaSort(sk, sd, 'requests') + '>请求</th>' +
      '<th class="num" data-sort="credits"' + usAriaSort(sk, sd, 'credits') + '>扣除积分</th>' +
      '<th class="num" data-sort="tokens"' + usAriaSort(sk, sd, 'tokens') + '>有效样本 Token</th>' +
      '<th class="num" data-sort="ratio"' + usAriaSort(sk, sd, 'ratio') + '>积分 / 1M Token</th>' +
      '<th class="num" data-sort="cache"' + usAriaSort(sk, sd, 'cache') + '>缓存命中率</th></tr>'
    : '<tr><th class="mark" aria-hidden="true"></th><th data-sort="name"' + usAriaSort(sk, sd, 'name') + '>账号</th>' +
      '<th class="num" data-sort="requests"' + usAriaSort(sk, sd, 'requests') + '>请求</th>' +
      '<th class="num" data-sort="credits"' + usAriaSort(sk, sd, 'credits') + '>扣除积分</th>' +
      '<th class="num" data-sort="tokens"' + usAriaSort(sk, sd, 'tokens') + '>有效样本 Token</th>' +
      '<th class="num" data-sort="ratio"' + usAriaSort(sk, sd, 'ratio') + '>积分 / 1M Token</th>' +
      '<th class="num" data-sort="cache"' + usAriaSort(sk, sd, 'cache') + '>缓存命中率</th></tr>';
}

/* 缓存命中率（issue #92）：颜色即健康度——≥90% 绿 / 80–90% 黄 / <80% 红，
   样本不足灰。title 带命中/未命中绝对量，供逐项核对。 */
function cacheRateCell(hit, miss) {
  const h = Number(hit || 0), m = Number(miss || 0), total = h + m;
  if (!total) return '<span class="muted">—</span>';
  const pct = h / total * 100;
  const cls = pct >= 90 ? 'cache-hi' : (pct >= 80 ? 'cache-mid' : 'cache-lo');
  const txt = trimFixed(pct.toFixed(1)) + '%';
  return '<span class="' + cls + '" title="命中 ' + fmtTok(h) + ' / 未命中 ' + fmtTok(m) + ' tok">' + txt + '</span>';
}

function usCreditSortRows(rows, sortKey, sortDir, isModel) {
  const out = rows.slice();
  const d = sortDir === 1 ? 1 : -1;
  const num = v => { const n = Number(v || 0); return Number.isFinite(n) ? n : 0; };
  const cacheRate = r => {
    const h = num(r.cache_hit_tokens), m = num(r.cache_miss_tokens), tot = h + m;
    return tot > 0 ? h / tot : -1;
  };
  if (sortKey === 'name' || sortKey === 'rate') {
    out.sort((a, b) => {
      const av = sortKey === 'rate' ? num(a.rate) : String(isModel ? (a.key || '') : (a.nickname || a.key || ''));
      const bv = sortKey === 'rate' ? num(b.rate) : String(isModel ? (b.key || '') : (b.nickname || b.key || ''));
      const cmp = typeof av === 'number' ? (av - bv) : av.localeCompare(bv, 'zh-Hans-CN');
      return cmp ? cmp * d : num(b.credits) - num(a.credits);
    });
    return out;
  }
  const val = r => sortKey === 'requests' ? num(r.requests)
    : sortKey === 'tokens' ? num(r.credit_tokens)
    : sortKey === 'ratio' ? num(r.credits_per_1m_tokens)
    : sortKey === 'cache' ? cacheRate(r)
    : num(r.credits);
  out.sort((a, b) => (val(a) - val(b)) * d);
  return out;
}

function renderCreditDim() {
  const d = usageData || {};
  $('usCreditHead').innerHTML = usCreditHead(usCreditDim);
  const empty = '暂无积分扣除记录；升级前仅含 Token 的历史不会伪造积分。';
  const q = (typeof usCreditQ === 'string' ? usCreditQ : '').trim().toLowerCase();
  const realmF = (typeof usCreditRealm === 'string' ? usCreditRealm : '').trim().toLowerCase();
  const sk = typeof usCreditSort === 'string' ? usCreditSort : 'credits';
  const sd = typeof usCreditSortDir === 'number' ? usCreditSortDir : -1;
  const pageSize = typeof usCreditPageSize === 'number' ? usCreditPageSize : 0;
  const rawList = (usCreditDim === 'model' ? d.credit_by_model : d.credit_by_account) || [];
  const filtered = rawList.filter(row => {
    if (realmF && String(row.realm || 'cn').toLowerCase() !== realmF) return false;
    if (!q) return true;
    const rem = usCreditDim !== 'model' && typeof remarkOf === 'function' ? String(remarkOf(row.key) || '') : '';
    const hay = [row.key, row.nickname, row.realm, realmLabel(row.realm), rem].join(' ').toLowerCase();
    return hay.includes(q);
  });
  const sorted = usCreditSortRows(filtered, sk, sd, usCreditDim === 'model');
  const totalPages = pageSize > 0 ? Math.max(1, Math.ceil(sorted.length / pageSize)) : 1;
  const curPage = Math.max(1, Math.min(typeof usCreditPage === 'number' ? usCreditPage : 1, totalPages));
  if (typeof usCreditPage === 'number') usCreditPage = curPage;
  const pageRows = pageSize > 0 ? sorted.slice((curPage - 1) * pageSize, curPage * pageSize) : sorted;

  if (usCreditDim === 'model') {
    $('usCreditBody').innerHTML = pageRows.map(row =>
      '<tr>' +
        '<td class="mark" aria-hidden="true"></td>' +
        '<td>' + esc(row.key || '—') +
          (row.realm ? ' ' + realmBadge(row.realm, realmLabel(row.realm)) : '') + '</td>' +
        '<td>' + esc(fmtModelRate(row.rate)) + '</td>' +
        '<td class="num">' + fmtTok(row.requests) + '</td>' +
        '<td class="num">' + fmtCredit(row.credits) + '</td>' +
        '<td class="num">' + fmtTok(row.credit_tokens) + '</td>' +
        '<td class="num">' + fmtCreditRatio(row.credits_per_1m_tokens, row.credit_samples, row.credit_tokens) + '</td>' +
        '<td class="num">' + cacheRateCell(row.cache_hit_tokens, row.cache_miss_tokens) + '</td>' +
      '</tr>'
    ).join('') || '<tr><td colspan="8">' + stateBlock({ kind: 'empty', title: (q || realmF) ? '没有匹配的积分扣除记录' : '暂无积分扣除记录', desc: (q || realmF) ? '换个关键词或筛选条件试试。' : empty }) + '</td></tr>';
  } else {
    $('usCreditBody').innerHTML = pageRows.map(row => {
      const uid = String(row.key || '');
      const account = row.nickname || uid.slice(0, 8) || '—';
      return '<tr>' +
        '<td class="mark" aria-hidden="true"></td>' +
        '<td>' + remarkName(uid, esc(account)) + '<div class="note">' + esc(realmLabel(row.realm)) + ' · ' + esc(uid.slice(0, 8)) + '</div></td>' +
        '<td class="num">' + fmtTok(row.requests) + '</td>' +
        '<td class="num">' + fmtCredit(row.credits) + '</td>' +
        '<td class="num">' + fmtTok(row.credit_tokens) + '</td>' +
        '<td class="num">' + fmtCreditRatio(row.credits_per_1m_tokens, row.credit_samples, row.credit_tokens) + '</td>' +
        '<td class="num">' + cacheRateCell(row.cache_hit_tokens, row.cache_miss_tokens) + '</td>' +
        '</tr>';
    }).join('') || '<tr><td colspan="7">' + stateBlock({ kind: 'empty', title: (q || realmF) ? '没有匹配的积分扣除记录' : '暂无积分扣除记录', desc: (q || realmF) ? '换个关键词或筛选条件试试。' : empty }) + '</td></tr>';
  }
  if ($('usCreditPager') && typeof pagerHtml === 'function') {
    $('usCreditPager').innerHTML = pagerHtml({
      total: sorted.length,
      pageSize,
      page: curPage,
      attr: 'data-uscredit-page',
      unit: '行',
    });
  }
  $('usCreditTabs').innerHTML = usTabsHtml([['account', '按账号'], ['model', '按模型']], usCreditDim, {
    account: (d.credit_by_account || []).length,
    model: (d.credit_by_model || []).length,
  });
}

/* renderSearchUsage 搜索独立区块：搜索没有 token/积分，不能混进模型明细。 */
function renderSearchUsage(d) {
  const host = $('usSearchStats');
  const note = $('usSearchNote');
  if (!host) return;
  const s = (d && d.search) || {};
  const reqs = Number(s.requests || 0);
  const errs = Number(s.errors || 0);
  const rate = reqs ? Number(s.success_rate || 0) : null;
  if (!reqs) {
    host.innerHTML = stateBlock({ kind: 'empty', title: '暂无搜索请求', desc: '发起一次搜索后再刷新。' });
    if (note) note.textContent = '按客户端请求计数 · 含参数校验失败 · 不含鉴权失败';
    return;
  }
  host.innerHTML =
    usKpi(fmtTok(reqs), '搜索请求', 'c-accent', '含失败请求') +
    usKpi(fmtTok(errs), '失败', errs ? 'c-warn' : 'c-mute', errs ? '含参数校验与上游失败' : '全部成功') +
    usKpi(rate == null ? '—' : rate.toFixed(1) + '%', '成功率', 'c-ok', '按客户端请求口径') +
    usKpi(fmtMs(s.avg_latency_ms), '平均延迟', 'c-soft', '端到端请求耗时');
  if (note) note.textContent = '按客户端请求计数 · 含参数校验失败 · 不含鉴权失败 · 搜索不计模型 token';
}

function renderUsage(d) {
  usageData = d || {};
  const t = usageData.totals || {};
  const total = Number(t.total_tokens || 0);
  const pt = Number(t.prompt_tokens || 0);
  const ct = Number(t.completion_tokens || 0);
  const reqs = Number(t.requests || 0);
  const errs = Number(t.errors || 0);
  const okRate = reqs ? (reqs - errs) / reqs * 100 : null;
  // 构成条要的是合法 CSS 宽度，usPct 在无样本时返回 "—"，不能直接拼进 style。
  const pctW = (part) => total ? Math.max(0, Math.min(100, Number(part || 0) / total * 100)).toFixed(2) + '%' : '0%';
  // 六张卡：主指标用强调色，completion 用成功色（与图表里的绿柱呼应），
  // 失败/延迟只在有值时上语义色——全绿全黄的仪表盘等于没有重点。
  $('usStats').innerHTML =
    usKpi(fmtTok(reqs), '请求数', 'c-accent',
      errs ? '其中失败 ' + fmtTok(errs) + ' 次' : '全部成功') +
    usKpi(fmtTok(total), '总 token', 'c-accent',
      ['prompt ' + usPct(pt, total), 'completion ' + usPct(ct, total)],
      '<div class="kbar"><i class="p" style="width:' + pctW(pt) + '"></i>' +
      '<i class="c" style="width:' + pctW(ct) + '"></i></div>') +
    usKpi(fmtTok(pt), 'prompt', 'c-soft', '占比 ' + usPct(pt, total)) +
    usKpi(fmtTok(ct), 'completion', 'c-ok', '占比 ' + usPct(ct, total)) +
    usKpi(fmtTok(errs), '失败尝试', errs ? 'c-warn' : 'c-mute',
      okRate == null ? '—' : (errs ? '成功率 ' + okRate.toFixed(1) + '%' : '成功率 100%')) +
    usKpi(fmtMs(t.avg_latency_ms), '平均延迟', 'c-soft',
      t.avg_tokens_per_second ? '吐字 ' + fmtRate(t.avg_tokens_per_second) : '无速率样本');

  // 卡片、明细表与时序图全部按所选窗口统计（切窗口数字随之变化）；
  // 「全部历史」含 90 天前折叠出的日桶。这里标注当前口径与数据起点。
  const winLabel = trangeLabel('usRange');
  // 服务端回显的实际区间优先（自定义区间下它就是权威口径）；滚动窗口没有回显，
  // 用控件自己的标签。
  const rangeEcho = usageData.window_from
    ? String(usageData.window_from).replace('T', ' ').slice(0, 16) +
      (usageData.window_to ? ' → ' + String(usageData.window_to).replace('T', ' ').slice(0, 16) : ' → 现在')
    : '';
  const sizeStr = usageData.file_bytes
    ? ' · 文件 ' + (typeof fmtBytes === 'function' ? fmtBytes(usageData.file_bytes) : (usageData.file_bytes / 1024).toFixed(1) + ' KB')
    : '';
  const note = (rangeEcho || winLabel ? (rangeEcho || winLabel) + ' · ' : '') +
    (typeof fmtInt === 'function' ? fmtInt(usageData.buckets || 0) : (usageData.buckets || 0)) + ' 个分桶' +
    (usageData.since ? ' · 数据自 ' + (String(usageData.since).length === 13
      ? usageData.since.replace('T', ' ') + ':00'
      : usageData.since.replace('T', ' ')) : '') +
    sizeStr;
  $('usNote').textContent = note;
  $('usNote').title = note; // 窄屏单行截断时靠悬停看全

  // 积分扣除的五张卡片与说明。
  $('usCreditStats').innerHTML =
    usKpi(fmtCredit(t.credits), '扣除积分', 'c-accent', '按上游 usage.credit 累计') +
    usKpi(fmtTok(t.credit_tokens), '匹配 Token', 'c-mute', '与积分同时观测到的 Token') +
    usKpi(fmtCreditRatio(t.credits_per_1m_tokens, t.credit_samples, t.credit_tokens),
      '平均积分 / 1M Token', 'c-ok', '越低越划算') +
    usKpi(typeof fmtInt === 'function' ? fmtInt(t.credit_samples || 0) : String(t.credit_samples || 0),
      '有效积分样本', 'c-mute', '缺字段的历史不参与折算') +
    usKpi(cacheRateText(t.cache_hit_tokens, t.cache_miss_tokens), '缓存命中率', 'c-mute',
      '上游前缀缓存命中 / (命中+未命中)；低命中意味着费用数倍放大');
  $('usCreditNote').textContent =
    (usageData.credit_by_account || []).length + ' 个账号 · ' +
    (usageData.credit_by_model || []).length + ' 个模型·域·倍率分组 · 仅统计与积分同时观测到的 Token';

  renderSearchUsage(usageData);
  renderSaveStats(usageData);
  renderUsageDim();
  renderCreditDim();
  renderUsageChart(usageData.series || []);
}

// 维度切换 / 排序 / 筛选 / 分页控件。
if ($('usDimTabs')) $('usDimTabs').addEventListener('click', ev => {
  const b = ev.target.closest('button[data-dim]');
  if (!b) return;
  usDim = b.dataset.dim;
  usDimPage = 1;
  renderUsageDim();
});
if ($('usCreditTabs')) $('usCreditTabs').addEventListener('click', ev => {
  const b = ev.target.closest('button[data-dim]');
  if (!b) return;
  usCreditDim = b.dataset.dim;
  usCreditPage = 1;
  renderCreditDim();
});
if ($('usSort')) $('usSort').onchange = () => {
  usSort = $('usSort').value;
  usSortDir = -1;
  usDimPage = 1;
  renderUsageDim();
};
let usDimQTimer = null;
if ($('usDimQ')) $('usDimQ').oninput = () => {
  clearTimeout(usDimQTimer);
  usDimQTimer = setTimeout(() => {
    usDimQ = ($('usDimQ').value || '').trim();
    usDimPage = 1;
    renderUsageDim();
  }, 120);
};
if ($('usDimRealm')) $('usDimRealm').onchange = () => {
  usDimRealm = $('usDimRealm').value || '';
  usDimPage = 1;
  renderUsageDim();
};
if ($('usDimPageSize')) $('usDimPageSize').onchange = () => {
  const n = Number($('usDimPageSize').value);
  usDimPageSize = Number.isFinite(n) && n >= 0 ? n : 25;
  usDimPage = 1;
  renderUsageDim();
};
if ($('usDimHead')) $('usDimHead').addEventListener('click', ev => {
  const th = ev.target.closest('th[data-sort]');
  if (!th) return;
  const k = th.dataset.sort;
  if (usSort === k) usSortDir = -usSortDir;
  else { usSort = k; usSortDir = k === 'name' || k === 'realm' ? 1 : -1; }
  if ($('usSort') && Array.from($('usSort').options || []).some(o => o.value === k)) $('usSort').value = k;
  usDimPage = 1;
  renderUsageDim();
});
if ($('usDimPager')) $('usDimPager').addEventListener('click', ev => {
  const b = ev.target.closest('[data-usdim-page]');
  if (!b || b.disabled) return;
  usDimPage = Math.max(1, Number(b.getAttribute('data-usdim-page')) || 1);
  renderUsageDim();
});
let usCreditQTimer = null;
if ($('usCreditQ')) $('usCreditQ').oninput = () => {
  clearTimeout(usCreditQTimer);
  usCreditQTimer = setTimeout(() => {
    usCreditQ = ($('usCreditQ').value || '').trim();
    usCreditPage = 1;
    renderCreditDim();
  }, 120);
};
if ($('usCreditRealm')) $('usCreditRealm').onchange = () => {
  usCreditRealm = $('usCreditRealm').value || '';
  usCreditPage = 1;
  renderCreditDim();
};
if ($('usCreditPageSize')) $('usCreditPageSize').onchange = () => {
  const n = Number($('usCreditPageSize').value);
  usCreditPageSize = Number.isFinite(n) && n >= 0 ? n : 25;
  usCreditPage = 1;
  renderCreditDim();
};
if ($('usCreditHead')) $('usCreditHead').addEventListener('click', ev => {
  const th = ev.target.closest('th[data-sort]');
  if (!th) return;
  const k = th.dataset.sort;
  if (usCreditSort === k) usCreditSortDir = -usCreditSortDir;
  else { usCreditSort = k; usCreditSortDir = k === 'name' ? 1 : -1; }
  usCreditPage = 1;
  renderCreditDim();
});
if ($('usCreditPager')) $('usCreditPager').addEventListener('click', ev => {
  const b = ev.target.closest('[data-uscredit-page]');
  if (!b || b.disabled) return;
  usCreditPage = Math.max(1, Number(b.getAttribute('data-uscredit-page')) || 1);
  renderCreditDim();
});
if ($('usSaveMore')) $('usSaveMore').onclick = () => {
  usSaveAll = !usSaveAll;
  renderSaveStats(usageData || {}); // 只重渲染行，不重新请求接口
};

/* renderUsageChart 画堆叠柱状图。
 *
 * x 轴是**真实时间轴**，不是按序号等距。这一点很重要：数据里存在 1 小时的
 * 间隔，也存在 6~8 小时的断档（没请求的时段不产生桶），等距排布会把 8 小时
 * 画得和 1 小时一样宽，让「什么时候用的」完全失真。
 *
 * 另外不再用 preserveAspectRatio="none"：那会把 viewBox 横向拉伸到容器宽度，
 * 柱子和文字都变形。改为固定比例、按容器宽度自适应高度。
 *
 * viewBox 取 1200×200（原 760×180）：SVG 以 width:100% 渲染，高宽比决定实际
 * 高度——旧比例在 1500px 宽的主区里会撑到 ~355px，只有一两根柱子时整块几乎是
 * 空白。宽 viewBox 把同宽度下的高度压到 ~250px，与下方表格的视觉重量相当。
 *
 * 时间轴用本地时间解析（后端返回的就是本地时区），day 点按当天 00:00 参与定位，
 * 与 hour 点在同一个连续轴上——日桶本来就是他那天所有小时的聚合。
 */

/* parsePointTime 把后端的 t 解析成毫秒时间戳。 */
function parsePointTime(p) {
  // 新接口带 ts（unix 毫秒）：跨时区/跨夏令时都不会把 "T10" 误解析成本地 10 点。
  if (p && p.ts != null) {
    const ts = Number(p.ts);
    if (Number.isFinite(ts) && ts > 0) return ts;
  }
  // 旧接口只有 t：hour "2026-09-16T13" / day "2026-09-16"
  const s = p.t.length === 13 ? p.t + ':00:00' : p.t + 'T00:00:00';
  const d = new Date(s);
  return isNaN(d.getTime()) ? null : d.getTime();
}

/* fmtTokTimeLabel 时间桶的短标签，与 x 轴刻度同一口径（日桶 MM-DD，小时桶 HH:00）。 */
function fmtTokTimeLabel(p) {
  const d = new Date(p.t);
  return p.scope === 'day'
    ? (d.getMonth() + 1) + '-' + String(d.getDate()).padStart(2, '0')
    : String(d.getHours()).padStart(2, '0') + ':00';
}

/* 图表公用：宽度跟随容器，避免 1200 宽的桌面图在 1024 缩成 0.6 倍、
   或 440 宽的手机图在 768 被放大 1.6 倍。隐藏视图 clientWidth 为 0 时回退。 */
function chartWidth(host, fallback, min, max) {
  const w = Number(host && host.clientWidth) || 0;
  return Math.max(min || 320, Math.min(max || 1400, w || fallback || 1200));
}
function niceStep(max, ticks) {
  const raw = Math.max(1, Number(max) || 1) / Math.max(1, Number(ticks) || 4);
  const pow = Math.pow(10, Math.floor(Math.log10(raw)));
  const norm = raw / pow;
  const step = norm <= 1 ? 1 : norm <= 2 ? 2 : norm <= 2.5 ? 2.5 : norm <= 5 ? 5 : 10;
  return step * pow;
}
function fmtTokTick(v) {
  const n = Number(v) || 0;
  if (n >= 1e12) return (n / 1e12).toFixed(n >= 10e12 ? 0 : 1).replace(/\.0$/, '') + 'T';
  if (n >= 1e9) return (n / 1e9).toFixed(n >= 10e9 ? 0 : 1).replace(/\.0$/, '') + 'B';
  if (n >= 1e6) return (n / 1e6).toFixed(n >= 10e6 ? 0 : 1).replace(/\.0$/, '') + 'M';
  if (n >= 1e3) return (n / 1e3).toFixed(n >= 10e3 ? 0 : 1).replace(/\.0$/, '') + 'k';
  return String(Math.round(n));
}
function pagerHtml(opts) {
  const total = Math.max(0, Number(opts && opts.total) || 0);
  const pageSize = Math.max(0, Number(opts && opts.pageSize) || 0);
  const page = Math.max(1, Number(opts && opts.page) || 1);
  const totalPages = pageSize > 0 ? Math.max(1, Math.ceil(total / pageSize)) : 1;
  const cur = Math.min(page, totalPages);
  if (!opts.alwaysShow && (total === 0 || (pageSize === 0 || total <= pageSize) && cur === 1)) return '';
  const start = pageSize > 0 ? (cur - 1) * pageSize + 1 : 1;
  const end = pageSize > 0 ? Math.min(total, cur * pageSize) : total;
  const unit = esc((opts && opts.unit) || '条');
  const attr = (opts && opts.attr) || 'data-page';
  const prevDisabled = cur <= 1 ? ' disabled' : '';
  const nextDisabled = cur >= totalPages ? ' disabled' : '';
  return '<div class="pager">' +
    '<span class="pager-info">显示 ' + fmtInt(start) + '–' + fmtInt(end) + ' / 共 ' + fmtInt(total) + ' ' + unit + '</span>' +
    '<div class="pager-btns">' +
      '<button type="button" class="xs" ' + attr + '="1"' + prevDisabled + '>首页</button>' +
      '<button type="button" class="xs" ' + attr + '="' + (cur - 1) + '"' + prevDisabled + '>上一页</button>' +
      '<span class="pager-num">第 ' + cur + ' / ' + totalPages + ' 页</span>' +
      '<button type="button" class="xs" ' + attr + '="' + (cur + 1) + '"' + nextDisabled + '>下一页</button>' +
    '</div></div>';
}
/* 跨天窗口只写 HH:00 会看起来像同一天内倒序（16:00 → 15:00 → …）。
   跨度跨自然日或超过 20h 时把 MM-DD 带上；日桶本身只显示 MM-DD。 */
function fmtAxisTimeLabel(ms, t0, t1, scope) {
  const d = new Date(ms);
  const p2 = n => String(n).padStart(2, '0');
  const md = p2(d.getMonth() + 1) + '-' + p2(d.getDate());
  if (scope === 'day') return md;
  const sameDay = new Date(t0).toDateString() === new Date(t1).toDateString();
  return sameDay && Math.abs(t1 - t0) <= 20 * 3600000
    ? p2(d.getHours()) + ':00'
    : md + ' ' + p2(d.getHours()) + ':00';
}

function renderUsageChart(series) {
  const host = $('usChart');

  // 丢掉时间解析不出来的点，而不是让 NaN 传染整张图。
  let pts = [];
  for (const p of series) {
    const t = parsePointTime(p);
    if (t === null) continue;
    const pt = Number(p.prompt_tokens || 0);
    const ct = Number(p.completion_tokens || 0);
    pts.push({ t, scope: p.scope, raw: p.t, pt, ct, tt: Number(p.total_tokens || 0) || (pt + ct),
               req: p.requests || 0 });
  }
  let foldedDays = false;
  if (pts.length > 180 && pts.some(p => p.scope !== 'day')) {
    const p2 = n => String(n).padStart(2, '0');
    const days = new Map();
    for (const p of pts) {
      const d = new Date(p.t);
      const dayKey = d.getFullYear() + '-' + p2(d.getMonth() + 1) + '-' + p2(d.getDate());
      let acc = days.get(dayKey);
      if (!acc) {
        acc = { t: new Date(d.getFullYear(), d.getMonth(), d.getDate()).getTime(), scope: 'day', raw: dayKey, pt: 0, ct: 0, tt: 0, req: 0 };
        days.set(dayKey, acc);
      }
      acc.pt += p.pt;
      acc.ct += p.ct;
      acc.tt += p.tt;
      acc.req += p.req;
    }
    pts = Array.from(days.values()).sort((a, b) => a.t - b.t);
    foldedDays = true;
  }
  if (!pts.length) {
    host.innerHTML = '<div class="us-empty">暂无用量数据。发起一次对话后再刷新。</div>';
    $('usChartNote').textContent = '—';
    return;
  }

  const W = chartWidth(host, 1200, 760, 1400), H = 200, PL = 58, PR = 14, PT = 18, PB = 30;
  const iw = W - PL - PR, ih = H - PT - PB;

  const t0 = pts[0].t;
  const t1 = pts[pts.length - 1].t;
  const span = Math.max(1, t1 - t0);

  const max = Math.max(1, ...pts.map(p => p.tt));
  const step = niceStep(max, 4);
  const axisMax = step * 4;
  const peak = pts.reduce((a, b) => (b.tt > a.tt ? b : a), pts[0]);
  const avg = pts.reduce((s, p) => s + p.tt, 0) / pts.length;
  const chartNote = pts.length + ' 个点 · 峰值 ' + fmtTok(peak.tt) + ' @ ' +
    fmtAxisTimeLabel(peak.t, t0, t1, peak.scope) + ' · 均值 ' + fmtTok(avg) +
    (foldedDays ? ' · 已按日折叠' : '');
  // completion 通常只占 prompt 的千分之几：与 prompt 同轴时柱高接近 0，图例却并列
  // 展示两个系列，读者会以为图没画出来。占比 <1% 时在 note 里点明「不是没数据，
  // 是量级差」，避免误判成图表故障。
  const ctSum = pts.reduce((s, p) => s + p.ct, 0);
  const ttSum = pts.reduce((s, p) => s + p.tt, 0);
  const ctPct = ttSum > 0 ? ctSum / ttSum * 100 : 0;
  const mixNote = ctPct > 0 && ctPct < 1
    ? ' · completion 占 ' + ctPct.toFixed(1) + '%（同轴几乎不可见）'
    : '';
  $('usChartNote').textContent = chartNote + mixNote;

  // 柱宽取「最小真实间隔」的 70%，并夹在合理区间内——窗口拉到 30 天时柱子会
  // 变细，但不会细到看不见。
  let minGap = Infinity;
  for (let i = 1; i < pts.length; i++) minGap = Math.min(minGap, pts[i].t - pts[i - 1].t);
  if (!isFinite(minGap) || minGap <= 0) minGap = span;
  const slot = iw * (minGap / span);
  const bw = Math.max(2, Math.min(30, slot * 0.7));

  // 首尾各让出半个柱宽：否则第一个点和最后一个点的柱子会各有一半跑到绘图区外
  // （末点柱子贴着卡片右边缘被切掉），刻度仍用同一个 xOf，标签与柱子始终对齐。
  const xOf = t => PL + bw / 2 + (t - t0) / span * Math.max(1, iw - bw);
  const yOf = v => PT + ih - ih * (v / axisMax);

  let out = '<svg viewBox="0 0 ' + W + ' ' + H + '" role="img" aria-label="Token 时序图：' +
            pts.length + ' 个数据点" preserveAspectRatio="xMidYMid meet">';

  // 柱体渐变：顶部实、底部略透，堆叠时两段仍能一眼分清（纯色块并排会糊成一片）。
  // 注意 stop-color 必须走 style 而不是 presentation 属性——Blink/WebKit 不解析
  // 属性里的 var()，写成 stop-color="var(--accent)" 会整条渐变失效（柱子全透明）。
  out += '<defs>' +
    '<linearGradient id="usGradP" x1="0" y1="0" x2="0" y2="1">' +
    '<stop offset="0" style="stop-color:var(--accent);stop-opacity:1"/>' +
    '<stop offset="1" style="stop-color:var(--accent);stop-opacity:.6"/></linearGradient>' +
    '<linearGradient id="usGradC" x1="0" y1="0" x2="0" y2="1">' +
    '<stop offset="0" style="stop-color:var(--ok);stop-opacity:1"/>' +
    '<stop offset="1" style="stop-color:var(--ok);stop-opacity:.6"/></linearGradient>' +
    '</defs>';

  // y 轴网格 + 刻度
  for (let i = 0; i <= 4; i++) {
    const y = PT + ih - (ih * i / 4);
    out += '<line class="gl" x1="' + PL + '" y1="' + y.toFixed(1) + '" x2="' + (W - PR) +
           '" y2="' + y.toFixed(1) + '"/>';
    out += '<text class="tk" x="' + (PL - 6) + '" y="' + (y + 3.5).toFixed(1) +
           '" text-anchor="end">' + fmtTokTick(axisMax * i / 4) + '</text>';
  }

  // 跨天日期分隔线画在柱子之前：画在之后会横穿柱体，像把柱子切成两半。
  let prevDay = null;
  for (const p of pts) {
    const d = new Date(p.t).getDate();
    if (prevDay !== null && d !== prevDay) {
      const x = xOf(p.t).toFixed(1);
      out += '<line class="gl" x1="' + x + '" y1="' + PT + '" x2="' + x + '" y2="' +
             (PT + ih) + '" style="opacity:.28;pointer-events:none"/>';
    }
    prevDay = d;
  }

  // 均值参考线挪到柱子之后绘制（见下方），否则柱高的时段会把虚线完全盖住。

  // 柱子
  const yBase = PT + ih;
  for (const p of pts) {
    const x = xOf(p.t) - bw / 2;
    const hTot = ih * (p.tt / axisMax);
    const hP = p.tt ? hTot * (p.pt / p.tt) : 0;
    const hC = Math.max(p.tt && p.ct ? 1 : 0, hTot - hP);
    // 每根柱子包一个 <g>，把 <title> 放进去。
    //
    // 为什么必须包裹：SVG 里 <title> 描述的是它的**父元素**。此前 <title> 是
    // <rect> 的兄弟节点（rect 自闭合，无法包含子节点），于是全部平铺在 <svg>
    // 根下 —— 整张图只有一个 tooltip（浏览器取第一个），悬停任何柱子都显示同一
    // 份数据（issue #128）。包进 <g> 后 tooltip 跟随该柱，且堆叠的两段
    //（prompt + completion）共用同一个提示。
    out += '<g><title>' + esc(p.raw) + '  ' + fmtTok(p.pt) + ' prompt / ' +
           fmtTok(p.ct) + ' completion / ' + p.req + ' 次</title>';
    // 圆角只给堆叠顶端（贴轴的底边保持方角，柱子才像"立"在基线上）。
    // 类名用 usbar 而不是 bar：账号池的积分条是 .bar{height:3px}，而 SVG2 里
    // height 是 rect 的 CSS 几何属性，同名类会把每根柱子压成 3px 高（踩过）。
    if (hP > 0) out += '<rect class="usbar" x="' + x.toFixed(2) + '" y="' + (yBase - hP).toFixed(2) +
      '" width="' + bw.toFixed(2) + '" height="' + hP.toFixed(2) +
      '" fill="url(#usGradP)"' + (hC > 0 ? '' : ' rx="1.5"') + '/>';
    if (hC > 0) out += '<rect class="usbar" x="' + x.toFixed(2) + '" y="' + (yBase - hP - hC).toFixed(2) +
      '" width="' + bw.toFixed(2) + '" height="' + hC.toFixed(2) +
      '" fill="url(#usGradC)" rx="1.5"/>';
    out += '</g>';
  }

  // 均值参考线画在柱子之后：先画会被高柱完全盖住，虚线等于不存在。
  // v3：图内不再写"均值/峰值"文字——usChartNote 已经给出两者。
  if (avg > 0 && avg < axisMax) {
    const y = yOf(avg);
    out += '<line class="avg" x1="' + PL + '" y1="' + y.toFixed(1) + '" x2="' + (W - PR) +
           '" y2="' + y.toFixed(1) + '" style="pointer-events:none"/>';
  }

  // x 轴基线画在柱子之后，避免压在柱底
  out += '<line class="ax" x1="' + PL + '" y1="' + yBase + '" x2="' + (W - PR) +
         '" y2="' + yBase + '"/>';

  // x 轴刻度：按真实时间等距取 6 个位置，取该位置**最近的实际柱子**做标签，
  // 所以标签永远落在有数据的点上，不会指到空档里。
  const TICKS = Math.min(W < 420 ? 2 : (W < 700 ? 3 : (W < 900 ? 5 : 6)), pts.length);
  const usedLabel = new Set();
  for (let k = 0; k < TICKS; k++) {
    const target = t0 + span * (TICKS === 1 ? 0.5 : k / (TICKS - 1));
    let bi = 0, best = Infinity;
    for (let i = 0; i < pts.length; i++) {
      const d = Math.abs(pts[i].t - target);
      if (d < best) { best = d; bi = i; }
    }
    if (usedLabel.has(bi)) continue;
    usedLabel.add(bi);
    const p = pts[bi];
    // 首尾标签靠边对齐，避免被裁掉
    const cx = xOf(p.t);
    const anchor = cx < PL + 14 ? 'start' : (cx > W - PR - 14 ? 'end' : 'middle');
    out += '<text class="tk" x="' + Math.max(PL, Math.min(W - PR, cx)).toFixed(1) +
           '" y="' + (PT + ih + 15) + '" text-anchor="' + anchor + '">' +
           esc(fmtAxisTimeLabel(p.t, t0, t1, p.scope)) + '</text>';
  }

  out += '</svg>';
  host.innerHTML = out;
}

function fmtTokTip(v) { return fmtTok(v); }

let usageRateWarmAt = 0;
async function warmUsageModelRates() {
  if (Date.now() - usageRateWarmAt < 10 * 60 * 1000) return;
  try {
    await api('models');
  } catch (e) {
    // 倍率回填是可选增强；失败不阻塞用量统计，10 分钟后再试。
  }
  usageRateWarmAt = Date.now();
}

async function loadUsage() {
  const q = trangeQuery('usRange', true);
  q.set('series_granularity', 'auto');
  try {
    await warmUsageModelRates();
    // 积分单价已移到「模型与价格」页：用量页只拉 token/积分消耗统计。
    const d = await api('usage?' + q.toString());
    renderUsage(d);
  } catch (e) {
    // 失败时全部区块都要清干净：只改图表会留下上一次窗口的数字，看起来像"刷新成功"。
    usageData = null;
    $('usChart').innerHTML = '<div class="us-empty">读取用量失败：' + esc(shortErr(e.message)) + '</div>';
    $('usChartNote').textContent = '—';
    $('usStats').innerHTML = '';
    $('usCreditStats').innerHTML = '';
    $('usNote').textContent = '—';
    $('usCreditNote').textContent = '—';
    $('usDimNote').textContent = '—';
    $('usDimHead').innerHTML = '';
    $('usCreditHead').innerHTML = '';
    $('usDimTabs').innerHTML = usTabsHtml(US_DIM_TABS, usDim, null);
    $('usCreditTabs').innerHTML = usTabsHtml([['account', '按账号'], ['model', '按模型']], usCreditDim, null);
    const dimSpan = (US_DIMS[usDim] || US_DIMS.account).span;
    const creditSpan = usCreditDim === 'model' ? 8 : 7;
    $('usDimBody').innerHTML = '<tr><td colspan="' + dimSpan + '">' + stateBlock({ kind: 'error', title: '读取用量失败', desc: shortErr(e.message), actionHtml: '<button type="button" class="xs" data-usage-retry>重试</button>' }) + '</td></tr>';
    $('usCreditBody').innerHTML = '<tr><td colspan="' + creditSpan + '">' + stateBlock({ kind: 'error', title: '读取用量失败', desc: shortErr(e.message), actionHtml: '<button type="button" class="xs" data-usage-retry>重试</button>' }) + '</td></tr>';
    if ($('usDimPager')) $('usDimPager').innerHTML = '';
    if ($('usCreditPager')) $('usCreditPager').innerHTML = '';
    if ($('usSaveNum')) { $('usSaveNum').textContent = '—'; $('usSaveNum').classList.add('off'); }
    if ($('usSaveSub')) $('usSaveSub').textContent = '读取用量失败';
    if ($('usSaveCovBar')) $('usSaveCovBar').style.width = '0%';
    if ($('usSaveCovTxt')) $('usSaveCovTxt').textContent = '—';
    if ($('usSaveMeta')) $('usSaveMeta').textContent = '—';
    if ($('usSaveFoot')) $('usSaveFoot').textContent = '—';
    if ($('usSaveMore')) $('usSaveMore').hidden = true;
    if ($('usSaveRows')) $('usSaveRows').innerHTML = '<tr><td colspan="5">' + stateBlock({ kind: 'error', title: '读取用量失败', desc: shortErr(e.message), actionHtml: '<button type="button" class="xs" data-usage-retry>重试</button>' }) + '</td></tr>';
  }
}

if ($('btnUsage')) $('btnUsage').onclick = loadUsage;
if ($('view-usage')) $('view-usage').addEventListener('click', ev => { if (ev.target.closest('[data-usage-retry]')) loadUsage(); });
// 时间范围控件绑定：任何改动（预设切换 / 自定义起止）都重新拉一次用量。
if ($('usRange')) trangeBind('usRange', loadUsage);

/* ── 积分构成 ─────────────────────────────────────────────────────── */
/* 一个账号的余额是若干积分包之和。包按来源命名（「国内运营裂变包」「拉新权益包」
   「个人体验版」…），面额从 6 到 1500 不等，且**按次发放**。所以两个任务完成度
   完全一致的账号，余额可能差上千——差别只在包里。这里把逐包明细摊开，并给每个
   包名一个稳定配色，跨账号对比时同色即同类。 */

/* v3：色板走 CSS 令牌，深/浅主题各一套（浅色在白底上对比更足）。
   返回 var(...) 字符串，可直接塞进 background / --seg-color 等内联属性。 */
const PK_COLORS = ['var(--chart-1)', 'var(--chart-2)', 'var(--chart-3)', 'var(--chart-4)',
                   'var(--chart-5)', 'var(--chart-6)', 'var(--chart-7)', 'var(--chart-8)',
                   'var(--chart-9)', 'var(--chart-10)'];
const PK_ACCOUNT_COLORS = ['var(--chart-1)', 'var(--chart-2)', 'var(--chart-3)', 'var(--chart-4)',
                           'var(--chart-5)', 'var(--chart-11)', 'var(--chart-7)', 'var(--chart-10)',
                           'var(--chart-12)', 'var(--chart-8)', 'var(--chart-9)', 'var(--chart-6)'];

function pkColor(i) { return PK_COLORS[i % PK_COLORS.length]; }

// pkAccountColorMap 按 UID 稳定分配颜色：排序后分配，账号刷新/重排不会换色。
function pkAccountColorMap(list) {
  const uids = (list || [])
    .filter(a => a && !a.error && a.uid)
    .map(a => String(a.uid))
    .sort();
  const colors = new Map();
  uids.forEach((uid, i) => colors.set(uid, PK_ACCOUNT_COLORS[i % PK_ACCOUNT_COLORS.length]));
  return colors;
}

/* pkBySource 把包按名称归并，得到「来源 → 面额/余额/个数」。这是对比的关键视图：
   两个号的差异一定体现在某几个来源的面额上。 */
function pkBySource(packs) {
  const m = new Map();
  for (const p of packs) {
    // 分组键用 code + name，而不是只 name：上游给「首登赠送」和普通活动包用了
    // **同一个 PackageName 和同一个 PackageCode**，只按 name 会把两类混成一类，
    // 那正是当初「两个号为何差 1500」看不出来的原因。这里至少把 code 带进键里，
    // 并在卡片上显示最早的发放时间。
    const k = (p.package_code || '') + '|' + (p.name || '(未命名)');
    const e = m.get(k) || {
      key: k, name: p.name || '(未命名)', code: p.package_code || '',
      n: 0, remain: 0, size: 0, used: 0, minEnd: '', minCreated: '',
    };
    e.n += 1;
    e.remain += Number(p.remain || 0);
    e.size += Number(p.size || 0);
    e.used += Number(p.used || 0);
    const t = (p.end_time || '').slice(0, 10);
    if (t && (!e.minEnd || t < e.minEnd)) e.minEnd = t;
    const c = (p.created_at || '').slice(0, 10);
    if (c && (!e.minCreated || c < e.minCreated)) e.minCreated = c;
    m.set(k, e);
  }
  return [...m.values()].sort((a, b) => b.size - a.size);
}

const PK_DEFAULT_DETAIL_LIMIT = 5;

function pkDetailLimitValue(raw) {
  const n = Number(raw);
  return Number.isFinite(n) && n > 0 ? Math.floor(n) : PK_DEFAULT_DETAIL_LIMIT;
}

function pkDetailLimit(cfg) {
  return pkDetailLimitValue(cfg && cfg.panel && cfg.panel.package_detail_limit);
}

const PK_DAY_MS = 24 * 3600 * 1000;

function pkExpiryMs(p) {
  const raw = Number(p && p.expires_at);
  if (Number.isFinite(raw) && raw > 0) return raw;
  const text = String((p && p.end_time) || '').trim();
  if (!text) return null;
  let iso = text.includes('T') ? text : text.replace(' ', 'T');
  if (!/(?:Z|[+-]\d\d:\d\d)$/.test(iso)) iso += '+08:00';
  const parsed = Date.parse(iso);
  return Number.isFinite(parsed) ? parsed : null;
}

// pkDetailCompare 只服务单账号逐包明细：正余额包先按到期时间挑选默认展示项，
// 其余正余额包与已用完包分别折叠；同一到期时间按面额降序。主键跟随视图排序
// 模式（pkSortMode，声明在本区块末尾的绑定块）：end_asc 到期升序、size_desc
// 面额降序（同面额按到期升序）。typeof 守卫：前端 harness 的区域切片求值里
// 没有该全局，回落 end_asc（= 上游原有语义，切片测试的期望序不受影响）。
function pkDetailCompare(a, b) {
  const sizeOf = p => {
    const n = Number(p && p.size);
    return Number.isFinite(n) ? n : 0;
  };
  const mode = (typeof pkSortMode === 'string' && pkSortMode) || 'end_asc';
  if (mode === 'size_desc') {
    const d = sizeOf(b) - sizeOf(a);
    if (d !== 0) return d;
  }
  const ea = pkExpiryMs(a), eb = pkExpiryMs(b);
  if (ea == null && eb != null) return 1;
  if (ea != null && eb == null) return -1;
  if (ea != null && eb != null && ea !== eb) return ea - eb;
  return sizeOf(b) - sizeOf(a);
}

function pkDetailGroups(packs, limit) {
  const active = [], used = [];
  let usedSize = 0, restSize = 0, restRemain = 0;
  for (const p of packs || []) {
    const remain = Number(p && p.remain);
    if (remain > 0) {
      active.push(p);
      continue;
    }
    used.push(p);
    const size = Number(p && p.size);
    if (Number.isFinite(size)) usedSize += size;
  }
  active.sort(pkDetailCompare);
  used.sort(pkDetailCompare);
  const visible = active.slice(0, pkDetailLimitValue(limit));
  const rest = active.slice(visible.length);
  for (const p of rest) {
    const size = Number(p && p.size);
    if (Number.isFinite(size)) restSize += size;
    const remain = Number(p && p.remain);
    if (Number.isFinite(remain)) restRemain += remain;
  }
  return { visible, rest, used, restSize, restRemain, usedSize };
}

function pkCreditOpacity(days) {
  if (days == null || !Number.isFinite(Number(days))) return 1;
  return 0.25 + 0.75 * Math.max(0, Math.min(29, Number(days) - 1)) / 29;
}

function pkExpiryText(expiresAt) {
  if (!expiresAt) return '无到期时间';
  const diff = expiresAt - Date.now();
  if (diff <= 0) return '已到期';
  const minutes = Math.max(1, Math.ceil(diff / 60000));
  if (minutes < 60) return '剩余 ' + minutes + ' 分钟';
  const hours = Math.ceil(diff / 3600000);
  if (hours < 24) return '剩余 ' + hours + ' 小时';
  return '剩余 ' + Math.ceil(diff / PK_DAY_MS) + ' 天';
}

let pkExpiryFmt = null;
function pkExpiryDateTime(expiresAt) {
  if (!expiresAt) return '—';
  const d = new Date(expiresAt);
  if (typeof Intl !== 'undefined' && typeof Intl.DateTimeFormat === 'function') {
    if (!pkExpiryFmt) {
      pkExpiryFmt = new Intl.DateTimeFormat('zh-CN', {
        timeZone: 'Asia/Shanghai', hour12: false,
        year: 'numeric', month: '2-digit', day: '2-digit',
        hour: '2-digit', minute: '2-digit', second: '2-digit',
      });
    }
    return pkExpiryFmt.format(d);
  }
  return d.toLocaleString('zh-CN', {
    timeZone: 'Asia/Shanghai', hour12: false,
    year: 'numeric', month: '2-digit', day: '2-digit',
    hour: '2-digit', minute: '2-digit', second: '2-digit',
  });
}

function pkAccountSegments(a, now) {
  let balance = Math.max(0, Number(a.remain || 0));
  const out = [];
  for (const p of a.packages || []) {
    const remain = Number(p.remain || 0);
    if (!Number.isFinite(remain) || remain <= 0 || balance <= 0) continue;
    const amount = Math.min(balance, remain);
    const expiresAt = pkExpiryMs(p);
    out.push({
      amount,
      expiresAt,
      days: expiresAt == null ? null : Math.max(0, Math.ceil((expiresAt - now) / PK_DAY_MS)),
      source: p.name || '积分',
      uid: String(a.uid || ''),
      accountName: a.nickname || String(a.uid || '').slice(0, 8) || '未命名账号',
    });
    balance -= amount;
  }
  return out.sort((x, y) => {
    if (x.expiresAt == null && y.expiresAt != null) return 1;
    if (x.expiresAt != null && y.expiresAt == null) return -1;
    return (x.expiresAt || 0) - (y.expiresAt || 0);
  });
}

// summarizeCreditDays 对齐 WorkDaddy：按精确剩余天数逐行聚合，无有效到期时间的余额
// 不进入图表，也不猜测到期日。账号内先按总余额约束逐包金额，避免上游重复记录膨胀。
function summarizeCreditDays(list, now) {
  const buckets = new Map();
  let unavailable = 0;
  for (const a of list || []) {
    if (a.error || !Number.isFinite(Number(a.remain))) {
      unavailable++;
      continue;
    }
    for (const segment of pkAccountSegments(a, now)) {
      if (segment.days == null) continue;
      let row = buckets.get(segment.days);
      if (!row) {
        row = { days: segment.days, credits: 0, segments: [] };
        buckets.set(segment.days, row);
      }
      row.credits += segment.amount;
      row.segments.push(segment);
    }
  }
  const rows = [...buckets.values()].sort((a, b) => a.days - b.days);
  for (const row of rows) {
    row.segments.sort((a, b) =>
      (a.expiresAt || Infinity) - (b.expiresAt || Infinity) ||
      a.accountName.localeCompare(b.accountName) ||
      a.source.localeCompare(b.source));
  }
  return { rows, accountCount: (list || []).length, unavailable };
}

function renderExpiryDistribution(list, now) {
  const summary = summarizeCreditDays(list, now);
  const accounts = (list || []).filter(a => a && !a.error && a.uid);
  const byUid = new Map(accounts.map(a => [String(a.uid), a]));
  const nameCounts = typeof acctNameCounts === 'function' ? acctNameCounts(accounts) : new Map();
  // 配色只保留前 8 个账号：19 个账号塞进 12 色令牌必然重复，重复色比灰色更误导。
  const totals = new Map();
  for (const row of summary.rows) for (const seg of row.segments) {
    totals.set(seg.uid, (totals.get(seg.uid) || 0) + seg.amount);
  }
  const topUids = [...totals.entries()].sort((a, b) => b[1] - a[1]).slice(0, 8)
    .map(([uid]) => uid);
  const chartColors = new Map(topUids.map((uid, i) => [uid, PK_ACCOUNT_COLORS[i]]));
  const near = summary.rows.filter(r => r.days <= 90);
  const long = summary.rows.filter(r => r.days > 90);
  const displayRows = near.length ? near : summary.rows;
  const maxCredits = Math.max(1, ...displayRows.map(r => r.credits || 0));
  const rows = displayRows.map(row => {
    const total = row.credits || 1;
    const width = Math.max(1.5, Math.min(100, row.credits / maxCredits * 100));
    let segs = row.segments;
    if (segs.length > 10) {
      const ranked = segs.slice().sort((a, b) => (b.amount || 0) - (a.amount || 0));
      const top = ranked.slice(0, 10);
      const rest = ranked.slice(10);
      const restAmt = rest.reduce((s, seg) => s + (seg.amount || 0), 0);
      top.push({ amount: restAmt, days: row.days, summaryRestCount: rest.length });
      segs = top;
    }
    const nodes = segs.map(segment => {
      const color = segment.summaryRestCount ? 'var(--ink-3)' : (chartColors.get(segment.uid) || 'var(--ink-3)');
      const title = segment.summaryRestCount
        ? '其他 ' + segment.summaryRestCount + ' 个账号 / ' + fmtTok(segment.amount) + ' 积分'
        : segment.source + '\n' + fmtTok(segment.amount) + ' 积分\n到期时间 ' +
          pkExpiryDateTime(segment.expiresAt) + '（' + pkExpiryText(segment.expiresAt) + '）\n' +
          segment.accountName;
      return '<span class="pk-expiry-seg" style="--seg-color:' + color +
        ';opacity:' + pkCreditOpacity(segment.days).toFixed(5) +
        ';flex:' + Math.max(0.008, segment.amount / total).toFixed(4) +
        ' 1 0" title="' + esc(title) + '" aria-label="' + esc(title) + '"></span>';
    }).join('');
    return '<div class="pk-expiry-row" title="' + esc(fmtTok(row.credits) + ' 积分 · 该档 ' + row.segments.length + ' 段') +
      '"><span>' + esc(row.days === 0 ? '已到期' : row.days + ' 天') +
      '</span><div class="pk-expiry-lane"><div class="pk-expiry-track" style="width:' +
      width.toFixed(2) + '%">' + nodes + '</div></div><b>' + esc(fmtTok(row.credits)) +
      '</b></div>';
  }).join('');
  const longCredits = long.reduce((s, r) => s + r.credits, 0);
  const foot = summary.accountCount + ' 个账号' +
    (summary.unavailable ? ' · ' + summary.unavailable + ' 个未获取余额' : '') +
    (long.length && near.length
      ? ' · 90 天以上 ' + long.length + ' 档 / ' + fmtTok(longCredits) + ' 积分（已折叠）'
      : '') + ' · 条长 = 该档积分合计';
  const legend = topUids.map(uid => '<span><i style="background:' + chartColors.get(uid) +
    '"></i>' + esc(typeof acctDisplayName === 'function'
      ? acctDisplayName(byUid.get(uid) || {}, nameCounts)
      : ((byUid.get(uid) || {}).nickname || uid)) + '</span>').join('') +
    (totals.size > topUids.length
      ? '<span><i style="background:var(--ink-3)"></i>其他 ' + (totals.size - topUids.length) + ' 个账号</span>'
      : '');
  const hdr = '<div class="pk-expiry-hdr"><span>剩余天数</span><span class="pk-expiry-mid">各账号构成 · 条长=该档总量</span><b>剩余积分</b></div>';
  $('pkExpiry').innerHTML = (rows
    ? hdr + '<div class="pk-expiry-chart">' + rows + '</div>'
    : '<div class="pk-expiry-empty">暂无可汇总积分</div>') +
    (legend ? '<div class="pk-expiry-legend">' + legend + '</div>' : '') +
    '<div class="pk-expiry-foot">' + esc(foot) + '</div>';
}

/* ── 积分构成：主从布局 ─────────────────────────────────────────────
   左列账号卡片（可滚动、点选高亮），右列当前账号逐包明细。明细不再排在
   一整屏卡片下面，点选后始终在同一屏可见。 */
function pkHasDetail(a) { return Array.isArray(a && a.packages); }

function pkRefreshButton(label, disabled) {
  return '<button type="button" class="xs primary" data-pk-refresh' +
    (disabled ? ' disabled' : '') + '>' + esc(label || '刷新明细') + '</button>';
}

function pkEmptyDetailHtml(title, desc, label) {
  return '<div class="pk-empty"><div class="big">' + esc(title) + '</div>' +
    '<div class="d">' + esc(desc) + '</div>' +
    '<div class="cta">' + pkRefreshButton(label || '刷新明细') + '</div></div>';
}

function pkDetailHeaderHtml(a, disp, noteHtml) {
  return '<div class="pk-detail-hd"><h3>' + esc(disp(a)) + ' · ' +
    esc(realmLabel(a && a.realm)) + '</h3>' +
    '<span class="grow"></span><span class="note">' + (noteHtml || '') + '</span>' +
    '<button type="button" class="xs ghost" data-pk-refresh title="向上游重新拉取全部启用账号的逐包明细（当前账号会一并更新）">刷新明细</button></div>';
}

function pkDetailTableHtml(a, detailLimit, disp, colorOf) {
  const groups = pkDetailGroups(a.packages || [], detailLimit);
  const rowOf = (p, rowGroup) => {
    const k = (p.package_code || '') + '|' + (p.name || '(未命名)');
    const sub = (p.sub_product_code || '').replace(/^sp_tcaca_codebuddyide_?/, '') ||
                (p.package_code || '').replace(/^TCACA_/, '');
    return '<tr' + (rowGroup ? ' class="pk-hidden-row pk-' + rowGroup +
      '-row" data-pk-row="' + rowGroup + '" hidden' : '') +
      '><td class="mark" aria-hidden="true"><i style="background:' +
      colorOf(k) + '"></i></td>' +
    '<td>' + esc(p.name || '(未命名)') +
      (sub ? '<div class="note">' + esc(sub) + '</div>' : '') + '</td>' +
    '<td class="num">' + fmtTok(p.size) + '</td>' +
    '<td class="num">' + fmtTok(p.remain) + '</td>' +
    '<td class="num">' + fmtTok(p.used) + '</td>' +
    '<td class="num">' + esc((p.created_at || '').slice(0, 16).replace('T', ' ') || '—') + '</td>' +
    '<td class="num">' + esc((p.end_time || '').slice(0, 10) || '—') + '</td>' +
    '</tr>';
  };
  const groupSummary = (group, label, count, size, remain) =>
    '<tr class="pk-group-summary"><td colspan="7"><button type="button" class="pk-group-toggle"' +
    ' data-pk-group="' + group + '" data-count="' + count + '" data-size="' + size +
    '" data-remain="' + remain + '" aria-expanded="false">' + label + '，展开</button></td></tr>';
  const rows = groups.visible.map(p => rowOf(p, '')).join('');
  const restSummary = groups.rest.length
    ? groupSummary('rest', '其余未用完 ' + groups.rest.length + ' 个包（面额合计 ' +
        fmtTok(groups.restSize) + ' · 剩余 ' + fmtTok(groups.restRemain) + '）',
        groups.rest.length, groups.restSize, groups.restRemain) +
      groups.rest.map(p => rowOf(p, 'rest')).join('')
    : '';
  const usedSummary = groups.used.length
    ? groupSummary('used', '已用完 ' + groups.used.length + ' 个包（面额合计 ' +
        fmtTok(groups.usedSize) + '）', groups.used.length, groups.usedSize, 0) +
      groups.used.map(p => rowOf(p, 'used')).join('')
    : '';
  return pkDetailHeaderHtml(a, disp, '余额 ' + fmtTok(a.remain) +
    ' / 总额 ' + fmtTok(a.size) + ' · 可用 ' + (groups.visible.length + groups.rest.length) + ' 个包' +
    (groups.used.length ? ' / 已用完 ' + groups.used.length + ' 个' : '') +
    ' · 最早到期前 ' + pkDetailLimitValue(detailLimit) + ' 条') +
    '<div class="tbl-wrap"><table class="acc"><thead><tr>' +
    '<th class="mark" aria-hidden="true"></th><th>包名 / 来源</th>' +
    '<th class="num">面额</th><th class="num">剩余</th><th class="num">已用</th>' +
    '<th class="num">发放</th><th class="num">到期</th>' +
    '</tr></thead><tbody>' + rows + restSummary + usedSummary + '</tbody></table></div>';
}

function pkDetailHtml(a, detailLimit, disp, colorOf) {
  if (!a) {
    return pkEmptyDetailHtml('没有可查看的账号',
      '账号池为空，或当前筛选下没有可显示的账号。先添加账号或刷新明细。', '刷新明细');
  }
  if (a.error) {
    return pkDetailHeaderHtml(a, disp, '查询失败') +
      pkEmptyDetailHtml('查询失败：' + shortErr(a.error),
        '该账号这次向上游查询积分包失败；账号本身仍可能可用。点「重新拉取」会串行扫描全部启用账号并重试。', '重新拉取');
  }
  if (!pkHasDetail(a)) {
    return pkDetailHeaderHtml(a, disp, '余额 ' + fmtTok(a.remain) +
      ' / 总额 ' + fmtTok(a.size) + ' · 未拉取逐包明细') +
      pkEmptyDetailHtml('还没有逐包明细',
        '当前显示的是池内基线快照：只有余额，没有逐包构成。点「刷新明细」向上游串行拉取全部启用账号的积分包；完成后本账号的明细会自动更新。',
        '刷新明细');
  }
  if (!a.packages.length) {
    return pkDetailHeaderHtml(a, disp, '余额 ' + fmtTok(a.remain) +
      ' / 总额 ' + fmtTok(a.size) + ' · 0 个积分包') +
      pkEmptyDetailHtml('该账号没有积分包记录',
        '上游返回 0 个积分包；可能是账号尚未获得赠送包，或包已全部过期。余额与到期信息仍以上方卡片为准。',
        '重新拉取');
  }
  return pkDetailTableHtml(a, detailLimit, disp, colorOf);
}

function renderPkBanner(d) {
  const el = $('pkBanner');
  if (!el) return;
  const baseline = !!(d && (d.baseline === true || !parseAPITime(d.fetched_at)));
  const scanning = !!(d && d.scanning);
  if (!baseline && !scanning) {
    el.hidden = true;
    el.innerHTML = '';
    return;
  }
  const done = Number(d && d.done) || 0;
  const total = Number(d && d.total) || 0;
  el.hidden = false;
  el.innerHTML = '<span class="grow">' + esc(scanning
    ? '正在串行扫描全部启用账号的积分明细 (' + done + '/' + total + ')…'
    : '当前显示池内基线快照：只有余额，没有逐包构成。点「刷新明细」向上游串行拉取。') +
    '</span>' + pkRefreshButton(scanning ? '扫描中…' : '刷新明细', scanning);
}

function pkCardStateText(a) {
  if (a && a.error) return '查询失败：' + shortErr(a.error);
  if (!pkHasDetail(a)) return '未拉取明细';
  if (!a.packages.length) return '无积分包';
  return '';
}

function pkFilterSortAccounts(list, disp) {
  const qEl = $('pkQ');
  const realmEl = $('pkRealm');
  const sortEl = $('pkAcctSort');
  const q = String(qEl && qEl.value || '').trim().toLowerCase();
  const realm = String(realmEl && realmEl.value || '').trim().toLowerCase();
  const sortMode = String(sortEl && sortEl.value || 'default');
  let out = list.filter(a => {
    if (!a) return false;
    if (realm && String(a.realm || 'cn').toLowerCase() !== realm) return false;
    if (q) {
      const rem = typeof remarkOf === 'function' ? String(remarkOf(a.uid) || '') : '';
      const hay = [a.nickname, a.uid, disp(a), rem, realmLabel(a.realm)].join(' ').toLowerCase();
      if (!hay.includes(q)) return false;
    }
    return true;
  });
  if (sortMode === 'remain_desc') {
    out = out.slice().sort((a, b) => Number(b.remain || 0) - Number(a.remain || 0));
  } else if (sortMode === 'remain_asc') {
    out = out.slice().sort((a, b) => Number(a.remain || 0) - Number(b.remain || 0));
  } else if (sortMode === 'expiry_asc') {
    const earliest = a => {
      let min = Infinity;
      for (const p of (a.packages || [])) {
        if (Number(p && p.remain || 0) <= 0) continue;
        const ms = pkExpiryMs(p);
        if (ms != null && ms < min) min = ms;
      }
      return min;
    };
    const cache = new Map(out.map(a => [a, earliest(a)]));
    out = out.slice().sort((a, b) => cache.get(a) - cache.get(b) || Number(a.remain || 0) - Number(b.remain || 0));
  } else if (sortMode === 'name_asc') {
    out = out.slice().sort((a, b) => disp(a).localeCompare(disp(b), 'zh-Hans-CN'));
  }
  return out;
}

function renderPkListAndDetail(d, detailLimit, skipExpiry) {
  d = d || {};
  const list = (d.accounts || []);
  const summaryEl = $('pkSummary');
  // 主从布局下左列是独立滚动容器：重绘（点卡片 / 刷新）不能把滚动位置打回顶部，
  // 否则刚点到的第 4、5 个账号会从视野里消失，看起来像「点了没反应」。
  const summaryScroll = summaryEl ? summaryEl.scrollTop : 0;
  const nameCounts = typeof acctNameCounts === 'function' ? acctNameCounts(list) : new Map();
  const disp = a => typeof acctDisplayName === 'function'
    ? acctDisplayName(a, nameCounts)
    : ((a && (a.nickname || a.uid)) || '');
  const now = Date.now();
  const expiryColors = pkAccountColorMap(list);
  if (!skipExpiry) {
    renderExpiryDistribution(list, now);
    renderPkBanner(d);
  }
  if (!list.length) {
    if (typeof pkRenderCtx !== 'undefined') pkRenderCtx = null;
    $('pkSummary').innerHTML = '<div class="empty">没有账号</div>';
    $('pkDetail').innerHTML = pkEmptyDetailHtml('没有账号',
      '账号池为空，先添加账号后再看积分构成。', '刷新明细');
    if ($('pkAcctSel')) $('pkAcctSel').innerHTML = '';
    if ($('pkNote')) $('pkNote').textContent = '0 个账号';
    return;
  }

  // 每个账号只做一次 pkBySource 归并，并记录包名最大面额以便 O(N*K) 排序。
  const bySourceMap = new Map();
  const maxNameSize = new Map();
  const names = [];
  for (const a of list) {
    const srcs = pkBySource(pkHasDetail(a) ? a.packages : []);
    bySourceMap.set(a, srcs);
    for (const s of srcs) {
      const prev = maxNameSize.get(s.key);
      if (prev === undefined) {
        names.push(s.key);
        maxNameSize.set(s.key, s.size);
      } else if (s.size > prev) {
        maxNameSize.set(s.key, s.size);
      }
    }
  }
  names.sort((x, y) => (maxNameSize.get(y) || 0) - (maxNameSize.get(x) || 0));
  const colorOf = n => pkColor(names.indexOf(n));

  const shownList = pkFilterSortAccounts(list, disp);
  const maxRemain = Math.max(1, ...list.map(a => Number(a.remain || 0)));
  // 包含查询失败账号：点错误卡片也要能选中并看到失败原因，不能因为
  // “没有 packages” 就把选择重置回第一个正常账号。
  const selectable = shownList.filter(a => a && a.uid);
  const byUid = new Map(selectable.map(a => [String(a.uid), a]));
  if (!byUid.has(String(pkSelectedUid))) {
    const firstOk = selectable.find(a => !a.error);
    pkSelectedUid = firstOk ? String(firstOk.uid)
      : (selectable[0] ? String(selectable[0].uid) : '');
  }
  if (typeof pkRenderCtx !== 'undefined') {
    pkRenderCtx = { byUid, detailLimit, disp, colorOf };
  }
  const pkSel = $('pkAcctSel');
  if (pkSel) {
    pkSel.innerHTML = selectable.map(a => '<option value="' + esc(String(a.uid)) + '"' +
      (String(a.uid) === String(pkSelectedUid) ? ' selected' : '') + '>' +
      esc(disp(a)) + (a.error ? '（查询失败）' : '') + '</option>').join('');
    pkSel.hidden = !selectable.length;
  }

  $('pkSummary').innerHTML = shownList.map(a => {
    const isSel = String(a.uid) === String(pkSelectedUid);
    const selAttr = ' data-pk-uid="' + esc(String(a.uid)) + '" role="button" tabindex="0" aria-pressed="' +
      (isSel ? 'true' : 'false') + '"';
    const cls = 'pk-card' + (isSel ? ' on' : '');
    const cardNmHtml = typeof remarkName === 'function' ? remarkName(a.uid, esc(disp(a))) : esc(disp(a));
    if (a.error) {
      return '<div class="' + cls + '"' + selAttr + '>' +
        '<div class="who"><span class="nm">' + cardNmHtml + '</span>' +
        realmBadge(a.realm, realmLabel(a.realm)) + '</div>' +
        '<div class="sub">共 ' + fmtTok(a.size) + ' · 查询失败</div>' +
        '<div class="err">' + esc(shortErr(a.error)) + '</div></div>';
    }
    const hasDetail = pkHasDetail(a);
    const srcs = bySourceMap.get(a) || [];
    const total = Math.max(1, Number(a.size || 0));
    const bar = srcs.map(s =>
      '<i style="width:' + (s.size / total * 100).toFixed(2) + '%;background:' +
      colorOf(s.key) + '" title="' + esc(s.name) + ' ' + fmtTok(s.size) + '"></i>'
    ).join('');
    const legend = srcs.map(s =>
      '<span><i style="background:' + colorOf(s.key) + '"></i>' +
      esc(s.name.replace(/^CodeBuddy/, '')) + ' x' + s.n + ' · ' + fmtTok(s.size) +
      (s.minCreated ? ' · 首发 ' + esc(s.minCreated.slice(5)) : '') + '</span>'
    ).join('');
    const expiry = pkAccountSegments(a, now);
    const expiryTotal = Math.max(1, expiry.reduce((sum, s) => sum + s.amount, 0));
    const expiryColor = expiryColors.get(String(a.uid)) || 'var(--accent)';
    const expiryBar = expiry.length ? '<div class="expirybar" role="img" aria-label="积分到期分布">' +
      expiry.map(s => {
        const title = s.source + '\n' + fmtTok(s.amount) + ' 积分\n到期时间 ' +
          pkExpiryDateTime(s.expiresAt) + '（' + pkExpiryText(s.expiresAt) + '）';
        return '<i style="background:' + expiryColor +
          ';opacity:' + pkCreditOpacity(s.days).toFixed(5) +
          ';flex:' + Math.max(0.008, s.amount / expiryTotal).toFixed(4) +
          ' 1 0" title="' + esc(title) + '"></i>';
      }).join('') + '</div>' : '';
    const pkgCount = hasDetail ? a.packages.length : 0;
    const stateText = pkCardStateText(a);
    const sub = '共 ' + fmtTok(a.size) + ' · ' + (stateText || (pkgCount + ' 个包')) +
      (hasDetail && pkgCount ? ' · 占最高 ' + (Number(a.remain || 0) / maxRemain * 100).toFixed(0) + '%' : '');
    return '<div class="' + cls + '"' + selAttr + '>' +
      '<div class="who"><span class="nm">' + cardNmHtml + '</span>' +
      realmBadge(a.realm, realmLabel(a.realm)) + '</div>' +
      '<div class="big">' + fmtTok(a.remain) + '</div>' +
      '<div class="sub">' + esc(sub) + '</div>' +
      (bar ? '<div class="mixbar">' + bar + '</div>' : '') +
      expiryBar +
      (legend ? '<div class="pk-legend">' + legend + '</div>' : '') +
      '</div>';
  }).join('') || '<div class="empty">没有符合当前筛选条件的账号</div>';
  if (summaryEl) summaryEl.scrollTop = summaryScroll;

  const baseline = d.baseline === true || !parseAPITime(d.fetched_at);
  if ($('pkNote')) {
    $('pkNote').textContent = (shownList.length !== list.length ? shownList.length + ' / ' : '') +
      list.length + ' 个账号 · ' +
      (baseline ? '池内基线快照，点「刷新明细」拉取' : '点击账号看逐包明细');
  }

  const sel = byUid.get(String(pkSelectedUid));
  $('pkDetail').innerHTML = pkDetailHtml(sel, detailLimit, disp, colorOf);
}

function renderPackages(d, detailLimit) {
  renderPkListAndDetail(d, detailLimit, false);
}

if ($('pkDetail')) $('pkDetail').addEventListener('click', ev => {
  const btn = ev.target.closest('button[data-pk-group]');
  if (!btn) return;
  const body = btn.closest('tbody');
  if (!body) return;
  const group = btn.dataset.pkGroup;
  const expanded = btn.getAttribute('aria-expanded') === 'true';
  body.querySelectorAll('tr[data-pk-row="' + group + '"]').forEach(row => { row.hidden = expanded; });
  const count = btn.dataset.count || '0';
  const size = btn.dataset.size || '0';
  const remain = btn.dataset.remain || '0';
  btn.setAttribute('aria-expanded', String(!expanded));
  if (group === 'rest') {
    btn.textContent = expanded
      ? '其余未用完 ' + count + ' 个包（面额合计 ' + fmtTok(size) + ' · 剩余 ' +
        fmtTok(remain) + '），展开'
      : '收起其余未用完 ' + count + ' 个包';
  } else {
    btn.textContent = expanded
      ? '已用完 ' + count + ' 个包（面额合计 ' + fmtTok(size) + '），展开'
      : '收起已用完 ' + count + ' 个包';
  }
});

/* 账号摘要卡 = 明细选择器：点击/回车切换 #pkDetail 里唯一的一张表。 */
function pkScrollSelectedIntoView() {
  const listEl = $('pkSummary');
  if (!listEl) return;
  const cards = listEl.querySelectorAll('[data-pk-uid]');
  let card = null;
  for (const c of cards) {
    if (String(c.dataset.pkUid) === String(pkSelectedUid)) { card = c; break; }
  }
  if (!card) return;
  const lr = listEl.getBoundingClientRect();
  const cr = card.getBoundingClientRect();
  // 只滚左列自己的滚动容器，不带动整页（整页滚动由窄屏的 #pkDetail scrollIntoView 负责）。
  if (cr.top < lr.top) listEl.scrollTop -= (lr.top - cr.top);
  else if (cr.bottom > lr.bottom) listEl.scrollTop += (cr.bottom - lr.bottom);
}

function pickPkAccount(uid) {
  if (uid == null) return;
  pkSelectedUid = String(uid);
  if (typeof pkRenderCtx !== 'undefined' && pkRenderCtx && pkRenderCtx.byUid && pkRenderCtx.byUid.has(pkSelectedUid)) {
    const listEl = $('pkSummary');
    if (listEl && typeof listEl.querySelectorAll === 'function') {
      listEl.querySelectorAll('[data-pk-uid]').forEach(c => {
        const on = String(c.dataset.pkUid) === pkSelectedUid;
        if (c.classList) c.classList.toggle('on', on);
        if (typeof c.setAttribute === 'function') c.setAttribute('aria-pressed', on ? 'true' : 'false');
      });
    }
    if ($('pkAcctSel')) $('pkAcctSel').value = pkSelectedUid;
    $('pkDetail').innerHTML = pkDetailHtml(pkRenderCtx.byUid.get(pkSelectedUid), pkRenderCtx.detailLimit, pkRenderCtx.disp, pkRenderCtx.colorOf);
  } else if (lastPackages) {
    renderPackages(lastPackages, lastDetailLimit);
  }
  pkScrollSelectedIntoView();
  // 窄屏主从堆叠：点完卡片把明细滚进视野，避免看起来「点了没反应」。
  if (typeof matchMedia === 'function' && matchMedia('(max-width: 1180px)').matches) {
    const el = $('pkDetail');
    if (el && el.scrollIntoView) el.scrollIntoView({ block: 'start', behavior: 'smooth' });
  }
}
if ($('pkSummary')) {
  $('pkSummary').addEventListener('click', ev => {
    const card = ev.target.closest('[data-pk-uid]');
    if (!card) return;
    ev.preventDefault();
    pickPkAccount(card.dataset.pkUid);
  });
  $('pkSummary').addEventListener('keydown', ev => {
    if (ev.key !== 'Enter' && ev.key !== ' ') return;
    const card = ev.target.closest('[data-pk-uid]');
    if (!card) return;
    ev.preventDefault();
    pickPkAccount(card.dataset.pkUid);
  });
}
if ($('pkAcctSel')) $('pkAcctSel').onchange = () => pickPkAccount($('pkAcctSel').value);
let pkQTimer = null;
if ($('pkQ')) $('pkQ').oninput = () => {
  clearTimeout(pkQTimer);
  pkQTimer = setTimeout(() => { if (lastPackages) renderPkListAndDetail(lastPackages, lastDetailLimit, true); }, 120);
};
if ($('pkRealm')) $('pkRealm').onchange = () => {
  if (lastPackages) renderPkListAndDetail(lastPackages, lastDetailLimit, true);
};
if ($('pkAcctSort')) $('pkAcctSort').onchange = () => {
  if (lastPackages) renderPkListAndDetail(lastPackages, lastDetailLimit, true);
};

/* 积分构成里的「刷新明细」入口：顶部基线 banner、明细头和空态共用同一个
   data-pk-refresh 属性；统一走 loadPackages(true)，不新增扫描路径。 */
if ($('pkBox')) $('pkBox').addEventListener('click', ev => {
  const btn = ev.target.closest('button[data-pk-refresh]');
  if (!btn || btn.disabled) return;
  loadPackages(true);
});

/* ── 逐包明细排序模式 ─────────────────────────────────────────────── */
/* 逐包明细的排序规则（选择持久化在 localStorage，跨会话记住）：
   end_asc   到期升序（默认）——快过期的包排最前，提醒优先消耗；无到期时间的
             包（上游没下发 end_time）没有可比的日期，统一垫底，不掺进日期序里；
   size_desc 面额降序——原来的展示口径，看「钱从哪来」。
   行序统一由 pkDetailCompare 实现（明细折叠分组共用同一比较器，切换模式时
   折叠组内行序同步跟随）。本块整体放在 renderPackages / renderExpiryDistribution
   之后：前端 harness 按区域切片求值（[PK_ACCOUNT_COLORS, renderExpiryDistribution)
   与 [PK_DEFAULT_DETAIL_LIMIT, renderPackages)），顶层 localStorage/$ 语句落进
   切片区会让无 DOM 桩的求值环境 ReferenceError——上游测试的切片边界不动。 */
const LS_PK_SORT = 'pkSortMode';
let pkSortMode = 'end_asc';
try { pkSortMode = localStorage.getItem(LS_PK_SORT) || 'end_asc'; } catch (e) { /* 隐私模式：默认排序 */ }
const PK_SORT_LABELS = { end_asc: '按到期升序 · 近的在前', size_desc: '按面额降序' };
// 排序切换时重排明细需要 detailLimit（上游折叠配置），loadPackages 拉到后缓存。
let lastDetailLimit = PK_DEFAULT_DETAIL_LIMIT;

// 排序规则控件：恢复上次选择并绑定切换。
if ($('pkSort')) {
  $('pkSort').value = pkSortMode;
  if ($('pkSort').value !== pkSortMode) {        // localStorage 里存了废弃值：回落默认
    pkSortMode = 'end_asc';
    try { localStorage.setItem(LS_PK_SORT, pkSortMode); } catch (e) {}   // 不用 removeItem：harness 桩无此方法
  }
  $('pkSort').onchange = () => {
    pkSortMode = $('pkSort').value;
    try { localStorage.setItem(LS_PK_SORT, pkSortMode); } catch (e) {}
    if (lastPackages) renderPackages(lastPackages, lastDetailLimit);   // 数据在内存，直接重排
  };
}

// loadPackages 默认只读服务端缓存/基线快照（零上游请求）；
// 显式刷新（force=true，点击「刷新」/「刷新明细」）才异步单飞扫描上游并轮询收口。
let pkgRefreshInFlight = null;
async function refreshPackagesAsync(triggerBtn, idleLabel) {
  if (pkgRefreshInFlight) { await pkgRefreshInFlight; return lastPackages; }
  const done = setBusy(triggerBtn, '扫描中…');
  pkgRefreshInFlight = (async () => {
    try {
      const [first, cfgRes] = await Promise.all([
        api('packages/refresh', { method: 'POST' }),
        api('config').catch(() => null),
      ]);
      if (cfgRes && cfgRes.config) lastDetailLimit = pkDetailLimit(cfgRes.config);
      let d = first;
      if (d && d.scanning) {
        d = await pollUntilIdle(
          () => api('packages'),
          res => res && res.scanning,
          res => {
            if (triggerBtn && res && res.total) triggerBtn.textContent = '扫描中 (' + (res.done || 0) + '/' + res.total + ')…';
            if ($('pkNote') && res) $('pkNote').textContent = '扫描中 (' + (res.done || 0) + '/' + (res.total || 0) + ')…';
            if ($('expNote') && res) $('expNote').textContent = '扫描中 (' + (res.done || 0) + '/' + (res.total || 0) + ')…';
            renderPkBanner(res || { baseline: true, scanning: true });
          },
          { interval: 1200, maxAttempts: 240 }
        );
      } else {
        d = await api('packages');
      }
      lastPackages = d;
      lastPackagesAt = parseAPITime(d && d.fetched_at) || Date.now();
      return d;
    } finally {
      pkgRefreshInFlight = null;
      done(idleLabel);
    }
  })();
  return await pkgRefreshInFlight;
}

async function loadPackages(force) {
  if (!force && lastPackages && lastPackagesAt > 0) {
    renderPackages(lastPackages, lastDetailLimit);
    const ageMin = Math.floor((Date.now() - lastPackagesAt) / 60000);
    if (ageMin > 0) {
      $('pkNote').textContent = lastPackages.accounts.length + ' 个账号 · ' + ageMin + ' 分钟前的数据，点「刷新」更新';
    } else if ($('pkNote')) {
      $('pkNote').textContent = lastPackages.accounts.length + ' 个账号 · 点击账号看逐包明细';
    }
    return;
  }
  if (force) {
    const listEl = $('pkSummary');
    const listScroll = listEl ? listEl.scrollTop : 0;
    $('pkSummary').innerHTML = '<div class="empty">正在串行扫描全部启用账号的积分明细…</div>';
    $('pkDetail').innerHTML = '<div class="pk-empty"><div class="big">正在扫描…</div>' +
      '<div class="d">串行向上游拉取逐包明细，完成后自动刷新。</div></div>';
    $('pkExpiry').innerHTML = '<div class="pk-expiry-empty">扫描中…</div>';
    renderPkBanner({ baseline: true, scanning: true });
    try {
      const d = await refreshPackagesAsync($('btnPk'), '刷新');
      renderPackages(d, lastDetailLimit);
      if (listEl) listEl.scrollTop = listScroll;
    } catch (e) {
      // 串行扫描失败时别把上一份能看的逐包明细清空：保留旧数据 + 在 note 标失败，
      // 只有从没成功加载过数据时才退化为整页错误态。
      if (lastPackages) {
        renderPackages(lastPackages, lastDetailLimit);
        if (listEl) listEl.scrollTop = listScroll;
        if ($('pkNote')) $('pkNote').textContent = '刷新失败：' + shortErr(e.message) + ' · 显示上次数据';
        renderPkBanner(lastPackages);
      } else {
        $('pkSummary').innerHTML = '<div class="empty">刷新失败：' + esc(shortErr(e.message)) + '</div>';
        $('pkDetail').innerHTML = pkEmptyDetailHtml('刷新失败', shortErr(e.message), '重试');
        $('pkExpiry').innerHTML = '<div class="pk-expiry-empty">刷新失败：' + esc(shortErr(e.message)) + '</div>';
        renderPkBanner({ baseline: false, scanning: false });
      }
    }
    return;
  }
  try {
    const [d, c] = await Promise.all([
      api('packages'),
      api('config').catch(() => null),
    ]);
    lastPackages = d;
    lastPackagesAt = parseAPITime(d && d.fetched_at);
    lastDetailLimit = pkDetailLimit(c && c.config);
    renderPackages(d, lastDetailLimit);
    if (!lastPackagesAt && $('pkNote')) {
      $('pkNote').textContent = (d.accounts || []).length + ' 个启用账号 · 池内基线快照，点「刷新明细」向上游拉取逐包明细';
    }
  } catch (e) {
    $('pkSummary').innerHTML = '<div class="empty">读取失败：' + esc(shortErr(e.message)) + '</div>';
    $('pkDetail').innerHTML = pkEmptyDetailHtml('读取失败', shortErr(e.message), '重试');
    $('pkExpiry').innerHTML = '<div class="pk-expiry-empty">读取失败：' + esc(shortErr(e.message)) + '</div>';
    renderPkBanner({ baseline: false, scanning: false });
  }
}

/* ── 积分到期提醒（首页卡片）────────────────────────────────────────── */
/* 积分不是永久的：签到/任务发的裂变包约一个月失效。只看「剩余积分 ÷ 日消耗」
   会系统性偏乐观——用不完的部分到期直接蒸发。这里把「最近要过期的是哪批、
   有多少、到期前每天要至少消耗多少」顶到首页，数据源与「积分构成」共用
   （lastPackages 缓存，EXP_FRESH_MS 内复用，不重复打上游）。 */

// expBatches 把某账号的包聚合成「到期日 → 该日作废积分」升序列表。
// 只统计 remain>0 且有到期时间的包——没余额/长期包到期没有任何影响。
function expBatches(packs) {
  const byDay = new Map();
  for (const p of packs || []) {
    const r = Number(p.remain || 0);
    const t = (p.end_time || '').slice(0, 10);
    if (r <= 0 || !t) continue;
    byDay.set(t, (byDay.get(t) || 0) + r);
  }
  return [...byDay.entries()]
    .map(([date, remain]) => ({ date, remain }))
    .sort((a, b) => (a.date < b.date ? -1 : 1));
}

function expDaysLeft(dateStr, today) {
  return Math.round((new Date(dateStr + 'T00:00:00') - today) / 86400000);
}

// expiryRowsHtml 到期提醒的逐账号行渲染。**「检查」与首页快照共用这一个函数**，
// 保证两条数据路径（逐包明细 / state 里的按日批次）输出完全一致：排序、今天/明天
// 文案、日均需耗、7 天内合计、随后批次都只有一份实现。
// list 每项形态：{ uid, nickname, packages:[{end_time, remain}], error? }。
function expiryRowsHtml(list) {
  const today = new Date(); today.setHours(0, 0, 0, 0);
  const nameCounts = typeof acctNameCounts === 'function' ? acctNameCounts(list) : new Map();
  // 按「最近到期」升序排（issue #125）。
  //
  // 后端 /panel/api/packages 是按**余额降序**返回的，恰好把 CN 账号都排在前面、
  // global 排在末尾，看起来像"按域分组"，其实只是余额顺序。这里再排一次，让
  // "最快过期的排最前"这个唯一重要的顺序成立，且不分域。
  //
  // 排序键用最早到期批次的日期（expBatches 已按日期升序，故 [0] 即最早）。
  // 查询失败的账号、以及 7 天内无到期的账号没有可比较的到期时间，统一排在最后，
  // 保持它们原本的相对顺序（稳定排序）。
  const keyed = list.map(a => {
    let key = null;
    if (!a.error) {
      const bs = expBatches(a.packages).filter(b => expDaysLeft(b.date, today) >= 0);
      if (bs.length) key = bs[0].date;
    }
    return { a, key };
  });
  keyed.sort((x, y) => {
    if (x.key !== y.key) {
      if (x.key === null) return 1;
      if (y.key === null) return -1;
      return x.key < y.key ? -1 : 1;
    }
    if (x.key === null) return 0;
    // 同日到期的账号按昵称/uid 兜底排序：两条数据路径（检查的余额降序、
    // overview 的 uid 升序）输入顺序不同，加固定 tie-break 才能保证输出一致。
    const ax = String(x.a.nickname || x.a.uid || '');
    const ay = String(y.a.nickname || y.a.uid || '');
    return ax < ay ? -1 : ax > ay ? 1 : 0;
  });
  return keyed.map(({ a }) => {
    const name = typeof acctDisplayName === 'function'
      ? acctDisplayName(a, nameCounts)
      : (a.nickname || String(a.uid || '').slice(0, 8));
    // 分域后到期提醒仍按紧急度混排；Global 行加前置域标，避免把国际版余额
    // 当成 CN 的。realmTag 由账号池区块定义；独立切片测试里可能不存在，故兜底。
    const tag = typeof realmTag === 'function' ? realmTag(a.realm, 'lead') : '';
    if (a.error) {
      return '<div class="exp-row"><span class="exp-dot mute"></span>' +
        '<span class="exp-nm" title="' + esc(name) + '">' + tag + esc(name) + '</span>' +
        '<span class="exp-main err">查询失败：' + esc(shortErr(a.error)) + '</span></div>';
    }
    const bs = expBatches(a.packages).filter(b => expDaysLeft(b.date, today) >= 0);
    if (!bs.length) {
      return '<div class="exp-row"><span class="exp-dot ok"></span>' +
        '<span class="exp-nm" title="' + esc(name) + '">' + tag + esc(name) + '</span>' +
        '<span class="exp-main">7 天内无到期积分</span></div>';
    }
    const first = bs[0];
    const days = expDaysLeft(first.date, today);
    const daily = Math.ceil(first.remain / Math.max(1, days));
    const week = bs.filter(b => expDaysLeft(b.date, today) <= 7)
      .reduce((s, b) => s + b.remain, 0);
    // 危险度：≤3 天红（不抓紧就真没了）、≤7 天琥珀、更远绿。
    // 上游扣包是 FEFO（按失效时刻升序，实测两号口径一致）：这些快过期批次正是
    // 被消耗得最快的，日均需耗给的是「哪怕单靠这个账号的自然流量也能对齐」的参照。
    const cls = days <= 3 ? 'bad' : days <= 7 ? 'warn' : 'ok';
    const dayWord = days === 0 ? '今天到期' : days === 1 ? '明天到期' : days + ' 天后到期';
    const more = bs.length > 4 ? '　等 ' + bs.length + ' 批' : '';
    const rest = bs.slice(1, 4).map(b =>
      '随后 ' + esc(b.date.slice(5)) + ' · ' + fmtTok(b.remain)).join('　') + more;
    return '<div class="exp-row"><span class="exp-dot ' + cls + '"></span>' +
      '<span class="exp-nm" title="' + esc(name) + '">' + tag + esc(name) + '</span>' +
      '<span class="exp-main">最近到期 <b>' + esc(first.date) + '</b>（' + dayWord +
      '）· 该批 <b>' + fmtTok(first.remain) + '</b> 积分 · 到期前日均需耗 ≥<b>' +
      fmtTok(daily) + '</b> 积分/天' +
      (week > first.remain ? ' · 7 天内合计 ' + fmtTok(week) : '') +
      (rest ? '<div class="note">' + rest + '</div>' : '') +
      '</span></div>';
  }).join('');
}

let expDeferredPayload = null; // 折叠状态下暂存最新快照，展开时再生成 DOM
let expUrgentPref = null;       // null = >8 个账号默认仅看 7 天内临期/异常
function expUrgentOnlyActive(totalCount) {
  if (expUrgentPref !== null) return expUrgentPref;
  const el = $('expUrgentOnly');
  if (el && el.dataset && el.dataset.userSet === '1') return !!el.checked;
  const on = Number(totalCount || 0) > 8;
  if (el) el.checked = on;
  return on;
}
function expFlushDeferred() {
  if (!expDeferredPayload) return;
  const p = expDeferredPayload;
  expDeferredPayload = null;
  if (p.kind === 'live') renderExpiry(p.d, true);
  else renderExpirySnapshot(p.d, true);
}
if ($('expUrgentOnly')) {
  $('expUrgentOnly').onchange = () => {
    expUrgentPref = !!$('expUrgentOnly').checked;
    if ($('expUrgentOnly').dataset) $('expUrgentOnly').dataset.userSet = '1';
    if (expDeferredPayload) expFlushDeferred();
    else if (lastPackages && (Date.now() - lastPackagesAt) < EXP_FRESH_MS) renderExpiry(lastPackages, true);
    else if (overviewData) renderExpirySnapshot(overviewData, true);
  };
}

function renderExpiry(d, forceRender) {
  const list = (d.accounts || []);
  if (!list.length) { $('expBox').hidden = true; return; }
  // 数据新鲜度透明化：走缓存时标注年龄，免得把旧数据误当实时。
  const ageMin = lastPackages ? Math.floor((Date.now() - lastPackagesAt) / 60000) : 0;
  $('expNote').textContent = (lastPackagesAt && ageMin > 0)
    ? list.length + ' 个账号 · ' + ageMin + ' 分钟前的数据'
    : list.length + ' 个账号 · 实时查询上游';
  $('expNote').title = '逐个账号实时查询上游的积分包明细；点「刷新明细」刷新。';
  const expNoteEl = $('expNote');
  if (expNoteEl && expNoteEl.dataset) expNoteEl.dataset.full = expNoteEl.textContent;
  $('expBox').hidden = false;
  if (!forceRender && typeof expFolded === 'function' && expFolded()) {
    expDeferredPayload = { kind: 'live', d };
    applyExpFold();
    return;
  }
  expDeferredPayload = null;
  const urgentOnly = typeof expUrgentOnlyActive === 'function' ? expUrgentOnlyActive(list.length) : false;
  const today = new Date(); today.setHours(0, 0, 0, 0);
  const filtered = urgentOnly
    ? list.filter(a => a && (a.error || expBatches(a.packages).some(b => {
      const dl = expDaysLeft(b.date, today);
      return dl >= 0 && dl <= 7;
    })))
    : list;
  const rows = expiryRowsHtml(filtered);
  const expEl = $('expList');
  const prevTop = expEl ? (expEl.scrollTop || 0) : 0;
  expEl.innerHTML = rows || (urgentOnly
    ? '<div class="empty inline">当前无 7 天内到期或查询失败账号（已过滤 ' + list.length + ' 个健康账号）</div>'
    : '<div class="empty">没有账号</div>');
  if (expEl) expEl.scrollTop = prevTop;
  if ($('expFilterNote')) {
    $('expFilterNote').textContent = urgentOnly ? '显示 ' + filtered.length + ' / ' + list.length + ' 个账号' : list.length + ' 个账号';
  }
  if (typeof applyExpFold === 'function') applyExpFold();
}

/* 快照版到期提醒：不查上游，直接用 /overview 里的 credits_expiry_buckets。
   后端每次余额刷新（默认每 60 分钟）按自然日聚合并写入 state.json，口径与
   「检查」的逐包按日汇总完全相同；这里把批次还原成 packages 形态后直接复用
   expiryRowsHtml，因此排序/今天明天/日均需耗/7 天内合计/随后批次全部一致。

   旧 state（升级后尚未跑过一轮余额刷新，或 Redis 快照来自旧版本）没有 buckets，
   退回只显示最早一批，保证卡片不空白；下一轮刷新后自动变成完整视图。 */
function renderExpirySnapshot(d, forceRender) {
  const list = (d && d.accounts) || [];
  // 空账号池不该出现一张「积分到期提醒 / 没有账号」的卡；账号池空态已经说清楚了。
  if (!list.length) { $('expBox').hidden = true; return; }
  const hasBuckets = list.some(a => Array.isArray(a.credits_expiry_buckets) && a.credits_expiry_buckets.length);
  if (hasBuckets) {
    const isoDay = v => {
      const dt = new Date(v);
      if (isNaN(dt.getTime())) return '';
      const p2 = n => String(n).padStart(2, '0');
      return dt.getFullYear() + '-' + p2(dt.getMonth() + 1) + '-' + p2(dt.getDate());
    };
    // 逐账号取批次；升级过渡期/单号刷新失败的账号可能还没有 buckets，用旧的
    // 「最早一批」字段兜底，避免在同一次渲染里被误报成「无到期」。
    const packagesOf = a => {
      const bs = a.credits_expiry_buckets || [];
      if (bs.length) {
        return bs.map(b => ({ end_time: (b.date || '') + 'T00:00:00', remain: b.remain }));
      }
      const day = isoDay(a.credits_earliest_expiry);
      return (day && a.credits_earliest_remaining)
        ? [{ end_time: day + 'T00:00:00', remain: a.credits_earliest_remaining }]
        : [];
    };
    renderExpiry({
      accounts: list.map(a => ({
        uid: a.uid,
        nickname: a.nickname,
        realm: a.realm,
        packages: packagesOf(a),
      })),
    }, forceRender);
    $('expNote').textContent = snapshotNoteText(list.length, d);
    const expNoteEl = $('expNote');
    if (expNoteEl && expNoteEl.dataset) expNoteEl.dataset.full = expNoteEl.textContent;
    if (typeof applyExpFold === 'function') applyExpFold();
    return;
  }
  $('expNote').textContent = snapshotNoteText(list.length, d);
  const expNoteEl = $('expNote');
  if (expNoteEl && expNoteEl.dataset) expNoteEl.dataset.full = expNoteEl.textContent;
  $('expNote').title = '快照来自本地状态，随后台余额刷新更新；点「刷新明细」拉取逐包实时明细。';
  $('expBox').hidden = false;
  if (!forceRender && typeof expFolded === 'function' && expFolded()) {
    expDeferredPayload = { kind: 'snap', d };
    applyExpFold();
    return;
  }
  expDeferredPayload = null;
  // 旧 state 兜底：只有最早一批的日期与数量。
  const today = new Date(); today.setHours(0, 0, 0, 0);
  const keyed = list.map(a => {
    // 后端给的是 RFC3339 带时区；无到期信息（长期包/未刷新）的账号排在最后。
    let key = null, ms = 0;
    if (a.credits_earliest_expiry) {
      const t = new Date(a.credits_earliest_expiry);
      if (!isNaN(t.getTime())) { ms = t.getTime(); key = ms; }
    }
    return { a, key, ms };
  });
  keyed.sort((x, y) => {
    if (x.key === null && y.key === null) return 0;
    if (x.key === null) return 1;
    if (y.key === null) return -1;
    return x.key - y.key;
  });
  const urgentOnly = typeof expUrgentOnlyActive === 'function' ? expUrgentOnlyActive(list.length) : false;
  const shown = urgentOnly
    ? keyed.filter(({ ms, a }) => {
      if (!ms || !a.credits_earliest_remaining) return false;
      const dt = new Date(ms);
      const p2 = n => String(n).padStart(2, '0');
      const when = dt.getFullYear() + '-' + p2(dt.getMonth() + 1) + '-' + p2(dt.getDate());
      const days = Math.max(0, Math.round((new Date(when + 'T00:00:00') - today) / 86400000));
      return days <= 7;
    })
    : keyed;
  const rows = shown.map(({ a, ms }) => {
    const nm = esc(a.nickname || String(a.uid || '').slice(0, 8));
    const tag = typeof realmTag === 'function' ? realmTag(a.realm, 'lead') : '';
    if (!ms || !a.credits_earliest_remaining) {
      return '<div class="exp-row"><span class="exp-dot ok"></span>' +
        '<span class="exp-nm" title="' + nm + '">' + tag + nm + '</span>' +
        '<span class="exp-main">无近期到期批次</span></div>';
    }
    // 与 expDaysLeft 同口径：按本地自然日算，而不是对精确时间戳 ceil（后者会把
    // 明天/今天各多算一天，日均需耗也随之少一半）。
    const dt = new Date(ms);
    const p2 = n => String(n).padStart(2, '0');
    const when = dt.getFullYear() + '-' + p2(dt.getMonth() + 1) + '-' + p2(dt.getDate());
    const days = Math.max(0, Math.round((new Date(when + 'T00:00:00') - today) / 86400000));
    const remain = Number(a.credits_earliest_remaining || 0);
    const daily = Math.ceil(remain / Math.max(1, days));
    const cls = days <= 3 ? 'bad' : days <= 7 ? 'warn' : 'ok';
    const dayWord = days === 0 ? '今天到期' : days === 1 ? '明天到期' : days + ' 天后到期';
    return '<div class="exp-row"><span class="exp-dot ' + cls + '"></span>' +
      '<span class="exp-nm" title="' + nm + '">' + tag + nm + '</span>' +
      '<span class="exp-main">最近到期 <b>' + esc(when) + '</b>（' + dayWord +
      '）· 该批 <b>' + fmtTok(remain) + '</b> 积分 · 到期前日均需耗 ≥<b>' +
      fmtTok(daily) + '</b> 积分/天' +
      '<div class="note">仅最早一批，点「刷新明细」看全部到期批次</div>' +
      '</span></div>';
  }).join('');
  $('expList').innerHTML = rows || (urgentOnly
    ? '<div class="empty inline">当前无 7 天内到期账号（已过滤 ' + list.length + ' 个健康账号）</div>'
    : '<div class="empty">没有账号</div>');
  if ($('expFilterNote')) {
    $('expFilterNote').textContent = urgentOnly ? '显示 ' + shown.length + ' / ' + list.length + ' 个账号' : list.length + ' 个账号';
  }
  if (typeof applyExpFold === 'function') applyExpFold();
}

// snapshotNoteText 快照卡片的数据新鲜度标注。界面本身 5 秒轮询一次，但卡片数据
// 只随余额后台刷新更新（默认每 60 分钟）——不标出来的话，5 秒级的界面刷新会让人
// 误以为数据也是 5 秒级新鲜。放在 renderExpirySnapshot 之后：前端 harness 按
// 「renderExpirySnapshot 起」切片求值，函数声明提升让它在同一切片内可用。
function snapshotNoteText(count, d) {
  const iv = Number(d && d.balance_refresh_sec) || 0;
  // balance_refreshed_at 在「进程刚起来、首轮后台刷新还没跑完」时是 Go 零值。
  // 裸 new Date().getTime() 会拿到 -62135596800000（真值负数），(Date.now()-它)/60000
  // 约等于 1.07e9，页面上就出现「1065522846 分钟前更新」。必须经 parseAPITime 归一化。
  const at = parseAPITime(d && d.balance_refreshed_at);
  if (iv <= 0) {
    return count + ' 个账号 · 本地快照（未开启后台刷新）';
  }
  const every = iv % 60 === 0 ? iv / 60 + ' 分钟' : iv + ' 秒';
  let tail = '每 ' + every + '后台刷新';
  if (at > 0) {
    const min = Math.floor((Date.now() - at) / 60000);
    tail += '，' + (min < 1 ? '刚刚更新' : min + ' 分钟前更新');
  }
  return count + ' 个账号 · ' + tail;
}

async function loadExpiry(force) {
  if (!$('expBox')) return;
  if (expFetching) return;
  const fresh = lastPackages && lastPackagesAt > 0 && (Date.now() - lastPackagesAt) < EXP_FRESH_MS;
  if (fresh && !force) { renderExpiry(lastPackages); return; }
  expFetching = true;
  $('expBox').hidden = false;
  if (!$('expList').children.length) $('expList').innerHTML = '<div class="empty">查询中…</div>';
  $('expNote').textContent = force ? '正在串行刷新明细…' : '读取缓存…';
  try {
    const d = force
      ? await refreshPackagesAsync($('btnExp'), '刷新明细')
      : await api('packages');
    lastPackages = d;
    lastPackagesAt = parseAPITime(d && d.fetched_at);
    renderExpiry(d);
    if (force) await loadOverview(true);
  } catch (e) {
    // textContent 赋值不能再 esc：那样会把 &lt;html&gt; 原样显示出来（双重转义）。
    $('expNote').textContent = '查询失败：' + shortErr(e.message);
  } finally {
    expFetching = false;
  }
}

if ($('btnExp')) $('btnExp').onclick = () => loadExpiry(true);

// 「刷新」始终异步串行刷上游明细（显式 force，不依赖事件对象真值）
if ($('btnPk')) $('btnPk').onclick = () => { loadPackages(true); loadCreditTrend(); };

/* ══ 账号备注（只写本机 localStorage；账号池 / 用量两个视图共用同一份映射）══════
   键取 uid 前 8 位——与 renderUsageDim 账号维度的 key 和积分扣除表的 uid 前缀同源，
   三个表格因此都能直接 join。展示层只替换文本并挂 .rm-ghost 虚体，账号标识本身
   仍由服务端下发，不写回后端；备注是纯展示层信息，不参与选号 / 计费 / 鉴权。 */
function remarksAll() {
  if (remarksCache) return remarksCache;
  try { remarksCache = JSON.parse(localStorage.getItem(LS_REMARKS)) || {}; }
  catch (e) { remarksCache = {}; }
  return remarksCache;
}
function remarkKey(uid) { return String(uid == null ? '' : uid).slice(0, 8); }
function remarkOf(uid) {
  const k = remarkKey(uid);
  return k ? String(remarksAll()[k] || '') : '';
}
/* nameHtml 必须是已转义的 HTML；有备注时返回「备注 + 原标识（浅色虚体）」 */
function remarkName(uid, nameHtml) {
  const r = remarkOf(uid);
  return r ? esc(r) + '<span class="rm-ghost">' + nameHtml + '</span>' : nameHtml;
}
function storeRemarks(map) {
  remarksCache = map;
  try { localStorage.setItem(LS_REMARKS, JSON.stringify(map)); } catch (e) {}
}

/* 编辑器的行来自 overview 缓存（账号池加载过就有），另外补上「已有备注但当前列表里
   没有」的键，避免账号被移除后备注看起来凭空消失。 */
function remarkFormRows() {
  const rows = ((overviewData && overviewData.accounts) || [])
    .map(s => ({ uid: remarkKey(s.uid), who: s.nickname || remarkKey(s.uid), realm: s.realm }))
    .filter(r => r.uid);
  for (const k of Object.keys(remarksAll())) {
    if (!rows.some(r => r.uid === k)) rows.push({ uid: k, who: k, realm: '' });
  }
  return rows;
}
function renderRemarkBody() {
  const box = $('remarkBody');
  if (!box) return;
  const rows = remarkFormRows();
  box.innerHTML = rows.length
    ? rows.map(r => '<div class="rm-row" data-who="' + esc((r.who + ' ' + r.uid).toLowerCase()) + '"><span class="rm-who" title="' + esc(r.who) + '">' + realmTag(r.realm, 'lead') + esc(r.who) + '</span>' +
        '<input type="text" data-uid="' + esc(r.uid) + '" value="' + esc(remarksAll()[r.uid] || '') + '" placeholder="备注（留空即清除）" maxlength="24"></div>').join('')
    : '<div class="empty">暂无账号：先在「账号池」加载一次账号列表。</div>';
  filterRemarkRows();
}
function filterRemarkRows() {
  const box = $('remarkBody');
  if (!box) return;
  const q = (($('rmQ') && $('rmQ').value) || '').trim().toLowerCase();
  const onlySet = !!($('rmOnlySet') && $('rmOnlySet').checked);
  box.querySelectorAll('.rm-row').forEach(row => {
    const inp = row.querySelector('input[data-uid]');
    const val = inp ? inp.value.trim().toLowerCase() : '';
    const who = row.dataset.who || '';
    const hitQ = !q || who.includes(q) || val.includes(q);
    const hitSet = !onlySet || val !== '';
    row.hidden = !(hitQ && hitSet);
  });
}
if ($('rmQ')) $('rmQ').addEventListener('input', filterRemarkRows);
if ($('rmOnlySet')) $('rmOnlySet').addEventListener('change', filterRemarkRows);
function openRemarks() {
  if ($('rmQ')) $('rmQ').value = '';
  if ($('rmOnlySet')) $('rmOnlySet').checked = false;
  renderRemarkBody();
  if ($('remarkVeil')) openVeil('remarkVeil');
}
function closeRemarks() { if ($('remarkVeil')) closeVeil('remarkVeil'); }
function saveRemarkForm() {
  const map = {};
  document.querySelectorAll('#remarkBody input[data-uid]').forEach(inp => {
    const v = inp.value.trim();
    if (v) map[inp.getAttribute('data-uid')] = v;
  });
  storeRemarks(map);
  closeRemarks();
  // 备注只影响本机展示：直接用已有数据本地重渲染，不发多余请求。
  if (typeof renderAccounts === 'function' && acctLastList && acctLastList.length) {
    renderAccounts(acctLastList);
    syncAcctRealmTabs(acctLastList);
  }
  if (view === 'usage' && usageData) renderUsage(usageData);
  if (view === 'packages' && typeof lastPackages !== 'undefined' && lastPackages) renderPackages(lastPackages, typeof lastDetailLimit === 'number' ? lastDetailLimit : PK_DEFAULT_DETAIL_LIMIT);
  toast('备注已保存（仅本机浏览器）');
}
if ($('btnRemarks')) $('btnRemarks').onclick = openRemarks;
if ($('btnRemarkClose')) $('btnRemarkClose').onclick = closeRemarks;
if ($('btnRemarkClear')) $('btnRemarkClear').onclick = async () => {
  const n = Object.keys(remarksAll()).length;
  if (!n) { toast('没有可清空的备注'); return; }
  if (!(await askConfirm({
    title: '清空全部备注', confirmText: '清空', danger: true,
    body: '将清空本机 ' + n + ' 条备注（仅影响当前浏览器），不可恢复。'
  }))) return;
  storeRemarks({}); renderRemarkBody(); toast('已清空本机备注');
};
if ($('btnRemarkSave')) $('btnRemarkSave').onclick = saveRemarkForm;

/* ══ 首页「积分到期提醒」折叠（选择记在本机；没有选择时默认折叠）════════════
   issue #137 的教训是「入口藏在自己的隐藏卡片里」——所以卡片头、摘要、展开按钮、
   刷新明细始终可见。默认折叠把首屏让给账号表；用户手动展开后按本机选择保持。 */
const EXP_AUTO_FOLD_OVER = 8;
function expFolded() {
  // 本机没有显式选择时默认折叠；用户点过展开/收起后按 localStorage 记忆。
  let pref = '';
  try {
    const v = localStorage.getItem('wb2api.expfold.v1');
    pref = v === '1' ? 'fold' : (v === '0' ? 'open' : '');
  } catch (e) { /* localStorage 不可用时仍默认折叠 */ }
  if (pref) return pref === 'fold';
  return true;
}
function expSummaryText() {
  const list = (overviewData && overviewData.accounts) || [];
  if (!list.length) return '暂无账号';
  const today = new Date(); today.setHours(0, 0, 0, 0);
  let earliest = null, week = 0;
  const urgentUids = new Set();
  const consider = (dateStr, remain, uid) => {
    if (!dateStr || !(Number(remain) > 0)) return;
    const dt = new Date(dateStr.length === 10 ? dateStr + 'T00:00:00' : dateStr);
    if (isNaN(dt.getTime())) return;
    const days = Math.max(0, Math.round((dt.getTime() - today.getTime()) / 86400000));
    if (days <= 7) week += Number(remain);
    if (days <= 3) urgentUids.add(String(uid || ''));
    if (!earliest || dt < earliest.dt) earliest = { dt, days, remain: Number(remain) };
  };
  for (const a of list) {
    const buckets = Array.isArray(a.credits_expiry_buckets) ? a.credits_expiry_buckets : [];
    if (buckets.length) buckets.forEach(b => consider(b.date, b.remain, a.uid));
    else consider(a.credits_earliest_expiry, a.credits_earliest_remaining, a.uid);
  }
  const urgent = urgentUids.size;
  if (!earliest) return list.length + ' 个账号 · 暂无近期到期';
  const p2 = n => String(n).padStart(2, '0');
  const when = earliest.dt.getFullYear() + '-' + p2(earliest.dt.getMonth() + 1) + '-' + p2(earliest.dt.getDate());
  const dayWord = earliest.days === 0 ? '今天' : earliest.days + ' 天后';
  return '最近到期 ' + when + '（' + dayWord + '）' +
    (week > 0 ? ' · 7 天内合计 ' + fmtTok(week) + ' 积分' : '') +
    ' · ' + list.length + ' 个账号' + (urgent ? ' · ' + urgent + ' 个 3 天内到期' : '');
}
function applyExpFold() {
  const pad = $('expPad'), btn = $('btnExpFold'), note = $('expNote');
  if (!pad || !btn) return;
  const folded = expFolded();
  // 折叠时把摘要放进卡片头的 note；展开时恢复渲染函数写入的新鲜度原文。
  if (note && note.dataset) {
    if (folded) {
      if (!note.dataset.full) note.dataset.full = note.textContent || '';
      note.textContent = expSummaryText();
    } else if (note.dataset.full) {
      note.textContent = note.dataset.full;
      delete note.dataset.full;
    }
  }
  pad.hidden = folded;
  btn.textContent = folded ? '展开' : '收起明细';
  if (typeof btn.setAttribute === 'function') btn.setAttribute('aria-expanded', folded ? 'false' : 'true');
  if (!folded && typeof expFlushDeferred === 'function') expFlushDeferred();
}
if ($('btnExpFold')) {
  $('btnExpFold').onclick = () => {
    try { localStorage.setItem(LS_EXP_FOLD, expFolded() ? '0' : '1'); } catch (e) {}
    applyExpFold();
  };
}
applyExpFold();

/* ══ 通道健康（反代劣化）看板 ═══════════════════════════════════════════
   看的是「上游怎么对待我们」+「我们为了让请求过通道改了多少东西」。

   两条曲线分工：
     - 拦截事件：channel_refused / 限流 / 流中断 / 其他，按请求计（可切每千请求）；
     - 出站改写：role_normalized / sanitize，按消息条数计，独立 y 轴。
   11-128 被 system→user 搬移救回后终态是 200，用终态成功率永远看不出劣化；
   这里用网关决策点上的事件计数（channel_health 的 events 段）。

   口径与容错：
     - x 轴用窗口边界定域（不是数据首末点），停机断档不会被画成连续曲线；
     - 窗口起点到 events.since 之间画覆盖带，明确「这段时间没有事件数据」；
     - 桶时间按服务端时区（API 的 tz）解析，标签按浏览器本地时区显示；
     - 每桶一个透明命中区，tooltip 汇总全部系列 + 请求/失败 + 改写量。 */

let channelData = null;
let chUpTab = null; // null = 按数据默认（有不一致时打开「请求 → 实际」）
let chMeasure = 'intercept';       // intercept | rewrite
let chMode = 'abs';                // abs | per1k（仅拦截视图）
let chSortKey = '';                // '' = 注册表顺序
let chSortDir = 1;
let chAutoSec = 60;
let chTimer = null;

try {
  chMeasure = localStorage.getItem('wb2api.ch.measure') || 'intercept';
  chMode = localStorage.getItem('wb2api.ch.mode') || 'abs';
  chAutoSec = Number(localStorage.getItem('wb2api.ch.auto') || 60);
} catch (e) { /* 隐私模式：用默认值 */ }
if (chMeasure !== 'intercept' && chMeasure !== 'rewrite') chMeasure = 'intercept';
if (chMode !== 'abs' && chMode !== 'per1k') chMode = 'abs';
if ([0, 30, 60, 300].indexOf(chAutoSec) < 0) chAutoSec = 60;

/* CH_GROUP_COLOR 进图组配色（颜色是展示层，留在前端；后端只下发 key/label）。
   v5：原先「流中断·超时」用 --chart-2（青绿），跟全站 --ok「正常/成功」撞语义——
   同一页里绿色一会儿代表流中断一会儿代表成功。现在故障类统一走红/琥珀/暖橙，
   绿色只留给"正常"；限流沿用 --chart-4（紫），它是中性色，不跟任何好坏语义冲突。 */
const CH_GROUP_COLOR = {
  refusal: 'var(--bad)',        // 通道拒绝：红
  throttle: 'var(--chart-4)',   // 限流 / 容量：紫（中性）
  stream: 'var(--chart-10)',    // 流中断·超时：暖橙（原来是绿色）
  other: 'var(--ink-3)',        // 其他：中性灰
};
function chGroupColor(key) { return CH_GROUP_COLOR[key] || 'var(--ink-3)'; }

/* chGroupCount 取某个桶里某组的数量；groups 由后端算好（other 已倒推并 clamp）。 */
function chGroupCount(pt, key) {
  return Number(((pt && pt.groups) || {})[key] || 0);
}

/* chChartTotal 桶内「进图事件数」合计（不含出站改写）。 */
function chChartTotal(pt) {
  const g = (pt && pt.groups) || {};
  let n = 0;
  for (const k in g) n += Number(g[k] || 0);
  return n;
}

function chNum(v) {
  const n = Number(v || 0);
  return n > 0 ? fmtTok(n) : '0';
}

function chPct(part, total) {
  const t = Number(total || 0);
  if (!t) return '—';
  return (Number(part || 0) / t * 100).toFixed(1) + '%';
}

/* chNarrow 窄屏判定：440 宽 viewBox + 更少刻度（与手机/平板断点同口径）。 */
function chNarrow() {
  return typeof matchMedia === 'function' && matchMedia('(max-width: 1000px)').matches;
}

/* chTZOffsetMin 把 "+08:00"/"-05:00" 解析成分钟；非法返回 null。 */
function chTZOffsetMin(tz) {
  const m = /^([+-])(\d{2}):(\d{2})$/.exec(String(tz || ''));
  if (!m) return null;
  return (m[1] === '-' ? -1 : 1) * (Number(m[2]) * 60 + Number(m[3]));
}

function chLocalOffsetMin() { return -new Date().getTimezoneOffset(); }

/* chPointTime 把桶键按**服务端时区**解析成绝对毫秒。
   桶键是服务端本地时间（不带偏移），直接 new Date 会按浏览器时区解释；
   生产宿主是 UTC、浏览器是 UTC+8 时会整体差 8 小时。tz 缺失/非法时回落旧行为。 */
function chPointTime(p, tz) {
  const off = String(tz || '');
  const s = p.t.length === 13 ? p.t + ':00:00' + off : p.t + 'T00:00:00' + off;
  const ms = Date.parse(s);
  if (Number.isFinite(ms)) return ms;
  return parsePointTime(p);
}

/* chBucketTitle 桶的完整时间（日桶按服务端日历日标注）。 */
function chBucketTitle(p, tz) {
  const server = chTZOffsetMin(tz);
  if (p.scope === 'day') {
    return p.t + (server !== null && server !== chLocalOffsetMin() ? '（服务端日）' : '');
  }
  const d = new Date(chPointTime(p, tz));
  return fmtLocalDateTime(d.getTime());
}

/* chAxisLabel x 轴刻度：日桶按**服务端日历日**（MM-DD），小时桶按浏览器本地时区
   （MM-DD HH:00）。日桶是一个服务端日历日，用浏览器时区取日期会在 UTC-5 之类
   的时区把「11-21 日桶」标成 11-20，和 tooltip/柱子的语义对不上。 */
function chAxisLabel(ms, bucket, tz) {
  const d = new Date(ms);
  const p = n => String(n).padStart(2, '0');
  if (bucket === 'day') {
    const off = chTZOffsetMin(tz);
    if (off !== null) {
      const sd = new Date(ms + off * 60000);
      return p(sd.getUTCMonth() + 1) + '-' + p(sd.getUTCDate());
    }
    return p(d.getMonth() + 1) + '-' + p(d.getDate());
  }
  return p(d.getMonth() + 1) + '-' + p(d.getDate()) + ' ' + p(d.getHours()) + ':00';
}

/* chNiceMax 把最大值抬到 1/2/5×10^n 的「好看刻度」，避免 6→0,2,3,5,6 这种重复刻度。
   4 格网格：小整数向上取到 4 的倍数，保证每格都是整数（0/2/4/6/8 而不是 0/3/5/8）。 */
function chNiceMax(max) {
  const m = Math.max(1, Math.ceil(Number(max) || 1));
  if (m <= 40) return Math.ceil(m / 4) * 4;
  if (m <= 100) return Math.ceil(m / 20) * 20;
  const pow = Math.pow(10, Math.floor(Math.log10(m)));
  for (const k of [1, 2, 5, 10]) {
    if (m <= k * pow) return k * pow;
  }
  return 10 * pow;
}

/* chNiceMax1k 每千请求的 y 上限：值可能 <1（低拦截率），按 1/2/5×10^n 取小数刻度。 */
function chNiceMax1k(max) {
  const m = Math.max(0.1, Number(max) || 0);
  const pow = Math.pow(10, Math.floor(Math.log10(m)));
  for (const k of [1, 2, 5, 10]) {
    if (m <= k * pow) return k * pow;
  }
  return 10 * pow;
}

/* chNicePct 失败率 y 轴上限：2/5/10/20/25/30/40/50/100，超出按 100 的倍数抬。 */
function chNicePct(max) {
  const m = Math.max(0.1, Number(max) || 0);
  for (const k of [2, 5, 10, 20, 25, 30, 40, 50, 100]) {
    if (m <= k) return k;
  }
  return Math.ceil(m / 100) * 100;
}

/* chTickText 趋势图 y 轴刻度文案：拦截视图按次数/千分比，改写视图按条数。 */
function chTickText(v, per1k) {
  if (per1k) {
    if (v >= 10) return String(Math.round(v));
    if (v >= 1) return v.toFixed(1);
    return v.toFixed(2);
  }
  return fmtTok(Math.round(v));
}

/* chSegments 把折线按断档切段：相邻点间隔 > 1.8 个桶就断开，不连成假曲线。 */
function chSegments(pts, valueOf, bucket) {
  const step = bucket === 'day' ? 24 * 3600 * 1000 : 3600 * 1000;
  const segs = [];
  let cur = [];
  for (const pt of pts) {
    const v = valueOf(pt);
    if (v === null || v === undefined) {
      if (cur.length) segs.push(cur);
      cur = [];
      continue;
    }
    if (cur.length && pt.t - cur[cur.length - 1].t > step * 1.8) {
      segs.push(cur);
      cur = [];
    }
    cur.push({ t: pt.t, v: v });
  }
  if (cur.length) segs.push(cur);
  return segs;
}

/* chReqMap 把 usage 的请求序列按桶键索引，供每千请求/失败率 join。 */
function chReqMap(d) {
  const m = new Map();
  for (const p of (d && d.requests) || []) m.set(p.t, p);
  return m;
}

/* chWinLabel 窗口粒度标签。 */
function chWinLabel(d) {
  return (d && d.bucket === 'day') ? '按日' : '按小时';
}

/* chCoverText 覆盖条：窗口 + 三源起点 + 服务端分桶时区提示。 */
function chCoverText(d) {
  const s = (d && d.sources) || {};
  const parts = [];
  const wf = parseAPITime(d && d.window_from), wt = parseAPITime(d && d.window_to);
  if (wf && wt) parts.push('窗口 ' + fmtLocalDateTime(wf) + ' → ' + fmtLocalDateTime(wt) + ' · ' + chWinLabel(d));
  const ev = s.events || {};
  parts.push('事件 ' + (ev.since ? '自 ' + fmtStampShort(parseAPITime(ev.since)) : '无数据'));
  const us = s.usage || {};
  parts.push('用量 ' + (us.since ? '自 ' + fmtStampShort(parseAPITime(us.since)) : '未启用'));
  const ar = s.archive || {};
  parts.push('归档 ' + (ar.since ? '自 ' + fmtStampShort(parseAPITime(ar.since)) : '未启用'));
  let out = parts.map(esc).join('<span class="ch-sep">·</span>');
  const server = chTZOffsetMin(d && d.tz);
  if (server !== null && server !== chLocalOffsetMin()) {
    const sign = server < 0 ? '-' : '+';
    const abs = Math.abs(server);
    out += '<span class="ch-sep">·</span>服务端分桶 UTC' + sign + String(Math.floor(abs / 60)).padStart(2, '0') + ':' + String(abs % 60).padStart(2, '0');
  }
  return out;
}

/* chStateChips 状态条：一个语义徽标 + 4 个带解释的事实。
   st 为 null = handler 未接线，显示「状态不可用」而不是编造「从未触发」。 */
function chStateChips(st, fallbacks) {
  if (!st) {
    return '<span class="gstat mute"><i></i>状态不可用</span>' +
      '<span class="ch-fact">看板状态源未接线</span>';
  }
  const MODE = { custom: '替换（custom）', append: '追加（append）', passthrough: '透传（passthrough）' };
  let out = '';
  if (st.active) {
    const until = parseAPITime(st.until);
    out += '<span class="gstat warn"><i></i>提示词降级中' + (until ? ' · 至 ' + esc(fmtStampShort(until)) : '') + '</span>';
  } else {
    out += '<span class="gstat ok"><i></i>通道正常</span>';
  }
  out += '<span class="ch-fact">提示词 <b>' + esc(MODE[st.mode] || st.mode || '—') + '</b></span>';
  const last = parseAPITime(st.degrade_last_at);
  out += '<span class="ch-fact">上次降级 <b>' +
    (last ? esc(fmtStampShort(last)) + ' · ' + esc(ago(st.degrade_last_at)) : '从未') + '</b></span>';
  const learnedNow = Number(st.learned_now || 0);
  const learnedTotal = Number(st.learned_total || 0);
  const fb = Number(fallbacks || 0);
  out += '<span class="ch-fact" title="本进程生效条数（重启清零）；历史累计 ' + fmtTok(learnedTotal) +
    ' 次">已学习指纹 <b>' + fmtTok(learnedNow) + ' 条</b>' +
    (learnedTotal > learnedNow ? ' · 历史 ' + fmtTok(learnedTotal) : '') + '</span>';
  out += '<span class="ch-fact">跨域回退 <b>' + fmtTok(fb) + ' 次</b></span>';
  return out;
}

/* chThrottleBreakdown 限流·容量卡片的细分文案（只列非零项）。 */
function chThrottleBreakdown(kinds) {
  const names = {
    soft_rate: '软限流', hard_credit: '余额', model_busy: '模型忙',
    upstream_busy: '渠道满载', waf_block: 'WAF', model_blocked: '模型不可用',
  };
  const parts = [];
  for (const k in names) {
    const n = Number((kinds || {})[k] || 0);
    if (n > 0) parts.push(names[k] + ' ' + fmtTok(n));
  }
  return parts.length ? parts.join(' · ') : '本窗口无';
}

/* renderChannelKpis 6 张 KPI 卡：单位/口径/数据源覆盖都写在副标题里。 */
function renderChannelKpis(d) {
  const t = d.totals || {};
  const kinds = t.kinds || {};
  const groups = t.groups || {};
  const reqs = Number(t.requests || 0);
  const errs = Number(t.errors || 0);
  const refused = Number(kinds.channel_refused || 0);
  const moved = Number(kinds.sys_as_user || 0);
  const rewrites = Number(kinds.role_normalized || 0) + Number(kinds.sanitize || 0);
  const throttled = Number(groups.throttle || 0);
  const per1k = reqs > 0 ? refused / reqs * 1000 : 0;
  const rate = Number(t.failure_rate || 0);
  const rateCls = !reqs ? 'c-mute' : rate >= 10 ? 'c-bad' : rate >= 2 ? 'c-warn' : 'c-ok';
  const ev = (d.sources || {}).events || {};
  const evCover = ev.since ? '事件自 ' + fmtStampShort(parseAPITime(ev.since)) + ' 起' : '事件无数据';
  let out = '';
  out += usKpi(chNum(reqs), '请求（尝试）', 'c-accent', fmtTok(errs) + ' 次失败 · 用量账本 · ' + chWinLabel(d));
  out += usKpi(rate.toFixed(1) + '%', '失败率', rateCls, '终态失败 / 全部尝试');
  out += usKpi(chNum(refused), '通道拦截（11-128）', refused > 0 ? 'c-warn' : 'c-ok',
    '每千请求 ' + per1k.toFixed(2) + ' · ' + evCover);
  out += usKpi(chNum(moved), 'system→user 搬移', moved > 0 ? 'c-warn' : 'c-ok', '每次拦截都会尝试一次');
  out += usKpi(chNum(rewrites), '出站改写', rewrites > 0 ? 'c-accent' : 'c-mute', '按消息条数计，不是请求');
  out += usKpi(chNum(throttled), '限流·容量', throttled > 0 ? 'c-warn' : 'c-ok', chThrottleBreakdown(kinds));
  $('dgStats').innerHTML = out;
}

/* chTrendSeries 当前度量的系列定义。 */
function chTrendSeries(d) {
  if (chMeasure === 'rewrite') {
    return [
      { key: 'role_normalized', label: '归一（developer→system）', color: 'var(--chart-2)' },
      { key: 'sanitize', label: '指纹清洗', color: 'var(--chart-3)' },
    ];
  }
  return ((d && d.groups) || []).map(g => ({ key: g.key, label: g.label, color: chGroupColor(g.key) }));
}

/* chTrendValue 某个桶某个系列的值；每千请求模式下无请求的桶返回 null（留空）。 */
function chTrendValue(pt, s, reqs) {
  if (chMeasure === 'rewrite') {
    return Number(((pt.pt.kinds || {})[s.key]) || 0);
  }
  const v = chGroupCount(pt.pt, s.key);
  if (chMode === 'per1k') {
    const r = reqs.get(pt.raw);
    const n = r ? Number(r.req || 0) : 0;
    // 分母太小时 1 个事件就能放大成 500‰（2 请求 1 拦截），失去可比性：
    // 桶内请求数 <10 不画，宁可留空也不画假峰值。
    if (n < 10) return null;
    return v / n * 1000;
  }
  return v;
}

/* chTipForBucket 每桶 tooltip：时间 + 各系列 + 请求/失败 + 改写另计。 */
function chTipForBucket(pt, d, series, reqs) {
  const lines = [chBucketTitle({ t: pt.raw, scope: pt.scope }, d.tz)];
  if (chMeasure === 'rewrite') {
    for (const s of series) lines.push(s.label + ' ' + fmtTok(Number(((pt.pt.kinds || {})[s.key]) || 0)) + ' 条');
  } else {
    const parts = [];
    for (const s of series) {
      const v = chGroupCount(pt.pt, s.key);
      if (v > 0) parts.push(s.label + ' ' + fmtTok(v));
    }
    lines.push('拦截：' + (parts.length ? parts.join(' · ') : '0'));
    const r = reqs.get(pt.raw);
    if (chMode === 'per1k' && r && Number(r.req || 0) > 0) {
      lines.push('每千请求：' + (chChartTotal(pt.pt) / Number(r.req) * 1000).toFixed(2) + '‰');
    }
  }
  const r = reqs.get(pt.raw);
  if (r) {
    const n = Number(r.req || 0), e = Number(r.err || 0);
    lines.push('请求 ' + fmtTok(n) + ' · 失败 ' + fmtTok(e) + '（' + (n ? (e / n * 100).toFixed(1) : '0.0') + '%）');
  }
  const rw = Number((pt.pt.kinds || {}).role_normalized || 0) + Number((pt.pt.kinds || {}).sanitize || 0);
  if (chMeasure !== 'rewrite' && rw > 0) lines.push('另：出站改写 ' + fmtTok(rw) + ' 条');
  return lines.join('\n');
}

/* renderChannelTrend 主图：拦截事件（堆叠柱 / 每千请求）或出站改写（双折线）。
   x 轴用窗口边界定域；窗口起点到 events.since 之间画覆盖带。 */
function renderChannelTrend(d) {
  const host = $('dgTrendChart');
  if (!host) return;
  const tz = d.tz || '';
  const pts = [];
  for (const p of d.events || []) {
    const t = chPointTime(p, tz);
    if (t === null) continue;
    pts.push({ t: t, raw: p.t, scope: p.scope, pt: p });
  }
  const series = chTrendSeries(d);
  const reqs = chReqMap(d);
  $('dgTrendLegend').innerHTML = series.map(s =>
    '<span class="legend"><i class="sw" style="background:' + s.color + '"></i>' + esc(s.label) + '</span>').join('');
  const modeBox = $('dgMode');
  if (modeBox) modeBox.hidden = chMeasure !== 'intercept';

  if (!pts.length) {
    host.innerHTML = '<div class="us-empty">该窗口内没有事件数据。事件计数器启用后才会产生数据。</div>';
    $('dgTrendNote').textContent = '—';
    return;
  }

  // x 域：优先窗口边界；窗口缺失/非法时回落数据首末点。
  let t0 = parseAPITime(d.window_from), t1 = parseAPITime(d.window_to);
  if (!t0 || !t1 || t1 <= t0) {
    t0 = pts[0].t;
    t1 = pts[pts.length - 1].t;
  }
  if (t1 <= t0) t1 = t0 + 1;

  // y 轴上限：堆叠柱按桶内合计（每千请求也是各系列之和），折线按单系列峰值。
  let max = 0;
  for (const pt of pts) {
    if (chMeasure === 'rewrite') {
      for (const s of series) max = Math.max(max, chTrendValue(pt, s, reqs) || 0);
    } else if (chMode === 'abs') {
      max = Math.max(max, chChartTotal(pt.pt));
    } else {
      let sum = 0;
      for (const s of series) {
        const v = chTrendValue(pt, s, reqs);
        if (v !== null) sum += v;
      }
      max = Math.max(max, sum);
    }
  }
  const nice = chMeasure === 'intercept' && chMode === 'per1k' ? chNiceMax1k(max) : chNiceMax(max);

  const W = typeof chartWidth === 'function'
    ? chartWidth(host, 1200, 320, 1400)
    : (typeof chNarrow === 'function' && chNarrow() ? 440 : 1200);
  const narrow = W < 700;
  const H = narrow ? 220 : 260;
  const PL = narrow ? 46 : 56, PR = 16, PT = 16, PB = 30;
  const iw = W - PL - PR, ih = H - PT - PB, yBase = PT + ih;
  const xOf = t => PL + (t - t0) / (t1 - t0) * iw;
  const yOf = v => PT + ih - ih * (v / nice);

  let out = '<svg viewBox="0 0 ' + W + ' ' + H + '" role="img" aria-label="' +
    (chMeasure === 'rewrite' ? '出站改写趋势' : '拦截事件趋势') + '" preserveAspectRatio="xMidYMid meet">';

  // 覆盖带：窗口起点 → 事件数据起点，说明这段空白不是「一切正常」。
  const since = parseAPITime(((d.sources || {}).events || {}).since);
  if (since && since > t0 && since < t1) {
    const x = xOf(since);
    if (x > PL + 2) {
      out += '<rect class="chgap" x="' + PL.toFixed(2) + '" y="' + PT.toFixed(2) + '" width="' + (x - PL).toFixed(2) + '" height="' + ih.toFixed(2) + '"/>';
      out += '<line class="chmark" x1="' + x.toFixed(2) + '" y1="' + PT.toFixed(2) + '" x2="' + x.toFixed(2) + '" y2="' + yBase.toFixed(2) + '"/>';
      // 数据起点贴近右边缘时标签放线的左侧，否则会被 viewBox 裁掉。
      const labelLeft = x > W - PR - 70;
      out += '<text class="tk" x="' + (labelLeft ? x - 4 : x + 4).toFixed(2) + '" y="' + (PT + 12).toFixed(2) +
        '"' + (labelLeft ? ' text-anchor="end"' : '') + '>数据起点</text>';
    }
  }

  // y 网格 + 刻度（4 格）
  for (let i = 0; i <= 4; i++) {
    const y = PT + ih - ih * i / 4;
    out += '<line class="gl" x1="' + PL + '" y1="' + y.toFixed(2) + '" x2="' + (W - PR) + '" y2="' + y.toFixed(2) + '"/>';
    out += '<text class="tk" x="' + (PL - 6) + '" y="' + (y + 4).toFixed(2) + '" text-anchor="end">' +
      chTickText(nice * i / 4, chMode === 'per1k' && chMeasure === 'intercept') + '</text>';
  }

  // x 刻度：窄屏 3 个（标签是「MM-DD HH:00」，4 个就会互相压字）。
  const ticks = W < 420 ? 2 : (narrow ? 3 : 6);
  for (let k = 0; k < ticks; k++) {
    const target = t0 + (t1 - t0) * (ticks === 1 ? 0.5 : k / (ticks - 1));
    const x = Math.min(W - PR, Math.max(PL, xOf(target)));
    const anchor = k === 0 ? 'start' : (k === ticks - 1 ? 'end' : 'middle');
    out += '<text class="tk" x="' + x.toFixed(2) + '" y="' + (yBase + 16).toFixed(2) + '" text-anchor="' + anchor + '">' +
      esc(chAxisLabel(target, d.bucket, tz)) + '</text>';
  }

  if (chMeasure === 'rewrite') {
    // 双折线：断档分段（相邻点 > 1.8 个桶断开）。
    for (const s of series) {
      const segs = chSegments(pts, pt => chTrendValue(pt, s, reqs), d.bucket);
      for (const seg of segs) {
        if (seg.length === 1) {
          out += '<circle cx="' + xOf(seg[0].t).toFixed(2) + '" cy="' + yOf(seg[0].v).toFixed(2) + '" r="2.5" fill="' + s.color + '"/>';
        } else {
          out += '<polyline fill="none" stroke="' + s.color + '" stroke-width="1.8" stroke-linejoin="round" points="' +
            seg.map(p => xOf(p.t).toFixed(2) + ',' + yOf(p.v).toFixed(2)).join(' ') + '"/>';
        }
      }
    }
  } else {
    // 堆叠柱：桶宽按最小桶间距算，clamp 到绘图区。
    let minGap = Infinity;
    for (let i = 1; i < pts.length; i++) minGap = Math.min(minGap, pts[i].t - pts[i - 1].t);
    const bucketSpan = d.bucket === 'day' ? 24 * 3600 * 1000 : 3600 * 1000;
    if (!isFinite(minGap) || minGap <= 0) minGap = bucketSpan;
    const bw = Math.max(2, Math.min(30, iw * (minGap / (t1 - t0)) * 0.72));
    for (const pt of pts) {
      const x = Math.min(W - PR - bw, Math.max(PL, xOf(pt.t) - bw / 2));
      let acc = 0;
      for (const s of series) {
        const v = chTrendValue(pt, s, reqs);
        if (v === null || v <= 0) continue;
        const h = ih * (v / nice);
        const y = yBase - ih * ((acc + v) / nice);
        out += '<rect class="dbar" x="' + x.toFixed(2) + '" y="' + y.toFixed(2) + '" width="' + bw.toFixed(2) +
          '" height="' + Math.max(0.6, h).toFixed(2) + '" fill="' + s.color + '"/>';
        acc += v;
      }
    }
  }

  // 每桶命中区：透明整列，tooltip 汇总全部系列（比挂每段柱子看得全）。
  let step = pts.length > 1 ? Math.min((t1 - t0) / pts.length, pts[1].t - pts[0].t) : (t1 - t0);
  if (!Number.isFinite(step) || step <= 0) step = d.bucket === 'day' ? 24 * 3600 * 1000 : 3600 * 1000;
  const stepPx = (step / Math.max(1, t1 - t0)) * iw;
  const hitW = Math.max(4, Math.min(iw, stepPx * 0.9));
  for (const pt of pts) {
    const x = Math.max(PL, Math.min(W - PR - hitW, xOf(pt.t) - hitW / 2));
    out += '<rect class="chhit" x="' + x.toFixed(2) + '" y="' + PT.toFixed(2) + '" width="' + hitW.toFixed(2) +
      '" height="' + ih.toFixed(2) + '" data-tip="' + esc(chTipForBucket(pt, d, series, reqs)) + '"/>';
  }
  out += '</svg>';
  host.innerHTML = out;

  // 图注：合计/峰值 + 桶数 + 口径
  let note;
  if (chMeasure === 'rewrite') {
    let sum = 0;
    for (const pt of pts) for (const s of series) sum += Number(((pt.pt.kinds || {})[s.key]) || 0);
    note = '合计 ' + fmtTok(sum) + ' 条 · ' + pts.length + ' 个桶 · ' + chWinLabel(d);
  } else if (chMode === 'per1k') {
    let peak = 0;
    for (const pt of pts) {
      let sum = 0;
      for (const s of series) {
        const v = chTrendValue(pt, s, reqs);
        if (v !== null) sum += v;
      }
      if (sum > peak) peak = sum;
    }
    const peakText = peak >= 10 ? peak.toFixed(0) : peak >= 1 ? peak.toFixed(1) : peak.toFixed(2);
    note = '峰值 ' + peakText + '‰ · ' + pts.length + ' 个桶 · 每千请求（桶内 <10 请求不计）';
  } else {
    let sum = 0;
    for (const pt of pts) sum += chChartTotal(pt.pt);
    note = '合计 ' + fmtTok(sum) + ' 次 · ' + pts.length + ' 个桶 · ' + chWinLabel(d);
  }
  $('dgTrendNote').textContent = note;
}

/* renderChannelRateChart 失败率折线：与主图同粒度/同 x 域；无请求的桶不画点，
   断档分段（不把停机连成一段连续曲线）；均值参考线 + 均值/峰值/当前。 */
function renderChannelRateChart(d) {
  const host = $('dgRateChart');
  if (!host) return;
  const tz = d.tz || '';
  const pts = [];
  for (const p of d.requests || []) {
    const n = Number(p.req || 0);
    if (n <= 0) continue;
    const t = chPointTime({ t: p.t, scope: p.scope }, tz);
    if (t === null) continue;
    pts.push({ t: t, raw: p.t, scope: p.scope, req: n, err: Number(p.err || 0), rate: Number(p.err || 0) / n * 100 });
  }
  $('dgRateLegend').innerHTML = '<span class="legend"><i class="sw" style="background:var(--accent)"></i>失败率</span>';
  if (!pts.length) {
    host.innerHTML = '<div class="us-empty">该窗口内没有请求数据（用量账本未启用或窗口内无请求）。</div>';
    $('dgRateNote').textContent = '—';
    return;
  }
  let t0 = parseAPITime(d.window_from), t1 = parseAPITime(d.window_to);
  if (!t0 || !t1 || t1 <= t0) {
    t0 = pts[0].t;
    t1 = pts[pts.length - 1].t;
  }
  if (t1 <= t0) t1 = t0 + 1;
  const totalReq = pts.reduce((s, p) => s + p.req, 0);
  const avg = totalReq ? pts.reduce((s, p) => s + p.req * p.rate, 0) / totalReq : 0;
  const peak = pts.reduce((a, b) => (b.rate > a.rate ? b : a), pts[0]);
  const nice = chNicePct(Math.max(2, peak.rate * 1.15));

  const W = typeof chartWidth === 'function'
    ? chartWidth(host, 1200, 320, 1400)
    : (typeof chNarrow === 'function' && chNarrow() ? 440 : 1200);
  const narrow = W < 700;
  const H = narrow ? 170 : 220;
  const PL = narrow ? 46 : 56, PR = 16, PT = 14, PB = 26;
  const iw = W - PL - PR, ih = H - PT - PB, yBase = PT + ih;
  const xOf = t => PL + (t - t0) / (t1 - t0) * iw;
  const yOf = v => PT + ih - ih * (v / nice);

  let out = '<svg viewBox="0 0 ' + W + ' ' + H + '" role="img" aria-label="失败率趋势" preserveAspectRatio="xMidYMid meet">';
  for (let i = 0; i <= 4; i++) {
    const y = PT + ih - ih * i / 4;
    out += '<line class="gl" x1="' + PL + '" y1="' + y.toFixed(2) + '" x2="' + (W - PR) + '" y2="' + y.toFixed(2) + '"/>';
    out += '<text class="tk" x="' + (PL - 6) + '" y="' + (y + 4).toFixed(2) + '" text-anchor="end">' + (nice * i / 4).toFixed(1) + '%</text>';
  }
  const ticks = W < 420 ? 2 : (narrow ? 3 : 6);
  for (let k = 0; k < ticks; k++) {
    const target = t0 + (t1 - t0) * (ticks === 1 ? 0.5 : k / (ticks - 1));
    const x = Math.min(W - PR, Math.max(PL, xOf(target)));
    const anchor = k === 0 ? 'start' : (k === ticks - 1 ? 'end' : 'middle');
    out += '<text class="tk" x="' + x.toFixed(2) + '" y="' + (yBase + 16).toFixed(2) + '" text-anchor="' + anchor + '">' +
      esc(chAxisLabel(target, d.bucket, tz)) + '</text>';
  }
  // 均值参考线
  if (avg > 0) {
    const y = yOf(avg);
    out += '<line class="avg" x1="' + PL + '" y1="' + y.toFixed(2) + '" x2="' + (W - PR) + '" y2="' + y.toFixed(2) + '"/>';
  }
  // 折线（断档分段）
  for (const seg of chSegments(pts, p => p.rate, d.bucket)) {
    if (seg.length === 1) {
      out += '<circle cx="' + xOf(seg[0].t).toFixed(2) + '" cy="' + yOf(seg[0].v).toFixed(2) + '" r="2.5" fill="var(--accent)"/>';
    } else {
      out += '<polyline fill="none" stroke="var(--accent)" stroke-width="1.8" stroke-linejoin="round" points="' +
        seg.map(p => xOf(p.t).toFixed(2) + ',' + yOf(p.v).toFixed(2)).join(' ') + '"/>';
    }
  }
  // 每桶命中区（只对有请求的桶）
  let step = pts.length > 1 ? Math.min((t1 - t0) / pts.length, pts[1].t - pts[0].t) : (t1 - t0);
  if (!Number.isFinite(step) || step <= 0) step = d.bucket === 'day' ? 24 * 3600 * 1000 : 3600 * 1000;
  const stepPx = (step / Math.max(1, t1 - t0)) * iw;
  const hitW = Math.max(4, Math.min(iw, stepPx * 0.9));
  for (const p of pts) {
    const x = Math.max(PL, Math.min(W - PR - hitW, xOf(p.t) - hitW / 2));
    const tip = chBucketTitle({ t: p.raw, scope: p.scope }, tz) + '\n请求 ' + fmtTok(p.req) +
      ' · 失败 ' + fmtTok(p.err) + '\n失败率 ' + p.rate.toFixed(2) + '%';
    out += '<rect class="chhit" x="' + x.toFixed(2) + '" y="' + PT.toFixed(2) + '" width="' + hitW.toFixed(2) +
      '" height="' + ih.toFixed(2) + '" data-tip="' + esc(tip) + '"/>';
  }
  out += '</svg>';
  host.innerHTML = out;
  $('dgRateNote').textContent = '均值 ' + avg.toFixed(1) + '% · 峰值 ' + peak.rate.toFixed(1) + '% @ ' +
    chBucketTitle({ t: peak.raw, scope: peak.scope }, tz) + ' · ' + pts.length + ' 个有请求的桶';
}

/* chSortedKinds 事件表排序：默认注册表顺序；点表头后按次数/每千/最近一次排。 */
function chSortedKinds(d) {
  const rows = ((d && d.kinds) || []).slice();
  if (!chSortKey) return rows;
  const key = chSortKey, dir = chSortDir;
  const num = v => Number(v || 0);
  rows.sort((a, b) => {
    let d2;
    if (key === 'count') d2 = num(a.count) - num(b.count);
    else if (key === 'per1k') d2 = num(a.per_1k) - num(b.per_1k);
    else if (key === 'last') d2 = parseAPITime(a.last_at) - parseAPITime(b.last_at);
    else d2 = String(a.label || a.kind).localeCompare(String(b.label || b.kind), 'zh-Hans-CN');
    if (d2 === 0) d2 = String(a.kind).localeCompare(String(b.kind));
    return d2 * dir;
  });
  return rows;
}

/* chKindRowsHtml 事件分类表：注册表标签 + 分组 + 单位 + Hint。
   unit=work 的事件（归一/清洗/目录探测）不换算每千请求，显示「—」。 */
function chKindRowsHtml(rows) {
  if (!rows || !rows.length) {
    return '<tr><td colspan="5"><div class="empty inline">该窗口内没有通道事件。事件计数器启用后才会产生数据。</div></td></tr>';
  }
  return rows.map(k => {
    const per1k = k.unit === 'request' && Number(k.per_1k || 0) > 0 ? Number(k.per_1k).toFixed(2) : '—';
    const last = parseAPITime(k.last_at);
    const hint = k.hint || '';
    return '<tr data-kind="' + esc(k.kind) + '">' +
      '<td>' + esc(k.label || k.kind) + '</td>' +
      '<td class="num">' + fmtTok(Number(k.count || 0)) + '</td>' +
      '<td class="num">' + per1k + '</td>' +
      '<td>' + (last ? esc(fmtStampShort(last)) : '—') + '</td>' +
      '<td class="ch-hint" title="' + esc(hint) + '">' + esc(hint) + '</td>' +
      '</tr>';
  }).join('');
}

/* chRealmRowsHtml 分域对比：只比较 cn/global，未标注不占一行。
   覆盖率低于 10% 时也照常渲染（低流量部署不该永远显示「积累中」），
   由表头 note 说明带域标记占比。 */
function chRealmRowsHtml(d) {
  const realms = (d && d.realms) || {};
  const labeled = Number((d && d.realm_labeled) || 0);
  const total = Number((d && d.realm_total) || 0);
  if (!labeled) {
    return '<tr><td colspan="5"><div class="empty inline">该窗口内没有带域标记的请求' +
      (total ? '（共 ' + fmtTok(total) + ' 条归档，1.21.0 之前没有域字段）' : '') + '。</div></td></tr>';
  }
  const order = ['cn', 'global'];
  const keys = order.filter(k => realms[k]).concat(Object.keys(realms).filter(k => order.indexOf(k) < 0 && k !== 'unknown'));
  return keys.map(k => {
    const r = realms[k] || {};
    const rate = Number(r.success_rate || 0);
    const pct = Math.max(0, Math.min(100, rate));
    return '<tr>' +
      '<td>' + esc(k) + '</td>' +
      '<td class="num">' + fmtTok(Number(r.requests || 0)) + '</td>' +
      '<td class="num">' + fmtTok(Number(r.success || 0)) + '</td>' +
      '<td class="num"><span class="ch-rate"><i style="width:' + pct.toFixed(1) + '%"></i></span>' + rate.toFixed(1) + '%</td>' +
      '<td class="num">' + fmtTok(Number(r.fallbacks || 0)) + '</td>' +
      '</tr>';
  }).join('');
}

/* chBindKindSort 事件表表头排序（点击切换升/降序）。 */
function chBindKindSort() {
  const ths = document.querySelectorAll('#dgKindTable th[data-sort]');
  if (!ths.length) return;
  ths.forEach(th => {
    th.onclick = () => {
      const key = th.dataset.sort;
      if (chSortKey === key) chSortDir = -chSortDir; else { chSortKey = key; chSortDir = 1; }
      ths.forEach(x => x.removeAttribute('aria-sort'));
      th.setAttribute('aria-sort', chSortDir > 0 ? 'ascending' : 'descending');
      if (channelData) $('dgKindBody').innerHTML = chKindRowsHtml(chSortedKinds(channelData));
    };
  });
}

/* renderChannelUpstreams 看板「上游模型与不一致」：两个 tab 共用一张表。
   dist = 实际模型分布；diff = 请求模型 → 实际模型的不一致组合。 */
function renderChannelUpstreams(d) {
  const ut = d.upstream_totals || {};
  const mt = d.model_mismatch_totals || {};
  const rows = d.upstreams || [];
  const diffs = d.model_mismatches || [];
  const total = Number(ut.total || 0);
  const labeled = Number(ut.labeled || 0);
  const eco = Number(ut.economy || 0);
  const mismatch = Number(mt.mismatch || 0);
  // 用户没点过 tab 时按数据自动选：有不一致先看「请求 → 实际」。
  const tab = (chUpTab === 'dist' || chUpTab === 'diff') ? chUpTab : (mismatch > 0 ? 'diff' : 'dist');
  const tabs = $('dgUpTabs');
  if (tabs) tabs.querySelectorAll('button[data-uptab]').forEach(b => { const on = b.dataset.uptab === tab; b.classList.toggle('on', on); b.setAttribute('aria-pressed', on ? 'true' : 'false'); });
  const cnt = $('dgUpDiffCnt');
  if (cnt) cnt.textContent = mismatch > 0 ? fmtTok(mismatch) : '';

  const qEl = $('dgUpQ');
  const upQ = String(qEl && qEl.value || '').trim().toLowerCase();
  const shownDiffs = upQ ? diffs.filter(row =>
    String(row.requested || '').toLowerCase().includes(upQ) || String(row.actual || '').toLowerCase().includes(upQ)
  ) : diffs;
  const shownRows = upQ ? rows.filter(row =>
    String(row.model || '').toLowerCase().includes(upQ)
  ) : rows;

  const note = $('dgUpNote');
  if (note) {
    const rawList = tab === 'diff' ? diffs : rows;
    const shownList = tab === 'diff' ? shownDiffs : shownRows;
    const filterPrefix = upQ ? '筛选 ' + fmtTok(shownList.length) + ' / ' + fmtTok(rawList.length) + ' 条 · ' : '';
    note.textContent = (!rows.length && !diffs.length)
      ? '暂无上游模型标注；需要上游在 usage.quota.model 返回'
      : filterPrefix
        + '有标注 ' + fmtTok(labeled) + ' / ' + fmtTok(total) + '（' + fmtShare(labeled, total) + '）'
        + ' · economy ' + fmtTok(eco) + '（' + fmtShare(eco, total) + '）'
        + ' · 不一致 ' + fmtTok(mismatch) + '（' + fmtShare(mismatch, total) + '）'
        + ' · chat 归档口径（历史 responses 事件仍计入，留存期后归零）';
  }

  const head = $('dgUpHead');
  const body = $('dgUpBody');
  if (!head || !body) return;
  if (tab === 'diff') {
    head.innerHTML = '<tr><th>请求模型</th><th>实际模型</th><th class="num">请求</th>' +
      '<th class="num">占该请求模型</th><th class="num">平均 TPS</th>' +
      '<th class="num">慢档占比</th><th class="num">平均 TTFB</th><th>最近一次</th></tr>';
    body.innerHTML = shownDiffs.map(row => {
      const actual = String(row.actual || '');
      const ecoRow = /economy/i.test(actual);
      const badge = ecoRow ? ' <span class="tag warn">降级</span>' : '';
      const tps = Number(row.tps_samples || 0) > 0 ? fmtRate(row.avg_tps) : '—';
      const slow = Number(row.tps_samples || 0) > 0 ? Number(row.slow_share || 0).toFixed(1) + '%' : '—';
      return '<tr>' +
        '<td><span class="clip" title="' + esc(row.requested || '') + '">' + esc(row.requested || '—') + '</span></td>' +
        '<td><span class="clip ' + (ecoRow ? 'up-eco' : '') + '" title="' + esc(actual) + '">' + esc(actual || '—') + '</span>' + badge + '</td>' +
        '<td class="num">' + fmtTok(row.requests) + '</td>' +
        '<td class="num">' + fmtShareValue(row.share_of_requested) + '</td>' +
        '<td class="num">' + tps + '</td>' +
        '<td class="num">' + slow + '</td>' +
        '<td class="num">' + fmtMs(row.avg_ttfb_ms) + '</td>' +
        '<td>' + (row.last_at ? fmtStampShort(parseAPITime(row.last_at)) : '—') + '</td>' +
        '</tr>';
    }).join('') || '<tr><td colspan="8"><div class="empty inline">' + (upQ ? '没有匹配的上游不一致模型' : '暂无不一致；上游未标注 ' + fmtTok(mt.unknown || 0) + ' 条') + '</div></td></tr>';
  } else {
    head.innerHTML = '<tr><th>上游模型</th><th class="num">请求</th><th class="num">占比</th>' +
      '<th class="num">平均 TPS</th><th class="num">慢档占比</th>' +
      '<th class="num">平均 TTFB</th><th>最近一次</th></tr>';
    body.innerHTML = shownRows.map(row => {
      const model = String(row.model || '');
      const ecoRow = /economy/i.test(model);
      const tps = Number(row.tps_samples || 0) > 0 ? fmtRate(row.avg_tps) : '—';
      const slow = Number(row.tps_samples || 0) > 0 ? Number(row.slow_share || 0).toFixed(1) + '%' : '—';
      return '<tr>' +
        '<td>' + (model
          ? '<span class="clip ' + (ecoRow ? 'up-eco' : '') + '" title="' + esc(model) + '">' + esc(model) + '</span>'
          : '<span class="muted">未标注</span>') + '</td>' +
        '<td class="num">' + fmtTok(row.requests) + '</td>' +
        '<td class="num">' + fmtShare(row.requests, total) + '</td>' +
        '<td class="num">' + tps + '</td>' +
        '<td class="num">' + slow + '</td>' +
        '<td class="num">' + fmtMs(row.avg_ttfb_ms) + '</td>' +
        '<td>' + (row.last_at ? fmtStampShort(parseAPITime(row.last_at)) : '—') + '</td>' +
        '</tr>';
    }).join('') || '<tr><td colspan="7"><div class="empty inline">' + (upQ ? '没有匹配的上游模型' : '暂无上游模型标注') + '</div></td></tr>';
  }
  if (typeof labelTables === 'function') labelTables();
}

/* renderChannelHealth 看板总装：状态条 / 覆盖条 / KPI / 两张图 / 两张表。 */
function renderChannelHealth(d) {
  channelData = d || {};
  const realms = channelData.realms || {};
  let fallbacks = 0;
  for (const k in realms) fallbacks += Number(realms[k].fallbacks || 0);
  $('dgState').innerHTML = chStateChips(channelData.state || null, fallbacks);
  $('dgCover').innerHTML = chCoverText(channelData);
  if ($('dgCover')) $('dgCover').title = $('dgCover').textContent || '';
  renderChannelKpis(channelData);
  renderChannelTrend(channelData);
  renderChannelRateChart(channelData);
  renderChannelUpstreams(channelData);
  $('dgKindBody').innerHTML = chKindRowsHtml(chSortedKinds(channelData));
  $('dgRealmBody').innerHTML = chRealmRowsHtml(channelData);

  const kinds = channelData.kinds || [];
  $('dgKindNote').textContent = kinds.length + ' 类 · 每千请求只对按请求计的事件换算';
  const labeled = Number(channelData.realm_labeled || 0);
  const total = Number(channelData.realm_total || 0);
  $('dgRealmNote').textContent = total
    ? '带域标记 ' + fmtTok(labeled) + ' / ' + fmtTok(total) + '（' + (total ? (labeled / total * 100).toFixed(0) : 0) + '%）'
    : '—';
  $('dgUpdated').textContent = '最后更新 ' + new Date().toLocaleTimeString('zh-CN', { hour12: false });
}

/* chSyncSeg 同步分段控件的选中态。 */
function chSyncSeg() {
  const m = $('dgMeasure');
  if (m) m.querySelectorAll('button[data-m]').forEach(b => { const on = b.dataset.m === chMeasure; b.classList.toggle('on', on); b.setAttribute('aria-pressed', on ? 'true' : 'false'); });
  const mode = $('dgMode');
  if (mode) mode.querySelectorAll('button[data-mode]').forEach(b => { const on = b.dataset.mode === chMode; b.classList.toggle('on', on); b.setAttribute('aria-pressed', on ? 'true' : 'false'); });
}

/* chStartAuto 启动自动刷新（隐藏标签页/非本视图时跳过）。 */
function chStartAuto() {
  if (chTimer) { clearInterval(chTimer); chTimer = null; }
  if (!(chAutoSec > 0)) return;
  chTimer = setInterval(() => {
    if (document.hidden || view !== 'channel') return;
    loadChannelHealth(true);
  }, chAutoSec * 1000);
}

async function loadChannelHealth(quiet) {
  if (quiet && channelInFlight) return;
  channelInFlight = true;
  const q = trangeQuery('dgRange', false);
  // 「全部历史」预设不发区间；本接口缺省是近 7 天，这里显式从 1970 起，
  // 由后端按 90 天保留期截断（与账本保留时长一致）。
  if (!q.has('from') && !q.has('to')) q.set('from', '1');
  const btn = $('btnDg');
  const done = !quiet && btn ? setBusy(btn, '刷新中…') : null;
  try {
    const d = await api('channel_health?' + q.toString());
    renderChannelHealth(d);
  } catch (e) {
    if (quiet) return; // 自动刷新失败保留旧数据，不闪屏
    channelData = null;
    $('dgState').innerHTML = '<span class="ch-badge mute">读取失败</span>';
    $('dgCover').textContent = '—';
    $('dgStats').innerHTML = '<div class="ch-error">读取失败：' + esc(shortErr(e.message)) +
      ' <button class="xs" id="dgRetry">重试</button></div>';
    $('dgKindBody').innerHTML = '<tr><td colspan="5"><div class="empty inline">读取失败</div></td></tr>';
    $('dgRealmBody').innerHTML = '<tr><td colspan="5"><div class="empty inline">读取失败</div></td></tr>';
    if ($('dgUpHead')) $('dgUpHead').innerHTML = '';
    if ($('dgUpBody')) $('dgUpBody').innerHTML = '<tr><td colspan="8"><div class="empty inline">读取失败</div></td></tr>';
    if ($('dgUpNote')) $('dgUpNote').textContent = '—';
    if ($('dgUpDiffCnt')) $('dgUpDiffCnt').textContent = '';
    $('dgTrendChart').innerHTML = '<div class="us-empty">读取失败：' + esc(shortErr(e.message)) + '</div>';
    $('dgRateChart').innerHTML = '<div class="us-empty">读取失败：' + esc(shortErr(e.message)) + '</div>';
    $('dgTrendNote').textContent = '—';
    $('dgRateNote').textContent = '—';
    $('dgKindNote').textContent = '—';
    $('dgRealmNote').textContent = '—';
    $('dgTrendLegend').innerHTML = '';
    $('dgRateLegend').innerHTML = '';
    if ($('dgRetry')) $('dgRetry').onclick = () => loadChannelHealth();
  } finally {
    channelInFlight = false;
    if (done) done('刷新');
  }
}

/* 分段控件：切换度量/量纲只重画主图，不重新打接口。 */
if ($('dgMeasure')) {
  $('dgMeasure').onclick = e => {
    const b = e.target.closest('button[data-m]');
    if (!b) return;
    chMeasure = b.dataset.m;
    try { localStorage.setItem('wb2api.ch.measure', chMeasure); } catch (err) {}
    chSyncSeg();
    if (channelData) renderChannelTrend(channelData);
  };
}
if ($('dgUpTabs')) {
  $('dgUpTabs').onclick = e => {
    const b = e.target.closest('button[data-uptab]');
    if (!b) return;
    chUpTab = b.dataset.uptab;
    if (channelData) renderChannelUpstreams(channelData);
  };
}
let dgUpQTimer = null;
if ($('dgUpQ')) {
  $('dgUpQ').oninput = () => {
    clearTimeout(dgUpQTimer);
    dgUpQTimer = setTimeout(() => { if (channelData) renderChannelUpstreams(channelData); }, 120);
  };
}
if ($('btnDgErrReqs')) {
  $('btnDgErrReqs').onclick = () => {
    const dgSt = trangeState('dgRange');
    const reqSt = trangeState('reqRange');
    reqSt.preset = dgSt.preset;
    reqSt.from = dgSt.from ? new Date(dgSt.from.getTime()) : null;
    reqSt.to = dgSt.to ? new Date(dgSt.to.getTime()) : null;
    trangeRender('reqRange');
    reqFilter = { q: '', outcome: 'http_error', key: '', realm: '', mismatchOnly: false };
    reqOffset = 0;
    reqExpandedIds.clear();
    if ($('reqQ')) $('reqQ').value = '';
    if ($('reqOutcome')) $('reqOutcome').value = 'http_error';
    if ($('reqRealm')) $('reqRealm').value = '';
    if ($('reqKey')) $('reqKey').value = '';
    if ($('reqMismatch')) $('reqMismatch').checked = false;
    applyLogTab('req', { fetch: false });
    go('logs');
    history.pushState({ view: 'logs' }, '', '#logs');
  };
}
if ($('dgMode')) {
  $('dgMode').onclick = e => {
    const b = e.target.closest('button[data-mode]');
    if (!b) return;
    chMode = b.dataset.mode;
    try { localStorage.setItem('wb2api.ch.mode', chMode); } catch (err) {}
    chSyncSeg();
    if (channelData) renderChannelTrend(channelData);
  };
}
if ($('dgAuto')) {
  $('dgAuto').value = String(chAutoSec);
  $('dgAuto').onchange = () => {
    chAutoSec = Number($('dgAuto').value) || 0;
    try { localStorage.setItem('wb2api.ch.auto', String(chAutoSec)); } catch (err) {}
    chStartAuto();
  };
}
chSyncSeg();
chBindKindSort();
if ($('btnDg')) $('btnDg').onclick = () => loadChannelHealth();
if ($('dgRange')) trangeBind('dgRange', loadChannelHealth, '24');

/* ══ 剩余积分走势（积分构成页顶部）═══════════════════════════════════════
   采样点是「余额后台刷新 / 签到结束时」落的（后端 creditline），所以这张图不需要
   打上游；采样依赖 schedule.balance_refresh_enabled，关掉后不再产生新点，
   空态会如实说明。 */

let creditTrendData = null;

/* renderCreditTrend 画三条折线（合计 / CN / Global）。
   x 轴用真实时间轴（采样点不等距，等距排布会把停机断档画成一段正常曲线）；
   y 轴从 0 起——积分为负没有意义，从 0 起才能直观看出「还剩多少」。 */
function renderCreditTrend(d) {
  const host = $('ctChart');
  if (!host) return;
  creditTrendData = d || {};
  const pts = [];
  for (const p of (d && d.points) || []) {
    const t = parsePointTime({ t: p.t, scope: p.scope });
    if (t === null) continue;
    pts.push({ t, raw: p.t, scope: p.scope,
               total: Number(p.total || 0), cn: Number(p.cn || 0), gl: Number(p.global || 0) });
  }
  const cur = (d && d.current) || {};
  const curTxt = Number(cur.accounts || 0) > 0
    ? '当前合计 ' + fmtTok(cur.total) +
      '（CN ' + fmtTok(cur.cn) + ' · Global ' + fmtTok(cur.global) + '）' +
      (Number(cur.unlimited || 0) > 0 ? ' · 另有 ' + cur.unlimited + ' 个不限量账号未计入' : '')
    : '当前池内无账号（历史曲线仍保留）';
  $('ctNote').textContent = curTxt;
  $('ctNote').title = curTxt;
  if (!pts.length) {
    // 空态说清「为什么没有点」：采样依赖余额后台刷新，关掉后只在签到时落点。
    const on = d && d.refresh_enabled;
    const every = Number((d && d.refresh_sec) || 0);
    host.innerHTML = '<div class="us-empty">' + (on
      ? '还没有采样点：余额后台刷新（每 ' + Math.max(1, Math.round(every / 60)) +
        ' 分钟）或签到结束后会自动记录，稍后刷新即可。'
      : '还没有采样点：余额后台刷新已关闭（schedule.balance_refresh_enabled=false），' +
        '只在签到时采样；开启后约一个刷新周期即可看到曲线。') + '</div>';
    $('ctChartNote').textContent = '—';
    return;
  }
  // 画布宽度跟随容器：1024/768 不再把 1200 图缩成 0.6 倍，手机也不放大小图。
  const W = typeof chartWidth === 'function' ? chartWidth(host, 1200, 320, 1400) : 1200;
  const H = 220, PL = 58, PR = 14, PT = 16, PB = 30;
  const iw = W - PL - PR, ih = H - PT - PB, yBase = PT + ih;
  const t0 = pts[0].t, t1 = pts[pts.length - 1].t;
  const span = Math.max(1, t1 - t0);
  const max = Math.max(1, ...pts.map(p => Math.max(p.total, p.cn, p.gl)));
  const step = typeof niceStep === 'function' ? niceStep(max, 4) : max;
  const axisMax = step * 4;
  const tickFmt = typeof fmtTokTick === 'function' ? fmtTokTick : fmtTok;
  const axisFmt = typeof fmtAxisTimeLabel === 'function' ? fmtAxisTimeLabel
    : (ms => String(new Date(ms).getHours()).padStart(2, '0') + ':00');
  const xOf = t => pts.length === 1 ? PL + iw / 2 : PL + (t - t0) / span * iw;
  const yOf = v => yBase - ih * (v / axisMax);

  let out = '<svg viewBox="0 0 ' + W + ' ' + H + '" role="img" aria-label="剩余积分走势：' +
            esc(curTxt) + '" preserveAspectRatio="xMidYMid meet">';
  for (let i = 0; i <= 4; i++) {
    const y = yBase - (ih * i / 4);
    out += '<line class="gl" x1="' + PL + '" y1="' + y.toFixed(1) + '" x2="' + (W - PR) +
           '" y2="' + y.toFixed(1) + '"/>';
    out += '<text class="tk" x="' + (PL - 6) + '" y="' + (y + 3.5).toFixed(1) +
           '" text-anchor="end">' + tickFmt(axisMax * i / 4) + '</text>';
  }
  // 相邻采样点超过 1.8 个桶断开折线与面积，避免把停机断档连成虚假直线。
  const bucketSpan = d.bucket === 'day' ? 24 * 3600 * 1000 : 3600 * 1000;
  const gapLimit = bucketSpan * 1.8;
  const segs = [];
  if (pts.length) {
    let curSeg = [pts[0]];
    for (let i = 1; i < pts.length; i++) {
      if (pts[i].t - pts[i - 1].t > gapLimit) {
        segs.push(curSeg);
        curSeg = [pts[i]];
      } else {
        curSeg.push(pts[i]);
      }
    }
    segs.push(curSeg);
  }
  // 合计的面积填充先画（在折线之下，不遮线）。
  for (const seg of segs) {
    if (seg.length < 2) continue;
    let area = 'M' + xOf(seg[0].t).toFixed(1) + ',' + yBase.toFixed(1);
    for (const p of seg) area += ' L' + xOf(p.t).toFixed(1) + ',' + yOf(p.total).toFixed(1);
    area += ' L' + xOf(seg[seg.length - 1].t).toFixed(1) + ',' + yBase.toFixed(1) + ' Z';
    out += '<path class="ctarea" d="' + area + '"/>';
  }
  const line = (key, cls) => {
    if (pts.length < 2) return '';
    let s = '';
    for (const seg of segs) {
      if (seg.length < 2) continue;
      const dstr = seg.map(p => xOf(p.t).toFixed(1) + ',' + yOf(p[key]).toFixed(1)).join(' ');
      s += '<polyline class="ctl ' + cls + '" points="' + dstr + '"/>';
    }
    return s;
  };
  out += line('cn', 'ctl-cn') + line('gl', 'ctl-gl') + line('total', 'ctl-total');
  // 每点像素宽透明命中条（全点位，>60 点时也能靠鼠标悬停/焦点看明细）。
  let minGap = Infinity;
  for (let i = 1; i < pts.length; i++) {
    const diff = pts[i].t - pts[i - 1].t;
    if (diff > 0 && diff < minGap) minGap = diff;
  }
  if (!Number.isFinite(minGap) || minGap <= 0) minGap = bucketSpan;
  const stepPx = pts.length === 1 ? 24 : (minGap / span) * iw;
  const hitW = Math.max(4, Math.min(iw, stepPx * 0.9));
  for (const p of pts) {
    const hx = Math.max(PL, Math.min(W - PR - hitW, xOf(p.t) - hitW / 2));
    const tip = p.raw + '\n合计 ' + fmtTok(p.total) + ' · CN ' + fmtTok(p.cn) + ' · Global ' + fmtTok(p.gl);
    out += '<rect class="chhit" x="' + hx.toFixed(2) + '" y="' + PT.toFixed(2) + '" width="' +
      hitW.toFixed(2) + '" height="' + ih.toFixed(2) + '" data-tip="' + esc(tip) + '"/>';
  }
  // 采样点 ≤ 60 时画圆点并给原生 tooltip（点多时圆点会糊成一条粗线）。
  if (pts.length <= 60) {
    for (const p of pts) {
      out += '<g><title>' + esc(p.raw) + '  合计 ' + fmtTok(p.total) +
             ' · CN ' + fmtTok(p.cn) + ' · Global ' + fmtTok(p.gl) + '</title>' +
             '<circle class="ctdot" cx="' + xOf(p.t).toFixed(1) + '" cy="' + yOf(p.total).toFixed(1) +
             '" r="2.6"/></g>';
    }
  }
  out += '<line class="ax" x1="' + PL + '" y1="' + yBase + '" x2="' + (W - PR) +
         '" y2="' + yBase + '"/>';
  // x 轴刻度：首尾 + 中间，取最近的真实采样点；窄屏只放 4 个。
  const TICKS = Math.min(W < 420 ? 2 : (W < 700 ? 3 : (W < 900 ? 5 : 6)), pts.length);
  const used = new Set();
  for (let k = 0; k < TICKS; k++) {
    const target = t0 + span * (TICKS === 1 ? 0.5 : k / (TICKS - 1));
    let bi = 0, best = Infinity;
    for (let i = 0; i < pts.length; i++) {
      const dd = Math.abs(pts[i].t - target);
      if (dd < best) { best = dd; bi = i; }
    }
    if (used.has(bi)) continue;
    used.add(bi);
    const p = pts[bi];
    const cx = xOf(p.t);
    const anchor = cx < PL + 14 ? 'start' : (cx > W - PR - 14 ? 'end' : 'middle');
    out += '<text class="tk" x="' + Math.max(PL, Math.min(W - PR, cx)).toFixed(1) +
           '" y="' + (PT + ih + 15) + '" text-anchor="' + anchor + '">' +
           esc(axisFmt(p.t, t0, t1, d.bucket === 'day' ? 'day' : 'hour')) + '</text>';
  }
  out += '</svg>';
  host.innerHTML = out;
  // last_sample_at 同样是 Go time.Time：账本为空时是零值，裸解析会印出 0001 年。
  const lastAt = parseAPITime(d && d.last_sample_at);
  $('ctChartNote').textContent = pts.length + ' 个采样点 · ' +
    (d.bucket === 'day' ? '按日' : '按小时') + ' · 最近 ' +
    (lastAt ? fmtStampShort(lastAt) : '—');
}

async function loadCreditTrend() {
  const q = trangeQuery('ctRange', false);
  try {
    const d = await api('credit_trend?' + q.toString());
    renderCreditTrend(d);
  } catch (e) {
    creditTrendData = null;
    $('ctChart').innerHTML = '<div class="us-empty">读取失败：' + esc(shortErr(e.message)) + '</div>';
    $('ctChartNote').textContent = '—';
    $('ctNote').textContent = '读取失败';
  }
}
if ($('btnCt')) $('btnCt').onclick = loadCreditTrend;
if ($('ctRange')) trangeBind('ctRange', loadCreditTrend, '168');

boot();
