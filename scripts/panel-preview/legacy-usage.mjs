// 只读扫描 legacy.css / legacy-mobile.css：列出在 v8 HTML/JS 中找不到任何类名/id 的规则候选。
// 不自动删除；动态拼接类名、跨文件生成或拿不准的规则需要人工复核。
import fs from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

const HERE = path.dirname(fileURLToPath(import.meta.url));
const REPO = path.resolve(HERE, '..', '..');
const CSS_FILES = [
  'internal/panel/web/assets/styles/legacy.css',
  'internal/panel/web/assets/styles/legacy-mobile.css',
];
const JS_ROOT = path.join(REPO, 'internal/panel/web/assets/js');
const SOURCE_FILES = [
  'internal/panel/web/index.html',
  ...walk(JS_ROOT).filter(file => file.endsWith('.js')).map(file => path.relative(REPO, file)),
];

function walk(dir) {
  const out = [];
  for (const entry of fs.readdirSync(dir, { withFileTypes: true })) {
    const full = path.join(dir, entry.name);
    if (entry.isDirectory()) out.push(...walk(full));
    else out.push(full);
  }
  return out;
}

function stripComments(css) {
  return css.replace(/\/\*[\s\S]*?\*\//g, comment => comment.replace(/[^\n]/g, ''));
}

function findClose(css, open, line) {
  let depth = 1;
  let i = open + 1;
  let currentLine = line;
  while (i < css.length && depth > 0) {
    if (css[i] === '\n') currentLine++;
    if (css[i] === '{') depth++;
    else if (css[i] === '}') depth--;
    i++;
  }
  return { close: i - 1, line: currentLine };
}

function parseRules(css, startLine = 1) {
  const out = [];
  let i = 0;
  let line = startLine;
  let prelude = '';
  let preludeLine = startLine;
  while (i < css.length) {
    const ch = css[i];
    if (ch === '\n') line++;
    if (ch === '{') {
      const selector = prelude.trim();
      const selectorLine = preludeLine;
      const openedLine = line;
      const { close, line: closeLine } = findClose(css, i, line);
      if (selector) {
        const nested = /^@(?:media|supports|layer|keyframes|-webkit-keyframes)\b/i.test(selector);
        if (nested) {
          out.push(...parseRules(css.slice(i + 1, close), openedLine));
        } else if (!selector.startsWith('@')) {
          out.push({ selector, line: selectorLine });
        }
      }
      i = close + 1;
      line = closeLine;
      prelude = '';
      continue;
    }
    if (ch === '}') {
      i++;
      prelude = '';
      continue;
    }
    if (!prelude.trim() && !/\s/.test(ch)) preludeLine = line;
    prelude += ch;
    i++;
  }
  return out;
}

function tokensOf(selector) {
  const classes = [...selector.matchAll(/\.(-?[_a-zA-Z]+[_a-zA-Z0-9-]*)/g)].map(m => m[1]);
  const ids = [...selector.matchAll(/#([_a-zA-Z][\w-]*)/g)].map(m => m[1]);
  return [...new Set([...classes, ...ids])];
}

function hasToken(source, token) {
  const escaped = token.replace(/[.*+?^${}()|[\]\\]/g, '\\$&');
  return new RegExp(`(^|[^A-Za-z0-9_-])${escaped}(?![A-Za-z0-9_-])`).test(source);
}

const sourceText = SOURCE_FILES.map(file => fs.readFileSync(path.join(REPO, file), 'utf8')).join('\n');
const candidates = [];
for (const file of CSS_FILES) {
  const css = stripComments(fs.readFileSync(path.join(REPO, file), 'utf8'));
  for (const rule of parseRules(css)) {
    const tokens = tokensOf(rule.selector);
    if (!tokens.length) continue;
    if (tokens.every(token => !hasToken(sourceText, token))) {
      candidates.push({ file, line: rule.line, selector: rule.selector, tokens });
    }
  }
}

const asJson = process.argv.includes('--json');
if (asJson) {
  process.stdout.write(JSON.stringify({ candidates }, null, 2) + '\n');
} else {
  console.log(`legacy 候选规则：${candidates.length}`);
  for (const item of candidates) {
    console.log(`- ${item.file}:${item.line} ${item.selector}  [${item.tokens.join(', ')}]`);
  }
  if (!candidates.length) console.log('没有找到可自动判定的未使用规则。');
}
