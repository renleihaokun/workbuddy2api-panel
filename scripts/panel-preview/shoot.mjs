// 一条命令生成 6 个视口 × 浅/深主题 × 7 个页面的截图和自检报告。
import { spawn } from 'node:child_process';
import fs from 'node:fs';
import net from 'node:net';
import os from 'node:os';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

const HERE = path.dirname(fileURLToPath(import.meta.url));
const REPO_ROOT = path.resolve(HERE, '..', '..');
const OUT_ROOT = path.join(HERE, 'out');
const SERVER_FILE = path.join(HERE, 'server.mjs');
const PORT = Number(process.env.PREVIEW_PORT || 7999);
const BASE_URL = `http://127.0.0.1:${PORT}/panel/`;
const baseline = process.argv.includes('--baseline');
const outDir = baseline ? path.join(OUT_ROOT, 'baseline') : OUT_ROOT;

const VIEWPORTS = [
  { width: 1440, height: 900 },
  { width: 1280, height: 800 },
  { width: 1024, height: 768 },
  { width: 768, height: 1024 },
  { width: 390, height: 844 },
  { width: 320, height: 568 },
];
const PAGES = [
  { name: 'overview', hash: '#overview' },
  { name: 'accounts-pool', hash: '#accounts/pool' },
  { name: 'accounts-packages', hash: '#accounts/packages' },
  { name: 'observability-usage', hash: '#observability/usage' },
  { name: 'observability-logs', hash: '#observability/logs' },
  { name: 'observability-models', hash: '#observability/models' },
  { name: 'system-config', hash: '#system/config' },
];
const THEMES = ['light', 'dark'];
const CONCURRENCY = Math.max(1, Math.min(8, Number(process.env.PREVIEW_CONCURRENCY || 3)));
const JOB_TIMEOUT_MS = 45000;
const COMMAND_TIMEOUT_MS = 15000;

const sleep = ms => new Promise(resolve => setTimeout(resolve, ms));

function findBrowser() {
  if (process.env.CHROME && fs.existsSync(process.env.CHROME)) return process.env.CHROME;
  const candidates = [
    'C:\\Program Files (x86)\\Microsoft\\Edge\\Application\\msedge.exe',
    'C:\\Program Files\\Microsoft\\Edge\\Application\\msedge.exe',
    'C:\\Program Files\\Google\\Chrome\\Application\\chrome.exe',
    'C:\\Program Files (x86)\\Google\\Chrome\\Application\\chrome.exe',
  ];
  for (const candidate of candidates) {
    if (fs.existsSync(candidate)) return candidate;
  }
  throw new Error('找不到 Edge/Chrome；请设置 CHROME 环境变量指向浏览器可执行文件。');
}

function prepareOutDir() {
  const resolved = path.resolve(outDir);
  if (resolved !== OUT_ROOT && !resolved.startsWith(OUT_ROOT + path.sep)) {
    throw new Error('输出目录不在 scripts/panel-preview/out 内：' + resolved);
  }
  fs.mkdirSync(resolved, { recursive: true });
  for (const entry of fs.readdirSync(resolved, { withFileTypes: true })) {
    if (entry.isFile() && (entry.name.endsWith('.png') || entry.name === 'report.json')) {
      fs.unlinkSync(path.join(resolved, entry.name));
    }
  }
}

async function waitForServer(child, stderrRef) {
  for (let i = 0; i < 100; i++) {
    if (child.exitCode != null) {
      throw new Error('预览服务启动失败：' + (stderrRef.text || '').trim());
    }
    try {
      const response = await fetch(BASE_URL);
      if (response.ok) return;
    } catch (_) {}
    await sleep(100);
  }
  throw new Error('预览服务 10 秒内未就绪：' + (stderrRef.text || '').trim());
}

function stopServer(child) {
  return new Promise(resolve => {
    if (!child || child.exitCode != null) { resolve(); return; }
    let settled = false;
    const finish = () => { if (!settled) { settled = true; resolve(); } };
    child.once('exit', finish);
    child.kill();
    setTimeout(() => {
      if (!settled && child.exitCode == null) child.kill('SIGKILL');
      finish();
    }, 2000);
  });
}

