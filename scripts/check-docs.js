const fs = require('fs');
const path = require('path');
const root = path.resolve(__dirname, '..');
const read = (rel) => fs.readFileSync(path.join(root, rel), 'utf8');
const exists = (rel) => fs.existsSync(path.join(root, rel));
const plain = (s) => s.replace(/\r\n/g, '\n');

const failures = [];
const oks = [];
const ok = (msg) => oks.push(msg);
const fail = (msg) => failures.push(msg);
const check = (cond, msg) => (cond ? ok(msg) : fail(msg));

const readme = plain(read('README.md'));
let config;
try { config = JSON.parse(read('config.example.json')); }
catch (err) { fail('config.example.json 不是合法 JSON：' + err.message); }
if (config) {
  const main = read('cmd/server/main.go');
  const mobileCss = read('internal/panel/mobile.css');
  const mobileJs = read('internal/panel/mobile.js');
  const version = (main.match(/const appVersion = "([^"]+)"/) || [])[1];
  check(Boolean(version), 'cmd/server/main.go 存在 appVersion');
  if (version) ok(`appVersion = ${version}`);

  check(!readme.includes('当前版本 `1.24.3-panel`'), 'README 不写死旧版本 1.24.3');
  check(!readme.includes('共 19 个提交'), 'README 不维护已过期的提交总数');
  check(!readme.includes('workbuddy2api-panel:1.17.6'), 'README 不以旧镜像 1.17.6 作示例');
  check(!readme.includes('git clone https://github.com/linguo2625469/workbuddy2api-panel.git'), 'README Compose 不克隆冻结上游');
  check(readme.includes('git clone https://github.com/renleihaokun/workbuddy2api-panel.git'), 'README Compose 指向本 fork');
  check(!readme.includes('无网关侧请求体上限') && !readme.includes('网关不再设请求体上限'), 'README 不再声称请求体无上限');
  check(readme.includes('64 MiB') && readme.includes('413 request_too_large'), 'README 明确 64 MiB 安全网与 413');
  check(readme.includes('### 手机端（≤1000px）'), 'README 手机断点为 1000px');
  check(!readme.includes('≤760px'), 'README 不再残留 760px 断点');
  check(readme.includes('deploy-wb2api.sh'), 'README 引用已提交的部署脚本');
  check(exists('deploy-wb2api.sh'), 'deploy-wb2api.sh 已存在于仓库');
  check(/max-width:\s*1000px/.test(mobileCss), 'mobile.css 使用 1000px 断点');
  check(mobileJs.includes("matchMedia('(max-width: 1000px)')"), 'mobile.js 使用 1000px 断点');

  const has = (obj, key) => obj && Object.prototype.hasOwnProperty.call(obj, key);
  check(has(config.upstream, 'identity_mode'), 'config.example.json 含 upstream.identity_mode');
  check(has(config.pool, 'verify_session_on_401'), 'config.example.json 含 pool.verify_session_on_401');
  check(has(config.pool, 'session_verify_interval'), 'config.example.json 含 pool.session_verify_interval');
  check(has(config.schedule, 'jitter_minutes'), 'config.example.json 含 schedule.jitter_minutes');
  check(config.pool && config.pool.batch_concurrency === 1, 'config.example.json 默认 pool.batch_concurrency 为 1');
  check(has(config.pool, 'batch_delay_min_ms') && has(config.pool, 'batch_delay_max_ms'), 'config.example.json 含 pool.batch_delay_min_ms/max_ms');
  check(has(config.server, 'read_timeout'), 'config.example.json 含 server.read_timeout');
  check(config.api_key === '', 'config.example.json 的 api_key 保持空串占位（不是真实密钥）');
}

for (const rel of [
  'AGENTS.md',
  'docs/README.md',
  'docs/getting-started.md',
  'docs/configuration.md',
  'docs/deployment.md',
  'docs/operations.md',
  'docs/api.md',
  'docs/development.md',
  'docs/releases.md',
  'scripts/check-docs.js',
  'deploy-wb2api.sh',
]) check(exists(rel), `文档 / 脚本入口存在：${rel}`);

const textFiles = [];
function walk(relDir, filter) {
  for (const ent of fs.readdirSync(path.join(root, relDir), { withFileTypes: true })) {
    if (ent.name === '.git' || ent.name === 'node_modules' || ent.name === '.tmp') continue;
    const rel = path.posix.join(relDir, ent.name);
    if (rel === 'scripts/check-docs.local.json') continue; // 本地敏感值配置，本身就是字面量集合
    if (ent.isDirectory()) walk(rel, filter);
    else if (!filter || filter(rel)) textFiles.push(rel);
  }
}
walk('.', (rel) => /\.(md|ya?ml|json|go|sh|py|js)$/.test(rel));

