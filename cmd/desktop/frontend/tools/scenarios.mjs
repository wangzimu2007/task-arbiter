// scenarios.mjs — 无感 GUI 回归场景集（headless Edge + stub Wails 桥）
//
// 每个场景：{ name, title, state?, viewport?, run(page, ctx) }
//   · name    英文短名（CLI -Scenario 用它）
//   · state   构造 stub 里 GetState 返回的数据（缺省 = baseState()）
//   · run     用 ctx.check(标题, 条件, detail) 记断言；抛异常 = 整个场景失败
// 断言只碰 DOM / 产品自己的 render 结果，不读产品内部变量（script 2 是 IIFE，不暴露）。
// 覆盖 T17/T28/T31 的核心交互：徽标、设置抽屉、日历三视图/导航/搜索/快捷键、
// 保留段块旁弹层、三小栏目折叠、议程多选批量、空状态、窄屏选择模式。

const sleep = (ms) => new Promise((r) => setTimeout(r, ms));

// ---------- 日期工具（与服务端 / 前端 WeekOf 同一套规则：周一 = 一周开始） ----------
const pad2 = (n) => String(n).padStart(2, '0');
function fmtDay(d) {
  return d.getFullYear() + '-' + pad2(d.getMonth() + 1) + '-' + pad2(d.getDate());
}
function parseDayText(text) {
  const m = /^(\d{4})-(\d{2})-(\d{2})/.exec(String(text == null ? '' : text));
  if (!m) return null;
  return new Date(Number(m[1]), Number(m[2]) - 1, Number(m[3]));
}
function addDays(d, n) {
  const x = new Date(d.getFullYear(), d.getMonth(), d.getDate());
  x.setDate(x.getDate() + n);
  return x;
}
function mondayOf(d) {
  return addDays(d, -((d.getDay() + 6) % 7));
}
const dayIdx = (d) => Math.round(Date.UTC(d.getFullYear(), d.getMonth(), d.getDate()) / 86400000);
// 与 dist/index.html 的 weekNumberFor 完全一致
function weekNumberFor(dateText, termStart) {
  const d = parseDayText(dateText);
  const t = parseDayText(termStart);
  if (!d || !t) return null;
  const diff = dayIdx(mondayOf(d)) - dayIdx(mondayOf(t));
  if (diff < 0) return 0;
  return Math.floor(diff / 7) + 1;
}
function weekdayOfText(dateText) {
  const d = parseDayText(dateText);
  if (!d) return null;
  return d.getDay() === 0 ? 7 : d.getDay();
}
const DAY_CN = ['周一', '周二', '周三', '周四', '周五', '周六', '周日'];

// state 里的 today / termStart / currentWeek 由这里统一算，场景断言直接复用
export function stateMeta(state) {
  const today = String((state && state.now) || '').slice(0, 10);
  const termStart = String(((state && state.settings) || {}).termStart || '');
  return {
    today,
    termStart,
    currentWeek: weekNumberFor(today, termStart),
    weekday: weekdayOfText(today),
  };
}

// ---------- 构造 stub state ----------
// 数据规模刻意撑满：24 租约 / 14 待批准 / 14 今日可用时段 → 三个小栏目内容区出现滚动条。
// 议程列表行数：未来 14 天里每个「星期 × 周次」命中计 1 行（与 dist/index.html 的 agendaInstances 同规则）。
// c4 限 [15,16] 周，所以行数会随今天星期几变化（例如窗口尾部的周二可能落在第 17 周）。
export function expectedAgendaRows(state, excludeIds) {
  const today = parseDayText(String((state && state.now) || '').slice(0, 10));
  const termStart = String((((state || {}).settings) || {}).termStart || '');
  if (!today) return 0;
  const items = (state && state.calendar) || [];
  let n = 0;
  for (let i = 0; i < 14; i++) {
    const d = addDays(today, i);
    const wd = d.getDay() === 0 ? 7 : d.getDay();
    const wk = weekNumberFor(fmtDay(d), termStart);
    for (const c of items) {
      if (excludeIds && excludeIds.indexOf(c.id) >= 0) continue;
      const days = Array.isArray(c.days) && c.days.length ? c.days : [1];
      if (days.indexOf(wd) < 0) continue;
      const w = c.weeks;
      if (Array.isArray(w)) { if (w.indexOf(wk) < 0) continue; }
      else if (typeof w === 'string' && w) {
        if (w === '单周' && wk % 2 !== 1) continue;
        if (w === '双周' && wk % 2 !== 0) continue;
      }
      n++;
    }
  }
  return n;
}

export function baseState() {
  const now = new Date();
  const today = fmtDay(now);
  // 当前周 = 第 15 周（周期开始日 = 14 周前的周一），让「第 N 周」断言是确定的
  const termStart = fmtDay(addDays(mondayOf(now), -14 * 7));
  const nowIso = today + 'T21:45:10';

  const leases = [];
  for (let i = 1; i <= 24; i++) {
    leases.push({ id: 'lease' + i, taskId: 'task' + i, title: '任务 ' + i, resources: { gpu: 1 }, expiresAt: nowIso, expired: false });
  }
  const pending = [];
  for (let j = 1; j <= 14; j++) {
    pending.push({ id: 'pending' + j, title: '待批准任务 ' + j, reason: '保留时段需批准', resources: { cpu: 2 } });
  }
  const awayWindows = [];
  for (let k = 1; k <= 14; k++) {
    const hour = 8 + (k % 8); // 08:00–09:00 … 15:00–16:00
    awayWindows.push({ start: today + 'T' + pad2(hour) + ':00:00', end: today + 'T' + pad2(hour + 1) + ':00:00', title: '日程 ' + k });
  }

  return {
    now: nowIso,
    mode: 'reserved',
    currentWeek: 15,
    currentReserved: { title: '晚自习保留', start: today + 'T19:00:00', end: today + 'T22:00:00' },
    currentAway: null,
    // T45：CPU 槽位（租约名额）与利用率（探针）是两组数，状态卡要一起说清楚。
    cpuSlots: { capacity: 2, used: 1, free: 1 },
    cpuTopology: { logicalCores: 24, physicalCores: 24, hasSmt: false },
    ledger: {
      vram: { ok: true, totalGB: 24, usedGB: 10, reservedGB: 0, freeRealGB: 14 },
      ram: { ok: true, totalGB: 64, loadPct: 20, freeRealGB: 40 },
      cpu: {
        ok: true, utilPct: 12, utilTotalPct: 12, slotsFree: 1, gatePct: 95,
        utilMaxCorePct: 88, verdict: 'ok', schedulable: true,
      },
      foreground: { ok: true, busy: true, known: true, pid: 4242, process: 'deepseek harness.exe', title: '世界管家 — DeepSeek Harness', isGame: false, detected: [] },
    },
    leases,
    pending,
    awayWindows,
    tasks: [],
    // 未来 14 天议程行数不是定值：c1/c2/c3/c5 每周重复（各 2 行）+ c4 限 [15,16] 周（落在窗口里的周二可能是 2 行也可能是 1 行，
// 取决于今天星期几）→ 场景断言用 expectedAgendaRows(state) 现算，避免日期一过就红。
    calendar: [
      { id: 'c1', title: '高等代数', days: [2], start: '08:00', end: '09:40', weeks: null, bufferBefore: 0, bufferAfter: 0, color: '' },
      { id: 'c2', title: '线性代数', days: [4], start: '10:00', end: '11:40', weeks: null, bufferBefore: 0, bufferAfter: 0, color: '' },
      { id: 'c3', title: '晚自习课程', days: [1], start: '19:00', end: '20:00', weeks: null, bufferBefore: 0, bufferAfter: 0, color: '' },
      { id: 'c4', title: '单周实验课', days: [2], start: '14:00', end: '15:40', weeks: [15, 16], bufferBefore: 0, bufferAfter: 0, color: '' },
      { id: 'c5', title: '体育', days: [2], start: '16:00', end: '17:00', weeks: null, bufferBefore: 0, bufferAfter: 0, color: '' },
    ],
    reserved: [{ id: 'r1', title: '晚自习保留', days: [1, 2, 3, 4, 5, 6, 7], start: '19:00', end: '22:00', enabled: true }],
    settings: {
      termStart,
      defaultBufferBefore: 10,
      defaultBufferAfter: 30,
      historyRetentionDays: 0,
      aiAccessMode: 'readonly',
      lanAccess: false,
      lanPort: 0,
      localAuthRequired: false,
      foreignScanEnabled: true,
      foreignScanUnknown: false,
      servicePort: 0,
    },
  };
}

// 空数据：无保留段 / 无租约 / 无待批准 / 今天没有日程 / 日程表为空
export function emptyState() {
  const s = baseState();
  s.leases = [];
  s.pending = [];
  s.awayWindows = [];
  s.calendar = [];
  s.reserved = [];
  s.tasks = [];
  s.currentReserved = null;
  s.currentAway = null;
  return s;
}

// ---------- 小工具 ----------
function parseCall(call) {
  try {
    return JSON.parse(call.args[0]);
  } catch (e) {
    return null;
  }
}
async function confirmDialog(page) {
  await page.waitFor(() => {
    const mask = document.getElementById('mask');
    return !!mask && !mask.hidden;
  }, 4000);
  return { title: await page.text('#dlgTitle'), body: await page.text('#dlgBody') };
}

// T22 加固：强杀密码弹窗（第三层确认）。等它出现并回报可见字段，供场景断言。
async function pwDialog(page) {
  await page.waitFor(() => {
    const m = document.getElementById('pwMask');
    return !!m && !m.hidden;
  }, 4000);
  return page.evaluate(() => ({
    title: document.getElementById('pwTitle').textContent,
    body: document.getElementById('pwBody').textContent,
    oneVisible: !document.getElementById('pwOneWrap').hidden && !document.getElementById('pwOne').closest('[hidden]'),
    oldHidden: document.getElementById('pwOldWrap').hidden,
    newHidden: document.getElementById('pwNewWrap').hidden,
    msg: document.getElementById('pwMsg').textContent,
    hidden: document.getElementById('pwMask').hidden,
  }));
}
// T22 复审 P3：t33-audit 偶发竞态 —— 切过滤条件时可能有一个 in-flight 的旧
// GetAuditLog 请求晚到，clearStubCalls() 之后 calls[0] 不一定是本次新请求。
// 统一改成「按参数等新请求出现」，避免断言到旧调用。
async function waitAuditCall(page, pred, timeout = 6000) {
  const deadline = Date.now() + timeout;
  while (Date.now() < deadline) {
    const calls = await page.stubCalls('GetAuditLog');
    const hit = calls.find((c) => pred(c.args || []));
    if (hit) return hit;
    await sleep(80);
  }
  return null;
}

// T22 抢占相关场景共用的 state：P-1 请求方 + 让路超时且已上报进程树的租约 + 一条让路中断快照。
function t22PreemptState() {
  const s = baseState();
  const nowIso = String(s.now || '');
  const today = nowIso.slice(0, 10);
  const tasks = [
    {
      id: 'task-p1', title: 'P-1 抢占方', kind: 'file', priority: 'P-1',
      priorityScore: 80, priorityTier: 'P-1', prioritySource: 'explicit',
      priorityReasons: ['等待 30 分钟 +15'], resources: { gpu: 1 }, durationMin: 10,
      status: 'approved', createdAt: nowIso,
    },
    {
      id: 'task-holder', title: '低优先持有者', kind: 'file', priority: 'P3',
      priorityScore: 5, priorityTier: 'P3', prioritySource: 'auto', priorityReasons: [],
      resources: { gpu: 1 }, durationMin: 30, status: 'running', createdAt: nowIso,
      needsManual: true, manualReason: '让路超时',
    },
    {
      id: 'task-pre', title: '被让路的任务', kind: 'file', priority: 'P2',
      priorityScore: 20, priorityTier: 'P2', prioritySource: 'auto', priorityReasons: [],
      resources: { gpu: 1 }, durationMin: 30, status: 'preempted', createdAt: nowIso,
      preemptedAt: nowIso, preemptReason: '让路中断：P-1 抢占方 请求让路', preemptCount: 1,
      interrupt: {
        taskId: 'task-pre', leaseId: 'lease-pre', statusBefore: 'running', at: nowIso,
        requeueAt: today + 'T22:00:00',
        forceKilled: true,
        processReport: { root: { pid: 5000, name: 'powershell.exe' }, children: [{ pid: 5001 }] },
        forceKill: { success: true, confirmed: true, killed: [{ pid: 5000 }, { pid: 5001 }], failed: [] },
      },
    },
  ];
  s.tasks = tasks;
  s.pending = [];
  s.tasksByPriority = ['task-p1'];
  s.leases = [{
    id: 'lease-holder', taskId: 'task-holder', title: '低优先持有者',
    resources: { gpu: 1 }, expiresAt: nowIso, expired: true,
    yieldRequested: { by: 'task-p1', byTitle: 'P-1 抢占方', at: nowIso, timedOut: true },
    processReport: {
      taskId: 'task-holder', root: { pid: 5000, name: 'powershell.exe' },
      children: [{ pid: 5001 }, { pid: 5002 }],
    },
  }];
  s.preempted = [tasks[2]];
  return s;
}
const weekLabel = (meta, offset) => '第 ' + (meta.currentWeek + offset) + ' 周';

