// UI-CORE 的回归测试（仿 calmath.test.js / onboarding.test.js：只读本树的成品 dist/index.html）。
//
// 两块：
//   1) 用 vm 把「UI 纯函数」区块原样抽出来跑断言 —— 徽标文案 / 第 N 周 / ICS 生成 / 搜索过滤。
//      抽的是**成品源码里的同一份实现**，不是测试里另抄一份，所以界面改坏了这里会红。
//   2) 其余用源码文本断言钉住结构：栏目改名、设置抽屉 7 组、保存字段、Esc、escHtml、
//      日历六项增强的关键锚点，以及「API / 数据结构 / localStorage key 不动」。
// 跑法：node ui.test.js
const fs = require('fs');
const vm = require('vm');
const path = require('path');

// 按脚本自身位置找 index.html：worktree 分支里必须测本树的源码
const file = path.join(__dirname, 'dist', 'index.html');
const src = fs.readFileSync(file, 'utf8');

let pass = 0, fail = 0;
function eq(name, got, want) {
  const ok = JSON.stringify(got) === JSON.stringify(want);
  if (ok) { pass++; } else { fail++; console.log(`FAIL ${name}: got=${JSON.stringify(got)} want=${JSON.stringify(want)}`); }
}
const has = (name, re) => eq(name, re.test(src), true);
const lacks = (name, re) => eq(name, re.test(src), false);
const count = (re) => (src.match(re) || []).length;

// ---------- 1) 抽出「UI 纯函数」区块在 vm 里跑 ----------
const START = 'const $ = (id) =>';
const END = '// ---------- UI 纯函数（结束）----------';
const from = src.indexOf(START);
const to = src.indexOf(END, from);
if (from < 0 || to < 0 || to <= from) { console.error('EXTRACT_FAIL'); process.exit(1); }
// 区块里的 escHtml / hhmm / span 都会被执行，用真实现（不改成桩，否则等于没测）
const chunk = src.slice(from, to) +
  '\n;globalThis.__ui = { hhmm, span, rangeText, badgeTextFor, parseDay, addDays, mondayOf, dayIdx,' +
  ' weekNumberFor, dayLabel, icsEsc, icsFold, icsStamp, weeksArrayFrom, weeksICS, icsFor,' +
  ' searchHit, filterBlocks, aiModeValue, cpuCardText, cpuCardDetail, WEEKDAY_CN, BYDAY_ICS, ICS_LINE_MAX };';

const ctx = vm.createContext({ Math, String, Number, Array, Object, JSON, Date, RegExp });
vm.runInContext(chunk, ctx);
const u = ctx.__ui;
if (!u) { console.error('NO_EXPORTS'); process.exit(1); }

// 1.1 时间区间（徽标 / 议程共用）：同一天用 "–"，跨天 00:00 记作 24:00
eq('rangeText 同日', u.rangeText('2026-12-01T19:00:00', '2026-12-01T20:30:00'), '19:00–20:30');
eq('rangeText 跨天到 24:00', u.rangeText('2026-12-01T19:00:00', '2026-12-02T00:00:00'), '19:00–24:00');
eq('rangeText 空输入', u.rangeText('', ''), '');
eq('rangeText 只有一个端点', u.rangeText('2026-12-01T19:00:00', ''), '');
// 与旧 span() 的规则保持一致（span 用 "-"，rangeText 用 "–"，其它语义相同）
eq('span 仍是保留段的写法', u.span('2026-12-01T19:00:00', '2026-12-02T00:00:00'), '19:00-24:00');

// 1.2 徽标文案：保留时带 currentReserved 的起止；上课窗口带 currentAway 的标题 + 起止
const resv = { mode: 'reserved', currentReserved: { title: '保留', start: '2026-12-01T19:00:00', end: '2026-12-01T22:00:00' } };
eq('badge 保留态 main', u.badgeTextFor(resv).main, '保留（需批准）');
eq('badge 保留态 time', u.badgeTextFor(resv).time, ' · 19:00–22:00');
const away = { mode: 'available', currentAway: { title: '高等代数', start: '2026-12-01T08:00:00', end: '2026-12-01T09:40:00' } };
eq('badge 上课态 main', u.badgeTextFor(away).main, '可用');
eq('badge 上课态 time（含标题）', u.badgeTextFor(away).time, ' · 高等代数 08:00–09:40');
// currentReserved 为空 → 只显示原文案（不追加任何时间）
eq('badge 保留态无保留段 time 为空', u.badgeTextFor({ mode: 'reserved' }).time, '');
eq('badge 可用态无上课窗口 time 为空', u.badgeTextFor({ mode: 'available' }).time, '');
eq('badge 空 state 不炸', u.badgeTextFor(null), { main: '保留（需批准）', time: '', title: '当前时段 · 点击查看/编辑保留段' });
// 保留时即使有 currentAway 也不该拿 away 的时间冒充（两者语义不同）
eq('badge 保留态忽略 currentAway', u.badgeTextFor({ mode: 'reserved', currentAway: away.currentAway }).time, '');
eq('badge 上课态 title 含时间', /08:00–09:40/.test(u.badgeTextFor(away).title), true);

