// run-scenarios.mjs — 无感 GUI 回归入口：跑全部场景、逐条 PASS/FAIL、写报告与失败截图
//
// 用法（一般由 scripts/ui-headless-test.ps1 调起，也可以直接 node 跑）：
//   node cmd/desktop/frontend/tools/run-scenarios.mjs
//   node cmd/desktop/frontend/tools/run-scenarios.mjs --list
//   node cmd/desktop/frontend/tools/run-scenarios.mjs --scenario t31-agenda
//   node cmd/desktop/frontend/tools/run-scenarios.mjs --keep-screenshots --out-dir docs
//
// 产物：
//   docs/harness-report.json        本次运行摘要（报告里不留本机绝对路径）
//   docs/harness-fail-<场景>.png    失败场景的整页截图
//   docs/harness-shot-<场景>.png    加 --keep-screenshots 时每个场景都留一张
//
// 退出码：0 = 全部 PASS；1 = 有失败 / 环境起不来。

import fs from 'node:fs';
import path from 'node:path';
import { fileURLToPath, pathToFileURL } from 'node:url';
import { launch, installStubBridge, closeAll } from './headless.mjs';
import { scenarios, baseState, stateMeta } from './scenarios.mjs';

const HERE = path.dirname(fileURLToPath(import.meta.url));
const FRONTEND_DIR = path.resolve(HERE, '..');
const ROOT = path.resolve(FRONTEND_DIR, '..', '..', '..');
const INDEX = path.join(FRONTEND_DIR, 'dist', 'index.html');
const DEFAULT_OUT_DIR = path.join(ROOT, 'docs');

// ---------- 参数 ----------
function parseArgs(argv) {
  const out = { scenario: '', list: false, keep: false, outDir: '', help: false };
  for (let i = 0; i < argv.length; i++) {
    const a = argv[i];
    if (a === '--list') out.list = true;
    else if (a === '--keep-screenshots' || a === '-KeepScreenshots') out.keep = true;
    else if (a === '--help' || a === '-h') out.help = true;
    else if (a === '--scenario' || a === '-Scenario') out.scenario = String(argv[++i] || '');
    else if (a.startsWith('--scenario=')) out.scenario = a.slice('--scenario='.length);
    else if (a === '--out-dir' || a === '-OutDir') out.outDir = String(argv[++i] || '');
    else if (a.startsWith('--out-dir=')) out.outDir = a.slice('--out-dir='.length);
    else {
      console.error('未知参数：' + a);
      out.help = true;
    }
  }
  return out;
}

function printHelp() {
  console.log('无感 GUI 回归（headless Edge + CDP + stub Wails 桥）');
  console.log('');
  console.log('用法：node run-scenarios.mjs [选项]');
  console.log('  --list                 列出全部场景名与标题');
  console.log('  --scenario <name>      只跑一个场景（名称前缀匹配）');
  console.log('  --keep-screenshots     每个场景都截图到 out-dir（默认只截失败场景）');
  console.log('  --out-dir <dir>        报告与截图目录（默认 <仓库>/docs）');
  console.log('  --help                 显示本帮助');
  console.log('');
  console.log('场景：' + scenarios.map((s) => s.name).join(', '));
}

