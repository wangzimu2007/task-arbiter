// T31 议程视图（行内增删 / 多选批量 / 课程系列作用域）的无感验证。
// 无 GUI、不移动真实鼠标、不发真实按键：msedge --headless=new + CDP + stub window.go.main.App。
//
// 覆盖：
//   A 行内 +（新建单周并预填）、×（二次确认后 SaveCalendar / DeleteCalendar）、⋯（三项菜单）
//   B 勾选框 / Shift 连选 / Ctrl 点选 / 全选清除 / 浮动条「已选 N 项」/ 批量删除确认文案 /
//     批量改周次覆盖 weeks / 批量移动到某天（days 变化 + 多天块收敛警告）/ 只导选中 ICS
//   C 作用域「仅本周」拆单周块 / 「自定义周次」网格勾选后 weeks 正确
//   D 周/日/议程视图切换后选中保持；Esc 优先级（弹层 > 选择模式 > 抽屉）
//   截图 3 张：docs/screenshot-agenda-list.png / -bulk.png / -weeks.png
// 跑法：node agenda-headless.js（退出码 0 = 全过）
const fs = require('fs');
const os = require('os');
const path = require('path');
const { spawn, spawnSync } = require('child_process');
const { pathToFileURL } = require('url');

const root = path.resolve(__dirname, '..', '..', '..');
const indexPath = path.join(__dirname, 'dist', 'index.html');
const docsDir = path.join(root, 'docs');

let pass = 0, fail = 0;
function check(name, cond, detail) {
  if (cond) { pass++; }
  else { fail++; console.log(`FAIL ${name}${detail === undefined ? '' : ' :: ' + JSON.stringify(detail)}`); }
}
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));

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

