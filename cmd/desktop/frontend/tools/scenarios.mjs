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
    ledger: {
      vram: { ok: true, totalGB: 24, usedGB: 10, reservedGB: 0, freeRealGB: 14 },
      ram: { ok: true, totalGB: 64, loadPct: 20, freeRealGB: 40 },
      cpu: { ok: true, utilPct: 12 },
      foreground: { busy: false, detected: [] },
    },
    leases,
    pending,
    awayWindows,
    tasks: [],
    // 未来 14 天议程行数固定：c1/c2/c3/c5 每周重复（各 2 行）+ c4 限 [15,16] 周（2 行）= 10 行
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
      check('当前周「第 15 周」', (await page.text('#week')) === '第 15 周');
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
    title: '设置抽屉 7 组 id、Esc 关闭、保存调用 SaveSettings 且含关键字段',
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
      await page.press('Escape');
      check('Esc 关闭设置抽屉', await page.evaluate(() => document.getElementById('settingsMask').hidden));

      // 再打开：改服务端字段 → 保存 → 断言 SaveSettings 参数
      await page.click('#settingsOpen');
      await page.waitFor(() => {
        const mask = document.getElementById('settingsMask');
        return !!mask && !mask.hidden;
      }, 3000);
      await page.waitFor(() => (document.getElementById('setTerm').value || '') !== '', 6000);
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
    },
  },

  // ---------- 4. 日历三视图 / 导航 / 搜索 / 快捷键 ----------
  {
    name: 'calendar',
    title: '日历三视图切换、导航（今天/上一周/下一周）、搜索过滤、快捷键 T/←/→',
    run: async (page, { check, meta }) => {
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
      check('议程未来 14 天 10 行', (await page.count('.ag-row')) === 10, await page.count('.ag-row'));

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
    run: async (page, { check }) => {
      await page.click('#calViewAgenda');
      await page.waitFor(() => document.querySelectorAll('.ag-row').length === 10, 6000);
      check('议程视图 10 行（未来 14 天）', (await page.count('.ag-row')) === 10, await page.count('.ag-row'));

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
      check('删除后议程剩 6 行', await page.waitFor(() => document.querySelectorAll('.ag-row').length === 6, 6000));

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
    run: async (page, { check }) => {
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
      await page.waitFor(() => document.querySelectorAll('.ag-row').length === 10, 6000);
      check('窄屏议程 10 行', (await page.count('.ag-row')) === 10, await page.count('.ag-row'));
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
];

export { sleep };