// ---------- 路径 / 报告脱敏 ----------
// docs/*.json 会被 scripts/check-hardcodes.ps1 扫描，报告里不能留本机绝对路径。
const ABS_WIN = /[A-Za-z]:[\\/][^\s"'<>|]*/g;
const ABS_POSIX = /\/(?:Users|home|mnt|tmp)\/[^\s"'<>|]*/g;
function sanitizeText(text) {
  return String(text == null ? '' : text)
    .replace(ABS_WIN, '<abs-path>')
    .replace(ABS_POSIX, '<abs-path>');
}
function sanitizeValue(value, depth = 0) {
  if (value == null || depth > 6) return value;
  if (typeof value === 'string') return sanitizeText(value);
  if (Array.isArray(value)) return value.map((v) => sanitizeValue(v, depth + 1));
  if (typeof value === 'object') {
    const out = {};
    for (const key of Object.keys(value)) out[key] = sanitizeValue(value[key], depth + 1);
    return out;
  }
  return value;
}
function relPath(filePath) {
  if (!filePath) return null;
  const rel = path.relative(ROOT, filePath);
  if (!rel || rel.startsWith('..')) return '<outside-repo>';
  return rel.split(path.sep).join('/');
}
function safeJson(value) {
  try {
    const text = typeof value === 'string' ? value : JSON.stringify(value);
    return text.length > 400 ? text.slice(0, 400) + '…' : text;
  } catch (e) {
    return String(value);
  }
}

// ---------- 单场景准备 / 执行 ----------
async function preparePage(page, scenario, state, meta) {
  await installStubBridge(page, { state, handlers: scenario.handlers || {}, reload: false });
  const viewport = scenario.viewport || {};
  await page.setViewport(viewport.width || 1440, viewport.height || 900, viewport.scale || 1);
  await page.goto(pathToFileURL(INDEX).href);
  // 等壳的第一次 GetState / 日程表 refresh 落地（与 index.html 里 300ms 的启动节奏一致）
  await page.waitFor(() => {
    const el = document.getElementById('modeText');
    return !!el && el.textContent !== '连接中…';
  }, 15000);
  await page.waitFor(() => {
    const label = document.getElementById('calWeekLabel');
    return !!label && label.textContent.indexOf('—') < 0;
  }, 15000);
  // 首次使用向导：底层的 localStorage 标记通常已生效；万一弹了，点「稍后」关掉
  await page.dismissOnboarding();
  await page.waitFor(() => {
    const mask = document.getElementById('onbMask');
    return !mask || mask.hidden;
  }, 5000);
  return { meta };
}

async function runScenario(page, scenario, options) {
  const startedAt = Date.now();
  const checks = [];
  const screenshots = [];
  const check = (title, ok, detail) => {
    checks.push({ title, ok: !!ok, detail: ok ? undefined : detail });
  };
  // 场景内的定点截图（存 out-dir/screenshot-<name>.png），用于文档配图；
  // 与失败截图分开：失败截图只是取证，这个是场景主动要求留档的。
  const shot = async (name) => {
    const file = path.join(options.outDir, 'screenshot-' + name + '.png');
    await page.screenshot(file);
    const rel = relPath(file);
    screenshots.push(rel);
    return rel;
  };

  const state = typeof scenario.state === 'function' ? scenario.state() : baseState();
  const meta = stateMeta(state);
  let thrown = null;
  try {
    await preparePage(page, scenario, state, meta);
    await scenario.run(page, { check, state, meta, page, shot });
  } catch (err) {
    thrown = err;
  }
  // 控制台错误 / 未捕获异常：场景跑完统一断言 0
  const appErrors = page.errors.slice();
  check('页面 0 console error / 未捕获异常', appErrors.length === 0, appErrors.slice(0, 5).map((e) => e.kind + ': ' + String(e.text || '').slice(0, 200)));

  const failed = checks.filter((c) => !c.ok);
  const ok = !thrown && failed.length === 0;
  let failShot = null;
  if (!ok) {
    try {
      failShot = await page.screenshot(path.join(options.outDir, 'harness-fail-' + scenario.name + '.png'));
    } catch (err) { /* 截图失败不掩盖真正的失败原因 */ }
  } else if (options.keep) {
    try {
      failShot = await page.screenshot(path.join(options.outDir, 'harness-shot-' + scenario.name + '.png'));
    } catch (err) { /* 同上 */ }
  }
  const elapsed = Date.now() - startedAt;
  console.log((ok ? 'PASS' : 'FAIL') + '  ' + scenario.name.padEnd(15) + scenario.title + '  (' + checks.length + ' checks, ' + elapsed + 'ms)');
  if (!ok) {
    if (thrown) console.log('      ! ' + thrown.message);
    for (const f of failed) console.log('      ✗ ' + f.title + (f.detail === undefined ? '' : ' :: ' + safeJson(f.detail)));
  }
  for (const s of screenshots) console.log('      📷 ' + s);
  return {
    name: scenario.name,
    title: scenario.title,
    ok,
    checks: checks.length,
    failed: failed.length,
    failures: failed.map((f) => ({ title: f.title, detail: f.detail })),
    screenshots,
    error: thrown ? thrown.message : undefined,
    screenshot: relPath(failShot),
    ms: elapsed,
  };
}

function writeReport(reportPath, report) {
  const clean = sanitizeValue(report);
  fs.writeFileSync(reportPath, JSON.stringify(clean, null, 2) + '\n', 'utf8');
}

// ---------- 主流程 ----------
async function main() {
  const args = parseArgs(process.argv.slice(2));
  if (args.help) {
    printHelp();
    return 0;
  }
  if (args.list) {
    for (const s of scenarios) console.log(s.name + '\t' + s.title);
    return 0;
  }
  if (!fs.existsSync(INDEX)) {
    console.error('找不到成品页面：' + relPath(INDEX) + '（期望 dist/index.html）');
    return 1;
  }

  let selected = scenarios;
  if (args.scenario) {
    selected = scenarios.filter((s) => s.name === args.scenario || s.name.indexOf(args.scenario) === 0);
    if (!selected.length) {
      console.error('未知场景：' + args.scenario + '\n可选：' + scenarios.map((s) => s.name).join(', '));
      return 1;
    }
  }

  const outDir = args.outDir ? path.resolve(process.cwd(), args.outDir) : DEFAULT_OUT_DIR;
  fs.mkdirSync(outDir, { recursive: true });
  const reportPath = path.join(outDir, 'harness-report.json');
  const startedAt = new Date();
  const results = [];
  let harnessError = null;
  let cleanup = [];
  let page = null;

  console.log('无感 GUI 回归 · headless Edge + CDP + stub Wails 桥');
  console.log('页面：' + relPath(INDEX));
  console.log('场景：' + selected.length + ' 个' + (args.scenario ? '（筛选：' + args.scenario + '）' : ''));
  console.log('');
  try {
    page = await launch({ width: 1440, height: 900 });
    console.log('headless Edge ' + page.browserLabel + ' · CDP 端口 ' + page.port + ' · Node ' + process.version);
    console.log('');
    for (const scenario of selected) {
      results.push(await runScenario(page, scenario, { outDir, keep: args.keep }));
    }
  } catch (err) {
    harnessError = err;
  } finally {
    try {
      cleanup = await closeAll();
    } catch (err) {
      if (!harnessError) harnessError = err;
    }
  }

  const durationMs = Date.now() - startedAt.getTime();
  const passed = results.filter((r) => r.ok).length;
  const failed = results.length - passed;
  const cleanupOk = cleanup.length > 0 && cleanup.every((c) => c.tempDirRemoved && c.portReleased);
  const ok = !harnessError && failed === 0 && cleanupOk;

  console.log('');
  if (harnessError) {
    console.log('HARNESS_ERROR：' + harnessError.message);
    console.log('');
  }
  for (const c of cleanup) {
    console.log(
      '清理：pid=' + (c.pid || '-') +
      ' 进程树已结束；临时目录已删=' + c.tempDirRemoved +
      '；调试端口 ' + c.port + ' 已释放=' + c.portReleased
    );
  }
  console.log('汇总：PASS=' + passed + ' FAIL=' + failed + (harnessError ? ' HARNESS_ERROR=1' : '') + '，耗时 ' + (durationMs / 1000).toFixed(1) + 's');
  const shots = results.map((r) => r.screenshot).filter(Boolean);
  if (shots.length) {
    console.log('截图：');
    for (const s of shots) console.log('  ' + s);
  }

  const report = {
    harness: 'ui-headless',
    generatedAt: startedAt.toISOString(),
    durationMs,
    node: process.version,
    edge: page ? page.browserLabel : null,
    index: relPath(INDEX),
    outDir: relPath(outDir),
    viewport: '1440x900',
    total: results.length,
    passed,
    failed,
    ok,
    cleanup: cleanup.map((c) => ({ pid: c.pid, tempDirRemoved: c.tempDirRemoved, portReleased: c.portReleased })),
    error: harnessError ? harnessError.message : undefined,
    scenarios: results,
  };
  writeReport(reportPath, report);
  console.log('报告：' + relPath(reportPath));
  console.log(ok ? 'RESULT=OK' : 'RESULT=FAILED');
  return ok ? 0 : 1;
}

main()
  .then((code) => process.exit(code))
  .catch((err) => {
    console.error('HARNESS_ERROR：' + ((err && err.stack) || err));
    process.exit(1);
  });
