// headless.mjs — 无感 GUI 测试底座：headless Edge + CDP + stub Wails 桥（零第三方依赖）
//
// 用途：
//   所有 UI 任务统一跑这一套，不再各自写临时脚本（历史上 headless-verify.js /
//   agenda-headless.js 各写了一份 CDP 客户端，容易漂移）。
//
// 红线（与 AGENTS §6 一致）：
//   · 只启动 headless Edge：不弹真实窗口、不抢前台。
//   · 不移动真实鼠标、不发真实按键：page.click / type / setValue / press 全部是
//     DOM 合成事件（el.click()、new Event('input')、new KeyboardEvent(...)），
//     禁止使用 CDP Input.dispatchMouseEvent / Input.dispatchKeyEvent。
//   · headless 只代表 DOM 行为：字体 / DPI / 剪贴板 / 系统缩放仍需人眼确认。
//
// 依赖：Node.js 18+（内置 fetch / 全局 WebSocket）；不需要 npm install。
// 导出：findEdge / launch / installStubBridge / closeAll（另有 HeadlessPage 类）。
// 清理：page.close() 或 closeAll() 会 taskkill 整个 headless 进程树、删临时 user-data 目录、
//       确认调试端口释放；进程退出 / Ctrl+C 也会兜底清理。

import fs from 'node:fs';
import net from 'node:net';
import os from 'node:os';
import path from 'node:path';
import { spawn, spawnSync } from 'node:child_process';
import { pathToFileURL } from 'node:url';

export const DEFAULT_WIDTH = 1440;
export const DEFAULT_HEIGHT = 900;
export const DEFAULT_TIMEOUT_MS = 15000;

// 同时看多个启动会话，closeAll / 退出钩子统一回收
const sessions = new Set();

const sleep = (ms) => new Promise((r) => setTimeout(r, ms));

// ---------- 找 Edge：环境变量 + 常见安装位置，不写死本机绝对路径，不自动下载 ----------
export function findEdge() {
  const env = process.env;
  const tried = [];
  if (env.ARBITER_EDGE) {
    tried.push(env.ARBITER_EDGE);
    if (fs.existsSync(env.ARBITER_EDGE)) return env.ARBITER_EDGE;
  }
  const roots = [env.PROGRAMFILES, env['PROGRAMFILES(X86)'], env.ProgramW6432, env.LOCALAPPDATA].filter(Boolean);
  for (const root of roots) {
    const cand = path.join(root, 'Microsoft', 'Edge', 'Application', 'msedge.exe');
    tried.push(cand);
    if (fs.existsSync(cand)) return cand;
  }
  const lines = tried.map((p) => '    ' + p).join('\n');
  throw new Error(
    '找不到 Microsoft Edge（msedge.exe）。\n' +
      '  已尝试：\n' + lines + '\n' +
      '  处理：安装 Edge（https://www.microsoft.com/edge），或设置环境变量 ARBITER_EDGE=<msedge.exe 路径>。\n' +
      '  本工具不会自动下载浏览器。'
  );
}

// ---------- 空闲端口 ----------
function freePort() {
  return new Promise((resolve, reject) => {
    const srv = net.createServer();
    srv.on('error', reject);
    srv.listen(0, '127.0.0.1', () => {
      const port = srv.address().port;
      srv.close(() => resolve(port));
    });
  });
}

// 端口是否已经释放（closeAll 的验收项）
function portClosed(port, timeoutMs = 3000) {
  return new Promise((resolve) => {
    const deadline = Date.now() + timeoutMs;
    const attempt = () => {
      const sock = net.connect({ port, host: '127.0.0.1' });
      let settled = false;
      const done = (closed) => {
        if (settled) return;
        settled = true;
        sock.destroy();
        if (closed) resolve(true);
        else if (Date.now() < deadline) setTimeout(attempt, 150);
        else resolve(false);
      };
      sock.setTimeout(400);
      sock.once('connect', () => done(false));
      sock.once('error', () => done(true));
      sock.once('timeout', () => done(true));
    };
    attempt();
  });
}

async function fetchJson(url, timeoutMs = 1000) {
  const ctrl = new AbortController();
  const timer = setTimeout(() => ctrl.abort(), timeoutMs);
  try {
    const res = await fetch(url, { signal: ctrl.signal });
    if (!res.ok) throw new Error('HTTP ' + res.status);
    return await res.json();
  } finally {
    clearTimeout(timer);
  }
}

// 等 /json/version 就绪，再找 page 目标的 WebSocket 地址
async function waitCdpReady(port, timeoutMs) {
  const deadline = Date.now() + timeoutMs;
  let lastErr = null;
  while (Date.now() < deadline) {
    try {
      const version = await fetchJson('http://127.0.0.1:' + port + '/json/version');
      if (version && version.webSocketDebuggerUrl) {
        return { port, version };
      }
    } catch (err) {
      lastErr = err;
    }
    await sleep(120);
  }
  throw new Error('CDP 未就绪（端口 ' + port + '，等待 ' + timeoutMs + 'ms）' + (lastErr ? '：' + lastErr.message : ''));
}

async function waitPageTarget(port, timeoutMs) {
  const deadline = Date.now() + timeoutMs;
  while (Date.now() < deadline) {
    try {
      const list = await fetchJson('http://127.0.0.1:' + port + '/json/list');
      const page = (list || []).find((t) => t.type === 'page' && t.webSocketDebuggerUrl);
      if (page) return page;
    } catch (err) { /* 还没起来 */ }
    await sleep(120);
  }
  throw new Error('CDP 页面目标未就绪（端口 ' + port + '）');
}

