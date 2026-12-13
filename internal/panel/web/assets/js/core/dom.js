/**
 * Small DOM and async helpers shared by the panel modules.
 * Keep this file dependency-free so it can be imported by every page.
 */
export const $ = id => document.getElementById(id);
export const $$ = (selector, root = document) => Array.from(root.querySelectorAll(selector));

export function esc(value) {
  return String(value == null ? '' : value)
    .replace(/&/g, '&amp;')
    .replace(/</g, '&lt;')
    .replace(/>/g, '&gt;')
    .replace(/"/g, '&quot;')
    .replace(/'/g, '&#39;');
}

export function shortErr(msg, max = 140) {
  const s = String(msg == null ? '' : msg)
    .replace(/<[^>]*>/g, ' ')
    .replace(/<[^>]*$/, ' ')
    .replace(/\s+/g, ' ')
    .trim();
  return s.length > max ? s.slice(0, max - 1) + '…' : s;
}

export function setBusy(btn, label) {
  if (!btn) return () => {};
  const prevText = btn.textContent;
  btn.disabled = true;
  btn.setAttribute('aria-busy', 'true');
  if (label) btn.textContent = label;
  return function done(nextLabel) {
    btn.disabled = false;
    btn.removeAttribute('aria-busy');
    btn.textContent = nextLabel == null ? prevText : nextLabel;
  };
}

export function delayMs(ms) {
  return new Promise(resolve => setTimeout(resolve, ms));
}

export async function pollUntilIdle(fetchFn, isRunning, onTick, opts = {}) {
  const interval = opts.interval || 1200;
  const maxAttempts = opts.maxAttempts || 240;
  for (let i = 0; i < maxAttempts; i++) {
    await delayMs(interval);
    const data = await fetchFn();
    if (onTick) onTick(data);
    if (!isRunning(data)) return data;
  }
  return await fetchFn();
}
