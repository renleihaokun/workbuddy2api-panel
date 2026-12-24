import { $, esc } from './core/dom.js';
import { ago, fmtCompact } from './core/format.js';
import { icon } from './components/icons.js';

(() => {
  'use strict';
  const stateOf = s => s.disabled ? '已禁用' : (s.paused ? '已暂停' : ((Number(s.cool_remaining_sec) || 0) > 0 ? '冷却中' : '可用'));
  const stateClass = s => s.disabled ? 'bad' : (s.paused || (Number(s.cool_remaining_sec) || 0) > 0 ? 'warn' : 'ok');
  function setInert(el, on) {
    if (!el) return;
    if ('inert' in el) el.inert = on;
    if (on) el.setAttribute('aria-hidden', 'true'); else el.removeAttribute('aria-hidden');
  }
  let drawerReturnFocus = null;
  let drawerTrap = null;

  function closeDrawer(restore = true) {
    const veil = $('accountDrawerVeil');
    if (veil) {
      if (drawerTrap) veil.removeEventListener('keydown', drawerTrap);
      veil.remove();
    }
    drawerTrap = null;
    setInert(document.querySelector('.app-shell'), false);
    document.documentElement.classList.remove('lock');
    if (restore && drawerReturnFocus && typeof drawerReturnFocus.focus === 'function') drawerReturnFocus.focus({ preventScroll: true });
    drawerReturnFocus = null;
  }

  function openDrawer(uid) {
    const d = window.WBOverview || {};
    const s = (d.accounts || []).find(x => String(x.uid) === String(uid));
    if (!s) return;
    closeDrawer(false);
    drawerReturnFocus = document.activeElement;
    const tu = s.token_usage || {};
    const buckets = Array.isArray(s.credits_expiry_buckets) ? s.credits_expiry_buckets : [];
    const costs = Array.isArray(s.model_costs) ? s.model_costs : [];
    const actions = [];
    if (s.needs_relogin || s.refresh_token_dead) actions.push(['relogin', '重新登录', 'soft']);
    if (s.disabled) actions.push(['revive', '解冻', 'soft']);
    else if (s.paused) actions.push(['resume', '恢复选号', 'soft']);
    else {
      if (s.realm !== 'global' && !s.enterprise) actions.push(['checkin', s.checkin_done ? '已签到' : '签到', '']);
      actions.push(['balance', s.enterprise ? '刷新额度' : '刷新余额', '']);
    }
    actions.push(['more', '更多操作', 'ghost']);
    const veil = document.createElement('div');
    veil.className = 'account-drawer-veil';
    veil.id = 'accountDrawerVeil';
    veil.innerHTML =
      '<aside class="account-drawer" role="dialog" aria-modal="true" aria-labelledby="acctDrawerTitle">' +
        '<header><div><h3 id="acctDrawerTitle">' + esc(s.nickname || s.uid || '账号详情') + '</h3>' +
          '<div class="hint">' + esc(s.realm === 'global' ? 'Global 国际版' : 'CN 国内版') + ' · ' + esc(s.uid || '') + '</div></div>' +
          '<button type="button" class="ghost" data-close>关闭</button></header>' +
        '<div class="drawer-body">' +
          '<dl class="drawer-kv">' +
            '<dt>状态</dt><dd><span class="tag ' + stateClass(s) + '">' + stateOf(s) + '</span></dd>' +
            '<dt>积分</dt><dd>' + (s.credits_total === -1 ? '不限量' : fmtCompact(s.credits) + (s.credits_total > 0 ? ' / ' + fmtCompact(s.credits_total) : '')) + '</dd>' +
            '<dt>最近成功</dt><dd>' + ago(s.last_success) + '</dd>' +
            '<dt>成功率</dt><dd>' + fmtCompact(s.success_count) + ' 成功 / ' + fmtCompact(s.err_total) + ' 失败</dd>' +
            '<dt>窗口用量</dt><dd>' + fmtCompact(tu.request_count) + ' 次 · ' + fmtCompact(tu.total_tokens) + ' token</dd>' +
            '<dt>最近延迟</dt><dd>' + (Number(tu.last_latency_ms) > 0 ? fmtCompact(tu.last_latency_ms) + ' ms' : '—') + '</dd>' +
            '<dt>最近速率</dt><dd>' + (Number(tu.last_tokens_per_second) > 0 ? fmtCompact(tu.last_tokens_per_second) + ' tok/s' : '—') + '</dd>' +
            '<dt>最近错误</dt><dd>' + (s.last_error || s.last_err && !String(s.last_err).startsWith('0001-') ? esc(s.last_error || s.last_err) : '—') + '</dd>' +
          '</dl>' +
          (buckets.length ? '<div class="drawer-section"><h4>积分到期批次</h4><dl class="drawer-kv">' + buckets.slice(0, 10).map(b => '<dt>' + esc(b.date || '—') + '</dt><dd>' + fmtCompact(b.remain) + '</dd>').join('') + '</dl></div>' : '') +
          (costs.length ? '<div class="drawer-section"><h4>实测单价（credits / 1K）</h4><dl class="drawer-kv">' + costs.slice(0, 10).map(c => '<dt>' + esc(c.model || '—') + '</dt><dd>' + (Number(c.cost_per_1k) <= 0 ? '免费' : esc(c.cost_per_1k)) + '</dd>').join('') + '</dl></div>' : '') +
          '<div class="drawer-section"><h4>操作</h4><div class="drawer-actions">' + actions.map(a => '<button type="button" class="' + a[2] + '" data-drawer-action="' + a[0] + '">' + esc(a[1]) + '</button>').join('') + '</div></div>' +
        '</div>' +
      '</aside>';
    document.body.appendChild(veil);
    document.documentElement.classList.add('lock');
    setInert(document.querySelector('.app-shell'), true);
    drawerTrap = ev => {
      if (ev.key === 'Escape') { ev.preventDefault(); closeDrawer(); return; }
      if (ev.key !== 'Tab') return;
      const focusables = Array.from(veil.querySelectorAll('button:not([disabled]), a[href], input:not([disabled]), select:not([disabled]), textarea:not([disabled]), [tabindex]:not([tabindex="-1"])'));
      if (!focusables.length) return;
      const first = focusables[0], last = focusables[focusables.length - 1];
      if (ev.shiftKey && document.activeElement === first) { ev.preventDefault(); last.focus(); }
      else if (!ev.shiftKey && document.activeElement === last) { ev.preventDefault(); first.focus(); }
    };
    veil.addEventListener('keydown', drawerTrap);
    veil.querySelector('[data-close]').addEventListener('click', () => closeDrawer());
    veil.addEventListener('click', ev => { if (ev.target === veil) closeDrawer(); });
    veil.addEventListener('click', ev => {
      const b = ev.target.closest('[data-drawer-action]');
      if (!b) return;
      const action = b.dataset.drawerAction;
      if (action === 'more') {
        closeDrawer();
        const rowBtn = document.querySelector('#accBody tr[data-uid="' + CSS.escape(String(uid)) + '"] button[data-a="more"]');
        if (rowBtn && window.WBAccountActions) window.WBAccountActions.menu(rowBtn, uid);
        return;
      }
      if (window.WBAccountActions && typeof window.WBAccountActions.run === 'function') {
        window.WBAccountActions.run(action, uid, b);
      }
    });
    setTimeout(() => veil.querySelector('[data-close]')?.focus(), 0);
  }

  function initNav() {
    const rail = $('navDrawer');
    const btn = $('navBtn');
    const veil = $('navVeil');
    const main = document.querySelector('.main');
    const mobile = matchMedia('(max-width: 1000px)');
    const setClosedState = () => {
      if (rail) rail.classList.remove('open');
      if (veil) veil.classList.remove('on');
      if (btn) btn.setAttribute('aria-expanded', 'false');
      if (mobile.matches) setInert(rail, true); else setInert(rail, false);
      setInert(main, false);
    };
    const close = (restore = true) => {
      const hadFocus = !!(rail && rail.contains(document.activeElement));
      setClosedState();
      if (restore && hadFocus && btn) btn.focus({ preventScroll: true });
    };
    const open = () => {
      if (!rail) return;
      rail.classList.add('open');
      if (veil) veil.classList.add('on');
      if (btn) btn.setAttribute('aria-expanded', 'true');
      setInert(rail, false);
      const first = rail.querySelector('a');
      if (first) first.focus({ preventScroll: true });
      setInert(main, true);
    };
    setClosedState();
    if (btn) btn.addEventListener('click', () => rail.classList.contains('open') ? close() : open());
    if (veil) veil.addEventListener('click', () => close());
    if (rail) rail.addEventListener('click', ev => { if (ev.target.closest('a')) close(true); });
    document.addEventListener('keydown', ev => {
      if (ev.key === 'Escape') {
        if ($('accountDrawerVeil')) closeDrawer();
        else close();
      }
    });
    mobile.addEventListener?.('change', () => close(true));
  }

  function initAccountDrawer() {
    const body = $('accBody');
    if (!body) return;
    body.addEventListener('click', ev => {
      const detail = ev.target.closest('[data-a="detail"]');
      if (detail) {
        const tr = detail.closest('tr[data-uid]');
        const uid = detail.dataset.u || (tr && tr.dataset.uid) || '';
        if (uid) openDrawer(uid);
        return;
      }
      if (ev.target.closest('button,a,input,select,textarea')) return;
      const tr = ev.target.closest('tr[data-uid]');
      if (tr) openDrawer(tr.dataset.uid);
    });
  }

  const mobileMQ = matchMedia('(max-width: 1000px)');
  const SHORT_LABEL = { '成功 / 失败': '成功/失败', '支持的思考档位': '档位', '上下文长度': '上下文', '最大输出': '输出', '积分倍率': '倍率', '均延迟': '延迟', '均速率': '速率' };
  const pendingTables = new Set();
  let labelPending = false;
  function thLabel(th) {
    let text = '';
    for (const node of th.childNodes) if (node.nodeType === 3) text += node.nodeValue;
    return text.replace(/\s+/g, ' ').trim();
  }
  function labelTable(table) {
    if (!table || !table.tHead || !table.tHead.rows.length) return;
    table.setAttribute('role', 'table');
    table.tHead.setAttribute('role', 'rowgroup');
    const labels = [];
    for (const th of table.tHead.rows[table.tHead.rows.length - 1].cells) {
      labels.push(thLabel(th));
      th.setAttribute('scope', 'col');
      th.setAttribute('role', 'columnheader');
    }
    for (const body of table.tBodies) {
      body.setAttribute('role', 'rowgroup');
      for (const tr of body.rows) {
        tr.setAttribute('role', 'row');
        let col = 0;
        for (const cell of tr.cells) {
          cell.setAttribute('role', cell.tagName === 'TH' ? 'rowheader' : 'cell');
          const span = cell.colSpan > 1 ? cell.colSpan : 1;
          const full = span === 1 ? (labels[col] || '') : '';
          const label = SHORT_LABEL[full] || full;
          if (label) cell.setAttribute('data-l', label); else cell.removeAttribute('data-l');
          col += span;
        }
      }
    }
  }
  function shortenActLabels(root = document) {
    if (!mobileMQ.matches) return;
    root.querySelectorAll('.acc .acts button').forEach(button => {
      const text = (button.textContent || '').trim();
      if (text.length <= 3) return;
      if (!button.title) button.title = text;
      button.textContent = ({ '暂停选号': '暂停', '恢复选号': '恢复' })[text] || text.slice(0, 2);
    });
  }
  function labelTables() {
    if (!mobileMQ.matches) return;
    document.querySelectorAll('table').forEach(labelTable);
    shortenActLabels();
  }
  function flushLabels() {
    labelPending = false;
    if (!mobileMQ.matches) { pendingTables.clear(); return; }
    for (const table of Array.from(pendingTables)) if (table && table.isConnected) labelTable(table);
    shortenActLabels();
    pendingTables.clear();
  }
  function collectTables(mutations) {
    if (!mobileMQ.matches) return;
    for (const mutation of mutations) {
      if (mutation.target && mutation.target.closest) {
        const table = mutation.target.closest('table');
        if (table) pendingTables.add(table);
      }
      for (const node of mutation.addedNodes || []) {
        if (node.nodeType !== 1) continue;
        if (node.tagName === 'TABLE') pendingTables.add(node);
        if (node.closest && node.closest('table')) pendingTables.add(node.closest('table'));
        if (node.querySelectorAll) node.querySelectorAll('table').forEach(table => pendingTables.add(table));
      }
    }
    if (pendingTables.size && !labelPending) {
      labelPending = true;
      setTimeout(flushLabels, 0);
    }
  }
  function initMobileLabels() {
    labelTables();
    mobileMQ.addEventListener?.('change', labelTables);
    new MutationObserver(collectTables).observe(document.body, { childList: true, subtree: true });
  }

  function initWorkspaceIcons() {
    document.querySelectorAll('.workspace-link[data-workspace]').forEach(link => {
      const host = link.querySelector('.ws-ico');
      if (host && !host.firstChild) host.innerHTML = icon(link.dataset.workspace, 18);
      const label = link.querySelector('.ws-label');
      if (label && !link.title) link.title = String(label.textContent || '').trim();
    });
  }

  function initHeaderHints() {
    document.querySelectorAll('.box > header h3 .hint').forEach(el => {
      if (!el.title) el.title = String(el.textContent || '').trim();
    });
  }

  function initNavBadge() {
    const link = document.querySelector('.workspace-link[data-workspace="accounts"]');
    if (!link) return;
    const update = d => {
      const n = (Number(d && d.needs_relogin) || 0) + (Number(d && d.disabled) || 0);
      let badge = link.querySelector('.ws-badge');
      if (n > 0) {
        if (!badge) {
          badge = document.createElement('span');
          badge.className = 'ws-badge';
          link.appendChild(badge);
        }
        badge.textContent = String(n);
        link.setAttribute('aria-label', '账号，' + n + ' 项需要处理');
        link.title = '账号，' + n + ' 项需要处理';
      } else {
        if (badge) badge.remove();
        link.removeAttribute('aria-label');
        link.title = '账号';
      }
    };
    window.addEventListener('wb:overview', ev => update(ev.detail || {}));
    if (window.WBOverview) update(window.WBOverview);
  }

  function init() {
    initNav();
    initAccountDrawer();
    initMobileLabels();
    initHeaderHints();
    initWorkspaceIcons();
    initNavBadge();
  }
  if (document.readyState === 'loading') document.addEventListener('DOMContentLoaded', init, { once: true });
  else init();
})();
