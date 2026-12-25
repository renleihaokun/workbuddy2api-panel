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
  check(has(config.upstream, 'env_proxy') && config.upstream.env_proxy === false, 'config.example.json 默认 upstream.env_proxy=false');
  check(has(config.pool, 'verify_session_on_401'), 'config.example.json 含 pool.verify_session_on_401');
  check(has(config.pool, 'session_verify_interval'), 'config.example.json 含 pool.session_verify_interval');
  check(has(config.schedule, 'jitter_minutes'), 'config.example.json 含 schedule.jitter_minutes');
  check(has(config.schedule, 'quiet_hours'), 'config.example.json 含 schedule.quiet_hours');
  check(config.pool && config.pool.batch_concurrency === 1, 'config.example.json 默认 pool.batch_concurrency 为 1');
  check(has(config.pool, 'batch_delay_min_ms') && has(config.pool, 'batch_delay_max_ms'), 'config.example.json 含 pool.batch_delay_min_ms/max_ms');
  check(has(config.server, 'read_timeout'), 'config.example.json 含 server.read_timeout');
  check(config.api_key === '', 'config.example.json 的 api_key 保持空串占位（不是真实密钥）');
  check(has(config.panel, 'auth'), 'config.example.json 含 panel.auth');
  if (config.panel && config.panel.auth) {
    for (const key of ['mode', 'password_hash', 'session_ttl', 'session_idle', 'cookie_secure', 'login_max_fails', 'login_lockout']) {
      check(has(config.panel.auth, key), `config.example.json 含 panel.auth.${key}`);
    }
    check(config.panel.auth.password_hash === '', 'config.example.json 不包含真实控制台密码哈希');
    check(config.panel.auth.session_ttl === '720h', 'config.example.json 默认 session_ttl 为 720h');
    check(config.panel.auth.session_idle === '0', 'config.example.json 默认 session_idle 为 0');
  }

  // go 指令决定 crypto/tls 的 tlsmlkem 默认值；只升级编译器不改它，PQC 仍可能默认关闭。
  const gomod = read('go.mod');
  const goVersion = (gomod.match(/^go\s+(\d+)\.(\d+)/m) || []).slice(1).map(Number);
  check(goVersion.length === 2 && (goVersion[0] > 1 || goVersion[1] >= 24),
    'go.mod 的 go 指令 >= 1.24（保证 X25519MLKEM768 默认可用）');
  check(/FROM golang:1\.2[7-9]/.test(read('Dockerfile')), 'Dockerfile 使用 Go 1.27+ 构建镜像');
  check(!readme.includes('Go-1.22.5'), 'README 徽标不再停留在 Go-1.22.5');
  const panelHtml = read('internal/panel/index.html');
  check(!panelHtml.includes('id="cfgKey"'), '配置表单不再包含 #cfgKey（API 密钥已独立管理）');
  check(panelHtml.includes('id="view-keys"'), '面板包含独立 #view-keys 多密钥视图');
  check(panelHtml.includes('id="batchGateBanner"'), '面板包含 #batchGateBanner 批量掉号横幅');
  check(!read('internal/panel/app.js').includes("localStorage.getItem('wb2api.key')"),
    '面板前端不再从 localStorage 读取 api_key');
  check(read('README.md').includes('控制台登录'), 'README 说明独立控制台登录');
  check(!read('README.md').includes('与页面同一 Bearer 鉴权'), 'README 不再声称面板与页面同一 Bearer 鉴权');
  check(exists('docs/security-2026-12-crypto.md'), '存在 2026-12 密码学事件安全文档');
  check(read('AGENTS.md').includes('独立复核'), 'AGENTS.md 写明独立复核门禁');
  const releases = read('docs/releases.md');
  check(releases.includes('重要迁移版本'), 'docs/releases.md 标注重要迁移版本');
  check(releases.includes('1.40.0-panel'), 'docs/releases.md 包含 1.40.0-panel 说明');
  check(!releases.includes('1.39.'), 'docs/releases.md 不再引用已废弃的 1.39.x 分支');

  // Responses API 兼容层已整体移除：防止代码或文档悄悄把它加回来。
  // 注意不要用裸 '/v1/responses' 做负向断言——「已移除」说明里必须出现这个路径名。
  check(!exists('internal/responses'), 'internal/responses 包已移除（不再内置 Responses API）');
  check(!exists('internal/server/responses.go'), 'internal/server/responses.go 已移除');
  check(!/internal\/responses/.test(read('internal/server/handler.go')),
    'handler.go 不再 import internal/responses');
  check(!readme.includes('responses-apicodex-直连'), 'README 不再保留 Responses API 章节锚点');
  check(readme.includes('### 不内置 Responses API'), 'README 说明了为什么不内置 Responses API');
  check(readme.includes('协议转换') && readme.includes('用户自己的网关'),
    'README 写明协议转换交给用户自己的网关');
  const apiDoc = plain(read('docs/api.md'));
  check(!apiDoc.includes('wire_api'), 'docs/api.md 不再给 Codex wire_api 配置示例');
  check(apiDoc.includes('不内置 Responses API'), 'docs/api.md 说明了 Responses API 已移除');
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

