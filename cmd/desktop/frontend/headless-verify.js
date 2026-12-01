// 无感验证：headless Edge + CDP（不启动任何 GUI、不移动真实鼠标、不发真实按键）。
//
// 做什么：
//   1) 用 msedge --headless=new --remote-debugging-port=<port> --user-data-dir=<临时目录> 打开成品
//      cmd/desktop/frontend/dist/index.html（file:// 直开，无需 Wails）。
//   2) 注入 stub `window.go.main.App`（GetState 返回构造好的 state：1 个保留段 + 24 条租约 +
//      14 条待批准 + 14 个今日可用时段），让页面按真实数据渲染。
//   3) 用 Runtime.evaluate 派发合成事件（click / pointerdown / keydown / requestSubmit），断言：
//      点保留段块 → 块旁弹层出现、位置贴着块且不遮块、页面 scrollY 不变；
//      字段齐全、保存调 stub SaveReserved 且参数正确、列表/周视图立即刷新；
//      删除先出现二次确认（「确定删除该保留段？」）再调 DeleteReserved；Esc / 点外部关闭；
//      新增保留段复用同一弹层（标题「新增保留段」）；
//      三个小栏目折叠/展开、标题数量（租约（24））、内容区 scrollHeight>clientHeight、overflow-y/max-height。
//   4) Page.captureScreenshot 存 docs/screenshot-popover-*.png。
//   5) 结束时 taskkill 整个 headless 进程树 + 删临时目录，不留后台进程。
//
// 跑法：node headless-verify.js
// 退出码：0 = 全过；1 = 有断言失败或环境起不来。
const fs = require('fs');
const os = require('os');
const path = require('path');
const { spawn, spawnSync } = require('child_process');
const { pathToFileURL } = require('url');

const root = path.resolve(__dirname, '..', '..', '..');   // worktree 根（cmd/desktop/frontend → 根）
const indexPath = path.join(__dirname, 'dist', 'index.html');
const docsDir = path.join(root, 'docs');

let pass = 0, fail = 0;
function check(name, cond, detail) {
  if (cond) { pass++; }
  else { fail++; console.log(`FAIL ${name}${detail === undefined ? '' : ' :: ' + JSON.stringify(detail)}`); }
}
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));

// ---------- 找 msedge：从环境变量推，不写死本机绝对路径 ----------
function findEdge() {
  const cands = [];
  if (process.env.PROGRAMFILES) cands.push(path.join(process.env.PROGRAMFILES, 'Microsoft', 'Edge', 'Application', 'msedge.exe'));
  if (process.env['PROGRAMFILES(X86)']) cands.push(path.join(process.env['PROGRAMFILES(X86)'], 'Microsoft', 'Edge', 'Application', 'msedge.exe'));
  if (process.env.LOCALAPPDATA) cands.push(path.join(process.env.LOCALAPPDATA, 'Microsoft', 'Edge', 'Application', 'msedge.exe'));
  for (const c of cands) if (fs.existsSync(c)) return c;
  throw new Error('找不到 msedge.exe（已试：' + cands.join(' | ') + '）');
}

async function httpJson(url) {
  const r = await fetch(url);
  return r.json();
}

// 极简 CDP 客户端（Node 内置 fetch + 全局 WebSocket，无新依赖）
async function connectCdp(port) {
  const deadline = Date.now() + 20000;
  let wsUrl = null;
  while (Date.now() < deadline) {
    try {
      const list = await httpJson(`http://127.0.0.1:${port}/json/list`);
      const page = (list || []).find((t) => t.type === 'page' && t.webSocketDebuggerUrl);
      if (page) { wsUrl = page.webSocketDebuggerUrl; break; }
    } catch (e) { /* 还没起来 */ }
    await sleep(150);
  }
  if (!wsUrl) throw new Error('CDP 页面目标未就绪（端口 ' + port + '）');
  const ws = new WebSocket(wsUrl);
  await new Promise((res, rej) => {
    ws.addEventListener('open', res, { once: true });
    ws.addEventListener('error', () => rej(new Error('CDP WebSocket 连接失败')), { once: true });
  });
  let seq = 0;
  const waits = new Map();
  const events = [];
  ws.addEventListener('message', (ev) => {
    const msg = JSON.parse(ev.data);
    if (msg.id && waits.has(msg.id)) {
      const w = waits.get(msg.id); waits.delete(msg.id);
      if (msg.error) w.rej(new Error(JSON.stringify(msg.error))); else w.res(msg.result);
    } else events.push(msg);
  });
  return {
    events,
    send(method, params) {
      const id = ++seq;
      return new Promise((res, rej) => {
        waits.set(id, { res, rej });
        ws.send(JSON.stringify({ id, method, params: params || {} }));
      });
    },
    close() { try { ws.close(); } catch (e) { /* ignore */ } },
  };
}

