import { $ } from '../core/dom.js';
import { stateBlock } from '../components/state.js';

(() => {
  'use strict';
  const form = $('cfgForm');
  if (!form) return;
  const q = $('cfgQ');
  const toc = document.querySelector('.cfg-toc');
  const empty = $('cfgSearchEmpty');
  const links = Array.from(document.querySelectorAll('.cfg-toc-link[data-cfg-target]'));
  const sections = links.map(a => document.getElementById(a.dataset.cfgTarget)).filter(Boolean);

  function setActive(id) {
    links.forEach(a => a.classList.toggle('on', a.dataset.cfgTarget === id));
  }

  function clearSearch() {
    form.querySelectorAll('.fld, .switch').forEach(el => { el.hidden = false; });
    sections.forEach(sec => { sec.hidden = false; });
    if (empty) empty.hidden = true;
    setActive(sections[0] ? sections[0].id : '');
  }

  function applySearch() {
    const needle = String(q && q.value || '').trim().toLowerCase();
    if (!needle) { clearSearch(); return; }
    let any = false;
    for (const sec of sections) {
      let secMatch = false;
      for (const field of sec.querySelectorAll('.fld, .switch')) {
        const label = field.querySelector('.lb');
        const input = field.querySelector('input, select, textarea');
        const hay = [label ? label.textContent : '', input ? input.name : ''].join(' ').toLowerCase();
        const hit = hay.includes(needle);
        field.hidden = !hit;
        if (hit) { secMatch = true; any = true; }
      }
      sec.hidden = !secMatch;
    }
    if (empty) {
      empty.hidden = any;
      if (!any) empty.innerHTML = stateBlock({ kind: 'empty', title: '没有匹配的配置项', desc: '换个关键词，或清空搜索查看全部配置。' });
    }
    if (any) {
      const first = sections.find(sec => !sec.hidden);
      if (first) setActive(first.id);
    }
  }

  if (q) q.addEventListener('input', applySearch);
  if (toc) toc.addEventListener('click', ev => {
    const b = ev.target.closest('[data-cfg-target]');
    if (!b) return;
    const sec = document.getElementById(b.dataset.cfgTarget);
    if (!sec) return;
    setActive(sec.id);
    sec.scrollIntoView({ behavior: 'smooth', block: 'start' });
  });

  if ('IntersectionObserver' in window && sections.length) {
    const visible = new Map();
    const io = new IntersectionObserver(entries => {
      for (const entry of entries) visible.set(entry.target.id, entry.isIntersecting ? entry.intersectionRatio : 0);
      if (q && q.value.trim()) return;
      let best = '';
      let bestRatio = -1;
      for (const sec of sections) {
        const ratio = visible.get(sec.id) || 0;
        if (ratio > bestRatio) { bestRatio = ratio; best = sec.id; }
      }
      if (best && bestRatio > 0) setActive(best);
    }, { rootMargin: '-120px 0px -55% 0px', threshold: [0, 0.1, 0.5, 1] });
    sections.forEach(sec => io.observe(sec));
  }
  clearSearch();
})();