// 运行时目录/文件含真实凭证或临时状态：不读、不扫（既防误报也避免把 token 读进内存）。
const SKIP_DIRS = new Set(['.git', 'node_modules', '.tmp', '.release', '.go-path', '.go-cache', 'data', 'auths', 'backups']);
const SKIP_FILES = new Set(['config.json', 'deploy-last-status']);

const textFiles = [];
function walk(relDir, filter) {
  for (const ent of fs.readdirSync(path.join(root, relDir), { withFileTypes: true })) {
    if (SKIP_DIRS.has(ent.name) || SKIP_FILES.has(ent.name)) continue;
    if (/^deploy-.*\.log$/.test(ent.name) || /\.tmp-/.test(ent.name)) continue;
    const rel = path.posix.join(relDir, ent.name);
    if (rel === 'scripts/check-docs.local.json') continue; // 本地敏感值配置，本身就是字面量集合
    if (rel === 'AGENTS.local.md') continue; // 本机专用入口（根目录，已 gitignore），按设计含本机绝对路径
    if (ent.isDirectory()) walk(rel, filter);
    else if (!filter || filter(rel)) textFiles.push(rel);
  }
}
walk('.', (rel) => /\.(md|markdown|txt|ya?ml|json|toml|ini|conf|go|sh|py|js|mjs|html|css)$/.test(rel));

const sensitiveBefore = failures.length;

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
    if (Object.prototype.hasOwnProperty.call(local, 'deny') && !Array.isArray(local.deny)) {
      fail('scripts/check-docs.local.json 的 deny 必须是字符串数组');
    }
    if (Array.isArray(local.deny)) {
      for (const v of local.deny) if (typeof v === 'string' && v.trim()) extraDeny.push(v.trim());
    }
  } catch (err) {
    fail('scripts/check-docs.local.json 不是合法 JSON：' + err.message);
  }
}

// 通用公网 IPv4：排除回环/私有/CGNAT/文档保留/基准测试/组播保留、已知公共 DNS
// 与网络地址（末段 0）。句末的 `.` 不算地址的一部分（(?!\.\d) 只挡 1.2.3.4.5 这种）。
const ipv4Allow = [
  /^0\./, /^10\./, /^127\./, /^169\.254\./,
  /^172\.(1[6-9]|2\d|3[01])\./,
  /^192\.168\./, /^192\.0\.2\./, /^198\.51\.100\./, /^203\.0\.113\./,
  /^100\.(?:6[4-9]|[7-9]\d|1[01]\d|12[0-7])\./, /^198\.(?:18|19)\./,
  /^192\.88\.99\./, /^2[45]\d\./,
  /^8\.8\.8\.8$/, /^8\.8\.4\.4$/, /^1\.1\.1\.1$/, /^1\.0\.0\.1$/,
  /^9\.9\.9\.9$/, /^208\.67\.222\.222$/, /^208\.67\.220\.220$/,
  /^223\.5\.5\.5$/, /^119\.29\.29\.29$/,
];
const isAllowedIPv4 = (ip) => ipv4Allow.some((re) => re.test(ip));
const looksPublicIPv4 = (s) => {
  for (const m of s.matchAll(/(?:^|[^\d.])((?:\d{1,3}\.){3}\d{1,3})(?!\d)(?!\.\d)/g)) {
    const ip = m[1];
    if (ip.split('.').some((n) => Number(n) > 255)) continue;
    if (ip.endsWith('.0')) continue;
    if (!isAllowedIPv4(ip)) return ip;
  }
  return '';
};

// IPv6：只抓「带 :: 或含 a-f」的两段以上形态，避免把 12:34:56 误判；回环/ULA/
// 链路本地/文档段放行。整型、八进制、十六进制、域名、base64 不在本门禁承诺内。
const looksIPv6 = (s) => {
  for (const m of s.matchAll(/\[(?:[0-9a-fA-F]*:){2,}[0-9a-fA-F:]*\]|\b(?:[0-9a-fA-F]{1,4}:){2,7}[0-9a-fA-F]{0,4}\b/g)) {
    const v = m[0].replace(/^\[|\]$/g, '');
    if (!v.includes('::') && !/[a-fA-F]/.test(v)) continue;
    if (v === '::1' || v === '::' || v.startsWith('2001:db8:')) continue;
    if (/^(?:f[cd][0-9a-f]{2}:|fe80:)/i.test(v)) continue;
    return v;
  }
  return '';
};

// 通用本机绝对路径：带真实用户名段的 Windows/macOS/Linux 用户目录 + 中文根目录；
// `<user>` 占位符、Windows 系统内置目录（Public/Default/All Users）不算。
const localPathRe = /[A-Za-z]:[\\/]Users[\\/](?!(?:Public|Default|All Users)[\\/])[A-Za-z0-9._-]+|\/Users\/[A-Za-z0-9._-]+|\/home\/[A-Za-z0-9._-]+|[A-Za-z]:[\\/](?:文件|桌面|下载|文档)/;