async function ev(client, expr) {
  const r = await client.send('Runtime.evaluate', {
    expression: expr, returnByValue: true, awaitPromise: true, userGesture: true,
  });
  if (r.exceptionDetails) {
    const d = r.exceptionDetails;
    throw new Error('页面异常: ' + ((d.exception && d.exception.description) || d.text));
  }
  return r.result.value;
}

async function waitFor(client, expr, timeout) {
  const deadline = Date.now() + (timeout || 5000);
  while (Date.now() < deadline) {
    try { if (await ev(client, expr)) return true; } catch (e) { /* 页面还没就绪 */ }
    await sleep(100);
  }
  return false;
}

// ---------- 注入的 stub Wails 桥 + 构造 state（在页面脚本之前执行）----------
const STUB = `
(function () {
  var pad = function (n) { return String(n).padStart(2, "0"); };
  var d = new Date();
  var today = d.getFullYear() + "-" + pad(d.getMonth() + 1) + "-" + pad(d.getDate());
  var nowIso = today + "T21:45:10";
  var leases = [];
  for (var i = 1; i <= 24; i++) leases.push({ id: "lease" + i, taskId: "task" + i, title: "任务 " + i,
    resources: { gpu: 1 }, expiresAt: nowIso, expired: false });
  var pending = [];
  for (var j = 1; j <= 14; j++) pending.push({ id: "pending" + j, title: "待批准任务 " + j,
    reason: "保留时段需批准", resources: { cpu: 2 } });
  var awayWindows = [];
  for (var k = 1; k <= 14; k++) awayWindows.push({ start: today + "T0" + ((k % 9) + 1) + ":00:00",
    end: today + "T09:00:00", title: "日程 " + k });
  var state = {
    now: nowIso, mode: "reserved", currentWeek: 15, currentReserved: null, currentAway: null,
    ledger: {
      vram: { ok: true, totalGB: 24, usedGB: 10, reservedGB: 0, freeRealGB: 14 },
      ram: { ok: true, totalGB: 64, loadPct: 20, freeRealGB: 40 },
      cpu: { ok: true, utilPct: 12 },
      foreground: { busy: false, detected: [] }
    },
    leases: leases, pending: pending, awayWindows: awayWindows, tasks: [],
    // 一条与保留段（19:00–22:00）时间重叠的日程：验证日程块画在保留段之上、仍然可点
    calendar: [{ id: "c1", title: "晚自习课程", days: [1], start: "19:00", end: "20:00",
      weeks: null, bufferBefore: 0, bufferAfter: 0, color: "" }],
    reserved: [{ id: "r1", title: "晚自习保留", days: [1, 2, 3, 4, 5, 6, 7],
      start: "19:00", end: "22:00", enabled: true }],
    settings: { termStart: "2026-08-24", defaultBufferBefore: 10, defaultBufferAfter: 30,
      historyRetentionDays: 0, aiAccessMode: "readonly", lanAccess: false, lanPort: 0,
      localAuthRequired: false, foreignScanEnabled: true, foreignScanUnknown: false, servicePort: 0 }
  };
  var calls = [];
  window.__headless = { calls: calls, state: state };
  var ok = '{"ok":true}';
  var app = {
    GetState: function () { return JSON.stringify(state); },
    SaveReserved: function (body) {
      calls.push(["SaveReserved", body]);
      var b = JSON.parse(body);
      if (b.id) {
        var hit = state.reserved.filter(function (x) { return x.id === b.id; })[0];
        if (hit) { for (var key in b) if (Object.prototype.hasOwnProperty.call(b, key)) hit[key] = b[key]; }
      } else {
        b.id = "r" + (state.reserved.length + 1);
        state.reserved.push(b);
      }
      return ok;
    },
    DeleteReserved: function (body) {
      calls.push(["DeleteReserved", body]);
      var b = JSON.parse(body);
      state.reserved = state.reserved.filter(function (x) { return x.id !== b.id; });
      return ok;
    },
    SaveCalendar: function (body) { calls.push(["SaveCalendar", body]); return ok; },
    DeleteCalendar: function (body) { calls.push(["DeleteCalendar", body]); return ok; },
    GetHistory: function () { return '{"items":[],"retentionDays":0}'; },
    GetDurationStats: function () { return '{"items":[]}'; },
    GetPaths: function () { return '{"dbPath":"","baseUrl":"","dataDir":"","logDir":""}'; },
    Version: function () { return "headless"; },
    GetSettings: function () { return JSON.stringify(state.settings); },
    GetLANToken: function () { return "headless-token"; },
    GetForeign: function () { return '{"items":[]}'; },
    GetTimetableTemplate: function () { return '{"contentBase64":""}'; }
  };
  var App = new Proxy(app, {
    // 真实 Wails 绑定返回 Promise（有的脚本直接用 .then），所以这里一律包成 Promise
    get: function (t, k) {
      var f = (k in t) ? t[k] : function () { return ok; };
      return function () { return Promise.resolve(f.apply(null, arguments)); };
    }
  });
  window.go = { main: { App: App } };
  try { localStorage.setItem("arbiter.onboarded.v2", "1"); } catch (e) { /* file:// 可能不允许 */ }
})();
`;