// 1.2b CPU 状态卡文案（T45）：槽位（租约名额）与利用率（探针）分开说，
// 禁止出现「已满 1/2」这类把槽位数说成 CPU 满载的措辞（2026-12-02 实测误报）。
const CPU_I18N = {
  'stats.cpuSlots': '调度槽位 {free}/{cap}',
  'stats.cpuSep': ' · ',
  'stats.cpuUtil': '利用率 {pct}%',
  'stats.cpuVerdictOk': '可调度',
  'stats.cpuVerdictSlots': '槽位不足',
  'stats.cpuVerdictUtil': '利用率过高',
  'stats.cpuMaxCore': '单核峰值 {pct}%',
  'stats.cpuCores': '本机 {n} 逻辑核',
  'stats.cpuSlotTip': '并发调度名额：最多同时跑 {cap} 个 CPU 任务；不是物理核数（本机 {n} 逻辑核）',
  'stats.probeUnavailable': '探针不可用',
};
const cpuTr = (k, p) => String(CPU_I18N[k] || k).replace(/\{(\w+)\}/g, (_, n) => (p && p[n] != null ? p[n] : ''));
const cpuSlots12 = { capacity: 2, used: 1, free: 1 };
// 主行只给「结论 + 整机利用率」；槽位/峰值/逻辑核放次行（cpuCardDetail）。
eq(
  'cpuCardText：可调度 + 整机利用率（实测 cap2/used1/util13）',
  u.cpuCardText(
    { ok: true, utilPct: 13, utilTotalPct: 13, slotsFree: 1, gatePct: 95, utilMaxCorePct: 88, verdict: 'ok', schedulable: true },
    cpuSlots12,
    cpuTr
  ),
  '可调度 · 利用率 13%'
);
eq(
  'cpuCardText：槽位不足',
  u.cpuCardText(
    { ok: true, utilPct: 13, slotsFree: 0, gatePct: 95, verdict: 'slots_exhausted', schedulable: false },
    { capacity: 2, used: 2, free: 0 },
    cpuTr
  ),
  '槽位不足 · 利用率 13%'
);
eq(
  'cpuCardText：利用率过高',
  u.cpuCardText(
    { ok: true, utilPct: 99, slotsFree: 1, gatePct: 95, verdict: 'util_gate', schedulable: false },
    cpuSlots12,
    cpuTr
  ),
  '利用率过高 · 利用率 99%'
);
eq(
  'cpuCardDetail：槽位 + 单核峰值 + 逻辑核',
  u.cpuCardDetail(
    { ok: true, utilPct: 13, slotsFree: 1, utilMaxCorePct: 88, verdict: 'ok' },
    cpuSlots12,
    24,
    cpuTr
  ),
  '调度槽位 1/2 · 单核峰值 88% · 本机 24 逻辑核'
);
eq(
  'cpuCardDetail：无单核数据时不显示峰值',
  u.cpuCardDetail(
    { ok: true, utilPct: 13, slotsFree: 1, utilMaxCorePct: null, verdict: 'ok' },
    cpuSlots12,
    24,
    cpuTr
  ),
  '调度槽位 1/2 · 本机 24 逻辑核'
);
eq('cpuCardDetail：老服务端无槽位返回空', u.cpuCardDetail({ ok: true, utilPct: 13 }, {}, 24, cpuTr), '');
// 旧服务端没有 cpuSlots 时退化为「只看利用率」，仍然不允许出现「已满」。
eq('cpuCardText：缺槽位字段时退化', u.cpuCardText({ ok: true, utilPct: 12 }, {}, cpuTr), '利用率 12%');
eq('cpuCardText：探针不可用', u.cpuCardText({ ok: false }, {}, cpuTr), '探针不可用');
for (const v of ['ok', 'slots_exhausted', 'util_gate']) {
  const util = v === 'util_gate' ? 99 : 13;
  const free = v === 'slots_exhausted' ? 0 : 1;
  const text = u.cpuCardText(
    { ok: true, utilPct: util, slotsFree: free, gatePct: 95, verdict: v },
    { capacity: 2, used: 2 - free, free: free },
    cpuTr
  );
  eq('cpuCardText 不含「已满」：' + v, /已满/.test(text), false);
}