// ---------- stub Wails 桥：注入到新文档里，让页面按构造好的 state 渲染 ----------
function buildStubSource(state, handlers) {
  const stateJson = JSON.stringify(state == null ? {} : state).replace(/</g, '\\u003c');
  const handlerLines = Object.keys(handlers || {})
    .map((name) => {
      const fn = handlers[name];
      const src = typeof fn === 'function' ? String(fn) : String(fn);
      return '    ' + JSON.stringify(name) + ': ' + src;
    })
    .join(',\n');

  const stub = `(function () {
  'use strict';
  var STATE = __STATE_JSON__;
  var EXTRA = {
__HANDLERS__
  };
  var CALLS = window.__stubCalls = [];
  var SEQ = 0;
  window.__stubState = STATE;
  window.__stubReset = function (next) {
    STATE = (next && typeof next === 'object') ? next : {};
    window.__stubState = STATE;
    CALLS.length = 0;
    SEQ = 0;
    return STATE;
  };
  var OK = '{"ok":true}';
  function okJson(extra) {
    var out = { ok: true };
    Object.keys(extra || {}).forEach(function (k) { out[k] = extra[k]; });
    return JSON.stringify(out);
  }
  function isObj(v) { return !!v && typeof v === 'object'; }
  function parseBody(v) {
    if (typeof v === 'string') { try { return JSON.parse(v); } catch (e) { return null; } }
    return isObj(v) ? v : null;
  }
  function mergeInto(target, src) {
    Object.keys(src || {}).forEach(function (k) { target[k] = src[k]; });
    return target;
  }
  function findById(list, id) {
    for (var i = 0; i < (list || []).length; i++) {
      if (list[i] && list[i].id === id) return list[i];
    }
    return null;
  }
  function nextId(prefix) {
    SEQ += 1;
    return prefix + '-stub-' + SEQ;
  }
  function ensureList(name) {
    if (!Array.isArray(STATE[name])) STATE[name] = [];
    return STATE[name];
  }
  // T33：审计日志 stub 用的小工具。
  // localStamp 把 RFC3339 换算成本地墙上时间 "YYYY-MM-DDTHH:mm:ss"（与服务端一致：
  // events.at 就是本地格式，字符串比较 = 时间比较）。
  function localStamp(iso) {
    var d = new Date(iso);
    if (isNaN(d.getTime())) return '';
    var p = function (n) { return (n < 10 ? '0' : '') + n; };
    return d.getFullYear() + '-' + p(d.getMonth() + 1) + '-' + p(d.getDate()) + 'T' +
      p(d.getHours()) + ':' + p(d.getMinutes()) + ':' + p(d.getSeconds());
  }
  // auditMatch 按 kind（精确或 "前缀*"）/ actor / since 过滤，语义对齐 GET /api/audit。
  function auditMatch(e, kind, actor, since) {
    e = e || {};
    if (kind) {
      // 与服务端 Store.Events 一致：kind 可逗号分隔多个模式（OR）。
      var patterns = String(kind).split(',').filter(function (x) { return x.trim() !== ''; });
      var hit = patterns.some(function (p) {
        var k = p.trim();
        if (k.charAt(k.length - 1) === '*') return String(e.kind || '').indexOf(k.slice(0, -1)) === 0;
        return String(e.kind || '') === k;
      });
      if (!hit) return false;
    }
    if (actor && String(e.actor || '') !== String(actor)) return false;
    if (since) {
      var stamp = localStamp(since);
      if (stamp && String(e.at || '') < stamp) return false;
    }
    return true;
  }
  // 默认实现：跟随 STATE 做最小增删改，让「保存 → refresh → 界面刷新」是真的
  var DEFAULTS = {
    GetState: function () { return JSON.stringify(STATE); },
    SaveCalendar: function (body) {
      var b = parseBody(body);
      if (!b) return '{"error":"bad_json"}';
      var list = ensureList('calendar');
      if (b.id) {
        var hit = findById(list, b.id);
        if (hit) mergeInto(hit, b); else list.push(b);
      } else {
        b.id = nextId('cal');
        list.push(b);
      }
      return OK;
    },
    DeleteCalendar: function (body) {
      var b = parseBody(body) || {};
      STATE.calendar = ensureList('calendar').filter(function (c) { return c.id !== b.id; });
      return OK;
    },
    SaveReserved: function (body) {
      var b = parseBody(body);
      if (!b) return '{"error":"bad_json"}';
      var list = ensureList('reserved');
      if (b.id) {
        var hit = findById(list, b.id);
        if (hit) mergeInto(hit, b); else list.push(b);
      } else {
        b.id = nextId('resv');
        if (!Array.isArray(b.days) || !b.days.length) b.days = [1, 2, 3, 4, 5, 6, 7];
        list.push(b);
      }
      return OK;
    },
    DeleteReserved: function (body) {
      var b = parseBody(body) || {};
      STATE.reserved = ensureList('reserved').filter(function (r) { return r.id !== b.id; });
      return OK;
    },
    SaveSettings: function (body) {
      var b = parseBody(body);
      if (!b) return '{"error":"bad_json"}';
      var next = Object.assign({}, STATE.settings || {});
      // T36：服务端脱敏语义——明文微信 URL 只落库为「已配置 + 末尾提示」，
      // state 里不保留原值（前端读回时也只看 configured/hint）。
      // 混版本保护：空串单独出现 = 保持原值；只有 notifyWechatClear:true 才清除。
      var clearWechat = b.notifyWechatClear === true;
      delete b.notifyWechatClear;
      if (Object.prototype.hasOwnProperty.call(b, 'notifyWechatURL')) {
        var u = String(b.notifyWechatURL || '').trim();
        delete b.notifyWechatURL;
        if (u) {
          // 与 core.WechatURLHint 同规则（主机 + key 末 4 位）；这里只用字符串
          // 操作，避免模板字符串吃掉正则反斜杠。
          var schemeAt = u.indexOf('://');
          var rest = schemeAt >= 0 ? u.slice(schemeAt + 3) : '';
          var slash = rest.indexOf('/');
          var host = slash >= 0 ? rest.slice(0, slash) : rest;
          var path = slash >= 0 ? rest.slice(slash) : '';
          var q = path.indexOf('?');
          if (q >= 0) path = path.slice(0, q);
          while (path.length && path.charAt(path.length - 1) === '/') path = path.slice(0, -1);
          if (path.slice(-5).toLowerCase() === '.send') path = path.slice(0, -5);
          var key = path.slice(path.lastIndexOf('/') + 1);
          next.notifyWechatConfigured = true;
          next.notifyWechatHint = host + (key ? '…' + (key.length > 4 ? key.slice(-4) : key) : '');
        }
      }
      if (clearWechat) {
        delete next.notifyWechatConfigured;
        delete next.notifyWechatHint;
      }
      STATE.settings = mergeInto(next, b);
      return okJson({ restartRequired: false, settings: STATE.settings });
    },
    GetSettings: function () { return JSON.stringify(STATE.settings || {}); },
    GetHistory: function () {
      var ret = (STATE.settings && STATE.settings.historyRetentionDays) || 0;
      return JSON.stringify({ items: [], retentionDays: ret });
    },
    // T33：审计日志。默认从 STATE.auditEvents（场景可预置）现算服务端语义：
    // kind/actor/since 过滤 + limit/offset 分页 + total（新的在前，由数据顺序决定）。
    GetAuditLog: function (limit, offset, kind, actor, since) {
      var all = (Array.isArray(STATE.auditEvents) ? STATE.auditEvents : []).filter(function (e) {
        return auditMatch(e, kind, actor, since);
      });
      var lim = Number(limit) > 0 ? Math.floor(Number(limit)) : 50;
      var off = Number(offset) > 0 ? Math.floor(Number(offset)) : 0;
      return JSON.stringify({
        items: all.slice(off, off + lim),
        total: all.length,
        limit: lim,
        offset: off,
      });
    },
    GetDurationStats: function () { return JSON.stringify({ items: [] }); },
    // T25：自动排期建议（只读）。默认给两条：一条有样本/有建议窗，一条样本不足，
    // 让所有既有场景都能渲染出两种状态；t25 场景用 handlers 覆盖成自定义响应。
    GetScheduleSuggestions: function (days, hourFrom, hourTo) {
      var d = Number(days) || 7;
      var end = new Date(2026, 11, 2 + d);
      return JSON.stringify({
        ok: true,
        generatedAt: '2026-12-02T10:00:00+08:00',
        horizonStart: '2026-12-02T10:00:00+08:00',
        horizonEnd: end.toISOString(),
        dayStart: hourFrom || '08:00',
        dayEnd: hourTo || '23:00',
        source: 'logs/durations.csv',
        total: 2,
        insufficient: 1,
        unscheduled: 0,
        items: [
          {
            taskId: 'Daily-All',
            title: 'Daily-All',
            kind: 'registry',
            samples: 8,
            estimateMin: 84,
            medianMin: 69.5,
            maxMin: 69.5,
            confidence: 'high',
            insufficient: false,
            windows: [{ start: '2026-12-02T12:00:00+08:00', end: '2026-12-02T13:24:00+08:00' }],
          },
          {
            taskId: 'New-Task',
            title: 'New-Task',
            kind: 'registry',
            samples: 0,
            estimateMin: 0,
            medianMin: 0,
            maxMin: 0,
            confidence: 'insufficient',
            insufficient: true,
            reasonCode: 'no_samples',
            windows: [],
          },
        ],
      });
    },
    // T89：未来排期（只读 GET /api/schedule/forecast 的桌面薄封装）。默认返回「接口可用、
    // 但没有条目」的空预测（日期用今天，时间轴/空态都能渲染）；t89 场景用 handlers 覆盖成
    // 完整 fixture、错误/404 与空数据三种响应。
    GetScheduleForecast: function (days) {
      var d = Number(days) || 7;
      var now = new Date();
      var p = function (n) { return (n < 10 ? '0' : '') + n; };
      var gen = now.getFullYear() + '-' + p(now.getMonth() + 1) + '-' + p(now.getDate()) +
        'T' + p(now.getHours()) + ':' + p(now.getMinutes()) + ':00+08:00';
      return JSON.stringify({
        ok: true,
        generatedAt: gen,
        days: d,
        fixed: [],
        projected: [],
        windows: [],
        conflicts: [],
        summary: {},
      });
    },
    // T34：资源趋势。默认从 STATE.metricsPoints 现取（空 = 空态）；t34-metrics 场景用
    // handlers 覆盖成「有数据 / 切换 / 空数据」三种响应。
    GetMetricsHistory: function (range, bucket) {
      var pts = Array.isArray(STATE.metricsPoints) ? STATE.metricsPoints : [];
      return JSON.stringify({
        ok: true,
        range: range || '24h',
        bucket: bucket || '5m',
        from: '2026-12-01T10:00:00+08:00',
        to: '2026-12-02T10:00:00+08:00',
        points: pts,
      });
    },
    GetForeignProcesses: function () { return JSON.stringify({ items: [] }); },
    RegisterForeignProcess: function () { return OK; },
    IgnoreForeignProcess: function () { return OK; },
    // T36：/api/lan-info 不再回传令牌，只给 configured；令牌走 RevealLANToken 按需回读。
    GetLANInfo: function () { return JSON.stringify({ lanAccess: false, lanPort: 0, configured: true, urls: [] }); },
    RevealLANToken: function () {
      return JSON.stringify({ ok: true, token: '0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef' });
    },
    RotateLANToken: function () { return JSON.stringify({ ok: true, rotatedAt: '2026-12-02T10:00:00' }); },
    GetRuntimeInfo: function () {
      // T75-B：readOnly 跟随场景状态（默认 false；local-readonly 场景置 STATE.localReadOnly=true）。
      return JSON.stringify({
        dataSource: 'local', dbPath: '(headless)', version: '0.0.1-headless',
        pureLocal: true, serviceReachable: false, readOnly: !!STATE.localReadOnly
      });
    },
    GetPaths: function () {
      return JSON.stringify({ dataDir: '(headless)', logDir: '(headless)', dbPath: '(headless)/arbiter.db' });
    },
    Version: function () { return '0.0.1-headless'; },
    // T18：外观 / 背景 / 更新检查绑定（state.deskPrefs 可被场景预置或事后断言）
    GetUIPrefs: function () {
      return JSON.stringify(STATE.deskPrefs || {
        theme: 'paper', accent: '#c93b3b',
        backgroundMode: 'none', backgroundTexture: 'dots', backgroundImage: '',
        backgroundOpacity: 35, backgroundBlur: 0, language: 'zh',   // T26：既有场景钉中文界面；语言切换场景自己会改
        updateCheckEnabled: false, updateSource: 'none', updateManifestURL: '',
        githubOwner: '', githubRepo: ''
      });
    },
    SaveUIPrefs: function (raw) {
      var p = parseBody(raw);
      if (!p) return '{"error":"bad_json"}';
      STATE.deskPrefs = p;
      return OK;
    },
    ImportBackgroundImage: function () { return 'bg-stub-20260101-000000.png'; },
    ClearBackgroundImage: function () {
      if (STATE.deskPrefs) { STATE.deskPrefs.backgroundImage = ''; }
      return OK;
    },
    GetBackgroundImageDataURL: function () { return ''; },
    CheckUpdate: function () {
      return JSON.stringify({ configured: false, hasUpdate: false, currentVersion: '0.0.1-headless' });
    },
    ImportTimetable: function () { return JSON.stringify({ ok: true, imported: 0 }); },
    GetTimetableTemplate: function () { return JSON.stringify({ contentBase64: '' }); },
    ApproveTask: function () { return OK; },
    DeleteTask: function () { return OK; },
    ReleaseTask: function () { return OK; },
    // T35：通知（系统 toast / 微信推送）。默认成功；未开启/失败路径由场景 handlers 覆盖。
    Notify: function () { return null; },
    WechatPush: function () { return JSON.stringify({ ok: true }); },
    // T43：通知渠道（T42 的桌面绑定）。默认读写 STATE.notifyChannels / STATE.notifyDeliveries，
    // 场景既可以只摆数据、也可以从 __stubCalls 捕获调用参数；失败路径由场景 handlers 覆盖。
    ListNotifyChannels: function () {
      return JSON.stringify({
        channels: Array.isArray(STATE.notifyChannels) ? STATE.notifyChannels : [],
        types: ['webhook', 'wecom', 'dingtalk', 'feishu', 'slack', 'discord', 'serverchan', 'smtp', 'pushplus', 'ntfy', 'gotify', 'bark', 'telegram'],
      });
    },
    SaveNotifyChannel: function (body) {
      var b = parseBody(body);
      if (!b) return JSON.stringify({ error: 'invalid_json', detail: 'bad json' });
      var list = ensureList('notifyChannels');
      var ch = b.id ? findById(list, b.id) : null;
      if (!ch) {
        ch = {
          id: String(b.id || nextId('ch')),
          type: String(b.type || 'webhook'),
          name: String(b.name || ''),
          enabled: b.enabled !== false,
          minSeverity: String(b.minSeverity || 'info'),
          quietHours: b.quietHours || { from: '', to: '', muteAll: false },
          configured: true,
          hint: '…stub',
        };
        list.push(ch);
      } else {
        if (b.type) ch.type = String(b.type);
        if (b.name != null) ch.name = String(b.name);
        if (b.enabled != null) ch.enabled = b.enabled !== false;
        if (b.minSeverity) ch.minSeverity = String(b.minSeverity);
        if (b.quietHours) ch.quietHours = b.quietHours;
        ch.configured = true;
      }
      // 摘要里不暴露配置值（与后端 ChannelSummary 同一安全约定）；只记键名供场景核对。
      if (b.config && typeof b.config === 'object') {
        ch.configKeys = Object.keys(b.config);
        ch.hint = '…stub';
      }
      return JSON.stringify({ channel: ch });
    },
    DeleteNotifyChannel: function (id) {
      STATE.notifyChannels = ensureList('notifyChannels').filter(function (c) { return String(c.id) !== String(id); });
      return OK;
    },
    TestNotifyChannel: function (id) {
      var ch = findById(STATE.notifyChannels, String(id));
      if (!ch) return JSON.stringify({ ok: false, error: 'notify_channel_not_found', detail: '渠道不存在' });
      var delivery = {
        channelId: String(id), type: String(ch.type || ''), severity: 'info',
        status: 'sent', attempts: 1, at: '2026-12-02T10:00:00',
      };
      if (!Array.isArray(STATE.notifyDeliveries)) STATE.notifyDeliveries = [];
      STATE.notifyDeliveries.unshift(delivery);
      return JSON.stringify({ ok: true, delivery: delivery });
    },
    ListNotifyDeliveries: function (limit) {
      var n = Number(limit) > 0 ? Number(limit) : 50;
      var list = Array.isArray(STATE.notifyDeliveries) ? STATE.notifyDeliveries : [];
      return JSON.stringify({ deliveries: list.slice(0, n) });
    },
    // T32：备份与恢复（固定返回值；失败/取消路径由场景的 handlers 覆盖）。
    // 备份列表故意给两条，覆盖"列表渲染 + 大小/时间格式化 + 恢复按钮"。
    BackupNow: function () {
      return JSON.stringify({
        ok: true,
        name: 'arbiter-20261202-004500.db',
        path: 'backups/arbiter-20261202-004500.db',
        size: 20480,
        createdAt: '2026-12-02T00:45:00',
      });
    },
    ListBackups: function () {
      return JSON.stringify({
        items: [
          { name: 'arbiter-20261202-004500.db', size: 20480, createdAt: '2026-12-02T00:45:00' },
          { name: 'arbiter-20261201-230000.db', size: 1024, createdAt: '2026-12-01T23:00:00' },
        ],
        totalBytes: 21504,
        retentionDays: 7,
        intervalHours: 24,
      });
    },
    RestoreBackup: function (name) {
      return JSON.stringify({
        ok: true,
        restoredFrom: name,
        preRestoreBackup: 'pre-restore-20261202-005000.db',
      });
    },
    ExportData: function () {
      return JSON.stringify({ ok: true, path: 'arbiter-export-20261202-005000.zip', size: 4096 });
    },
    // T22 加固：强杀 guard 状态与密码/令牌（默认关；启用态与错误路径由场景 handlers 覆盖）。
    GetForceKillGuard: function () {
      return JSON.stringify({ enabled: false, configured: false, lockedSeconds: 0 });
    },
    EnableForceKillGuard: function () {
      return JSON.stringify({ ok: true, enabled: true, configured: true });
    },
    DisableForceKillGuard: function () {
      return JSON.stringify({ ok: true, enabled: false, configured: true });
    },
    ChangeForceKillGuardPassword: function () {
      return JSON.stringify({ ok: true, configured: true });
    },
    PreemptAuth: function () {
      return JSON.stringify({ ok: true, token: 'stub-preempt-token', expiresAt: '2099-01-01T00:00:00' });
    },
    // T20：钉住/清除任务优先级（真正改 STATE，失败路径由场景的 handlers 覆盖）
    SetTaskPriority: function (id, pinned) {
      var hit = findById(ensureList('tasks'), id);
      if (hit) { hit.priority = pinned || ''; }
      return OK;
    },
    SaveServiceURL: function () { return OK; },
    ClearServiceURL: function () { return OK; }
  };
  function pick(name) {
    if (Object.prototype.hasOwnProperty.call(EXTRA, name) && typeof EXTRA[name] === 'function') return EXTRA[name];
    return DEFAULTS[name];
  }
  var App = new Proxy({}, {
    get: function (_target, key) {
      // Promise 解析会探测 then；返回函数会让 App 变成 thenable，必须让开
      if (typeof key !== 'string' || key === 'then') return undefined;
      return function () {
        var args = Array.prototype.slice.call(arguments);
        CALLS.push({ method: key, args: args });
        var impl = pick(key);
        var out;
        if (typeof impl === 'function') {
          out = impl.apply(null, args);
        } else {
          out = OK;
        }
        return Promise.resolve(out);
      };
    }
  });
  window.go = { main: { App: App } };
  // 首次使用向导：打上「已向导」标记，正常不会自动弹；写不进 localStorage 时由
  // 测试脚本在页面加载后点「稍后」关闭（等价用户操作，不改产品代码）。
  try { localStorage.setItem('arbiter.onboarded.v2', '1'); } catch (e) { /* ignore */ }
})();`;

  return stub
    .replace('__STATE_JSON__', () => stateJson)
    .replace('__HANDLERS__', () => '\n' + handlerLines + '\n');
}