function freePort() {
  return new Promise((resolve, reject) => {
    const server = net.createServer();
    server.unref();
    server.on('error', reject);
    server.listen(0, '127.0.0.1', () => {
      const { port } = server.address();
      server.close(err => err ? reject(err) : resolve(port));
    });
  });
}

function pngSize(buf) {
  if (buf.length < 24 || buf.toString('ascii', 1, 4) !== 'PNG') return null;
  return { width: buf.readUInt32BE(16), height: buf.readUInt32BE(20) };
}

function parsePreviewReport(text) {
  try {
    const parsed = JSON.parse(text);
    if (!parsed || typeof parsed !== 'object') {
      return { ok: false, errors: [{ type: 'preview', message: '__preview_report 不是对象' }] };
    }
    return parsed;
  } catch (err) {
    return { ok: false, errors: [{ type: 'preview', message: '无法解析 __preview_report：' + err.message }] };
  }
}

function cdpConnect(wsUrl) {
  return new Promise((resolve, reject) => {
    const ws = new WebSocket(wsUrl);
    let seq = 0;
    const pending = new Map();
    const rejectPending = err => {
      for (const p of pending.values()) p.reject(err);
      pending.clear();
    };
    ws.addEventListener('open', () => {
      resolve({
        send(method, params = {}) {
          return new Promise((res, rej) => {
            const id = ++seq;
            const timeout = setTimeout(() => {
              if (pending.delete(id)) rej(new Error('CDP 命令超时：' + method));
            }, COMMAND_TIMEOUT_MS);
            pending.set(id, {
              resolve: value => { clearTimeout(timeout); res(value); },
              reject: err => { clearTimeout(timeout); rej(err); },
            });
            try {
              ws.send(JSON.stringify({ id, method, params }));
            } catch (err) {
              clearTimeout(timeout);
              pending.delete(id);
              rej(err);
            }
          });
        },
        close() {
          try { ws.close(); } catch (_) {}
        },
      });
    });
    ws.addEventListener('message', ev => {
      let msg;
      try { msg = JSON.parse(String(ev.data)); } catch (_) { return; }
      if (!msg || !msg.id || !pending.has(msg.id)) return;
      const p = pending.get(msg.id);
      pending.delete(msg.id);
      if (msg.error) p.reject(new Error(msg.error.message || JSON.stringify(msg.error)));
      else p.resolve(msg.result);
    });
    ws.addEventListener('error', () => rejectPending(new Error('CDP WebSocket 连接失败')));
    ws.addEventListener('close', () => rejectPending(new Error('CDP WebSocket 已关闭')));
  });
}

async function waitForPageSocket(port, child, stderrRef) {
  for (let i = 0; i < 150; i++) {
    if (child.exitCode != null) {
      throw new Error('浏览器启动失败：' + (stderrRef.text || '').trim());
    }
    try {
      const response = await fetch(`http://127.0.0.1:${port}/json/list`);
      if (response.ok) {
        const targets = await response.json();
        const page = targets.find(item => item && item.type === 'page' && item.webSocketDebuggerUrl);
        if (page) return page.webSocketDebuggerUrl;
      }
    } catch (_) {}
    await sleep(100);
  }
  throw new Error('浏览器启动超时');
}

async function waitForReport(cdp, child, stderrRef) {
  const deadline = Date.now() + 20000;
  while (Date.now() < deadline) {
    if (child.exitCode != null) {
      throw new Error('浏览器提前退出：' + (stderrRef.text || '').trim());
    }
    try {
      const result = await cdp.send('Runtime.evaluate', {
        expression: `(() => { const p = document.getElementById('__preview_report'); return p ? p.textContent : null; })()`,
        returnByValue: true,
      });
      if (result && result.result && typeof result.result.value === 'string') {
        return result.result.value;
      }
    } catch (err) {
      const message = String(err && err.message || err);
      if (!/Execution context|Cannot find context|Target closed|WebSocket|closed/i.test(message)) {
        throw err;
      }
    }
    await sleep(100);
  }
  throw new Error('等待页面自检报告超时');
}

