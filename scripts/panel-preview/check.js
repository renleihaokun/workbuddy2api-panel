// 仅由 scripts/panel-preview/server.mjs 注入，产品代码不会加载。
(() => {
  'use strict';

  const errors = [];
  window.onerror = function (message, source, lineno, colno) {
    errors.push({
      type: 'error',
      message: String(message || 'unknown error'),
      source: String(source || ''),
      line: Number(lineno) || 0,
      col: Number(colno) || 0,
    });
  };
  window.addEventListener('unhandledrejection', ev => {
    const reason = ev && ev.reason;
    errors.push({
      type: 'unhandledrejection',
      message: String((reason && (reason.stack || reason.message)) || reason || 'unhandled rejection'),
    });
  });

  // ?theme=light|dark 先写入 localStorage，再刷新一次让 theme-init.js 在样式加载前生效。
  const current = new URL(location.href);
  const desired = current.searchParams.get('theme');
  if (desired === 'light' || desired === 'dark') {
    let stored = '';
    try { stored = localStorage.getItem('wb2api.theme') || ''; } catch (_) {}
    if (stored !== desired) {
      try { localStorage.setItem('wb2api.theme', desired); } catch (_) {}
      current.searchParams.delete('theme');
      const clean = current.pathname + current.search + current.hash;
      history.replaceState(null, '', clean);
      location.reload();
      return;
    }
    current.searchParams.delete('theme');
    history.replaceState(null, '', current.pathname + current.search + current.hash);
  }

  function cssEscape(value) {
    if (window.CSS && typeof window.CSS.escape === 'function') return window.CSS.escape(value);
    return String(value).replace(/[^a-zA-Z0-9_-]/g, ch => '\\' + ch);
  }

  function selectorFor(el) {
    if (!el || !el.tagName) return '';
    if (el.id) return '#' + cssEscape(el.id);
    let out = el.tagName.toLowerCase();
    const classes = Array.from(el.classList || []).slice(0, 3);
    for (const cls of classes) out += '.' + cssEscape(cls);
    for (const attr of ['data-uid', 'data-a', 'data-realm', 'data-subview', 'name']) {
      if (el.hasAttribute(attr)) {
        out += '[' + attr + '="' + cssEscape(el.getAttribute(attr) || '') + '"]';
        break;
      }
    }
    return out;
  }

  function isVisible(el) {
    if (!el || !el.isConnected) return false;
    const style = getComputedStyle(el);
    if (style.display === 'none' || style.visibility === 'hidden' || Number(style.opacity) === 0) return false;
    const rect = el.getBoundingClientRect();
    return rect.width > 0 && rect.height > 0;
  }

  function clippedByAncestor(el) {
    for (let parent = el.parentElement; parent && parent !== document.body; parent = parent.parentElement) {
      const ox = getComputedStyle(parent).overflowX;
      if (ox === 'auto' || ox === 'scroll' || ox === 'hidden' || ox === 'clip') return true;
    }
    return false;
  }

  function collectOverflow() {
    const width = window.innerWidth;
    const offenders = [];
    const all = document.querySelectorAll('body *');
    for (const el of all) {
      if (el.id === '__preview_report' || !isVisible(el) || clippedByAncestor(el)) continue;
      const rect = el.getBoundingClientRect();
      if (rect.right > width + 1) {
        offenders.push({
          selector: selectorFor(el),
          right: Math.round(rect.right * 10) / 10,
          width: Math.round(rect.width * 10) / 10,
        });
        if (offenders.length >= 10) break;
      }
    }
    return {
      overflow: document.documentElement.scrollWidth > width,
      scrollWidth: document.documentElement.scrollWidth,
      offenders,
    };
  }

  function collectMissingTogglePressed() {
    const out = [];
    const selector = '.vtabs button, .seg button, .tabs button, .chip, button[aria-pressed]';
    for (const btn of document.querySelectorAll(selector)) {
      if (!isVisible(btn) || btn.hasAttribute('aria-pressed')) continue;
      out.push(selectorFor(btn));
      if (out.length >= 10) break;
    }
    return out;
  }

  function collectUnlabeledButtons() {
    const out = [];
    for (const btn of document.querySelectorAll('button')) {
      if (!isVisible(btn)) continue;
      const text = String(btn.textContent || '').replace(/\s+/g, ' ').trim();
      const aria = btn.getAttribute('aria-label');
      if (!text && !aria) {
        out.push(selectorFor(btn));
        if (out.length >= 10) break;
      }
    }
    return out;
  }

  function runChecks() {
    const overflow = collectOverflow();
    const unlabeledButtons = collectUnlabeledButtons();
    const missingTogglePressed = collectMissingTogglePressed();
    const report = {
      ok: !overflow.overflow && overflow.offenders.length === 0 && unlabeledButtons.length === 0 && missingTogglePressed.length === 0 && errors.length === 0,
      url: location.href,
      viewport: { width: window.innerWidth, height: window.innerHeight },
      theme: document.documentElement.getAttribute('data-theme') || 'auto',
      overflow: overflow.overflow,
      scrollWidth: overflow.scrollWidth,
      offenders: overflow.offenders,
      unlabeledButtons,
      missingTogglePressed,
      errors: errors.slice(0, 10),
    };
    let pre = document.getElementById('__preview_report');
    if (!pre) {
      pre = document.createElement('pre');
      pre.id = '__preview_report';
      pre.hidden = true;
      document.body.appendChild(pre);
    }
    pre.textContent = JSON.stringify(report);
  }

  function schedule() {
    window.setTimeout(runChecks, 3000);
  }
  if (document.readyState === 'complete') schedule();
  else window.addEventListener('load', schedule, { once: true });
})();