// 敏感值扫描：不写死具体业务地址/本机路径，只做通用模式 + 可选的额外字面量。
// 额外精确字面量用 WB2A_DENY_EXTRA（逗号分隔）或未跟踪的
// scripts/check-docs.local.json（{ "deny": ["..."] }）提供，避免门禁自己泄漏。
const extraDeny = [];
for (const raw of (process.env.WB2A_DENY_EXTRA || '').split(',')) {
  const v = raw.trim();
  if (v) extraDeny.push(v);
}
const localDenyFile = path.join(root, 'scripts', 'check-docs.local.json');
if (fs.existsSync(localDenyFile)) {
  try {
    const local = JSON.parse(fs.readFileSync(localDenyFile, 'utf8'));
    if (Array.isArray(local.deny)) {
      for (const v of local.deny) if (typeof v === 'string' && v.trim()) extraDeny.push(v.trim());
    }
  } catch (err) {
    fail('scripts/check-docs.local.json 不是合法 JSON：' + err.message);
  }
}

// 通用公网 IPv4：排除回环/私有/文档保留段、已知公共 DNS 与网络地址（末段 0），
// 避免把 UA 版本号（如 Chrome/120.0.0.0）误判成地址。
const ipv4Allow = [
  /^0\./, /^10\./, /^127\./, /^169\.254\./,
  /^172\.(1[6-9]|2\d|3[01])\./,
  /^192\.168\./, /^192\.0\.2\./, /^198\.51\.100\./, /^203\.0\.113\./,
  /^223\.5\.5\.5$/, /^119\.29\.29\.29$/,
];
const isAllowedIPv4 = (ip) => ipv4Allow.some((re) => re.test(ip));
const looksPublicIPv4 = (s) => {
  for (const m of s.matchAll(/(?:^|[^\d.])((?:\d{1,3}\.){3}\d{1,3})(?![\d.])/g)) {
    const ip = m[1];
    if (ip.split('.').some((n) => Number(n) > 255)) continue;
    if (ip.endsWith('.0')) continue;
    if (!isAllowedIPv4(ip)) return ip;
  }
  return '';
};
// 通用本机绝对路径：只认带真实用户名段的 Windows 用户目录/常见中文根目录，
// 不写具体用户名；`<user>` 这类占位符不算。
const localPathRe = /[A-Za-z]:[\\/]Users[\\/][A-Za-z0-9._-]+|[A-Za-z]:[\\/](?:文件|桌面|下载|文档)/;

for (const rel of textFiles) {
  const s = read(rel);
  // 反斜杠转义会骗过字面量扫描（门禁源码自身就踩过）：先还原 `\.` 与 `\\` 再查。
  const normalized = s.replace(/\\\./g, '.').replace(/\\\\/g, '\\');
  const ip = looksPublicIPv4(normalized);
  if (ip) fail(`${rel} 含公网 IPv4（${ip.split('.')[0]}.*.*.*）`);
  if (localPathRe.test(normalized)) fail(`${rel} 含本机绝对路径`);
  for (const v of extraDeny) {
    if (s.includes(v) || normalized.includes(v)) fail(`${rel} 含敏感字面量（长度 ${v.length}）`);
  }
  if (/BEGIN (?:RSA |EC |OPENSSH )?PRIVATE KEY/.test(s)) fail(`${rel} 含私钥块`);
  if (/sk-[A-Za-z0-9]{24,}/.test(s)) fail(`${rel} 含疑似真实密钥`);
}
ok('敏感值扫描完成');

const mdFiles = ['README.md', 'AGENTS.md'];
function collectMd(relDir) {
  for (const ent of fs.readdirSync(path.join(root, relDir), { withFileTypes: true })) {
    const rel = path.posix.join(relDir, ent.name);
    if (ent.isDirectory()) collectMd(rel);
    else if (ent.name.endsWith('.md')) mdFiles.push(rel);
  }
}
collectMd('docs');
for (const rel of mdFiles) {
  if (!exists(rel)) continue;
  const s = read(rel);
  const links = [...s.matchAll(/\[[^\]]+\]\(([^)]+)\)/g)].map((m) => m[1]);
  for (const href of links) {
    if (/^(https?:\/\/|#|mailto:)/.test(href)) continue;
    const filePart = decodeURIComponent(href.split('#')[0]);
    if (!filePart) continue;
    const target = path.resolve(path.dirname(path.join(root, rel)), filePart);
    if (!fs.existsSync(target)) fail(`${rel} 的本地链接不存在：${href}`);
  }
}
ok('Markdown 本地链接检查完成');

for (const msg of oks) console.log(`ok - ${msg}`);
if (failures.length) {
  console.error('');
  for (const msg of failures) console.error(`FAIL - ${msg}`);
  console.error(`\n${failures.length} 项检查失败`);
  process.exit(1);
}
console.log(`\n全部 ${oks.length} 项检查通过`);