function stopBrowser(child) {
  return new Promise(resolve => {
    if (!child || child.exitCode != null) { resolve(); return; }
    let settled = false;
    const finish = () => { if (!settled) { settled = true; resolve(); } };
    child.once('exit', finish);
    try { child.kill(); } catch (_) {}
    setTimeout(() => {
      if (!settled && child.exitCode == null) {
        try { child.kill('SIGKILL'); } catch (_) {}
      }
      finish();
    }, 2000);
  });
}

async function startBrowser(browser) {
  const port = await freePort();
  const profileDir = fs.mkdtempSync(path.join(os.tmpdir(), 'wb2api-shoot-'));
  const child = spawn(browser, [
    '--headless=new',
    ...(process.env.PREVIEW_NO_SANDBOX === '1' ? ['--no-sandbox'] : []),
    '--disable-gpu',
    '--disable-background-networking',
    '--disable-component-update',
    '--disable-breakpad',
    '--metrics-recording-only',
    '--no-first-run',
    '--disable-extensions',
    '--disable-default-apps',
    '--disable-sync',
    '--no-default-browser-check',
    '--hide-scrollbars',
    '--force-device-scale-factor=1',
    `--remote-debugging-port=${port}`,
    '--remote-debugging-address=127.0.0.1',
    `--user-data-dir=${profileDir}`,
    'about:blank',
  ], { windowsHide: true, stdio: ['ignore', 'ignore', 'pipe'] });
  const stderrRef = { text: '' };
  child.stderr.on('data', chunk => { stderrRef.text += chunk.toString(); });
  try {
    const wsUrl = await waitForPageSocket(port, child, stderrRef);
    const cdp = await cdpConnect(wsUrl);
    await cdp.send('Page.enable');
    await cdp.send('Runtime.enable');
    return { child, cdp, stderrRef, profileDir };
  } catch (err) {
    try { child.kill(); } catch (_) {}
    try { fs.rmSync(profileDir, { recursive: true, force: true, maxRetries: 2, retryDelay: 100 }); } catch (_) {}
    throw err;
  }
}

async function closeBrowser(session) {
  if (!session) return;
  try { session.cdp.close(); } catch (_) {}
  await stopBrowser(session.child);
  try { fs.rmSync(session.profileDir, { recursive: true, force: true, maxRetries: 2, retryDelay: 100 }); } catch (_) {}
}

function makeFailureResult(job, errors) {
  return {
    viewport: `${job.viewport.width}x${job.viewport.height}`,
    theme: job.theme,
    page: job.page.hash,
    screenshot: path.relative(outDir, job.screenshotPath).replace(/\\/g, '/'),
    pass: false,
    report: {
      ok: false,
      overflow: false,
      scrollWidth: 0,
      offenders: [],
      unlabeledButtons: [],
      missingTogglePressed: [],
      errors,
    },
  };
}