// 极简 CDP 客户端（Node 内置 fetch + WebSocket，无新依赖）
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
  var d = new Date();
  var ORG_CAL = [
    { id: "c1", title: "高等代数", days: [1, 3], start: "08:00", end: "09:40",
      weeks: [15, 16, 17], bufferBefore: 10, bufferAfter: 30, color: "" },
    { id: "c2", title: "程序设计基础", days: [3], start: "10:40", end: "12:15",
      weeks: [15], bufferBefore: 10, bufferAfter: 30, color: "" },
    { id: "c3", title: "单周研讨", days: [2], start: "14:00", end: "15:35",
      weeks: "单周", bufferBefore: 10, bufferAfter: 30, color: "" },
    { id: "c4", title: "实用英语", days: [2], start: "16:00", end: "17:40",
      weeks: [15, 16, 17], bufferBefore: 10, bufferAfter: 30, color: "" },
    { id: "c5", title: "体育", days: [5], start: "08:50", end: "10:25",
      weeks: [15, 16], bufferBefore: 10, bufferAfter: 30, color: "" },
    { id: "c6", title: "双周实验", days: [4], start: "14:00", end: "15:35",
      weeks: "双周", bufferBefore: 10, bufferAfter: 30, color: "" }
  ];
  var state = {
    now: "2026-12-01T21:45:10", mode: "reserved", currentWeek: 15,
    currentReserved: null, currentAway: null,
    ledger: {
      vram: { ok: true, totalGB: 24, usedGB: 10, reservedGB: 0, freeRealGB: 14 },
      ram: { ok: true, totalGB: 64, loadPct: 20, freeRealGB: 40 },
      cpu: { ok: true, utilPct: 12 },
      foreground: { busy: false, detected: [] }
    },
    leases: [], pending: [], awayWindows: [], tasks: [],
    calendar: JSON.parse(JSON.stringify(ORG_CAL)),
    reserved: [],
    settings: {
      termStart: "2026-08-24", defaultBufferBefore: 10, defaultBufferAfter: 30,
      historyRetentionDays: 0, aiAccessMode: "readonly", lanAccess: false, lanPort: 0,
      localAuthRequired: false, foreignScanEnabled: true, foreignScanUnknown: false, servicePort: 0
    }
  };
  var calls = [];
  var seq = 0;
  var ok = '{"ok":true}';
  var app = {
    GetState: function () { return JSON.stringify(state); },
    SaveCalendar: function (body) {
      calls.push(["SaveCalendar", body]);
      var b = JSON.parse(body);
      if (b.id) {
        var hit = null;
        for (var i = 0; i < state.calendar.length; i++) if (state.calendar[i].id === b.id) hit = state.calendar[i];
        if (hit) { for (var k in b) if (Object.prototype.hasOwnProperty.call(b, k)) hit[k] = b[k]; }
        else state.calendar.push(b);
      } else {
        b.id = "c-new-" + (++seq);
        state.calendar.push(b);
      }
      return ok;
    },
    DeleteCalendar: function (body) {
      calls.push(["DeleteCalendar", body]);
      var b = JSON.parse(body);
      state.calendar = state.calendar.filter(function (x) { return x.id !== b.id; });
      return ok;
    },
    SaveReserved: function () { return ok; },
    DeleteReserved: function () { return ok; },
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
    // 真实 Wails 绑定返回 Promise，所以一律包成 Promise
    get: function (t, k) {
      var f = (k in t) ? t[k] : function () { return ok; };
      return function () { return Promise.resolve(f.apply(null, arguments)); };
    }
  });
  window.go = { main: { App: App } };
  window.__hl = {
    calls: calls,
    state: state,
    reset: function () {
      state.calendar = JSON.parse(JSON.stringify(ORG_CAL));
      calls.length = 0;
    }
  };
  try { localStorage.setItem("arbiter.onboarded.v2", "1"); } catch (e) { /* file:// 可能不允许 */ }
})();
`;

const PAGE_HELPERS = `
window.__t = {
  rows: function () { return Array.prototype.slice.call(document.querySelectorAll("#calAgenda .ag-row")); },
  row: function (i) { return this.rows()[i] || null; },
  clickRow: function (i) { var r = this.row(i); if (!r) return false; r.click(); return true; },
  clickIn: function (i, sel) { var r = this.row(i); if (!r) return false; var el = r.querySelector(sel); if (!el) return false; el.click(); return true; },
  rowKey: function (i) { var r = this.row(i); return r ? r.dataset.agkey : null; },
  rowInfo: function (i) {
    var r = this.row(i); if (!r) return null;
    var cb = r.querySelector(".ag-check");
    return { key: r.dataset.agkey, id: r.dataset.agid, week: Number(r.dataset.agweek), day: Number(r.dataset.agday),
      selected: r.classList.contains("selected"), checked: !!(cb && cb.checked), hasAdd: !!r.querySelector("[data-agadd]"),
      hasDel: !!r.querySelector("[data-agdel]"), hasMore: !!r.querySelector("[data-agmore]") };
  },
  check: function (i, mods) {
    var r = this.row(i); if (!r) return false;
    var cb = r.querySelector(".ag-check"); if (!cb) return false;
    var m = { bubbles: true, cancelable: true };
    for (var k in (mods || {})) m[k] = mods[k];
    cb.dispatchEvent(new MouseEvent("click", m));
    return true;
  },
  bar: function () {
    var b = document.getElementById("agBulk");
    return { hidden: b.hidden, n: document.getElementById("agBulkN").textContent,
      buttons: Array.prototype.slice.call(b.querySelectorAll("button")).map(function (x) { return x.textContent; }) };
  },
  selCount: function () { return this.rows().filter(function (r) { return r.classList.contains("selected"); }).length; },
  checkedCount: function () { return this.rows().filter(function (r) { var c = r.querySelector(".ag-check"); return c && c.checked; }).length; },
  checkDisplay: function () { var c = document.querySelector("#calAgenda .ag-row .ag-check"); return c ? getComputedStyle(c).display : "none"; },
  dlg: function () {
    return { hidden: document.getElementById("mask").hidden, title: document.getElementById("dlgTitle").textContent,
      body: document.getElementById("dlgBody").textContent, ok: document.getElementById("dlgOk").textContent };
  },
  maskOk: function () { document.getElementById("dlgOk").click(); },
  maskCancel: function () { document.getElementById("dlgCancel").click(); },
  calls: function () {
    return window.__hl.calls.map(function (c) { return { fn: c[0], body: c[1] ? JSON.parse(c[1]) : null }; });
  },
  reset: function () { window.__hl.reset(); return window.__calRefresh(); },
  editor: function () {
    var ed = document.getElementById("calEditor");
    var scope = document.querySelector('input[name=ceScopeR]:checked');
    return { hidden: ed.hidden, msg: document.getElementById("ceMsg").textContent,
      weeks: document.getElementById("ceWeeks").value,
      days: Array.prototype.slice.call(document.querySelectorAll("#ceDays input:checked")).map(function (n) { return Number(n.value); }),
      scope: scope ? scope.value : null, impact: document.getElementById("ceImpact").textContent,
      deleteText: document.getElementById("ceDelete").textContent,
      scopeHidden: document.getElementById("ceScopeRow").hidden,
      gridHidden: document.getElementById("ceGridRow").hidden };
  },
  closeEditor: function () { document.getElementById("ceCancel").click(); },
  saveEditor: function () { document.getElementById("ceSave").click(); },
  setTitle: function (v) { document.getElementById("ceTitle").value = v; },
  clickScope: function (v) { var r = document.querySelector('input[name=ceScopeR][value=' + v + ']'); if (!r) return false; r.click(); return true; },
  gridChecked: function (host) { return Array.prototype.slice.call(document.querySelectorAll("#" + host + " input[data-wk]:checked")).map(function (n) { return Number(n.dataset.wk); }); },
  gridCellCount: function (host) { return document.querySelectorAll("#" + host + " input[data-wk]").length; },
  quick: function (kind, name) { var b = document.querySelector('[data-wkquickhost="' + kind + '"] [data-wkquick="' + name + '"]'); if (!b) return false; b.click(); return true; },
  esc: function () { document.body.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true })); },
  key: function (key, mods) {
    var m = { key: key, bubbles: true, cancelable: true };
    for (var k in (mods || {})) m[k] = mods[k];
    document.body.dispatchEvent(new KeyboardEvent("keydown", m));
  },
  clearToast: function () { var t = document.getElementById("toast"); if (t) t.classList.remove("show"); },
  scrollCard: function () {
    var card = document.getElementById("cardCalendar");
    card.open = true;
    window.scrollTo(0, card.getBoundingClientRect().top + window.scrollY - 10);
    return window.scrollY;
  },
  revealActs: function (n) {
    this.rows().slice(0, n).forEach(function (r) {
      var a = r.querySelector(".ag-acts"); if (a) a.style.opacity = "1";
    });
    return true;
  }
};
`;

async function main() {
  if (!fs.existsSync(indexPath)) throw new Error('找不到 dist/index.html：' + indexPath);
  fs.mkdirSync(docsDir, { recursive: true });
  const edge = findEdge();

  const net = require('net');
  const port = await new Promise((res, rej) => {
    const s = net.createServer();
    s.listen(0, '127.0.0.1', () => { const p = s.address().port; s.close(() => res(p)); });
    s.on('error', rej);
  });
  const tmpDir = path.join(os.tmpdir(), 'arbiter-agenda-' + process.pid + '-' + Date.now());
  fs.mkdirSync(tmpDir, { recursive: true });

  const args = [
    '--headless=new', '--disable-gpu', '--no-first-run', '--no-default-browser-check',
    '--disable-extensions', '--disable-background-networking', '--disable-sync', '--mute-audio',
    '--window-size=1280,900', '--remote-debugging-port=' + port, '--user-data-dir=' + tmpDir,
    'about:blank',
  ];
  console.log('启动 headless Edge：' + edge);
  console.log('  port=' + port + ' user-data-dir=' + tmpDir);
  const child = spawn(edge, args, { stdio: 'ignore' });
  const shots = [];
  let client = null;
  try {
    client = await connectCdp(port);
    await client.send('Page.enable');
    await client.send('Runtime.enable');
    await client.send('Emulation.setDeviceMetricsOverride', { width: 1280, height: 900, deviceScaleFactor: 1, mobile: false });
    await client.send('Page.addScriptToEvaluateOnNewDocument', { source: STUB });
    await client.send('Page.navigate', { url: pathToFileURL(indexPath).href });

    const ready = await waitFor(client, `document.readyState === 'complete' && typeof window.go !== 'undefined' && !!document.getElementById('calViewAgenda')`, 15000);
    if (!ready) throw new Error('页面没就绪（等待超时）');
    await ev(client, PAGE_HELPERS);
    // 关掉首次使用向导遮罩（file:// 下 localStorage 不一定可用，向导会自动弹）
    await ev(client, `(function () { var m = document.getElementById('onbMask'); if (m) m.hidden = true; return true; })()`);
    // 切到议程视图并等首屏 14 天列表出来
    await ev(client, `document.getElementById('calViewAgenda').click()`);
    const rowsOk = await waitFor(client, `document.querySelectorAll('#calAgenda .ag-row').length >= 8`, 8000);
    if (!rowsOk) throw new Error('议程视图没有渲染出行（等待超时）');
    await ev(client, `window.__t.scrollCard()`);

    const shot = async (name) => {
      const r = await client.send('Page.captureScreenshot', { format: 'png', captureBeyondViewport: false });
      const out = path.join(docsDir, name);
      fs.writeFileSync(out, Buffer.from(r.data, 'base64'));
      shots.push(out);
      return out;
    };
    const reset = async () => { await ev(client, `window.__t.reset()`); await sleep(160); };

    // ========== A0. 议程行结构：勾选框 + 行内 + / × / ⋯ ==========
    const struct = await ev(client, `(function () {
      var rows = window.__t.rows();
      return {
        count: rows.length,
        info0: window.__t.rowInfo(0),
        info2: window.__t.rowInfo(2),
        checkDisplay: window.__t.checkDisplay(),
        firstTm: rows[0] ? rows[0].querySelector('.tm').textContent : '',
        dayHeadText: document.querySelector('#calAgenda .ag-day') ? document.querySelector('#calAgenda .ag-day').textContent : '',
        tagTexts: Array.prototype.slice.call(document.querySelectorAll('#calAgenda .ag-row .tag')).map(function (t) { return t.textContent; }),
        evenWeeks: window.__t.rows().filter(function (r) { return r.querySelector('.tt').textContent === '双周实验'; }).map(function (r) { return r.dataset.agweek; }),
        oddTag: window.__t.rows().filter(function (r) { return r.querySelector('.tt').textContent === '单周研讨'; }).map(function (r) { return r.querySelector('.tag').textContent; }),
        hasDayHead: !!document.querySelector('#calAgenda .ag-day'),
        dayHeads: document.querySelectorAll('#calAgenda .ag-day').length
      };
    })()`);
    check('议程视图渲染出行（≥8 行）', struct.count >= 8, struct.count);
    check('每行行首有勾选框', struct.info0.hasAdd === true && struct.info2.hasAdd === true, struct.info0);
    check('每行都有行内 + / × / ⋯', struct.info0.hasAdd && struct.info0.hasDel && struct.info0.hasMore, struct.info0);
    check('桌面（1280px）勾选框常显', struct.checkDisplay !== 'none', struct.checkDisplay);
    check('议程按日期分组（有 .ag-day 日期头）', struct.dayHeads >= 5, struct.dayHeads);
    check('分组头带日期与周次（12月1日 周二 · 第 15 周）', /月\d+日 周[一二三四五六日] · 第 \d+ 周/.test(struct.dayHeadText), struct.dayHeadText);
    check('周次标签不重复「周」（单周不再拼成「单周 周」）', struct.tagTexts.every((t) => t.indexOf('单周 周') < 0), struct.tagTexts);
    check('双周课程只出现在偶数周（第 16 周）', JSON.stringify(struct.evenWeeks) === '["16"]', struct.evenWeeks);
    check('单周课程只出现在奇数周且标签为「单周」', struct.oddTag.length === 1 && struct.oddTag[0] === '单周', struct.oddTag);

    // ========== A1. 窄屏（<720px）：勾选框默认隐藏，点「选择」后显示 ==========
    await client.send('Emulation.setDeviceMetricsOverride', { width: 600, height: 800, deviceScaleFactor: 1, mobile: false });
    await sleep(160);
    const narrowBefore = await ev(client, `window.__t.checkDisplay()`);
    await ev(client, `document.getElementById('calSelectBtn').click()`);
    await sleep(120);
    const narrowAfter = await ev(client, `({ display: window.__t.checkDisplay(), selecting: document.getElementById('calAgenda').classList.contains('selecting'), btn: document.getElementById('calSelectBtn').textContent })`);
    check('窄屏（600px）勾选框默认隐藏', narrowBefore === 'none', narrowBefore);
    check('点「选择」后窄屏显示勾选框', narrowAfter.display !== 'none' && narrowAfter.selecting === true, narrowAfter);
    check('选择模式按钮文案切「退出选择」', narrowAfter.btn === '退出选择', narrowAfter.btn);
    // 退出选择模式、恢复桌面宽度
    await ev(client, `document.getElementById('calSelectBtn').click()`);
    await client.send('Emulation.setDeviceMetricsOverride', { width: 1280, height: 900, deviceScaleFactor: 1, mobile: false });
    await sleep(160);

    // ========== A2. 「+」在当天新建单周日程（预填该日期）==========
    const addRes = await ev(client, `(function () {
      var before = window.__t.rowInfo(2);   // 第 3 行 = 12-02 周三 第 15 周 的高等代数
      window.__t.clickIn(2, '[data-agadd]');
      var ed = window.__t.editor();
      return { before: before, ed: ed };
    })()`);
    check('「+」打开新建编辑器', addRes.ed.hidden === false, addRes.ed);
    check('「+」预填该行星期（周三=3）', JSON.stringify(addRes.ed.days) === '[3]' && addRes.before.day === 3, { days: addRes.ed.days, rowDay: addRes.before.day });
    check('「+」预填该行周次（第 15 周）', addRes.ed.weeks === '15' && addRes.before.week === 15, { weeks: addRes.ed.weeks, rowWeek: addRes.before.week });
    check('「+」提示单周新建', addRes.ed.msg.indexOf('单周') >= 0 && addRes.ed.msg.indexOf('15') >= 0, addRes.ed.msg);
    check('新建时作用域区不出现（无系列可改）', addRes.ed.scopeHidden === true, addRes.ed.scopeHidden);
    await ev(client, `window.__t.closeEditor()`);
    await sleep(120);

    // ========== A3. 「⋯」菜单三项 + 加一周 ==========
    const menuRes = await ev(client, `(function () {
      window.__t.clickIn(2, '[data-agmore]');
      var menu = document.querySelector('#calAgenda .ag-menu');
      var items = menu ? Array.prototype.slice.call(menu.querySelectorAll('[data-agmenu]')).map(function (b) { return b.textContent; }) : [];
      return { hasMenu: !!menu, items: items, moreOn: !!document.querySelector('#calAgenda .ag-row.menu-open .ag-more') };
    })()`);
    check('「⋯」展开菜单', menuRes.hasMenu === true, menuRes);
    check('⋯ 菜单三项：编辑 / 加一周 / 减一周', JSON.stringify(menuRes.items) === '["编辑","加一周","减一周"]', menuRes.items);
    check('⋯ 按钮进入选中态', menuRes.moreOn === true, menuRes.moreOn);
    const addWeekRes = await ev(client, `(async function () {
      window.__hl.calls.length = 0;
      var btn = document.querySelector('[data-agmenu="addweek"]');
      btn.click();
      await new Promise(function (r) { setTimeout(r, 260); });
      var c = window.__t.calls().filter(function (x) { return x.fn === "SaveCalendar"; })[0];
      return { calls: window.__t.calls(), body: c ? c.body : null };
    })()`);
    check('「加一周」调用 SaveCalendar', addWeekRes.calls.length === 1 && addWeekRes.calls[0].fn === 'SaveCalendar', addWeekRes.calls.map((c) => c.fn));
    check('「加一周」把 weeks 延长到 18', JSON.stringify(addWeekRes.body && addWeekRes.body.weeks) === '[15,16,17,18]', addWeekRes.body && addWeekRes.body.weeks);
    await reset();

    // ========== A4. 「×」多周日程：二次确认后只移除该周 ==========
    const delMulti = await ev(client, `(function () {
      window.__hl.calls.length = 0;
      window.__t.clickIn(2, '[data-agdel]');   // 高等代数 第 15 周（多周）
      return window.__t.dlg();
    })()`);
    check('「×」多周日程弹出二次确认', delMulti.hidden === false, delMulti);
    check('× 确认框标题写明移除第 15 周', delMulti.title.indexOf('移除第 15 周') >= 0, delMulti.title);
    check('× 确认框说明其它周不受影响', delMulti.body.indexOf('其它周不受影响') >= 0, delMulti.body);
    check('× 确认按钮文案「移除」', delMulti.ok === '移除', delMulti.ok);
    const delCancel = await ev(client, `(function () { window.__t.maskCancel(); return { calls: window.__t.calls().length, dlgHidden: window.__t.dlg().hidden }; })()`);
    check('× 取消不写库', delCancel.calls === 0 && delCancel.dlgHidden === true, delCancel);
    const delMultiOk = await ev(client, `(async function () {
      window.__t.clickIn(2, '[data-agdel]');
      window.__t.maskOk();
      await new Promise(function (r) { setTimeout(r, 300); });
      var saves = window.__t.calls().filter(function (x) { return x.fn === "SaveCalendar"; });
      return { saves: saves.length, weeks: saves[0] ? saves[0].body.weeks : null, deletes: window.__t.calls().filter(function (x) { return x.fn === "DeleteCalendar"; }).length };
    })()`);
    check('× 多周日程确认后 SaveCalendar 一次', delMultiOk.saves === 1 && delMultiOk.deletes === 0, delMultiOk);
    check('× 多周日程只移除该周（剩 16,17）', JSON.stringify(delMultiOk.weeks) === '[16,17]', delMultiOk.weeks);
    await reset();

    // ========== A5. 「×」单周日程：整块删除（DeleteCalendar）==========
    const delSingleRow = await ev(client, `(function () {
      var idx = window.__t.rows().findIndex(function (r) { return r.dataset.agkey === "c2@15"; });
      window.__hl.calls.length = 0;
      window.__t.clickIn(idx, '[data-agdel]');
      return Object.assign({ idx: idx }, window.__t.dlg());
    })()`);
    check('× 单周日程确认框说明整块删', delSingleRow.body.indexOf('单周日程') >= 0 && delSingleRow.body.indexOf('整块') >= 0, delSingleRow.body);
    const delSingleOk = await ev(client, `(async function () {
      window.__t.maskOk();
      await new Promise(function (r) { setTimeout(r, 300); });
      var dels = window.__t.calls().filter(function (x) { return x.fn === "DeleteCalendar"; });
      return { deletes: dels.length, id: dels[0] ? dels[0].body.id : null, rowCount: window.__t.rows().length };
    })()`);
    check('× 单周日程调 DeleteCalendar（id=c2）', delSingleOk.deletes === 1 && delSingleOk.id === 'c2', delSingleOk);
    check('× 删除后行数 -1', delSingleOk.rowCount === 10, delSingleOk.rowCount);
    await reset();

    // ========== B1. 勾选 / Shift 连选 / Ctrl 点选 / 全选清除 ==========
    const pick1 = await ev(client, `(function () {
      window.__t.check(2);
      return { bar: window.__t.bar(), info: window.__t.rowInfo(2), sel: window.__t.selCount(), checked: window.__t.checkedCount() };
    })()`);
    check('点勾选框选中该行（✓ + .selected）', pick1.info.selected === true && pick1.info.checked === true && pick1.sel === 1, pick1);
    check('浮动条出现且「已选 1 项」', pick1.bar.hidden === false && pick1.bar.n === '已选 1 项', pick1.bar);
    const shiftRes = await ev(client, `(function () {
      window.__t.check(3, { shiftKey: true });
      return { n: window.__t.bar().n, checked: window.__t.checkedCount() };
    })()`);
    check('Shift 连选整段（第 3~4 行 → 已选 2 项）', shiftRes.n === '已选 2 项' && shiftRes.checked === 2, shiftRes);
    const ctrlRes = await ev(client, `(function () {
      window.__t.check(3, { ctrlKey: true });
      var a = window.__t.bar().n;
      window.__t.check(3, { ctrlKey: true });
      var b = window.__t.bar().n;
      return { afterCtrlOff: a, afterCtrlOn: b };
    })()`);
    check('Ctrl 点选切换（2 → 1 项）', ctrlRes.afterCtrlOff === '已选 1 项', ctrlRes);
    const allRes = await ev(client, `(function () {
      document.getElementById('agBulkAll').click();
      var all = window.__t.bar().n;
      var checkedRows = window.__t.checkedCount();
      document.getElementById('agBulkClear').click();
      var cleared = window.__t.bar().n;
      return { all: all, checkedRows: checkedRows, cleared: cleared };
    })()`);
    check('「全选」按 block@week 去重计数（11 行 / 10 项）', allRes.all === '已选 10 项', allRes.all);
    check('全选后所有行都打勾（同块同周两行同 key 同选）', allRes.checkedRows === 11, allRes.checkedRows);
    check('「清除」清空选择', allRes.cleared === '已选 0 项', allRes.cleared);
    await ev(client, `document.getElementById('calSelectBtn').click()`);   // 退出选择模式
    await reset();

    // ========== B2. 批量删除：确认文案「N 个时间块 / 影响 M 个周次」==========
    const bulkDel = await ev(client, `(function () {
      window.__t.check(2);                       // c1@15
      var idx = window.__t.rows().findIndex(function (r) { return r.dataset.agkey === "c1@16"; });
      window.__t.check(idx, { ctrlKey: true });  // c1@16
      window.__hl.calls.length = 0;
      document.getElementById('agBulkDel').click();
      return Object.assign({ idx: idx }, window.__t.dlg(), { n: window.__t.bar().n });
    })()`);
    check('批量删除确认框出现', bulkDel.hidden === false, bulkDel);
    check('批量删除文案含「1 个时间块 / 影响 2 个周次」', bulkDel.body.indexOf('1 个时间块 / 影响 2 个周次') >= 0, bulkDel.body);
    check('批量删除文案说明只移除这几周', bulkDel.body.indexOf('只移除这几周') >= 0, bulkDel.body);
    const bulkDelOk = await ev(client, `(async function () {
      window.__t.maskOk();
      await new Promise(function (r) { setTimeout(r, 320); });
      var saves = window.__t.calls().filter(function (x) { return x.fn === "SaveCalendar"; });
      return { saves: saves.length, weeks: saves[0] ? saves[0].body.weeks : null, bar: window.__t.bar().hidden };
    })()`);
    check('批量删除后 SaveCalendar 覆盖剩余周次（[17]）', bulkDelOk.saves === 1 && JSON.stringify(bulkDelOk.weeks) === '[17]', bulkDelOk);
    check('批量删除后浮动条收起', bulkDelOk.bar === true, bulkDelOk.bar);
    await reset();

    // ========== B3. 批量改周次：周次网格 + 快捷「单周」==========
    const bulkWk = await ev(client, `(async function () {
      window.__t.check(2);                        // c1@15
      var idx = window.__t.rows().findIndex(function (r) { return r.dataset.agkey === "c2@15"; });
      window.__t.check(idx, { ctrlKey: true });   // c2@15
      window.__hl.calls.length = 0;
      document.getElementById('agBulkWeeks').click();
      await new Promise(function (r) { setTimeout(r, 120); });
      var pop = document.getElementById('weekGridPop');
      var cells = window.__t.gridCellCount('wkGrid');
      var quickOk = window.__t.quick('bulk', 'odd');
      var checked = window.__t.gridChecked('wkGrid');
      return { popHidden: pop.hidden, cells: cells, quickOk: quickOk, checked: checked, msg: document.getElementById('wkMsg').textContent };
    })()`);
    check('批量改周次打开周次网格浮层', bulkWk.popHidden === false, bulkWk);
    check('周次网格 1–20 共 20 格', bulkWk.cells === 20, bulkWk.cells);
    check('快捷「单周」勾上 10 个奇数周', JSON.stringify(bulkWk.checked) === '[1,3,5,7,9,11,13,15,17,19]', bulkWk.checked);
    check('网格提示「将影响 N 周」', bulkWk.msg.indexOf('将影响 10 周') >= 0, bulkWk.msg);
    const bulkWkOk = await ev(client, `(async function () {
      document.getElementById('wkSave').click();
      await new Promise(function (r) { setTimeout(r, 320); });
      var saves = window.__t.calls().filter(function (x) { return x.fn === "SaveCalendar"; });
      return { saves: saves.length, weeks: saves.map(function (x) { return x.body.weeks; }), popHidden: document.getElementById('weekGridPop').hidden };
    })()`);
    check('批量改周次覆盖所有选中块（2 次 SaveCalendar）', bulkWkOk.saves === 2, bulkWkOk.saves);
    check('批量改周次 weeks 被覆盖为奇数周', JSON.stringify(bulkWkOk.weeks[0]) === '[1,3,5,7,9,11,13,15,17,19]' && JSON.stringify(bulkWkOk.weeks[1]) === JSON.stringify(bulkWkOk.weeks[0]), bulkWkOk.weeks);
    check('保存后浮层关闭', bulkWkOk.popHidden === true, bulkWkOk.popHidden);
    await reset();

    // ========== B4. 批量移动到某天：days 变化 + 多天块收敛警告 ==========
    const bulkMove = await ev(client, `(function () {
      window.__t.check(2);                         // c1@15（days=[1,3] 多天）
      var idx = window.__t.rows().findIndex(function (r) { return r.dataset.agkey === "c5@15"; });
      window.__t.check(idx, { ctrlKey: true });    // c5@15（days=[5] 单天）
      window.__hl.calls.length = 0;
      document.getElementById('agBulkMove').click();
      var pop = document.getElementById('movePop');
      var btns = Array.prototype.slice.call(document.querySelectorAll('#moveDays button')).map(function (b) { return b.textContent; });
      return { popHidden: pop.hidden, btns: btns, msg: document.getElementById('moveMsg').textContent };
    })()`);
    check('批量移动到某天浮层出现', bulkMove.popHidden === false, bulkMove);
    check('目标星期是周一..周日 7 个按钮', JSON.stringify(bulkMove.btns) === '["周一","周二","周三","周四","周五","周六","周日"]', bulkMove.btns);
    const moveConfirm = await ev(client, `(function () {
      document.querySelector('[data-agmoveday="4"]').click();
      return window.__t.dlg();
    })()`);
    check('移动到某天二次确认出现', moveConfirm.hidden === false, moveConfirm);
    check('移动确认文案含「移动到周四」与时间不变', moveConfirm.body.indexOf('移动到周四') >= 0 && moveConfirm.body.indexOf('时间不变') >= 0, moveConfirm.body);
    check('多天块收敛为单日有警告', moveConfirm.body.indexOf('高等代数') >= 0 && moveConfirm.body.indexOf('收敛为只留周四') >= 0, moveConfirm.body);
    const moveOk = await ev(client, `(async function () {
      window.__t.maskOk();
      await new Promise(function (r) { setTimeout(r, 320); });
      var saves = window.__t.calls().filter(function (x) { return x.fn === "SaveCalendar"; });
      return { saves: saves.length, days: saves.map(function (x) { return x.body.days; }), start: saves.map(function (x) { return x.body.start; }), popHidden: document.getElementById('movePop').hidden };
    })()`);
    check('移动到某天保存 2 个块、days 都变 [4]', moveOk.saves === 2 && JSON.stringify(moveOk.days) === '[[4],[4]]', moveOk);
    check('移动到某天时间不变（start 保持）', JSON.stringify(moveOk.start) === '["08:00","08:50"]', moveOk.start);
    check('移动保存后浮层关闭', moveOk.popHidden === true, moveOk.popHidden);
    await reset();

    // ========== B5. 导出 ICS 只含选中项 ==========
    const icsRes = await ev(client, `(function () {
      window.__t.check(2);   // c1@15
      var ics = window.__agSelectedICS();
      return { ics: ics, hasC1: ics.indexOf('高等代数') >= 0, hasC4: ics.indexOf('实用英语') >= 0,
        events: (ics.match(/BEGIN:VEVENT/g) || []).length, label: document.getElementById('agBulkIcs').textContent };
    })()`);
    check('选中后可导出 ICS（只含选中块）', icsRes.hasC1 === true && icsRes.hasC4 === false && icsRes.events === 1, icsRes);
    check('ICS 仍是标准 VCALENDAR', icsRes.ics.indexOf('BEGIN:VCALENDAR') === 0 && icsRes.ics.indexOf('END:VCALENDAR') > 0, icsRes.ics.slice(0, 40));
    check('浮动条有导出 ICS 按钮', icsRes.label === '导出 ICS', icsRes.label);
    await ev(client, `document.getElementById('calSelectBtn').click()`);
    await reset();

    // ========== C1. 作用域「仅本周」= 拆出单周块 ==========
    const splitRes = await ev(client, `(async function () {
      window.__t.clickRow(2);                     // 点议程行（高等代数第 15 周）打开编辑器
      var ed = window.__t.editor();
      window.__t.setTitle('高等代数（第15周单周）');
      window.__hl.calls.length = 0;
      window.__t.saveEditor();
      await new Promise(function (r) { setTimeout(r, 380); });
      var saves = window.__t.calls().filter(function (x) { return x.fn === "SaveCalendar"; });
      return { ed: ed, saves: saves.map(function (x) { return x.body; }),
        editorHidden: document.getElementById('calEditor').hidden,
        rows: window.__t.rows().map(function (r) { return r.querySelector('.tt').textContent; }) };
    })()`);
    check('点议程行打开编辑器（默认作用域=仅本周）', splitRes.ed.hidden === false && splitRes.ed.scope === 'week', splitRes.ed);
    check('仅本周影响摘要写明第 15 周', splitRes.ed.impact.indexOf('第 15 周') >= 0, splitRes.ed.impact);
    check('仅本周保存拆成两次 SaveCalendar', splitRes.saves.length === 2, splitRes.saves.length);
    check('仅本周原课程去掉第 15 周（剩 16,17）', JSON.stringify(splitRes.saves[0].weeks) === '[16,17]', splitRes.saves[0].weeks);
    check('仅本周新建单周块（weeks=[15] 且不带 id）', JSON.stringify(splitRes.saves[1].weeks) === '[15]' && !splitRes.saves[1].id, { weeks: splitRes.saves[1].weeks, id: splitRes.saves[1].id });
    check('仅本周新建块带修改后的标题', splitRes.saves[1].title === '高等代数（第15周单周）', splitRes.saves[1].title);
    check('仅本周新建块复制 days（[1,3]）', JSON.stringify(splitRes.saves[1].days) === '[1,3]', splitRes.saves[1].days);
    check('保存后编辑器关闭', splitRes.editorHidden === true, splitRes.editorHidden);
    check('议程行出现新单周日程', splitRes.rows.indexOf('高等代数（第15周单周）') >= 0, splitRes.rows);
    await reset();

    // ========== C2. 作用域「自定义周次」：网格勾选后 weeks 正确 ==========
    const customRes = await ev(client, `(async function () {
      window.__t.clickRow(2);
      window.__t.clickScope('custom');
      await new Promise(function (r) { setTimeout(r, 100); });
      var beforeQuick = { gridHidden: document.getElementById('ceGridRow').hidden, cells: window.__t.gridCellCount('ceGrid') };
      window.__t.quick('ce', '1-8');
      var checked = window.__t.gridChecked('ceGrid');
      var impact = window.__t.editor().impact;
      window.__hl.calls.length = 0;
      window.__t.saveEditor();
      await new Promise(function (r) { setTimeout(r, 360); });
      var saves = window.__t.calls().filter(function (x) { return x.fn === "SaveCalendar"; });
      return { beforeQuick: beforeQuick, checked: checked, impact: impact, saves: saves.map(function (x) { return x.body.weeks; }), mode: window.__t.editor().scope };
    })()`);
    check('选「自定义周次」显示 1–20 周网格', customRes.beforeQuick.gridHidden === false && customRes.beforeQuick.cells === 20, customRes.beforeQuick);
    check('快捷键「1–8」勾上第 1..8 周', JSON.stringify(customRes.checked) === '[1,2,3,4,5,6,7,8]', customRes.checked);
    check('自定义周次影响摘要「将影响 8 周」', customRes.impact.indexOf('将影响 8 周') >= 0, customRes.impact);
    check('自定义周次保存后 weeks 正确（[1..8]）', JSON.stringify(customRes.saves) === '[[1,2,3,4,5,6,7,8]]', customRes.saves);
    await reset();

    // ========== D1. 视图切换保持选中 ==========
    const viewKeep = await ev(client, `(async function () {
      document.getElementById('calViewAgenda').click();
      await new Promise(function (r) { setTimeout(r, 120); });
      window.__t.check(2);
      window.__t.check(4, { ctrlKey: true });
      var before = window.__t.bar().n;
      document.getElementById('calViewWeek').click();
      await new Promise(function (r) { setTimeout(r, 120); });
      var weekView = document.getElementById('calScroll').hidden === false && document.getElementById('calAgenda').hidden === true;
      document.getElementById('calViewAgenda').click();
      await new Promise(function (r) { setTimeout(r, 160); });
      return { before: before, weekView: weekView, after: window.__t.bar().n, afterChecked: window.__t.checkedCount() };
    })()`);
    check('切到周视图再回议程，选中保持（已选 2 项）', viewKeep.after === '已选 2 项' && viewKeep.afterChecked === 2, viewKeep);
    check('周视图正常显示（议程隐藏）', viewKeep.weekView === true, viewKeep.weekView);

    // ========== D2. Esc 优先级：弹层 > 选择模式 ==========
    const escLayer = await ev(client, `(async function () {
      document.getElementById('agBulkWeeks').click();
      await new Promise(function (r) { setTimeout(r, 100); });
      var popOpen = !document.getElementById('weekGridPop').hidden;
      window.__t.esc();
      var afterOne = { popHidden: document.getElementById('weekGridPop').hidden, bar: window.__t.bar().n };
      window.__t.esc();
      var afterTwo = { barHidden: window.__t.bar().hidden, sel: window.__t.selCount() };
      return { popOpen: popOpen, afterOne: afterOne, afterTwo: afterTwo };
    })()`);
    check('打开批量改周次浮层', escLayer.popOpen === true, escLayer);
    check('第一次 Esc 只关弹层、选中保留', escLayer.afterOne.popHidden === true && escLayer.afterOne.bar === '已选 2 项', escLayer.afterOne);
    check('第二次 Esc 退出选择模式', escLayer.afterTwo.barHidden === true && escLayer.afterTwo.sel === 0, escLayer.afterTwo);

    // ========== D3. Esc 优先级：选择模式 > 设置抽屉 ==========
    const drawerEsc = await ev(client, `(async function () {
      window.__t.check(2);
      document.getElementById('settingsOpen').click();
      await new Promise(function (r) { setTimeout(r, 220); });
      var opened = document.getElementById('settingsMask').hidden === false;
      window.__t.esc();
      var afterOne = { drawerOpen: document.getElementById('settingsMask').hidden === false, barHidden: window.__t.bar().hidden };
      window.__t.esc();
      var afterTwo = { drawerOpen: document.getElementById('settingsMask').hidden === false };
      return { opened: opened, afterOne: afterOne, afterTwo: afterTwo };
    })()`);
    check('设置抽屉能打开', drawerEsc.opened === true, drawerEsc);
    check('选择模式占着时 Esc 先退选择、抽屉不关', drawerEsc.afterOne.barHidden === true && drawerEsc.afterOne.drawerOpen === true, drawerEsc.afterOne);
    check('再按 Esc 才关抽屉', drawerEsc.afterTwo.drawerOpen === false, drawerEsc.afterTwo);

    // ========== E. 截图 3 张 ==========
    await ev(client, `window.__t.reset()`);
    await sleep(220);
    await ev(client, `(function () {
      document.getElementById('calViewAgenda').click();
      window.__t.scrollCard();
      window.__t.clearToast();
      window.__t.revealActs(4);
      return true;
    })()`);
    await sleep(220);
    await shot('screenshot-agenda-list.png');

    await ev(client, `(function () {
      window.__t.check(0);
      window.__t.check(2, { ctrlKey: true });
      window.__t.check(4, { ctrlKey: true });
      window.__t.clearToast();
      window.scrollTo(0, document.getElementById('calAgenda').getBoundingClientRect().top + window.scrollY - 30);
      return window.__t.bar().n;
    })()`);
    await sleep(200);
    const barShot = await ev(client, `window.__t.bar().n`);
    check('截图前浮动条显示已选 3 项', barShot === '已选 3 项', barShot);
    await shot('screenshot-agenda-bulk.png');

    await ev(client, `(async function () {
      document.getElementById('agBulkWeeks').click();
      await new Promise(function (r) { setTimeout(r, 120); });
      window.__t.quick('bulk', 'odd');
      window.__t.clearToast();
      return true;
    })()`);
    await sleep(200);
    const gridShotState = await ev(client, `({ popOpen: document.getElementById('weekGridPop').hidden === false, checked: window.__t.gridChecked('wkGrid') })`);
    check('截图前周次网格浮层已打开', gridShotState.popOpen === true, gridShotState);
    check('截图前网格勾上单周（10 周）', gridShotState.checked.length === 10, gridShotState.checked);
    await shot('screenshot-agenda-weeks.png');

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
    check('页面无未捕获异常', exceptions.length === 0, exceptions.length);
    console.log('截图：');
    shots.forEach((s) => console.log('  ' + s));
    console.log('HEADLESS_DOM_ASSERTIONS=' + (pass + fail));
    console.log(`PASS=${pass} FAIL=${fail}`);
    console.log(fail === 0 ? 'RESULT=OK' : 'RESULT=FAILED');
    return fail === 0 ? 0 : 1;
  } finally {
    if (client) client.close();
    // 关掉整个 headless 进程树（0 残留）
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
