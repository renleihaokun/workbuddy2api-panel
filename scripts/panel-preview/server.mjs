// 本地预览服务：只读 web 静态资源，接口由 scripts/panel-preview/fixtures 提供。
// 仅监听 127.0.0.1，数据全部是合成数据。
import http from 'node:http';
import fs from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

const HERE = path.dirname(fileURLToPath(import.meta.url));
const REPO_ROOT = path.resolve(HERE, '..', '..');
const WEB_ROOT = path.join(REPO_ROOT, 'internal', 'panel', 'web');
const ASSET_ROOT = path.join(WEB_ROOT, 'assets');
const INDEX_FILE = path.join(WEB_ROOT, 'index.html');
const CHECK_FILE = path.join(HERE, 'check.js');
const FIXTURE_ROOT = path.join(HERE, 'fixtures');
const HOST = '127.0.0.1';
const PORT = Number(process.env.PORT || 7999);

const CSP = "default-src 'none'; script-src 'self'; style-src 'self' 'unsafe-inline'; " +
  "font-src 'self'; connect-src 'self'; img-src 'self' data:; form-action 'none'; " +
  "frame-ancestors 'none'; base-uri 'none'";

function securityHeaders(extra = {}) {
  return Object.assign({
    'Content-Security-Policy': CSP,
    'X-Content-Type-Options': 'nosniff',
    'X-Frame-Options': 'DENY',
    'Referrer-Policy': 'no-referrer',
    'Cross-Origin-Opener-Policy': 'same-origin',
    'Cross-Origin-Resource-Policy': 'same-origin',
  }, extra);
}

function contentTypeFor(name) {
  switch (path.extname(name).toLowerCase()) {
    case '.html': return 'text/html; charset=utf-8';
    case '.css': return 'text/css; charset=utf-8';
    case '.js':
    case '.mjs': return 'text/javascript; charset=utf-8';
    case '.ttf': return 'font/ttf';
    case '.woff2': return 'font/woff2';
    case '.svg': return 'image/svg+xml';
    case '.txt': return 'text/plain; charset=utf-8';
    default: return 'application/octet-stream';
  }
}

function send(res, status, body, headers = {}) {
  const data = Buffer.isBuffer(body) ? body : Buffer.from(String(body), 'utf8');
  res.writeHead(status, securityHeaders(Object.assign({
    'Content-Type': 'text/plain; charset=utf-8',
    'Content-Length': data.length,
    'Cache-Control': 'no-store',
  }, headers)));
  res.end(data);
}

function sendJson(res, status, value) {
  send(res, status, JSON.stringify(value), { 'Content-Type': 'application/json; charset=utf-8' });
}

function decodePath(value) {
  try {
    return decodeURIComponent(value);
  } catch {
    return null;
  }
}

function safeChild(root, rel) {
  if (!rel || rel.includes('..') || rel.includes('\\')) return null;
  const resolved = path.resolve(root, rel);
  if (resolved !== root && !resolved.startsWith(root + path.sep)) return null;
  return resolved;
}

function serveIndex(res) {
  let html;
  try {
    html = fs.readFileSync(INDEX_FILE, 'utf8');
  } catch (err) {
    send(res, 500, 'preview: cannot read index.html\n');
    return;
  }
  const tag = '<script src="/__preview/check.js"></script>';
  html = html.includes('</body>') ? html.replace('</body>', tag + '\n</body>') : html + tag;
  send(res, 200, html, { 'Content-Type': 'text/html; charset=utf-8', 'Cache-Control': 'no-cache' });
}

function serveCheck(res) {
  try {
    const js = fs.readFileSync(CHECK_FILE);
    send(res, 200, js, { 'Content-Type': 'text/javascript; charset=utf-8', 'Cache-Control': 'no-cache' });
  } catch {
    send(res, 404, 'preview: check.js not found\n');
  }
}

function serveAsset(res, relRaw) {
  const rel = decodePath(relRaw);
  if (rel == null || rel.includes('..') || rel.includes('\\')) {
    send(res, 404, 'preview: asset not found\n');
    return;
  }
  const file = safeChild(ASSET_ROOT, rel);
  if (!file) {
    send(res, 404, 'preview: asset not found\n');
    return;
  }
  let data;
  try {
    data = fs.readFileSync(file);
  } catch {
    send(res, 404, 'preview: asset not found\n');
    return;
  }
  send(res, 200, data, {
    'Content-Type': contentTypeFor(file),
    'Cache-Control': 'no-cache',
  });
}

function fixtureFileFor(apiName) {
  if (!apiName || apiName.includes('..') || apiName.includes('\\')) return null;
  const file = apiName.replaceAll('/', '__') + '.json';
  return safeChild(FIXTURE_ROOT, file);
}

function serveApi(req, res, apiNameRaw) {
  const apiName = decodePath(apiNameRaw);
  const file = apiName == null ? null : fixtureFileFor(apiName);
  if (!file) {
    sendJson(res, 404, { error: 'preview: invalid api path' });
    return;
  }
  if (req.method === 'GET') {
    try {
      const data = fs.readFileSync(file, 'utf8');
      send(res, 200, data, { 'Content-Type': 'application/json; charset=utf-8' });
    } catch {
      sendJson(res, 200, {});
    }
    return;
  }
  if (req.method === 'POST') {
    req.resume();
    try {
      const data = fs.readFileSync(file, 'utf8');
      send(res, 200, data, { 'Content-Type': 'application/json; charset=utf-8' });
    } catch {
      sendJson(res, 200, { ok: true, message: 'preview: ok' });
    }
    return;
  }
  sendJson(res, 405, { error: 'preview: method not allowed' });
}

const server = http.createServer((req, res) => {
  if (!req.url) {
    send(res, 400, 'preview: bad request\n');
    return;
  }
  let url;
  try {
    url = new URL(req.url, `http://${HOST}:${PORT}`);
  } catch {
    send(res, 400, 'preview: bad request\n');
    return;
  }
  const pathname = url.pathname;

  if ((req.method === 'GET' || req.method === 'HEAD') && (pathname === '/panel' || pathname === '/panel/')) {
    if (pathname === '/panel') {
      res.writeHead(308, securityHeaders({ Location: '/panel/' }));
      res.end();
      return;
    }
    serveIndex(res);
    return;
  }
  if (req.method === 'GET' && pathname === '/__preview/check.js') {
    serveCheck(res);
    return;
  }
  if (req.method === 'GET' && pathname.startsWith('/panel/assets/')) {
    serveAsset(res, pathname.slice('/panel/assets/'.length));
    return;
  }
  if ((req.method === 'GET' || req.method === 'POST') && pathname.startsWith('/panel/api/')) {
    serveApi(req, res, pathname.slice('/panel/api/'.length));
    return;
  }
  send(res, 404, 'preview: not found\n');
});

server.listen(PORT, HOST, () => {
  console.log(`WorkBuddy2API preview: http://${HOST}:${PORT}/panel/`);
  console.log('数据全部为合成数据，仅用于本地界面预览。');
});