async function runJobInSession(job, session) {
  let timedOut = false;
  let report = { ok: false, errors: [] };
  const extraErrors = [];
  let shotExists = false;
  let size = null;
  const timer = setTimeout(() => {
    timedOut = true;
    try { session.child.kill(); } catch (_) {}
  }, JOB_TIMEOUT_MS);

  try {
    try {
      await session.cdp.send('Storage.clearDataForOrigin', {
        origin: new URL(BASE_URL).origin,
        storageTypes: 'local_storage',
      });
    } catch (_) {}
    try {
      await session.cdp.send('Runtime.evaluate', {
        expression: `(() => { const p = document.getElementById('__preview_report'); if (p) p.remove(); })()`,
      });
    } catch (_) {}
    await session.cdp.send('Emulation.setDeviceMetricsOverride', {
      width: job.viewport.width,
      height: job.viewport.height,
      deviceScaleFactor: 1,
      mobile: job.viewport.width <= 700,
      screenWidth: job.viewport.width,
      screenHeight: job.viewport.height,
    });
    await session.cdp.send('Page.navigate', { url: job.url });
    const reportText = await waitForReport(session.cdp, session.child, session.stderrRef);
    report = parsePreviewReport(reportText);
    try {
      await session.cdp.send('Runtime.evaluate', {
        expression: 'document.fonts && document.fonts.ready',
        awaitPromise: true,
      });
    } catch (_) {}
    await sleep(250);
    const shot = await session.cdp.send('Page.captureScreenshot', {
      format: 'png',
      fromSurface: true,
      captureBeyondViewport: false,
    });
    const buf = Buffer.from((shot && shot.data) || '', 'base64');
    if (!buf.length) throw new Error('截图数据为空');
    fs.writeFileSync(job.screenshotPath, buf);
    shotExists = fs.existsSync(job.screenshotPath) && fs.statSync(job.screenshotPath).size > 0;
    size = pngSize(buf);
  } catch (err) {
    if (!timedOut) {
      extraErrors.push({ type: 'preview', message: String(err && err.message || err) });
    }
  } finally {
    clearTimeout(timer);
  }

  if (timedOut) extraErrors.push({ type: 'preview', message: '浏览器运行超时' });
  if (!shotExists) extraErrors.push({ type: 'preview', message: '截图文件未生成' });
  if (size && (size.width !== job.viewport.width || size.height !== job.viewport.height)) {
    extraErrors.push({
      type: 'preview',
      message: `截图尺寸 ${size.width}x${size.height}，期望 ${job.viewport.width}x${job.viewport.height}`,
    });
  }
  if (!report.viewport || report.viewport.width !== job.viewport.width || report.viewport.height !== job.viewport.height) {
    const actual = report.viewport ? `${report.viewport.width}x${report.viewport.height}` : '缺失';
    extraErrors.push({
      type: 'preview',
      message: `页面视口 ${actual}，期望 ${job.viewport.width}x${job.viewport.height}`,
    });
  }
  if (extraErrors.length) {
    report.ok = false;
    report.errors = (report.errors || []).concat(extraErrors);
  }

  return {
    viewport: `${job.viewport.width}x${job.viewport.height}`,
    theme: job.theme,
    page: job.page.hash,
    screenshot: path.relative(outDir, job.screenshotPath).replace(/\\/g, '/'),
    pass: !!report.ok && shotExists,
    report,
  };
}

function failureLine(result) {
  const r = result.report || {};
  const bits = [];
  if (r.overflow) bits.push('横向溢出 scrollWidth=' + r.scrollWidth);
  if (r.offenders && r.offenders.length) bits.push('越界元素 ' + r.offenders.map(x => x.selector).join(', '));
  if (r.unlabeledButtons && r.unlabeledButtons.length) bits.push('无标签按钮 ' + r.unlabeledButtons.join(', '));
  if (r.missingTogglePressed && r.missingTogglePressed.length) bits.push('缺少 aria-pressed ' + r.missingTogglePressed.join(', '));
  if (r.errors && r.errors.length) bits.push('错误 ' + r.errors.map(e => e.message).join(' | '));
  return bits.join('；') || '未知失败';
}

