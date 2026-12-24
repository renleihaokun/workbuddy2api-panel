export function niceTicks(max, count = 4) {
  const n = Math.max(1, Number(max) || 1);
  const intervals = Math.max(1, Number(count) || 4);
  const raw = n / intervals;
  const pow = Math.pow(10, Math.floor(Math.log10(raw)));
  const norm = raw / pow;
  let step = (norm <= 1 ? 1 : norm <= 2 ? 2 : norm <= 2.5 ? 2.5 : norm <= 5 ? 5 : 10) * pow;
  if (n <= intervals) step = Math.max(1, Math.ceil(raw));
  const ticks = [];
  for (let i = 0; i <= intervals; i++) ticks.push(step * i);
  return ticks;
}

export function fmtTimeTick(value) {
  const s = String(value == null ? '' : value);
  if (!s) return '';
  const m = /^(\d{4})-(\d{2})-(\d{2})T(\d{2})(?::(\d{2}))?/.exec(s);
  if (m) return m[2] + '-' + m[3] + ' ' + m[4] + ':' + (m[5] || '00');
  const d = new Date(s);
  if (Number.isNaN(d.getTime())) return s;
  const p = n => String(n).padStart(2, '0');
  return p(d.getMonth() + 1) + '-' + p(d.getDate()) + ' ' + p(d.getHours()) + ':' + p(d.getMinutes());
}
