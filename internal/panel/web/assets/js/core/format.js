/** Pure display formatters. No DOM access and no application state. */
export function realmLabel(realm) {
  if (realm === 'global') return 'Global';
  if (realm === 'cn' || realm == null || realm === '') return 'CN';
  return String(realm);
}

export function ago(value) {
  let ms;
  if (typeof value === 'number') ms = value;
  else if (value instanceof Date) ms = value.getTime();
  else {
    const text = String(value || '');
    if (!text || text.startsWith('0001-')) return '—';
    ms = Date.parse(text);
  }
  if (!Number.isFinite(ms) || ms <= 0) return '—';
  const seconds = (Date.now() - ms) / 1000;
  if (seconds < 0) return '刚刚';
  if (seconds < 60) return Math.floor(seconds) + ' 秒前';
  if (seconds < 3600) return Math.floor(seconds / 60) + ' 分钟前';
  if (seconds < 86400) return Math.floor(seconds / 3600) + ' 小时前';
  return Math.floor(seconds / 86400) + ' 天前';
}

export function shortUid(uid) {
  const s = String(uid || '');
  if (!s) return '—';
  return s.length > 14 ? s.slice(0, 8) + '…' + s.slice(-4) : s;
}

export function dur(seconds) {
  const sec = Math.max(0, Math.round(seconds));
  const h = Math.floor(sec / 3600);
  const m = Math.floor(sec % 3600 / 60);
  const s = sec % 60;
  return h ? h + '时' + String(m).padStart(2, '0') + '分'
    : m ? m + '分' + String(s).padStart(2, '0') + '秒'
      : s + '秒';
}

export function parseAPITime(value) {
  const text = String(value || '');
  if (!text || text.startsWith('0001-')) return 0;
  const ms = Date.parse(text);
  return Number.isFinite(ms) ? ms : 0;
}

export function fmtLocalDateTime(ms) {
  const d = new Date(ms);
  const p = n => String(n).padStart(2, '0');
  return d.getFullYear() + '-' + p(d.getMonth() + 1) + '-' + p(d.getDate()) + ' ' +
    p(d.getHours()) + ':' + p(d.getMinutes());
}

export function fmtStampShort(ts) {
  if (ts == null || ts === '') return '—';
  const d = new Date(ts);
  if (isNaN(d.getTime()) || d.getTime() <= 0) return '—';
  const p = n => String(n).padStart(2, '0');
  return p(d.getMonth() + 1) + '-' + p(d.getDate()) + ' ' +
    p(d.getHours()) + ':' + p(d.getMinutes()) + ':' + p(d.getSeconds());
}

export function trimFixed(value) {
  const s = String(value);
  if (!s.includes('.')) return s;
  return s.replace(/0+$/, '').replace(/\.$/, '');
}

export function fmtCompact(value) {
  const v = Number(value);
  if (!Number.isFinite(v)) return '—';
  if (Math.abs(v) >= 1e9) return (v / 1e9).toFixed(2).replace(/\.00$/, '') + 'B';
  if (Math.abs(v) >= 1e6) return (v / 1e6).toFixed(2).replace(/\.00$/, '') + 'M';
  if (Math.abs(v) >= 1e3) return (v / 1e3).toFixed(1).replace(/\.0$/, '') + 'K';
  return String(Math.round(v));
}

export function fmtTok(value) {
  if (value == null || value === '') return '—';
  const n = Number(value);
  if (!Number.isFinite(n)) return '—';
  if (n >= 1e12) return (n / 1e12).toFixed(2) + 'T';
  if (n >= 1e9) return (n / 1e9).toFixed(2) + 'B';
  if (n >= 1e6) return (n / 1e6).toFixed(2) + 'M';
  if (n >= 1e3) return (n / 1e3).toFixed(1) + 'k';
  return String(n);
}

export function fmtInt(value) {
  const n = Number(value || 0);
  if (!Number.isFinite(n)) return '0';
  return String(Math.round(n)).replace(/\B(?=(\d{3})+(?!\d))/g, ',');
}

export function fmtMs(ms) {
  const n = Number(ms || 0);
  if (!n) return '—';
  return n >= 1000 ? (n / 1000).toFixed(2) + 's' : Math.round(n) + 'ms';
}

export function fmtRate(rate) {
  return rate ? Number(rate).toFixed(1) + ' tok/s' : '—';
}

export function fmtCredit(value) {
  const n = Number(value || 0);
  if (!Number.isFinite(n)) return '—';
  const raw = trimFixed(n.toFixed(2));
  const parts = raw.split('.');
  parts[0] = parts[0].replace(/\B(?=(\d{3})+(?!\d))/g, ',');
  return parts.join('.');
}

export function fmtCreditCompact(value) {
  const n = Number(value || 0);
  if (!Number.isFinite(n)) return '—';
  if (Math.abs(n) >= 1e6) return fmtTok(n);
  return fmtCredit(n);
}

export function fmtCreditRatio(value, samples, tokens) {
  if (!samples || !tokens) return '—';
  const n = Number(value || 0);
  if (!Number.isFinite(n)) return '—';
  return trimFixed(n.toFixed(4)) + ' / 1M';
}

export function fmtPrice(value) {
  if (value == null || value === '') return '—';
  const n = Number(value);
  if (!Number.isFinite(n)) return '—';
  if (n === 0) return '0';
  if (n >= 1000) return (n / 1000).toFixed(1) + 'k';
  if (n >= 100) return trimFixed(n.toFixed(1));
  if (n >= 10) return trimFixed(n.toFixed(2));
  if (n >= 1) return trimFixed(n.toFixed(2));
  return trimFixed(n.toFixed(3));
}

export function fmtPctSigned(value) {
  const n = Number(value);
  if (!Number.isFinite(n)) return '—';
  return (n > 0 ? '+' : '') + trimFixed(n.toFixed(1)) + '%';
}

export function fmtModelRate(rate) {
  const s = String(rate || '').trim();
  return s ? 'x' + s : '—';
}

export function fmtMoney(value) {
  const n = Number(value || 0);
  if (!Number.isFinite(n)) return '—';
  const neg = n < 0;
  const parts = Math.abs(n).toFixed(2).split('.');
  const int = parts[0].replace(/\B(?=(\d{3})+(?!\d))/g, ',');
  return (neg ? '-' : '') + '￥' + int + '.' + parts[1];
}

export function fmtCoverage(coverage, unpriced) {
  const c = Math.max(0, Math.min(100, Number(coverage) || 0));
  const s = c.toFixed(1) + '%';
  if (Number(unpriced || 0) > 0 && s === '100.0%') return '99.99%';
  return s;
}

export function fmtShare(part, total) {
  const p = Number(part || 0);
  const t = Number(total || 0);
  if (!t) return '—';
  if (!p) return '0.0%';
  const value = p / t * 100;
  return value < 0.1 ? '<0.1%' : value.toFixed(1) + '%';
}

export function fmtShareValue(value) {
  const n = Number(value || 0);
  return n > 0 && n < 0.1 ? '<0.1%' : n.toFixed(1) + '%';
}