// ---------- HeadlessPage：一页 = 一个 headless Edge 进程 ----------
export class HeadlessPage {
  constructor(meta) {
    this.edgePath = meta.edgePath;
    this.port = meta.port;
    this.tempDir = meta.tempDir;
    this.child = meta.child;
    this.width = meta.width;
    this.height = meta.height;
    this.scale = meta.scale;
    this.errors = [];
    this.consoleErrors = [];
    this.events = [];
    this.ws = null;
    this._seq = 0;
    this._pending = new Map();
    this._listeners = new Set();
    this._initScripts = [];
    this._stubScriptId = null;
    this._wsUrl = null;
    this._version = null;
    this._disposed = false;
    this._cleanupResult = null;
    this.url = null;
    this.loadedUrl = null;
  }

  // ---- CDP 连接 ----
  async connect(timeoutMs = DEFAULT_TIMEOUT_MS) {
    const target = await waitPageTarget(this.port, timeoutMs);
    this._wsUrl = target.webSocketDebuggerUrl;
    const ws = new WebSocket(this._wsUrl);
    this.ws = ws;
    await new Promise((resolve, reject) => {
      const timer = setTimeout(() => reject(new Error('CDP WebSocket 连接超时（' + timeoutMs + 'ms）')), timeoutMs);
      ws.addEventListener('open', () => { clearTimeout(timer); resolve(); }, { once: true });
      ws.addEventListener('error', () => { clearTimeout(timer); reject(new Error('CDP WebSocket 连接失败：' + this._wsUrl)); }, { once: true });
    });
    ws.addEventListener('message', (ev) => this._handleMessage(ev));
    ws.addEventListener('close', () => {
      for (const [, waiter] of this._pending) waiter.reject(new Error('CDP 连接已关闭'));
      this._pending.clear();
    });

    await this.send('Page.enable');
    await this.send('Runtime.enable');
    // 控制台错误 / 未捕获异常采集：page.errors 是测试断言的依据
    this._on('Runtime.consoleAPICalled', (p) => {
      if (!p || (p.type !== 'error' && p.type !== 'assert')) return;
      const item = {
        kind: 'console',
        level: p.type,
        text: (p.args || []).map((a) => a.value !== undefined ? String(a.value) : String(a.description || a.unserializableValue || '')).join(' '),
        url: (p.stackTrace && p.stackTrace.callFrames && p.stackTrace.callFrames[0] && p.stackTrace.callFrames[0].url) || '',
      };
      this.errors.push(item);
      this.consoleErrors.push(item);
    });
    this._on('Runtime.exceptionThrown', (p) => {
      const d = (p && p.exceptionDetails) || {};
      const frames = (d.stackTrace && d.stackTrace.callFrames) || [];
      const stack = frames.slice(0, 6).map((f) => (f.functionName || '?') + ' @ ' + (f.url || '') + ':' + (f.lineNumber + 1)).join(' <- ');
      this.errors.push({
        kind: 'exception',
        text: ((d.exception && (d.exception.description || d.exception.value)) || d.text || '未捕获异常') + (stack ? ' | ' + stack : ''),
        url: d.url || '',
        line: d.lineNumber,
      });
    });

    const ver = await fetchJson('http://127.0.0.1:' + this.port + '/json/version').catch(() => null);
    this._version = ver || null;
    this.browserVersion = (ver && ver.Browser) || '';
    return this;
  }

