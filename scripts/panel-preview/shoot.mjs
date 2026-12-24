// 一条命令生成 6 个视口 × 浅/深主题 × 7 个页面的截图和自检报告。
import { spawn } from 'node:child_process';
import fs from 'node:fs';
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

function decodeEntities(text) {
  return text
    .replace(/&lt;/g, '<')
    .replace(/&gt;/g, '>')
    .replace(/&quot;/g, '"')
    .replace(/&#39;/g, "'")
    .replace(/&amp;/g, '&');
}

function parsePreviewReport(dom) {
  const m = dom.match(/<pre[^>]*id="__preview_report"[^>]*>([\s\S]*?)<\/pre>/i);
  if (!m) return { ok: false, errors: [{ type: 'preview', message: 'DOM 中没有 __preview_report' }] };
  try {
    return JSON.parse(decodeEntities(m[1]));
  } catch (err) {
    return { ok: false, errors: [{ type: 'preview', message: '无法解析 __preview_report：' + err.message }] };
  }
}

function runBrowser(browser, args, expectedFile) {
  return new Promise((resolve, reject) => {
    const child = spawn(browser, args, { windowsHide: true, stdio: ['ignore', 'pipe', 'pipe'] });
    let stdout = '';
    let stderr = '';
    let timedOut = false;
    let settled = false;
    let finishTimer = null;
    let pollTimer = null;
    const finish = (code, signal) => {
      if (settled) return;
      settled = true;
      clearTimeout(timer);
      if (finishTimer) clearTimeout(finishTimer);
      if (pollTimer) clearInterval(pollTimer);
      resolve({ code, signal, stdout, stderr, timedOut });
    };
    const finishFromDom = () => {
      if (settled) return;
      let waited = 0;
      pollTimer = setInterval(() => {
        waited += 50;
        if (fs.existsSync(expectedFile) && fs.statSync(expectedFile).size > 0) {
          clearInterval(pollTimer);
          pollTimer = null;
          try { child.kill(); } catch (_) {}
          finish(0, null);
        } else if (waited >= 1200) {
          clearInterval(pollTimer);
          pollTimer = null;
          try { child.kill(); } catch (_) {}
          finish(0, null);
        }
      }, 50);
    };
    child.stdout.on('data', chunk => {
      stdout += chunk.toString();
      if (!settled && !pollTimer && !finishTimer && stdout.includes('</html>')) {
        finishFromDom();
      }
    });
    child.stderr.on('data', chunk => { stderr += chunk.toString(); });
    const timer = setTimeout(() => {
      timedOut = true;
      try { child.kill(); } catch (_) {}
    }, 40000);
    child.on('error', err => { if (!settled) { settled = true; clearTimeout(timer); reject(err); } });
    child.on('exit', (code, signal) => {
      if (!settled) finishTimer = setTimeout(() => finish(code, signal), 120);
    });
    child.on('close', (code, signal) => finish(code, signal));
  });
}

async function runJob(job, browser, profileDir) {
  const args = [
    '--headless=new',
    '--no-sandbox',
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
    `--window-size=${job.viewport.width},${job.viewport.height}`,
    `--user-data-dir=${profileDir}`,
    '--virtual-time-budget=5000',
    `--screenshot=${job.screenshotPath}`,
    '--dump-dom',
    job.url,
  ];
  const run = await runBrowser(browser, args, job.screenshotPath);
  const report = parsePreviewReport(run.stdout || '');
  const shotExists = fs.existsSync(job.screenshotPath) && fs.statSync(job.screenshotPath).size > 0;
  const extraErrors = [];
  if (run.timedOut) extraErrors.push({ type: 'preview', message: '浏览器运行超时' });
  if (run.code !== 0) extraErrors.push({ type: 'preview', message: '浏览器退出码 ' + run.code + (run.signal ? ' / ' + run.signal : '') });
  if (!shotExists) extraErrors.push({ type: 'preview', message: '截图文件未生成' });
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

async function runJobFresh(job, browser) {
  let last = null;
  for (let attempt = 0; attempt < 2; attempt++) {
    const profileDir = fs.mkdtempSync(path.join(os.tmpdir(), 'wb2api-shoot-'));
    try {
      last = await runJob(job, browser, profileDir);
    } finally {
      try { fs.rmSync(profileDir, { recursive: true, force: true, maxRetries: 2, retryDelay: 100 }); } catch (_) {}
    }
    const infraError = (last.report.errors || []).some(e => e && e.type === 'preview');
    if (last.pass || !infraError) return last;
  }
  return last;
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
      while (true) {
        const idx = next++;
        if (idx >= jobs.length) break;
        const job = jobs[idx];
        const result = await runJobFresh(job, browser);
        results[idx] = result;
        completed++;
        const tag = result.pass ? 'PASS' : 'FAIL';
        console.log(`[${String(completed).padStart(2, '0')}/${jobs.length}] ${tag} ${result.viewport} ${result.theme} ${result.page}${result.pass ? '' : ' · ' + failureLine(result)}`);
      }
    };
    await Promise.all(Array.from({ length: Math.min(CONCURRENCY, jobs.length) }, worker));

    // 并发时 Edge 偶尔会因启动竞争超时；剩下的基础设施失败串行再补两轮。
    for (let round = 0; round < 2; round++) {
      const retryIdx = results
        .map((r, i) => ({ r, i }))
        .filter(({ r }) => r && !r.pass && (r.report.errors || []).some(e => e && e.type === 'preview'))
        .map(({ i }) => i);
      if (!retryIdx.length) break;
      console.log(`串行重试 ${retryIdx.length} 个浏览器超时项（第 ${round + 1} 轮）`);
      for (const idx of retryIdx) {
        const result = await runJobFresh(jobs[idx], browser);
        results[idx] = result;
        console.log(`[retry] ${result.pass ? 'PASS' : 'FAIL'} ${result.viewport} ${result.theme} ${result.page}${result.pass ? '' : ' · ' + failureLine(result)}`);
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
