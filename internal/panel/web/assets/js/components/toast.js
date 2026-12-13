import { shortErr } from '../core/dom.js';

const MAX_TOASTS = 3;

/** Queue a compact, dismissible status message in the panel toast region. */
export function toast(message, cls) {
  const host = document.getElementById('toasts');
  if (!host) return;
  const text = shortErr(message, 240);
  const kind = cls === 'err' ? 'err' : (cls === 'ok' ? 'ok' : '');
  const now = Date.now();
  const duplicate = [...host.children].find(el =>
    el.dataset.text === text && now - Number(el.dataset.at || 0) < 2000);
  if (duplicate) {
    const count = (Number(duplicate.dataset.count) || 1) + 1;
    duplicate.dataset.count = count;
    duplicate.dataset.at = now;
    let badge = duplicate.querySelector('.tst-n');
    if (!badge) {
      badge = document.createElement('span');
      badge.className = 'tst-n';
      duplicate.appendChild(badge);
    }
    badge.textContent = '×' + count;
    return;
  }
  const el = document.createElement('div');
  el.className = 'tst ' + kind;
  el.dataset.text = text;
  el.dataset.at = now;
  el.dataset.count = '1';
  el.setAttribute('role', kind === 'err' ? 'alert' : 'status');
  const textEl = document.createElement('span');
  textEl.className = 'tst-msg';
  textEl.textContent = text;
  const close = document.createElement('button');
  close.type = 'button';
  close.className = 'tst-x';
  close.setAttribute('aria-label', '关闭提示');
  close.textContent = '×';
  el.append(textEl, close);
  let timer = null;
  const kill = () => {
    if (!el.isConnected) return;
    el.classList.add('out');
    setTimeout(() => el.remove(), 180);
  };
  const arm = ms => {
    clearTimeout(timer);
    timer = setTimeout(kill, ms);
  };
  close.addEventListener('click', kill);
  el.addEventListener('mouseenter', () => clearTimeout(timer));
  el.addEventListener('mouseleave', () => arm(1800));
  arm(kind === 'err' ? 8000 : 3200);
  host.appendChild(el);
  while (host.children.length > MAX_TOASTS) host.firstElementChild.remove();
}
