import { esc } from '../core/dom.js';
import { fmtCompact } from '../core/format.js';
import { stateBlock } from '../components/state.js';
import { niceTicks, fmtTimeTick } from './axis.js';

/** Draw the overview's request bars + token line as a small dependency-free SVG. */
export function renderTrendChart(host, points, options = {}) {
  if (!host) return { points: 0, note: '—' };
  const pts = Array.isArray(points) ? points.slice(-168) : [];
  if (!pts.length) {
    host.innerHTML = stateBlock({ kind: 'empty', title: '还没有用量数据', desc: '发起一次对话后再刷新。' });
    return { points: 0, note: '—' };
  }
  const width = 1000;
  const height = 240;
  const left = 48;
  const right = 48;
  const top = 18;
  const bottom = 34;
  const innerW = width - left - right;
  const innerH = height - top - bottom;
  const maxReq = Math.max(1, ...pts.map(p => Number(p.requests) || 0));
  const maxTok = Math.max(1, ...pts.map(p => Number(p.total_tokens) || 0));
  const reqTicks = niceTicks(maxReq, 4);
  const tokTicks = niceTicks(maxTok, 4);
  const reqMax = Math.max(1, reqTicks[reqTicks.length - 1]);
  const tokMax = Math.max(1, tokTicks[tokTicks.length - 1]);
  const barWidth = Math.max(2, innerW / pts.length * .55);
  const x = i => left + (pts.length === 1 ? innerW / 2 : innerW * i / (pts.length - 1));
  const yReq = value => top + innerH - (Number(value) || 0) / reqMax * innerH;
  const yTok = value => top + innerH - (Number(value) || 0) / tokMax * innerH;
  const hitW = Math.max(8, innerW / pts.length);
  let out = '<svg viewBox="0 0 ' + width + ' ' + height + '" role="img" aria-label="最近 7 天请求与 token 趋势">';

  for (let i = 0; i <= 4; i++) {
    const y = top + innerH * i / 4;
    out += '<line x1="' + left + '" y1="' + y.toFixed(1) + '" x2="' + (width - right) + '" y2="' + y.toFixed(1) + '" stroke="var(--rule)" stroke-width="1"/>';
  }
  reqTicks.forEach((v, i) => {
    const y = top + innerH - innerH * i / 4;
    out += '<text class="tk" x="' + (left - 8) + '" y="' + (y + 4).toFixed(1) + '" text-anchor="end">' + esc(String(Math.round(v))) + '</text>';
  });
  tokTicks.forEach((v, i) => {
    const y = top + innerH - innerH * i / 4;
    out += '<text class="tk" x="' + (width - right + 8) + '" y="' + (y + 4).toFixed(1) + '" text-anchor="start">' + esc(fmtCompact(v)) + '</text>';
  });

  pts.forEach((p, i) => {
    const bx = x(i) - barWidth / 2;
    out += '<rect x="' + bx.toFixed(1) + '" y="' + yReq(p.requests).toFixed(1) + '" width="' + barWidth.toFixed(1) + '" height="' + Math.max(1, top + innerH - yReq(p.requests)).toFixed(1) + '" fill="var(--chart-1)" opacity=".34"/>';
  });
  const line = pts.map((p, i) => x(i).toFixed(1) + ',' + yTok(p.total_tokens).toFixed(1)).join(' ');
  out += '<polyline points="' + line + '" fill="none" stroke="var(--chart-2)" stroke-width="2"/>';
  pts.forEach((p, i) => {
    out += '<circle cx="' + x(i).toFixed(1) + '" cy="' + yTok(p.total_tokens).toFixed(1) + '" r="2.4" fill="var(--chart-2)"/>';
  });

  const narrow = typeof window !== 'undefined' && Number(window.innerWidth) <= 420;
  const tickCount = pts.length === 1 ? 1 : (narrow ? 2 : 5);
  for (let k = 0; k < tickCount; k++) {
    const idx = tickCount === 1 ? 0 : Math.round((pts.length - 1) * k / (tickCount - 1));
    const p = pts[idx];
    const tx = x(idx);
    const anchor = idx === 0 ? 'start' : (idx === pts.length - 1 ? 'end' : 'middle');
    out += '<text class="tk" x="' + tx.toFixed(1) + '" y="' + (height - 9) + '" text-anchor="' + anchor + '">' + esc(fmtTimeTick(p.t)) + '</text>';
  }

  pts.forEach((p, i) => {
    const hx = Math.max(left, Math.min(width - right - hitW, x(i) - hitW / 2));
    const tip = fmtTimeTick(p.t) + ' · ' + fmtCompact(p.requests) + ' 请求 · ' + fmtCompact(p.total_tokens) + ' token';
    out += '<rect class="hit" x="' + hx.toFixed(1) + '" y="' + top + '" width="' + hitW.toFixed(1) + '" height="' + innerH + '" fill="transparent"><title>' + esc(tip) + '</title></rect>';
  });
  out += '</svg>';
  host.innerHTML = out;
  return { points: pts.length, note: '柱=请求 · 线=token', label: options.label || '' };
}