  get browserLabel() {
    // "HeadlessChrome/143.0.x" → "143.0.x"
    const m = /HeadlessChrome\/([\d.]+)/.exec(this.browserVersion) || /Chrome\/([\d.]+)/.exec(this.browserVersion);
    return m ? m[1] : (this.browserVersion || 'unknown');
  }

  _handleMessage(ev) {
    let msg;
    try { msg = JSON.parse(typeof ev.data === 'string' ? ev.data : Buffer.from(ev.data).toString('utf8')); } catch (e) { return; }
    if (msg.id && this._pending.has(msg.id)) {
      const waiter = this._pending.get(msg.id);
      this._pending.delete(msg.id);
      clearTimeout(waiter.timer);
      if (msg.error) waiter.reject(new Error(msg.method + ' 失败：' + (msg.error.message || JSON.stringify(msg.error))));
      else waiter.resolve(msg.result);
      return;
    }
    if (!msg.method) return;
    this.events.push(msg);
    if (this.events.length > 4000) this.events.splice(0, 2000);
    for (const fn of this._listeners) {
      try { fn(msg); } catch (e) { /* 单个监听器出错不影响管道 */ }
    }
  }

  _on(method, fn) {
    const wrapped = (msg) => { if (msg.method === method) fn(msg.params || {}); };
    this._listeners.add(wrapped);
    return () => this._listeners.delete(wrapped);
  }

