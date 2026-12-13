import { esc } from '../core/dom.js';

function compact(value) {
  const n = Number(value);
  if (!Number.isFinite(n)) return '—';
  if (Math.abs(n) >= 1e9) return (n / 1e9).toFixed(2).replace(/\.00$/, '') + 'B';
  if (Math.abs(n) >= 1e6) return (n / 1e6).toFixed(2).replace(/\.00$/, '') + 'M';
  if (Math.abs(n) >= 1e3) return (n / 1e3).toFixed(1).replace(/\.0$/, '') + 'K';
  return String(Math.round(n));
}

/** Draw the overview's request bars + token line as a small dependency-free SVG. */
export function renderTrendChart(host, points, options = {}) {
  if (!host) return { points: 0, note: '—' };
  const pts = Array.isArray(points) ? points.slice(-168) : [];
  if (!pts.length) {
    host.innerHTML = '<div class="empty inline">还没有用量数据。</div>';
    return { points: 0, note: '—' };
  }
  const width = 1000;
  const height = 220;
  const left = 34;
  const right = 14;
  const top = 16;
  const bottom = 28;
  const innerW = width - left - right;
  const innerH = height - top - bottom;
  const maxReq = Math.max(1, ...pts.map(p => Number(p.requests) || 0));
  const maxTok = Math.max(1, ...pts.map(p => Number(p.total_tokens) || 0));
  const barWidth = Math.max(2, innerW / pts.length * .55);
  const x = i => left + (pts.length === 1 ? innerW / 2 : innerW * i / (pts.length - 1));
  const yReq = value => top + innerH - (Number(value) || 0) / maxReq * innerH;
  const yTok = value => top + innerH - (Number(value) || 0) / maxTok * innerH;
  let out = '<svg viewBox="0 0 ' + width + ' ' + height + '" role="img" aria-label="最近 7 天请求与 token 趋势">';
  for (let i = 0; i <= 4; i++) {
    const y = top + innerH * i / 4;
    out += '<line x1="' + left + '" y1="' + y + '" x2="' + (width - right) + '" y2="' + y + '" stroke="var(--rule)" stroke-width="1"/>';
  }
  pts.forEach((p, i) => {
    const bx = x(i) - barWidth / 2;
    out += '<rect x="' + bx.toFixed(1) + '" y="' + yReq(p.requests).toFixed(1) + '" width="' + barWidth.toFixed(1) + '" height="' + Math.max(1, top + innerH - yReq(p.requests)).toFixed(1) + '" fill="var(--chart-1)" opacity=".34"><title>' + esc((p.t || '') + ' · ' + compact(p.requests) + ' 请求') + '</title></rect>';
  });
  const line = pts.map((p, i) => x(i).toFixed(1) + ',' + yTok(p.total_tokens).toFixed(1)).join(' ');
  out += '<polyline points="' + line + '" fill="none" stroke="var(--chart-2)" stroke-width="2"/>';
  pts.forEach((p, i) => {
    out += '<circle cx="' + x(i).toFixed(1) + '" cy="' + yTok(p.total_tokens).toFixed(1) + '" r="2.4" fill="var(--chart-2)"><title>' + esc((p.t || '') + ' · ' + compact(p.total_tokens) + ' token') + '</title></circle>';
  });
  out += '<text x="' + left + '" y="' + (height - 8) + '" fill="var(--ink-3)" font-size="10" font-family="var(--mono)">' + esc(String(pts[0].t || '').slice(-11)) + '</text>';
  out += '<text x="' + (width - right) + '" y="' + (height - 8) + '" fill="var(--ink-3)" font-size="10" text-anchor="end" font-family="var(--mono)">' + esc(String(pts[pts.length - 1].t || '').slice(-11)) + '</text>';
  out += '</svg>';
  host.innerHTML = out;
  return { points: pts.length, note: pts.length + ' 个时间点 · 柱=请求 · 线=token', label: options.label || '' };
}