const RECT = `(function (r) { return { top: r.top, left: r.left, right: r.right, bottom: r.bottom, width: r.width, height: r.height }; })`;

async function main() {
  if (!fs.existsSync(indexPath)) throw new Error('找不到 dist/index.html：' + indexPath);
  fs.mkdirSync(docsDir, { recursive: true });
  const edge = findEdge();

  // 找一个空闲端口
  const net = require('net');
  const port = await new Promise((res, rej) => {
    const s = net.createServer();
    s.listen(0, '127.0.0.1', () => { const p = s.address().port; s.close(() => res(p)); });
    s.on('error', rej);
  });
  const tmpDir = path.join(os.tmpdir(), 'arbiter-headless-' + process.pid + '-' + Date.now());
  fs.mkdirSync(tmpDir, { recursive: true });

  const args = [
    '--headless=new',
    '--disable-gpu',
    '--no-first-run',
    '--no-default-browser-check',
    '--disable-extensions',
    '--disable-background-networking',
    '--disable-sync',
    '--mute-audio',
    '--window-size=1280,900',
    '--remote-debugging-port=' + port,
    '--user-data-dir=' + tmpDir,
    'about:blank',
  ];
  console.log('启动 headless Edge：' + edge);
  console.log('  port=' + port + ' user-data-dir=' + tmpDir);
  const child = spawn(edge, args, { stdio: 'ignore' });
  const shots = [];
  let client = null;
  try {
    client = await connectCdp(port);
    console.log('CDP 已连接：' + (client.events.length === 0 ? 'ok' : 'ok'));
    await client.send('Page.enable');
    await client.send('Runtime.enable');
    await client.send('Emulation.setDeviceMetricsOverride', { width: 1280, height: 900, deviceScaleFactor: 1, mobile: false });
    await client.send('Page.addScriptToEvaluateOnNewDocument', { source: STUB });
    await client.send('Page.navigate', { url: pathToFileURL(indexPath).href });

    const ready = await waitFor(client, `document.readyState === 'complete' && document.querySelectorAll('.resv-blk').length === 7`, 15000);
    if (!ready) throw new Error('页面没渲染出 7 个保留段块（等待超时）');
    // 关闭首次使用向导遮罩（file:// 下 localStorage 可能不可用，向导会自动弹）
    await ev(client, `(function () { var m = document.getElementById('onbMask'); if (m) m.hidden = true; return true; })()`);

    const shot = async (name) => {
      const r = await client.send('Page.captureScreenshot', { format: 'png', captureBeyondViewport: false });
      const out = path.join(docsDir, name);
      fs.writeFileSync(out, Buffer.from(r.data, 'base64'));
      shots.push(out);
      return out;
    };

    // ========== A0. 重叠时日程块画在保留段之上（保留段不挡日程，T17 编辑/拖拽不回退）==========
    const overlap = await ev(client, `(async function () {
      var card = document.getElementById('cardCalendar');
      card.open = true;
      window.scrollTo(0, card.getBoundingClientRect().top + window.scrollY - 6);
      document.getElementById('calScroll').scrollTop = 380;
      await new Promise(function (r) { setTimeout(r, 150); });
      var calBlk = document.querySelector('.cal-col[data-day="1"] .blk[data-id="c1"]');
      var resvBlk = document.querySelector('.cal-col[data-day="1"] .resv-blk');
      if (!calBlk || !resvBlk) return { ok: false, hasCal: !!calBlk, hasResv: !!resvBlk };
      var r = calBlk.getBoundingClientRect();
      var hit = document.elementFromPoint(r.left + 12, r.top + r.height / 2);
      return { ok: true, hitCal: !!(hit && hit.closest('.blk[data-id="c1"]')), hitResv: !!(hit && hit.closest('.resv-blk')), hit: hit ? hit.className : null };
    })()`);
    check('重叠时日程块盖在保留段上面（点得到日程）', overlap.ok === true && overlap.hitCal === true && overlap.hitResv === false, overlap);
    await ev(client, `window.scrollTo(0, 0)`);

    // ========== A. 三个小栏目：折叠标题数量 / 滚动容器 ==========
    const folds = await ev(client, `(function () {
      var ids = ['foldLeases', 'foldPending', 'foldAway'];
      var out = {};
      ids.forEach(function (id) {
        var d = document.getElementById(id);
        d.open = true;
        var body = d.querySelector('.fold-body');
        var cs = getComputedStyle(body);
        out[id] = {
          title: d.querySelector('.fold-title').textContent,
          overflowY: cs.overflowY,
          maxHeight: cs.maxHeight,
          scrollH: body.scrollHeight,
          clientH: body.clientHeight
        };
      });
      return out;
    })()`);
    check('折叠标题 租约（24）', folds.foldLeases.title === '租约（24）', folds.foldLeases.title);
    check('折叠标题 待批准（14）', folds.foldPending.title === '待批准（14）', folds.foldPending.title);
    check('折叠标题 今日可用时段（14）', folds.foldAway.title === '今日可用时段（14）', folds.foldAway.title);
    check('租约内容区 overflow-y:auto', folds.foldLeases.overflowY === 'auto', folds.foldLeases.overflowY);
    check('租约内容区 max-height:320px', folds.foldLeases.maxHeight === '320px', folds.foldLeases.maxHeight);
    check('租约内容区出现纵向滚动（scrollHeight>clientHeight）', folds.foldLeases.scrollH > folds.foldLeases.clientH, folds.foldLeases);
    check('待批准内容区出现纵向滚动', folds.foldPending.scrollH > folds.foldPending.clientH, folds.foldPending);
    check('今日可用时段内容区出现纵向滚动', folds.foldAway.scrollH > folds.foldAway.clientH, folds.foldAway);
    check('三个 section 都是可折叠 details', await ev(client, `['foldLeases','foldPending','foldAway'].every(function (id) { var d = document.getElementById(id); return d && d.tagName === 'DETAILS' && d.classList.contains('fold'); })`));

    // 折叠/展开（点标题行），折叠时内容区不占高度
    const toggled = await ev(client, `(async function () {
      var d = document.getElementById('foldLeases');
      var s = d.querySelector('summary');
      var openH = d.getBoundingClientRect().height;
      s.click();
      await new Promise(function (r) { setTimeout(r, 150); });
      var closedH = d.getBoundingClientRect().height;
      var bodyClosedH = d.querySelector('.fold-body').clientHeight;
      var closed = d.open === false && closedH < openH - 20;
      var stored = null;
      try { stored = localStorage.getItem('arbiter.desk.folds.v1'); } catch (e) { stored = 'unavailable'; }
      s.click();
      await new Promise(function (r) { setTimeout(r, 150); });
      var reopened = d.open === true && d.querySelector('.fold-body').clientHeight > 0;
      return { closed: closed, reopened: reopened, openH: openH, closedH: closedH, bodyClosedH: bodyClosedH, stored: stored };
    })()`);
    check('点标题折叠（高度变小、内容区不占高度）', toggled.closed === true, toggled);
    check('再点标题展开', toggled.reopened === true, toggled);
    check('折叠状态写 localStorage（折叠后记 false；不可用则跳过）', toggled.stored === 'unavailable' ? true : (typeof toggled.stored === 'string' && toggled.stored.indexOf('"leases":false') >= 0), toggled.stored);

    // 截图 3：三栏目（页面顶部）
    await ev(client, `window.scrollTo(0, 0)`);
    await sleep(120);
    await shot('screenshot-popover-folds.png');

    // ========== B. 点周视图保留段块 → 块旁弹层（不滚动）==========
    await ev(client, `(async function () {
      var card = document.getElementById('cardCalendar');
      card.open = true;
      window.scrollTo(0, card.getBoundingClientRect().top + window.scrollY - 6);
      document.getElementById('calScroll').scrollTop = 380;
      await new Promise(function (r) { setTimeout(r, 120); });
      return window.scrollY;
    })()`);
    const opened = await ev(client, `(function () {
      var blocks = Array.prototype.slice.call(document.querySelectorAll('.resv-blk'));
      var visible = blocks.filter(function (b) {
        var r = b.getBoundingClientRect();
        return r.top > 90 && r.bottom < window.innerHeight - 24;
      })[0];
      var blk = visible || blocks[0];
      var before = window.scrollY;
      blk.click();
      var pop = document.getElementById('resvPop');
      var pr = pop.getBoundingClientRect(), br = blk.getBoundingClientRect();
      var RECT = ${RECT};
      return {
        hidden: pop.hidden,
        before: before, after: window.scrollY,
        pop: RECT(pr), blk: RECT(br),
        viewport: { w: window.innerWidth, h: window.innerHeight },
        title: document.getElementById('resvPopTitle').textContent,
        titleValue: document.getElementById('rpTitle').value,
        startValue: document.getElementById('rpStart').value,
        endValue: document.getElementById('rpEnd').value,
        titleType: document.getElementById('rpTitle').type,
        startType: document.getElementById('rpStart').type,
        endType: document.getElementById('rpEnd').type,
        saveType: document.getElementById('rpSave').type,
        deleteHidden: document.getElementById('rpDelete').hidden,
        cancelText: document.getElementById('rpCancel').textContent,
        saveText: document.getElementById('rpSave').textContent,
        side: pop.dataset.side, align: pop.dataset.align,
        blkCount: blocks.length
      };
    })()`);
    check('周视图有 7 个保留段块（周一到周日）', opened.blkCount === 7, opened.blkCount);
    check('点保留段块后弹层出现', opened.hidden === false, opened);
    check('弹层标题「编辑保留段」', opened.title === '编辑保留段', opened.title);
    check('字段 名称/开始/结束 都是 input', opened.titleType === 'text' && opened.startType === 'time' && opened.endType === 'time', [opened.titleType, opened.startType, opened.endType]);
    check('字段值回填（名称/开始/结束）', opened.titleValue === '晚自习保留' && opened.startValue === '19:00' && opened.endValue === '22:00', [opened.titleValue, opened.startValue, opened.endValue]);
    check('保存/取消按钮文案', opened.saveText === '保存' && opened.cancelText === '取消', [opened.saveText, opened.cancelText]);
    check('保存按钮是 submit（Enter 提交）', opened.saveType === 'submit', opened.saveType);
    check('删除对已有条目显示', opened.deleteHidden === false, opened.deleteHidden);
    check('点击不滚动页面（scrollY 不变）', opened.before === opened.after, [opened.before, opened.after]);
    // 位置：贴着块（上下间距 6–60px），不遮住块，且在视口内
    const gap = opened.pop.top >= opened.blk.bottom ? opened.pop.top - opened.blk.bottom : opened.blk.top - opened.pop.bottom;
    check('弹层贴着块（间距 6–60px）', gap >= 6 && gap <= 60, gap);
    check('弹层不遮住被编辑的块', (opened.pop.top >= opened.blk.bottom - 1) || (opened.pop.bottom <= opened.blk.top + 1), [opened.pop, opened.blk]);
    check('弹层在视口内（自动避让边缘）', opened.pop.left >= 0 && opened.pop.top >= 0 && opened.pop.right <= opened.viewport.w + 1 && opened.pop.bottom <= opened.viewport.h + 1, [opened.pop, opened.viewport]);
    check('弹层记录了放置方向', opened.side === 'bottom' || opened.side === 'top', opened.side);
    await sleep(120);
    await shot('screenshot-popover-block.png');

    // ========== C. 保存：改字段 → SaveReserved 参数正确 → 弹层关 + 立即刷新 ==========
    const saved = await ev(client, `(function () {
      function set(id, v) { var el = document.getElementById(id); el.value = v; el.dispatchEvent(new Event('input', { bubbles: true })); }
      set('rpTitle', '晚自习保留2');
      set('rpStart', '20:00');
      set('rpEnd', '23:00');
      document.getElementById('rpSave').click();
      return true;
    })()`);
    const savedOk = await waitFor(client, `document.getElementById('resvPop').hidden === true && document.querySelectorAll('.resv-row').length === 1 && document.querySelector('.resv-row .resv-name').textContent === '晚自习保留2'`, 6000);
    check('保存后弹层关闭 + 列表立即刷新', savedOk === true);
    const calls1 = await ev(client, `JSON.parse(JSON.stringify(window.__headless.calls))`);
    const saveCall = (calls1 || []).filter((c) => c[0] === 'SaveReserved')[0];
    check('保存调用了 SaveReserved', !!saveCall, calls1 && calls1.map((c) => c[0]));
    let saveBody = {};
    try { saveBody = JSON.parse(saveCall[1]); } catch (e) { saveBody = {}; }
    check('SaveReserved 带 id（编辑已有）', saveBody.id === 'r1', saveBody.id);
    check('SaveReserved 名称正确', saveBody.title === '晚自习保留2', saveBody.title);
    check('SaveReserved 开始/结束正确', saveBody.start === '20:00' && saveBody.end === '23:00', [saveBody.start, saveBody.end]);
    check('SaveReserved days 全周', JSON.stringify(saveBody.days) === JSON.stringify([1, 2, 3, 4, 5, 6, 7]), saveBody.days);
    check('SaveReserved 保留启用态', saveBody.enabled === true, saveBody.enabled);
    check('保存后周视图立即刷新（块文字更新）', await waitFor(client, `(function () { var b = document.querySelector('.resv-blk'); return !!b && b.querySelector('.t').textContent === '晚自习保留2' && b.querySelector('.s').textContent === '20:00-23:00'; })()`, 4000));

    // ========== D. 删除：二次确认 → DeleteReserved ==========
    await ev(client, `document.querySelector('[data-resvrow]').click()`);
    check('点管理列表条目也会打开弹层', await waitFor(client, `document.getElementById('resvPop').hidden === false`, 2000));
    await ev(client, `document.getElementById('rpDelete').click()`);
    const confirmShown = await waitFor(client, `document.getElementById('mask').hidden === false`, 3000);
    check('删除先出现二次确认框', confirmShown === true);
    const dlgTitle = await ev(client, `document.getElementById('dlgTitle').textContent`);
    check('二次确认文案「确定删除该保留段？」', dlgTitle === '确定删除该保留段？', dlgTitle);
    // 先点取消：不应删除
    await ev(client, `document.getElementById('dlgCancel').click()`);
    await sleep(150);
    check('确认框点取消不删除（弹层还开着）', await ev(client, `document.getElementById('resvPop').hidden === false`));
    check('取消后没有发 DeleteReserved', (await ev(client, `window.__headless.calls.filter(function (c) { return c[0] === 'DeleteReserved'; }).length`)) === 0);
    // 再点删除 + 确认
    await ev(client, `document.getElementById('rpDelete').click()`);
    await waitFor(client, `document.getElementById('mask').hidden === false`, 3000);
    await ev(client, `document.getElementById('dlgOk').click()`);
    const deletedOk = await waitFor(client, `document.getElementById('resvPop').hidden === true && document.querySelectorAll('.resv-blk').length === 0 && document.getElementById('resvList').textContent.indexOf('暂无保留段') >= 0`, 6000);
    check('确认后删除：弹层关闭 + 周视图/列表立即刷新', deletedOk === true);
    const calls2 = await ev(client, `JSON.parse(JSON.stringify(window.__headless.calls))`);
    const delCall = (calls2 || []).filter((c) => c[0] === 'DeleteReserved')[0];
    check('确认后调用了 DeleteReserved', !!delCall, calls2 && calls2.map((c) => c[0]));
    let delBody = {};
    try { delBody = JSON.parse(delCall[1]); } catch (e) { delBody = {}; }
    check('DeleteReserved 带正确 id', delBody.id === 'r1', delBody.id);
    check('删除后提示未启用状态（resvHint 出现）', await ev(client, `document.getElementById('resvHint').hidden === false`));

    // ========== E. 关闭方式：Esc / 点外部 / 取消 ==========
    await ev(client, `document.getElementById('resvNewBtn').click()`);
    check('弹层关闭后可通过「新增保留段」重新打开（标题「新增保留段」）', await ev(client, `document.getElementById('resvPop').hidden === false && document.getElementById('resvPopTitle').textContent === '新增保留段'`));
    check('新增态不显示删除按钮', await ev(client, `document.getElementById('rpDelete').hidden === true`));
    check('新增态默认 19:00–23:59（24:00 的 time 控件表示）', await ev(client, `document.getElementById('rpStart').value === '19:00' && document.getElementById('rpEnd').value === '23:59'`));
    await ev(client, `document.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true }))`);
    await sleep(120);
    check('Esc 关闭弹层', await ev(client, `document.getElementById('resvPop').hidden === true`));
    await ev(client, `document.getElementById('resvNewBtn').click()`);
    check('再次打开（点外部前）', await ev(client, `document.getElementById('resvPop').hidden === false`));
    await ev(client, `document.body.dispatchEvent(new PointerEvent('pointerdown', { bubbles: true }))`);
    await sleep(120);
    check('点弹层外关闭', await ev(client, `document.getElementById('resvPop').hidden === true`));
    await ev(client, `document.getElementById('resvNewBtn').click()`);
    await ev(client, `document.getElementById('rpCancel').click()`);
    await sleep(120);
    check('取消按钮关闭', await ev(client, `document.getElementById('resvPop').hidden === true`));

    // ========== F. 新增保留段复用同一弹层（form.requestSubmit = Enter 提交）==========
    await ev(client, `(function () {
      document.getElementById('resvNewBtn').click();
      function set(id, v) { var el = document.getElementById(id); el.value = v; el.dispatchEvent(new Event('input', { bubbles: true })); }
      set('rpTitle', '新增保留段A');
      set('rpStart', '08:00');
      set('rpEnd', '09:30');
      document.getElementById('resvForm').requestSubmit();
      return true;
    })()`);
    const createdOk = await waitFor(client, `(function () {
      if (document.getElementById('resvPop').hidden !== true) return false;
      var rows = document.querySelectorAll('.resv-row');
      return rows.length === 1 && rows[0].querySelector('.resv-name').textContent === '新增保留段A';
    })()`, 6000);
    check('新增保存后弹层关闭 + 列表刷新', createdOk === true);
    const calls3 = await ev(client, `JSON.parse(JSON.stringify(window.__headless.calls))`);
    const newCall = (calls3 || []).filter((c) => c[0] === 'SaveReserved')[1];
    check('新增走同一个 SaveReserved', !!newCall, calls3 && calls3.map((c) => c[0]));
    let newBody = {};
    try { newBody = JSON.parse(newCall[1]); } catch (e) { newBody = {}; }
    check('新增不带 id', !Object.prototype.hasOwnProperty.call(newBody, 'id'), newBody);
    check('新增名称/时间正确', newBody.title === '新增保留段A' && newBody.start === '08:00' && newBody.end === '09:30', newBody);
    check('新增后周视图出现 7 个保留段块', await waitFor(client, `document.querySelectorAll('.resv-blk').length === 7`, 4000));

    // 截图 2：管理列表 + 「新增保留段」入口（滚到卡片处）
    await ev(client, `(async function () {
      var card = document.getElementById('cardReserved');
      card.open = true;
      window.scrollTo(0, card.getBoundingClientRect().top + window.scrollY - 60);
      await new Promise(function (r) { setTimeout(r, 100); });
      document.getElementById('resvNewBtn').click();
      return true;
    })()`);
    await sleep(160);
    await shot('screenshot-popover-new.png');
    await ev(client, `document.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true }))`);

    // ========== G. 窄窗口：弹层自动避让，不遮住被编辑块 ==========
    await client.send('Emulation.setDeviceMetricsOverride', { width: 360, height: 640, deviceScaleFactor: 1, mobile: false });
    await sleep(150);
    const narrow = await ev(client, `(async function () {
      var blocks = Array.prototype.slice.call(document.querySelectorAll('.resv-blk'));
      var blk = blocks[0];
      var card = document.getElementById('cardCalendar');
      card.open = true;
      window.scrollTo(0, card.getBoundingClientRect().top + window.scrollY - 4);
      document.getElementById('calScroll').scrollTop = 0;
      await new Promise(function (r) { setTimeout(r, 120); });
      blk = Array.prototype.slice.call(document.querySelectorAll('.resv-blk'))[0];
      blk.click();
      var pop = document.getElementById('resvPop');
      var pr = pop.getBoundingClientRect(), br = blk.getBoundingClientRect();
      var RECT = ${RECT};
      return { pop: RECT(pr), blk: RECT(br), w: window.innerWidth, h: window.innerHeight, hidden: pop.hidden, side: pop.dataset.side, align: pop.dataset.align };
    })()`);
    check('窄窗口（360×640）弹层仍在视口内', narrow.pop.left >= 0 && narrow.pop.top >= 0 && narrow.pop.right <= narrow.w + 1 && narrow.pop.bottom <= narrow.h + 1, [narrow.pop, narrow.w, narrow.h]);
    check('窄窗口弹层不遮住被编辑块', (narrow.pop.top >= narrow.blk.bottom - 1) || (narrow.pop.bottom <= narrow.blk.top + 1), [narrow.pop, narrow.blk]);
    await client.send('Emulation.setDeviceMetricsOverride', { width: 1280, height: 900, deviceScaleFactor: 1, mobile: false });

    // ========== 汇总 ==========
    const exceptions = (client.events || []).filter((e) => e.method === 'Runtime.exceptionThrown');
    if (exceptions.length) {
      console.log('页面异常 ' + exceptions.length + ' 条：');
      exceptions.slice(0, 5).forEach((e) => {
        const d = e.params && e.params.exceptionDetails;
        console.log('  ' + ((d && d.exception && d.exception.description) || (d && d.text) || '?'));
      });
    } else {
      console.log('页面异常：0');
    }
    console.log('截图：');
    shots.forEach((s) => console.log('  ' + s));
    console.log('HEADLESS_DOM_ASSERTIONS=' + (pass + fail));
    console.log(`PASS=${pass} FAIL=${fail}`);
    console.log(fail === 0 ? 'RESULT=OK' : 'RESULT=FAILED');
    return fail === 0 ? 0 : 1;
  } finally {
    if (client) client.close();
    // 关掉整个 headless 进程树（不留后台进程）
    try { spawnSync('taskkill', ['/PID', String(child.pid), '/T', '/F'], { stdio: 'ignore' }); } catch (e) { /* ignore */ }
    await sleep(400);
    try { child.kill(); } catch (e) { /* ignore */ }
    for (let i = 0; i < 5; i++) {
      try { fs.rmSync(tmpDir, { recursive: true, force: true }); break; } catch (e) { await sleep(300); }
    }
    console.log('headless 进程已关闭、临时目录已删除：' + tmpDir);
  }
}

main().then((code) => process.exit(code)).catch((err) => {
  console.error('VERIFY_ERROR: ' + ((err && err.message) || err));
  process.exit(1);
});