for (const rel of textFiles) {
  const s = read(rel);
  // 反斜杠转义会骗过字面量扫描（门禁源码自身就踩过）：先还原 `\.` 与 `\\` 再查。
  const normalized = s.replace(/\\\./g, '.').replace(/\\\\/g, '\\');
  if (looksPublicIPv4(normalized)) fail(`${rel} 含公网 IPv4`);
  if (looksIPv6(normalized)) fail(`${rel} 含 IPv6 地址`);
  if (localPathRe.test(normalized)) fail(`${rel} 含本机绝对路径`);
  for (const v of extraDeny) {
    if (s.includes(v) || normalized.includes(v)) fail(`${rel} 含敏感字面量（长度 ${v.length}）`);
  }
  if (/BEGIN (?:RSA |EC |OPENSSH )?PRIVATE KEY/.test(s)) fail(`${rel} 含私钥块`);
  if (/sk-[A-Za-z0-9]{24,}/.test(s)) fail(`${rel} 含疑似真实密钥`);
}
if (failures.length === sensitiveBefore) ok('敏感值扫描完成');

const mdFiles = ['README.md', 'AGENTS.md'];
function collectMd(relDir) {
  for (const ent of fs.readdirSync(path.join(root, relDir), { withFileTypes: true })) {
    const rel = path.posix.join(relDir, ent.name);
    if (ent.isDirectory()) collectMd(rel);
    else if (ent.name.endsWith('.md')) mdFiles.push(rel);
  }
}
collectMd('docs');
// GitHub 风格的 heading → anchor slug。只做门禁够用的近似：去 HTML 标签、小写、
// 去掉标点（保留字母/数字/连字符/下划线/CJK）、**每个**空白字符各折成一个连字符
// （GitHub 不合并连续空白，所以「studio / rikkahub」→ `studio--rikkahub`）。
// 目的是抓住「章节被删掉但链接还留着」这类真实漂移，不是完整复刻 GitHub 的算法。
function headingSlug(text) {
  return text
    .replace(/<[^>]*>/g, '')
    .replace(/`/g, '')
    .trim()
    .toLowerCase()
    .replace(/[^\p{L}\p{N}\s_-]/gu, '')
    .replace(/\s/g, '-');
}

const anchorsCache = new Map();
function anchorsOf(rel) {
  if (anchorsCache.has(rel)) return anchorsCache.get(rel);
  const set = new Set();
  if (exists(rel)) {
    for (const line of plain(read(rel)).split('\n')) {
      const m = /^(#{1,6})\s+(.*?)\s*#*\s*$/.exec(line);
      if (m) set.add(headingSlug(m[2]));
      // 显式锚点 <a id="x"></a> / <a name="x"> 也算合法落点。
      for (const a of line.matchAll(/<a\s+(?:id|name)="([^"]+)"/g)) set.add(a[1]);
    }
  }
  anchorsCache.set(rel, set);
  return set;
}

let anchorChecked = 0;
for (const rel of mdFiles) {
  if (!exists(rel)) continue;
  const s = read(rel);
  const links = [...s.matchAll(/\[[^\]]+\]\(([^)]+)\)/g)].map((m) => m[1]);
  for (const href of links) {
    if (/^(https?:\/\/|mailto:)/.test(href)) continue;
    const hashAt = href.indexOf('#');
    const rawFile = hashAt < 0 ? href : href.slice(0, hashAt);
    const rawAnchor = hashAt < 0 ? '' : href.slice(hashAt + 1);
    const filePart = decodeURIComponent(rawFile);
    // 同文件锚点（#foo）与跨文件锚点（a.md#foo）都要校验。
    const targetRel = filePart
      ? path.relative(root, path.resolve(path.dirname(path.join(root, rel)), filePart))
          .split(path.sep).join('/')
      : rel;
    if (filePart && !fs.existsSync(targetRel)) {
      fail(`${rel} 的本地链接不存在：${href}`);
      continue;
    }
    if (!rawAnchor) continue;
    if (!targetRel.endsWith('.md')) continue;
    anchorChecked++;
    if (!anchorsOf(targetRel).has(decodeURIComponent(rawAnchor))) {
      fail(`${rel} 的锚点不存在：${href}（目标 ${targetRel} 里没有对应标题）`);
    }
  }
}
ok(`Markdown 本地链接与锚点检查完成（校验 ${anchorChecked} 个锚点）`);

for (const msg of oks) console.log(`ok - ${msg}`);
if (failures.length) {
  console.error('');
  for (const msg of failures) console.error(`FAIL - ${msg}`);
  console.error(`\n${failures.length} 项检查失败`);
  process.exit(1);
}
console.log(`\n全部 ${oks.length} 项检查通过`);