  send(method, params, timeoutMs = 20000) {
    if (!this.ws || this.ws.readyState !== 1) return Promise.reject(new Error('CDP 未连接（' + method + '）'));
    const id = ++this._seq;
    return new Promise((resolve, reject) => {
      const timer = setTimeout(() => {
        this._pending.delete(id);
        reject(new Error('CDP 调用超时（' + timeoutMs + 'ms）：' + method));
      }, timeoutMs);
      this._pending.set(id, { resolve, reject, timer });
      try { this.ws.send(JSON.stringify({ id, method, params: params || {} })); } catch (err) {
        clearTimeout(timer);
        this._pending.delete(id);
        reject(err);
      }
    });
  }

  // ---- 页面操作（全部走 Runtime.evaluate，不碰真实输入） ----
  async evaluate(fnOrExpr, ...args) {
    let expression;
    if (typeof fnOrExpr === 'function') {
      expression = '(' + String(fnOrExpr) + ')(' + args.map((a) => JSON.stringify(a === undefined ? null : a)).join(',') + ')';
    } else {
      expression = String(fnOrExpr);
    }
    const r = await this.send('Runtime.evaluate', {
      expression,
      returnByValue: true,
      awaitPromise: true,
      userGesture: true,
    });
    if (r && r.exceptionDetails) {
      const d = r.exceptionDetails;
      const desc = (d.exception && (d.exception.description || d.exception.value)) || d.text || '未知页面异常';
      throw new Error('页面异常：' + String(desc).split('\n')[0]);
    }
    return r ? r.result.value : undefined;
  }

