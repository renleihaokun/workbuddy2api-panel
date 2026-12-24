// 只读解析 tokens.css，检查浅色/深色正文与状态色在 paper/canvas 上的对比度。
import fs from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

const HERE = path.dirname(fileURLToPath(import.meta.url));
const TOKENS = path.resolve(HERE, '..', '..', 'internal', 'panel', 'web', 'assets', 'styles', 'tokens.css');
const css = fs.readFileSync(TOKENS, 'utf8').replace(/\r\n/g, '\n');

function blockAfter(marker, endToken = '\n}') {
  const start = css.indexOf(marker);
  if (start < 0) throw new Error('找不到 token 区块：' + marker);
  const end = css.indexOf(endToken, start);
  if (end < 0) throw new Error('token 区块未闭合：' + marker);
  return css.slice(start, end);
}
function vars(text) {
  const out = {};
  for (const m of text.matchAll(/--([\w-]+):\s*([^;]+);/g)) out[m[1]] = m[2].trim();
  return out;
}
function parseColor(value, backdrop) {
  const s = String(value || '').trim();
  let m = /^#([0-9a-f]{3})$/i.exec(s);
  if (m) return { r: parseInt(m[1][0] + m[1][0], 16), g: parseInt(m[1][1] + m[1][1], 16), b: parseInt(m[1][2] + m[1][2], 16), a: 1 };
  m = /^#([0-9a-f]{6})$/i.exec(s);
  if (m) return { r: parseInt(m[1].slice(0, 2), 16), g: parseInt(m[1].slice(2, 4), 16), b: parseInt(m[1].slice(4, 6), 16), a: 1 };
  m = /^rgba?\(([^)]+)\)$/i.exec(s);
  if (m) {
    const p = m[1].split(',').map(x => Number(x.trim()));
    const a = p.length > 3 ? p[3] : 1;
    if (backdrop && a < 1) return {
      r: p[0] * a + backdrop.r * (1 - a),
      g: p[1] * a + backdrop.g * (1 - a),
      b: p[2] * a + backdrop.b * (1 - a),
      a: 1,
    };
    return { r: p[0], g: p[1], b: p[2], a };
  }
  return null;
}
function lum(c) {
  const f = v => { v /= 255; return v <= 0.03928 ? v / 12.92 : Math.pow((v + 0.055) / 1.055, 2.4); };
  return 0.2126 * f(c.r) + 0.7152 * f(c.g) + 0.0722 * f(c.b);
}
function contrast(fg, bg) {
  const a = lum(fg), b = lum(bg);
  return (Math.max(a, b) + 0.05) / (Math.min(a, b) + 0.05);
}

const mediaStart = css.indexOf('@media (prefers-color-scheme: dark)');
const mediaBlock = mediaStart >= 0 ? css.slice(mediaStart) : '';
const themes = [
  ['light', vars(blockAfter(':root,\n:root:not([data-theme]),\n[data-theme="light"] {'))],
  ['dark (system)', vars(blockAfter(':root:not([data-theme]) {', '\n  }'))],
  ['dark (data-theme)', vars(blockAfter('[data-theme="dark"] {'))],
];
// dark (system) 的 blockAfter 从媒体查询内取；如果误取了顶部浅色选择器，则改用媒体块内位置。
if (!themes[1][1]['ink'] || themes[1][1]['ink'] === themes[0][1]['ink']) {
  const i = mediaBlock.indexOf(':root:not([data-theme]) {');
  if (i >= 0) themes[1][1] = vars(mediaBlock.slice(i, mediaBlock.indexOf('\n  }', i)));
}
const fgTokens = ['ink', 'ink-2', 'ink-3', 'accent', 'ok', 'warn', 'bad', 'info'];
const bgTokens = ['paper', 'canvas'];
let warnings = 0;
for (const [theme, v] of themes) {
  console.log('\n' + theme);
  for (const bgName of bgTokens) {
    const bg = parseColor(v[bgName]);
    if (!bg) { console.log('  跳过 ' + bgName + '：无法解析'); continue; }
    for (const fgName of fgTokens) {
      const fg = parseColor(v[fgName], bg);
      if (!fg) { console.log('  跳过 ' + fgName + '：无法解析'); continue; }
      const ratio = contrast(fg, bg);
      const ok = ratio >= 4.5;
      console.log(`  ${ok ? 'OK ' : 'WARN'} --${fgName} on --${bgName}: ${ratio.toFixed(2)}:1`);
      if (!ok) warnings++;
    }
  }
}
if (warnings) {
  console.error(`\n对比度警告：${warnings} 组低于 4.5:1`);
  process.exitCode = 1;
} else {
  console.log('\n全部组合 ≥ 4.5:1');
}