// 1.3 第 N 周：termStart 所在周 = 第 1 周（与服务端 core.WeekOf 同规则）
// 2026-08-24 是周一（已核对）；2026-12-01 距它 99 天 = 第 15 周；2027-01-05 距 134 天 = 第 20 周（跨年）。
eq('week termStart 当天', u.weekNumberFor('2026-08-24', '2026-08-24'), 1);
eq('week 同周周日', u.weekNumberFor('2026-08-30', '2026-08-24'), 1);
eq('week 下一周周一', u.weekNumberFor('2026-08-31', '2026-08-24'), 2);
eq('week 第 15 周', u.weekNumberFor('2026-12-01', '2026-08-24'), 15);
eq('week 跨年（2027-01-05 → 第 20 周）', u.weekNumberFor('2027-01-05', '2026-08-24'), 20);
// termStart 落在周中（周三）时，同一周仍算第 1 周
eq('week termStart 周中当天', u.weekNumberFor('2026-08-26', '2026-08-26'), 1);
eq('week 早于第 1 周 → 0', u.weekNumberFor('2026-08-01', '2026-08-24'), 0);
// 缺失 / 非法 termStart → null（界面显示「未设置周期开始日」）
eq('week 空 termStart → null', u.weekNumberFor('2026-12-01', ''), null);
eq('week null termStart → null', u.weekNumberFor('2026-12-01', null), null);
eq('week 非法 date → null', u.weekNumberFor('不是日期', '2026-08-24'), null);
eq('week 非法 termStart → null', u.weekNumberFor('2026-12-01', '2026/08/24'), null);
// 带时分秒的 ISO 也归一成当天（服务端 now 就是这种形态）
eq('week 带时分秒的 now', u.weekNumberFor('2026-12-01T21:45:10', '2026-08-24'), 15);
// 日期工具：周一基准 + 中文日标签
eq('mondayOf 周三 → 周一', u.dayIdx(u.mondayOf(u.parseDay('2026-08-26'))) - u.dayIdx(u.parseDay('2026-08-24')), 0);
eq('mondayOf 周日 → 本周一', u.dayIdx(u.mondayOf(u.parseDay('2026-08-30'))) - u.dayIdx(u.parseDay('2026-08-24')), 0);
eq('dayLabel', u.dayLabel('2026-12-01'), '12月1日 周二');

// 1.4 ICS：标准 iCalendar（VEVENT + RRULE:FREQ=WEEKLY;BYDAY=…，时间格式 YYYYMMDDTHHMMSS）
const ics1 = u.icsFor([{ id: 'a1', title: '高等代数', start: '08:00', end: '09:40', days: [1, 3], weeks: null }], { anchor: '2026-08-24' });
eq('ics VCALENDAR 头', /^BEGIN:VCALENDAR\r\n/.test(ics1), true);
eq('ics VERSION 2.0', /VERSION:2\.0\r\n/.test(ics1), true);
eq('ics 结尾', ics1.endsWith('END:VCALENDAR\r\n'), true);
eq('ics 用 CRLF', /\r\n/.test(ics1), true);
eq('ics VEVENT 块', (ics1.match(/BEGIN:VEVENT/g) || []).length, 1);
eq('ics DTSTART 时间格式', /DTSTART:20260824T080000\r\n/.test(ics1), true);
eq('ics DTEND 时间格式', /DTEND:20260824T094000\r\n/.test(ics1), true);
eq('ics RRULE 行（多天 → BYDAY 两项）', /RRULE:FREQ=WEEKLY;BYDAY=MO,WE\r\n/.test(ics1), true);
eq('ics SUMMARY', /SUMMARY:高等代数\r\n/.test(ics1), true);
eq('ics UID', /UID:a1@task-arbiter\r\n/.test(ics1), true);
// 多段 → 多个 VEVENT；每段自己的 BYDAY / 时间
const ics2 = u.icsFor([
  { id: 'a1', title: '高等代数', start: '08:00', end: '09:40', days: [1, 3] },
  { id: 'a2', title: '体育', start: '14:00', end: '15:30', days: [5] },
], { anchor: '2026-08-24' });
eq('ics 多段 → 2 个 VEVENT', (ics2.match(/BEGIN:VEVENT/g) || []).length, 2);
eq('ics 多段各自的 BYDAY', /BYDAY=MO,WE/.test(ics2) && /BYDAY=FR/.test(ics2), true);
eq('ics 第二段时间', /DTSTART:20260828T140000\r\n/.test(ics2), true);
// weeks 有限 → RRULE 加 COUNT
eq('ics 有限周次加 COUNT', /RRULE:FREQ=WEEKLY;BYDAY=MO;COUNT=3\r\n/.test(
  u.icsFor([{ id: 'b', title: 'x', start: '08:00', end: '09:00', days: [1], weeks: [1, 2, 3] }], { anchor: '2026-08-24' })), true);
// 单周 → 用 RDATE 逐次列出（RRULE 无法表达隔周），且不再发 RRULE
const icsOdd = u.icsFor([{ id: 'c', title: '单周课', start: '08:00', end: '09:00', days: [1], weeks: '单周' }], { anchor: '2026-08-24' });
eq('ics 单周用 RDATE', /RDATE:20260824T080000/.test(icsOdd), true);
eq('ics 单周不写 RRULE', /RRULE:/.test(icsOdd), false);
// termStart 优先于 anchor（第 1 周从周期开始日算）
eq('ics termStart 决定 DTSTART', /DTSTART:20260824T080000/.test(
  u.icsFor([{ id: 'd', title: 'x', start: '08:00', end: '09:00', days: [1] }], { anchor: '2026-12-07', termStart: '2026-08-24' })), true);
// 转义：标题里的逗号 / 分号 / 反斜杠
eq('ics 转义标题', /SUMMARY:数学\\,分析\\;A\r\n/.test(
  u.icsFor([{ id: 'e', title: '数学,分析;A', start: '08:00', end: '09:00', days: [1] }], { anchor: '2026-08-24' })), true);