  async goto(url, { timeoutMs = 20000 } = {}) {
    const target = /^[a-zA-Z][a-zA-Z0-9+.-]*:/.test(String(url)) ? String(url) : pathToFileURL(path.resolve(String(url))).href;
    this.errors.length = 0;
    this.consoleErrors.length = 0;
    const res = await this.send('Page.navigate', { url: target });
    if (res && res.errorText) throw new Error('Page.navigate 失败：' + res.errorText);
    const ok = await this.waitFor(() => document.readyState === 'complete', timeoutMs);
    if (!ok) throw new Error('页面加载超时（' + timeoutMs + 'ms）：' + target);
    await sleep(40); // 让同一轮 console / exception 事件落地
    this.url = target;
    this.loadedUrl = target;
    return res;
  }

  async reload(opts) {
    if (!this.loadedUrl) throw new Error('页面还没打开过，无法 reload');
    return this.goto(this.loadedUrl, opts);
  }

  async addInitScript(source) {
    const r = await this.send('Page.addScriptToEvaluateOnNewDocument', { source: String(source) });
    this._initScripts.push(r.identifier);
    return r.identifier;
  }

  async _removeInitScript(id) {
    try {
      await this.send('Page.removeScriptToEvaluateOnNewDocument', { identifier: id });
    } catch (e) { /* 旧脚本已失效无所谓 */ }
  }

  async click(selector) {
    return this.evaluate((sel) => {
      const el = document.querySelector(sel);
      if (!el) throw new Error('找不到元素：' + sel);
      el.click();
      return true;
    }, selector);
  }

  // 真实用户点击前会先 pointerdown：弹层「点外部关闭」这类逻辑只监听指针事件
  async pointerDown(selector) {
    return this.evaluate((sel) => {
      const el = sel === 'body' || sel === 'document' ? document.body : document.querySelector(sel);
      if (!el) throw new Error('找不到元素：' + sel);
      el.dispatchEvent(new PointerEvent('pointerdown', { bubbles: true, cancelable: true, composed: true, pointerId: 1, pointerType: 'mouse', isPrimary: true }));
      return true;
    }, selector);
  }