// =====================================================================================
// 场景集
// =====================================================================================
export const scenarios = [
  // ---------- 1. 启动无异常 ----------
  {
    name: 'boot',
    title: '启动无异常、标题/工具条存在、0 console error',
    run: async (page, { check }) => {
      check('document.title =「任务仲裁」', (await page.evaluate(() => document.title)) === '任务仲裁');
      check(
        '品牌标题 + 头部工具区（徽标 / 设置齿轮）存在',
        (await page.text('.brand')) === '任务仲裁 · task-arbiter' &&
          (await page.evaluate(() => !!document.querySelector('header .tools #mode') && !!document.querySelector('header .tools #settingsOpen')))
      );
      check(
        '日历工具条存在（三视图 tabs / 导航 / 搜索 / 新增）',
        await page.evaluate(() =>
          ['calViewWeek', 'calViewDay', 'calViewAgenda', 'calToday', 'calPrev', 'calNext', 'calSearch', 'calNewBtn'].every(
            (id) => !!document.getElementById(id)
          )
        )
      );
      check(
        '状态卡片已渲染（VRAM / 内存 / CPU / 当前周）',
        await page.evaluate(() => {
          const ids = ['vramFree', 'ramFree', 'cpu', 'week'];
          return ids.every((id) => {
            const el = document.getElementById(id);
            return !!el && !!el.textContent && el.textContent !== '—';
          });
        })
      );
      check('当前周「第 15 周 · 周X」', /^第 15 周 · 周[一二三四五六日]$/.test(await page.text('#week')));
      // T45：CPU 主行=结论+整机利用率；次行=槽位/峰值/逻辑核；前台已拆成独立卡。
      const cpuMain = await page.text('#cpu');
      const cpuSub = await page.text('#cpuSub');
      const fgMain = await page.text('#fg');
      const fgSub = await page.text('#fgSub');
      check('CPU 卡主行：可调度 · 利用率 12%', cpuMain === '可调度 · 利用率 12%');
      check(
        'CPU 卡次行：调度槽位 1/2 · 单核峰值 88% · 本机 24 逻辑核',
        cpuSub === '调度槽位 1/2 · 单核峰值 88% · 本机 24 逻辑核'
      );
      check('CPU 卡文案不含「已满」且不含前台', !cpuMain.includes('已满') && !cpuMain.includes('前台') && !cpuSub.includes('前台'));
      check('前台卡显示真实进程', fgMain === 'deepseek harness.exe');
      check('前台卡分类+标题', /^用户应用 · 世界管家/.test(fgSub) && !fgSub.includes('前台被占'));
      // 长列表卡片：限高滚动 + 可折叠（T83 五卡 + 未来排期卡）
      const foldInfo = await page.evaluate(() => {
        const ids = ['signinCard', 'tokenCard', 'protectedCard', 'rulesCard', 'newTaskCard', 'forecastCard'];
        return ids.map((id) => {
          const card = document.getElementById(id);
          const btn = card && card.querySelector('.ent-fold-btn');
          const body = card && card.querySelector('.ent-foldable');
          const st = body ? getComputedStyle(body) : null;
          return { id, hasBtn: !!btn, hasBody: !!body, overflowY: st ? st.overflowY : '', maxH: st ? st.maxHeight : '' };
        });
      });
      check(
        '长卡都有折叠按钮 + 限高滚动容器（overflow-y:auto, max-height 非 none）',
        foldInfo.every((x) => x.hasBtn && x.hasBody && x.overflowY === 'auto' && x.maxH !== 'none')
      );
      await page.click('#tokenCard .ent-fold-btn');
      check(
        '折叠后内容隐藏（data-folded=1 + display:none）',
        await page.evaluate(() => {
          const c = document.getElementById('tokenCard');
          const b = c.querySelector('.ent-foldable');
          return c.dataset.folded === '1' && !!b && getComputedStyle(b).display === 'none';
        })
      );
      await page.click('#tokenCard .ent-fold-btn');
      check(
        '再次点击展开恢复',
        await page.evaluate(() => {
          const c = document.getElementById('tokenCard');
          const b = c.querySelector('.ent-foldable');
          return c.dataset.folded === '0' && !!b && getComputedStyle(b).display !== 'none';
        })
      );
      check('首次 GetState 成功（徽标不是连接中/读取失败）', !['连接中…', '读取失败'].includes(await page.text('#modeText')));
      check('底部统计 24 条租约 / 14 条待批准', /24 条租约 · 14 条待批准/.test(await page.text('#footer')));
      check(
        '首次使用向导未遮挡页面',
        await page.evaluate(() => {
          const m = document.getElementById('onbMask');
          return !m || m.hidden;
        })
      );
      check('页面 0 个未捕获异常 / console error', page.errors.length === 0, page.errors.slice(0, 3));
    },
  },

  // ---------- 1.1 本地只读回退（T75-B）----------
  {
    name: 'local-readonly',
    title: 'T75-B 本地只读回退：横幅仅 readOnly=true 显示、文案与运行信息同步、切回后隐藏',
    run: async (page, { check }) => {
      // 默认 stub readOnly=false（服务模式 / 显式可写模式）：横幅隐藏、运行信息不提示只读。
      check(
        '默认（非只读）横幅隐藏',
        await page.evaluate(() => {
          const el = document.getElementById('localRoBanner');
          return !!el && el.hidden === true;
        })
      );
      check('默认运行信息不含「只读回退」', !(await page.text('#onbRuntime')).includes('只读回退'));

      // 切到「服务未连接 → 本地只读回退」：改 stub 状态并驱动产品自己的 loadRuntimeInfo。
      await page.evaluate(async () => {
        window.__stubState.localReadOnly = true;
        if (window.__loadRuntimeInfo) await window.__loadRuntimeInfo();
      });
      await page.waitFor(() => {
        const el = document.getElementById('localRoBanner');
        return !!el && el.hidden === false;
      }, 4000);
      check(
        '只读回退横幅显示',
        await page.evaluate(() => {
          const el = document.getElementById('localRoBanner');
          return !!el && el.hidden === false;
        })
      );
      const roText = await page.text('#localRoBanner');
      check('横幅文案含「本地只读模式 / 服务未连接 / 拒绝」', /本地只读模式/.test(roText) && /服务未连接/.test(roText) && /拒绝/.test(roText), roText);
      check('横幅带只读样式类 ro-banner', /\bro-banner\b/.test((await page.attr('#localRoBanner', 'class')) || ''));
      check('运行信息追加「只读回退（写操作被拒绝）」', (await page.text('#onbRuntime')).includes('只读回退'));

      // 回到非只读：横幅必须重新隐藏（防止「切过一次就永远显示」的状态粘住）。
      await page.evaluate(async () => {
        window.__stubState.localReadOnly = false;
        if (window.__loadRuntimeInfo) await window.__loadRuntimeInfo();
      });
      await page.waitFor(() => {
        const el = document.getElementById('localRoBanner');
        return !!el && el.hidden === true;
      }, 4000);
      check(
        '切回非只读后横幅隐藏',
        await page.evaluate(() => document.getElementById('localRoBanner').hidden === true)
      );
      check('页面 0 个未捕获异常 / console error', page.errors.length === 0, page.errors.slice(0, 3));
    },
  },

  // ---------- 2. 徽标 ----------
  {
    name: 'badge',
    title: '徽标文本（保留时段 / 上课时段）、点击展开保留段',
    run: async (page, { check }) => {
      check('保留态主文案「保留（需批准）」', (await page.text('#modeText')) === '保留（需批准）');
      check('保留态时间「 · 19:00–22:00」', (await page.text('#modeTime')) === ' · 19:00–22:00');
      check('保留态徽标样式 busy', /\bbusy\b/.test(await page.attr('#mode', 'class') || ''));
      check('保留态 title 含「保留段 19:00–22:00」', /保留段 19:00–22:00/.test(await page.attr('#mode', 'title') || ''));
      await page.click('#mode');
      check(
        '点徽标展开保留段卡',
        await page.evaluate(() => {
          const card = document.getElementById('cardReserved');
          return !!card && card.open === true && card.getBoundingClientRect().height > 0;
        })
      );
      check('保留段管理列表有 1 条', (await page.count('#resvList .resv-row')) === 1);

      // 上课窗口（可用）变体：改 stub state 后驱动产品自己的 render（退化路径 = 等 5s tick）
      const patched = await page.evaluate(() => {
        const st = window.__stubState;
        st.mode = 'available';
        st.currentReserved = null;
        const today = String(st.now || '').slice(0, 10);
        st.currentAway = { title: '高等代数', start: today + 'T08:00:00', end: today + 'T09:40:00' };
        const rendered = typeof window.render === 'function';
        if (rendered) window.render(st);
        return { rendered };
      });
      if (!patched.rendered) await sleep(5300); // script 1 的 tick 每 5s 一次
      const free = await page.evaluate(() => ({
        main: document.getElementById('modeText').textContent,
        time: document.getElementById('modeTime').textContent,
        cls: document.getElementById('mode').className,
      }));
      check('可用态主文案「可用」', free.main === '可用', free);
      check('可用态时间含课程标题与时间段', free.time === ' · 高等代数 08:00–09:40', free.time);
      check('可用态徽标样式 free', /\bfree\b/.test(free.cls), free.cls);
    },
  },

  // ---------- 3. 设置抽屉 ----------
  {
    name: 'settings',
    title: '设置抽屉 7 组 id、Esc 关闭、令牌按需 reveal、保存调用 SaveSettings 且含关键字段',
    state: () => {
      const s = baseState();
      // T36：服务端已配置微信推送（读回只有 configured + 末尾提示，不含原值）
      s.settings = Object.assign({}, s.settings, {
        notifyWechatConfigured: true,
        notifyWechatHint: '…abcd',
      });
      return s;
    },
    run: async (page, { check, meta }) => {
      await page.click('#settingsOpen');
      check('点齿轮打开设置抽屉', await page.evaluate(() => !document.getElementById('settingsMask').hidden));
      const groups = await page.evaluate(() => ({
        navCount: document.querySelectorAll('#setNav button').length,
        navIds: [...document.querySelectorAll('#setNav button')].map((b) => b.id),
        paneIds: [...document.querySelectorAll('.set-pane')].map((p) => p.id),
      }));
      const wantNav = ['setNavGeneral', 'setNavCalendar', 'setNavResource', 'setNavAccess', 'setNavNotify', 'setNavData', 'setNavAbout'];
      const wantPanes = ['setPaneGeneral', 'setPaneCalendar', 'setPaneResource', 'setPaneAccess', 'setPaneNotify', 'setPaneData', 'setPaneAbout'];
      check('设置抽屉 7 组导航', groups.navCount === 7, groups.navCount);
      check('7 组导航 id 齐全', wantNav.every((id) => groups.navIds.indexOf(id) >= 0), groups.navIds);
      check('7 个分组内容面板齐全', wantPanes.every((id) => groups.paneIds.indexOf(id) >= 0), groups.paneIds);
      await page.click('#setNavData');
      check(
        '点分组导航切换内容面板',
        await page.evaluate(() => document.getElementById('setPaneData').classList.contains('on') && document.getElementById('setNavData').classList.contains('on'))
      );
      // T36：令牌默认不回显——只显示「已配置」，点「显示令牌」才 reveal 明文
      await page.click('#setNavAccess');
      await page.waitFor(() => document.getElementById('setPaneAccess').classList.contains('on'), 3000);
      check('令牌默认显示为已配置（不默认回读明文）', /已配置/.test(await page.text('#setToken')), await page.text('#setToken'));
      check('未点「显示令牌」前不调 RevealLANToken', (await page.stubCalls('RevealLANToken')).length === 0);
      await page.click('#setShowToken');
      await page.waitFor(() => (window.__stubCalls || []).some((c) => c.method === 'RevealLANToken'), 4000);
      const shownToken = (await page.text('#setToken')).trim();
      check('点「显示令牌」调 RevealLANToken', (await page.stubCalls('RevealLANToken')).length === 1);
      check('显示值为 64 位十六进制令牌', /^[0-9a-f]{64}$/.test(shownToken), shownToken);
      await page.click('#setShowToken');
      check('再点一次隐藏回掩码（不显示明文）',
        /已配置/.test(await page.text('#setToken')) && !/^[0-9a-f]{64}$/.test((await page.text('#setToken')).trim()),
        await page.text('#setToken'));
      await page.press('Escape');
      check('Esc 关闭设置抽屉', await page.evaluate(() => document.getElementById('settingsMask').hidden));

      // 再打开：改服务端字段 → 保存 → 断言 SaveSettings 参数
      await page.click('#settingsOpen');
      await page.waitFor(() => {
        const mask = document.getElementById('settingsMask');
        return !!mask && !mask.hidden;
      }, 3000);
      await page.waitFor(() => (document.getElementById('setTerm').value || '') !== '', 6000);
      // 等页面启动后的 boot()/首次 refresh 落定（它会把设置回填一遍，避免覆盖刚改的下拉）
      await sleep(800);
      await page.setValue('#setBefore', '25');
      await page.setValue('#setRetention', '90');
      await page.setValue('#setAi', 'readwrite');
      await page.click('#setSave');
      await page.waitFor(() => (window.__stubCalls || []).some((c) => c.method === 'SaveSettings'), 6000);
      const saveCalls = await page.stubCalls('SaveSettings');
      const body = parseCall(saveCalls[0]) || {};
      check('保存调用 SaveSettings', saveCalls.length === 1, saveCalls.length);
      check('SaveSettings.termStart = 周期开始日', body.termStart === meta.termStart, { got: body.termStart, want: meta.termStart });
      check('SaveSettings.defaultBufferBefore = 25', body.defaultBufferBefore === 25, body.defaultBufferBefore);
      check('SaveSettings.historyRetentionDays = 90', body.historyRetentionDays === 90, body.historyRetentionDays);
      check('SaveSettings.aiAccessMode = readwrite', body.aiAccessMode === 'readwrite', body.aiAccessMode);
      check(
        'SaveSettings 带访问/局域网/外部检测布尔',
        body.lanAccess === false && body.localAuthRequired === false && body.foreignScanEnabled === true && body.foreignScanUnknown === false,
        body
      );
      await page.waitFor(() => /已保存/.test((document.getElementById('setMsg') || {}).textContent || ''), 5000);
      check('保存成功提示「已保存」', /已保存/.test(await page.text('#setMsg')));
      check('保存后抽屉保持打开（不误关）', await page.evaluate(() => !document.getElementById('settingsMask').hidden));

      // T36：微信 URL 读回脱敏 + 空输入不提交（不覆盖已配置地址）
      check('SaveSettings 未带 notifyWechatURL（空输入=不传）', !Object.prototype.hasOwnProperty.call(body, 'notifyWechatURL'), body);
      await page.click('#setNavNotify');
      await page.waitFor(() => document.getElementById('setPaneNotify').classList.contains('on'), 3000);
      const wechatEcho = await page.evaluate(() => ({
        input: document.getElementById('setNotifyWechatURL') ? document.getElementById('setNotifyWechatURL').value : null,
        state: document.getElementById('setNotifyWechatState') ? document.getElementById('setNotifyWechatState').textContent : '',
        configured: !!(window.__stubState.settings || {}).notifyWechatConfigured,
      }));
      check('设置回显不回填微信 URL 原值', wechatEcho.input === '', wechatEcho.input);
      check('状态行显示已配置 + 末尾提示', /已配置/.test(wechatEcho.state) && /abcd/.test(wechatEcho.state), wechatEcho.state);
      check('不输入直接保存后仍为已配置', wechatEcho.configured === true, wechatEcho.configured);

      // 混版本保护：旧前端会整份回传空串 —— 服务端（与 stub）应视为「保持原值」
      await page.evaluate(() => window.go.main.App.SaveSettings(JSON.stringify({ notifyWechatURL: '' })));
      await page.waitFor(() => (window.__stubCalls || []).filter((c) => c.method === 'SaveSettings').length >= 2, 5000);
      const oldBody = await page.evaluate(() => ({
        configured: !!(window.__stubState.settings || {}).notifyWechatConfigured,
        hint: (window.__stubState.settings || {}).notifyWechatHint || '',
      }));
      check('旧请求体（空串无 clear 标志）不清空已配置', oldBody.configured === true, oldBody);
      check('旧请求体不清空末尾提示', /abcd/.test(oldBody.hint), oldBody.hint);

      // 显式「清除推送地址」：二次确认 → 提交 notifyWechatClear:true → 状态变未配置
      await page.click('#setNotifyWechatClear');
      await page.waitFor(() => document.getElementById('mask') && !document.getElementById('mask').hidden, 3000);
      await page.click('#dlgOk');
      await page.waitFor(() => (window.__stubCalls || []).filter((c) => c.method === 'SaveSettings').length >= 3, 5000);
      const clearSave = parseCall((await page.stubCalls('SaveSettings'))[2]) || {};
      check('清除按钮提交 notifyWechatClear:true（不靠空串）', clearSave.notifyWechatClear === true, clearSave);
      const cleared = await page.evaluate(() => ({
        configured: !!(window.__stubState.settings || {}).notifyWechatConfigured,
        state: document.getElementById('setNotifyWechatState') ? document.getElementById('setNotifyWechatState').textContent : '',
      }));
      check('清除后服务端标记未配置', cleared.configured === false, cleared.configured);
      check('清除后状态行显示未配置', /未配置/.test(cleared.state), cleared.state);
    },
  },

  // ---------- 4. 日历三视图 / 导航 / 搜索 / 快捷键 ----------
  {
    name: 'calendar',
    title: '日历三视图切换、导航（今天/上一周/下一周）、搜索过滤、快捷键 T/←/→',
    run: async (page, { check, meta, state }) => {
      check('周视图默认 7 列', (await page.count('.cal-col')) === 7, await page.count('.cal-col'));
      check(
        '周视图显示、议程列表隐藏',
        await page.evaluate(() => !document.getElementById('calScroll').hidden && document.getElementById('calAgenda').hidden)
      );
      check('周次标签 ' + weekLabel(meta, 0), (await page.text('#calWeekLabel')) === weekLabel(meta, 0), await page.text('#calWeekLabel'));
      check(
        '三视图 tab 都渲染',
        await page.evaluate(() => ['calViewWeek', 'calViewDay', 'calViewAgenda'].every((id) => !!document.getElementById(id)))
      );

      await page.click('#calViewDay');
      check('日视图只显示 1 列', (await page.count('.cal-col')) === 1, await page.count('.cal-col'));
      check('日视图 tab 选中', await page.evaluate(() => document.getElementById('calViewDay').classList.contains('on')));

      await page.click('#calViewAgenda');
      check(
        '议程视图：议程列表显示、周网格隐藏',
        await page.evaluate(() => !document.getElementById('calAgenda').hidden && document.getElementById('calScroll').hidden)
      );
      const wantAgendaRows = expectedAgendaRows(state);
      check('议程未来 14 天 ' + wantAgendaRows + ' 行', (await page.count('.ag-row')) === wantAgendaRows, await page.count('.ag-row'));

      await page.click('#calViewWeek');
      check('切回周视图 7 列', (await page.count('.cal-col')) === 7);

      // 导航按钮
      await page.click('#calNext');
      check('下一周 → ' + weekLabel(meta, 1), (await page.text('#calWeekLabel')) === weekLabel(meta, 1), await page.text('#calWeekLabel'));
      await page.click('#calPrev');
      check('上一周 → ' + weekLabel(meta, 0), (await page.text('#calWeekLabel')) === weekLabel(meta, 0), await page.text('#calWeekLabel'));
      await page.click('#calNext');
      await page.click('#calNext');
      check('连点两次下一周 → ' + weekLabel(meta, 2), (await page.text('#calWeekLabel')) === weekLabel(meta, 2), await page.text('#calWeekLabel'));
      await page.click('#calToday');
      check('今天 → ' + weekLabel(meta, 0), (await page.text('#calWeekLabel')) === weekLabel(meta, 0), await page.text('#calWeekLabel'));

      // 快捷键（合成 KeyboardEvent，不发真实按键）
      await page.press('ArrowRight');
      check('快捷键 → 下一周', (await page.text('#calWeekLabel')) === weekLabel(meta, 1), await page.text('#calWeekLabel'));
      await page.press('ArrowLeft');
      check('快捷键 ← 上一周', (await page.text('#calWeekLabel')) === weekLabel(meta, 0), await page.text('#calWeekLabel'));
      await page.click('#calNext');
      await page.press('t');
      check('快捷键 T 回到今天', (await page.text('#calWeekLabel')) === weekLabel(meta, 0), await page.text('#calWeekLabel'));

      // 搜索过滤
      await page.setValue('#calSearch', '高等');
      await sleep(150);
      const filtered = await page.evaluate(() => ({
        hits: document.querySelectorAll('.blk.hit').length,
        dims: document.querySelectorAll('.blk.dim').length,
        hitText: (document.querySelector('.blk.hit .t') || {}).textContent || '',
      }));
      check('搜索「高等」命中块加 hit', filtered.hits === 1 && filtered.hitText === '高等代数', filtered);
      check('搜索时未命中块淡出（dim）', filtered.dims >= 3, filtered.dims);
      await page.setValue('#calSearch', '');
      await sleep(150);
      check(
        '清空搜索后恢复（无 hit/dim）',
        (await page.evaluate(() => document.querySelectorAll('.blk.hit, .blk.dim').length)) === 0
      );
    },
  },

  // ---------- 4.1 月视图 + 一次性日期事件 ----------
  {
    name: 't-month',
    title: '月视图 42 格、切月、点日期创建一次性事件并提交 date',
    run: async (page, { check }) => {
      await page.click('#calViewMonth');
      check('月视图 tab 选中', await page.evaluate(() => document.getElementById('calViewMonth').classList.contains('on')));
      check(
        '月视图显示、周网格/议程隐藏',
        await page.evaluate(() => !document.getElementById('calMonth').hidden && document.getElementById('calScroll').hidden && document.getElementById('calAgenda').hidden)
      );
      check('月视图 7 列 42 格', (await page.count('.cm-cell')) === 42 && (await page.count('.cm-head .cm-dow')) === 7);
      const cell = await page.evaluate(() => {
        const c = [...document.querySelectorAll('.cm-cell:not(.out)')][0];
        return c ? { date: c.dataset.cmdate } : null;
      });
      check('月视图有本月日期格', !!cell && /^\d{4}-\d{2}-\d{2}$/.test(cell.date), cell);
      await page.click('.cm-cell:not(.out)');
      check('点日期打开编辑器并回填 date', await page.evaluate((d) => !document.getElementById('calEditor').hidden && document.getElementById('ceDate').value === d, cell.date));
      await page.setValue('#ceTitle', '月视图特殊日程');
      await page.setValue('#ceStart', '09:00');
      await page.setValue('#ceEnd', '10:00');
      await page.click('#ceSave');
      await page.waitFor(() => (window.__stubCalls || []).some((c) => c.method === 'SaveCalendar'), 6000);
      const body = await page.evaluate(() => {
        const c = (window.__stubCalls || []).filter((x) => x.method === 'SaveCalendar').pop();
        if (!c) return null;
        try { return JSON.parse(c.args[0]); } catch (e) { return null; }
      });
      check('SaveCalendar 带 date', !!body && body.date === cell.date, body);
      check('日期事件不发送 days/weeks', !!body && !body.days && !body.weeks, body);
    },
  },

  // ---------- 5. T28：保留段块旁弹层 ----------
  {
    name: 't28-popover',
    title: '点保留段块 → 弹层（字段齐全、scrollY 不变）、保存 SaveReserved、删除二次确认、Esc 关闭',
    run: async (page, { check }) => {
      const scrollBefore = await page.evaluate(() => window.scrollY);
      await page.click('.resv-blk');
      check('点保留段块后弹层出现', await page.evaluate(() => !document.getElementById('resvPop').hidden));
      check('弹层标题「编辑保留段」', (await page.text('#resvPopTitle')) === '编辑保留段');
      check(
        '字段齐全：名称/开始/结束 都是输入框',
        await page.evaluate(() => {
          const t = document.getElementById('rpTitle');
          const s = document.getElementById('rpStart');
          const e = document.getElementById('rpEnd');
          return !!t && !!s && !!e && t.type === 'text' && s.type === 'time' && e.type === 'time';
        })
      );
      check(
        '字段值回填（名称/开始/结束）',
        await page.evaluate(() =>
          document.getElementById('rpTitle').value === '晚自习保留' &&
          document.getElementById('rpStart').value === '19:00' &&
          document.getElementById('rpEnd').value === '22:00'
        )
      );
      check('已有条目显示删除按钮', await page.evaluate(() => document.getElementById('rpDelete').hidden === false));
      check('点保留段块不滚动页面（scrollY 不变）', (await page.evaluate(() => window.scrollY)) === scrollBefore);

      // 保存 → SaveReserved 参数正确 → 周视图/列表立即刷新
      await page.setValue('#rpTitle', '晚自习保留2');
      await page.setValue('#rpStart', '20:00');
      await page.setValue('#rpEnd', '23:00');
      await page.click('#rpSave');
      await page.waitFor(() => document.getElementById('resvPop').hidden === true, 6000);
      const saveCalls = await page.stubCalls('SaveReserved');
      const saveCall = saveCalls[0];
      const body = saveCall ? parseCall(saveCall) : null;
      check('保存调用 SaveReserved', saveCalls.length === 1, saveCalls.length);
      check('SaveReserved 带 id（编辑已有 r1）', !!body && body.id === 'r1', body);
      check('SaveReserved 名称/开始/结束正确', !!body && body.title === '晚自习保留2' && body.start === '20:00' && body.end === '23:00', body);
      check(
        'SaveReserved days 全周 + enabled=true',
        !!body && JSON.stringify(body.days) === JSON.stringify([1, 2, 3, 4, 5, 6, 7]) && body.enabled === true,
        body
      );
      check(
        '保存后周视图块文字立即刷新',
        await page.waitFor(() => {
          const b = document.querySelector('.resv-blk');
          return !!b && b.querySelector('.t').textContent === '晚自习保留2' && b.querySelector('.s').textContent === '20:00-23:00';
        }, 6000)
      );

      // 删除：先二次确认 → 取消不删 → 确认才调 DeleteReserved
      await page.click('.resv-blk');
      await page.waitFor(() => !document.getElementById('resvPop').hidden, 3000);
      await page.click('#rpDelete');
      const dlg = await confirmDialog(page);
      check('删除先弹二次确认「确定删除该保留段？」', dlg.title === '确定删除该保留段？', dlg.title);
      await page.click('#dlgCancel');
      await sleep(120);
      check(
        '确认框点取消不删除（弹层还开着）',
        await page.evaluate(() => !document.getElementById('resvPop').hidden && document.getElementById('mask').hidden)
      );
      check('取消后没有发 DeleteReserved', (await page.stubCalls('DeleteReserved')).length === 0);
      await page.click('#rpDelete');
      await confirmDialog(page);
      await page.click('#dlgOk');
      await page.waitFor(() => document.getElementById('resvPop').hidden === true, 6000);
      const delCalls = await page.stubCalls('DeleteReserved');
      check(
        '确认后调用 DeleteReserved(id=r1)',
        delCalls.length === 1 && (parseCall(delCalls[0]) || {}).id === 'r1',
        delCalls.map(parseCall)
      );
      check('删除后列表显示空态入口「暂无保留段」', /暂无保留段/.test(await page.text('#resvList')));
      check('删除后提示 resvHint 可见', await page.evaluate(() => document.getElementById('resvHint').hidden === false));

      // Esc 关闭
      await page.evaluate(() => { document.getElementById('cardReserved').open = true; });
      await page.click('#resvNewBtn');
      check(
        '新增保留段打开同一弹层（标题「新增保留段」）',
        await page.evaluate(() => !document.getElementById('resvPop').hidden && document.getElementById('resvPopTitle').textContent === '新增保留段')
      );
      await page.press('Escape');
      check('Esc 关闭弹层', await page.evaluate(() => document.getElementById('resvPop').hidden === true));
    },
  },

  // ---------- 6. T28：三小栏目折叠 ----------
  {
    name: 't28-folds',
    title: '租约/待批准/今日可用时段折叠、标题数量、内容区 scrollHeight > clientHeight',
    run: async (page, { check }) => {
      const folds = await page.evaluate(() => {
        const out = {};
        ['foldLeases', 'foldPending', 'foldAway'].forEach((id) => {
          const d = document.getElementById(id);
          // 折叠区可能位于非当前 Tab（display:none 时 scrollHeight=0）；测量时临时显示，测完还原。
          const host = d.closest('[data-tab]');
          const wasHidden = host ? host.hidden : false;
          if (host) host.hidden = false;
          d.open = true;
          const body = d.querySelector('.fold-body');
          const cs = getComputedStyle(body);
          out[id] = {
            title: d.querySelector('.fold-title').textContent,
            tag: d.tagName,
            overflowY: cs.overflowY,
            maxHeight: cs.maxHeight,
            scrollH: body.scrollHeight,
            clientH: body.clientHeight,
          };
          if (host) host.hidden = wasHidden;
        });
        return out;
      });
      check('折叠标题 租约（24）', folds.foldLeases.title === '租约（24）', folds.foldLeases.title);
      check('折叠标题 待批准（14）', folds.foldPending.title === '待批准（14）', folds.foldPending.title);
      check('折叠标题 今日可用时段（14）', folds.foldAway.title === '今日可用时段（14）', folds.foldAway.title);
      check(
        '三个小栏目都是可折叠 <details class=fold>',
        ['foldLeases', 'foldPending', 'foldAway'].every((id) => folds[id].tag === 'DETAILS')
      );
      check('租约内容区 overflow-y:auto', folds.foldLeases.overflowY === 'auto', folds.foldLeases.overflowY);
      check('租约内容区 max-height:320px', folds.foldLeases.maxHeight === '320px', folds.foldLeases.maxHeight);
      check('租约内容区出现纵向滚动', folds.foldLeases.scrollH > folds.foldLeases.clientH, folds.foldLeases);
      check('待批准内容区出现纵向滚动', folds.foldPending.scrollH > folds.foldPending.clientH, folds.foldPending);
      check('今日可用时段内容区出现纵向滚动', folds.foldAway.scrollH > folds.foldAway.clientH, folds.foldAway);

      await page.evaluate(() => { if (window.__applyMainTab) window.__applyMainTab('overview', false); });
      const toggled = await page.evaluate(async () => {
        const d = document.getElementById('foldLeases');
        const s = d.querySelector('summary');
        const openH = d.getBoundingClientRect().height;
        s.click();
        await new Promise((r) => setTimeout(r, 150));
        const closedH = d.getBoundingClientRect().height;
        const closed = d.open === false && closedH < openH - 20;
        s.click();
        await new Promise((r) => setTimeout(r, 150));
        const reopened = d.open === true && d.querySelector('.fold-body').clientHeight > 0;
        return { closed, reopened, openH, closedH };
      });
      check('点标题折叠（高度变小、内容区收起）', toggled.closed === true, toggled);
      check('再点标题展开', toggled.reopened === true, toggled);
    },
  },

  // ---------- 7. T31：议程多选批量 / 行内新建 / 周次网格 ----------
  {
    name: 't31-agenda',
    title: '议程 checkbox 选 2 → 浮动条「已选 2 项」→ 批量删除（参数正确）→ 取消选择；行内 + 预填；周次网格 1–8',
    run: async (page, { check, state }) => {
      const wantAgendaRows = expectedAgendaRows(state);
      await page.click('#calViewAgenda');
      await page.waitFor(() => document.querySelectorAll('.ag-row').length > 0, 6000);
      check('议程视图 ' + wantAgendaRows + ' 行（未来 14 天）', (await page.count('.ag-row')) === wantAgendaRows, await page.count('.ag-row'));

      // 选同一天的两个「每周重复」日程（c1/c5 都是周二、无周次限制）→ 影响 1 个周次、整块删除。
      // 注意：议程勾选框普通点击 = 重新开始选（会清空上一次），多选要 Ctrl 点选（与真实用户一致）。
      // 复选框的勾选态由浏览器 pre-click 步骤在派发 click 前翻转，所以第 2 个用 ctrlKey 的
      // 合成 MouseEvent 就等价于「Ctrl 点选」（不预先改 checked，否则会被翻转成 false）。
      const picked = await page.evaluate(() => {
        const rows = [...document.querySelectorAll('.ag-row')];
        const first = rows.find((r) => r.dataset.agid === 'c1');
        const other = rows.find((r) => r.dataset.agid === 'c5' && first && r.dataset.agdate === first.dataset.agdate);
        if (!first || !other) return null;
        first.querySelector('.ag-check').click();
        other.querySelector('.ag-check').dispatchEvent(new MouseEvent('click', { bubbles: true, cancelable: true, ctrlKey: true }));
        return { a: first.dataset.agid, b: other.dataset.agid, week: first.dataset.agweek };
      });
      check('同一天勾选 2 个不同日程', !!picked && picked.a !== picked.b, picked);
      if (!picked) throw new Error('议程里找不到同一天的两个不同日程行，无法继续批量删除断言');
      const bar = await page.evaluate(() => ({
        hidden: document.getElementById('agBulk').hidden,
        n: document.getElementById('agBulkN').textContent,
        btn: document.getElementById('calSelectBtn').textContent,
        selected: document.querySelectorAll('.ag-row.selected').length,
      }));
      check('浮动操作条出现且「已选 2 项」', bar.hidden === false && bar.n === '已选 2 项', bar);
      check('已选行打上 selected 高亮', bar.selected === 2, bar.selected);
      check('选择模式按钮变「退出选择」', bar.btn === '退出选择', bar.btn);

      await page.click('#agBulkDel');
      const dlg = await confirmDialog(page);
      check('批量删除确认标题「批量删除 2 个时间块？」', dlg.title === '批量删除 2 个时间块？', dlg.title);
      check('批量删除确认文案含「2 个时间块 / 影响 1 个周次」', /2 个时间块 \/ 影响 1 个周次/.test(dlg.body || ''), dlg.body);
      await page.click('#dlgOk');
      await page.waitFor(() => (window.__stubCalls || []).filter((c) => c.method === 'DeleteCalendar').length >= 2, 6000);
      const delIds = (await page.stubCalls('DeleteCalendar')).map((c) => (parseCall(c) || {}).id).sort();
      const wantIds = [picked.a, picked.b].sort();
      check('批量删除调用 DeleteCalendar 参数正确（两条 id）', JSON.stringify(delIds) === JSON.stringify(wantIds), { delIds, wantIds });
      await page.waitFor(() => document.getElementById('agBulk').hidden === true, 6000);
      check(
        '删除后退出选择模式且「已选 0 项」',
        await page.evaluate(() => document.getElementById('agBulk').hidden === true && document.getElementById('agBulkN').textContent === '已选 0 项')
      );
      const wantAfterDelete = expectedAgendaRows(state, [picked.a, picked.b]);
      await sleep(500);   // 等 refresh() 重新拉 state 并重画议程
      check('删除后议程剩 ' + wantAfterDelete + ' 行', (await page.count('.ag-row')) === wantAfterDelete, await page.count('.ag-row'));

      // 行内「+」：打开新建并预填该行日期 / 单周。
      // 放在批量改周次之前：改成 1–8 周后这些块不再落在未来 14 天（第 15/16 周）的议程窗口里。
      const add = await page.evaluate(() => {
        const row = document.querySelector('.ag-row[data-agid="c4"]');
        if (!row) return null;
        const wk = Number(row.dataset.agweek);
        const day = Number(row.dataset.agday);
        row.querySelector('[data-agadd]').click();
        return {
          wk,
          day,
          editorHidden: document.getElementById('calEditor').hidden,
          title: document.getElementById('ceTitle').value,
          start: document.getElementById('ceStart').value,
          end: document.getElementById('ceEnd').value,
          weeks: document.getElementById('ceWeeks').value,
          msg: document.getElementById('ceMsg').textContent,
          days: [...document.querySelectorAll('#ceDays input:checked')].map((n) => Number(n.value)),
        };
      });
      check('行内 + 打开新建编辑器（calEditor 可见）', !!add && add.editorHidden === false, add);
      check('预填空白名称 + 08:00–09:40', !!add && add.title === '' && add.start === '08:00' && add.end === '09:40', add);
      check('预填单周（ceWeeks = 该行周次）', !!add && add.weeks === String(add.wk), add && add.weeks);
      check('预填星期 = 该行星期', !!add && add.days.length === 1 && add.days[0] === add.day, add && add.days);
      check(
        '提示「新增日程 · 单周（第 N 周，周X）」',
        !!add && add.msg === '新增日程 · 单周（第 ' + add.wk + ' 周，' + DAY_CN[add.day - 1] + '）',
        add && add.msg
      );
      await page.press('Escape');
      check('Esc 关闭行内新建编辑器', await page.evaluate(() => document.getElementById('calEditor').hidden === true));

      // 取消选择（退出选择模式）
      await page.evaluate(() => document.querySelector('.ag-row .ag-check').click());
      await page.waitFor(() => document.getElementById('agBulk').hidden === false, 4000);
      await page.click('#agBulkCancel');
      check(
        '点「取消」退出选择模式',
        await page.evaluate(() => document.getElementById('agBulk').hidden === true && document.querySelectorAll('.ag-row.selected').length === 0)
      );

      // 周次网格「1–8」→ SaveCalendar weeks 正确（第 1 个原生点，其余 Ctrl 点选）
      const picked2 = await page.evaluate(() => {
        const seen = new Set();
        const rows = [];
        for (const r of document.querySelectorAll('.ag-row')) {
          if (seen.has(r.dataset.agid)) continue;
          seen.add(r.dataset.agid);
          rows.push(r);
          if (rows.length === 2) break;
        }
        if (rows.length !== 2) return null;
        rows[0].querySelector('.ag-check').click();
        rows[1].querySelector('.ag-check').dispatchEvent(new MouseEvent('click', { bubbles: true, cancelable: true, ctrlKey: true }));
        return rows.map((r) => r.dataset.agid);
      });
      check('再选 2 个不同日程进入选择模式', !!picked2, picked2);
      if (!picked2) throw new Error('议程里选不出 2 个不同日程，无法继续批量改周次断言');
      await page.click('#agBulkWeeks');
      await page.waitFor(() => document.getElementById('weekGridPop').hidden === false, 4000);
      check('打开批量改周次浮层', await page.evaluate(() => document.getElementById('weekGridPop').hidden === false));
      const grid = await page.evaluate(() => ({
        cells: document.querySelectorAll('#wkGrid input[data-wk]').length,
        quick: [...document.querySelectorAll('#wkQuick button')].map((b) => b.dataset.wkquick),
      }));
      check('周次网格 1–20 周', grid.cells === 20, grid.cells);
      check('快捷项含「1–8」', grid.quick.indexOf('1-8') >= 0, grid.quick);
      await page.evaluate(() => document.querySelector('#wkQuick [data-wkquick="1-8"]').click());
      const checked = await page.evaluate(() => [...document.querySelectorAll('#wkGrid input[data-wk]:checked')].map((n) => Number(n.dataset.wk)));
      check('点「1–8」勾选第 1–8 周', JSON.stringify(checked) === JSON.stringify([1, 2, 3, 4, 5, 6, 7, 8]), checked);
      await page.click('#wkSave');
      await page.waitFor(() => (window.__stubCalls || []).filter((c) => c.method === 'SaveCalendar').length >= 2, 6000);
      const bodies = (await page.stubCalls('SaveCalendar')).map(parseCall);
      const weeksOk = picked2.every((id) =>
        bodies.some((b) => b && b.id === id && JSON.stringify(b.weeks) === JSON.stringify([1, 2, 3, 4, 5, 6, 7, 8]))
      );
      check('批量改周次 SaveCalendar weeks=[1..8]（两个块）', weeksOk, bodies.map((b) => b && { id: b.id, weeks: b.weeks }));
      check('保存后周次浮层关闭', await page.evaluate(() => document.getElementById('weekGridPop').hidden === true));
    },
  },

  // ---------- 8. 空状态 ----------
  {
    name: 'empty',
    title: '空状态：无保留段 / 无租约 / 无待批准 / 今日无日程 / 议程空提示',
    state: emptyState,
    run: async (page, { check }) => {
      check('无租约空态文案', /暂无租约/.test(await page.text('#leases')));
      check('无待批准空态文案', /没有待批准任务/.test(await page.text('#pending')));
      check('今日无日程空态文案', /今天没有日程/.test(await page.text('#away')));
      check(
        '折叠标题 租约（0）/ 待批准（0）/ 今日可用时段（0）',
        (await page.text('#foldLeasesTitle')) === '租约（0）' &&
          (await page.text('#foldPendingTitle')) === '待批准（0）' &&
          (await page.text('#foldAwayTitle')) === '今日可用时段（0）'
      );
      check(
        '无保留段空态入口「暂无保留段 · 点这里新增」',
        await page.evaluate(() => {
          const list = document.getElementById('resvList');
          return /暂无保留段/.test(list.textContent) && !!list.querySelector('[data-resvnew]');
        })
      );
      check('resvHint 提示可见', await page.evaluate(() => document.getElementById('resvHint').hidden === false));
      check('周视图没有保留段块', (await page.count('.resv-blk')) === 0, await page.count('.resv-blk'));
      check('徽标主文案仍为「保留（需批准）」', (await page.text('#modeText')) === '保留（需批准）');
      check('无当前保留段时徽标时间为空', (await page.text('#modeTime')) === '', await page.text('#modeTime'));
      await page.click('#calViewAgenda');
      check('议程空态提示存在', /未来 14 天没有日程/.test(await page.text('#calAgenda .ag-empty')), await page.text('#calAgenda .ag-empty'));
    },
  },

  // ---------- 9. 窄屏 ----------
  {
    name: 'narrow',
    title: '窄屏 600×800：日历视图可用、议程 checkbox 走选择模式',
    viewport: { width: 600, height: 800, scale: 1 },
    run: async (page, { check, state }) => {
      const wantAgendaRows = expectedAgendaRows(state);
      check('视口宽 600', (await page.evaluate(() => window.innerWidth)) === 600, await page.evaluate(() => window.innerWidth));
      check('窄屏周视图仍 7 列', (await page.count('.cal-col')) === 7, await page.count('.cal-col'));
      check(
        '日历工具栏控件都有可见尺寸',
        await page.evaluate(() => {
          const els = [...document.querySelectorAll('.cal-toolbar button'), ...document.querySelectorAll('.cal-toolbar input')];
          return els.length > 0 && els.every((e) => {
            const r = e.getBoundingClientRect();
            return r.width > 0 && r.height > 0;
          });
        })
      );
      check(
        '日历内容可横向滚动看完一周（min-width 820px，页面可横滚）',
        await page.evaluate(() => {
          const s = document.getElementById('calScroll');
          const grid = document.getElementById('calGrid');
          const canScroll =
            s.scrollWidth > s.clientWidth ||
            document.body.scrollWidth > window.innerWidth ||
            document.documentElement.scrollWidth > window.innerWidth;
          return canScroll && grid.getBoundingClientRect().width >= 819;
        })
      );
      check(
        '窄屏 7 列都有宽度',
        await page.evaluate(() => {
          const cols = [...document.querySelectorAll('.cal-col')];
          return cols.length === 7 && cols.every((c) => c.getBoundingClientRect().width > 40);
        })
      );

      await page.click('#calViewAgenda');
      await page.waitFor(() => document.querySelectorAll('.ag-row').length > 0, 6000);
      check('窄屏议程 ' + wantAgendaRows + ' 行', (await page.count('.ag-row')) === wantAgendaRows, await page.count('.ag-row'));
      check(
        '窄屏勾选框默认隐藏（走选择模式）',
        await page.evaluate(() => {
          const cb = document.querySelector('.ag-row .ag-check');
          return !cb || getComputedStyle(cb).display === 'none';
        })
      );
      await page.click('#calSelectBtn');
      check(
        '点「选择」进入选择模式（勾选框出现）',
        await page.evaluate(() => {
          const cb = document.querySelector('.ag-row .ag-check');
          return !!cb && getComputedStyle(cb).display !== 'none' && document.getElementById('calSelectBtn').textContent === '退出选择';
        })
      );
      await page.evaluate(() => document.querySelector('.ag-row .ag-check').click());
      check(
        '选择模式勾选 1 项 → 浮动条「已选 1 项」',
        await page.evaluate(() => document.getElementById('agBulk').hidden === false && document.getElementById('agBulkN').textContent === '已选 1 项')
      );
      check(
        '浮动操作条不超出窄视口',
        await page.evaluate(() => {
          const r = document.getElementById('agBulk').getBoundingClientRect();
          return r.left >= -1 && r.right <= window.innerWidth + 1;
        })
      );
      await page.click('#agBulkCancel');
      check(
        '取消后退出选择模式',
        await page.evaluate(() => document.getElementById('agBulk').hidden === true && !document.getElementById('calAgenda').classList.contains('selecting'))
      );
    },
  },

  // ---------- 10. T18 主题 / 强调色 / 背景（深色可读性是无感断言重点） ----------
  {
    name: 't18-theme',
    title: 'T18 主题：7 套预设 / 深色切换与可读性 / 自定义强调色 / 背景三模式 / 持久化',
    run: async (page, { check, shot }) => {
      // 1) 打开设置抽屉 → 常规组顶部就是主题选择器
      await page.click('#settingsOpen');
      await page.waitFor(() => document.getElementById('settingsMask').hidden === false, 4000);
      check('设置抽屉打开', await page.evaluate(() => document.getElementById('settingsMask').hidden === false));

      const themeInfo = await page.evaluate(() => ({
        n: document.querySelectorAll('#themeGrid .theme-card').length,
        ids: [...document.querySelectorAll('#themeGrid .theme-card')].map((b) => b.dataset.theme),
        on: [...document.querySelectorAll('#themeGrid .theme-card.on')].map((b) => b.dataset.theme),
      }));
      check('7 张主题色块卡片', themeInfo.n === 7, themeInfo);
      check(
        '7 套预设 id 完整且顺序固定',
        JSON.stringify(themeInfo.ids) === JSON.stringify(['paper', 'dark', 'morandi', 'indigo', 'forest', 'amber', 'mono']),
        themeInfo.ids
      );
      check('默认选中「纸白」', JSON.stringify(themeInfo.on) === JSON.stringify(['paper']), themeInfo.on);
      // 需求：启动时检查更新默认关 → 默认偏好不该触发联网
      check('默认不检查更新（0 次 CheckUpdate）', (await page.stubCalls('CheckUpdate')).length === 0, (await page.stubCalls('CheckUpdate')).length);
      await sleep(260); // 抽屉有 180ms 滑入动画，等它稳定再截图
      await shot('theme-picker'); // 浅色 + 主题选择器

      // 2) 切深色：CSS 变量、body/卡片/抽屉实际背景都要变
      await page.evaluate(() => document.querySelector('#themeGrid .theme-card[data-theme="dark"]').click());
      const dark = await page.evaluate(() => {
        const root = document.documentElement;
        const cs = getComputedStyle(root);
        const card = document.querySelector('.card');
        return {
          theme: root.dataset.theme,
          paper: cs.getPropertyValue('--paper').trim(),
          ink: cs.getPropertyValue('--ink').trim(),
          cardBg: card ? getComputedStyle(card).backgroundColor : '',
          drawerBg: getComputedStyle(document.getElementById('settingsDrawer')).backgroundColor,
          bodyBg: getComputedStyle(document.body).backgroundColor,
        };
      });
      check('切深色：html[data-theme=dark]', dark.theme === 'dark', dark);
      check('切深色：--paper = #12161d', dark.paper === '#12161d', dark.paper);
      check('切深色：--ink = #e6eaf0', dark.ink === '#e6eaf0', dark.ink);
      check('切深色：卡片背景变深', dark.cardBg === 'rgb(26, 32, 41)', dark.cardBg);
      check('切深色：抽屉背景变深', dark.drawerBg === 'rgb(18, 22, 29)', dark.drawerBg);

      // 3) 深色可读性（WCAG 对比度）：正文 / 卡片 / 表格 / 抽屉 / 设置卡 / 折叠 / 主题卡
      const contrast = {};
      for (const [name, sel] of [
        ['body', 'body'], ['card', '.card'], ['table', 'table'],
        ['drawer', '#settingsDrawer'], ['setCard', '#setPaneGeneral .set-card'],
        ['fold', '.fold > summary.fold-head'], ['themeCard', '#themeGrid .theme-card'],
      ]) {
        contrast[name] = await contrastOf(page, sel);
      }
      const low = Object.entries(contrast).filter(([, v]) => !(v.ratio >= 4.5)).map(([k, v]) => k + '=' + v.ratio);
      check('深色：正文/卡片/表格/抽屉/设置卡/主题卡对比度均 ≥ 4.5', low.length === 0, { low, contrast });
      check('深色：折叠标题对比度 ≥ 4.5（--muted 也够亮）', contrast.fold.ratio >= 4.5, contrast.fold);
      check('深色：无元素回落到透明背景（缺背景兜底）', Object.values(contrast).every((v) => !v.missing), contrast);

      // 4) 自定义强调色：input 事件即时生效 + 派生淡底；恢复默认回到「跟随主题」
      await page.evaluate(() => {
        const el = document.getElementById('setAccent');
        el.value = '#1a7f37';
        el.dispatchEvent(new Event('input', { bubbles: true }));
        el.dispatchEvent(new Event('change', { bubbles: true }));
      });
      const accent = await page.evaluate(() => ({
        inline: document.documentElement.style.getPropertyValue('--accent').trim(),
        hex: document.getElementById('setAccentHex').textContent,
        soft: document.documentElement.style.getPropertyValue('--accent-soft').trim(),
        ink: document.documentElement.style.getPropertyValue('--accent-ink').trim(),
      }));
      check('自定义强调色生效（--accent=#1a7f37）', accent.inline === '#1a7f37', accent);
      check('强调色回显 #1a7f37', accent.hex === '#1a7f37', accent.hex);
      check('强调色派生淡底 rgba(26,127,55,…)', /^rgba\(26, 127, 55/.test(accent.soft), accent.soft);
      check('强调色上的文字色按亮度取白字', accent.ink === '#ffffff', accent.ink);
      await page.click('#setAccentReset');
      const accentReset = await page.evaluate(() => ({
        inline: document.documentElement.style.getPropertyValue('--accent').trim(),
        computed: getComputedStyle(document.documentElement).getPropertyValue('--accent').trim(),
      }));
      check('恢复默认：不再内联覆盖（跟随当前主题）', accentReset.inline === '', accentReset);
      check('恢复默认：深色主题用回自己的强调色 #e05a5a', accentReset.computed === '#e05a5a', accentReset.computed);

      // 5) 背景三模式：内置纹理（点阵→方格）、不透明度/模糊 clamp、图片导入/清除
      await page.evaluate(() => document.querySelector('#bgModes input[value="texture"]').click());
      const tex = await page.evaluate(() => ({
        mode: document.documentElement.dataset.bgmode,
        image: document.documentElement.style.getPropertyValue('--bg-image').trim(),
        opacity: document.documentElement.style.getPropertyValue('--bg-opacity').trim(),
        wrapperHidden: document.getElementById('bgTextureWrap').hidden,
      }));
      check('背景切「内置纹理」', tex.mode === 'texture' && tex.wrapperHidden === false, tex);
      check('默认纹理是点阵（radial-gradient）', tex.image.indexOf('radial-gradient') === 0, tex.image.slice(0, 60));
      check('不透明度默认 35%', tex.opacity === '0.35', tex.opacity);
      await page.evaluate(() => document.querySelector('#bgTexGrid .tex-card[data-tex="grid"]').click());
      const texGrid = await page.evaluate(() => document.documentElement.style.getPropertyValue('--bg-image').trim());
      check('切到方格纹理（linear-gradient）', texGrid.indexOf('linear-gradient') === 0, texGrid.slice(0, 60));
      // 滑块：不透明度 60 / 模糊 8
      await page.setValue('#bgOpacity', '60');
      await page.setValue('#bgBlur', '8');
      const bgVars = await page.evaluate(() => ({
        opacity: document.documentElement.style.getPropertyValue('--bg-opacity').trim(),
        blur: document.documentElement.style.getPropertyValue('--bg-blur').trim(),
        labelO: document.getElementById('bgOpacityVal').textContent,
        labelB: document.getElementById('bgBlurVal').textContent,
        beforeOpacity: getComputedStyle(document.body, '::before').opacity,
        beforeFilter: getComputedStyle(document.body, '::before').filter,
      }));
      check('不透明度 60% 实时生效', bgVars.opacity === '0.6' && bgVars.beforeOpacity === '0.6', bgVars);
      check('模糊 8px 实时生效', bgVars.blur === '8px' && /blur\(8px\)/.test(bgVars.beforeFilter), bgVars);
      check('滑块数值回显 60% / 8px', bgVars.labelO === '60%' && bgVars.labelB === '8px', bgVars);

      // 导入图片（stub 返回文件名）→ image 模式；再清除 → none
      await page.click('#bgImportBtn');
      await page.waitFor(() => document.documentElement.dataset.bgmode === 'image', 4000);
      const img = await page.evaluate(() => ({
        mode: document.documentElement.dataset.bgmode,
        name: document.getElementById('bgImageName').textContent,
        size: document.documentElement.style.getPropertyValue('--bg-size').trim(),
        repeat: document.documentElement.style.getPropertyValue('--bg-repeat').trim(),
      }));
      check('导入背景后切 image 模式', img.mode === 'image', img);
      check('图片文件名回显（stub: bg-stub-…png）', /^bg-stub-.*\.png$/.test(img.name), img.name);
      check('图片层 cover 不重复', img.size === 'cover' && img.repeat === 'no-repeat', img);
      await page.click('#bgClearBtn');
      await page.waitFor(() => document.documentElement.dataset.bgmode === 'none', 4000);
      check('清除背景后回到 none', await page.evaluate(() => document.documentElement.dataset.bgmode === 'none'));

      // 6) 持久化：SaveUIPrefs 被调用且最后一次包含深色主题 + 背景参数
      const saves = await page.stubCalls('SaveUIPrefs');
      check('切换过程中多次保存偏好（SaveUIPrefs ≥ 2 次）', saves.length >= 2, saves.length);
      const stubPrefs = await page.stubState();
      const saved = stubPrefs.deskPrefs || {};
      check('持久化：theme=dark', saved.theme === 'dark', saved.theme);
      check('持久化：默认强调色 #c93b3b（恢复默认后）', saved.accent === '#c93b3b', saved.accent);
      check('持久化：背景参数 60% / 8px', saved.backgroundOpacity === 60 && saved.backgroundBlur === 8, saved);

      // 7) 关掉抽屉，深色主界面截图 + 议程/弹层可读性（弹层/抽屉/折叠/议程都要能看）
      await page.click('#setDrawerClose');
      await page.waitFor(() => document.getElementById('settingsMask').hidden === true, 4000);
      await sleep(320); // 等「背景已清除」轻提示淡出，截图干净
      await shot('theme-dark');
      await page.click('#calViewAgenda');
      await page.waitFor(() => document.querySelectorAll('.ag-row').length > 0, 6000);
      const agText = await contrastOf(page, '.ag-row .tt');
      check('深色：议程行文字可读（≥ 4.5）', agText.ratio >= 4.5, agText);
      await page.click('#calViewWeek');
      await page.waitFor(() => document.querySelectorAll('.resv-blk').length > 0, 6000);
      const blkText = await contrastOf(page, '.resv-blk');
      check('深色：保留段块（弹层触发器）文字可读（≥ 4.5）', blkText.ratio >= 4.5, blkText);
      await page.click('.resv-blk');
      await page.waitFor(() => document.getElementById('resvPop').hidden === false, 4000);
      const pop = await contrastOf(page, '#resvPop');
      check('深色：保留段弹层可读（≥ 4.5）', pop.ratio >= 4.5, pop);
      check('深色：弹层背景是深色卡片', await page.evaluate(() => getComputedStyle(document.getElementById('resvPop')).backgroundColor === 'rgb(26, 32, 41)'));

      // 8) 深色下其余浮层/日历也不能漏（验收重点：所有弹层、抽屉、折叠、议程、日历）
      await page.press('Escape'); // 关保留段弹层
      const courseBlk = await contrastOf(page, '.blk:not(.resv-blk)');
      check('深色：日历课程块文字可读（内联淡彩底 + 压暗层，≥ 4.5）', courseBlk.ratio >= 4.5, courseBlk);

      // 8.1 应用内确认框（点待批准任务的「删除」→ #mask dialog，不是原生 confirm）
      await page.evaluate(() => { const b = document.querySelector('[data-delete]'); if (b) b.click(); });
      await page.waitFor(() => document.getElementById('mask').hidden === false, 4000);
      const dlg = await contrastOf(page, '#mask .dialog');
      check('深色：确认框可读（≥ 4.5）', dlg.ratio >= 4.5, dlg);
      await page.click('#dlgCancel');
      await page.waitFor(() => document.getElementById('mask').hidden === true, 2000);

      // 8.2 议程行内 ⋯ 菜单 + 从菜单打开日历编辑面板
      await page.click('#calViewAgenda');
      await page.waitFor(() => document.querySelectorAll('.ag-more').length > 0, 6000);
      await page.evaluate(() => document.querySelector('.ag-more').click());
      await page.waitFor(() => document.querySelectorAll('.ag-menu').length > 0, 4000);
      const agMenu = await contrastOf(page, '.ag-menu');
      check('深色：议程 ⋯ 菜单可读（≥ 4.5）', agMenu.ratio >= 4.5, agMenu);
      const editOpened = await page.evaluate(() => {
        const b = document.querySelector('.ag-menu [data-agmenu="edit"]');
        if (!b) return false;
        b.click();
        return true;
      });
      check('深色：议程菜单能打开日历编辑器', editOpened === true, editOpened);
      await page.waitFor(() => document.getElementById('calEditor').hidden === false, 4000);
      const editor = await contrastOf(page, '#calEditor');
      check('深色：日历编辑面板可读（≥ 4.5）', editor.ratio >= 4.5, editor);
      await page.click('#ceCancel');
      await page.waitFor(() => document.getElementById('calEditor').hidden === true, 3000);

      // 8.3 首次使用向导浮层（设置 → 数据与历史 → 重新打开向导）
      await page.click('#settingsOpen');
      await page.waitFor(() => document.getElementById('settingsMask').hidden === false, 4000);
      await page.click('#setNavData');
      await page.click('#setReopenOnb');
      await page.waitFor(() => document.getElementById('onbMask').hidden === false, 5000);
      const onb = await contrastOf(page, '#onbMask .onb-card');
      check('深色：向导浮层可读（≥ 4.5）', onb.ratio >= 4.5, onb);
      await page.click('#onbLater');
    },
  },

  // ---------- 11. T18 更新检查：横幅三态 + 绝不自动安装 ----------
  {
    name: 't18-update',
    title: 'T18 更新：启动检查出横幅 / 手动检查 / 未配置提示 / 只提示不自动装',
    state: () => {
      const s = baseState();
      // 启动时检查更新 = 开、更新源 = GitHub（场景里通过 __updateMode 切换返回值）
      s.deskPrefs = {
        theme: 'paper', accent: '#c93b3b',
        backgroundMode: 'none', backgroundTexture: 'dots', backgroundImage: '',
        backgroundOpacity: 35, backgroundBlur: 0, language: '',
        updateCheckEnabled: true, updateSource: 'github', updateManifestURL: '',
        githubOwner: 'owner', githubRepo: 'repo',
      };
      return s;
    },
    handlers: {
      CheckUpdate: function () {
        if (window.__updateMode === 'none') {
          return JSON.stringify({ configured: false, hasUpdate: false, currentVersion: '0.0.1-headless' });
        }
        return JSON.stringify({
          configured: true, hasUpdate: true, currentVersion: '0.0.1-headless',
          latestVersion: '9.9.9', url: 'https://example.com/dl/9.9.9', notes: '修复若干问题',
        });
      },
    },
    run: async (page, { check, shot }) => {
      // 1) 启动时检查（偏好开着）→ 顶部横幅出现，链接指向 release 页
      await page.waitFor(() => {
        const el = document.getElementById('updateBanner');
        return !!el && el.hidden === false;
      }, 9000);
      const banner = await page.evaluate(() => {
        const link = document.getElementById('updateBannerLink');
        return {
          hidden: document.getElementById('updateBanner').hidden,
          text: document.getElementById('updateBannerText').textContent,
          notes: document.getElementById('updateBannerNotes').textContent,
          href: link.getAttribute('href'),
          target: link.getAttribute('target'),
          rel: link.getAttribute('rel'),
          linkHidden: link.hidden,
        };
      });
      check('启动检查：横幅出现', banner.hidden === false, banner);
      check('横幅文案带新版本号 v9.9.9', /v9\.9\.9/.test(banner.text), banner.text);
      check('横幅说明文字来自 notes', banner.notes === '修复若干问题', banner.notes);
      check('横幅「去下载」链接正确', banner.href === 'https://example.com/dl/9.9.9' && banner.linkHidden === false, banner);
      check('外链新窗口打开且带 noopener noreferrer', banner.target === '_blank' && /noopener/.test(banner.rel), banner);
      // 绝不自动装：页面地址没被改、没有触发下载/跳转
      check(
        '绝不自动跳转（仍在本地页面）',
        await page.evaluate(() => location.protocol === 'file:' && !window.__autoNavigated)
      );
      await shot('theme-update'); // 深色/更新横幅配图（本场景为纸白主题，横幅在顶部）

      // 2) 手动检查（抽屉 → 关于与更新）：仍有新版本 → 结果行 + 链接
      await page.click('#settingsOpen');
      await page.waitFor(() => document.getElementById('settingsMask').hidden === false, 4000);
      await page.click('#setNavAbout');
      await page.waitFor(() => document.getElementById('setPaneAbout').classList.contains('on'), 4000);
      const controls = await page.evaluate(() => ({
        source: document.getElementById('setUpdateSource').value,
        owner: document.getElementById('setGhOwner').value,
        repo: document.getElementById('setGhRepo').value,
        enabled: document.getElementById('setUpdateCheckEnabled').checked,
        githubVisible: document.getElementById('setGithubWrap').hidden === false,
        manifestHidden: document.getElementById('setManifestWrap').hidden === true,
        btnDisabled: document.getElementById('setUpdateCheckBtn').disabled,
      }));
      check('更新控件回填桌面偏好（GitHub / owner / repo / 启动检查开）', controls.source === 'github' && controls.owner === 'owner' && controls.repo === 'repo' && controls.enabled === true, controls);
      check('GitHub 源只显示 owner/repo 输入', controls.githubVisible && controls.manifestHidden, controls);
      check('已配置源时「检查更新」可点', controls.btnDisabled === false, controls);
      await page.click('#setUpdateCheckBtn');
      await page.waitFor(() => /9\.9\.9/.test(document.getElementById('setUpdateResult').textContent), 6000);
      const result = await page.evaluate(() => ({
        text: document.getElementById('setUpdateResult').textContent,
        html: document.getElementById('setUpdateResult').innerHTML,
        notes: document.getElementById('setUpdateNotes').textContent,
      }));
      check('手动检查：结果提示发现 v9.9.9', /发现新版本/.test(result.text) && /9\.9\.9/.test(result.text), result.text);
      check('手动检查：结果里有去下载链接', /example\.com\/dl\/9\.9\.9/.test(result.html), result.html.slice(0, 120));
      check('手动检查：notes 展示', result.notes === '修复若干问题', result.notes);
      const saves = await page.stubCalls('SaveUIPrefs');
      check('手动检查前先保存更新源偏好', saves.some((c) => String(c.args[0] || '').indexOf('"updateSource":"github"') >= 0), saves.length);

      // 3) 未配置更新源 → 「未配置更新源」提示，不报错、横幅收起
      await page.evaluate(() => { window.__updateMode = 'none'; });
      await page.click('#setUpdateCheckBtn');
      await page.waitFor(() => /未配置更新源/.test(document.getElementById('setUpdateResult').textContent), 6000);
      check('未配置：提示「未配置更新源」', /未配置更新源/.test(await page.text('#setUpdateResult')), await page.text('#setUpdateResult'));
      check('未配置：横幅收起（不误报）', await page.evaluate(() => document.getElementById('updateBanner').hidden === true));
      // 关横幅按钮存在且可点（用户能自己收起）
      check('横幅有关闭按钮', await page.evaluate(() => !!document.getElementById('updateBannerClose')));
    },
  },

  // ---------- 13. T19：安全档位预设（卡片 / 二次确认 / 自定义态 / 风险说明） ----------
  {
    name: 't19-presets',
    title: '安全档位：6 张卡片、当前高亮、风险说明表、二次确认分级、ApplySecurityPreset 参数、自定义态',
    handlers: {
      // 后端 GET /api/security/presets 的等价响应（表格与 Go 侧一致；这里只验证 UI 行为）
      GetSecurityPresets: function () {
        var st = (window.__stubState && window.__stubState.settings) || {};
        return JSON.stringify({
          presets: [
            { name: 'local-readonly', label: '本机只读（推荐）', description: 'AI 代理只能读、不能改；本机请求免令牌；局域网关闭。', risk: '只读只防改不防看。', danger: 'low', aiAccessMode: 'readonly', localAuthRequired: false, lanAccess: false, requiresConfirm: false },
            { name: 'local-write', label: '本机可写', description: 'AI 代理可读写本机 API；本机请求免令牌；局域网关闭。', risk: '代理能改数据。', danger: 'medium', aiAccessMode: 'readwrite', localAuthRequired: false, lanAccess: false, requiresConfirm: false },
            { name: 'offline', label: '离线最严', description: 'AI 代理完全禁止；本机请求也要令牌（严格模式）；局域网关闭。', risk: '代理全禁。', danger: 'high', aiAccessMode: 'off', localAuthRequired: true, lanAccess: false, requiresConfirm: true },
            { name: 'lan-readonly', label: '局域网只读共享', description: '开放局域网访问（凭令牌），AI 代理只读；本机请求也要令牌。', risk: '同网段可读。', danger: 'high', aiAccessMode: 'readonly', localAuthRequired: true, lanAccess: true, requiresConfirm: true },
            { name: 'lan-write', label: '局域网可写共享', description: '开放局域网且代理可读写；本机请求也要令牌（严格模式）。', risk: '同网段可改。', danger: 'high', aiAccessMode: 'readwrite', localAuthRequired: true, lanAccess: true, requiresConfirm: true }
          ],
          custom: { name: 'custom', label: '自定义', description: '当前组合不匹配任何预设，保留手动设置。' },
          current: 'local-readonly',
          currentLabel: '本机只读（推荐）',
          settings: { aiAccessMode: st.aiAccessMode, localAuthRequired: !!st.localAuthRequired, lanAccess: !!st.lanAccess, lanPort: st.lanPort || 0 }
        });
      },
      // 后端 POST /api/security/preset 的等价实现：更新 stub state.settings，回 restartRequired
      ApplySecurityPreset: function (body) {
        var b = JSON.parse(body || '{}');
        var table = {
          'local-readonly': ['readonly', false, false],
          'local-write': ['readwrite', false, false],
          'offline': ['off', true, false],
          'lan-readonly': ['readonly', true, true],
          'lan-write': ['readwrite', true, true]
        };
        var row = table[b.name];
        if (!row) return JSON.stringify({ error: 'invalid_param' });
        var st = window.__stubState || {};
        st.settings = st.settings || {};
        var oldLan = st.settings.lanAccess === true;
        st.settings.aiAccessMode = row[0];
        st.settings.localAuthRequired = row[1];
        st.settings.lanAccess = row[2];
        return JSON.stringify({ ok: true, name: b.name, settings: st.settings, restartRequired: oldLan !== row[2] });
      },
    },
    run: async (page, { check, shot }) => {
      // 1) 打开设置抽屉 → 访问与安全 → 6 张卡片（5 档 + 自定义显示态）
      await page.click('#settingsOpen');
      await page.waitFor(() => document.getElementById('settingsMask').hidden === false, 4000);
      await page.click('#setNavAccess');
      await page.waitFor(() => document.querySelectorAll('#presetGrid .preset-card').length === 7, 6000);
      const cards = await page.evaluate(() => ({
        n: document.querySelectorAll('#presetGrid .preset-card').length,
        order: [...document.querySelectorAll('#presetGrid .preset-card')].map((c) => c.dataset.preset),
        on: [...document.querySelectorAll('#presetGrid .preset-card.on')].map((c) => c.dataset.preset),
        tags: [...document.querySelectorAll('#presetGrid .preset-card .tag')].map((t) => t.textContent),
      }));
      check('6 张档位卡片（5 档 + 自定义）', cards.n === 6, cards);
      check(
        '卡片顺序：本机两档 / 离线 / 局域网两档 / 自定义',
        JSON.stringify(cards.order) === JSON.stringify(['local-readonly', 'local-write', 'offline', 'lan-readonly', 'lan-write', 'custom']),
        cards.order
      );
      check('当前档位「本机只读」高亮', JSON.stringify(cards.on) === JSON.stringify(['local-readonly']), cards.on);
      check('高风险档位带 3 个「需确认」标签', cards.tags.length === 3 && cards.tags.every((t) => t === '需确认'), cards.tags);
      const curText = await page.text('#presetCurrent');
      check('当前档位显示中文名', /当前档位/.test(curText) && /本机只读（推荐）/.test(curText), curText);
      await sleep(220);
      await shot('security-presets');

      // 2) 风险说明表：只读 ≠ 防外泄 / 能读就能被带走 / off 才是防看
      const risk = await page.evaluate(() => {
        const rows = [...document.querySelectorAll('#riskTableBody tr')];
        return { n: rows.length, text: rows.map((r) => r.textContent).join('\n') };
      });
      check('风险说明表 3 行', risk.n === 3, risk.n);
      check(
        '风险表写明「只读不防看 / 能读就能被带走 / off 才是防看」',
        /只读/.test(risk.text) && /不防看/.test(risk.text) && /能读就能被带走/.test(risk.text) && /off/.test(risk.text) && /防看/.test(risk.text),
        risk.text
      );

      // 3) 普通档位：一般确认（标题不标高风险）；取消 → 不发请求
      await page.evaluate(() => document.querySelector('#presetGrid .preset-card[data-preset="local-write"]').click());
      await page.waitFor(() => !document.getElementById('mask').hidden, 4000);
      const dlgLow = { title: await page.text('#dlgTitle'), body: await page.text('#dlgBody') };
      check('普通档位也有二次确认，但不标「高风险」', /切到「本机可写」档位/.test(dlgLow.title) && !/高风险/.test(dlgLow.title), dlgLow);
      await page.click('#dlgCancel');
      check(
        '取消确认后不调用 ApplySecurityPreset',
        (await page.stubCalls('ApplySecurityPreset')).length === 0,
        (await page.stubCalls('ApplySecurityPreset')).length
      );

      // 4) 高风险档位 offline：确认文案写清后果 → 确认后调用参数正确 → 卡片高亮切换
      await page.evaluate(() => document.querySelector('#presetGrid .preset-card[data-preset="offline"]').click());
      await page.waitFor(() => !document.getElementById('mask').hidden, 4000);
      const dlgHigh = { title: await page.text('#dlgTitle'), body: await page.text('#dlgBody') };
      check('高风险档位确认标题标「高风险档位」', /高风险档位/.test(dlgHigh.title), dlgHigh);
      check(
        '确认正文写清「代理完全禁止 / 本机也要令牌 / 局域网关闭」',
        /完全禁止/.test(dlgHigh.body) && /严格模式/.test(dlgHigh.body) && /局域网保持关闭/.test(dlgHigh.body),
        dlgHigh
      );
      await page.click('#dlgOk');
      await page.waitFor(() => (window.__stubCalls || []).some((c) => c.method === 'ApplySecurityPreset'), 6000);
      const calls = await page.stubCalls('ApplySecurityPreset');
      check('确认后调用 ApplySecurityPreset 一次', calls.length === 1, calls.length);
      const arg = JSON.parse(calls[0].args[0]);
      check('调用参数 name=offline + confirm=true', arg.name === 'offline' && arg.confirm === true, arg);
      await page.waitFor(() => {
        const on = document.querySelector('#presetGrid .preset-card.on');
        return !!on && on.dataset.preset === 'offline';
      }, 6000);
      check(
        '应用后高亮切到「离线最严」',
        (await page.evaluate(() => (document.querySelector('#presetGrid .preset-card.on') || {}).dataset.preset)) === 'offline'
      );
      const appliedMsg = await page.text('#presetMsg');
      check('应用成功提示已切档位', /已切到「离线最严」/.test(appliedMsg), appliedMsg);
      check('offline 打开严格模式 → 提示桌面端需重启令牌', /严格模式/.test(appliedMsg) && /重启/.test(appliedMsg), appliedMsg);
      check('局域网未变动 → 不提示「局域网开关变动」', !/局域网开关变动/.test(appliedMsg), appliedMsg);
      check('重启提示条置为可见', await page.evaluate(() => document.getElementById('setRestartHint').hidden === false));
      const stubSet = await page.stubState();
      check(
        'stub 设置已按档位落地（off / 严格 / 无局域网）',
        stubSet.settings && stubSet.settings.aiAccessMode === 'off' && stubSet.settings.localAuthRequired === true && stubSet.settings.lanAccess === false,
        stubSet.settings
      );

      // 5) 手动改单项（AI 档位）→ 选择器自动显示「自定义（原为 离线最严）」
      await page.setValue('#setAi', 'readwrite');
      await page.waitFor(() => {
        const on = document.querySelector('#presetGrid .preset-card.on');
        return !!on && on.dataset.preset === 'custom';
      }, 4000);
      check(
        '手动改单项后高亮切「自定义」',
        (await page.evaluate(() => (document.querySelector('#presetGrid .preset-card.on') || {}).dataset.preset)) === 'custom'
      );
      const customText = await page.text('#presetCurrent');
      check('自定义态注明「原为 离线最严」', /自定义/.test(customText) && /原为 离线最严/.test(customText), customText);
      const warn = await page.text('#presetMsg');
      check('手动改单项提示需要保存', /保存/.test(warn), warn);
      check('「自定义」卡片不可点击应用（点它只提示）', await page.evaluate(() => document.querySelector('#presetGrid [data-preset="custom"]').tagName === 'DIV'));
    },
  },

  // ---------- 13. T26 语言：默认跟随系统 / 切 English 全量生效 / 持久化 / 切回中文恢复 ----------
  {
    name: 't26-language',
    title: 'T26 语言切换：默认中文 → English（文案 / html.lang / 无中文残留 / 持久化）→ 切回中文且不丢状态',
    run: async (page, { check, shot }) => {
      // 1) 默认（stub 偏好 zh）→ 中文界面
      check('默认语言：html.lang = zh', (await page.evaluate(() => document.documentElement.lang)) === 'zh');
      check('默认语言：document.title = 任务仲裁', (await page.evaluate(() => document.title)) === '任务仲裁');
      check('默认语言：品牌标题中文', (await page.text('.brand')) === '任务仲裁 · task-arbiter');
      check('默认语言：徽标中文（保留 / 可用）', /保留|可用/.test(await page.text('#modeText')), await page.text('#modeText'));
      check('默认语言：设置抽屉标题中文', (await page.text('#setDrawerTitle')) === '设置');

      // 2) 打开设置 → 常规组顶部语言下拉 → 切 English
      await page.click('#settingsOpen');
      await page.waitFor(() => document.getElementById('settingsMask').hidden === false, 4000);
      const langOpts = await page.evaluate(() => {
        const s = document.getElementById('setLanguage');
        return s ? [...s.options].map((o) => ({ v: o.value, t: o.textContent })) : null;
      });
      check('语言下拉存在且三档 auto / zh / en', !!langOpts && JSON.stringify(langOpts.map((o) => o.v)) === JSON.stringify(['auto', 'zh', 'en']), langOpts);
      check('语言下拉初始值 = 持久化的 zh（stub 偏好）', (await page.evaluate(() => document.getElementById('setLanguage').value)) === 'zh');
      check('语言说明提到服务端错误详情保持原语言', /服务端错误详情保持原语言/.test(await page.text('#setLanguageCard .note')), await page.text('#setLanguageCard .note'));

      // 「跟随系统」：按 navigator.language 解析（zh* → 中文，其它非空 → English，空 → 中文兜底）
      await page.setValue('#setLanguage', 'auto');
      const navLang = await page.evaluate(() => String(navigator.language || '').toLowerCase());
      const wantAuto = !navLang ? 'zh' : navLang.indexOf('zh') === 0 ? 'zh' : 'en';
      await page.waitFor(() => document.documentElement.lang === 'zh' || document.documentElement.lang === 'en', 4000);
      check('auto：html.lang 按 navigator.language 解析（' + navLang + ' → ' + wantAuto + '）',
        (await page.evaluate(() => document.documentElement.lang)) === wantAuto);
      await page.setValue('#setLanguage', 'zh');   // 回中文，后面的断言不受系统语言影响
      await page.waitFor(() => document.documentElement.lang === 'zh', 4000);
      await page.setValue('#setLanguage', 'en');
      await page.waitFor(() => document.documentElement.lang === 'en', 4000);
      check('切 English：html.lang = en', (await page.evaluate(() => document.documentElement.lang)) === 'en');
      check('切 English：document.title = Task Arbiter', (await page.evaluate(() => document.title)) === 'Task Arbiter');
      check('切 English：品牌标题英文', (await page.text('.brand')) === 'Task Arbiter · task-arbiter');
      check('切 English：徽标英文（Reserved / Available）', /Reserved|Available/.test(await page.text('#modeText')), await page.text('#modeText'));
      const en = await page.evaluate(() => ({
        drawerTitle: document.getElementById('setDrawerTitle').textContent,
        nav: [...document.querySelectorAll('#setNav button')].map((b) => b.textContent.trim()),
        navAria: [...document.querySelectorAll('#setNav button')].map((b) => b.getAttribute('aria-label') || ''),
        general: document.querySelector('#setPaneGeneral h4').textContent,
        theme: document.querySelector('#setAppearanceCard h5').textContent,
        language: document.querySelector('#setLanguageCard h5').textContent,
        save: document.getElementById('setSave').textContent,
        close: document.getElementById('setDrawerCancel').textContent,
      }));
      check('切 English：设置抽屉标题 = Settings', en.drawerTitle === 'Settings', en.drawerTitle);
      check(
        '切 English：7 组导航全英文',
        JSON.stringify(en.nav) === JSON.stringify(['General', 'Calendar', 'Resources & admission', 'Access & security', 'Notifications', 'Data & history', 'About & updates']),
        en.nav
      );
      check('切 English：7 组 aria-label 全英文', en.navAria.length === 7 && en.navAria.every((x) => /^Settings section /.test(x)), en.navAria);
      check('切 English：常规面板标题 = General', en.general === 'General', en.general);
      check('切 English：主题卡标题 = Theme', en.theme === 'Theme', en.theme);
      check('切 English：语言卡标题 = Language', en.language === 'Language', en.language);
      check('切 English：底部按钮 Save / Close', en.save === 'Save' && en.close === 'Close', [en.save, en.close]);
      await sleep(260); // 抽屉滑入动画
      await shot('i18n-en-settings');   // → docs/screenshot-i18n-en-settings.png

      // 3) 英文模式下关键界面无中文残留（只看 UI chrome；任务名/课程名这类数据内容不算）
      const chromeZh = await page.evaluate(() => {
        const sel = '.brand, header .tools button, .card .label, .fold-title, #calViewWeek, #calViewDay, #calViewAgenda,' +
          ' #calToday, #calPrev, #calNext, #calNewBtn, #calSelectBtn, #calIcs, #foreignRefresh, #histRefresh, main h2, #footer,' +
          ' #setNav button, .set-pane h4, .set-pane h5, .set-foot button';
        const out = [];
        document.querySelectorAll(sel).forEach((el) => {
          const txt = (el.textContent || '').trim();
          if (/[\u4e00-\u9fff]/.test(txt)) out.push(txt.slice(0, 40));
        });
        return out;
      });
      check('切 English：关键界面无中文残留', chromeZh.length === 0, chromeZh);

      // 3.2) 英文覆盖：历史 / 外部占用 的表头与空态
      const enSections = await page.evaluate(() => ({
        h2s: [...document.querySelectorAll('main h2')].map((h) => h.textContent.trim()),
        foreHeaders: [...document.querySelectorAll('#foreignSection thead th')].map((th) => th.textContent.trim()),
        histHeaders: document.getElementById('histStats').closest('section')
          ? [...document.getElementById('histStats').closest('section').querySelectorAll('thead th')].map((th) => th.textContent.trim()).slice(0, 6)
          : [],
        histRefresh: document.getElementById('histRefresh').textContent,
        foreignRefresh: document.getElementById('foreignRefresh').textContent,
      }));
      check('切 English：主区两个小节标题英文', JSON.stringify(enSections.h2s) === JSON.stringify(['External process detection', 'History']), enSections.h2s);
      check('切 English：外部占用表头英文', JSON.stringify(enSections.foreHeaders) === JSON.stringify(['Process', 'Category', 'Uptime', 'Memory', 'Foreground', 'Status', 'Actions']), enSections.foreHeaders);
      check('切 English：历史表头英文', enSections.histHeaders.indexOf('Task') >= 0 && enSections.histHeaders.indexOf('Samples') >= 0 && enSections.histHeaders.indexOf('Median') >= 0, enSections.histHeaders);
      check('切 English：刷新按钮英文', enSections.histRefresh === 'Refresh' && enSections.foreignRefresh === 'Refresh', [enSections.histRefresh, enSections.foreignRefresh]);

      // 3.3) 英文覆盖：首次向导（设置 → 数据与历史 → 重新打开向导）
      await page.click('#setNavData');
      await page.click('#setReopenOnb');
      await page.waitFor(() => document.getElementById('onbMask').hidden === false, 4000);
      const onbEn = await page.evaluate(() => ({
        title: document.getElementById('onbTitle').textContent,
        lead: document.querySelector('.onb-lead').textContent,
        steps: [...document.querySelectorAll('.onb-sec h2')].map((h) => h.textContent.trim()),
        later: document.getElementById('onbLater').textContent,
        save: document.getElementById('onbSave').textContent,
      }));
      check('切 English：向导标题 = Welcome to task-arbiter', onbEn.title === 'Welcome to task-arbiter', onbEn.title);
      check('切 English：向导引导语英文', /^Runs fully locally/.test(onbEn.lead), onbEn.lead);
      check('切 English：向导 5 个步骤标题英文', onbEn.steps.length === 5 && onbEn.steps.every((x) => /^[1-5] · /.test(x)), onbEn.steps);
      check('切 English：向导按钮 Later / Save and start', onbEn.later === 'Later' && onbEn.save === 'Save and start', [onbEn.later, onbEn.save]);
      await page.click('#onbLater');
      await page.waitFor(() => document.getElementById('onbMask').hidden === true, 3000);

      // 3.4) 英文覆盖：保留段管理列表 + 块旁弹层（T28）
      await page.evaluate(() => { document.getElementById('cardReserved').open = true; });
      await page.click('#resvNewBtn');
      await page.waitFor(() => document.getElementById('resvPop').hidden === false, 3000);
      const resvEn = await page.evaluate(() => ({
        title: document.getElementById('resvPopTitle').textContent,
        fields: [...document.querySelectorAll('#resvForm .pop-field > span')].map((x) => x.textContent.trim()),
        namePlaceholder: document.getElementById('rpTitle').placeholder,
        save: document.getElementById('rpSave').textContent,
        cancel: document.getElementById('rpCancel').textContent,
        deleteBtn: document.getElementById('rpDelete').textContent,
      }));
      check('切 English：保留段弹层标题 = New reserved block', resvEn.title === 'New reserved block', resvEn.title);
      check('切 English：弹层字段英文（Name / Start / End）', JSON.stringify(resvEn.fields) === JSON.stringify(['Name', 'Start', 'End']), resvEn.fields);
      check('切 English：名称占位符英文', /^e.g./.test(resvEn.namePlaceholder), resvEn.namePlaceholder);
      check('切 English：弹层按钮 Save / Cancel / Delete', resvEn.save === 'Save' && resvEn.cancel === 'Cancel' && resvEn.deleteBtn === 'Delete', resvEn);
      await page.press('Escape');
      await page.waitFor(() => document.getElementById('resvPop').hidden === true, 3000);

      // 4) 关闭抽屉截英文主界面（日历 / 徽标 / 三张表也都要是英文）
      await page.press('Escape');
      await page.waitFor(() => document.getElementById('settingsMask').hidden === true, 3000);
      const mainEn = await page.evaluate(() => ({
        weekLabel: document.getElementById('calWeekLabel').textContent,
        fold: document.getElementById('foldLeasesTitle').textContent,
        footer: document.getElementById('footer').textContent,
        vram: document.querySelector('.card .label').textContent,
      }));
      check('切 English：日历「第 N 周」→ Week N', /^Week \d+$/.test(mainEn.weekLabel), mainEn.weekLabel);
      check('切 English：小栏目标题英文（Leases (N)）', /^Leases \(\d+\)$/.test(mainEn.fold), mainEn.fold);
      check('切 English：底部统计英文', /Updated .* leases .* pending/.test(mainEn.footer), mainEn.footer);
      check('切 English：状态卡标题英文', mainEn.vram === 'VRAM free (real)', mainEn.vram);
      await page.evaluate(() => window.scrollTo(0, 0));
      await sleep(200);
      await shot('i18n-en-main');       // → docs/screenshot-i18n-en-main.png

      // 4.2) 英文 toast：设置 → 关于与更新 → 复制数据目录（剪贴板权限无关，成功/失败提示都要是英文）
      await page.click('#settingsOpen');
      await page.waitFor(() => document.getElementById('settingsMask').hidden === false, 4000);
      await page.click('#setNavAbout');
      await sleep(200);
      await page.click('#setCopyDataDir');
      await sleep(300);
      const toastEn = await page.text('#toast');
      check('切 English：toast 提示英文', !!toastEn && !/[\u4e00-\u9fff]/.test(toastEn) && /copied|Copy failed/i.test(toastEn), toastEn);
      await page.press('Escape');
      await page.waitFor(() => document.getElementById('settingsMask').hidden === true, 3000);

      // 4.3) 英文确认框（askConfirm）：点「删除」待批准任务 → 取消，不真删
      await page.evaluate(() => document.querySelector('#pending [data-delete]').click());
      await page.waitFor(() => document.getElementById('mask').hidden === false, 3000);
      const dlgEn = await page.evaluate(() => ({
        title: document.getElementById('dlgTitle').textContent,
        body: document.getElementById('dlgBody').textContent,
        ok: document.getElementById('dlgOk').textContent,
        cancel: document.getElementById('dlgCancel').textContent,
      }));
      check('切 English：确认框标题英文（Delete …）', /^Delete /.test(dlgEn.title), dlgEn.title);
      check('切 English：确认框正文英文', /will be deleted/.test(dlgEn.body), dlgEn.body);
      check('切 English：确认框按钮英文（Delete / Cancel）', dlgEn.ok === 'Delete' && dlgEn.cancel === 'Cancel', dlgEn);
      await page.click('#dlgCancel');
      await page.waitFor(() => document.getElementById('mask').hidden === true, 3000);

      // 5) 持久化：SaveUIPrefs 收到 language=en（T18 的桌面端偏好通道）
      const saves = await page.stubCalls('SaveUIPrefs');
      const lastSave = saves.length ? JSON.parse(saves[saves.length - 1].args[0] || '{}') : null;
      check('切 English 后持久化 language=en（SaveUIPrefs）', !!lastSave && lastSave.language === 'en', lastSave && lastSave.language);
      const stubLang = await page.evaluate(() => {
        const st = window.__stubState || {};
        return st.deskPrefs ? st.deskPrefs.language : null;
      });
      check('stub 桌面端偏好里 language = en（下次启动会读到）', stubLang === 'en', stubLang);

      // 5.1) 服务端设置草稿：改两个设置项但不保存，切语言时不能被服务端回填盖掉
      await page.click('#settingsOpen');
      await page.waitFor(() => document.getElementById('settingsMask').hidden === false, 4000);
      await page.setValue('#setBefore', '25');
      await page.setValue('#setTerm', '2026-09-07');
      const draftBefore = await page.evaluate(() => ({
        before: document.getElementById('setBefore').value,
        term: document.getElementById('setTerm').value,
      }));

      // 6) 切回中文：文案恢复，且不丢页面状态（视图 / 缩放 / 主题 / 设置草稿）
      await page.setValue('#setLanguage', 'zh');
      await page.waitFor(() => document.documentElement.lang === 'zh', 4000);
      check('切回中文：html.lang = zh', (await page.evaluate(() => document.documentElement.lang)) === 'zh');
      check('切回中文：品牌标题恢复', (await page.text('.brand')) === '任务仲裁 · task-arbiter');
      check('切回中文：设置抽屉标题恢复', (await page.text('#setDrawerTitle')) === '设置');
      const keep = await page.evaluate(() => ({
        weekOn: document.getElementById('calViewWeek').classList.contains('on'),
        scale: document.getElementById('setScale') ? document.getElementById('setScale').value : '',
        themeOn: document.querySelector('#themeGrid .theme-card.on') ? document.querySelector('#themeGrid .theme-card.on').dataset.theme : '',
        activeNav: document.querySelector('#setNav button.on') ? document.querySelector('#setNav button.on').dataset.setgroup : '',
      }));
      const draftAfter = await page.evaluate(() => ({
        before: document.getElementById('setBefore').value,
        term: document.getElementById('setTerm').value,
      }));
      check(
        '切语言不丢页面状态（周视图 / 缩放草稿 / 主题选中）',
        keep.weekOn === true && keep.scale === '1' && keep.themeOn === 'paper',
        keep
      );
      check('切语言不丢服务端设置草稿（前缓冲 / 周期开始日）', draftBefore.before === '25' && draftBefore.term === '2026-09-07' && JSON.stringify(draftAfter) === JSON.stringify(draftBefore), { draftBefore, draftAfter });

      check('页面 0 未捕获异常 / console error', page.errors.length === 0, page.errors.slice(0, 3));
    },
  },
  // ---------- T20 任务优先级（机器打分 + 人工钉住）----------
  {
    name: 't20-priority',
    title: '任务优先级：档位徽标 / 钉住下拉 / 评分依据展开',
    state: () => {
      const s = baseState();
      const nowIso = String(s.now || '');
      // 四个任务覆盖四个档位；pending 放三条（P-1 钉住 / P0 自动 / P3 自动），
      // leases 关联另外两条 —— 验证租约表格也能显示徽标。
      const tasks = [
        {
          id: 'task-pin', title: '手动钉住的任务', kind: 'signin', priority: 'P-1',
          priorityScore: 80, priorityTier: 'P-1', prioritySource: 'explicit',
          priorityReasons: ['签到类 +50', '手动任务 +30'], resources: { cpu: 1 },
          durationMin: 5, status: 'pending', createdAt: nowIso,
        },
        {
          id: 'task-auto0', title: '高分自动任务', kind: 'file', priority: '',
          priorityScore: 85, priorityTier: 'P0', prioritySource: 'auto',
          priorityReasons: ['签到窗口剩余 10 分钟 +25', '等待 60 分钟 +30'], resources: { gpu: 1 },
          durationMin: 12, status: 'pending', createdAt: nowIso,
        },
        {
          id: 'task-auto1', title: '中档自动任务', kind: 'file', priority: '',
          priorityScore: 55, priorityTier: 'P1', prioritySource: 'auto',
          priorityReasons: ['预批准 +5', '等待 20 分钟 +10'], resources: { gpu: 1 },
          durationMin: 30, status: 'approved', createdAt: nowIso,
        },
        {
          id: 'task-auto2', title: '低分自动任务', kind: 'file', priority: '',
          priorityScore: 5, priorityTier: 'P3', prioritySource: 'auto',
          priorityReasons: ['长任务（90 分钟）-10'], resources: { cpu: 2 },
          durationMin: 90, status: 'pending', createdAt: nowIso,
        },
      ];
      s.tasks = tasks;
      s.tasksByPriority = ['task-pin', 'task-auto0', 'task-auto1', 'task-auto2'];
      s.pending = [tasks[3], tasks[1], tasks[0]]; // 故意打乱：界面应按 tasksByPriority 排（P3 / P0 / P-1）
      s.leases = [
        { id: 'lease-a0', taskId: 'task-auto0', title: '高分自动任务', resources: { gpu: 1 }, expiresAt: nowIso, expired: false },
        { id: 'lease-a1', taskId: 'task-auto1', title: '中档自动任务', resources: { gpu: 1 }, expiresAt: nowIso, expired: false },
        { id: 'lease-old', taskId: 'task-gone', title: '已删除任务', resources: { cpu: 1 }, expiresAt: nowIso, expired: true },
      ];
      return s;
    },
    run: async (page, { check }) => {
      // 1) 表头有「优先级」列（zh 默认）
      const head = await page.evaluate(() => ({
        pending: document.querySelector('#foldPendingBody thead').textContent,
        leases: document.querySelector('#foldLeasesBody thead').textContent,
      }));
      check('待批准表头有优先级列', head.pending.indexOf('优先级') >= 0, head.pending);
      check('租约表头有优先级列', head.leases.indexOf('优先级') >= 0, head.leases);

      // 2) 待批准行按 tasksByPriority 排序：P-1 钉住 → P0 → P3（只看徽标，不看下拉选项文本）
      const order = await page.evaluate(() => ({
        titles: Array.from(document.querySelectorAll('#pending tr td:first-child')).map((td) => td.textContent.trim()),
        badges: Array.from(document.querySelectorAll('#pending .prio-badge')).map((b) => b.textContent),
      }));
      check('待批准按优先级排序：P-1 → P0 → P3', JSON.stringify(order.badges) === JSON.stringify(['P-1', 'P0', 'P3']), order);
      check('待批准行顺序跟着 tasksByPriority', JSON.stringify(order.titles) === JSON.stringify(['手动钉住的任务', '高分自动任务', '低分自动任务']), order.titles);

      // 3) 徽标 class / 文案 / 主题色（档位色确实来自 CSS token，不是同一套灰）
      const badge = await page.evaluate(() => {
        const first = document.querySelector('#pending .prio-badge');
        const third = document.querySelectorAll('#pending .prio-badge')[2];
        return {
          cls: first.className,
          text: first.textContent,
          bg1: getComputedStyle(first).backgroundColor,
          bg3: third ? getComputedStyle(third).backgroundColor : '',
          pin: document.querySelector('#pending .prio-pin') ? document.querySelector('#pending .prio-pin').textContent : '',
          title: first.getAttribute('title') || '',
        };
      });
      check('P-1 徽标 class', /prio-p-1/.test(badge.cls), badge.cls);
      check('P-1 徽标文案', badge.text === 'P-1', badge.text);
      check('钉住标记显示「钉住」', badge.pin.indexOf('钉住') >= 0, badge.pin);
      check('徽标 title 含档位与来源', badge.title.indexOf('P-1') >= 0 && badge.title.indexOf('人工钉住') >= 0, badge.title);
      check('档位配色来自主题 token（P-1 与 P3 背景不同）', !!badge.bg1 && !!badge.bg3 && badge.bg1 !== badge.bg3, { bg1: badge.bg1, bg3: badge.bg3 });

      // 4) 钉住下拉当前值 = P-1；未钉住的是空串（自动）
      const sels = await page.evaluate(() =>
        Array.from(document.querySelectorAll('#pending select[data-priority]')).map((s) => ({ id: s.dataset.priority, value: s.value, opts: Array.from(s.options).map((o) => o.textContent) })));
      check('钉住任务下拉值为 P-1', sels[0] && sels[0].value === 'P-1', sels[0]);
      check('自动任务下拉值为空（自动）', sels[1] && sels[1].value === '', sels[1]);
      check('下拉含自动 / P-1 / P0 / P3', sels[0] && ['自动', 'P-1（仅人工）', 'P0', 'P1', 'P2', 'P3'].every((x) => sels[0].opts.indexOf(x) >= 0), sels[0] && sels[0].opts);
      check('P-1 选项标注「仅人工」', sels[0] && sels[0].opts.filter((x) => x.indexOf('仅人工') >= 0).length === 1, sels[0] && sels[0].opts);

      // 5) 点徽标展开评分依据（含明细与评分）
      const before = await page.evaluate(() => document.querySelector('#pending .prio-reasons').hidden);
      check('评分依据默认收起', before === true, before);
      await page.evaluate(() => document.querySelector('#pending [data-prio-toggle]').click());
      const opened = await page.evaluate(() => {
        const box = document.querySelector('#pending .prio-reasons');
        return { hidden: box.hidden, text: box.textContent, expanded: document.querySelector('#pending [data-prio-toggle]').getAttribute('aria-expanded') };
      });
      check('点徽标展开评分依据', opened.hidden === false && opened.expanded === 'true', opened);
      check('展开后有评分与明细文案', opened.text.indexOf('评分 80') >= 0 && opened.text.indexOf('签到类 +50') >= 0, opened.text);
      await page.evaluate(() => document.querySelector('#pending [data-prio-toggle]').click());
      check('再点一次收起', await page.evaluate(() => document.querySelector('#pending .prio-reasons').hidden) === true);

      // 6) 改下拉 → App.SetTaskPriority(id, pinned)：钉住 P0
      await page.evaluate(() => {
        const sel = document.querySelector('#pending select[data-priority="task-auto2"]');
        sel.value = 'P0';
        sel.dispatchEvent(new Event('change', { bubbles: true }));
      });
      await sleep(200);
      let calls = await page.stubCalls('SetTaskPriority');
      check('改下拉调用 SetTaskPriority(task-auto2, P0)',
        calls.length >= 1 && calls[calls.length - 1].args[0] === 'task-auto2' && calls[calls.length - 1].args[1] === 'P0',
        calls);

      // 7) 清除钉住 → 空串
      await page.clearStubCalls();
      await page.evaluate(() => {
        const sel = document.querySelector('#pending select[data-priority="task-pin"]');
        sel.value = '';
        sel.dispatchEvent(new Event('change', { bubbles: true }));
      });
      await sleep(200);
      calls = await page.stubCalls('SetTaskPriority');
      check('清除钉住调用 SetTaskPriority(task-pin, "")',
        calls.length >= 1 && calls[calls.length - 1].args[0] === 'task-pin' && calls[calls.length - 1].args[1] === '',
        calls);

      // 8) 租约行也显示徽标（P0 / P1），找不到任务的租约行留空
      const leasePrio = await page.evaluate(() =>
        Array.from(document.querySelectorAll('#leases tr')).map((tr) => {
          const b = tr.querySelector('.prio-badge');
          return { text: b ? b.textContent : '', cls: b ? b.className : '' };
        }));
      check('租约行显示 P0 徽标', leasePrio[0] && leasePrio[0].text === 'P0' && /prio-p0/.test(leasePrio[0].cls), leasePrio);
      check('租约行显示 P1 徽标', leasePrio[1] && leasePrio[1].text === 'P1' && /prio-p1/.test(leasePrio[1].cls), leasePrio);
      check('找不到任务的租约行不伪造档位', leasePrio[2] && leasePrio[2].text === '', leasePrio[2]);

      // 9) 数据只在 /api/state 加字段：原有「任务/资源/到期」列仍在
      check('租约表仍是 6 列（加优先级列后）', await page.evaluate(() => document.querySelectorAll('#foldLeasesBody thead th').length) === 6);
      check('待批准表仍是 5 列（加优先级列后）', await page.evaluate(() => document.querySelectorAll('#foldPendingBody thead th').length) === 5);

      check('页面 0 未捕获异常 / console error', page.errors.length === 0, page.errors.slice(0, 3));
    },
  },

  // ---------- 16. T32 备份与恢复 ----------
  {
    name: 't32-backup',
    title: '备份列表渲染、立即备份、恢复双重确认（取消不发请求）、导出、保存带备份字段',
    run: async (page, { check }) => {
      // 打开设置抽屉 → 数据与历史：备份列表应自动拉取并渲染。
      await page.click('#settingsOpen');
      await page.waitFor(() => {
        const mask = document.getElementById('settingsMask');
        return !!mask && !mask.hidden;
      }, 3000);
      await page.click('#setNavData');
      await page.waitFor(() => (window.__stubCalls || []).some((c) => c.method === 'ListBackups'), 6000);

      check('备份列表渲染 2 行', (await page.count('#setBackupRows tr')) === 2, await page.count('#setBackupRows tr'));
      const listText = await page.text('#setBackupRows');
      check('列表显示备份文件名', /arbiter-20261202-004500\.db/.test(listText), listText);
      check('列表显示大小（20.0 KB）', /20\.0 KB/.test(listText), listText);
      check('列表显示时间（到分）', /2026-12-02 00:45/.test(listText), listText);
      check('每行有危险样式的恢复按钮', (await page.count('#setBackupRows button.danger[data-backup-restore]')) === 2);
      check('保留策略文案按份数显示', /最多保留最近 7 份/.test(await page.text('#setBackupPolicy')), await page.text('#setBackupPolicy'));

      // 立即备份 → BackupNow + 成功提示（文件与大小）+ 列表刷新
      await page.clearStubCalls();
      await page.click('#setBackupNow');
      await page.waitFor(() => (window.__stubCalls || []).some((c) => c.method === 'BackupNow'), 6000);
      check('点「立即备份」调 BackupNow', (await page.stubCalls('BackupNow')).length === 1);
      const createdMsg = await page.text('#setBackupMsg');
      check('备份成功提示含文件名', createdMsg.indexOf('arbiter-20261202-004500.db') >= 0, createdMsg);
      check('备份成功提示含大小', /20\.0 KB/.test(createdMsg), createdMsg);
      await page.waitFor(() => (window.__stubCalls || []).some((c) => c.method === 'ListBackups'), 4000);
      check('备份后刷新列表', (await page.stubCalls('ListBackups')).length >= 1);

      // 恢复：第一次确认取消 → 一个请求都不发
      await page.clearStubCalls();
      await page.click('#setBackupRows button[data-backup-restore]');
      await page.waitFor(() => !document.getElementById('mask').hidden, 3000);
      const firstBody = await page.text('#dlgBody');
      check('第一次确认说明会覆盖数据并先自动备份', /覆盖当前数据/.test(firstBody) && /pre-restore/.test(firstBody), firstBody);
      await page.click('#dlgCancel');
      await sleep(250);
      check('第一次确认取消 → 不发 RestoreBackup', (await page.stubCalls('RestoreBackup')).length === 0);

      // 恢复：两次都确认 → 调 RestoreBackup(name)
      await page.click('#setBackupRows button[data-backup-restore]');
      await page.waitFor(() => !document.getElementById('mask').hidden, 3000);
      await page.click('#dlgOk');
      await page.waitFor(() => !document.getElementById('mask').hidden, 3000);
      const secondTitle = await page.text('#dlgTitle');
      check('第二次确认弹窗出现（再次确认）', /再次确认|确认恢复/.test(await page.text('#dlgBody')) || /确认/.test(secondTitle), { title: secondTitle });
      await page.click('#dlgOk');
      await page.waitFor(() => (window.__stubCalls || []).some((c) => c.method === 'RestoreBackup'), 6000);
      const restoreCalls = await page.stubCalls('RestoreBackup');
      check('恢复只调用一次', restoreCalls.length === 1, restoreCalls.length);
      check('恢复传的是备份文件名', restoreCalls[0] && restoreCalls[0].args[0] === 'arbiter-20261202-004500.db', restoreCalls[0] && restoreCalls[0].args);
      const restoredMsg = await page.text('#setBackupMsg');
      check('恢复成功提示含恢复前自动备份名', /pre-restore-20261202-005000\.db/.test(restoredMsg), restoredMsg);

      // 导出全量数据 → ExportData + 路径提示
      await page.clearStubCalls();
      await page.click('#setExportBtn');
      await page.waitFor(() => (window.__stubCalls || []).some((c) => c.method === 'ExportData'), 6000);
      check('点「导出全量数据」调 ExportData', (await page.stubCalls('ExportData')).length === 1);
      check('导出成功提示含保存路径', /arbiter-export-20261202-005000\.zip/.test(await page.text('#setBackupMsg')), await page.text('#setBackupMsg'));

      // 保存设置：备份策略随整份设置提交
      await page.setValue('#setBackupRetention', '3');
      await page.setValue('#setBackupInterval', '12');
      await page.clearStubCalls();
      await page.click('#setSave');
      await page.waitFor(() => (window.__stubCalls || []).some((c) => c.method === 'SaveSettings'), 6000);
      const saveBody = parseCall((await page.stubCalls('SaveSettings'))[0]) || {};
      check('SaveSettings.backupRetention = 3', saveBody.backupRetention === 3, saveBody.backupRetention);
      check('SaveSettings.backupIntervalHours = 12', saveBody.backupIntervalHours === 12, saveBody.backupIntervalHours);

      // 越界输入：前端拦下，不发保存请求
      await page.setValue('#setBackupRetention', '999');
      await page.clearStubCalls();
      await page.click('#setSave');
      await sleep(300);
      check('保留份数越界时不提交设置', (await page.stubCalls('SaveSettings')).length === 0);

      check('页面 0 未捕获异常 / console error', page.errors.length === 0, page.errors.slice(0, 3));
    },
  },

  // ---------- 17. T33 审计日志 ----------
  {
    name: 't33-audit',
    title: '审计日志：tab 切换、表格渲染（类型/操作者/详情本地化）、分页参数、类型/操作者/时间过滤、关键字前端过滤、空态',
    state: () => {
      const s = baseState();
      const today = fmtDay(new Date());
      // 120 条审计事件（3 页 × 50）：新的在前；i 偶数为 desktop / 奇数为 api。
      // 7 种常见 kind 轮转，详情是真实形状的 JSON（批准类 detail）。
      const kinds = ['settings_updated', 'task_approved', 'task_deleted', 'task_priority_pinned',
        'security_preset_applied', 'backup_created', 'backup_restored'];
      const events = [];
      for (let i = 0; i < 120; i++) {
        events.push({
          id: 10000 - i,
          kind: kinds[i % kinds.length],
          actor: i % 2 === 0 ? 'desktop' : 'api',
          detail: JSON.stringify({ id: 'task-' + i, title: '任务 ' + i, from: 'pending', to: 'approved' }),
          at: today + 'T12:' + pad2(i % 60) + ':00',
        });
      }
      s.auditEvents = events;
      return s;
    },
    run: async (page, { check, state }) => {
      const events = state.auditEvents || [];
      const byKind = (prefix) => events.filter((e) => e.kind.indexOf(prefix) === 0).length;

      // 1) 默认停在「使用统计」tab（原有内容不受影响）
      check('默认显示使用统计 tab', await page.evaluate(() =>
        document.getElementById('histPanelStats').hidden === false &&
        document.getElementById('histPanelAudit').hidden === true &&
        document.getElementById('histTabStats').classList.contains('on')));

      // 2) 切到审计日志：发 GetAuditLog(50, 0, "", "", "")，渲染 50 行
      await page.clearStubCalls();
      await page.click('#histTabAudit');
      const firstCall = await waitAuditCall(page, (args) => JSON.stringify(args) === JSON.stringify([50, 0, '', '', '']));
      check('切到审计 tab：面板切换 + 按钮选中', await page.evaluate(() =>
        document.getElementById('histTabAudit').classList.contains('on') &&
        document.getElementById('histTabStats').classList.contains('on') === false &&
        document.getElementById('histPanelAudit').hidden === false &&
        document.getElementById('histPanelStats').hidden === true));
      check('首次查询参数 limit=50 / offset=0 / 空过滤', !!firstCall, firstCall && firstCall.args);
      check('审计表格渲染 50 行', (await page.count('#auditRows tr')) === 50, await page.count('#auditRows tr'));

      // 3) 首行内容：时间格式化 / 类型本地化 / 操作者本地化 / detail JSON 拍平
      const row1 = await page.evaluate(() => {
        const tds = document.querySelectorAll('#auditRows tr:first-child td');
        return {
          time: tds[0].textContent.trim(),
          kind: tds[1].textContent.trim(),
          actor: tds[2].textContent.trim(),
          detail: tds[3].textContent.trim(),
        };
      });
      check('首行时间格式 YYYY-MM-DD HH:MM', /^\d{4}-\d{2}-\d{2} \d{2}:\d{2}$/.test(row1.time), row1.time);
      check('类型本地化：settings_updated → 设置（含分类徽标）', row1.kind.indexOf('设置') >= 0 && await page.evaluate(() => !!document.querySelector('#auditRows tr:first-child .audit-badge.cat-settings')), row1.kind);
      check('操作者本地化：desktop → 桌面端', row1.actor === '桌面端', row1.actor);
      check('详情 JSON 拍平（id=task-0 · pending→approved）',
        row1.detail.indexOf('id=task-0') >= 0 && row1.detail.indexOf('pending→approved') >= 0, row1.detail);
      check('总数文案「共 120 条」', (await page.text('#auditStatus')).indexOf('共 120 条') >= 0, await page.text('#auditStatus'));
      check('页码「第 1 / 3 页」', (await page.text('#auditPageInfo')) === '第 1 / 3 页', await page.text('#auditPageInfo'));
      check('第 1 页上一页禁用 / 下一页可用', await page.evaluate(() =>
        document.getElementById('auditPrev').disabled === true && document.getElementById('auditNext').disabled === false));

      // 4) 翻页：下一页 → offset=50；第 2 页首行 = i=50（task-50）
      await page.clearStubCalls();
      await page.click('#auditNext');
      await page.waitFor(() => (window.__stubCalls || []).some((c) => c.method === 'GetAuditLog'), 6000);
      const nextCall = await waitAuditCall(page, (args) => args[0] === 50 && args[1] === 50);
      check('翻页参数 limit=50 / offset=50', !!nextCall, nextCall && nextCall.args);
      await page.waitFor(() => /第 2 \/ 3 页/.test(document.getElementById('auditPageInfo').textContent), 4000);
      check('页码更新为第 2 / 3 页', (await page.text('#auditPageInfo')) === '第 2 / 3 页', await page.text('#auditPageInfo'));
      check('第 2 页首行是 task-50', (await page.text('#auditRows tr:first-child')).indexOf('task-50') >= 0, await page.text('#auditRows tr:first-child'));
      check('第 2 页上一页可用 / 下一页可用', await page.evaluate(() =>
        document.getElementById('auditPrev').disabled === false && document.getElementById('auditNext').disabled === false));

      // 5) 关键字过滤是前端行为：不发请求，只过滤当前页
      await page.clearStubCalls();
      await page.setValue('#auditSearch', 'task-77');
      await sleep(150);
      check('关键字过滤不发请求', (await page.stubCalls('GetAuditLog')).length === 0);
      check('关键字过滤只剩 task-77 一行', (await page.count('#auditRows tr')) === 1, await page.count('#auditRows tr'));
      check('关键字命中行显示详情', /task-77/.test(await page.text('#auditRows')), await page.text('#auditRows'));

      // 6) 清空关键字 → 操作者过滤（传参给服务端）：page 回第 1 页，total=60
      await page.setValue('#auditSearch', '');
      await page.clearStubCalls();
      await page.setValue('#auditActor', 'api');
      await page.waitFor(() => (window.__stubCalls || []).some((c) => c.method === 'GetAuditLog'), 6000);
      const actorCall = await waitAuditCall(page, (args) => args[3] === 'api' && args[1] === 0);
      check('操作者过滤传参 actor=api', !!actorCall, actorCall && actorCall.args);
      check('操作者过滤回到第 1 页（offset=0）', !!actorCall && actorCall.args[1] === 0, actorCall && actorCall.args);
      await page.waitFor(() => /共 60 条/.test(document.getElementById('auditStatus').textContent), 4000);
      check('api 过滤后 total=60 / 2 页',
        (await page.text('#auditStatus')).indexOf('共 60 条') >= 0 && (await page.text('#auditPageInfo')) === '第 1 / 2 页',
        [await page.text('#auditStatus'), await page.text('#auditPageInfo')]);

      // 7) 类型过滤（传参 kind）；先清掉操作者
      await page.clearStubCalls();
      await page.setValue('#auditActor', '');
      await page.waitFor(() => (window.__stubCalls || []).some((c) => c.method === 'GetAuditLog'), 6000);
      await page.clearStubCalls();
      await page.setValue('#auditKind', 'backup*');
      await page.waitFor(() => (window.__stubCalls || []).some((c) => c.method === 'GetAuditLog'), 6000);
      const kindCall = await waitAuditCall(page, (args) => args[2] === 'backup*');
      check('类型过滤传参 kind=backup*', !!kindCall, kindCall && kindCall.args);
      const wantBackup = byKind('backup');
      // 注意：page.waitFor 的函数是序列化到页面里执行的，不能引用 Node 侧变量，
      // 所以先等「共 N 条」这种通用形状，再用 wantBackup 精确断言。
      await page.waitFor(() => /共 \d+ 条/.test(document.getElementById('auditStatus').textContent), 4000);
      check('备份过滤后 total=' + wantBackup, (await page.text('#auditStatus')).indexOf('共 ' + wantBackup + ' 条') >= 0, await page.text('#auditStatus'));
      const backupKinds = await page.evaluate(() =>
        Array.from(document.querySelectorAll('#auditRows tr td:nth-child(2)')).map((td) => td.textContent.trim()));
      check('备份过滤后每行都是 备份/恢复（含分类徽标）',
        backupKinds.length > 0 && backupKinds.every((x) => x.indexOf('备份') >= 0 || x.indexOf('恢复') >= 0), backupKinds.slice(0, 5));

      // 7.5) 分类 chips：任务/安全/全部；与细类型下拉互斥
      await page.clearStubCalls();
      await page.click('[data-audit-cat="task"]');
      await page.waitFor(() => (window.__stubCalls || []).some((c) => c.method === 'GetAuditLog'), 6000);
      const taskCall = await waitAuditCall(page, (args) => args[2] === 'task*,lease_expired');
      check('分类「任务」传多模式 kind', !!taskCall, taskCall && taskCall.args);
      check('分类 chip 高亮且类型下拉被清空', await page.evaluate(() =>
        document.querySelector('[data-audit-cat="task"]').classList.contains('on') &&
        document.querySelector('[data-audit-cat="all"]').classList.contains('on') === false &&
        document.getElementById('auditKind').value === ''));
      const wantTask = byKind('task');
      await page.waitFor(() => /共 \d+ 条/.test(document.getElementById('auditStatus').textContent), 4000);
      check('任务分类 total=' + wantTask, (await page.text('#auditStatus')).indexOf('共 ' + wantTask + ' 条') >= 0, await page.text('#auditStatus'));
      check('任务分类每行都有「任务」徽标', await page.evaluate(() =>
        Array.from(document.querySelectorAll('#auditRows .audit-badge')).every((b) => b.textContent.trim() === '任务')));

      await page.clearStubCalls();
      await page.click('[data-audit-cat="security"]');
      await page.waitFor(() => (window.__stubCalls || []).some((c) => c.method === 'GetAuditLog'), 6000);
      const secCall = await waitAuditCall(page, (args) => args[2] === 'security_preset_applied,lan_token_rotated,force_kill_guard_first_enabled');
      check('分类「安全」传多模式 kind', !!secCall, secCall && secCall.args);
      check('安全分类每行都有「安全」徽标', await page.evaluate(() =>
        Array.from(document.querySelectorAll('#auditRows .audit-badge')).every((b) => b.textContent.trim() === '安全')));

      await page.clearStubCalls();
      await page.click('[data-audit-cat="all"]');
      await page.waitFor(() => (window.__stubCalls || []).some((c) => c.method === 'GetAuditLog'), 6000);
      const allCall = await waitAuditCall(page, (args) => args[2] === '');
      check('分类「全部」清空 kind 过滤', !!allCall, allCall && allCall.args);
      await page.waitFor(() => /共 120 条/.test(document.getElementById('auditStatus').textContent), 4000);
      check('全部恢复 total=120', (await page.text('#auditStatus')).indexOf('共 120 条') >= 0, await page.text('#auditStatus'));

      await page.clearStubCalls();
      await page.setValue('#auditKind', 'backup*');
      await page.waitFor(() => (window.__stubCalls || []).some((c) => c.method === 'GetAuditLog'), 6000);
      check('选细类型时分类回到「全部」', await page.evaluate(() =>
        document.querySelector('[data-audit-cat="all"]').classList.contains('on') &&
        document.querySelector('[data-audit-cat="task"]').classList.contains('on') === false));

      // 8) 空态：export* 没有事件 → 空文案 + 页码 1/1 + 翻页都禁用
      await page.clearStubCalls();
      await page.setValue('#auditKind', 'export*');
      await waitAuditCall(page, (args) => args[2] === 'export*');
      await page.waitFor(() => /还没有审计事件/.test(document.getElementById('auditRows').textContent), 4000);
      check('空态显示「还没有审计事件」', /还没有审计事件/.test(await page.text('#auditRows')), await page.text('#auditRows'));
      check('空态页码 1 / 1 且翻页禁用', await page.evaluate(() =>
        document.getElementById('auditPageInfo').textContent.trim() === '第 1 / 1 页' &&
        document.getElementById('auditPrev').disabled && document.getElementById('auditNext').disabled));

      // 9) 时间范围「今天」→ 传 since（RFC3339）；fixture 都是今天 → total 回到 120
      await page.setValue('#auditKind', '');
      await waitAuditCall(page, (args) => args[2] === '');
      await page.clearStubCalls();
      await page.setValue('#auditRange', 'today');
      const rangeCall = await waitAuditCall(page, (args) => typeof args[4] === 'string' && args[4].length > 10);
      check('时间范围「今天」传 since（RFC3339）', !!rangeCall, rangeCall && rangeCall.args[4]);
      await page.waitFor(() => /共 120 条/.test(document.getElementById('auditStatus').textContent), 4000);
      check('今天过滤后 total=120', (await page.text('#auditStatus')).indexOf('共 120 条') >= 0, await page.text('#auditStatus'));

      check('页面 0 未捕获异常 / console error', page.errors.length === 0, page.errors.slice(0, 3));
    },
  },

  // ---------- 18. T34 资源趋势 ----------
  {
    name: 't34-metrics',
    title: '资源趋势：三色 SVG 折线（24h）/ 切 7d 传参 range=7d&bucket=15m / 无 GPU 提示 / 空数据三态',
    handlers: {
      // 按 range 现造点：24h/5m 12 点、7d/15m 12 点；STATE 上的开关控制「无 GPU / 空数据」。
      GetMetricsHistory: function (range, bucket) {
        var now = new Date('2026-12-02T10:00:00+08:00').getTime();
        var empty = STATE.__metricsEmpty === true;
        var noGpu = STATE.__metricsNoGpu === true;
        var isWeek = range === '7d';
        var points = [];
        if (!empty) {
          var span = isWeek ? 7 * 24 * 60 * 60 * 1000 : 24 * 60 * 60 * 1000;
          var n = 12;
          for (var i = n - 1; i >= 0; i--) {
            var t = now - (i * span) / n;
            points.push({
              t: new Date(t).toISOString(),
              cpu: 10 + i * 3,
              cpuMax: 12 + i * 3,
              ramPct: 40 + (i % 5) * 4,
              ramMax: 44 + (i % 5) * 4,
              ramUsedMB: 6000 + i * 100,
              commitUsedMB: 12000 + i * 100,
              commitLimitMB: 40000,
              pagefilePct: 6 + (i % 3),
              diskReadKBps: 1024 + i * 2048,
              diskWriteKBps: 512 + i * 1024,
              netRxKBps: 100 + i * 50,
              netTxKBps: 20 + i * 10,
              vramPct: noGpu ? null : 25 + (i % 4) * 5,
              vramMax: noGpu ? null : 28 + (i % 4) * 5,
              vramUsedMB: noGpu ? null : 4000 + i * 100,
              gpuUtil: noGpu ? null : 5 + (i % 6) * 10,
              gpuMax: noGpu ? null : 8 + (i % 6) * 10,
              gpus: noGpu ? [] : [{
                name: 'RTX 5090 Laptop GPU', utilPct: 5 + (i % 6) * 10,
                vramUsedMB: 4000 + i * 100, vramTotalMB: 24463, vramPct: 16 + i,
                tempC: 50 + i, powerW: 30 + i, clockMHz: 1800 + i * 10,
              }],
              volumes: [
                { name: 'C:', freeGB: 100 + i, totalGB: 500, freePct: 20 + i * 0.5 },
                { name: 'E:', freeGB: 2000 + i * 10, totalGB: 4000, freePct: 50 + i * 0.2 },
              ],
              samples: isWeek ? 15 : 5,
            });
          }
        }
        return JSON.stringify({
          ok: true,
          range: range || '24h',
          bucket: bucket || '5m',
          from: new Date(now - (isWeek ? 7 * 86400000 : 86400000)).toISOString(),
          to: new Date(now).toISOString(),
          points: points,
        });
      },
    },
    run: async (page, { check, shot }) => {
      await page.evaluate(() => { if (window.__applyMainTab) window.__applyMainTab('overview', false); });
    // 1) 默认 24h：按默认勾选（CPU/内存/显存）画 3 条线 + hover 竖线
      await page.waitFor(() => {
        const svg = document.querySelector('#trendChart svg');
        if (!svg) return false;
        return svg.querySelectorAll('path').length >= 3;
      }, 6000);
      const shape = await page.evaluate(() => {
        const svg = document.querySelector('#trendChart svg');
        const paths = Array.from(svg.querySelectorAll('path'));
        return {
          lines: paths.filter((p) => p.getAttribute('fill') === 'none').map((p) => (p.getAttribute('d') || '').length),
          guide: !!document.getElementById('trendGuide'),
          meta: document.getElementById('trendMeta').textContent,
          active: document.querySelector('#trendTabs .trend-tab.active').getAttribute('data-range'),
          legend: document.getElementById('trendLegend').textContent,
          aria: svg.getAttribute('aria-label'),
          btnText: document.getElementById('trendSeriesBtn').textContent,
        };
      });
      check('24h 默认：3 条折线 d 非空', shape.lines.length === 3 && shape.lines.every((n) => n > 20), shape);
      check('y 轴 0/50/100% 刻度', await page.evaluate(() => {
        const txt = document.querySelector('#trendChart svg').textContent;
        return txt.indexOf('0%') >= 0 && txt.indexOf('50%') >= 0 && txt.indexOf('100%') >= 0;
      }));
      check('右上显示每桶间隔与样本数（5 分钟 / 60 个样本）', /5 分钟/.test(shape.meta) && /60/.test(shape.meta), shape.meta);
      check('默认 tab=24h、图例含 CPU/内存/显存、hover 竖线存在', shape.active === '24h' && /CPU/.test(shape.legend) && /内存/.test(shape.legend) && /显存/.test(shape.legend) && shape.guide === true, shape);
      check('SVG 有本地化 aria-label', /资源趋势图/.test(shape.aria || ''), shape.aria);
      check('指标按钮显示当前选中数', /\(3\)/.test(shape.btnText), shape.btnText);

      // hover：图中央派发 mousemove → 竖线出现 + tooltip 有数值；mouseleave 收起
      await page.evaluate(() => {
        const svg = document.querySelector('#trendChart svg');
        const r = svg.getBoundingClientRect();
        svg.dispatchEvent(new MouseEvent('mousemove', {
          bubbles: true,
          clientX: r.left + r.width / 2,
          clientY: r.top + r.height / 2,
        }));
      });
      const tip = await page.evaluate(() => {
        const el = document.getElementById('trendTip');
        return {
          hidden: el.hidden,
          text: el.textContent,
          guide: document.getElementById('trendGuide').style.opacity,
        };
      });
      check('hover 显示竖线 + tooltip 数值', tip.hidden === false && /%/.test(tip.text) && tip.guide === '1', tip);
      await page.evaluate(() => {
        document.getElementById('trendChart').dispatchEvent(new MouseEvent('mouseleave', { bubbles: true }));
      });
      check('mouseleave 收起 tooltip', await page.evaluate(() =>
        document.getElementById('trendTip').hidden === true));
      await shot('metrics-24h');

      // 1.5) 指标勾选面板：含 GPU 每卡/磁盘/网络/卷；勾选即时增删线并持久化
      await page.click('#trendSeriesBtn');
      const panel = await page.evaluate(() => {
        const el = document.getElementById('trendSeriesPanel');
        const ids = Array.from(document.querySelectorAll('#trendSeriesGroups input[data-series]')).map((x) => x.getAttribute('data-series'));
        return { hidden: el.hidden, ids: ids, groups: document.querySelectorAll('#trendSeriesGroups .tsp-group').length };
      });
      check('指标面板可打开且分组齐全', panel.hidden === false && panel.groups >= 4, panel);
      check('面板含 GPU 每卡温度/功耗/频率与磁盘/网络/卷指标', ['gpu0.util', 'gpu0.temp', 'gpu0.power', 'gpu0.clock', 'diskRead', 'netRx', 'vol0.freePct'].every((id) => panel.ids.indexOf(id) >= 0), panel.ids.slice(0, 20));
      await page.click('#trendSeriesGroups input[data-series="diskRead"]');
      await page.waitFor(() => document.querySelectorAll('#trendChart svg path[fill="none"]').length === 4, 3000);
      check('勾选磁盘读后多一条线 + 图例出现磁盘读', await page.evaluate(() =>
        document.querySelectorAll('#trendChart svg path[fill="none"]').length === 4 &&
        /磁盘读/.test(document.getElementById('trendLegend').textContent)));
      const savedSel = await page.evaluate(() => {
        try { return JSON.parse(localStorage.getItem('arbiter.trend.series') || '[]'); } catch (e) { return []; }
      });
      check('指标选择已持久化', Array.isArray(savedSel) && savedSel.indexOf('diskRead') >= 0, savedSel);
      await page.click('#trendSeriesGroups input[data-series="ramPct"]');
      await page.waitFor(() => document.querySelectorAll('#trendChart svg path[fill="none"]').length === 3, 3000);
      check('取消内存后少一条线，图例不再含内存', await page.evaluate(() =>
        document.querySelectorAll('#trendChart svg path[fill="none"]').length === 3 &&
        !/内存/.test(document.getElementById('trendLegend').textContent)));
      await page.click('#trendSeriesGroups input[data-series="ramPct"]');
      await page.click('#trendSeriesGroups input[data-series="diskRead"]');
      await page.click('#trendSeriesBtn');
      check('面板可关闭', await page.evaluate(() => document.getElementById('trendSeriesPanel').hidden === true));

    // 2) 切 7 天：调用 GetMetricsHistory('7d','15m')，meta/tab 跟着变
      await page.clearStubCalls();
      await page.click('#trendRange7d');
      await page.waitFor(() => (window.__stubCalls || []).some((c) => c.method === 'GetMetricsHistory'), 6000);
      const calls = await page.stubCalls('GetMetricsHistory');
      check('切 7 天传参 range=7d / bucket=15m',
        calls.length > 0 && calls[0].args[0] === '7d' && calls[0].args[1] === '15m', calls[0] && calls[0].args);
      await page.waitFor(() => /15 分钟/.test(document.getElementById('trendMeta').textContent), 4000);
      check('7 天 meta 显示每桶 15 分钟', /15 分钟/.test(await page.text('#trendMeta')), await page.text('#trendMeta'));
      check('7 天 tab 高亮 / 24h 取消', await page.evaluate(() =>
        document.getElementById('trendRange7d').classList.contains('active') &&
        document.getElementById('trendRange24h').classList.contains('active') === false));

      // 3) 无 GPU 数据：vram/gpu 全空 → 显存图例隐藏 + 「无 GPU 数据」
      await page.evaluate(() => { window.__stubState.__metricsNoGpu = true; });
      await page.clearStubCalls();
      await page.click('#trendRange24h');
      await page.waitFor(() => (window.__stubCalls || []).some((c) => c.method === 'GetMetricsHistory'), 6000);
      await page.waitFor(() => document.getElementById('trendNoGpu').hidden === false, 4000);
      check('无 GPU：显示「无 GPU 数据」且图例/面板不再有显存与每卡指标', await page.evaluate(() =>
        document.getElementById('trendNoGpu').hidden === false &&
        /无 GPU 数据/.test(document.getElementById('trendNoGpu').textContent) &&
        !/显存/.test(document.getElementById('trendLegend').textContent) &&
        !document.querySelector('#trendSeriesGroups input[data-series="gpu0.util"]')));

      // 4) 空数据：图表隐藏、状态区显示空态文案
      await page.evaluate(() => { window.__stubState.__metricsEmpty = true; });
      await page.evaluate(() => { document.getElementById('trendRange7d').click(); });
      await page.waitFor(() => /还没有采样数据/.test(document.getElementById('trendState').textContent), 6000);
      check('空数据：图表隐藏 + 「还没有采样数据」', await page.evaluate(() =>
        document.getElementById('trendChart').hidden === true &&
        document.getElementById('trendState').hidden === false &&
        /还没有采样数据/.test(document.getElementById('trendState').textContent)));
      await shot('metrics-empty');

      check('页面 0 未捕获异常 / console error', page.errors.length === 0, page.errors.slice(0, 3));
    },
  },

  // ---------- 19. T35 通知提醒（通知中心 + 系统 toast + 免打扰） ----------
  {
    name: 't35-notify',
    title: '通知中心：待批准增加→铃铛未读+面板+App.Notify / 全部已读消徽标 / 免打扰时不调 Notify / 设置组与测试按钮',
    state: () => {
      const s = baseState();
      // 默认 notifyToast=false：场景显式打开，验证外部通道确实被调用
      s.settings = Object.assign({}, s.settings, { notifyToast: true });
      s.auditEvents = [];
      return s;
    },
    run: async (page, { check, shot }) => {
      // 0) 清掉本机通知存储后重载：通知中心从干净状态开始（不依赖上一场景残留）
      await page.evaluate(() => { try { localStorage.removeItem('arbiter.notify.v1'); } catch (e) { /* ignore */ } });
      await page.reload();
      await page.waitFor(() => {
        const el = document.getElementById('modeText');
        return !!el && el.textContent !== '连接中…';
      }, 15000);
      await page.dismissOnboarding();
      await page.waitFor(() => {
        const mask = document.getElementById('onbMask');
        return !mask || mask.hidden;
      }, 5000);
      // 等通知脚本的首次轮询建好基线（它在页面加载时立即跑一次），再注入状态变化，
      // 否则「启动瞬间的变化」会被当成基线数据、不生成通知（真实产品行为也如此）。
      await sleep(700);

      // 1) 初始：徽标隐藏，面板空态
      check('初始未读徽标隐藏', await page.evaluate(() => document.getElementById('notifyBadge').hidden === true));
      await page.click('#notifyBell');
      await page.waitFor(() => document.getElementById('notifyPanel').hidden === false, 3000);
      check('点铃铛打开通知面板', await page.evaluate(() => document.getElementById('notifyPanel').hidden === false));
      check('面板初始显示空态', await page.evaluate(() => document.getElementById('notifyEmpty').hidden === false));
      await page.click('#notifyClose');
      check('点 ✕ 关闭面板', await page.evaluate(() => document.getElementById('notifyPanel').hidden === true));

      // 2) 设置组「通知」：控件存在 + 回填正确 + 两个测试按钮分别调绑定
      await page.click('#settingsOpen');
      await page.waitFor(() => !document.getElementById('settingsMask').hidden, 4000);
      await page.click('#setNavNotify');
      await page.waitFor(() => document.getElementById('setPaneNotify').classList.contains('on'), 3000);
      const paneIds = ['setNotifyEnabled', 'setNotifyToast', 'setNotifyToastTest', 'setNotifyWechatURL',
        'setNotifyWechatSave', 'setNotifyWechatTest', 'setNotifyWechatClear', 'setNotifyWechatState',
        'setQuietFrom', 'setQuietTo', 'setQuietMuteAll'];
      const missing = await page.evaluate((ids) => ids.filter((id) => !document.getElementById(id)), paneIds);
      check('通知设置组 11 个控件齐全', missing.length === 0, missing);
      check('设置组回填服务端设置（通知开 / toast 开）', await page.evaluate(() =>
        document.getElementById('setNotifyEnabled').checked === true &&
        document.getElementById('setNotifyToast').checked === true));
      // T36：微信 URL 读回脱敏——输入框为空、状态行提示未配置（本场景初始未配置）
      check('微信 URL 输入框不回填原值（初始未配置为空）', await page.evaluate(() =>
        document.getElementById('setNotifyWechatURL').value === ''));
      check('微信状态行显示未配置', /未配置/.test(await page.text('#setNotifyWechatState')));
      await page.click('#setNotifyToastTest');
      await page.waitFor(() => /已请求系统通知/.test(document.getElementById('setNotifyToastMsg').textContent), 4000);
      check('「发送测试通知」调 App.Notify 并提示结果', (await page.stubCalls('Notify')).length === 1, await page.stubCalls('Notify'));
      await page.click('#setNotifyWechatTest');
      await page.waitFor(() => /已推送到微信/.test(document.getElementById('setNotifyWechatMsg').textContent), 4000);
      check('「发送测试推送」调 App.WechatPush 并提示结果', (await page.stubCalls('WechatPush')).length === 1);
      await page.click('#setDrawerClose');
      await page.waitFor(() => document.getElementById('settingsMask').hidden === true, 3000);

      // 3) 注入一条新的待批准任务 → 5 秒轮询后：未读 + 面板条目 + App.Notify
      await page.evaluate(() => {
        window.__stubState.pending.push({ id: 'pending-t35', title: '通宵渲染', reason: '保留时段需批准', resources: { cpu: 2 } });
      });
      await page.waitFor(() => document.querySelectorAll('#notifyList .notify-item').length >= 1, 9000);
      check('新待批准 → 生成 1 条通知', (await page.count('#notifyList .notify-item')) === 1);
      check('铃铛未读徽标显示 1', await page.evaluate(() => {
        const b = document.getElementById('notifyBadge');
        return b.hidden === false && b.textContent === '1';
      }), await page.prop('#notifyBadge', 'textContent'));
      check('面板条目含任务标题', (await page.text('#notifyList')).indexOf('通宵渲染') >= 0);
      const toastCalls = await page.stubCalls('Notify');
      check('重要通知调 App.Notify（系统 toast）', toastCalls.length === 2, toastCalls.length); // 1 测试 + 1 真实
      check('App.Notify 参数含标题与正文', toastCalls.length === 2 &&
        toastCalls[1].args[0].indexOf('待批准') >= 0 && toastCalls[1].args[1].indexOf('通宵渲染') >= 0, toastCalls[1]);
      check('未配置微信 URL 时重要通知不调 App.WechatPush', (await page.stubCalls('WechatPush')).length === 1);
      await shot('notify-panel');

      // 4) 全部已读 → 徽标消失、条目保留
      await page.click('#notifyMarkAll');
      await page.waitFor(() => document.getElementById('notifyBadge').hidden === true, 3000);
      check('点「全部已读」后徽标消失', await page.evaluate(() => document.getElementById('notifyBadge').hidden === true));
      check('已读后条目仍保留', (await page.count('#notifyList .notify-item')) === 1);
      check('已读后没有未读高亮', (await page.count('#notifyList .notify-item.unread')) === 0);

      // 5) 免打扰：设置组里填当前时间前后各 1 小时 → 立即保存 → 再注入一条 → 不调 Notify
      const quiet = await page.evaluate(() => {
        const d = new Date();
        const p = (n) => (n < 10 ? '0' : '') + n;
        return {
          from: p((d.getHours() + 23) % 24) + ':' + p(d.getMinutes()),
          to: p((d.getHours() + 1) % 24) + ':' + p(d.getMinutes()),
        };
      });
      await page.click('#settingsOpen');
      await page.waitFor(() => !document.getElementById('settingsMask').hidden, 4000);
      await page.click('#setNavNotify');
      await page.waitFor(() => document.getElementById('setPaneNotify').classList.contains('on'), 3000);
      await page.setValue('#setQuietFrom', quiet.from);
      await page.setValue('#setQuietTo', quiet.to);
      await page.waitFor(() => /通知设置已保存/.test(document.getElementById('setNotifyQuietMsg').textContent), 5000);
      const savedQuiet = await page.evaluate(() => ({
        from: window.__stubState.settings.quietFrom,
        to: window.__stubState.settings.quietTo,
      }));
      check('免打扰时段保存成功（设置组立即保存）',
        savedQuiet.from === quiet.from && savedQuiet.to === quiet.to, { want: quiet, got: savedQuiet });
      // 顺便把「已配置微信推送」标上（T36：state 里只有 configured/hint，不含原值）。
      // 免打扰时段连微信也不能发。
      await page.evaluate(() => {
        window.__stubState.settings.notifyWechatConfigured = true;
        window.__stubState.settings.notifyWechatHint = '…hook';
      });
      await page.click('#setDrawerClose');
      await page.waitFor(() => document.getElementById('settingsMask').hidden === true, 3000);
      const toastBefore = (await page.stubCalls('Notify')).length;
      const wechatBefore = (await page.stubCalls('WechatPush')).length;
      await page.evaluate(() => {
        window.__stubState.pending.push({ id: 'pending-t35-quiet', title: '免打扰任务', reason: '保留时段需批准', resources: { cpu: 1 } });
      });
      // 等两轮轮询（状态 + 设置缓存），确保「新增条目但外部通道静默」
      await page.waitFor(() => document.querySelectorAll('#notifyList .notify-item').length >= 2, 12000);
      await sleep(500);
      check('免打扰时段新增通知仍进列表（应用内照常记录）', (await page.count('#notifyList .notify-item')) === 2);
      check('免打扰时段未读徽标继续累计', await page.evaluate(() => {
        const b = document.getElementById('notifyBadge');
        return b.hidden === false && b.textContent === '1';
      }));
      check('免打扰时段不调 App.Notify', (await page.stubCalls('Notify')).length === toastBefore, {
        before: toastBefore, after: (await page.stubCalls('Notify')).length,
      });
      check('免打扰时段不调 App.WechatPush（一律不发）', (await page.stubCalls('WechatPush')).length === wechatBefore);

      // 6) 清空：列表空、徽标消失、空态出现
      await page.click('#notifyClear');
      await page.waitFor(() => document.getElementById('notifyBadge').hidden === true, 3000);
      check('清空后列表为空', (await page.count('#notifyList .notify-item')) === 0);
      check('清空后显示空态', await page.evaluate(() => document.getElementById('notifyEmpty').hidden === false));
      await shot('notify-clear');

      check('页面 0 未捕获异常 / console error', page.errors.length === 0, page.errors.slice(0, 3));
    },
  },

  // ---------- 15. T25 移动端（响应式 / PWA / 排期建议）----------
  {
    name: 't25-mobile',
    title: 'T25 移动端 390×844：无整页横滚、抽屉全宽、安装入口按环境隐藏、离线横幅隐藏、排期建议两种状态',
    viewport: { width: 390, height: 844, scale: 1 },
    run: async (page, { check }) => {
      check('视口宽 390', (await page.evaluate(() => window.innerWidth)) === 390, await page.evaluate(() => window.innerWidth));
      check('页面无整页横向滚动', await page.evaluate(() => {
        const doc = document.documentElement;
        return doc.scrollWidth <= window.innerWidth + 1;
      }), await page.evaluate(() => ({ scrollWidth: document.documentElement.scrollWidth, inner: window.innerWidth })));
      check('顶栏齿轮可见且触控高度 ≥ 30px', await page.evaluate(() => {
        const r = document.getElementById('settingsOpen').getBoundingClientRect();
        return r.width > 0 && r.height >= 30;
      }));
      check('未触发 beforeinstallprompt 时安装按钮隐藏', await page.evaluate(() =>
        document.getElementById('pwaInstall').hidden === true && document.getElementById('pwaInstallBtn2').hidden === true));
      check('在线时离线横幅隐藏', await page.evaluate(() => document.getElementById('offlineBanner').hidden === true));

      // 排期建议：stub 默认返回「有样本 + 样本不足」两条，两种状态都必须渲染出来
      await page.waitFor(() => document.querySelectorAll('#schedList .sched-item').length >= 2, 8000);
      check('排期建议渲染 2 条', (await page.count('#schedList .sched-item')) === 2, await page.count('#schedList .sched-item'));
      check('有样本项显示高置信度徽标 + 时间窗 + 预计耗时', await page.evaluate(() => {
        const first = document.querySelector('#schedList .sched-item');
        return !!first && !!first.querySelector('.sched-badge.high') && !!first.querySelector('.sched-win.suggest') &&
          /分钟/.test(first.textContent);
      }));
      check('样本不足项明确显示「样本不足」且无时间窗', await page.evaluate(() => {
        const item = [...document.querySelectorAll('#schedList .sched-item')].find((x) => x.classList.contains('sched-insufficient'));
        return !!item && /样本不足/.test(item.textContent) && item.querySelectorAll('.sched-win').length === 0;
      }));
      check('排期建议标题带数量', (await page.text('#foldSuggestTitle')) === '排期建议（2）', await page.text('#foldSuggestTitle'));
      check('建议条目宽度不超出视口', await page.evaluate(() => {
        const items = [...document.querySelectorAll('#schedList .sched-item')];
        return items.length > 0 && items.every((el) => el.getBoundingClientRect().right <= window.innerWidth + 1);
      }));

      // 切天数 → 调用 GetScheduleSuggestions 的 days 参数跟着变
      await page.evaluate(() => {
        const sel = document.getElementById('schedDays');
        sel.value = '3';
        sel.dispatchEvent(new Event('change', { bubbles: true }));
      });
      await page.waitFor(() => {
        const calls = (window.__stubCalls || []).filter((c) => c.method === 'GetScheduleSuggestions');
        const last = calls[calls.length - 1];
        return !!last && last.args[0] === '3';
      }, 5000).catch(() => {});
      check('切 3 天把 days=3 传给建议接口', await page.evaluate(() => {
        const calls = (window.__stubCalls || []).filter((c) => c.method === 'GetScheduleSuggestions');
        const last = calls[calls.length - 1];
        return !!last && last.args[0] === '3';
      }));

      // 设置抽屉：全宽（手机不能只占一半）
      await page.click('#settingsOpen');
      await page.waitFor(() => !document.getElementById('settingsMask').hidden, 4000);
      check('设置抽屉在手机上全宽', await page.evaluate(() => {
        const w = document.getElementById('settingsDrawer').getBoundingClientRect().width;
        return Math.abs(w - window.innerWidth) <= 1;
      }), await page.evaluate(() => ({
        drawer: document.getElementById('settingsDrawer').getBoundingClientRect().width,
        inner: window.innerWidth,
      })));
      await page.click('#setNavAccess');
      await page.waitFor(() => document.getElementById('setPaneAccess').classList.contains('on'), 3000);
      check('访问与安全里有 ICS 订阅卡片', await page.evaluate(() => {
        const pane = document.getElementById('setPaneAccess');
        const card = document.getElementById('setCardIcs');
        return !!card && pane.contains(card);
      }));
      await page.click('#setDrawerClose');
      check('页面 0 未捕获异常 / console error', page.errors.length === 0, page.errors.slice(0, 3));
    },
  },

  // ---------- 17. D1 手机配对（桌面端一次性码；设置抽屉 → 访问与安全）----------
  {
    name: 'd1-mobile-pairing',
    title: 'D1 手机配对：设置抽屉签发一次性码，4 位分组展示 + 有效期/权限 + 复制原始码，关抽屉即清除',
    handlers: {
      IssueMobilePairing: function () {
        return JSON.stringify({
          ok: true,
          code: '0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef',
          expiresAt: '2026-12-05T12:05:00',
          ttlSeconds: 300,
          scopes: ['read', 'approve'],
        });
      },
    },
    run: async (page, { check }) => {
      const CODE = '0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef';
      await page.click('#settingsOpen');
      await page.waitFor(() => !document.getElementById('settingsMask').hidden, 4000);
      await page.click('#setNavAccess');
      await page.waitFor(() => document.getElementById('setPaneAccess').classList.contains('on'), 3000);
      check('访问与安全里有手机配对卡片', await page.evaluate(() => {
        const pane = document.getElementById('setPaneAccess');
        const card = document.getElementById('setCardMobilePair');
        return !!card && pane.contains(card);
      }));
      check('未点生成前不展示码/复制按钮', await page.evaluate(() =>
        document.getElementById('mobilePairCodeRow').hidden === true &&
        document.getElementById('mobilePairCopy').hidden === true));
      await page.click('#mobilePairIssue');
      await page.waitFor(() => document.getElementById('mobilePairCodeRow').hidden === false, 4000);
      check('只调桌面绑定一次', (await page.stubCalls('IssueMobilePairing')).length === 1);
      const shown = await page.evaluate(() => document.getElementById('mobilePairCode').textContent.trim());
      check('配对码按 4 位分组显示', /^([0-9a-f]{4} ){15}[0-9a-f]{4}$/.test(shown), shown);
      check('分组只是展示：去空格后 == 服务端码', shown.replace(/\s+/g, '') === CODE);
      check('有效期文案含 5 分钟与过期时刻', await page.evaluate(() => {
        const text = document.getElementById('mobilePairExpires').textContent;
        return /5 分钟/.test(text) && /2026-12-05 12:05/.test(text);
      }));
      check('权限显示为查看状态/批准任务', await page.evaluate(() => {
        const text = document.getElementById('mobilePairScopes').textContent;
        return /查看状态/.test(text) && /批准任务/.test(text);
      }));
      check('成功提示出现', await page.evaluate(() => /已生成/.test(document.getElementById('mobilePairMsg').textContent)));
      // 复制按钮：覆盖 navigator.clipboard，验证复制的是原始码（而不是带空格的展示值）
      await page.evaluate(() => {
        window.__copied = '';
        try {
          Object.defineProperty(navigator, 'clipboard', {
            configurable: true,
            value: { writeText: (v) => { window.__copied = String(v); return Promise.resolve(); } },
          });
        } catch (e) { /* 覆盖失败时后面的断言会红，如实暴露 */ }
      });
      await page.click('#mobilePairCopy');
      check('复制得到原始码（无分组空格）', (await page.evaluate(() => window.__copied)) === CODE);
      // 一次性语义：关抽屉即清除界面与内存，重开不会复活旧码
      await page.click('#setDrawerClose');
      await page.waitFor(() => document.getElementById('settingsMask').hidden === true, 3000);
      check('关抽屉后码不再展示', await page.evaluate(() =>
        document.getElementById('mobilePairCodeRow').hidden === true &&
        document.getElementById('mobilePairCode').textContent === '—'));
      await page.click('#settingsOpen');
      await page.waitFor(() => !document.getElementById('settingsMask').hidden, 4000);
      await page.click('#setNavAccess');
      check('重开抽屉不会复活旧码', await page.evaluate(() => document.getElementById('mobilePairCodeRow').hidden === true));
      check('配对码不进 localStorage', await page.evaluate(() => {
        try {
          for (let i = 0; i < localStorage.length; i++) {
            const v = localStorage.getItem(localStorage.key(i)) || '';
            if (v.indexOf('0123456789abcdef0123456789abcdef') >= 0) return false;
          }
        } catch (e) { return true; }
        return true;
      }));
      check('页面 0 未捕获异常 / console error', page.errors.length === 0, page.errors.slice(0, 3));
    },
  },

  // ---------- 18. D1 手机配对失败路径（桌面身份被拒）----------
  {
    name: 'd1-mobile-pairing-fail',
    title: 'D1 手机配对失败：桌面身份链拒绝时显示服务端原因，不展示任何码，按钮可重试',
    handlers: {
      IssueMobilePairing: function () {
        return JSON.stringify({
          error: 'desktop_capability_required',
          detail: '桌面 capability 缺失或已轮换：请确认服务在运行，然后重试',
        });
      },
    },
    run: async (page, { check }) => {
      await page.click('#settingsOpen');
      await page.waitFor(() => !document.getElementById('settingsMask').hidden, 4000);
      await page.click('#setNavAccess');
      await page.waitFor(() => document.getElementById('setPaneAccess').classList.contains('on'), 3000);
      await page.click('#mobilePairIssue');
      await page.waitFor(() => /签发配对码失败/.test(document.getElementById('mobilePairMsg').textContent), 4000);
      check('失败时显示服务端原因', await page.evaluate(() => {
        const text = document.getElementById('mobilePairMsg').textContent;
        return /签发配对码失败/.test(text) && /capability/.test(text);
      }));
      check('失败时不展示码/复制按钮', await page.evaluate(() =>
        document.getElementById('mobilePairCodeRow').hidden === true &&
        document.getElementById('mobilePairCopy').hidden === true));
      check('按钮可再次点击（disabled 已恢复）', await page.evaluate(() => document.getElementById('mobilePairIssue').disabled === false));
      check('页面 0 未捕获异常 / console error', page.errors.length === 0, page.errors.slice(0, 3));
    },
  },

  // ---------- 16. T25 ICS 订阅地址（服务模式 + 局域网）----------
  {
    name: 't25-ics',
    title: 'T25 ICS 订阅：服务模式 + 局域网时点复制才 reveal 拼出含令牌的只读订阅地址；安装入口在关于页',
    handlers: {
      GetRuntimeInfo: function () {
        return JSON.stringify({
          version: '0.0.1-headless',
          dataSource: 'service',
          baseUrl: 'http://127.0.0.1:8787',
          addrSource: 'published',
          pureLocal: false,
          dbPath: '',
          serviceReachable: true,
        });
      },
      // T36：/api/lan-info 不再回传令牌，只给 configured
      GetLANInfo: function () {
        return JSON.stringify({ lanAccess: true, lanPort: 8787, configured: true, urls: ['http://192.168.1.20:8787'] });
      },
      RevealLANToken: function () {
        return JSON.stringify({ ok: true, token: '0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef' });
      },
    },
    run: async (page, { check }) => {
      const icsToken = '0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef';
      await page.click('#settingsOpen');
      await page.waitFor(() => !document.getElementById('settingsMask').hidden, 4000);
      await page.click('#setNavAccess');
      await page.waitFor(() => document.getElementById('setPaneAccess').classList.contains('on'), 3000);
      // T36：默认不回读令牌 → 订阅地址先为空、不调 reveal
      const before = await page.evaluate(() => document.getElementById('icsUrl').value);
      check('未点复制前不自动回读令牌（订阅地址为空）', before === '', before);
      check('未点复制前不调 RevealLANToken', (await page.stubCalls('RevealLANToken')).length === 0);
      await page.click('#icsCopy');
      await page.waitFor(() => (document.getElementById('icsUrl').value || '').indexOf('/api/ics?token=') > 0, 6000);
      check('点复制时按需 reveal 并拼出「局域网地址 + 令牌」', (await page.evaluate(() => document.getElementById('icsUrl').value)) ===
        'http://192.168.1.20:8787/api/ics?token=' + icsToken,
        await page.evaluate(() => document.getElementById('icsUrl').value));
      check('reveal 恰好调用一次', (await page.stubCalls('RevealLANToken')).length === 1);
      check('局域网可用时不显示「未开启」警告', (await page.text('#icsState')) === '', await page.text('#icsState'));
      check('订阅地址是只读输入框（避免误改令牌）', await page.evaluate(() => document.getElementById('icsUrl').readOnly === true));
      await page.waitFor(() => (document.getElementById('icsMsg').textContent || '').length > 0, 4000);
      check('点复制后有明确结果提示（成功或降级手动复制）', await page.evaluate(() => {
        const txt = document.getElementById('icsMsg').textContent || '';
        return /复制/.test(txt);
      }), await page.text('#icsMsg'));
      check('设置里同时有「安装与离线」卡片', await page.evaluate(() => !!document.getElementById('setCardInstall')));
      await page.click('#setNavAbout');
      await page.waitFor(() => document.getElementById('setPaneAbout').classList.contains('on'), 3000);
      check('关于与更新里可见安装卡片', await page.evaluate(() => {
        const pane = document.getElementById('setPaneAbout');
        const card = document.getElementById('setCardInstall');
        return !!card && pane.contains(card);
      }));
      check('页面 0 未捕获异常 / console error', page.errors.length === 0, page.errors.slice(0, 3));
    },
  },

  // ---------- 17. T47 CPU 拓扑与预留核心 ----------
  // 覆盖：按物理核分组（SMT 同组）/ P-E 标签 / 可用·预留·亲和性排除三态 / 热力着色 /
  // 点击预留（默认物理核粒度、高级单线程、服务端 400 回滚）/ 放置建议 + 理由 + 置信度 /
  // 策略下拉与自动绑定开关（含警告）/ 重新计算。
  {
    name: 't47-cpu-topology',
    title: 'CPU 拓扑：物理核分组 / P-E / 三态着色 / 点击预留（物理核粒度·单线程·400 回滚）/ 建议 / 策略·自动绑定',
    state: () => {
      const s = baseState();
      s.settings = Object.assign({}, s.settings, {
        cpuReservedCores: [4],
        cpuReservedThreads: false,
        cpuPlacementStrategy: '',
        cpuAffinityAuto: false,
      });
      // 4 个物理核（P/P/E/E 各一对 SMT 兄弟）+ 1 个亲和性之外的核（8 号）：
      //   0/1 = P 物理核 0；2/3 = P 物理核 1；4/5 = E 物理核 2（用户预留）；
      //   6/7 = E 物理核 3（7 号近 30s 96% 高占用）；8 号无兄弟且 usable=false。
      s.cpuTopology = {
        logicalCores: 9,
        physicalCores: 5,
        groupCount: 1,
        groups: [{ index: 0, logicalCores: 9, usableCores: 8 }],
        hasSmt: true,
        hasEfficiencyClasses: true,
        allowedMask: '0x1ff',
        detectedBy: 'GetLogicalProcessorInformationEx (headless fixture)',
        strategy: 'balanced-stagger',
        reservedCores: [4, 5],
        reservedThreads: false,
        affinityAuto: false,
        utilSource: 'avg30s',
        cores: [
          { index: 0, group: 0, physId: 0, coreId: 0, class: 'P', siblings: [1], usable: true, reserved: false, excludedReason: '', utilPctAvg30s: 12 },
          { index: 1, group: 0, physId: 0, coreId: 0, class: 'P', siblings: [0], usable: true, reserved: false, excludedReason: '', utilPctAvg30s: 20 },
          { index: 2, group: 0, physId: 1, coreId: 1, class: 'P', siblings: [3], usable: true, reserved: false, excludedReason: '', utilPctAvg30s: 66 },
          { index: 3, group: 0, physId: 1, coreId: 1, class: 'P', siblings: [2], usable: true, reserved: false, excludedReason: '', utilPctAvg30s: 72 },
          { index: 4, group: 0, physId: 2, coreId: 2, class: 'E', siblings: [5], usable: true, reserved: true, excludedReason: 'reserved', utilPctAvg30s: 5 },
          { index: 5, group: 0, physId: 2, coreId: 2, class: 'E', siblings: [4], usable: true, reserved: true, excludedReason: 'reserved', utilPctAvg30s: 9 },
          { index: 6, group: 0, physId: 3, coreId: 3, class: 'E', siblings: [7], usable: true, reserved: false, excludedReason: '', utilPctAvg30s: 30 },
          { index: 7, group: 0, physId: 3, coreId: 3, class: 'E', siblings: [6], usable: true, reserved: false, excludedReason: 'busy', utilPctAvg30s: 96 },
          { index: 8, group: 0, physId: 4, coreId: 4, class: 'unknown', siblings: [], usable: false, reserved: false, excludedReason: 'affinity', utilPctAvg30s: null },
        ],
        placement: {
          strategy: 'balanced-stagger',
          suggestedCores: [0],
          mask: '0x1',
          reasons: [
            '策略=balanced-stagger（默认）：空闲度优先，再按物理核错开',
            '核0 近30s 平均12% 且独占物理核 0',
            '用户预留核 4/5（永不参与放置）',
          ],
          confidence: 1,
        },
      };
      return s;
    },
    handlers: {
      // 模拟服务端：成功时把设置与展开后的拓扑写回 stub state；
      // 预留「全部可用核」时 400 invalid_param（至少保留 1 个可用核）。
      SaveSettings: function (body) {
        var b = JSON.parse(body);
        var st = window.__stubState;
        var topo = st.cpuTopology;
        if (Array.isArray(b.cpuReservedCores) && topo) {
          var usable = topo.cores.filter(function (c) { return c.usable; }).length;
          if (b.cpuReservedCores.length >= usable) {
            return JSON.stringify({
              error: 'invalid_param',
              detail: '不能预留全部可用核（至少保留 1 个可用核给调度）',
            });
          }
        }
        var next = Object.assign({}, st.settings || {});
        Object.keys(b).forEach(function (k) { next[k] = b[k]; });
        st.settings = next;
        if (topo) {
          var byIdx = {};
          topo.cores.forEach(function (c) { byIdx[c.index] = c; });
          if (Array.isArray(b.cpuReservedCores)) {
            var sel = {};
            b.cpuReservedCores.forEach(function (n) {
              var c = byIdx[n];
              if (!c) return;
              sel[n] = true;
              if (b.cpuReservedThreads === true) return;
              (c.siblings || []).forEach(function (sib) { if (byIdx[sib]) sel[sib] = true; });
            });
            topo.reservedCores = Object.keys(sel).map(Number).sort(function (a, b2) { return a - b2; });
            topo.cores.forEach(function (c) { c.reserved = !!sel[c.index]; });
          }
          if (typeof b.cpuReservedThreads === 'boolean') topo.reservedThreads = b.cpuReservedThreads;
          if (typeof b.cpuAffinityAuto === 'boolean') topo.affinityAuto = b.cpuAffinityAuto;
          if (typeof b.cpuPlacementStrategy === 'string') topo.strategy = b.cpuPlacementStrategy || 'balanced-stagger';
        }
        return JSON.stringify({ ok: true, restartRequired: false, settings: next });
      },
    },
    run: async (page, { check }) => {
      // 1) 卡片位置：资源趋势卡之后、排期建议之前（资源状态区）
      check('CPU 拓扑卡在资源状态区内（趋势卡之后、排期建议之前）', await page.evaluate(() => {
        const card = document.getElementById('cpuCard');
        const trend = document.getElementById('trendCard');
        const fold = document.getElementById('foldSuggest');
        if (!card || !trend || !fold) return false;
        const afterTrend = !!(trend.compareDocumentPosition(card) & Node.DOCUMENT_POSITION_FOLLOWING);
        const beforeFold = !!(card.compareDocumentPosition(fold) & Node.DOCUMENT_POSITION_FOLLOWING);
        return afterTrend && beforeFold && card.dataset.state === 'ready';
      }));
      check('卡片标题', (await page.text('#cpuCard .cpu-title')) === 'CPU 拓扑与预留核心');

      // 2) 按物理核分组：SMT 兄弟同组并标注「同物理核」
      check('物理核分组数 = 5', (await page.count('#cpuTopoRows .cpu-phys')) === 5);
      check('SMT 兄弟在同一组（物理核 0 有 0/1 两个逻辑核）',
        (await page.count('#cpuTopoRows .cpu-phys[data-phys="0"] .cpu-core')) === 2);
      check('组头标注「同物理核」',
        (await page.text('#cpuTopoRows .cpu-phys[data-phys="0"] .cpu-phys-head')).indexOf('同物理核') >= 0);
      check('单逻辑核物理核不标注「同物理核」',
        (await page.text('#cpuTopoRows .cpu-phys[data-phys="4"] .cpu-phys-head')).indexOf('同物理核') < 0);

      // 3) P/E 标签 + 占用热力（低 / 中 / 高）
      const cls = await page.evaluate(() => {
        const q = (i, sel) => {
          const el = document.querySelector('[data-cpu-index="' + i + '"]' + (sel || ''));
          return el ? el.textContent : '';
        };
        return {
          p: q(0, ' .cpu-cls'), e: q(4, ' .cpu-cls'),
          low: document.querySelector('[data-cpu-index="0"]').className,
          mid: document.querySelector('[data-cpu-index="2"]').className,
          high: document.querySelector('[data-cpu-index="7"]').className,
        };
      });
      check('P 核类型标签', cls.p === 'P 核', cls.p);
      check('E 核类型标签', cls.e === 'E 核', cls.e);
      check('占用热力低/中/高三档（12% / 66% / 96%）',
        /heat-low/.test(cls.low) && /heat-mid/.test(cls.mid) && /heat-high/.test(cls.high), cls);

      // 4) 三种状态：可用 / 用户预留（斜纹+边框）/ 亲和性排除（灰化+原因）
      const states = await page.evaluate(() => {
        const get = (i) => {
          const el = document.querySelector('[data-cpu-index="' + i + '"]');
          return el ? { cls: el.className, res: el.dataset.reserved, dis: el.disabled, title: el.getAttribute('title') || '' } : null;
        };
        return { c0: get(0), c4: get(4), c5: get(5), c7: get(7), c8: get(8) };
      });
      check('可用核：未预留、可点击', states.c0 && states.c0.res === '0' && states.c0.dis === false, states.c0);
      check('用户预留核：data-reserved=1 且有斜纹样式', states.c4 && states.c4.res === '1' && /reserved/.test(states.c4.cls), states.c4);
      check('预留回显按物理核成对（4/5 都预留）', states.c5 && states.c5.res === '1', states.c5);
      check('预留核 tooltip 写明自动化不会使用',
        states.c4 && states.c4.title.indexOf('预留') >= 0 && states.c4.title.indexOf('自动化') >= 0, states.c4 && states.c4.title);
      check('亲和性排除核：灰化 + disabled + 原因 tooltip',
        states.c8 && /excluded/.test(states.c8.cls) && states.c8.dis === true && states.c8.title.indexOf('亲和性') >= 0, states.c8);
      check('高占用核仍可用但 tooltip 建议避开',
        states.c7 && states.c7.dis === false && states.c7.title.indexOf('避开') >= 0, states.c7);

      // 5) 图例：P/E、可用/预留/排除、占用色阶
      const legend = await page.text('#cpuLegend');
      check('图例含 P/E/可用/预留/排除/占用色阶',
        ['P 核', 'E 核', '可用', '已预留', '亲和性排除', '占用', '低', '中', '高'].every((x) => legend.indexOf(x) >= 0), legend);
      check('有 P/E 差异时显示 P/E 图例、隐藏「同质核」图例', await page.evaluate(() =>
        document.getElementById('cpuLegendPE').hidden === false &&
        document.getElementById('cpuLegendHomogeneous').hidden === true));

      // 6) 已有预留核在页面加载时回显
      const summary = await page.text('#cpuResvSummary');
      check('加载时回显已有预留（2 个逻辑核 / 1 个物理核）',
        summary.indexOf('2 个逻辑核') >= 0 && summary.indexOf('1 个物理核') >= 0, summary);
      check('默认语义提示按物理核', (await page.text('#cpuResvHint')).indexOf('物理核') >= 0);

      // 7) 点击 2 号 P 核：默认按物理核粒度（连带 SMT 兄弟 3）提交 cpuReservedCores
      await page.clearStubCalls();
      await page.click('#cpuTopoRows [data-cpu-index="2"]');
      await page.waitFor(() => (window.__stubCalls || []).some((c) => c.method === 'SaveSettings'), 4000);
      let calls = await page.stubCalls('SaveSettings');
      let body = calls.length ? JSON.parse(calls[calls.length - 1].args[0]) : {};
      check('点 P 核按物理核粒度提交（2 连带兄弟 3）',
        JSON.stringify(body.cpuReservedCores) === JSON.stringify([2, 3, 4, 5]), body);
      check('同时提交 cpuReservedThreads=false', body.cpuReservedThreads === false, body);
      check('保存成功提示「已保存，自动化不会使用这些核」',
        (await page.text('#toast')).indexOf('已保存') >= 0, await page.text('#toast'));
      check('成功后 2/3 号核立即显示已预留', await page.evaluate(() =>
        document.querySelector('[data-cpu-index="2"]').dataset.reserved === '1' &&
        document.querySelector('[data-cpu-index="3"]').dataset.reserved === '1'));

      // 8) 再点同一个核 = 取消预留（物理核整对移除）
      await page.clearStubCalls();
      await page.click('#cpuTopoRows [data-cpu-index="2"]');
      await sleep(250);
      calls = await page.stubCalls('SaveSettings');
      body = calls.length ? JSON.parse(calls[calls.length - 1].args[0]) : {};
      check('再点同一个核取消预留（物理核整对移除）',
        JSON.stringify(body.cpuReservedCores) === JSON.stringify([4, 5]), body);

      // 9) 服务端 400：预留全部可用核 → 中文 toast + 回滚本次点击
      await page.clearStubCalls();
      await page.click('#cpuTopoRows [data-cpu-index="0"]');   // 物理核 0（0/1）
      await sleep(220);
      await page.click('#cpuTopoRows [data-cpu-index="2"]');   // 物理核 1（2/3）
      await sleep(220);
      await page.click('#cpuTopoRows [data-cpu-index="7"]');   // 物理核 3（6/7）→ 全部 8 个可用核
      await sleep(350);
      check('预留全部可用核：服务端拒绝并透传中文原因',
        (await page.text('#toast')).indexOf('不能预留全部可用核') >= 0, await page.text('#toast'));
      const after400 = await page.evaluate(() => ({
        c7: document.querySelector('[data-cpu-index="7"]').dataset.reserved,
        c0: document.querySelector('[data-cpu-index="0"]').dataset.reserved,
        c4: document.querySelector('[data-cpu-index="4"]').dataset.reserved,
      }));
      check('400 后回滚本次点击（7 号未变成已预留）', after400.c7 === '0', after400);
      check('400 后保留之前已保存的预留（0/4 号仍预留）', after400.c0 === '1' && after400.c4 === '1', after400);

      // 10) 高级选项：只预留单逻辑线程
      await page.clearStubCalls();
      await page.click('#cpuResvThreads');
      await sleep(300);
      calls = await page.stubCalls('SaveSettings');
      body = calls.length ? JSON.parse(calls[calls.length - 1].args[0]) : {};
      check('勾选「只预留单逻辑线程」提交 cpuReservedThreads=true', body.cpuReservedThreads === true, body);
      check('勾选后提示切换为高级模式文案',
        (await page.text('#cpuResvHint')).indexOf('高级模式') >= 0, await page.text('#cpuResvHint'));

      // 11) 策略下拉 → 提交 cpuPlacementStrategy
      await page.clearStubCalls();
      await page.setValue('#cpuStrategy', 'background-aware');
      await sleep(300);
      calls = await page.stubCalls('SaveSettings');
      body = calls.length ? JSON.parse(calls[calls.length - 1].args[0]) : {};
      check('策略下拉提交 cpuPlacementStrategy=background-aware', body.cpuPlacementStrategy === 'background-aware', body);
      check('策略下拉保留选中值',
        (await page.evaluate(() => document.getElementById('cpuStrategy').value)) === 'background-aware');

      // 12) 自动绑定开关：默认关；打开显示醒目警告（含跳过项与审计）
      check('自动绑定默认关', await page.evaluate(() => document.getElementById('cpuAffinityAuto').checked === false));
      await page.clearStubCalls();
      await page.click('#cpuAffinityAuto');
      await sleep(300);
      calls = await page.stubCalls('SaveSettings');
      body = calls.length ? JSON.parse(calls[calls.length - 1].args[0]) : {};
      check('打开自动绑定提交 cpuAffinityAuto=true', body.cpuAffinityAuto === true, body);
      const warn = await page.evaluate(() => {
        const el = document.getElementById('cpuAffinityWarn');
        return { hidden: el.hidden, text: el.textContent || '' };
      });
      check('打开后显示警告（仅启动时一次 / 前台 / 保护名单 / 预留核 / 审计）',
        warn.hidden === false && ['一次', '前台', '保护名单', '预留核', '审计'].every((x) => warn.text.indexOf(x) >= 0), warn);

      // 13) 放置建议：建议核组 chip + 理由（可折叠）+ 置信度
      check('建议核组 chip 显示「核 0」', (await page.text('#cpuPlacementCores')) === '核 0', await page.text('#cpuPlacementCores'));
      const placeMeta = await page.text('#cpuPlacementMeta');
      check('放置建议说明示例参数（1 槽位 / 30 分钟）',
        placeMeta.indexOf('1 个 CPU 槽位') >= 0 && placeMeta.indexOf('30 分钟') >= 0, placeMeta);
      check('理由列表 3 条且默认折叠', (await page.count('#cpuPlacementReasonsList li')) === 3 &&
        (await page.evaluate(() => document.getElementById('cpuPlacementReasons').open === false)));
      await page.click('#cpuPlacementReasons summary');
      check('展开理由显示具体核号与数字',
        (await page.text('#cpuPlacementReasonsList')).indexOf('核0 近30s 平均12%') >= 0,
        await page.text('#cpuPlacementReasonsList'));
      const conf = await page.text('#cpuPlacementConfidence');
      check('置信度显示 100%（高）', conf.indexOf('100%') >= 0 && conf.indexOf('高') >= 0, conf);

      // 14) 重新计算建议：重拉 state（桌面壳没有 /api/cpu/placement 绑定）
      await page.clearStubCalls();
      await page.click('#cpuTopoRefresh');
      await sleep(300);
      check('点「重新计算建议」重拉 GetState', (await page.stubCalls('GetState')).length >= 1);
      check('重新计算后有提示', (await page.text('#toast')).indexOf('重新计算') >= 0, await page.text('#toast'));

      check('页面 0 未捕获异常 / console error', page.errors.length === 0, page.errors.slice(0, 3));
    },
  },

  // ---------- 17.2. T4 页面自检（JS 错误环形缓冲 + 诊断面板）----------
{
  name: 't4-diagnostics',
  title: '页面自检：error 进环形缓冲、诊断面板显示 URL/CSP、刷新按钮可用',
  run: async (page, { check }) => {
    const out = await page.evaluate(() => {
      window.dispatchEvent(new ErrorEvent('error', { message: 'harness-diag-error', filename: 'harness.js', lineno: 7 }));
      const btn = document.getElementById('diagRefresh');
      if (btn) btn.click();
      return {
        details: String((document.getElementById('diagDetails') || {}).textContent || ''),
        errors: String((document.getElementById('diagErrors') || {}).textContent || ''),
        n: window.__diag && window.__diag.errors ? window.__diag.errors.length : -1,
      };
    });
    check('window.__diag 环形缓冲可用', out.n >= 1, out.n);
    check('诊断面板显示 URL/CSP', out.details.indexOf('URL:') >= 0 && out.details.indexOf('CSP:') >= 0, out.details.slice(0, 120));
    check('错误进入面板', out.errors.indexOf('harness-diag-error') >= 0, out.errors.slice(0, 120));
    check('页面 0 未捕获异常（诊断本身不制造错误）', page.errors.filter((e) => String(e).indexOf('harness-diag-error') < 0).length === 0, page.errors.slice(0, 3));
    const topText = await page.evaluate(() => String(document.body.innerText || '').slice(0, 200));
    check('页面顶部没有泄漏 JS 源码', topText.indexOf('const res = notifyChParse') < 0 && topText.indexOf('notifyMutedSources:') < 0, topText.slice(0, 120));
  },
},
// ---------- 17.3. T73 WebView 硬化（CSP / 外链 / 拖放）----------
{
  name: 't73-security',
  title: 'WebView 硬化：CSP 元标签、外链交给系统浏览器、内部链接不拦截、拖放事件被阻止',
  run: async (page, { check }) => {
    const meta = await page.evaluate(() => {
      const m = document.querySelector('meta[http-equiv="Content-Security-Policy"]');
      return m ? m.getAttribute('content') : '';
    });
    check('存在 CSP 元标签', !!meta, meta);
    check('CSP 限制默认来源/对象/框架', /default-src 'self'/.test(meta) && /object-src 'none'/.test(meta) && /frame-src 'none'/.test(meta), meta);
    check('CSP connect-src 只放行本机服务', /connect-src[^;]*127\.0\.0\.1/.test(meta) && !/connect-src[^;]*'\*'/.test(meta) && !/connect-src[^;]*https:\/\/\*/.test(meta), meta);

    // 外链点击 → BrowserOpenURL 收到原 URL，且不触发页面导航
    const ext = await page.evaluate(() => {
      window.__t73Opened = null;
      window.runtime = window.runtime || {};
      const saved = window.runtime.BrowserOpenURL;
      window.runtime.BrowserOpenURL = (u) => { window.__t73Opened = u; };
      const a = document.createElement('a');
      a.href = 'https://example.com/t73-check';
      a.textContent = 'external';
      document.body.appendChild(a);
      a.click();
      a.remove();
      const out = window.__t73Opened;
      window.runtime.BrowserOpenURL = saved;
      return out;
    });
    check('外链交给 BrowserOpenURL（系统浏览器）', ext === 'https://example.com/t73-check', ext);

    const internal = await page.evaluate(() => {
      window.__t73Opened = null;
      window.__t73Clicked = false;
      const a = document.createElement('a');
      a.href = '#t73-internal';
      a.textContent = 'internal';
      a.addEventListener('click', (ev) => { window.__t73Clicked = true; ev.preventDefault(); });
      document.body.appendChild(a);
      a.click();
      a.remove();
      return { opened: window.__t73Opened, clicked: window.__t73Clicked };
    });
    check('内部锚点不被外链处理拦截', internal.opened === null && internal.clicked === true, internal);

    const drop = await page.evaluate(() => {
      const ev = new Event('drop', { bubbles: true, cancelable: true });
      window.dispatchEvent(ev);
      return ev.defaultPrevented;
    });
    check('文件拖放被阻止（defaultPrevented）', drop === true, drop);
    check('页面 0 未捕获异常 / console error', page.errors.length === 0, page.errors.slice(0, 3));
  },
},
// ---------- 17.4. 顶部 Tab 分区（长页面分屏）----------
{
  name: 'tabs',
  title: '顶部 Tab：7 个分区（设备/历史已拆开）、默认总览、切换显隐、日历归排期、跨 Tab 跳转自动切页、选择持久化',
  run: async (page, { check }) => {
    // 固定从「总览」开始（避免上一次运行残留 localStorage）
    await page.evaluate(() => {
      try { localStorage.removeItem('arbiter.mainTab'); } catch (e) { /* ignore */ }
      if (window.__applyMainTab) window.__applyMainTab('overview', false);
    });
    check('渲染 7 个分区 Tab', await page.evaluate(() => document.querySelectorAll('#mainTabs [data-tab-btn]').length === 7));
    check('默认选中「总览」', await page.evaluate(() => {
      const on = document.querySelector('#mainTabs [data-tab-btn].on');
      return !!on && on.dataset.tabBtn === 'overview' && on.getAttribute('aria-selected') === 'true';
    }));
    check('总览显示状态卡与趋势，任务/排期/自动化/设备分区隐藏', await page.evaluate(() => {
      const vis = (id) => { const el = document.getElementById(id); return !!el && el.hidden === false; };
      const hid = (id) => { const el = document.getElementById(id); return !!el && el.hidden === true; };
      return vis('trendCard') && vis('foldLeases') && hid('foldPreempted') && hid('forecastCard') &&
        hid('tokenCard') && hid('cpuCard');
    }));
    await page.click('#mainTabs [data-tab-btn="tasks"]');
    check('切到「任务」：让路中断/外部占用显示，总览隐藏', await page.evaluate(() => {
      const vis = (id) => { const el = document.getElementById(id); return !!el && el.hidden === false; };
      return vis('foldPreempted') && vis('foreignSection') && document.getElementById('trendCard').hidden === true;
    }));
    await page.click('#mainTabs [data-tab-btn="schedule"]');
    check('切到「排期」：未来排期 + 日历/保留段显示', await page.evaluate(() => {
      const vis = (id) => { const el = document.getElementById(id); return !!el && el.hidden === false; };
      return vis('forecastCard') && vis('manageCards') && vis('foldSuggest');
    }));
    await page.click('#mainTabs [data-tab-btn="automation"]');
    check('切到「自动化」：令牌/签到/规则/新建任务显示', await page.evaluate(() => {
      const vis = (id) => { const el = document.getElementById(id); return !!el && el.hidden === false; };
      return vis('tokenCard') && vis('signinCard') && vis('rulesCard') && vis('newTaskCard');
    }));
    await page.click('#mainTabs [data-tab-btn="devices"]');
    check('切到「设备」：CPU 拓扑/设备显示，历史隐藏', await page.evaluate(() => {
      const vis = (id) => { const el = document.getElementById(id); return !!el && el.hidden === false; };
      const hid = (id) => { const el = document.getElementById(id); return !!el && el.hidden === true; };
      return vis('cpuCard') && vis('devicesCard') && hid('historySection');
    }));
    await page.click('#mainTabs [data-tab-btn="history"]');
    check('切到「历史」：历史显示，CPU/设备隐藏', await page.evaluate(() => {
      const vis = (id) => { const el = document.getElementById(id); return !!el && el.hidden === false; };
      const hid = (id) => { const el = document.getElementById(id); return !!el && el.hidden === true; };
      return vis('historySection') && hid('cpuCard') && hid('devicesCard');
    }));
    await page.click('#mainTabs [data-tab-btn="localmodels"]');
    check('切到「本地模型」：面板显示，其它分区隐藏', await page.evaluate(() => {
      const vis = (sel) => { const el = document.querySelector(sel); return !!el && el.hidden === false; };
      const hid = (sel) => { const el = document.querySelector(sel); return !!el && el.hidden === true; };
      return vis('[data-tab="localmodels"]') && vis('#lmModels') && hid('#historySection') && hid('#trendCard');
    }));
    await page.click('#mainTabs [data-tab-btn="history"]');
    check('选择已持久化到 localStorage', await page.evaluate(() => localStorage.getItem('arbiter.mainTab') === 'history'));
    // 跨 Tab 跳转：从排期页对「待批准」（总览）调用 scrollIntoView，应自动切回总览
    await page.click('#mainTabs [data-tab-btn="schedule"]');
    await page.evaluate(() => { const el = document.getElementById('foldPending'); if (el) el.scrollIntoView(); });
    await sleep(250);
    check('跨 Tab 跳转自动切到目标分区（去批准 → 总览）', await page.evaluate(() => {
      const on = document.querySelector('#mainTabs [data-tab-btn].on');
      return !!on && on.dataset.tabBtn === 'overview' && document.getElementById('foldPending').hidden === false;
    }));
    check('页面 0 未捕获异常 / console error', page.errors.length === 0, page.errors.slice(0, 3));
  },
},
// ---------- 17.5. T47 P/E 分组显示（纯视觉，不改编号）----------
{
  name: 't47-pe-group',
  title: 'CPU 拓扑 P/E 分组：默认系统顺序 → P 组前置 → 编号不变 → 再点恢复 → localStorage 持久化',
  state: () => {
    const s = baseState();
    s.settings = Object.assign({}, s.settings, {
      cpuReservedCores: [], cpuReservedThreads: false, cpuPlacementStrategy: '', cpuAffinityAuto: false,
    });
    s.cpuTopology = {
      logicalCores: 4, physicalCores: 4, groupCount: 1,
      groups: [{ index: 0, logicalCores: 4, usableCores: 4 }],
      hasSmt: false, hasEfficiencyClasses: true, allowedMask: '0xf',
      detectedBy: 'fixture', strategy: 'balanced-stagger', reservedCores: [], reservedThreads: false,
      affinityAuto: false, utilSource: 'avg30s',
      cores: [
        { index: 0, group: 0, physId: 0, coreId: 0, class: 'E', siblings: [], usable: true, reserved: false, excludedReason: '', utilPctAvg30s: 5 },
        { index: 1, group: 0, physId: 1, coreId: 1, class: 'P', siblings: [], usable: true, reserved: false, excludedReason: '', utilPctAvg30s: 10 },
        { index: 2, group: 0, physId: 2, coreId: 2, class: 'E', siblings: [], usable: true, reserved: false, excludedReason: '', utilPctAvg30s: 6 },
        { index: 3, group: 0, physId: 3, coreId: 3, class: 'P', siblings: [], usable: true, reserved: false, excludedReason: '', utilPctAvg30s: 12 },
      ],
      placement: { strategy: 'balanced-stagger', suggestedCores: [1], mask: '0x2', reasons: ['fixture'], confidence: 1 },
    };
    return s;
  },
  run: async (page, { check }) => {
    const physOrder = () => page.evaluate(() => Array.from(document.querySelectorAll('#cpuTopoRows .cpu-phys')).map((el) => el.dataset.phys));
    const idxOrder = () => page.evaluate(() => Array.from(document.querySelectorAll('#cpuTopoRows [data-cpu-index]')).map((el) => el.dataset.cpuIndex));
    check('默认按系统顺序（E,P,E,P 物理核）', JSON.stringify(await physOrder()) === JSON.stringify(['0', '1', '2', '3']));
    check('有 P/E 差异时显示分组按钮且默认关闭', await page.evaluate(() => {
      const b = document.getElementById('cpuGroupPE');
      return !!b && b.hidden === false && b.getAttribute('aria-pressed') === 'false' && b.textContent.indexOf('P/E') >= 0;
    }));
    await page.click('#cpuGroupPE');
    check('分组后 P 核组前置（phys 1,3 → 0,2）', JSON.stringify(await physOrder()) === JSON.stringify(['1', '3', '0', '2']));
    const idxAfter = (await idxOrder()).slice().sort((a, b) => Number(a) - Number(b));
    check('分组不改变编号集合（仍是 #0..#3，只是 DOM 顺序变）', JSON.stringify(idxAfter) === JSON.stringify(['0', '1', '2', '3']));
    check('按钮变为「按系统顺序」且 aria-pressed=true', await page.evaluate(() => {
      const b = document.getElementById('cpuGroupPE');
      return b.getAttribute('aria-pressed') === 'true' && b.textContent.indexOf('系统顺序') >= 0;
    }));
    check('选择已持久化到 localStorage', await page.evaluate(() => localStorage.getItem('arbiter.cpuGroupPE') === '1'));
    await page.click('#cpuGroupPE');
    check('再点恢复系统顺序', JSON.stringify(await physOrder()) === JSON.stringify(['0', '1', '2', '3']));
    check('恢复后 localStorage=0', await page.evaluate(() => localStorage.getItem('arbiter.cpuGroupPE') === '0'));
    check('页面 0 未捕获异常 / console error', page.errors.length === 0, page.errors.slice(0, 3));
  },
},
// ---------- 18. T47 CPU 拓扑降级（老服务端 / 探针不提供拓扑）----------
  {
    name: 't47-cpu-degraded',
    title: 'CPU 拓扑降级：state 无 cpuTopology 时显示「拓扑不可用」，隐藏主体、不影响其它卡片',
    run: async (page, { check }) => {
      check('无拓扑数据时显示「拓扑不可用」', (await page.text('#cpuTopoEmpty')).indexOf('拓扑不可用') >= 0,
        await page.text('#cpuTopoEmpty'));
      check('空态隐藏拓扑主体', await page.evaluate(() => document.getElementById('cpuTopoBody').hidden === true));
      check('卡片标记为空态（不撑坏布局）', await page.evaluate(() => {
        const card = document.getElementById('cpuCard');
        return !!card && card.dataset.state === 'empty';
      }));
      check('四张状态卡仍正常渲染（不互相影响）', await page.evaluate(() => ['vramFree', 'ramFree', 'cpu', 'week']
        .every((id) => { const el = document.getElementById(id); return !!el && !!el.textContent && el.textContent !== '—'; })));
      check('页面 0 未捕获异常 / console error', page.errors.length === 0, page.errors.slice(0, 3));
    },
  },
  {
    name: 't48-devices',
    title: 'T48 设备事实：GPU 独显/核显+温度功耗、磁盘低空间、电源/网络/会话/虚拟化/安全、警告逐条、旧服务端空态',
    state: () => t48DevicesState(),
    run: async (page, { check }) => {
      check('设备卡标记为有数据', await page.evaluate(() => {
        const card = document.getElementById('devicesCard');
        return !!card && card.dataset.state === 'ok';
      }));
      check('有数据时不显示空态', await page.evaluate(() => {
        const empty = document.getElementById('devicesEmpty');
        const body = document.getElementById('devicesBody');
        return !!empty && !!body && empty.hidden === true && body.hidden === false;
      }));
      const gpuText = await page.text('#devGpuList');
      check('GPU 列表含 NVIDIA 独显与 Intel 核显', gpuText.indexOf('RTX 5090') >= 0 && gpuText.indexOf('Intel') >= 0, gpuText);
      check('GPU 标出独显/核显标签', gpuText.indexOf('独显') >= 0 && gpuText.indexOf('核显') >= 0, gpuText);
      check('GPU 显示显存/温度/功耗', gpuText.indexOf('GB') >= 0 && gpuText.indexOf('温度 51') >= 0 && gpuText.indexOf('功耗') >= 0, gpuText);
      check('同型号重复适配器只列一次并提示', (gpuText.match(/RTX 5090/g) || []).length === 1 && gpuText.indexOf('重复适配器') >= 0, gpuText);
      const diskText = await page.text('#devDiskList');
      check('磁盘列表含低空间盘', diskText.indexOf('D:') >= 0 && diskText.indexOf('低空间') >= 0, diskText);
      check('低空间行用危险色 class（不写死颜色）',
        await page.evaluate(() => !!document.querySelector('#devDiskList .dev-danger')));
      const powerText = await page.text('#devPower');
      check('电源：电池供电/电量/节电模式', powerText.indexOf('电池供电') >= 0 && powerText.indexOf('20%') >= 0 &&
        powerText.indexOf('节电模式') >= 0, powerText);
      const netText = await page.text('#devNetwork');
      check('网络：计量与 VPN 接口有标签', netText.indexOf('WLAN') >= 0 && netText.indexOf('计量') >= 0 &&
        netText.indexOf('VPN') >= 0 && netText.indexOf('Tailscale') >= 0, netText);
      const sessText = await page.text('#devSession');
      check('会话：锁屏/本地/空闲秒数', sessText.indexOf('已锁屏') >= 0 && sessText.indexOf('本地会话') >= 0 &&
        sessText.indexOf('空闲 3 秒') >= 0, sessText);
      const virtText = await page.text('#devVirtualization');
      check('虚拟化：VT/Hyper-V/WHPX/WSL 四行', virtText.indexOf('固件虚拟化') >= 0 && virtText.indexOf('Hyper-V') >= 0 &&
        virtText.indexOf('WHPX') >= 0 && virtText.indexOf('WSL') >= 0, virtText);
      const secText = await page.text('#devSecurity');
      check('安全：Defender/WU/待重启', secText.indexOf('Defender 未扫描') >= 0 && secText.indexOf('实时保护') >= 0 &&
        secText.indexOf('有待重启的更新') >= 0, secText);
      const audioText = await page.text('#devAudio');
      check('音频不可用时显示「不可用」而不是 0 个会话', audioText.indexOf('不可用') >= 0, audioText);
      const warnText = await page.text('#devicesWarnings');
      check('警告逐条显示（6 条）',
        await page.evaluate(() => document.querySelectorAll('#devicesWarnings .dev-warn').length === 6));
      check('警告文案走 i18n（含参数替换）', warnText.indexOf('任务目标盘 D:') >= 0 &&
        warnText.indexOf('1.9%') >= 0, warnText);
      check('critical 警告有独立样式 class',
        await page.evaluate(() => !!document.querySelector('#devicesWarnings .dev-warn.critical')));
      check('meta 显示采样耗时', (await page.text('#devicesMeta')).indexOf('73 ms') >= 0, await page.text('#devicesMeta'));

          // 硬件明细：GPU 逐卡 / 磁盘容量 / 内存提交 / 网络与磁盘 I/O / 电源
    const detail = await page.evaluate(() => ({
      gpuTiles: document.querySelectorAll('#devGpuCards .dev-tile').length,
      gpuText: document.getElementById('devGpuCards').textContent,
      diskTiles: document.querySelectorAll('#devDiskCards .dev-tile').length,
      diskText: document.getElementById('devDiskCards').textContent,
      memText: document.getElementById('devMemCards').textContent,
      netText: document.getElementById('devNetCards').textContent,
      powerText: document.getElementById('devPowerCards').textContent,
      bars: document.querySelectorAll('.dev-block .dev-bar').length,
    }));
    check('GPU 明细逐卡渲染（2 张，重复适配器不算）', detail.gpuTiles === 2 && detail.gpuText.indexOf('RTX 5090') >= 0 && detail.gpuText.indexOf('Intel') >= 0, detail.gpuText);
    check('GPU 明细含显存条/温度/功耗/利用率', detail.gpuText.indexOf('显存已用') >= 0 && detail.gpuText.indexOf('温度') >= 0 && detail.gpuText.indexOf('功耗') >= 0 && detail.gpuText.indexOf('利用率') >= 0, detail.gpuText);
    check('磁盘明细逐盘渲染（C:/D:）+ 已用/可用 + 磁盘速率', detail.diskTiles >= 2 && detail.diskText.indexOf('C:') >= 0 && detail.diskText.indexOf('D:') >= 0 && detail.diskText.indexOf('已用') >= 0 && detail.diskText.indexOf('磁盘 读') >= 0, detail.diskText);
    check('内存明细含物理内存/提交内存/页面文件', detail.memText.indexOf('物理内存') >= 0 && detail.memText.indexOf('提交内存') >= 0 && detail.memText.indexOf('页面文件') >= 0, detail.memText);
    check('网络明细含实时速率/接口标签', detail.netText.indexOf('网络 下行') >= 0 && detail.netText.indexOf('WLAN') >= 0 && detail.netText.indexOf('VPN') >= 0, detail.netText);
    check('电源明细含电量/AC/放电中', detail.powerText.indexOf('电量') >= 0 && detail.powerText.indexOf('交流电') >= 0 && detail.powerText.indexOf('放电中') >= 0, detail.powerText);
    check('明细区有进度条（显存/磁盘/内存/电池）', detail.bars >= 4, detail.bars);
    check('每个明细都与对应说明在同一模块内', await page.evaluate(() => {
      const same = (detailId, listId) => {
        const d = document.getElementById(detailId), l = listId ? document.getElementById(listId) : null;
        if (!d) return false;
        const blk = d.closest('.dev-block');
        return !!blk && (!l || blk === l.closest('.dev-block'));
      };
      return same('devGpuCards', 'devGpuList') && same('devDiskCards', 'devDiskList') &&
        same('devPowerCards', 'devPower') && same('devNetCards', 'devNetwork') && same('devMemCards', null);
    }));
    check('内存模块标题与明细在一起', await page.evaluate(() => {
      const box = document.getElementById('devMemCards');
      const blk = box && box.closest('.dev-block');
      return !!blk && blk.textContent.indexOf('内存与提交') >= 0;
    }));

// 旧服务端 / 非 Windows：state 里没有 devices → 整卡显示「不可用」，不留假 0，也不影响其它卡片。
      await page.evaluate(() => {
        const next = JSON.parse(JSON.stringify(window.__stubState || {}));
        delete next.devices;
        window.__stubReset(next);
      });
      const emptyOk = await page.waitFor(() => {
        const card = document.getElementById('devicesCard');
        return !!card && card.dataset.state === 'empty';
      }, 8000);
      check('旧服务端无 devices 字段时降级为空态', emptyOk);
      check('空态显示「不可用」而不是 0', (await page.text('#devicesEmpty')).indexOf('不可用') >= 0,
        await page.text('#devicesEmpty'));
      check('空态隐藏设备主体', await page.evaluate(() => document.getElementById('devicesBody').hidden === true));
      check('其它状态卡不受影响', await page.evaluate(() => ['vramFree', 'ramFree', 'cpu', 'week']
        .every((id) => { const el = document.getElementById(id); return !!el && !!el.textContent && el.textContent !== '—'; })));
      check('页面 0 未捕获异常 / console error', page.errors.length === 0, page.errors.slice(0, 3));
    },
  },
  {
    name: 't22-preempt',
    title: '让路中断快照 / 恢复入口 / P-1 强杀三层确认（密码换令牌 + 令牌复用 + guard 卡片）',
    handlers: {
      // guard 已启用；密码正确才换到短时令牌，错误密码按真实后端返回 bad_password。
      GetForceKillGuard: function () {
        return JSON.stringify({ enabled: true, configured: true, lockedSeconds: 0 });
      },
      PreemptAuth: function (pw) {
        if (pw !== 'correct-pass') {
          return JSON.stringify({ ok: false, error: 'bad_password', detail: '密码错误' });
        }
        return JSON.stringify({ ok: true, token: 'tok-abc-123', expiresAt: '2099-01-01T00:00:00' });
      },
    },
    state: t22PreemptState,
    run: async (page, { check }) => {
      // 1) 让路中断折叠区 + 中断快照（强杀结果 / 进程树 / 重排队时间）
      const fold = await page.evaluate(() => ({
        exists: !!document.getElementById('foldPreempted'),
        title: document.getElementById('foldPreemptedTitle').textContent,
        rows: Array.from(document.querySelectorAll('#preempted tr')).map((tr) => tr.textContent),
      }));
      check('让路中断折叠区存在', fold.exists);
      check('折叠标题带数量（1）', fold.title === '让路中断（1）', fold.title);
      check(
        '快照行展示强杀数量 + 进程树',
        fold.rows.length === 1 && /已强制终止 2 个进程/.test(fold.rows[0]) && /根进程 5000/.test(fold.rows[0]),
        fold.rows
      );

      // 2) 恢复按钮 → App.ResumeTask(task-pre)
      await page.clearStubCalls();
      await page.evaluate(() => document.querySelector('#preempted [data-resume]').click());
      await sleep(250);
      const resumeCalls = await page.stubCalls('ResumeTask');
      check(
        '点恢复调用 App.ResumeTask(task-pre)',
        resumeCalls.length >= 1 && resumeCalls[resumeCalls.length - 1].args[0] === 'task-pre',
        resumeCalls
      );

      // 3) guard 已启用：租约行出现可用的强制终止按钮（未启用时会 disabled，见 17b 场景）
      const fkBtn = await page.evaluate(() => {
        const b = document.querySelector('#leases [data-forcekill]');
        return b ? { taskId: b.dataset.forcekill, lease: b.dataset.lease, text: b.textContent, disabled: b.disabled } : null;
      });
      check('guard 启用时租约行出现可用的强制终止按钮', !!fkBtn && fkBtn.text === '强制终止' && fkBtn.lease === 'lease-holder' && fkBtn.disabled === false, fkBtn);
      check('租约行出现「让路超时」徽标', (await page.text('#leases')).indexOf('让路超时') >= 0);

      // 4) 二次确认第一层：取消 → 不调用绑定
      await page.clearStubCalls();
      await page.evaluate(() => document.querySelector('#leases [data-forcekill]').click());
      const dlg1 = await confirmDialog(page);
      check('第一次确认说清「仅 P-1」与破坏性', dlg1.title.indexOf('P-1') >= 0 && dlg1.body.indexOf('破坏性') >= 0, dlg1);
      await page.click('#dlgCancel');
      await sleep(150);
      check('第一次取消后不调用 ForceKillTask', (await page.stubCalls('ForceKillTask')).length === 0);

      // 5) 第二层确认不可撤销 → 进入第三层密码（错误密码就地报错、不关闭、不发强杀请求）
      await page.evaluate(() => document.querySelector('#leases [data-forcekill]').click());
      await confirmDialog(page);
      await page.click('#dlgOk');
      const dlg2 = await confirmDialog(page);
      check('第二次确认说明不可撤销', dlg2.body.indexOf('不可撤销') >= 0, dlg2);
      await page.click('#dlgOk');
      const pw1 = await pwDialog(page);
      check('第三层：单密码框出现（改密双框隐藏）', pw1.oneVisible === true && pw1.oldHidden === true && pw1.newHidden === true, pw1);
      check('密码弹窗标题/正文说明 5 分钟解锁', pw1.title.indexOf('强杀密码') >= 0 && pw1.body.indexOf('5 分钟') >= 0, pw1);
      await page.type('#pwOne', 'wrong-pass');
      await page.click('#pwOk');
      await sleep(300);
      const authCalls = await page.stubCalls('PreemptAuth');
      check('错误密码会调用 PreemptAuth(wrong-pass)', authCalls.length === 1 && authCalls[0].args[0] === 'wrong-pass', authCalls);
      const pwErr = await page.evaluate(() => ({
        hidden: document.getElementById('pwMask').hidden,
        msg: document.getElementById('pwMsg').textContent,
        val: document.getElementById('pwOne').value,
      }));
      check('bad_password：弹窗不关、显示密码错误、清空输入', pwErr.hidden === false && pwErr.msg.indexOf('密码错误') >= 0 && pwErr.val === '', pwErr);
      check('密码错误时不发强制终止请求', (await page.stubCalls('ForceKillTask')).length === 0);

      // 6) 正确密码 → 换 token → ForceKillTask 带 token 调用
      await page.type('#pwOne', 'correct-pass');
      await page.click('#pwOk');
      await sleep(400);
      const okAuth = await page.stubCalls('PreemptAuth');
      check('正确密码调用 PreemptAuth(correct-pass)', okAuth.length === 2 && okAuth[1].args[0] === 'correct-pass', okAuth);
      const calls = await page.stubCalls('ForceKillTask');
      check(
        'ForceKillTask 四参（含短时令牌 tok-abc-123）',
        calls.length === 1 && calls[0].args.join(',') === 'task-holder,lease-holder,task-p1,tok-abc-123',
        calls
      );
      check('成功后密码弹窗关闭', await page.evaluate(() => document.getElementById('pwMask').hidden === true));

      // 7) 本会话令牌复用：5 分钟内再强杀不用重输密码
      await page.evaluate(() => document.querySelector('#leases [data-forcekill]').click());
      await confirmDialog(page);
      await page.click('#dlgOk');
      await confirmDialog(page);
      await page.click('#dlgOk');
      await sleep(400);
      check('令牌复用：第二次强杀不再弹密码框', await page.evaluate(() => document.getElementById('pwMask').hidden === true));
      const calls2 = await page.stubCalls('ForceKillTask');
      check('令牌复用：第二次仍带同一令牌', calls2.length === 2 && calls2[1].args[3] === 'tok-abc-123', calls2);
      check('PreemptAuth 没有被重复调用（token 有效）', (await page.stubCalls('PreemptAuth')).length === 2);

      // 8) 设置 → 资源与准入：guard 卡片渲染（已启用态）
      await page.click('#settingsOpen');
      await page.waitFor(() => document.getElementById('settingsMask').hidden === false, 4000);
      await page.click('#setNavResource');
      await sleep(300);
      const card = await page.evaluate(() => {
        const pill = document.getElementById('setForceKillStatus');
        const enable = document.getElementById('setForceKillEnable');
        const change = document.getElementById('setForceKillChange');
        const disable = document.getElementById('setForceKillDisable');
        const box = document.getElementById('setCardForceKill');
        return {
          pill: pill ? pill.textContent : '',
          enableHidden: enable ? enable.hidden : null,
          changeDisabled: change ? change.disabled : null,
          disableHidden: disable ? disable.hidden : null,
          risk: box ? box.textContent : '',
        };
      });
      check('guard 卡片：状态=已启用', card.pill === '已启用', card);
      check('guard 卡片：启用按钮隐藏 / 关闭按钮可见 / 改密可用', card.enableHidden === true && card.disableHidden === false && card.changeDisabled === false, card);
      check('guard 卡片：写清不可撤销的风险', card.risk.indexOf('不可撤销') >= 0, card.risk.slice(0, 100));
      check('页面 0 未捕获异常 / console error', page.errors.length === 0, page.errors.slice(0, 3));
    },
  },

  {
    name: 't22-force-kill-off',
    title: '强杀 guard 默认关：租约行按钮禁用、设置卡片未启用、启用流程弹密码框',
    state: t22PreemptState,
    run: async (page, { check }) => {
      // 1) stub 默认 guard 关：按钮存在但禁用并带提示，点击不触发任何强杀/解锁调用
      const btn = await page.evaluate(() => {
        const b = document.querySelector('#leases [data-forcekill]');
        return b ? { disabled: b.disabled, title: b.getAttribute('title'), text: b.textContent } : null;
      });
      check('guard 未启用：按钮禁用并带提示', !!btn && btn.disabled === true && (btn.title || '').indexOf('未启用') >= 0, btn);
      await page.clearStubCalls();
      await page.evaluate(() => {
        const b = document.querySelector('#leases [data-forcekill]');
        if (b) b.click();
      });
      await sleep(200);
      check(
        'guard 未启用：点击禁用按钮不调用 ForceKillTask / PreemptAuth',
        (await page.stubCalls('ForceKillTask')).length === 0 && (await page.stubCalls('PreemptAuth')).length === 0
      );

      // 2) 设置卡片：未启用 + 默认关闭/风险说明 + 启用/改密/关闭按钮可见性
      await page.click('#settingsOpen');
      await page.waitFor(() => document.getElementById('settingsMask').hidden === false, 4000);
      await page.click('#setNavResource');
      await sleep(300);
      const card = await page.evaluate(() => {
        const pill = document.getElementById('setForceKillStatus');
        const enable = document.getElementById('setForceKillEnable');
        const change = document.getElementById('setForceKillChange');
        const disable = document.getElementById('setForceKillDisable');
        const box = document.getElementById('setCardForceKill');
        return {
          pill: pill ? pill.textContent : '',
          enableHidden: enable ? enable.hidden : null,
          changeDisabled: change ? change.disabled : null,
          disableHidden: disable ? disable.hidden : null,
          risk: box ? box.textContent : '',
        };
      });
      check('默认关：卡片状态=未启用', card.pill === '未启用', card);
      check('默认关：启用按钮可见 / 改密禁用 / 关闭隐藏', card.enableHidden === false && card.changeDisabled === true && card.disableHidden === true, card);
      check(
        '默认关：说明默认关闭 + 风险（不可撤销 / 密码）',
        card.risk.indexOf('默认关闭') >= 0 && card.risk.indexOf('不可撤销') >= 0 && card.risk.indexOf('密码') >= 0,
        card.risk.slice(0, 140)
      );

      // 3) 点「启用…」→ 密码弹窗（首次启用 = 设置密码，单输入框 + 本机存储/不可找回提示）
      await page.evaluate(() => document.getElementById('setForceKillEnable').click());
      const pw = await pwDialog(page);
      check('首次启用：弹窗标题=设置强杀密码', pw.title === '设置强杀密码', pw.title);
      check('首次启用：单密码框（改密双框隐藏）', pw.oneVisible === true && pw.oldHidden === true && pw.newHidden === true, pw);
      check('首次启用：提示密码只存本机 / 不可找回', pw.body.indexOf('本机') >= 0 && pw.body.indexOf('不可找回') >= 0, pw.body);
      // 复审 B：首启抢注告警 —— 该密码将成为唯一凭据；若非本人操作要立即检查。
      check(
        '首次启用：警告「唯一凭据 / 其它程序调用」',
        pw.body.indexOf('唯一凭据') >= 0 && pw.body.indexOf('其它程序') >= 0,
        pw.body
      );
      // 空密码提交：客户端拦截，不调用服务端
      await page.click('#pwOk');
      await sleep(150);
      check('空密码提交被拦下（不发请求）', (await page.stubCalls('EnableForceKillGuard')).length === 0);
      // 取消 → 关闭弹窗
      await page.click('#pwCancel');
      await page.waitFor(() => document.getElementById('pwMask').hidden === true, 3000);
      check('取消密码框后关闭', await page.evaluate(() => document.getElementById('pwMask').hidden === true));
      check('页面 0 未捕获异常 / console error', page.errors.length === 0, page.errors.slice(0, 3));
    },
  },

  // ---------- 26. T43 通知渠道管理（设置 → 通知）----------
  {
    name: 't43-notify-channels',
    title: '通知渠道：列表/legacy 提示/启停即时保存参数/测试调用/新增 smtp 必填校验/编辑留空不改/发送记录/空态',
    state: () => {
      const s = baseState();
      // 2 条渠道：一条 smtp（启用、有免打扰、配置完整），一条 legacy 迁移（停用、配置不完整）。
      s.notifyChannels = [
        {
          id: 'ch-mail', type: 'smtp', name: '工作邮箱', enabled: true, minSeverity: 'warn',
          quietHours: { from: '23:00', to: '07:00', muteAll: false },
          configured: true, hint: 'smtp.example.com:587',
        },
        {
          id: 'serverchan-legacy', type: 'serverchan', name: '旧版微信推送', enabled: false, minSeverity: 'info',
          quietHours: { from: '', to: '', muteAll: false }, configured: false, hint: '',
        },
      ];
      // 发送记录：一条失败（带脱敏错误摘要）+ 一条成功，新的在前（与服务端一致）。
      s.notifyDeliveries = [
        { channelId: 'ch-mail', type: 'smtp', severity: 'warn', status: 'failed', attempts: 3,
          lastError: 'SMTP 连接失败', at: '2026-12-02T09:58:00' },
        { channelId: 'serverchan-legacy', type: 'serverchan', severity: 'info', status: 'sent', attempts: 1,
          at: '2026-12-02T09:40:00' },
      ];
      return s;
    },
    run: async (page, { check }) => {
      const parseArg = (call) => {
        try { return JSON.parse(call.args[0]); } catch (e) { return null; }
      };

      // 1) 打开设置 → 通知组 → 渠道列表（2 条；legacy 提示可见）
      await page.click('#settingsOpen');
      await page.waitFor(() => !document.getElementById('settingsMask').hidden, 4000);
      await page.click('#setNavNotify');
      await page.waitFor(() => document.querySelectorAll('#notifyChList .nch-row').length === 2, 6000);
      const rows = await page.evaluate(() => Array.from(document.querySelectorAll('#notifyChList .nch-row')).map((r) => ({
        id: r.getAttribute('data-ch-id'),
        text: r.textContent,
        off: r.classList.contains('off'),
      })));
      check('渠道列表渲染 2 行（stub ListNotifyChannels）', rows.length === 2, rows.map((r) => r.id));
      check('列表行含名称 / 类型 / 级别 / 免打扰 / 配置状态',
        rows[0].text.indexOf('工作邮箱') >= 0 && rows[0].text.indexOf('SMTP 邮件') >= 0 &&
        rows[0].text.indexOf('warn') >= 0 && rows[0].text.indexOf('23:00–07:00') >= 0 &&
        rows[0].text.indexOf('配置完整') >= 0,
        rows[0].text.slice(0, 200));
      check('未启用渠道行有 off / 已停用标记', rows[1].off === true && rows[1].text.indexOf('已停用') >= 0, rows[1].text.slice(0, 160));
      check('配置不完整的渠道显示「配置不完整」', rows[1].text.indexOf('配置不完整') >= 0);
      check('legacy 迁移提示可见', await page.evaluate(() => document.getElementById('notifyChLegacyHint').hidden === false));
      check('最近一次发送结果来自 /deliveries（失败 + 脱敏错误摘要）',
        rows[0].text.indexOf('最近发送：失败') >= 0 && rows[0].text.indexOf('SMTP 连接失败') >= 0,
        rows[0].text.slice(0, 220));

      // 2) 切换启用开关 → SaveNotifyChannel({id, enabled}) 即时保存
      await page.evaluate(() => {
        const box = document.querySelector('#notifyChList .nch-row[data-ch-id="ch-mail"] input[data-ch-act="toggle"]');
        box.click();
      });
      await page.waitFor(() => document.querySelector('#notifyChList .nch-row[data-ch-id="ch-mail"]').classList.contains('off'), 5000);
      const saveCalls = await page.stubCalls('SaveNotifyChannel');
      check('切换启用调 SaveNotifyChannel 1 次', saveCalls.length === 1, saveCalls.length);
      const toggleArg = saveCalls.length ? parseArg(saveCalls[0]) : null;
      check('启停参数 = {id, enabled:false}', !!toggleArg && toggleArg.id === 'ch-mail' && toggleArg.enabled === false, toggleArg);
      check('启停后行为 off（界面即时刷新）', await page.evaluate(() =>
        document.querySelector('#notifyChList .nch-row[data-ch-id="ch-mail"]').classList.contains('off')));

      // 3) 发送测试 → TestNotifyChannel(id) 被调用，显示成功
      await page.evaluate(() => {
        document.querySelector('#notifyChList .nch-row[data-ch-id="serverchan-legacy"] button[data-ch-act="test"]').click();
      });
      const testCalls = await page.stubCalls('TestNotifyChannel');
      check('点「发送测试」调 TestNotifyChannel 1 次', testCalls.length === 1, testCalls.length);
      check('测试参数是渠道 id', testCalls.length === 1 && testCalls[0].args[0] === 'serverchan-legacy', testCalls[0]);
      await page.waitFor(() => /测试消息已发出/.test(document.getElementById('notifyChMsg').textContent), 5000);
      check('测试成功提示（含渠道名）', /测试消息已发出/.test(await page.text('#notifyChMsg')));

      // 4) 新增渠道：弹窗 → 9 种类型 → 选 smtp → 必填校验拦下 → 填写后保存
      await page.click('#notifyChAdd');
      await page.waitFor(() => document.getElementById('notifyChMask').hidden === false, 3000);
      const typeOpts = await page.evaluate(() => Array.from(document.querySelectorAll('#notifyChType option')).map((o) => o.value));
      check('新增弹窗类型下拉 9 种（含华为 Push Kit）', typeOpts.length === 9 && typeOpts.indexOf('huaweipush') >= 0, typeOpts);
      check('类型说明文案随类型显示', (await page.text('#notifyChTypeDesc')).length > 0);
      // T44：选中华为 Push Kit → 琥珀色适用性提示 + 5 个字段（3 必填、2 个密钥）
      await page.setValue('#notifyChType', 'huaweipush');
      await page.waitFor(() => !!document.querySelector('#notifyChFields [data-ch-field="appid"]'), 3000);
      const hwFields = await page.evaluate(() => Array.from(document.querySelectorAll('#notifyChFields [data-ch-field]')).map((e) => e.getAttribute('data-ch-field')));
      check('华为 Push Kit 字段齐全（appid/appsecret/devicetoken/tokenurl/pushurl）',
        ['appid', 'appsecret', 'devicetoken', 'tokenurl', 'pushurl'].every((k) => hwFields.indexOf(k) >= 0), hwFields);
      check('华为适用性提示可见且含「纯血鸿蒙 / HarmonyOS 4」', await page.evaluate(() => {
        const el = document.getElementById('notifyChTypeWarn');
        return !!el && el.hidden === false && /纯血鸿蒙/.test(el.textContent) && /HarmonyOS 4/.test(el.textContent);
      }));
      check('华为 appSecret/deviceToken 渲染成 password 且不回显', await page.evaluate(() => {
        const a = document.querySelector('#notifyChFields [data-ch-field="appsecret"]');
        const d = document.querySelector('#notifyChFields [data-ch-field="devicetoken"]');
        return !!a && !!d && a.type === 'password' && d.type === 'password' && a.value === '' && d.value === '';
      }));
      check('华为 Push Kit 新建时启用开关默认关（用户显式打开）',
        await page.evaluate(() => document.getElementById('notifyChEnabled').checked === false));
      await page.setValue('#notifyChType', 'smtp');
      await page.waitFor(() => !!document.querySelector('#notifyChFields [data-ch-field="host"]'), 3000);
      check('切到其它类型后华为提示隐藏', await page.evaluate(() => document.getElementById('notifyChTypeWarn').hidden === true));
      check('切到其它类型后启用开关恢复默认开',
        await page.evaluate(() => document.getElementById('notifyChEnabled').checked === true));
      const smtpFields = await page.evaluate(() => Array.from(document.querySelectorAll('#notifyChFields [data-ch-field]')).map((e) => e.getAttribute('data-ch-field')));
      check('smtp 字段齐全（host/port/user/pass/from/to/tls）',
        ['host', 'port', 'user', 'pass', 'from', 'to', 'tls'].every((k) => smtpFields.indexOf(k) >= 0), smtpFields);
      check('密钥字段是 password 且不回显', await page.evaluate(() => {
        const el = document.querySelector('#notifyChFields [data-ch-field="pass"]');
        return !!el && el.type === 'password' && el.value === '';
      }));
      const saveBefore = (await page.stubCalls('SaveNotifyChannel')).length;
      await page.click('#notifyChDlgSave');
      await sleep(150);
      check('空必填字段保存被客户端拦下（不发请求）', (await page.stubCalls('SaveNotifyChannel')).length === saveBefore);
      check('必填错误提示可见', (await page.text('#notifyChDlgMsg')).length > 0 &&
        (await page.count('#notifyChFields .nch-field-bad')) >= 2,
        await page.text('#notifyChDlgMsg'));
      await page.setValue('#notifyChName', '新邮件渠道');
      await page.setValue('#notifyChFields [data-ch-field="host"]', 'smtp.example.com');
      await page.setValue('#notifyChFields [data-ch-field="to"]', 'me@example.com');
      await page.click('#notifyChDlgSave');
      await page.waitFor(() => document.getElementById('notifyChMask').hidden === true, 5000);
      const createCalls = (await page.stubCalls('SaveNotifyChannel')).filter((c) => {
        const b = parseArg(c);
        return b && b.type === 'smtp';
      });
      check('新增 smtp 保存调 SaveNotifyChannel（带 type/name/config）', createCalls.length === 1, createCalls.length);
      const createArg = createCalls.length ? parseArg(createCalls[0]) : null;
      check('新增参数：name / 类型 / config(host,to) / 无 id',
        !!createArg && createArg.name === '新邮件渠道' && createArg.type === 'smtp' &&
        createArg.config && createArg.config.host === 'smtp.example.com' &&
        createArg.config.to === 'me@example.com' && !createArg.id,
        createArg);
      check('新增时不传空密钥（config 里没有 pass）', !!createArg && !('pass' in (createArg.config || {})), createArg && createArg.config);
      check('新增后列表刷新为 3 条', await page.evaluate(() => document.querySelectorAll('#notifyChList .nch-row').length === 3));

      // 5) 编辑：类型锁定、非密钥字段留空=保持原值（不发送 config 键）、密钥 placeholder 提示
      await page.evaluate(() => {
        document.querySelector('#notifyChList .nch-row[data-ch-id="ch-mail"] button[data-ch-act="edit"]').click();
      });
      await page.waitFor(() => document.getElementById('notifyChMask').hidden === false, 3000);
      check('编辑时类型锁定', await page.evaluate(() => document.getElementById('notifyChType').disabled === true));
      check('编辑时密钥 placeholder 提示已配置/留空不改', await page.evaluate(() => {
        const el = document.querySelector('#notifyChFields [data-ch-field="pass"]');
        return !!el && /留空/.test(el.getAttribute('placeholder') || '');
      }), await page.evaluate(() => {
        const el = document.querySelector('#notifyChFields [data-ch-field="pass"]');
        return el ? el.getAttribute('placeholder') : null;
      }));
      await page.setValue('#notifyChName', '工作邮箱（改名）');
      const saveBeforeEdit = (await page.stubCalls('SaveNotifyChannel')).length;
      await page.click('#notifyChDlgSave');
      await page.waitFor(() => document.getElementById('notifyChMask').hidden === true, 5000);
      const editCalls = (await page.stubCalls('SaveNotifyChannel')).slice(saveBeforeEdit);
      const editArg = editCalls.length ? parseArg(editCalls[0]) : null;
      check('编辑保存带 id + 改名', !!editArg && editArg.id === 'ch-mail' && editArg.name === '工作邮箱（改名）', editArg);
      check('编辑时未填的配置不发送（config 为空 = 保持原值）',
        !!editArg && editArg.config && Object.keys(editArg.config).length === 0, editArg && editArg.config);

      // 6) 发送记录：展开 → 拉最近 20 条 → 显示状态 / 尝试次数 / 错误摘要
      await page.evaluate(() => { document.getElementById('notifyChDelivWrap').open = true; });
      await page.click('#notifyChDelivRefresh');
      await page.waitFor(() => document.querySelectorAll('#notifyChDelivList .nch-deliv-row').length >= 2, 5000);
      const delivCalls = await page.stubCalls('ListNotifyDeliveries');
      check('发送记录请求带上 limit=20', delivCalls.some((c) => Number(c.args[0]) === 20), delivCalls.map((c) => c.args));
      const delivText = await page.text('#notifyChDelivList');
      check('发送记录表头齐全（时间/来源/状态/标题/调用方/错误）',
        ['时间', '来源', '状态', '标题', '调用方', '错误摘要'].every((s) => delivText.indexOf(s) >= 0), delivText.slice(0, 200));
      check('发送记录渲染失败状态与脱敏错误摘要', delivText.indexOf('失败') >= 0 && delivText.indexOf('SMTP 连接失败') >= 0);
      check('发送记录空态在有条目时隐藏',
        await page.evaluate(() => document.getElementById('notifyChDelivEmpty').hidden === true));

      // 7) 删除：二次确认 → DeleteNotifyChannel(id)
      await page.evaluate(() => {
        document.querySelector('#notifyChList .nch-row[data-ch-id="serverchan-legacy"] button[data-ch-act="del"]').click();
      });
      await page.waitFor(() => document.getElementById('mask').hidden === false, 3000);
      check('删除先弹二次确认', (await page.text('#dlgBody')).indexOf('旧版微信推送') >= 0);
      await page.click('#dlgOk');
      await page.waitFor(() => (document.querySelectorAll('#notifyChList .nch-row').length === 2), 5000);
      const delCalls = await page.stubCalls('DeleteNotifyChannel');
      check('删除调 DeleteNotifyChannel(serverchan-legacy)', delCalls.length === 1 && delCalls[0].args[0] === 'serverchan-legacy', delCalls[0]);
      check('删除后列表剩 2 条', await page.evaluate(() => document.querySelectorAll('#notifyChList .nch-row').length === 2));

      // 8) 空态：stub 返回空列表 → 引导文案 + 说明「本机通知中心/Toast 始终可用」+ 添加入口
      await page.evaluate(() => { window.__stubState.notifyChannels = []; });
      await page.click('#setNavNotify');
      await page.waitFor(() => document.getElementById('notifyChEmpty').hidden === false, 5000);
      check('空态显示「还没有通知渠道」+ 添加引导', await page.evaluate(() => {
        const el = document.getElementById('notifyChEmpty');
        return !el.hidden && /还没有通知渠道/.test(el.textContent) && /添加一个/.test(el.textContent);
      }), await page.text('#notifyChEmpty'));
      check('空态下说明 Toast / 通知中心始终可用',
        (await page.text('#setCardNotifyChannels')).indexOf('始终可用') >= 0);
      await page.click('#notifyChEmptyAdd');
      await page.waitFor(() => document.getElementById('notifyChMask').hidden === false, 3000);
      check('空态「添加一个」打开同一个弹窗', await page.evaluate(() => document.getElementById('notifyChMask').hidden === false));
      await page.click('#notifyChDlgCancel');
      await page.waitFor(() => document.getElementById('notifyChMask').hidden === true, 3000);

      check('页面 0 未捕获异常 / console error', page.errors.length === 0, page.errors.slice(0, 3));
    },
  },

  // ---------- 27. T89 未来排期（两层可视化）----------
  // 覆盖：三态切换（已设定/预计/全部）、窗口带五类底色、fixed 实色 vs projected 虚线斜纹、
  // 来源徽标 / 预计徽标 / 置信度徽标、earliest–latest 区间条、优先级色、当前时间线、
  // 详情（精确/预计时间、窗口、阻塞原因中文映射、理由、时长来源）、去批准定位、
  // 天数切换、空态 / 端点错误降级 / 自动恢复、i18n、深色主题 token、窄屏不溢出。
  // 后端 T88 的 GET /api/schedule/forecast 还没合入时，前端走桌面绑定
  // GetScheduleForecast（headless 用 stub handler 模拟）；真实桌面端没有该绑定且没有
  // 同源 HTTP 时整卡降级为「排期预测暂不可用」，其它区块不受影响。
  {
    name: 't89-schedule-forecast',
    title: '未来排期：三态/窗口带/fixed 实色 vs projected 虚线/置信度/区间条/详情/去批准/降级/i18n/主题/窄屏',
    handlers: {
      GetScheduleForecast: function (days) {
        var mode = window.__t89mode || 'full';
        var d = Number(days) || 7;
        var now = new Date();
        var p = function (n) { return (n < 10 ? '0' : '') + n; };
        // T88 真实契约：本地 naive ISO8601，不带时区偏移（docs/SCHEDULE-FORECAST.md §2.1）。
        var iso = function (offset, h, m) {
          var dt = new Date(now.getFullYear(), now.getMonth(), now.getDate() + offset, h, m, 0);
          return dt.getFullYear() + '-' + p(dt.getMonth() + 1) + '-' + p(dt.getDate()) +
            'T' + p(dt.getHours()) + ':' + p(dt.getMinutes()) + ':00';
        };
        if (mode === 'error') return JSON.stringify({ error: 'not_found', detail: '404 Not Found' });
        if (mode === 'empty') {
          return JSON.stringify({
            ok: true, generatedAt: iso(0, 8, 0), days: d,
            horizonStart: iso(0, 8, 0), horizonEnd: iso(d, 8, 0),
            fixed: [], projected: [], windows: [], conflicts: [],
            summary: { fixed: 0, projected: 0, scheduled: 0, blocked: 0, byConfidence: {}, byReason: {} },
          });
        }
        return JSON.stringify({
          ok: true,
          generatedAt: iso(0, 8, 0),
          days: d,
          horizonStart: iso(0, 8, 0),
          horizonEnd: iso(d, 8, 0),
          fixed: [
            { id: 'f-class', kind: 'calendar', title: '高等代数', start: iso(0, 8, 0), end: iso(0, 9, 40), sourceId: 'c1', editable: true, confidence: 'exact' },
            { id: 'f-signin', kind: 'signin', title: '早间签到', start: iso(0, 7, 20), end: iso(0, 7, 40), sourceId: 'signin-1', editable: false, confidence: 'exact' },
            { id: 'f-resv', kind: 'window', title: '晚自习保留', start: iso(0, 19, 0), end: iso(0, 22, 0), sourceId: 'r1', editable: true, confidence: 'exact' },
            { id: 'f-away', kind: 'away', title: '社团活动', start: iso(1, 14, 0), end: iso(1, 15, 0), sourceId: 'aw1', editable: true, confidence: 'exact' },
            // 规则触发时刻没有 end（T88 明确允许省略）——UI 必须按 30 分钟兜底画出来。
            { id: 'f-rule', kind: 'rule', title: '每日备份规则', start: iso(0, 20, 0), sourceId: 'r-rule', editable: false, confidence: 'exact' },
          ],
          projected: [
            { taskId: 'Daily-All', title: 'Daily-All', priority: 'P1', tier: 'P1', estimatedStart: iso(0, 10, 0), estimatedEnd: iso(0, 12, 0), earliestStart: iso(0, 9, 30), latestStart: iso(0, 11, 0), confidence: 'high', blockedBy: [], reasons: ['耗时依据：历史实测样本 5 条'], durationMin: 120, assumedDuration: 'history' },
            { taskId: 'pending2', title: '待批准任务 2', priority: 'P0', tier: 'P0', estimatedStart: iso(0, 13, 0), estimatedEnd: iso(0, 14, 30), earliestStart: iso(0, 12, 30), latestStart: iso(0, 15, 0), confidence: 'medium', blockedBy: ['pending_approval'], reasons: ['任务待批准'], durationMin: 90, assumedDuration: 'fallback' },
            // 已排上的任务也可以带 blockedBy（T88 §3.3：语义是「为什么不是现在」）。
            { taskId: 'task-gpu', title: '训练任务', priority: 'P3', tier: 'P3', estimatedStart: iso(1, 10, 0), estimatedEnd: iso(1, 11, 30), earliestStart: iso(1, 9, 0), latestStart: iso(1, 12, 0), confidence: 'low', blockedBy: ['resource_conflict'], reasons: ['资源槽位被高优先级任务占用'], durationMin: 90, assumedDuration: 'fallback' },
            // estimatedStart 为空 = 预测区间内排不上（单独列在「排不上」区）。
            { taskId: 'task-dep', title: '等待前驱任务', priority: 'P2', tier: 'P2', earliestStart: iso(1, 9, 0), latestStart: iso(3, 18, 0), confidence: 'low', blockedBy: ['dependency_blocked', 'insufficient_history'], reasons: ['依赖未完成', '历史样本不足'], durationMin: 30, assumedDuration: 'fallback' },
          ],
          windows: [
            { type: 'free', start: iso(0, 0, 0), end: iso(0, 7, 0), title: '谷时' },
            { type: 'signin', start: iso(0, 7, 20), end: iso(0, 7, 40), title: '签到窗口' },
            { type: 'class', start: iso(0, 8, 0), end: iso(0, 9, 40), title: '高等代数' },
            { type: 'away', start: iso(0, 14, 0), end: iso(0, 15, 0), title: '社团活动' },
            { type: 'reserved', start: iso(0, 19, 0), end: iso(0, 22, 0), title: '晚自习保留' },
          ],
          conflicts: [
            { kind: 'rule_in_reserved', start: iso(0, 20, 0), sources: ['r-rule', 'r1'], message: '规则「每日备份规则」触发时刻落在保留段「晚自习保留」内' },
          ],
          summary: {
            fixed: 5, projected: 4, scheduled: 3, blocked: 1,
            byConfidence: { high: 1, medium: 1, low: 2 },
            byReason: { pending_approval: 1, dependency_blocked: 1, resource_conflict: 1, window_wait: 0, signin_window: 0, insufficient_history: 1 },
            freeMinutes: 5000, reservedMinutes: 1260, signinMinutes: 140, classMinutes: 100,
          },
        });
      },
    },
    run: async (page, { check }) => {
      await page.evaluate(() => { if (window.__applyMainTab) window.__applyMainTab('schedule', false); });
    // 等预测渲染完（默认全部模式：5 个已设定 + 3 个已排预计 = 8 个块；另 1 项排不上）
      await page.waitFor(() => {
        const card = document.getElementById('forecastCard');
        const blocks = document.querySelectorAll('#fcGrid .fc-blk');
        const unsched = document.querySelectorAll('#fcUnscheduled .fc-unsched-row');
        return !!card && card.getAttribute('data-state') === 'ok' && blocks.length >= 8 && unsched.length === 1;
      }, 10000);
      check('未来排期卡渲染成功（data-state=ok）', await page.evaluate(() => document.getElementById('forecastCard').getAttribute('data-state') === 'ok'));
      check('时间轴按 horizon 自然日列数出列（7 天从 08:00 起 → 8 列）', (await page.count('#fcGrid .fc-day')) === 8, await page.count('#fcGrid .fc-day'));
      check('已设定块 5 个（含无 end 的规则触发）/ 已排预计块 3 个',
        (await page.count('#fcGrid .fc-blk.fixed')) === 5 && (await page.count('#fcGrid .fc-blk.projected')) === 3,
        { fixed: await page.count('#fcGrid .fc-blk.fixed'), projected: await page.count('#fcGrid .fc-blk.projected') });
      check('预测区间内排不上的任务单独列出（1 项）',
        (await page.count('#fcUnscheduled .fc-unsched-row')) === 1, await page.text('#fcUnscheduled'));

      // 窗口带：上课 / 保留 / 签到 / 日程 / 可用五类底色都渲染
      const winCounts = await page.evaluate(() => {
        const out = {};
        ['class', 'reserved', 'signin', 'away', 'free'].forEach((t) => {
          out[t] = document.querySelectorAll('#fcGrid .fc-win.win-' + t).length;
        });
        return out;
      });
      check('窗口带五类（上课/保留/签到/日程/可用）都渲染',
        Object.keys(winCounts).every((k) => winCounts[k] > 0), winCounts);
      check('窗口按层叠放（free → away → class → signin → reserved，后者在上）', await page.evaluate(() => {
        const types = Array.from(document.querySelectorAll('#fcGrid .fc-day[data-fcday="0"] .fc-win'))
          .map((el) => el.getAttribute('data-wtype'));
        const idx = (t) => types.indexOf(t);
        return idx('free') >= 0 && idx('away') >= 0 && idx('class') >= 0 &&
          idx('free') < idx('away') && idx('away') < idx('class') &&
          idx('class') < idx('signin') && idx('signin') < idx('reserved');
      }), await page.evaluate(() => Array.from(document.querySelectorAll('#fcGrid .fc-day[data-fcday="0"] .fc-win')).map((el) => el.getAttribute('data-wtype'))));

      // 冲突条（T88 conflicts[]）：显示条数与 message，不提供自动改配置入口
      check('conflicts 渲染冲突条（1 条 + 消息）', await page.evaluate(() => {
        const box = document.getElementById('fcConflicts');
        return !!box && box.hidden === false && /冲突/.test(box.textContent) &&
          /rule_in_reserved/.test(box.textContent) && box.querySelectorAll('.fc-conflict-chip').length === 1;
      }), await page.text('#fcConflicts'));

      // fixed 实色块：实线左边框 + 来源徽标（日历）；projected：虚线边框 + 斜纹 + 预计徽标
      const styles = await page.evaluate(() => {
        const fixed = document.querySelector('#fcGrid .fc-blk.fixed');
        const proj = document.querySelector('#fcGrid .fc-blk.projected');
        const csF = fixed ? getComputedStyle(fixed) : null;
        const csP = proj ? getComputedStyle(proj) : null;
        return {
          fixedBorder: csF ? csF.borderLeftStyle : '',
          fixedBg: csF ? csF.backgroundImage : '',
          projBorder: csP ? csP.borderTopStyle : '',
          projBg: csP ? csP.backgroundImage : '',
          projBadge: proj ? !!proj.querySelector('.fc-badge.proj') : false,
          projBadgeText: proj && proj.querySelector('.fc-badge.proj') ? proj.querySelector('.fc-badge.proj').textContent : '',
          srcBadge: fixed && fixed.querySelector('.fc-badge.src') ? fixed.querySelector('.fc-badge.src').textContent : '',
        };
      });
      check('已设定块是实线左边框', styles.fixedBorder === 'solid', styles.fixedBorder);
      check('已设定块无斜纹背景（实色）', styles.fixedBg === 'none', styles.fixedBg);
      check('已设定块有来源徽标（日历）', /日历/.test(styles.srcBadge), styles.srcBadge);
      check('预计块是虚线边框 + 斜纹背景', styles.projBorder === 'dashed' && /gradient/.test(styles.projBg), styles);
      check('预计块带「预计」徽标', styles.projBadge && /预计/.test(styles.projBadgeText), styles.projBadgeText);

      // 置信度三档 + 优先级色（P1/P0/P3 → 现有优先级 token class）
      const confTiers = await page.evaluate(() => ({
        high: document.querySelectorAll('#fcGrid .fc-badge.conf-high').length,
        medium: document.querySelectorAll('#fcGrid .fc-badge.conf-medium').length,
        low: document.querySelectorAll('#fcGrid .fc-badge.conf-low').length,
        p0: document.querySelectorAll('#fcGrid .fc-blk.projected.prio-p0').length,
        p1: document.querySelectorAll('#fcGrid .fc-blk.projected.prio-p1').length,
        p3: document.querySelectorAll('#fcGrid .fc-blk.projected.prio-p3').length,
        ranges: document.querySelectorAll('#fcGrid .fc-range').length,
      }));
      check('置信度高/中/低三档徽标都渲染',
        confTiers.high > 0 && confTiers.medium > 0 && confTiers.low > 0, confTiers);
      check('预计块按优先级上色（P1/P0/P3）',
        confTiers.p0 > 0 && confTiers.p1 > 0 && confTiers.p3 > 0, confTiers);
      check('预计项有 earliest–latest 区间条（3 条）', confTiers.ranges === 3, confTiers.ranges);
      check('区间条有 top/height 定位', await page.evaluate(() => {
        const r = document.querySelector('#fcGrid .fc-range');
        return !!r && /%/.test(r.style.top) && /%/.test(r.style.height);
      }));
      check('当前时间线渲染', (await page.count('#fcGrid .fc-now')) === 1, await page.count('#fcGrid .fc-now'));
      check('meta 用 summary 计数（已设定/预计/已排/阻塞/天数）',
        /已设定 5 项 · 预计 4 项（已排 3 \/ 阻塞 1）· 覆盖 7 天/.test(await page.text('#fcMeta')), await page.text('#fcMeta'));

      // 三态切换
      await page.click('#fcModeFixed');
      await page.waitFor(() => document.querySelectorAll('#fcGrid .fc-blk.projected').length === 0, 4000);
      check('切「已设定」只留实色块（预计块 / 区间条 / 排不上区隐藏）',
        (await page.count('#fcGrid .fc-blk.fixed')) === 5 && (await page.count('#fcGrid .fc-blk.projected')) === 0 &&
        (await page.count('#fcGrid .fc-range')) === 0 &&
        (await page.evaluate(() => document.getElementById('fcUnscheduled').hidden === true)));
      check('已设定按钮 aria-pressed=true', await page.evaluate(() => document.getElementById('fcModeFixed').getAttribute('aria-pressed') === 'true'));
      await page.click('#fcModeProjected');
      await page.waitFor(() => document.querySelectorAll('#fcGrid .fc-blk.fixed').length === 0, 4000);
      check('切「预计」只留虚线块（已设定块隐藏）',
        (await page.count('#fcGrid .fc-blk.fixed')) === 0 && (await page.count('#fcGrid .fc-blk.projected')) === 3);
      check('切「预计」时排不上区仍可见',
        await page.evaluate(() => document.getElementById('fcUnscheduled').hidden === false));
      await page.click('#fcModeAll');
      await page.waitFor(() => document.querySelectorAll('#fcGrid .fc-blk').length === 8, 4000);
      check('切「全部」两层都显示（8 个块）', (await page.count('#fcGrid .fc-blk')) === 8);

      // 详情：点击预计块 → 时间 / 置信度 / 时长来源（历史实测）/ 区间
      await page.evaluate(() => { document.querySelector('#fcGrid .fc-blk[data-fck="projected:0"]').click(); });
      await page.waitFor(() => document.getElementById('fcDetail').hidden === false, 4000);
      const detail1 = await page.text('#fcDetail');
      check('详情显示标题 + 预计时间', detail1.indexOf('Daily-All') >= 0 && /预计/.test(detail1) && /10:00/.test(detail1), detail1.slice(0, 200));
      check('详情显示置信度（高置信度）', /高置信度/.test(detail1), detail1.slice(0, 200));
      check('详情显示 earliest–latest 区间', /最早 09:30/.test(detail1) && /最晚 11:00/.test(detail1), detail1.slice(0, 260));
      check('详情显示时长来源（历史实测）', /历史实测/.test(detail1) && /120 分钟/.test(detail1), detail1.slice(0, 260));
      check('非待批准任务的入口是「查看任务列表」',
        await page.evaluate(() => !!document.querySelector('#fcDetail [data-fcact="tasks"]')));

      // 详情：资源冲突（真实码 resource_conflict）→ 中文映射
      await page.evaluate(() => { document.querySelector('#fcGrid .fc-blk[data-fck="projected:2"]').click(); });
      await page.waitFor(() => /训练任务/.test(document.getElementById('fcDetail').textContent), 4000);
      check('详情把 resource_conflict 映射成中文（资源槽位等不到释放）',
        /资源槽位等不到释放/.test(await page.text('#fcDetail')), await page.text('#fcDetail'));

      // 详情：待批准任务 → 阻塞原因中文映射 + 理由 + 去批准（只定位到既有审批按钮，不代点）
      await page.evaluate(() => { document.querySelector('#fcGrid .fc-blk[data-fck="projected:1"]').click(); });
      await page.waitFor(() => /待批准任务 2/.test(document.getElementById('fcDetail').textContent), 4000);
      const detail2 = await page.text('#fcDetail');
      check('详情把阻塞原因映射成中文（pending_approval → 待批准）', /阻塞原因/.test(detail2) && /待批准/.test(detail2), detail2.slice(0, 280));
      check('详情列出理由', /理由/.test(detail2) || /任务待批准/.test(detail2), detail2.slice(0, 280));
      check('详情显示兜底时长来源', /兜底估算/.test(detail2), detail2.slice(0, 280));
      await page.click('#fcDetail [data-fcact="approve"]');
      await page.waitFor(() => !!document.querySelector('#pending button[data-approve="pending2"].fc-flash'), 4000);
      check('「去批准」展开待批准列表并高亮对应行',
        await page.evaluate(() => document.getElementById('foldPending').open === true &&
          !!document.querySelector('#pending button[data-approve="pending2"].fc-flash')));

      // 详情：排不上的任务（estimatedStart 为空）→ 时间显示「预测区间内排不上」+ 多条真实阻塞码
      await page.evaluate(() => { document.querySelector('#fcUnscheduled .fc-unsched-row[data-fck="projected:3"]').click(); });
      await page.waitFor(() => /等待前驱任务/.test(document.getElementById('fcDetail').textContent), 4000);
      const detailU = await page.text('#fcDetail');
      check('排不上的任务详情：明确「预测区间内排不上」', /预测区间内排不上/.test(detailU), detailU.slice(0, 280));
      check('排不上的任务详情：dependency_blocked / insufficient_history 映射成中文',
        /依赖未完成/.test(detailU) && /历史样本不足/.test(detailU), detailU.slice(0, 320));
      check('排不上的行被选中高亮',
        await page.evaluate(() => !!document.querySelector('#fcUnscheduled .fc-unsched-row[data-fcsel="1"]')));

      // 详情：已设定项 → 来源 + 窗口；查看来源入口
      await page.evaluate(() => { document.querySelector('#fcGrid .fc-blk[data-fck="fixed:0"]').click(); });
      await page.waitFor(() => /高等代数/.test(document.getElementById('fcDetail').textContent), 4000);
      const detail3 = await page.text('#fcDetail');
      check('已设定详情显示精确时间与来源徽标', /08:00/.test(detail3) && /09:40/.test(detail3) && /日历/.test(detail3), detail3.slice(0, 220));
      check('已设定详情显示所属窗口', /窗口/.test(detail3), detail3.slice(0, 220));
      check('已设定详情有「查看来源」入口',
        await page.evaluate(() => !!document.querySelector('#fcDetail [data-fcact="source"]')));
      await page.click('#fcDetail [data-fcact="close"]');
      check('详情可关闭', await page.evaluate(() => document.getElementById('fcDetail').hidden === true));

      // 天数切换 → 请求参数跟着变，列数随之变化
      await page.evaluate(() => {
        const sel = document.getElementById('fcDays');
        sel.value = '3';
        sel.dispatchEvent(new Event('change', { bubbles: true }));
      });
      await page.waitFor(() => document.querySelectorAll('#fcGrid .fc-day').length === 4, 6000);
      check('切 3 天后时间轴 4 列（3 天从 08:00 起跨 4 个自然日）', (await page.count('#fcGrid .fc-day')) === 4, await page.count('#fcGrid .fc-day'));
      const fcCalls = await page.stubCalls('GetScheduleForecast');
      check('天数选择传给预测接口（days=3）', fcCalls.length > 0 && fcCalls[fcCalls.length - 1].args[0] === '3',
        fcCalls.map((c) => c.args[0]));

      // 空态：接口可用但没有条目（不是「暂不可用」）
      await page.evaluate(() => { window.__t89mode = 'empty'; document.getElementById('fcDays').value = '7'; });
      await page.click('#fcRefresh');
      await page.waitFor(() => document.getElementById('forecastCard').getAttribute('data-state') === 'empty', 6000);
      check('空数据 → 空态文案（不是暂不可用）',
        await page.evaluate(() => {
          const card = document.getElementById('forecastCard').getAttribute('data-state');
          const empty = document.getElementById('fcEmpty');
          return card === 'empty' && empty.hidden === false && /没有排期项/.test(empty.textContent);
        }), await page.text('#fcEmpty'));

      // 端点缺失 / 404 → 整卡降级；其它区块照常
      await page.evaluate(() => { window.__t89mode = 'error'; });
      await page.click('#fcRefresh');
      await page.waitFor(() => document.getElementById('forecastCard').getAttribute('data-state') === 'unavailable', 6000);
      check('端点 404/错误 → 显示「排期预测暂不可用」',
        /排期预测暂不可用/.test(await page.text('#fcState')), await page.text('#fcState'));
      check('降级时隐藏时间轴与空态', await page.evaluate(() =>
        document.getElementById('fcTimeline').hidden === true && document.getElementById('fcEmpty').hidden === true));
      check('降级时冲突条与排不上区也隐藏', await page.evaluate(() =>
        document.getElementById('fcConflicts').hidden === true &&
        document.getElementById('fcUnscheduled').hidden === true));
      check('降级不影响其它区块（状态卡仍在）', await page.evaluate(() => {
        const el = document.getElementById('vramFree');
        return !!el && !!el.textContent && el.textContent !== '—';
      }));

      // 后端恢复 → 自动可用
      await page.evaluate(() => { window.__t89mode = 'full'; });
      await page.click('#fcRefresh');
      await page.waitFor(() => document.getElementById('forecastCard').getAttribute('data-state') === 'ok', 6000);
      check('接口恢复后自动可用（无需刷新页面）',
        (await page.count('#fcGrid .fc-blk')) === 8, await page.count('#fcGrid .fc-blk'));

      // i18n：切英文后静态标题与动态 meta 都变英文；切回中文恢复
      await page.evaluate(() => {
        const sel = document.getElementById('setLanguage');
        sel.value = 'en';
        sel.dispatchEvent(new Event('change', { bubbles: true }));
      });
      await page.waitFor(() => document.querySelector('.fc-title').textContent === 'Future schedule', 6000);
      check('i18n：卡片标题切英文', (await page.text('.fc-title')) === 'Future schedule', await page.text('.fc-title'));
      check('i18n：动态 meta 也切英文', /fixed/.test(await page.text('#fcMeta')) && /projected/.test(await page.text('#fcMeta')), await page.text('#fcMeta'));
      check('i18n：图例/按钮文案切英文',
        (await page.text('#fcModeFixed')) === 'Fixed' && (await page.text('#fcLegend')).indexOf('Projected') >= 0);
      await page.evaluate(() => {
        const sel = document.getElementById('setLanguage');
        sel.value = 'zh';
        sel.dispatchEvent(new Event('change', { bubbles: true }));
      });
      await page.waitFor(() => document.querySelector('.fc-title').textContent === '未来排期', 6000);
      check('i18n：切回中文', (await page.text('.fc-title')) === '未来排期');

      // 深色主题：颜色全部走 token（优先级底色换成深色变体）
      const themeSets = await page.evaluate(() => {
        document.documentElement.setAttribute('data-theme', 'dark');
        const dark = getComputedStyle(document.documentElement).getPropertyValue('--prio-p-1-bg').trim();
        const card = getComputedStyle(document.getElementById('forecastCard')).backgroundColor;
        document.documentElement.setAttribute('data-theme', 'paper');
        const light = getComputedStyle(document.documentElement).getPropertyValue('--prio-p-1-bg').trim();
        return { dark: dark, light: light, card: card };
      });
      check('深色主题下优先级 token 换成深色变体', themeSets.dark === '#43242a' && themeSets.light === '#fbe3e3', themeSets);
      check('卡片背景走主题 token（深色下不再是白底）', themeSets.card !== 'rgb(255, 255, 255)', themeSets.card);

      // 窄屏：页面不横滚，时间轴在自己的容器里滚动
      await page.evaluate(() => { if (window.__applyMainTab) window.__applyMainTab('schedule', false); });
      await page.setViewport(390, 844, 1);
      const narrow = await page.evaluate(() => ({
        pageOverflow: document.documentElement.scrollWidth > window.innerWidth + 1,
        inner: (() => {
          const el = document.getElementById('fcTimeline');
          return el ? el.scrollWidth > el.clientWidth : false;
        })(),
        cardRight: document.getElementById('forecastCard').getBoundingClientRect().right,
        innerWidth: window.innerWidth,
      }));
      check('窄屏 390px：页面无横向溢出', narrow.pageOverflow === false, narrow);
      check('窄屏：时间轴在卡片内部横向滚动（不撑破页面）', narrow.inner === true, narrow);
      check('窄屏：卡片右边界不超出视口', narrow.cardRight <= narrow.innerWidth + 1, narrow);
      await page.setViewport(1440, 900, 1);

      check('页面 0 未捕获异常 / console error', page.errors.length === 0, page.errors.slice(0, 3));
    },
  },

  // ---------- 29. T83 桌面入口补齐（签到 / 令牌待还 / 保护名单 / 规则 DAG / 新建任务）----------
  {
    name: 't83-entries',
    title: 'T83 入口：签到标记/重置、保护名单启停+两段删除、新建任务 pending、令牌指纹与试还、规则运行',
    state: () => {
      const st = baseState();
      // 签到：造一个「现在正好在窗口内」的窗口（跨零点也成立：窗口按 end-start 回绕算剩余）。
      const now = new Date();
      const pad2 = (n) => String(n < 10 ? '0' + n : n);
      const endT = new Date(now.getTime() + 60 * 60000);
      const startText = pad2(now.getHours()) + ':' + pad2(now.getMinutes());
      const endText = pad2(endT.getHours()) + ':' + pad2(endT.getMinutes());
      st.currentSignin = { id: 'signin-t83', title: '早间签到', days: [1, 2, 3, 4, 5], start: startText, end: endText, enabled: true };
      st.signinWindows = [
        { id: 'signin-t83', title: '早间签到', days: [1, 2, 3, 4, 5], start: startText, end: endText, enabled: true },
        { id: 'signin-night', title: '晚间签到', days: [1, 2, 3, 4, 5, 6, 7], start: '21:00', end: '22:00', enabled: false },
      ];
      st.signinDone = [];
      st.protected = [
        { id: 'prot-rustdesk', name: 'RustDesk', match: 'rustdesk', kind: 'both', reason: '远程控制，关掉会断连', enabled: true },
        { id: 'prot-test', name: '测试进程', match: 'testexe', kind: 'process', reason: '', enabled: false },
      ];
      st.tasks = [{ id: 'task-a', title: '任务 A', kind: 'file', status: 'approved' }];
      return st;
    },
    handlers: {
      GetDebts: function () {
        return JSON.stringify({
          debts: [{ id: 'debt-1', holder: 'task-a', holderName: '任务 A', state: 'open',
            resource: { kind: 'vram', amountGB: 8, label: '显存' } }],
          check: { 'debt-1': { repayable: false, hint: '装不下：可用 2.0 GB，需要 8.0 GB', freeRealGB: 2 } },
          ledger: STATE.ledger,
        });
      },
      GetLANInfo: function () {
        return JSON.stringify({ lanAccess: true, lanPort: 18787, configured: true, urls: ['http://192.168.1.44:18787'] });
      },
      RevealLANToken: function () {
        return JSON.stringify({ ok: true, token: '0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef' });
      },
      ListRules: function () {
        return JSON.stringify({
          rules: [{ id: 'rule-1', name: '低显存告警', enabled: true, fireCount: 2,
            trigger: { kind: 'probe', probe: 'vramFreeGB', op: 'lt', value: 4 },
            action: { kind: 'notify', message: '显存偏低' } }],
          count: 1,
        });
      },
      GetDAG: function () {
        return JSON.stringify({
          nodes: [{ id: 'task-a', title: '任务 A' }, { id: 'task-b', title: '任务 B' }],
          edges: [{ from: 'task-a', to: 'task-b' }],
          order: ['task-a', 'task-b'], running: 1, maxConcurrent: 2, cycles: [], failed: [],
        });
      },
      SigninDone: function (windowId) {
        var w = STATE.currentSignin || {};
        var entry = { date: '2026-12-02', windowId: windowId || w.id || 'w', title: w.title || '签到',
          doneAt: '2026-12-02T10:05:00', ok: true };
        STATE.signinDone = (STATE.signinDone || []).concat([entry]);
        STATE.currentSignin = null;
        return JSON.stringify({ ok: true, entry: entry });
      },
      SigninReset: function () {
        var n = (STATE.signinDone || []).length;
        STATE.signinDone = [];
        return JSON.stringify({ ok: true, removed: n });
      },
      SaveProtected: function (body) {
        var b = JSON.parse(String(body || '{}'));
        var list = STATE.protected || (STATE.protected = []);
        var hit = null;
        for (var i = 0; i < list.length; i++) if (list[i] && list[i].id === b.id) hit = list[i];
        if (!hit) { b.id = b.id || 'prot-stub-1'; list.push(b); } else { for (var k in b) hit[k] = b[k]; }
        return JSON.stringify({ ok: true, entry: b });
      },
      DeleteProtected: function (id) {
        STATE.protected = (STATE.protected || []).filter(function (p) { return p && p.id !== id; });
        return JSON.stringify({ ok: true, deleted: id });
      },
      RunRules: function () {
        return JSON.stringify({ ok: true, changed: 1, fired: [{ ruleId: 'rule-1' }], rules: [] });
      },
      CreateTask: function (body) {
        var b = JSON.parse(String(body || '{}'));
        var task = { id: 'task-new-' + ((window.__stubCalls || []).length), title: b.title, kind: b.kind,
          status: 'pending', resources: b.resources, dependsOn: b.dependsOn || [] };
        STATE.tasks = (STATE.tasks || []).concat([task]);
        return JSON.stringify({ ok: true, task: task });
      },
      DebtRepayStart: function (id) {
        return JSON.stringify({ error: 'not_repayable', detail: '装不下：可用 2.0 GB，需要 8.0 GB', repayRequested: true });
      },
      DebtRequestRepay: function (id) {
        return JSON.stringify({ ok: true, id: id });
      },
    },
    run: async (page, { check }) => {
      // ---- ① 签到：窗口内渲染 ----
      check('签到卡：窗口内 chip', (await page.text('#signinChip')) === '签到窗口内', await page.text('#signinChip'));
      check('签到卡：当前窗口文案 + 剩余时间', /签到窗口「早间签到」/.test(await page.text('#signinNow')) &&
        /剩余/.test(await page.text('#signinNow')), await page.text('#signinNow'));
      check('签到窗口列表 2 行（含停用的晚间签到）', (await page.count('#signinWindows tr')) === 2, await page.count('#signinWindows tr'));
      check('签到窗口列表含「每天」「停用」', /每天/.test(await page.text('#signinWindows')) && /停用/.test(await page.text('#signinWindows')));

      // ---- ② 签到完成 → 当前窗口解除 ----
      await page.click('#signinDoneBtn');
      await page.waitFor(() => document.getElementById('signinChip').textContent === '签到窗口外', 6000);
      const doneCalls = await page.stubCalls('SigninDone');
      check('点「标记今天已签到」→ 调用 SigninDone(windowId="")', doneCalls.length === 1 && doneCalls[0].args[0] === '', doneCalls);
      check('标记完成后 chip 变窗口外', (await page.text('#signinChip')) === '签到窗口外');
      check('标记完成后「今天已签到」出现记录', /早间签到/.test(await page.text('#signinDoneList')), await page.text('#signinDoneList'));
      check('标记完成后提示文案', /已标记完成/.test(await page.text('#signinMsg')), await page.text('#signinMsg'));

      // ---- ③ 签到重置 → 记录清空 ----
      await page.click('#signinResetBtn');
      await page.waitFor(() => /今天还没有签到记录/.test(document.getElementById('signinDoneList').textContent), 6000);
      const resetCalls = await page.stubCalls('SigninReset');
      check('点「重置今天」→ 调用 SigninReset("{}")', resetCalls.length === 1 && resetCalls[0].args[0] === '{}', resetCalls);
      check('重置后今日记录清空', /今天还没有签到记录/.test(await page.text('#signinDoneList')));

      // ---- ④ 令牌：状态 + 指纹（不回显明文）+ 待还试还 ----
      check('令牌卡：状态已生成 + 局域网地址', /已生成/.test(await page.text('#tokenLan')) && /18787/.test(await page.text('#tokenLan')), await page.text('#tokenLan'));
      check('令牌卡：默认不显示指纹', /未读取/.test(await page.text('#tokenLan')));
      await page.click('#tokenFpBtn');
      await page.waitFor(() => /哈希前 8 位/.test(document.getElementById('tokenLan').textContent), 6000);
      const fpCalls = await page.stubCalls('RevealLANToken');
      check('点「显示指纹」→ 调用 RevealLANToken 一次', fpCalls.length === 1, fpCalls.length);
      check('指纹是 8 位十六进制且页面无明文令牌',
        /[0-9a-f]{8}/.test(await page.text('#tokenLan')) && !/0123456789abcdef0123456789abcdef/.test(await page.text('#tokenLan')),
        await page.text('#tokenLan'));
      check('待还列表 1 行、显示「暂不可还」与原因', (await page.count('#tokenDebts tr')) === 1 &&
        /暂不可还/.test(await page.text('#tokenDebts')) && /装不下/.test(await page.text('#tokenDebts')));
      await page.click('[data-debt-repay]');
      await page.waitFor(() => /现在还不了/.test(document.getElementById('tokenMsg').textContent), 6000);
      const repayCalls = await page.stubCalls('DebtRepayStart');
      check('点「试还」→ 调用 DebtRepayStart(debt-1)', repayCalls.length === 1 && repayCalls[0].args[0] === 'debt-1', repayCalls);
      check('不可还时把服务端原因显示出来（不是静默）', /现在还不了/.test(await page.text('#tokenMsg')) && /装不下/.test(await page.text('#tokenMsg')), await page.text('#tokenMsg'));

      // ---- ⑤ 保护名单：列表 / 启停 / 两段式删除 ----
      check('保护名单 2 行（类型/原因/启用态）', (await page.count('#protectedRows tr')) === 2 &&
        /RustDesk/.test(await page.text('#protectedRows')) && /进程 \+ 窗口/.test(await page.text('#protectedRows')));
      await page.click('[data-prot-toggle="prot-rustdesk"]');
      await page.waitFor(() => {
        var rows = document.querySelectorAll('#protectedRows tr');
        return rows.length === 2 && rows[0] && /停用/.test(rows[0].textContent);
      }, 6000);
      const protSaveCalls = await page.stubCalls('SaveProtected');
      check('点「停用」→ SaveProtected 带完整字段 + enabled=false',
        protSaveCalls.length >= 1 && JSON.parse(protSaveCalls[0].args[0]).enabled === false &&
        JSON.parse(protSaveCalls[0].args[0]).match === 'rustdesk', protSaveCalls);

      const delFirst = await page.evaluate(() => {
        var rows = document.querySelectorAll('#protectedRows tr');
        for (var i = 0; i < rows.length; i++) {
          var b = rows[i].querySelector('[data-prot-delete="prot-test"]');
          if (b) { b.click(); return true; }
        }
        return false;
      });
      check('删除按钮第一次点击只进入确认态（不发请求）', delFirst === true && (await page.stubCalls('DeleteProtected')).length === 0,
        await page.stubCalls('DeleteProtected'));
      check('确认态按钮文案变「确认删除」', /确认删除/.test(await page.text('#protectedRows')));
      await page.evaluate(() => {
        var rows = document.querySelectorAll('#protectedRows tr');
        for (var i = 0; i < rows.length; i++) {
          var b = rows[i].querySelector('[data-prot-delete="prot-test"]');
          if (b) { b.click(); return true; }
        }
        return false;
      });
      await page.waitFor(() => document.querySelectorAll('#protectedRows tr').length === 1, 6000);
      const protDelCalls = await page.stubCalls('DeleteProtected');
      check('第二次点击才调用 DeleteProtected(prot-test)', protDelCalls.length === 1 && protDelCalls[0].args[0] === 'prot-test', protDelCalls);
      check('删除后列表只剩 1 行', (await page.count('#protectedRows tr')) === 1);

      // ---- ⑥ 规则 / DAG：列表渲染 + 立即运行 ----
      check('规则列表 1 条（触发/动作/已触发次数）', (await page.count('#rulesRows tr')) === 1 &&
        /低显存告警/.test(await page.text('#rulesRows')) && /探针/.test(await page.text('#rulesRows')) && /通知/.test(await page.text('#rulesRows')));
      check('DAG 渲染节点/边/拓扑序', /节点 2/.test(await page.text('#dagMeta')) && /依赖边 1/.test(await page.text('#dagMeta')) &&
        /任务 A → 任务 B/.test(await page.text('#dagBody')), (await page.text('#dagMeta')) + ' | ' + (await page.text('#dagBody')));
      await page.click('#rulesRunBtn');
      await page.waitFor(() => /已运行一轮/.test(document.getElementById('rulesMsg').textContent), 6000);
      const runCalls = await page.stubCalls('RunRules');
      check('点「立即运行」→ RunRules 一次并显示结果', runCalls.length === 1 && /触发 1 条/.test(await page.text('#rulesMsg')), runCalls.length);

      // ---- ⑦ 新建任务：表单 → CreateTask → pending ----
      await page.setValue('#ntTitle', '通宵渲染');
      await page.evaluate(() => {
        document.querySelector('#ntResources input[value="gpu"]').checked = true;
        document.getElementById('ntDuration').value = '90';
        document.getElementById('ntKind').value = 'video';
      });
      await page.click('#ntSubmit');
      await page.waitFor(() => !document.getElementById('ntResult').hidden, 6000);
      const createCalls = await page.stubCalls('CreateTask');
      const payload = createCalls.length ? JSON.parse(createCalls[0].args[0]) : null;
      check('提交表单 → CreateTask 收到请求体', createCalls.length === 1 && !!payload && payload.title === '通宵渲染' &&
        !!payload.resources && payload.resources.gpu === 1 && payload.durationMin === 90 && payload.kind === 'video', payload);
      check('pending 任务显示「待批准」而不是假装成功', /待批准/.test(await page.text('#ntResult')), await page.text('#ntResult'));
      check('创建后标题输入框清空', (await page.evaluate(() => document.getElementById('ntTitle').value)) === '');

      // ---- ⑧ 客户端校验：空标题不发请求，错误就地显示 ----
      await page.setValue('#ntTitle', '');
      await page.click('#ntSubmit');
      check('空标题在客户端就被挡下（nt.needTitle，不发请求）', /标题必填/.test(await page.text('#ntMsg')) &&
        (await page.stubCalls('CreateTask')).length === 1, await page.text('#ntMsg'));

      // ---- ⑨ i18n：切英文后卡片标题/动态 chip 变英文 ----
      await page.evaluate(() => {
        const sel = document.getElementById('setLanguage');
        sel.value = 'en';
        sel.dispatchEvent(new Event('change', { bubbles: true }));
      });
      await page.waitFor(() => document.querySelector('#signinCard .ent-title').textContent === 'Sign-in windows', 6000);
      check('i18n：签到卡标题切英文', (await page.text('#signinCard .ent-title')) === 'Sign-in windows');
      check('i18n：新建任务卡标题切英文', (await page.text('#newTaskCard .ent-title')) === 'New task');
      check('i18n：动态 chip 也切英文', /Outside|In sign-in/.test(await page.text('#signinChip')), await page.text('#signinChip'));
      await page.evaluate(() => {
        const sel = document.getElementById('setLanguage');
        sel.value = 'zh';
        sel.dispatchEvent(new Event('change', { bubbles: true }));
      });
      await page.waitFor(() => document.querySelector('#signinCard .ent-title').textContent === '签到窗口', 6000);
      check('i18n：切回中文', (await page.text('#signinCard .ent-title')) === '签到窗口');

      // ---- ⑩ 响应式：390px 不横滚 ----
      await page.setViewport(390, 844, 1);
      const narrow = await page.evaluate(() => ({
        overflow: document.documentElement.scrollWidth > window.innerWidth + 1,
        cardRight: document.getElementById('newTaskCard').getBoundingClientRect().right,
        innerWidth: window.innerWidth,
      }));
      check('窄屏 390px：页面无横向溢出', narrow.overflow === false, narrow);
      check('窄屏：新建任务卡不超出视口', narrow.cardRight <= narrow.innerWidth + 1, narrow);
      await page.setViewport(1440, 900, 1);

      check('页面 0 未捕获异常 / console error', page.errors.length === 0, page.errors.slice(0, 3));
    },
  },

];

// t48DevicesState：在 baseState 上补一份「与真机同形」的 devices 数据（含 warnings），
// 供 harness 验证设备卡渲染、警告文案与空态降级。数值与 internal/devices 的 JSON 字段一致。
function t48DevicesState() {
  const st = baseState();
  st.devices = {
    ok: true,
    platform: 'windows',
    at: st.now,
    durationMs: 73,
    gpuSource: 'dxgi',
    gpuDuplicates: 2,
    gpusAvailable: true,
    gpus: [
      {
        index: 0, name: 'NVIDIA GeForce RTX 5090 Laptop GPU', vendor: 'nvidia', vendorId: 4318, deviceId: 1,
        kind: 'discrete', integrated: false, software: false, dedicatedVramGB: 23.6, sharedVramGB: 32,
        luid: '0x0000000000015108', available: true,
        nvidia: { available: true, index: 0, memoryTotalMB: 24463, memoryUsedMB: 3088, tempC: 51, powerW: 51.7, powerLimitW: 175, utilPct: 9, encoderPct: 0, decoderPct: 0 },
      },
      {
        index: 1, name: 'Intel(R) Graphics', vendor: 'intel', vendorId: 32902, deviceId: 2,
        kind: 'integrated', integrated: true, software: false, dedicatedVramGB: 0.1, sharedVramGB: 16,
        luid: '0x0000000000018715', available: true,
      },
      { index: 2, name: 'NVIDIA GeForce RTX 5090 Laptop GPU', vendor: 'nvidia', kind: 'discrete',
        dedicatedVramGB: 23.6, duplicate: true, available: true },
    ],
    disksAvailable: true,
    disks: [
      { path: 'C:\\', letter: 'C:', label: 'OS', filesystem: 'NTFS', driveType: 'fixed',
        totalBytes: 878 * 1024 * 1024 * 1024, freeBytes: 345 * 1024 * 1024 * 1024, freePct: 39.3, lowSpace: false, available: true },
      { path: 'D:\\', letter: 'D:', label: '', filesystem: 'NTFS', driveType: 'fixed',
        totalBytes: 1000 * 1024 * 1024 * 1024, freeBytes: 19 * 1024 * 1024 * 1024, freePct: 1.9, lowSpace: true, available: true },
    ],
    power: { available: true, ac: false, acKnown: true, batteryPresent: true, batteryPercent: 20,
      batteryCharging: false, batterySaver: true, batteryTimeLeftMin: 95 },
    network: {
      available: true, connected: true, meteredKnown: true, meteredSource: 'registry-default-media-cost',
      adapters: [
        { name: '以太网', description: 'Realtek PCIe 2.5GbE', type: 'ethernet', up: true, linkSpeedMbps: 1000,
          mac: 'AA-BB-CC-DD-EE-FF', vpn: false, virtual: false, metered: false, meteredKnown: true },
        { name: 'WLAN', description: 'Intel Wi-Fi', type: 'wifi', up: true, linkSpeedMbps: 144,
          mac: '11-22-33-44-55-66', vpn: false, virtual: false, metered: true, meteredKnown: true },
        { name: 'Tailscale', description: 'Tailscale Tunnel', type: 'vpn', up: true, linkSpeedMbps: 0,
          mac: '', vpn: true, virtual: true, metered: false, meteredKnown: false },
      ],
    },
    session: { available: true, locked: true, lockedKnown: true, remote: false, remoteKnown: true,
      idleSeconds: 3, displayOff: false, displayOffKnown: false, connectState: 4 },
    virtualization: { available: true, vtFirmwareEnabled: true, vtFirmwareKnown: true,
      hyperVPresent: true, hyperVKnown: true, hyperVInstalled: true, whpxAvailable: true, whpxKnown: true,
      wslRunning: false, wslKnown: false, processes: ['vmcompute.exe'] },
    security: { available: true, defenderScanning: false, defenderScanningKnown: true,
      defenderRealtime: true, defenderRealtimeKnown: true, windowsUpdateBusy: false,
      windowsUpdateBusyKnown: true, pendingReboot: true, pendingRebootKnown: true },
    audio: { available: false, error: 'WASAPI stub', outputBusy: false, outputBusyKnown: false, sessions: 0, source: 'unavailable' },
    warnings: [
      { code: 'disk_low_target', level: 'critical', i18nKey: 'devices.warn.diskLowTarget',
        message: '任务目标盘 D: 剩余 1.9%（可用 19.0 GB），低于 5% 阈值',
        params: { disk: 'D:', freePct: 1.9, freeGB: 19 } },
      { code: 'battery_low', level: 'warn', i18nKey: 'devices.warn.batteryLow',
        message: '电池供电，电量 20%，低于 30%', params: { pct: 20 } },
      { code: 'power_saver', level: 'info', i18nKey: 'devices.warn.powerSaver', message: '当前处于节电模式', params: {} },
      { code: 'metered_network', level: 'warn', i18nKey: 'devices.warn.meteredNetwork',
        message: '计量网络「WLAN」正在使用', params: { name: 'WLAN' } },
      { code: 'session_locked', level: 'info', i18nKey: 'devices.warn.sessionLocked', message: '当前已锁屏', params: {} },
      { code: 'gpu_hot', level: 'warn', i18nKey: 'devices.warn.gpuHot',
        message: 'GPU「NVIDIA GeForce RTX 5090 Laptop GPU」温度 88°C', params: { name: 'NVIDIA GeForce RTX 5090 Laptop GPU', tempC: 88 } },
    ],
    errors: [],
  };
  st.metricsPoints = [{
    t: st.now, samples: 5,
    cpu: 12, cpuMax: 30, ramPct: 55, ramUsedMB: 21000,
    commitUsedMB: 32000, commitLimitMB: 64000, pagefilePct: 7,
    netRxKBps: 1766.7, netTxKBps: 12.4, diskReadKBps: 0, diskWriteKBps: 170.8,
    gpus: [{ name: 'NVIDIA GeForce RTX 5090 Laptop GPU', utilPct: 9, vramUsedMB: 3088, vramTotalMB: 24463, vramPct: 12.6, tempC: 51, powerW: 51.7, clockMHz: 1700 }],
    volumes: [{ name: 'C:', freeGB: 345, totalGB: 878, freePct: 39.3 }],
  }];
  return st;
}

// 深色主题下日程块（.blk）的背景 = 内联淡彩色 + 压暗渐变层，这里把渐变里的 rgba 混一次再算。
async function contrastOf(page, selector) {
  return page.evaluate((sel) => {
    function rgb(s) {
      const m = /rgba?\(([^)]+)\)/.exec(String(s || ''));
      if (!m) return null;
      const p = m[1].split(',').map(Number);
      return { r: p[0], g: p[1], b: p[2], a: p.length > 3 ? p[3] : 1 };
    }
    function lin(v) { v /= 255; return v <= 0.03928 ? v / 12.92 : Math.pow((v + 0.055) / 1.055, 2.4); }
    function lum(c) { return 0.2126 * lin(c.r) + 0.7152 * lin(c.g) + 0.0722 * lin(c.b); }
    // 背景层若带 gradient（深色主题的压暗层），用一个 rgba 把它混到纯色上
    function withOverlay(color, bgImage) {
      const bi = String(bgImage || '');
      if (bi === 'none' || bi.indexOf('gradient') < 0) return color;
      const m = /rgba\((\d+),\s*(\d+),\s*(\d+),\s*([\d.]+)\)/.exec(bi);
      if (!m) return color;
      const a = Number(m[4]);
      if (!(a > 0)) return color;
      return {
        r: Math.round(color.r * (1 - a) + Number(m[1]) * a),
        g: Math.round(color.g * (1 - a) + Number(m[2]) * a),
        b: Math.round(color.b * (1 - a) + Number(m[3]) * a),
        a: 1,
      };
    }
    const el = document.querySelector(sel);
    if (!el) return { ratio: 0, missing: true };
    let node = el;
    let bg = null;
    while (node && node.nodeType === 1) {
      const cs = getComputedStyle(node);
      const c = rgb(cs.backgroundColor);
      if (c && c.a >= 0.5) {
        bg = withOverlay({ r: c.r, g: c.g, b: c.b, a: 1 }, cs.backgroundImage);
        break;
      }
      node = node.parentElement;
    }
    if (!bg) bg = { r: 18, g: 22, b: 29 };
    const fg = rgb(getComputedStyle(el).color) || { r: 0, g: 0, b: 0 };
    const L1 = lum(fg), L2 = lum(bg);
    return {
      ratio: Math.round(((Math.max(L1, L2) + 0.05) / (Math.min(L1, L2) + 0.05)) * 100) / 100,
      fg: [fg.r, fg.g, fg.b],
      bg: [bg.r, bg.g, bg.b],
    };
  }, selector);
}

export { sleep };