// 退化区间（结束不晚于开始）不导出
eq('ics 退化区间不导出', /BEGIN:VEVENT/.test(
  u.icsFor([{ id: 'f', title: 'x', start: '09:00', end: '08:00', days: [1] }], { anchor: '2026-08-24' })), false);
eq('ics 空列表只有骨架', /BEGIN:VEVENT/.test(u.icsFor([], { anchor: '2026-08-24' })), false);
// 折行：超过 74 字符的行被折断，续行以空格开头
const longTitle = 'x'.repeat(120);
const folded = u.icsFor([{ id: 'g', title: longTitle, start: '08:00', end: '09:00', days: [1] }], { anchor: '2026-08-24' });
eq('ics 长行被折行', /\r\n /.test(folded), true);
eq('ics 每个物理行都 ≤ 76 字符', folded.split('\r\n').every((l) => l.length <= 76), true);

// 1.5 搜索过滤：大小写不敏感、空查询不过滤
eq('search 命中', u.searchHit('高等代数', '代数'), true);
eq('search 大小写不敏感', u.searchHit('Linear Algebra', 'linear'), true);
eq('search 大小写不敏感（大写查询）', u.searchHit('linear algebra', 'ALGEBRA'), true);
eq('search 未命中', u.searchHit('高等代数', '体育'), false);
eq('search 空查询恒命中', u.searchHit('任意', ''), true);
eq('search 去首尾空格', u.searchHit('高等代数', '  代数  '), true);
const items = [{ id: '1', title: '高等代数' }, { id: '2', title: '体育' }, { id: '3', title: '代数几何' }];
eq('filter 分命中/未命中', u.filterBlocks(items, '代数'), { query: '代数', active: true, hits: ['1', '3'], misses: ['2'] });
eq('filter 空查询 active=false', u.filterBlocks(items, '') , { query: '', active: false, hits: ['1', '2', '3'], misses: [] });
eq('filter null 输入不炸', u.filterBlocks(null, 'x'), { query: 'x', active: true, hits: [], misses: [] });
eq('filter 大小写', u.filterBlocks([{ id: 'a', title: 'ICS Export' }], 'ics').hits, ['a']);

// 1.6 AI 访问档位：下拉只放真值，空串（后端默认）显示成 readonly —— 否则会出现空白下拉框
eq('aiMode 空串 → readonly（后端默认）', u.aiModeValue(''), 'readonly');
eq('aiMode null → readonly', u.aiModeValue(null), 'readonly');
eq('aiMode readwrite', u.aiModeValue('readwrite'), 'readwrite');
eq('aiMode readonly', u.aiModeValue('readonly'), 'readonly');
eq('aiMode off', u.aiModeValue('off'), 'off');
eq('aiMode 未知值回落 readonly', u.aiModeValue('garbage'), 'readonly');
eq('aiMode 带空格', u.aiModeValue(' readwrite '), 'readwrite');

// ---------- 2) 栏目改名：界面「课表」0 处，「日程表」≥10 处 ----------
eq('界面已无「课表」', src.indexOf('课表'), -1);
eq('没有「课表」残留（正则兜底）', /课表/.test(src), false);
eq('「日程表」出现 ≥10 处', count(/日程表/g) >= 10, true);
has('日历卡标题改成日程表', /<summary[^>]*data-i18n="cal\.cardTitle"[^>]*>日程表（点击展开编辑）<\/summary>/);
has('今日可用时段空态文案', /今天没有日程/);
has('编辑器错误文案', /日程表不允许结束时间 24:00（最晚 23:55）/);
has('删除确认文案', /这一节日程会从日程表里移除/);
has('新增按钮文案', /id="calNewBtn">新增日程</);
has('搜索占位文案', /placeholder="搜索日程（\/）"/);