  async type(selector, text) {
    return this.evaluate((sel, value) => {
      const el = document.querySelector(sel);
      if (!el) throw new Error('找不到元素：' + sel);
      el.focus();
      for (const ch of String(value)) {
        el.value = (el.value == null ? '' : el.value) + ch;
        el.dispatchEvent(new Event('input', { bubbles: true }));
      }
      el.dispatchEvent(new Event('change', { bubbles: true }));
      return el.value;
    }, selector, text);
  }

  async setValue(selector, value) {
    return this.evaluate((sel, val) => {
      const el = document.querySelector(sel);
      if (!el) throw new Error('找不到元素：' + sel);
      el.focus();
      el.value = val;
      el.dispatchEvent(new Event('input', { bubbles: true }));
      el.dispatchEvent(new Event('change', { bubbles: true }));
      return el.value;
    }, selector, value);
  }

  // 快捷键：在 document 上派发合成 KeyboardEvent（不经过 CDP 真实输入）
  async press(key, opts = {}) {
    return this.evaluate((k, o) => {
      const mods = {
        ctrlKey: !!o.ctrlKey,
        shiftKey: !!o.shiftKey,
        altKey: !!o.altKey,
        metaKey: !!o.metaKey,
      };
      const codeMap = {
        ArrowLeft: 'ArrowLeft', ArrowRight: 'ArrowRight', ArrowUp: 'ArrowUp', ArrowDown: 'ArrowDown',
        Escape: 'Escape', Enter: 'Enter', Tab: 'Tab', Delete: 'Delete', Backspace: 'Backspace', ' ': 'Space',
      };
      const code = o.code || codeMap[k] || (/^[a-zA-Z]$/.test(k) ? 'Key' + k.toUpperCase() : (k === 't' ? 'KeyT' : ''));
      const make = (type) => new KeyboardEvent(type, Object.assign({ key: k, code, bubbles: true, cancelable: true, composed: true }, mods));
      const target = o.target === 'activeElement' && document.activeElement ? document.activeElement : document;
      target.dispatchEvent(make('keydown'));
      target.dispatchEvent(make('keyup'));
      return true;
    }, key, opts);
  }

  async waitFor(selectorOrFn, timeoutMs = 5000) {
    const deadline = Date.now() + timeoutMs;
    let lastErr = null;
    while (Date.now() < deadline) {
      try {
        let ok;
        if (typeof selectorOrFn === 'function') ok = await this.evaluate(selectorOrFn);
        else ok = await this.evaluate((sel) => !!document.querySelector(sel), selectorOrFn);
        if (ok) return true;
      } catch (err) {
        lastErr = err;
      }
      await sleep(80);
    }
    const what = typeof selectorOrFn === 'function' ? String(selectorOrFn).replace(/\s+/g, ' ').slice(0, 160) : selectorOrFn;
    throw new Error('等待超时（' + timeoutMs + 'ms）：' + what + (lastErr ? '；最后错误：' + lastErr.message : ''));
  }

  async waitText(selector, want, timeoutMs = 5000) {
    const re = want instanceof RegExp ? want : null;
    return this.waitFor(() => {
      const el = document.querySelector(selector);
      if (!el) return false;
      const t = el.textContent || '';
      return re ? re.test(t) : t === want;
    }, timeoutMs);
  }

  async exists(selector) {
    return this.evaluate((sel) => !!document.querySelector(sel), selector);
  }

  async count(selector) {
    return this.evaluate((sel) => document.querySelectorAll(sel).length, selector);
  }

  async text(selector) {
    return this.evaluate((sel) => {
      const el = document.querySelector(sel);
      return el ? el.textContent : null;
    }, selector);
  }

  async attr(selector, name) {
    return this.evaluate((sel, n) => {
      const el = document.querySelector(sel);
      return el ? el.getAttribute(n) : null;
    }, selector, name);
  }

  async prop(selector, name) {
    return this.evaluate((sel, n) => {
      const el = document.querySelector(sel);
      return el ? el[n] : null;
    }, selector, name);
  }

  async screenshot(filePath) {
    const r = await this.send('Page.captureScreenshot', { format: 'png', captureBeyondViewport: false });
    if (!r || !r.data) throw new Error('截图失败（Page.captureScreenshot 无数据）');
    fs.mkdirSync(path.dirname(filePath), { recursive: true });
    fs.writeFileSync(filePath, Buffer.from(r.data, 'base64'));
    return filePath;
  }

  async setViewport(width, height, scale = 1) {
    this.width = width;
    this.height = height;
    this.scale = scale;
    await this.send('Emulation.setDeviceMetricsOverride', {
      width: Math.round(width),
      height: Math.round(height),
      deviceScaleFactor: scale,
      mobile: false,
    });
    return this;
  }

  // 首次使用向导：正常贴了 localStorage 标记不会弹；万一弹了，点「稍后」（等价用户关闭）
  async dismissOnboarding() {
    return this.evaluate(() => {
      const mask = document.getElementById('onbMask');
      if (!mask || mask.hidden) return 'not-shown';
      const later = document.getElementById('onbLater');
      if (later) { later.click(); return 'clicked-later'; }
      mask.hidden = true;
      return 'hidden';
    });
  }

  async stubCalls(method) {
    const all = await this.evaluate(() => (window.__stubCalls || []).map((c) => ({ method: c.method, args: c.args })));
    return method ? all.filter((c) => c.method === method) : all;
  }

  async stubState() {
    return this.evaluate(() => JSON.parse(JSON.stringify(window.__stubState || {})));
  }

  async clearStubCalls() {
    return this.evaluate(() => { if (window.__stubCalls) window.__stubCalls.length = 0; return true; });
  }

  async close() {
    return this._dispose();
  }

