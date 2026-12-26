import { $, esc } from './core/dom.js';
import { ago, fmtCompact, dur, parseAPITime } from './core/format.js';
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
  let openDrawerUid = null;

  function closeDrawer(restore = true) {
    const veil = $('accountDrawerVeil');
    if (veil) {
      if (drawerTrap) veil.removeEventListener('keydown', drawerTrap);
      veil.remove();
    }
    drawerTrap = null;
    openDrawerUid = null;
    const stillLocked = !!document.querySelector('.confirm-veil, .veil.on, .model-drawer-veil.open');
    const stillInert = !!document.querySelector('.confirm-veil, .model-drawer-veil.open');
    if (!stillInert) setInert(document.querySelector('.app-shell'), false);
    if (!stillLocked) document.documentElement.classList.remove('lock');
    if (restore && drawerReturnFocus && typeof drawerReturnFocus.focus === 'function') drawerReturnFocus.focus({ preventScroll: true });
    drawerReturnFocus = null;
  }

  function drawerStatusTag(s) {
    return '<span class="tag ' + stateClass(s) + '">' + esc(stateOf(s)) + '</span>';
  }

  function drawerRealmTag(s) {
    const gl = s && s.realm === 'global';
    return '<span class="realm-tag ' + (gl ? 'realm-global' : 'realm-cn') + '">' + (gl ? 'Global' : 'CN') + '</span>';
  }

  function drawerGrid(items) {
    return '<dl class="drawer-grid">' + items.map(x => {
      const value = x[1] == null || x[1] === '' ? '—' : esc(String(x[1]));
      return '<div><dt>' + esc(x[0]) + '</dt><dd>' + value + '</dd></div>';
    }).join('') + '</dl>';
  }

  function drawerItems(uid) {
    if (window.WBAccountActions && typeof window.WBAccountActions.items === 'function') {
      try { return window.WBAccountActions.items(uid) || []; } catch (_) {}
    }
    return [];
  }

  function drawerRateHtml(uid) {
    if (window.WBAccountActions && typeof window.WBAccountActions.rateLimitHtml === 'function') {
      try { return window.WBAccountActions.rateLimitHtml(uid) || ''; } catch (_) {}
    }
    return '';
  }

  function drawerContentHtml(s, uid) {
    const tu = s.token_usage || {};
    const buckets = Array.isArray(s.credits_expiry_buckets) ? s.credits_expiry_buckets : [];
    const costs = Array.isArray(s.model_costs) ? s.model_costs : [];
    const rateHtml = drawerRateHtml(uid);
    const atMs = parseAPITime(s.access_token_expires_at);
    const atText = atMs ? (atMs > Date.now() ? '剩余 ' + dur(Math.round((atMs - Date.now()) / 1000)) : '已过期') : '—';
    const errText = s.last_error || (s.last_err && !String(s.last_err).startsWith('0001-') ? s.last_err : '');
    const ciLabels = { ok: '成功', already: '已签', error: '失败' };
    const kaLabels = { renewed: '已续期', skipped_fresh: '未临期跳过', skipped_rt_dead: 'RT 已失效跳过', error: '失败' };
    const heartbeat = [
      ['签到', s.last_checkin_at ? ago(s.last_checkin_at) + (s.last_checkin_status ? ' · ' + (ciLabels[s.last_checkin_status] || s.last_checkin_status) : '') : '—'],
      ['余额', s.last_balance_at ? ago(s.last_balance_at) : '—'],
      ['保活', s.last_keepalive_at ? ago(s.last_keepalive_at) + (s.last_keepalive_status ? ' · ' + (kaLabels[s.last_keepalive_status] || s.last_keepalive_status) : '') : '—'],
      ['任务', s.last_task_at ? ago(s.last_task_at) + (s.last_task_summary ? ' · ' + s.last_task_summary : '') : '—'],
    ];
    const overview = [
      ['积分', s.credits_total === -1 ? '不限量' : fmtCompact(s.credits) + (s.credits_total > 0 ? ' / ' + fmtCompact(s.credits_total) : '')],
      ['最近成功', s.last_success ? ago(s.last_success) : '—'],
      ['成功 / 失败', fmtCompact(s.success_count) + ' 成功 / ' + fmtCompact(s.err_total) + ' 失败'],
      ['窗口用量', fmtCompact(tu.request_count) + ' 次 · ' + fmtCompact(tu.total_tokens) + ' token'],
      ['最近延迟', Number(tu.last_latency_ms) > 0 ? fmtCompact(tu.last_latency_ms) + ' ms' : '—'],
      ['最近速率', Number(tu.last_tokens_per_second) > 0 ? fmtCompact(tu.last_tokens_per_second) + ' tok/s' : '—'],
      ['在途', String(Number(s.in_flight) || 0)],
      ['最近错误', errText || '—'],
    ];
    const items = drawerItems(uid).slice().sort((a, b) => Number(!!a.danger) - Number(!!b.danger));
    const recovery = items.find(x => x.action === 'relogin') || items.find(x => x.action === 'revive') || items.find(x => x.action === 'resume');
    const actionButtons = items.map(item => {
      const cls = item === recovery ? 'xs soft' : (item.danger ? 'xs danger' : 'xs ghost');
      return '<button type="button" class="' + cls + '" data-drawer-action="' + esc(item.action || '') + '">' + esc(item.label || '') + '</button>';
    }).join('');

    return '<aside class="account-drawer" role="dialog" aria-modal="true" aria-labelledby="acctDrawerTitle">' +
      '<header><div class="drawer-title"><h3 id="acctDrawerTitle">' + esc(s.nickname || s.uid || '账号详情') + '</h3>' +
        '<div class="drawer-meta">' + drawerRealmTag(s) + drawerStatusTag(s) + '</div></div>' +
        '<button type="button" class="icon ghost drawer-close" data-close aria-label="关闭">' + icon('close', 16) + '</button></header>' +
      '<div class="drawer-body">' +
        '<div class="drawer-section"><h4>概况</h4>' + drawerGrid(overview) + '</div>' +
        (rateHtml ? '<div class="drawer-section"><h4>限流模型</h4>' + rateHtml + '</div>' : '') +
        '<div class="drawer-section"><h4>凭证</h4>' + drawerGrid([
          ['RT 状态', s.refresh_token_dead ? '已失效' : '有效'],
          ['AT 剩余时间', atText],
        ]) + '</div>' +
        '<div class="drawer-section"><h4>后台保号心跳</h4>' + drawerGrid(heartbeat) + '</div>' +
        (buckets.length ? '<div class="drawer-section"><h4>积分到期批次</h4>' + drawerGrid(buckets.slice(0, 10).map(b => [b.date || '—', fmtCompact(b.remain)])) + '</div>' : '') +
        (costs.length ? '<div class="drawer-section"><h4>实测单价（credits / 1K）</h4>' + drawerGrid(costs.slice(0, 10).map(c => [c.model || '—', Number(c.cost_per_1k) <= 0 ? '免费' : String(c.cost_per_1k)])) + '</div>' : '') +
      '</div>' +
      '<footer class="drawer-footer"><div class="drawer-actions">' + actionButtons + '</div></footer>' +
    '</aside>';
  }

  function renderDrawer(veil, s) {
    const oldBody = veil.querySelector('.drawer-body');
    const scrollTop = oldBody ? oldBody.scrollTop : 0;
    const active = document.activeElement;
    const focusAction = active && active.dataset ? active.dataset.drawerAction || '' : '';
    const focusClose = !!(active && active.hasAttribute && active.hasAttribute('data-close'));
    veil.innerHTML = drawerContentHtml(s, String(s.uid || ''));
    const body = veil.querySelector('.drawer-body');
    if (body) body.scrollTop = scrollTop;
    if (focusAction) {
      const target = Array.from(veil.querySelectorAll('[data-drawer-action]')).find(b => b.dataset.drawerAction === focusAction);
      if (target) target.focus({ preventScroll: true });
    } else if (focusClose) {
      const target = veil.querySelector('[data-close]');
      if (target) target.focus({ preventScroll: true });
    }
  }

  function openDrawer(uid) {
    const d = window.WBOverview || {};
    const s = (d.accounts || []).find(x => String(x.uid) === String(uid));
    if (!s) return;
    closeDrawer(false);
    drawerReturnFocus = document.activeElement;
    openDrawerUid = String(uid);
    const veil = document.createElement('div');
    veil.className = 'account-drawer-veil';
    veil.id = 'accountDrawerVeil';
    document.body.appendChild(veil);
    document.documentElement.classList.add('lock');
    setInert(document.querySelector('.app-shell'), true);
    renderDrawer(veil, s);
    drawerTrap = ev => {
      if (document.querySelector('.confirm-veil, .veil.on')) return;
      if (ev.key === 'Escape') { ev.preventDefault(); closeDrawer(); return; }
      if (ev.key !== 'Tab') return;
      const focusables = Array.from(veil.querySelectorAll('button:not([disabled]), a[href], input:not([disabled]), select:not([disabled]), textarea:not([disabled]), [tabindex]:not([tabindex="-1"])'));
      if (!focusables.length) return;
      const first = focusables[0], last = focusables[focusables.length - 1];
      if (ev.shiftKey && document.activeElement === first) { ev.preventDefault(); last.focus(); }
      else if (!ev.shiftKey && document.activeElement === last) { ev.preventDefault(); first.focus(); }
    };
    veil.addEventListener('keydown', drawerTrap);
    veil.addEventListener('click', ev => {
      if (ev.target === veil) { closeDrawer(); return; }
      if (ev.target.closest('[data-close]')) { closeDrawer(); return; }
      const b = ev.target.closest('[data-drawer-action]');
      if (!b) return;
      const action = b.dataset.drawerAction;
      const uid = openDrawerUid;
      const item = drawerItems(uid).find(x => x.action === action);
      if (action === 'relogin' || action === 'tasks') {
        closeDrawer(true);
        if (item && typeof item.onPick === 'function') { item.onPick(null); return; }
        if (window.WBAccountActions && typeof window.WBAccountActions.run === 'function') window.WBAccountActions.run(action, uid, null);
        return;
      }
      if (item && typeof item.onPick === 'function') { item.onPick(b); return; }
      if (window.WBAccountActions && typeof window.WBAccountActions.run === 'function') window.WBAccountActions.run(action, uid, b);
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
        if (document.querySelector('.confirm-veil, .veil.on, .ctx-pop')) return;
        if (document.querySelector('.model-drawer-veil.open')) return;
        if ($('accountDrawerVeil')) closeDrawer();
        else close();
      }
    });
    mobile.addEventListener?.('change', () => close(true));
  }

  function initAccountDrawer() {
    const body = $('accBody');
    if (!body) return;
    window.addEventListener('wb:overview', ev => {
      if (!openDrawerUid) return;
      const veil = $('accountDrawerVeil');
      if (!veil) return;
      const d = (ev && ev.detail) || window.WBOverview || {};
      const s = (d.accounts || []).find(x => String(x.uid) === String(openDrawerUid));
      if (!s) { closeDrawer(); return; }
      renderDrawer(veil, s);
    });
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
