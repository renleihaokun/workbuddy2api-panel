import { $, esc } from '../core/dom.js';
import { ago, fmtCompact, dur } from '../core/format.js';
import { renderTrendChart } from '../charts/trend.js';
import { createAPI } from '../core/api.js';
import { stateBlock } from '../components/state.js';

(() => {
  'use strict';
  const n = v => Number(v) || 0;
  const pct = v => Number.isFinite(Number(v)) ? (Number(v) * 100).toFixed(1) + '%' : '—';
  let overview = null, usage24 = null, usage7 = null, metrics = null, loading = false, lastLoad = 0;
  let loadAbort = null;
  let loadError = '';

  const api = createAPI();

  function attentionItems(d) {
    const a = d.accounts || [];
    const items = [];
    if (n(d.needs_relogin)) items.push({ tone: 'bad', title: n(d.needs_relogin) + ' 个账号待重新登录', sub: 'refresh token 已失效，需要扫码恢复', action: '#accounts/pool', filter: 'relogin' });
    if (n(d.disabled)) items.push({ tone: 'bad', title: n(d.disabled) + ' 个账号已禁用', sub: '不再参与选号，先判断是否需要解冻或移除', action: '#accounts/pool', filter: 'disabled' });
    if (n(d.cooling)) items.push({ tone: 'warn', title: n(d.cooling) + ' 个账号处于冷却', sub: '限流、熔断或连败降权中', action: '#accounts/pool', filter: 'cooling' });
    if (n(d.paused)) items.push({ tone: 'warn', title: n(d.paused) + ' 个账号已暂停选号', sub: '暂停只让位流量，保号任务仍照常运行', action: '#accounts/pool', filter: 'paused' });
    const expiring = a.reduce((sum, x) => sum + n(x.credits_expiring), 0);
    if (expiring > 0) items.push({ tone: 'warn', title: '近 7 天有 ' + fmtCompact(expiring) + ' 积分到期', sub: '进入积分构成查看批次与账号', action: '#accounts/packages' });
    if ((d.model_locks || []).length) items.push({ tone: 'warn', title: (d.model_locks || []).length + ' 个模型处于锁池', sub: '查看可选账号数与最早解锁时间', action: '#accounts/pool', focus: 'locks' });
    const gate = d.batch_dead_gate;
    if (gate && (gate.active || gate.triggered || gate.paused)) items.push({ tone: 'bad', title: '批量掉号风控闸门已触发', sub: '后台定时任务已暂停，确认上游后手动恢复', action: '#accounts/pool' });
    if (d.refresh_paused_until) items.push({ tone: 'warn', title: '余额刷新暂时静默', sub: '直到 ' + String(d.refresh_paused_until), action: '#accounts/pool' });
    return items;
  }

  function renderKpis() {
    const host = $('ovKpis');
    if (!host) return;
    const d = overview || {};
    const a = d.accounts || [];
    const unlimited = a.filter(x => n(x.credits_total) === -1).length;
    const rem = a.reduce((s, x) => s + (n(x.credits_total) === -1 ? 0 : n(x.credits)), 0);
    const total = a.reduce((s, x) => s + (n(x.credits_total) > 0 ? n(x.credits_total) : 0), 0);
    const t = usage24 && usage24.totals ? usage24.totals : {};
    const errRate = n(t.requests) > 0 ? n(t.errors) / n(t.requests) : null;
    const issues = attentionItems(d).length;
    const items = [
      ['可用账号', n(d.healthy) + ' / ' + n(d.total), n(d.total) ? '可用率 ' + (n(d.healthy) / n(d.total) * 100).toFixed(1) + '%' : '暂无账号', n(d.healthy) ? 'good' : 'bad'],
      ['剩余积分', unlimited === a.length && a.length ? '不限量' : fmtCompact(rem), total ? '总额 ' + fmtCompact(total) : '未返回总额度', ''],
      ['24h 请求', t.requests == null ? '—' : fmtCompact(t.requests), t.errors == null ? '正在读取用量' : '失败 ' + fmtCompact(t.errors) + ' 次', ''],
      ['24h token', t.total_tokens == null ? '—' : fmtCompact(t.total_tokens), t.avg_tokens_per_second ? '平均 ' + Number(t.avg_tokens_per_second).toFixed(1) + ' tok/s' : '窗口内累计', ''],
      ['错误率', errRate == null ? '—' : (errRate * 100).toFixed(2) + '%', errRate == null ? '正在读取用量' : '失败请求占比', errRate > .02 ? 'bad' : 'good'],
      ['待处理', String(issues), issues ? '需要人工关注' : '当前没有明显异常', issues ? 'warn' : 'good'],
    ];
    host.innerHTML = items.map(x => '<div class="metric ' + x[3] + '"><div class="metric-label">' + esc(x[0]) + '</div><div class="metric-value">' + esc(x[1]) + '</div><div class="metric-sub">' + esc(x[2]) + '</div></div>').join('');
  }

  function renderAttention() {
    const host = $('ovAttention');
    if (!host) return;
    const items = attentionItems(overview || {});
    const card = host.closest ? host.closest('.ledger-attention') : null;
    if (card) card.classList.toggle('is-ok', !items.length);
    $('ovAttentionNote').textContent = items.length ? items.length + ' 项' : '无异常';
    host.innerHTML = items.length ? items.map(x => '<div class="ledger-item"><i class="dot ' + x.tone + '"></i><div class="item-copy"><div class="item-title">' + esc(x.title) + '</div><div class="item-sub">' + esc(x.sub) + '</div></div><a class="item-action" href="' + esc(x.action) + '"' + (x.filter ? ' data-filter="' + esc(x.filter) + '"' : '') + (x.focus ? ' data-focus="' + esc(x.focus) + '"' : '') + '>查看 →</a></div>').join('') : '<div class="ledger-ok"><i class="dot"></i><span>当前没有需要处理的异常</span></div>';
  }

  function renderSysCard() {
    const host = $('ovSys');
    if (!host) return;
    const d = overview || {};
    const gate = d.batch_dead_gate || {};
    const gateOn = !!(gate.active || gate.triggered || gate.paused);
    const rows = [
      ['Redis 模式', d.redis_mode === 'upstash' ? 'Redis 镜像' : '本地内存'],
      ['版本', d.version ? 'v' + d.version : '—'],
      ['运行时长', Number(d.uptime_sec) > 0 ? dur(Number(d.uptime_sec)) : '—'],
      ['粘性会话', String(n(d.sticky_sessions))],
      ['批量掉号闸门', gateOn ? '已触发' : '正常'],
    ];
    host.innerHTML = rows.map(x => '<dt>' + esc(x[0]) + '</dt><dd>' + esc(x[1]) + '</dd>').join('');
  }

  function renderStatus() {
    const d = overview || {};
    const state = n(d.healthy) > 0 ? '服务正常' : (n(d.total) > 0 ? '无可用账号' : '待添加账号');
    $('ovStatusSub').textContent = state + ' · ' + (d.redis_mode === 'upstash' ? 'Redis 镜像' : '本地内存') + ' · ' + (d.version ? 'v' + d.version : '版本未知');
    $('ovUpdated').textContent = '更新 ' + new Date().toLocaleTimeString('zh-CN', { hour: '2-digit', minute: '2-digit', second: '2-digit' });
    $('ovVersion').textContent = d.version ? 'v' + d.version : '—';
  }

  function renderChart() {
    const host = $('ovTrend');
    if (!host) return;
    if (loadError) {
      host.innerHTML = stateBlock({
        kind: 'error', title: '趋势读取失败', desc: loadError,
        actionHtml: '<button type="button" class="xs" data-ov-retry>重试</button>',
      });
      if ($('ovTrendNote')) $('ovTrendNote').textContent = '—';
      return;
    }
    const series = (usage7 && usage7.series) || [];
    if (!series.length) {
      host.innerHTML = stateBlock({ kind: 'empty', title: '还没有用量数据', desc: '发起一次对话后再刷新。' });
      if ($('ovTrendNote')) $('ovTrendNote').textContent = '—';
      return;
    }
    const result = renderTrendChart(host, series);
    if ($('ovTrendNote')) $('ovTrendNote').textContent = result.note;
  }

  function renderActivity() {
    const host = $('ovActivity');
    if (!host) return;
    if (loadError) {
      host.innerHTML = stateBlock({
        kind: 'error', title: '最近活动读取失败', desc: loadError,
        actionHtml: '<button type="button" class="xs" data-ov-retry>重试</button>',
      });
      return;
    }
    const rows = ((metrics && metrics.recent) || []).slice(-10).reverse();
    if (!rows.length) {
      host.innerHTML = stateBlock({ kind: 'empty', title: '还没有请求记录', desc: '发起一次对话后，这里会显示最近活动。' });
      return;
    }
    host.innerHTML = rows.map(r => {
      const ok = !!r.ok;
      const model = r.model || '—';
      const account = r.account || '—';
      const tokens = r.total_tokens ? fmtCompact(r.total_tokens) : '—';
      const http = r.status == null ? '—' : String(r.status);
      return '<div class="activity-row' + (ok ? '' : ' fail') + '">' +
        '<span class="time">' + esc(ago(r.time)) + '</span>' +
        '<span class="status"><span class="tag ' + (ok ? 'ok' : 'bad') + '">' + (ok ? '成功' : '失败') + '</span></span>' +
        '<span class="model" title="' + esc(model) + '">' + esc(model) + '</span>' +
        '<span class="account" title="' + esc(account) + '">' + esc(account) + '</span>' +
        '<span class="tokens">' + esc(tokens) + '</span>' +
        '<span class="http">' + esc(http) + '</span>' +
      '</div>';
    }).join('');
  }

  async function load() {
    if (loading || document.hidden) return;
    if (loadAbort) loadAbort.abort();
    const controller = new AbortController();
    loadAbort = controller;
    loading = true;
    lastLoad = Date.now();
    try {
      const [u24, u7, m] = await Promise.all([
        api('usage?hours=24', { signal: controller.signal }),
        api('usage?hours=168&series_granularity=auto', { signal: controller.signal }),
        api('request_metrics', { signal: controller.signal }).catch(e => {
          if (e.aborted) throw e;
          return { recent: [] };
        }),
      ]);
      usage24 = u24; usage7 = u7; metrics = m;
      loadError = '';
    } catch (e) {
      if (e.aborted) {
        if (loadAbort === controller) loading = false;
        return;
      }
      loadError = e.message || '网络错误';
      if ($('ovStatusSub')) $('ovStatusSub').textContent = '摘要读取失败：' + e.message;
    } finally {
      if (loadAbort === controller) {
        loadAbort = null;
        loading = false;
        renderKpis(); renderChart(); renderActivity();
      }
    }
  }

  function onOverview(d) {
    overview = d || {};
    renderStatus(); renderKpis(); renderAttention(); renderSysCard();
    if (!lastLoad || Date.now() - lastLoad > 30000) load();
  }

  function initQuickActions() {
    const attn = $('ovAttention');
    if (attn) attn.addEventListener('click', ev => {
      const a = ev.target.closest('a.item-action[data-filter], a.item-action[data-focus]');
      if (!a) return;
      ev.preventDefault();
      const detail = { status: a.dataset.filter || '', focus: a.dataset.focus || '' };
      location.hash = '#accounts/pool';
      window.dispatchEvent(new CustomEvent('wb:acct-filter', { detail }));
    });
    for (const id of ['ovTrend', 'ovActivity']) {
      const box = $(id);
      if (box) box.addEventListener('click', ev => {
        if (ev.target.closest('[data-ov-retry]')) load();
      });
    }
    const host = $('ovQuick');
    if (!host) return;
    host.addEventListener('click', ev => {
      const b = ev.target.closest('[data-ov-action]');
      if (!b) return;
      const a = b.dataset.ovAction;
      if (a === 'add') { const x = $('btnAdd'); if (x) x.click(); }
      else if (a === 'balance') { const x = $('btnRefresh'); if (x) x.click(); }
      else if (a === 'tasks') { location.hash = '#accounts/tasks'; setTimeout(() => { const x = $('btnScanAll'); if (x) x.click(); }, 220); }
      else if (a === 'logs') location.hash = '#observability/logs';
    });
  }

  window.addEventListener('wb:overview', ev => onOverview(ev.detail));
  window.addEventListener('wb:route', ev => {
    if (ev.detail && ev.detail.subview !== 'overview' && loadAbort) loadAbort.abort();
  });
  if (document.readyState === 'loading') document.addEventListener('DOMContentLoaded', initQuickActions, { once: true });
  else initQuickActions();
  document.addEventListener('visibilitychange', () => { if (!document.hidden && overview && Date.now() - lastLoad > 30000) load(); });
})();
export const OVERVIEW_PAGE = Object.freeze({
  workspace: 'overview',
  title: '总览',
  subviews: Object.freeze({ overview: '总览' }),
});