// 2.1 API 路径 / 数据结构 / localStorage key 一律没动（兼容）
has('绑定方法 SaveCalendar 未改名', /App\.SaveCalendar\(JSON\.stringify\(/);
has('绑定方法 DeleteCalendar 未改名', /App\.DeleteCalendar\(JSON\.stringify\(/);
has('绑定方法 ImportTimetable 未改名', /App\(\)\.ImportTimetable\(file\.name/);
lacks('前端没有直接引用 /api/calendar 路径', /\/api\/calendar/);
has('向导 localStorage key 未改', /const ONBOARD_KEY = "arbiter\.onboarded\.v2"/);
// 日历数据结构字段名没动（后端契约）
has('数据结构 start/end 未改', /start: toHHMM\(/);
has('数据结构 days 未改', /days: d\.days/);
has('数据结构 weeks 未改', /weeks: d\.orig\.weeks/);
has('数据结构 color 未改', /color: d\.orig\.color \|\| ""/);

// ---------- 3) 徽标：显示时间 + 可点击展开保留段 ----------
has('徽标是按钮（可点）', /<button[^>]*data-i18n-title="toolbar\.modeTitle"[^>]*id="mode"[^>]*class="mode busy"[^>]*type="button"/);
has('徽标有时间节点', /<span class="time" id="modeTime"><\/span>/);
has('setMode 用纯函数算文案', /const b = badgeTextFor\(st\);/);
has('徽标时间来自 state.currentReserved', /st\.currentReserved/);
has('徽标上课窗口来自 state.currentAway', /st\.currentAway/);
has('徽标点击展开保留段卡', /addEventListener\("click",[\s\S]{0,400}cardReserved/);
has('徽标点击滚动到可见处', /scrollIntoView\(\{ block: "center"/);
has('没有保留段时给提示', /当前没有保留段，可在展开的卡片里添加/);
has('颜色仍随 mode 切换', /el\.className = "mode " \+ \(mode === "available" \? "free" : "busy"\)/);
has('保留段卡有提示节点', /id="resvHint"/);

// ---------- 4) 设置抽屉：7 组 id / 导航 / 保存字段 / Esc / escHtml ----------
const drawerFrom = src.indexOf('id="settingsMask"');
const drawerTo = src.indexOf('id="toast"', drawerFrom);
if (drawerFrom < 0 || drawerTo < 0) { console.error('DRAWER_EXTRACT_FAIL'); process.exit(1); }
const drawer = src.slice(drawerFrom, drawerTo);
const hasD = (name, re) => eq(name, re.test(drawer), true);
const lacksD = (name, re) => eq(name, re.test(drawer), false);

has('抽屉容器', /id="settingsMask" class="set-mask" hidden/);
has('抽屉本体 role=dialog', /id="settingsDrawer" class="set-drawer" role="dialog"/);
has('齿轮入口', /id="settingsOpen" class="gear"/);
// 7 个分组面板 id
['General', 'Calendar', 'Resource', 'Access', 'Notify', 'Data', 'About'].forEach((g) => {
  hasD('分组面板 setPane' + g, new RegExp('id="setPane' + g + '"'));
  has('分组导航 data-setgroup=' + g.toLowerCase(), new RegExp('data-setgroup="' + g.toLowerCase() + '"'));
});
eq('7 个分组面板齐全', ['General', 'Calendar', 'Resource', 'Access', 'Notify', 'Data', 'About'].filter((g) => drawer.includes('id="setPane' + g + '"')).length, 7);
eq('7 个导航按钮', (drawer.match(/data-setgroup="/g) || []).length, 7);
// 常规：主题选择器（T18 接入，7 套预设由 JS 渲染）+ 缩放
hasD('主题选择器容器', /id="themeGrid" role="radiogroup"/);
hasD('自定义强调色（color 选择器 + 恢复默认）', /id="setAccent" type="color"[\s\S]{0,300}id="setAccentReset"/);
hasD('界面缩放仅 0.9/1/1.1/1.25', /<option value="0\.9">90%<\/option>[\s\S]{0,120}<option value="1">100%<\/option>[\s\S]{0,120}<option value="1\.1">110%<\/option>[\s\S]{0,120}<option value="1\.25">125%<\/option>/);
has('缩放走 CSS 变量', /--ui-scale/);
has('缩放应用在 body', /body \{ zoom: var\(--ui-scale, 1\); \}/);
// 日程表组
hasD('周期开始日输入', /id="setTerm" type="date"/);
hasD('周起始日选择', /id="setWeekStart"[\s\S]{0,160}<option[^>]*value="1"[^>]*>周一<\/option>[\s\S]{0,120}<option[^>]*value="7"[^>]*>周日<\/option>/);
hasD('显示时段起止', /id="setHourFrom" type="number" min="0" max="23"[\s\S]{0,400}id="setHourTo" type="number" min="1" max="24"/);
hasD('默认前缓冲', /id="setBefore" type="number" min="0" max="240"/);
hasD('默认后缓冲', /id="setAfter" type="number" min="0" max="240"/);
hasD('默认配色策略', /id="setColorMode"[\s\S]{0,160}自动（按名称配色）[\s\S]{0,160}固定色（沿用上次）/);
// 资源与准入
hasD('阈值只读占位', /资源阈值[\s\S]{0,200}下一批接/);
hasD('复用外部占用检测开关 1', /id="setForeignScan" type="checkbox"/);
hasD('复用外部占用检测开关 2', /id="setForeignUnknown" type="checkbox"/);
hasD('外部占用检测文案', /启用外部占用检测/);
// 访问与安全
hasD('AI 代理访问档位（三个真值 + 默认只读）', /id="setAi"[\s\S]{0,200}<option[^>]*value="readwrite"[^>]*>可读写<\/option>[\s\S]{0,160}<option[^>]*value="readonly"[^>]*>只读（默认）<\/option>[\s\S]{0,160}<option[^>]*value="off"[^>]*>禁止<\/option>/);
has('下拉取值走 aiModeValue 归一（避免空白框）', /setAi"\)\.value = aiModeValue\(s\.aiAccessMode\)/);
has('向导里的同一处也归一', /onbAi"\)\.value = aiModeValue\(s\.aiAccessMode\)/);
hasD('严格模式开关', /id="setStrict" type="checkbox"/);
hasD('局域网开关', /id="setLan" type="checkbox"/);
hasD('局域网端口', /id="setLanPort" type="number" min="0" max="65535"/);
hasD('令牌显示', /id="setToken"/);
hasD('令牌复制', /id="setCopyToken"/);
hasD('令牌按需显示按钮（默认不回读）', /id="setShowToken"/);
hasD('令牌轮换按钮', /id="setRotateToken"/);
hasD('防火墙脚本路径提示', /scripts\\lan-firewall\.ps1 -Action add -Port/);
hasD('重启黄条', /id="setRestartHint" hidden/);
// 通知（更新检查在 T18 移到「关于与更新」，这里只留任务提示）
hasD('任务开始提示开关', /id="setToastStart" type="checkbox"/);
hasD('任务结束提示开关', /id="setToastEnd" type="checkbox"/);
// 数据与历史
hasD('历史留存下拉', /id="setRetention"/);
hasD('历史留存选项永久（文案未改）', /<option[^>]*value="0"[^>]*>历史留存：永久<\/option>/);
hasD('历史留存选项自定义（文案未改）', /<option[^>]*value="custom"[^>]*>历史留存：自定义<\/option>/);
hasD('重新打开向导', /id="setReopenOnb"/);
hasD('导入时间表', /id="setImportBtn"/);
// 关于与更新
hasD('版本号节点', /id="setVersion"/);
hasD('运行信息节点', /id="setRuntime"/);
hasD('数据源/服务地址小节（原有锚点保留）', /<div[^>]*data-i18n="settings\.serviceAddress"[^>]*>服务地址<\/div>/);
hasD('服务地址只读展示', /id="setSvcAddr"/);
hasD('数据目录', /id="setDataDir"/);
hasD('日志目录', /id="setLogDir"/);
hasD('复制数据目录', /id="setCopyDataDir"/);
hasD('复制日志目录', /id="setCopyLogDir"/);
hasD('启动时检查更新开关（T18 接入，默认关）', /id="setUpdateCheckEnabled" type="checkbox"/);
hasD('检查更新按钮', /id="setUpdateCheckBtn"/);
// 底部按钮
eq('底部保存 + 关闭', /id="setDrawerCancel"[\s\S]{0,200}id="setSave"/.test(drawer), true);
eq('设置卡已从折叠卡改为抽屉', /id="cardSettings"/.test(src), false);

// 4.1 保存：提交的服务端字段全在（保存函数在 script 2，不在 drawer 片段里）
has('保存提交 termStart', /body\.termStart = term;/);
has('保存提交前缓冲', /body\.defaultBufferBefore = b;/);
has('保存提交后缓冲', /body\.defaultBufferAfter = a;/);
has('保存提交留存', /body\.historyRetentionDays = ret;/);
has('保存提交 aiAccessMode', /body\.aiAccessMode = /);
has('保存提交 lanAccess', /body\.lanAccess = /);
has('保存提交 lanPort', /body\.lanPort = port;/);
has('保存提交 localAuthRequired', /body\.localAuthRequired = !!\("\"setStrict\"|body\.localAuthRequired = !!\(\$?\("setStrict"\)/) || /body\.localAuthRequired = !!\(\$\("setStrict"\)/.test(src);
eq('localAuthRequired 有提交', /body\.localAuthRequired =/.test(src), true);
eq('foreignScanEnabled 有提交', /body\.foreignScanEnabled =/.test(src), true);
eq('foreignScanUnknown 有提交', /body\.foreignScanUnknown =/.test(src), true);
eq('servicePort 仍提交（不退化）', /body\.servicePort = svcPort;/.test(src), true);
eq('设置保存走统一封装（不改语义）', /App\.SaveSettings\(JSON\.stringify\(body\)\)/.test(src), true);
eq('restartRequired 仍被读取', /res\.restartRequired === true/.test(src), true);
eq('restartRequired 有黄色提示', /onb-msg\.warn/.test(src) && /需要重启服务生效/.test(src), true);

// 4.2 抽屉脚本：7 组导航切换 + Esc 关闭 + 令牌轮换 + 偏好存储
const drawerJsFrom = src.indexOf('// ---------- 设置抽屉：右上角齿轮打开');
const drawerJsTo = src.indexOf('</script>', drawerJsFrom);
const drawerJs = src.slice(drawerJsFrom, drawerJsTo);
const hasJ = (name, re) => eq(name, re.test(drawerJs), true);
hasJ('7 组常量', /const GROUPS = \["general", "calendar", "resource", "access", "notify", "data", "about"\]/);
hasJ('showGroup 切面板', /function showGroup\(name\)/);
hasJ('打开抽屉', /function openDrawer\(\)/);
hasJ('关闭抽屉', /function closeDrawer\(\)/);
hasJ('Esc 关闭抽屉', /e\.key !== "Escape"[\s\S]{0,200}closeDrawer\(\)/);
hasJ('Esc 用捕获阶段避免连带关掉日程表状态', /}, true\);/);
hasJ('点遮罩关闭', /e\.target === \$?\("settingsMask"\)/);
hasJ('轮换调 RotateLANToken', /App\(\)\.RotateLANToken\(\)/);
hasJ('轮换后提示桌面端需重启', /t\("token\.rotatedToast"\)/);
hasJ('目录来自 GetPaths', /App\(\)\.GetPaths\(\)/);
hasJ('版本来自 Version()', /App\(\)\.Version\(\)/);
hasJ('界面偏好写 localStorage', /setUiPrefs\(patch \|\| \{\}\)/);
has('偏好变更广播给日程表（script 2 订阅）', /onUiPrefs\(\(\) => \{/);
// Esc 只有在抽屉打开时才拦
hasJ('抽屉没开就不拦 Esc', /if \(\$\("settingsMask"\)\.hidden\) return;/);

// 4.3 抽屉里动态文本必须过 escHtml（≥5 处正面断言 + 反面不许裸拼）
const escUses = (drawerJs.match(/esc\(/g) || []).length;
eq('抽屉脚本 escHtml 使用 ≥5 处', escUses >= 5, true);
hasJ('esc 复用全局转义', /const esc = escHtml;/);
hasJ('运行信息 dbPath 转义', /esc\(info\.dbPath/);
hasJ('运行信息 baseUrl 转义', /esc\(info\.baseUrl/);
hasJ('版本号转义', /esc\(info\.version\)/);
hasJ('后端错误码转义', /esc\(res\.detail \|\| res\.error/);
hasJ('异常文本转义', /esc\(\(err && err\.message\) \|\| err\)/);
eq('没有空转义占位', /esc\(\)/.test(drawerJs), false);
// 反面：抽屉脚本里不许出现裸模板插值（动态值都走 esc 或 textContent）
lacksD('抽屉 HTML 里没有把 token 裸插进模板', /\$\{.*token/i);

// ---------- 5) 日历六项增强的锚点 ----------
// 5.1 视图切换：周 / 日 / 议程
has('视图 tabs 有稳定 id + aria-label（可访问性/自动化）', /id="calViewAgenda" [^>]*aria-label="议程视图"/);
has('日程表卡默认展开', /<details id="cardCalendar" open>/);
has('抽屉 7 组导航都有稳定 id', /id="setNavAccess"/);
has('视图 tabs', /data-calview="week"[\s\S]{0,200}data-calview="day"[\s\S]{0,200}data-calview="month"[\s\S]{0,200}data-calview="agenda"/);
has('setView 切换函数', /function setView\(v\)/);
has('议程渲染', /function renderAgenda\(st\)/);
has('议程 14 天', /for \(let i = 0; i < 14; i\+\+\)/);
has('日视图单列', /calCols"\)\.className = "cal-cols" \+ \(one \? " one-day" : ""\)/);
// 5.2 导航条
has('今天按钮', /id="calToday"/);
has('上一周按钮', /id="calPrev"[\s\S]{0,200}‹ 上一周/);
has('下一周按钮', /id="calNext"[\s\S]{0,200}下一周 ›/);
has('第 N 周标签', /id="calWeekLabel"/);
has('周次来自 weekNumberFor', /weekNumberFor\(anchorDate\(\), termStart\)/);
has('未设置周期开始日文案', /未设置周期开始日/);
has('锚点按周偏移', /function anchorDate\(\) \{ return addDays\(nowDate\(\), weekOffset \* 7\); \}/);
// 5.3 搜索筛选
has('搜索输入框', /id="calSearch" type="search"/);
has('命中高亮样式', /\.blk\.hit \{ outline: 2px solid var\(--accent\)/);
has('未命中降透明度样式', /\.blk\.dim \{ opacity: \.3;/);
has('渲染时应用命中/淡化', /\(f\.active \? \(hitSet\.has\(c\.id\) \? " hit" : " dim"\) : ""\)/);
// 5.4 拖选新建（与「拖动已有块改时间」不冲突）
has('拖选新建用虚线预览块', /\.blk\.ghost \{ background: var\(--field\); border: 1px dashed var\(--accent\)/);
has('ghost 只在空白列按下时创建', /if \(!blk\) \{[\s\S]{0,900}ghostDrag = \{/);
has('已有块优先命中（先查 .blk）', /const blk = e\.target\.closest\("\.blk"\);[\s\S]{0,80}if \(!blk\)/);
has('拖选落库走 SaveCalendar', /async function finishGhost\(\)[\s\S]{0,1400}App\.SaveCalendar/);
has('拖选默认标题「新事件」', /title: t\("cal\.newEvent"\)/);
has('原地松手仍打开编辑器（原行为）', /if \(!moved\) \{[\s\S]{0,400}fillEditor\(\{/);
// 5.5 导出 ICS
has('导出按钮', /id="calIcs"/);
has('导出函数', /function exportICS\(\)/);
has('导出调 icsFor', /text = icsFor\(items, \{ termStart:/);
has('导出 Blob + schedule.ics', /a\.download = "schedule\.ics"/);
has('导出用 text/calendar', /new Blob\(\[text\], \{ type: "text\/calendar;charset=utf-8" \}\)/);
// 5.6 快捷键
has('←/→ 切周', /e\.key === "ArrowLeft"[\s\S]{0,200}shiftWeek\(-1\)[\s\S]{0,300}e\.key === "ArrowRight"[\s\S]{0,120}shiftWeek\(1\)/);
has('T 回今天', /e\.key === "t" \|\| e\.key === "T"[\s\S]{0,120}goToday\(\)/);
has('/ 聚焦搜索', /e\.key === "\/"[\s\S]{0,300}calSearch/);
has('Esc 取消拖拽/编辑/选中', /if \(ghostDrag\) \{ cancelGhost\(\); return; \}[\s\S]{0,200}abortDrag\(\)[\s\S]{0,200}closeEditor\(\)/);
has('Delete 删除选中', /e\.key === "Delete" \|\| e\.key === "Backspace"[\s\S]{0,120}deleteSelected\(\)/);
has('在输入框里不抢快捷键', /const typing = t && \(t\.tagName === "INPUT"/);
// 选中态
has('选中样式 .selected', /\.blk\.selected \{/);
has('点击块即选中', /selectedId = d\.id; fillEditor\(\{ \.\.\.cur \}\);/);

// 5.7 现有功能不得回退：拖动移动 / 上下拉改时长 / 点击编辑 / 取色器 / 重叠标黄 / 16 色 / 自动清色
has('拖动移动仍在', /drag\.mode === "move"/);
has('上边拉伸仍在', /drag\.mode === "top"|e\.target\.classList\.contains\("top"\)/);
has('下边拉伸仍在', /en = clamp\(drag\.orig\.end \+ dMin, drag\.orig\.start \+ SNAP, LAST\)/);
has('横向换天仍在', /nextDayMove\(drag, hit\.day\)/);
has('重叠标黄仍在', /el\.className = "blk" \+ \(conf \? " conflict" : ""\)/);
has('重叠徽标仍在', /与同一天其它日程时间重叠/);
has('取色行仍在', /function renderColors\(\)/);
has('自动清色仍在', /data-color="" title="' \+ escHtml\(t\("editor\.autoColorTitle"\)\)/);
has('16 色板仍在', /BASE\.forEach\(\(c\) => \{/);
has('拖拽保存仍在', /if \(d\.end - d\.start < SNAP/);
// 指针丢失兜底（docs/DESKTOP.md §9.10）不能被这次改动打掉
has('blur 兜底仍在', /addEventListener\("blur",[\s\S]{0,400}if \(!drag\) return;/);
has('buttons===0 兜底仍在', /e\.buttons === 0/);

// T45：CPU 槽位语义的源码锚点（防止 render 退回只显示 utilization、或 i18n key 被删）
has('render 用 cpuCardText 渲染 CPU 卡', /\$\("cpu"\)\.textContent = cpuCardText\(c, st\.cpuSlots, t\)/);
has('i18n 有 stats.cpuSlots', /"stats\.cpuSlots":/);
has('i18n 有 stats.cpuVerdictSlots', /"stats\.cpuVerdictSlots":/);
has('i18n 有 stats.cpuVerdictUtil', /"stats\.cpuVerdictUtil":/);
has('i18n 有 stats.cpuMaxCore', /"stats\.cpuMaxCore":/);
lacks('dist 的用户可见文案里不再有「已满」', /"[^"\n]*已满[^"\n]*"/);

// T75-B：本地只读回退（服务未连接 → 桌面壳只读打开本地库；-allow-local-write 才可写）
has('本地只读横幅存在且默认隐藏', /<div id="localRoBanner" class="offline-banner ro-banner" role="status" hidden>/);
has('本地只读横幅中文标题', /"localRo\.title": "本地只读模式"/);
has('本地只读横幅英文标题', /"localRo\.title": "Local read-only mode"/);
has('横幅中文提示含服务未连接 + 修改被拒 + -allow-local-write', /"localRo\.hint": "服务未连接：[^"]*修改会被拒绝[^"]*-allow-local-write/);
has('横幅英文提示含 read-only 与 -allow-local-write', /"localRo\.hint": "Service not connected:[^"]*-allow-local-write/);
has('loadRuntimeInfo 按 readOnly 驱动横幅', /const roBanner = \$\("localRoBanner"\);[\s\S]{0,120}roBanner\.hidden = info\.readOnly !== true/);
has('运行信息展示只读回退文案', /if \(info\.readOnly === true\) parts\.push\(t\("runtime\.localReadOnly"\)\)/);
has('i18n 有 runtime.localReadOnly 中文', /"runtime\.localReadOnly": "只读回退（写操作被拒绝）"/);
has('i18n 有 runtime.localReadOnly 英文', /"runtime\.localReadOnly": "read-only fallback \(writes rejected\)"/);

// ---------- 6) 不引入外部资源 / 无框架 ----------
lacks('无外链 script', /<script[^>]+src=["']https?:\/\//);
has('本地内置二维码库 script', /<script[^>]+src="qrcode-generator\.js"/);
lacks('无外部样式表', /<link[^>]+rel="stylesheet"/);
lacks('无外链图片字体', /<(?:img|link)[^>]+https?:\/\//);
lacks('没有引入 React/Vue（保持零构建）', /react|vue\.js|cdn\./i);

console.log(`PASS=${pass} FAIL=${fail}`);
console.log(fail === 0 ? 'RESULT=OK' : 'RESULT=FAILED');
process.exit(fail === 0 ? 0 : 1);