  async _dispose() {
    if (this._disposed) return this._cleanupResult;
    this._disposed = true;
    try { if (this.ws) this.ws.close(); } catch (e) { /* ignore */ }
    const pid = this.child && this.child.pid;
    let killed = false;
    if (pid) {
      try {
        const r = spawnSync('taskkill', ['/PID', String(pid), '/T', '/F'], { stdio: 'ignore', windowsHide: true, timeout: 10000 });
        // 0 = 正常结束；1/128 = 进程已不存在（同样算清理完成）
        killed = !!r && (r.status === 0 || r.status === 1 || r.status === 128);
      } catch (e) { /* 走下面的 kill 兜底 */ }
      try { this.child.kill('SIGKILL'); } catch (e) { /* ignore */ }
      if (this.child.exitCode === null) {
        await new Promise((resolve) => {
          let settled = false;
          const done = () => { if (!settled) { settled = true; resolve(); } };
          this.child.once('exit', done);
          setTimeout(done, 3000);
        });
      }
    }
    let tempDirRemoved = false;
    for (let i = 0; i < 10; i++) {
      try {
        fs.rmSync(this.tempDir, { recursive: true, force: true });
        tempDirRemoved = !fs.existsSync(this.tempDir);
        if (tempDirRemoved) break;
      } catch (e) { /* 文件句柄还没放，稍等重试 */ }
      await sleep(250);
    }
    const portReleased = await portClosed(this.port, 5000);
    sessions.delete(this);
    this._cleanupResult = {
      pid: pid || null,
      port: this.port,
      tempDirRemoved,
      portReleased,
    };
    return this._cleanupResult;
  }
}

// ---------- 启动 / 桩注入 / 全局清理 ----------
export async function launch({
  url = '',
  width = DEFAULT_WIDTH,
  height = DEFAULT_HEIGHT,
  scale = 1,
  timeoutMs = DEFAULT_TIMEOUT_MS,
  userDataDir = '',
  extraArgs = [],
  attempts = 3,
} = {}) {
  const edgePath = findEdge();
  let lastDetail = '';
  for (let attempt = 1; attempt <= attempts; attempt++) {
    const port = await freePort();
    const tempDir = userDataDir || fs.mkdtempSync(path.join(os.tmpdir(), 'arbiter-headless-'));
    const stderrChunks = [];
    const child = spawn(
      edgePath,
      [
        '--headless=new',
        '--disable-gpu',
        '--hide-scrollbars',
        '--mute-audio',
        '--no-first-run',
        '--no-default-browser-check',
        '--disable-default-apps',
        '--disable-extensions',
        '--disable-sync',
        '--disable-background-networking',
        '--disable-component-update',
        '--remote-allow-origins=*',
        '--remote-debugging-port=' + port,
        '--user-data-dir=' + tempDir,
        '--window-size=' + Math.round(width) + ',' + Math.round(height),
        ...extraArgs,
        'about:blank',
      ],
      { stdio: ['ignore', 'ignore', 'pipe'], windowsHide: true }
    );
    child.on('error', (err) => {
      console.error('[headless] Edge 启动失败：' + (err && err.message));
    });
    if (child.stderr) {
      child.stderr.on('data', (d) => {
        stderrChunks.push(String(d));
        if (stderrChunks.length > 200) stderrChunks.shift();
      });
    }

    const page = new HeadlessPage({ edgePath, port, tempDir, child, width, height, scale });
    sessions.add(page);
    try {
      await waitCdpReady(port, timeoutMs);
      await page.connect(timeoutMs);
      await page.setViewport(width, height, scale);
      if (url) await page.goto(url);
      return page;
    } catch (err) {
      const cleanup = await page._dispose();
      const tail = stderrChunks.join('').split(/\r?\n/).filter(Boolean).slice(-8).join(' | ');
      lastDetail = [
        '第 ' + attempt + '/' + attempts + ' 次启动失败：' + (err && err.message),
        '  edge: ' + edgePath,
        '  端口: ' + port + '（已释放=' + cleanup.portReleased + '）',
        '  临时目录已删: ' + cleanup.tempDirRemoved,
        '  Edge stderr: ' + (tail || '(空)'),
      ].join('\n');
      console.error('[headless] ' + lastDetail);
      if (attempt < attempts) await new Promise((r) => setTimeout(r, 800 * attempt));
    }
  }
  throw new Error('启动 headless Edge 失败（已重试 ' + attempts + ' 次）\n' + lastDetail);
}


export async function installStubBridge(page, { state = {}, handlers = {}, reload = true } = {}) {
  const source = buildStubSource(state, handlers);
  if (page._stubScriptId) await page._removeInitScript(page._stubScriptId);
  page._stubScriptId = await page.addInitScript(source);
  if (reload && page.loadedUrl) await page.reload();
  return page;
}

export async function closeAll() {
  const results = [];
  for (const page of [...sessions]) results.push(await page._dispose());
  return results;
}

// 进程退出 / Ctrl+C 兜底：同步强杀 + 删临时目录（异步清理在 finally 里做）
function hardCleanup() {
  for (const page of [...sessions]) {
    const pid = page.child && page.child.pid;
    if (pid) {
      try { spawnSync('taskkill', ['/PID', String(pid), '/T', '/F'], { stdio: 'ignore', windowsHide: true, timeout: 5000 }); } catch (e) { /* ignore */ }
    }
    try { if (page.ws) page.ws.close(); } catch (e) { /* ignore */ }
    try { fs.rmSync(page.tempDir, { recursive: true, force: true }); } catch (e) { /* ignore */ }
  }
  sessions.clear();
}

process.on('exit', () => { if (sessions.size) hardCleanup(); });
process.on('SIGINT', () => { hardCleanup(); process.exit(130); });
process.on('SIGTERM', () => { hardCleanup(); process.exit(143); });

export { buildStubSource };
