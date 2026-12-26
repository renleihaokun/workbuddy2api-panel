(function () {
  'use strict';
  let openMenu = null;
  let menuAnchor = null;
  let menuCloseHandler = null;

  function closeMenu() {
    if (!openMenu) return;
    const node = openMenu;
    const restore = node.contains(document.activeElement);
    openMenu = null;
    node.remove();
    if (menuAnchor) menuAnchor.setAttribute('aria-expanded', 'false');
    if (restore && menuAnchor) menuAnchor.focus({ preventScroll: true });
    menuAnchor = null;
    document.removeEventListener('pointerdown', onAway, true);
    document.removeEventListener('keydown', onKey, true);
    if (typeof menuCloseHandler === 'function') {
      try { menuCloseHandler(); } catch (_) {}
    }
  }

  function onAway(ev) {
    if (openMenu && !openMenu.contains(ev.target)) closeMenu();
  }

  function onKey(ev) {
    if (!openMenu) return;
    if (ev.key === 'Escape') {
      ev.preventDefault();
      ev.stopPropagation();
      closeMenu();
      return;
    }
    if (!['ArrowDown', 'ArrowUp', 'Home', 'End'].includes(ev.key)) return;
    const buttons = Array.from(openMenu.querySelectorAll('button[role="menuitem"]'));
    if (!buttons.length) return;
    ev.preventDefault();
    const at = buttons.indexOf(document.activeElement);
    let next = at;
    if (ev.key === 'Home') next = 0;
    else if (ev.key === 'End') next = buttons.length - 1;
    else if (ev.key === 'ArrowDown') next = (at + 1 + buttons.length) % buttons.length;
    else next = (at - 1 + buttons.length) % buttons.length;
    buttons[next].focus();
  }

  function menu(anchor, items) {
    closeMenu();
    if (!anchor || !Array.isArray(items) || !items.length) return;
    const pop = document.createElement('div');
    pop.className = 'ctx-pop';
    pop.setAttribute('role', 'menu');
    pop.innerHTML = items.map((item, i) =>
      '<button type="button" role="menuitem" data-i="' + i + '"' +
      (item.danger ? ' class="danger"' : '') + '>' + String(item.label || '') + '</button>'
    ).join('');
    const r = anchor.getBoundingClientRect();
    const width = 190;
    const left = Math.max(8, Math.min(window.innerWidth - width - 8, r.right - width));
    pop.style.width = width + 'px';
    pop.style.left = left + 'px';
    pop.style.maxHeight = Math.max(80, window.innerHeight - 16) + 'px';
    pop.style.overflowY = 'auto';
    document.body.appendChild(pop);
    const menuHeight = Math.min(pop.getBoundingClientRect().height, window.innerHeight - 16);
    const top = Math.max(8, Math.min(r.bottom + 6, window.innerHeight - menuHeight - 8));
    pop.style.top = top + 'px';
    openMenu = pop;
    menuAnchor = anchor;
    anchor.setAttribute('aria-haspopup', 'menu');
    anchor.setAttribute('aria-expanded', 'true');
    pop.addEventListener('click', ev => {
      const b = ev.target.closest('button[data-i]');
      if (!b) return;
      const item = items[Number(b.dataset.i)];
      closeMenu();
      if (item && typeof item.onPick === 'function') item.onPick();
    });
    document.addEventListener('pointerdown', onAway, true);
    document.addEventListener('keydown', onKey, true);
    setTimeout(() => { const first = pop.querySelector('button[role="menuitem"]'); if (first) first.focus(); }, 0);
  }

  function confirmBox(opts) {
    opts = opts || {};
    const previousFocus = document.activeElement;
    const appShell = document.querySelector('.app-shell');
    return new Promise(resolve => {
      const veil = document.createElement('div');
      veil.className = 'veil confirm-veil';
      veil.innerHTML =
        '<div class="dlg sm" role="dialog" aria-modal="true" aria-labelledby="confirmTitle" aria-describedby="confirmCopy">' +
        '<header><h3 id="confirmTitle"></h3></header>' +
        '<div class="body"><div class="hint confirm-copy" id="confirmCopy"></div></div>' +
        '<footer><span class="grow"></span><button type="button" data-no>取消</button>' +
        '<button type="button" class="primary" data-yes>确认</button></footer></div>';
      const title = veil.querySelector('#confirmTitle');
      const copy = veil.querySelector('.confirm-copy');
      const yes = veil.querySelector('[data-yes]');
      const no = veil.querySelector('[data-no]');
      title.textContent = opts.title || '确认操作';
      copy.textContent = opts.body || '';
      yes.textContent = opts.confirmText || '确认';
      if (opts.danger) yes.classList.add('danger');
      document.body.appendChild(veil);
      document.documentElement.classList.add('lock');
      if (appShell) { appShell.inert = true; appShell.setAttribute('aria-hidden', 'true'); }
      const finish = value => {
        veil.remove();
        const stillLocked = !!document.querySelector('.account-drawer-veil, .model-drawer-veil.open, .veil.on, .confirm-veil');
        const stillInert = !!document.querySelector('.account-drawer-veil, .model-drawer-veil.open, .confirm-veil');
        if (!stillLocked) document.documentElement.classList.remove('lock');
        document.removeEventListener('keydown', onDialogKey, true);
        if (appShell && !stillInert) { appShell.inert = false; appShell.removeAttribute('aria-hidden'); }
        if (previousFocus && typeof previousFocus.focus === 'function') previousFocus.focus({ preventScroll: true });
        resolve(value);
      };
      const onDialogKey = ev => {
        if (ev.key === 'Escape') { ev.preventDefault(); ev.stopPropagation(); finish(false); return; }
        if (ev.key === 'Enter' && document.activeElement === yes) { ev.preventDefault(); finish(true); return; }
        if (ev.key !== 'Tab') return;
        const focusables = [no, yes];
        const first = focusables[0], last = focusables[focusables.length - 1];
        if (ev.shiftKey && document.activeElement === first) { ev.preventDefault(); last.focus(); }
        else if (!ev.shiftKey && document.activeElement === last) { ev.preventDefault(); first.focus(); }
      };
      yes.addEventListener('click', () => finish(true));
      no.addEventListener('click', () => finish(false));
      veil.addEventListener('click', ev => { if (ev.target === veil) finish(false); });
      document.addEventListener('keydown', onDialogKey, true);
      setTimeout(() => (opts.danger ? no : yes).focus(), 0);
    });
  }

  window.WBControls = {
    menu,
    confirm: confirmBox,
    hasOpenMenu: () => !!openMenu,
    onMenuClose(fn) { menuCloseHandler = fn; },
    closeMenu,
  };
})();
