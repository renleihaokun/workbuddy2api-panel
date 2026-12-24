import { esc } from '../core/dom.js';

const ICONS = {
  loading: '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.5"><circle cx="12" cy="12" r="8" opacity=".25"/><path d="M12 4a8 8 0 0 1 8 8" stroke-linecap="round"/></svg>',
  empty: '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.5"><rect x="4" y="5" width="16" height="14" rx="2"/><path d="M8 10h8M8 14h5"/></svg>',
  error: '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.5"><path d="M12 4 3.5 19h17L12 4Z" stroke-linejoin="round"/><path d="M12 9v4.5M12 16.5v.1" stroke-linecap="round"/></svg>',
};

/** 统一 loading / empty / error 状态块；title 和 desc 会转义，actionHtml 由调用方提供可信 HTML。 */
export function stateBlock({ kind = 'empty', title = '', desc = '', actionHtml = '' } = {}) {
  const k = kind === 'loading' || kind === 'error' ? kind : 'empty';
  const fallback = k === 'loading' ? '正在加载' : (k === 'error' ? '加载失败' : '暂无数据');
  const role = k === 'error' ? 'alert' : 'status';
  const live = k === 'loading' ? ' aria-live="polite"' : '';
  return '<div class="state-block state-' + k + '" role="' + role + '"' + live + '>' +
    '<div class="sb-icon" aria-hidden="true">' + ICONS[k] + '</div>' +
    '<div class="sb-title">' + esc(String(title || fallback)) + '</div>' +
    (desc ? '<div class="sb-desc">' + esc(String(desc)) + '</div>' : '') +
    (actionHtml ? '<div class="sb-action">' + actionHtml + '</div>' : '') +
  '</div>';
}