async function main() {
  if (typeof WebSocket !== 'function') {
    throw new Error('截图脚本需要 Node 22+（内置 WebSocket）；请升级 Node 后重试。');
  }
  const browser = findBrowser();
  prepareOutDir();
  const jobs = [];
  for (const theme of THEMES) {
    for (const viewport of VIEWPORTS) {
      for (const page of PAGES) {
        const url = `${BASE_URL}?theme=${theme}${page.hash}`;
        const screenshotPath = path.join(outDir, `${page.name}_${viewport.width}x${viewport.height}_${theme}.png`);
        jobs.push({ theme, viewport, page, url, screenshotPath });
      }
    }
  }

  const server = spawn(process.execPath, [SERVER_FILE], {
    cwd: REPO_ROOT,
    env: Object.assign({}, process.env, { PORT: String(PORT) }),
    windowsHide: true,
    stdio: ['ignore', 'pipe', 'pipe'],
  });
  const serverStderr = { text: '' };
  server.stdout.on('data', () => {});
  server.stderr.on('data', chunk => { serverStderr.text += chunk.toString(); });

  try {
    await waitForServer(server, serverStderr);
    console.log(`截图 ${jobs.length} 张 · ${baseline ? '基线目录 out/baseline/' : '输出目录 out/'} · 并发 ${CONCURRENCY}`);
    const results = new Array(jobs.length);
    let next = 0;
    let completed = 0;
    const worker = async () => {
      let session = null;
      const closeSession = async () => {
        if (!session) return;
        const current = session;
        session = null;
        await closeBrowser(current);
      };
      try {
        while (true) {
          const idx = next++;
          if (idx >= jobs.length) break;
          const job = jobs[idx];
          let result = null;
          for (let attempt = 0; attempt < 2; attempt++) {
            if (!session) {
              try {
                session = await startBrowser(browser);
              } catch (err) {
                result = makeFailureResult(job, [{
                  type: 'preview',
                  message: '浏览器启动失败：' + String(err && err.message || err),
                }]);
                continue;
              }
            }
            result = await runJobInSession(job, session);
            const infraError = (result.report.errors || []).some(e => e && e.type === 'preview');
            if (result.pass || !infraError) break;
            await closeSession();
          }
          if (!result) {
            result = makeFailureResult(job, [{ type: 'preview', message: '浏览器启动失败' }]);
          }
          results[idx] = result;
          completed++;
          const tag = result.pass ? 'PASS' : 'FAIL';
          console.log(`[${String(completed).padStart(2, '0')}/${jobs.length}] ${tag} ${result.viewport} ${result.theme} ${result.page}${result.pass ? '' : ' · ' + failureLine(result)}`);
          if (session && session.child.exitCode != null) await closeSession();
          if (!result.pass && (result.report.errors || []).some(e => e && e.type === 'preview')) await closeSession();
        }
      } finally {
        await closeSession();
      }
    };
    await Promise.all(Array.from({ length: Math.min(CONCURRENCY, jobs.length) }, worker));

    // 并发时浏览器偶尔会因启动竞争超时；剩下的基础设施失败串行再补两轮。
    for (let round = 0; round < 2; round++) {
      const retryIdx = results
        .map((r, i) => ({ r, i }))
        .filter(({ r }) => r && !r.pass && (r.report.errors || []).some(e => e && e.type === 'preview'))
        .map(({ i }) => i);
      if (!retryIdx.length) break;
      console.log(`串行重试 ${retryIdx.length} 个浏览器超时项（第 ${round + 1} 轮）`);
      let session = null;
      try {
        for (const idx of retryIdx) {
          const job = jobs[idx];
          let result = null;
          for (let attempt = 0; attempt < 2; attempt++) {
            if (!session) session = await startBrowser(browser);
            result = await runJobInSession(job, session);
            const infraError = (result.report.errors || []).some(e => e && e.type === 'preview');
            if (result.pass || !infraError) break;
            await closeBrowser(session);
            session = null;
          }
          if (!result) result = makeFailureResult(job, [{ type: 'preview', message: '浏览器启动失败' }]);
          results[idx] = result;
          console.log(`[retry] ${result.pass ? 'PASS' : 'FAIL'} ${result.viewport} ${result.theme} ${result.page}${result.pass ? '' : ' · ' + failureLine(result)}`);
          if (session && session.child.exitCode != null) { await closeBrowser(session); session = null; }
        }
      } finally {
        if (session) await closeBrowser(session);
      }
    }

    const failed = results.filter(r => !r.pass);
    const report = {
      generated_at: new Date().toISOString(),
      baseline,
      total: results.length,
      passed: results.length - failed.length,
      failed: failed.length,
      results,
    };
    const reportPath = path.join(outDir, 'report.json');
    fs.writeFileSync(reportPath, JSON.stringify(report, null, 2) + '\n', 'utf8');
    console.log(`完成：${report.passed} 通过 / ${report.failed} 失败 · ${path.relative(REPO_ROOT, reportPath).replace(/\\/g, '/')}`);
    if (failed.length) {
      console.log('失败项：');
      for (const r of failed) console.log(`- ${r.viewport} ${r.theme} ${r.page}: ${failureLine(r)}`);
      process.exitCode = 1;
    }
  } finally {
    await stopServer(server);
  }
}

main().catch(err => {
  console.error(err && err.stack ? err.stack : err);
  process.exitCode = 1;
});
