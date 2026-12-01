// T31 议程视图（行内增删 / 多选批量 / 课程系列作用域）的回归测试。
// 仿 ui.test.js / popover.test.js：只读本树的成品 dist/index.html。
//
// 两块：
//   1) 用 vm 把「UI 纯函数」区块原样抽出来跑断言 —— 行 key（blockId@week）/ 单周日程识别 /
//      agendaInstances（哪一天出现哪一行）/ 行删除与批量删除影响计数 / 批量移动后的 days /
//      周次网格快捷（全选 / 单周 / 双周 / 1–8 / 9–16）/ 作用域三选一的参数构造。
//   2) 源码文本断言钉住结构：勾选框、行内 + × ⋯、浮动操作条、批量按钮、周次网格、
//      作用域单选、Esc 优先级顺序、动态文本必须过 escHtml、既有 T17/T28 锚点不回退。
// 跑法：node agenda.test.js
const fs = require('fs');
const vm = require('vm');
const path = require('path');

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
const find = (re) => { const m = re.exec(src); return m ? m[0] : ''; };

// ---------- 1) 抽出「UI 纯函数」区块在 vm 里跑 ----------
const START = 'const $ = (id) =>';
const END = '// ---------- UI 纯函数（结束）----------';
const from = src.indexOf(START);
const to = src.indexOf(END, from);
if (from < 0 || to < 0 || to <= from) { console.error('EXTRACT_FAIL'); process.exit(1); }
const chunk = src.slice(from, to) +
  '\n;globalThis.__ag = { agKey, parseAgKey, weeksList, isSingleWeek, calendarBody, dayOfWeek,' +
  ' singleWeekSeed, agendaInstances, rowDeletePlan, bulkDeletePlan, bulkDeleteConfirm,' +
  ' bulkMovePlan, bulkMoveConfirm, bulkWeekPlan, WEEK_GRID_MAX, weekGridShortcut, weekGridToggle,' +
  ' weekGridSummary, scopeSavePlan, scopeDeletePlan, weeksArrayFrom, weekNumberFor, parseDay, addDays, minsOf };';
const ctx = vm.createContext({ Math, String, Number, Array, Object, JSON, Date, RegExp, isFinite, Set });
vm.runInContext(chunk, ctx);
const u = ctx.__ag;
if (!u) { console.error('NO_EXPORTS'); process.exit(1); }

// ---------- 1.1 行 key：blockId + week（切换视图靠它保持选中）----------
eq('agKey 基本', u.agKey('c1', 15), 'c1@15');
eq('agKey 数字周次', u.agKey('cal-8a18e4e2', 16), 'cal-8a18e4e2@16');
eq('parseAgKey 往返', u.parseAgKey(u.agKey('c1', 15)), { id: 'c1', week: 15 });
eq('parseAgKey 周次为 null', u.parseAgKey(u.agKey('c1', null)), { id: 'c1', week: null });
eq('parseAgKey 空串不炸', u.parseAgKey(''), { id: '', week: null });
eq('agKey 与 parseAgKey 同源（同一个分隔符）', u.agKey('a', 3).split('@')[1], '3');
// 不同周次是不同 key（同一 Block 的相邻两周互不牵连）
eq('同一块不同周 key 不同', u.agKey('c1', 15) !== u.agKey('c1', 16), true);

// ---------- 1.2 单周日程识别（决定 × / 批量删除是整块删还是只减周）----------
eq('isSingleWeek 单周', u.isSingleWeek([15]), true);
eq('isSingleWeek 多周', u.isSingleWeek([15, 16]), false);
eq('isSingleWeek 空数组', u.isSingleWeek([]), false);
eq('isSingleWeek null（每周重复）', u.isSingleWeek(null), false);
eq('isSingleWeek "单周" 字符串不是数组', u.isSingleWeek('单周'), false);
eq('weeksList 排序', u.weeksList([17, 15, 16]), [15, 16, 17]);
eq('weeksList 非数组 → null', u.weeksList(null), null);
eq('weeksList 字符串周次 → null', u.weeksList('1-16'), null);
eq('weeksList 过滤非法数字', u.weeksList([15, 'x', 16]), [15, 16]);

// ---------- 1.3 日历请求体 / 单周种子（"+" 预填）----------
const b1 = { id: 'c1', title: '高等代数', days: [1, 3], start: '08:00', end: '09:40', weeks: [15, 16], bufferBefore: 10, bufferAfter: 30, color: '#1971c2' };
const body1 = u.calendarBody(b1);
eq('calendarBody 带 id', body1.id, 'c1');
eq('calendarBody days 复制', body1.days, [1, 3]);
eq('calendarBody 保留 weeks', body1.weeks, [15, 16]);
eq('calendarBody color 缺省空串', u.calendarBody({ id: 'x', title: 't', start: '08:00', end: '09:00' }).color, '');
eq('calendarBody days 缺省周一', u.calendarBody({ id: 'x' }).days, [1]);
eq('calendarBody 不改原对象', (u.calendarBody(b1).days.push(9), b1.days.length), 2);
eq('dayOfWeek 周一=1', u.dayOfWeek('2026-08-24'), 1);
eq('dayOfWeek 周日=7', u.dayOfWeek('2026-08-30'), 7);
eq('dayOfWeek 周三=3', u.dayOfWeek('2026-12-02'), 3);
eq('dayOfWeek 非法 → null', u.dayOfWeek('不是日期'), null);
// 2026-08-24 是第 1 周周一 → 2026-12-02 是第 15 周周三
eq('singleWeekSeed 周三 第15周', u.singleWeekSeed('2026-12-02', '2026-08-24'), { days: [3], weeks: [15] });
eq('singleWeekSeed 周一 第1周', u.singleWeekSeed('2026-08-24', '2026-08-24'), { days: [1], weeks: [1] });
eq('singleWeekSeed 无 termStart → weeks=null', u.singleWeekSeed('2026-12-02', '').weeks, null);
eq('singleWeekSeed 非法日期 → days=[1]', u.singleWeekSeed('', '').days, [1]);

// ---------- 1.4 agendaInstances：哪一天出现哪一行（14 天窗口的核心纯函数）----------
const blocks = [
  { id: 'c1', title: '高等代数', days: [1, 3], start: '08:00', end: '09:40', weeks: [15, 16, 17, 18], bufferBefore: 10, bufferAfter: 30, color: '#1971c2' },
  { id: 'c2', title: '程序设计', days: [3], start: '10:40', end: '12:15', weeks: [15] },
  { id: 'c3', title: '单周课', days: [2], start: '14:00', end: '15:35', weeks: '单周' },
  { id: 'c4', title: '艺术导论', days: [2], start: '16:00', end: '17:00', weeks: [16, 18] },
  { id: 'c5', title: '体育', days: [5], start: '08:50', end: '10:25', weeks: [15, 16] },
];
const dates = ['2026-11-30', '2026-12-01', '2026-12-02', '2026-12-03', '2026-12-04', '2026-12-07', '2026-12-08', '2026-12-09', '2026-12-11'];
const inst = u.agendaInstances(blocks, dates, '2026-08-24');
const keys = inst.map((x) => x.key);
eq('agendaInstances 行数', inst.length, 9);
eq('agendaInstances 第 15 周周一 c1', keys[0], 'c1@15');
eq('agendaInstances 第 3 行是 12-02 的 c1', [inst[2].key, inst[2].dateKey], ['c1@15', '2026-12-02']);
eq('同一块同周多天 → 同一个 key（选中按块+周）', inst.filter((x) => x.id === 'c1' && x.week === 15).length, 2);
eq('agendaInstances 12-01 只有单周课（第15周奇数）', inst.filter((x) => x.key === 'c3@15').length, 1);
eq('agendaInstances 12-02 两门课（08:00 与 10:40 排序）', inst.filter((x) => x.dateKey === '2026-12-02').map((x) => x.id), ['c1', 'c2']);
eq('agendaInstances 12-02 的 key 带第 15 周', inst.filter((x) => x.dateKey === '2026-12-02').map((x) => x.key), ['c1@15', 'c2@15']);
eq('agendaInstances 单周课第 16 周不出现', keys.indexOf('c3@16'), -1);
// 双周：只出现在偶数周（第 16 周），奇数周不出现
const evenInst = u.agendaInstances(
  [{ id: 'ce', title: '双周实验', days: [4], start: '14:00', end: '15:35', weeks: '双周' }],
  ['2026-12-03', '2026-12-10', '2026-12-17'], '2026-08-24');
eq('双周课只出现在第 16 周（偶数周）', evenInst.map((x) => x.week), [16]);
eq('双周课 key 带第 16 周', evenInst[0] && evenInst[0].key, 'ce@16');
eq('agendaInstances 艺术导论第 16 周出现', keys.indexOf('c4@16') >= 0, true);
eq('agendaInstances 艺术导论第 15 周不出现', keys.indexOf('c4@15'), -1);
eq('agendaInstances c5 第 16 周出现、第 17 周不出现', [keys.filter((k) => k === 'c5@16').length, keys.filter((k) => k === 'c5@17').length], [1, 0]);
eq('agendaInstances 带日期 key', inst[0].dateKey, '2026-11-30');
eq('agendaInstances 空输入', u.agendaInstances([], dates, '2026-08-24'), []);
eq('agendaInstances 非法日期跳过', u.agendaInstances(blocks, ['x'], '2026-08-24').length, 0);
// 没有 termStart → 周次 null，数组周次的块不出现（与旧实现一致：无法判定第几周就不显示）
eq('无 termStart 时带 weeks 的块不出现', u.agendaInstances(blocks, ['2026-12-01'], '').length, 0);

// ---------- 1.5 行删除计划：单周整块删 / 多周只减该周 ----------
const c1 = blocks[0], c2 = blocks[1], c3 = blocks[2];
const planSingle = u.rowDeletePlan(c2, 15);
eq('单周日程 × → 整块删除', planSingle.op, 'delete');
eq('单周日程删除原因', planSingle.reason, 'single-week');
const planTrim = u.rowDeletePlan(c1, 15);
eq('多周日程 × → 只减一周', planTrim.op, 'save');
eq('多周日程删除后剩余周次', planTrim.body.weeks, [16, 17, 18]);
eq('多周日程删除不改其它字段', [planTrim.body.title, planTrim.body.days, planTrim.body.start], ['高等代数', [1, 3], '08:00']);
eq('单周日程不会留下空 weeks', u.rowDeletePlan({ id: 'x', weeks: [15] }, 15).op, 'delete');
eq('每周重复（weeks=null）→ 整块删', u.rowDeletePlan({ id: 'x', title: 't', weeks: null, start: '08:00', end: '09:00' }, 15).op, 'delete');
eq('"单周"字符串无法减周 → 整块删', u.rowDeletePlan(c3, 15).op, 'delete');
eq('非法块 → null', u.rowDeletePlan(null, 15), null);
eq('rowDeletePlan 不删不存在的周（保留原 weeks）', u.rowDeletePlan(c1, 19).body.weeks, [15, 16, 17, 18]);

// ---------- 1.6 批量删除：确认框的「N 个时间块 / 影响 M 个周次」----------
const bulk = u.bulkDeletePlan(['c1@15', 'c1@16', 'c2@15'], blocks);
eq('批量删除 影响块数', bulk.blocks, 2);
eq('批量删除 影响周次数', bulk.weeks, 2);
eq('批量删除 行数', bulk.rows, 3);
eq('批量删除 只减周的块数', bulk.trims, 1);
eq('批量删除 整块删的块数', bulk.fullDeletes, 1);
eq('批量删除 deletes 列表', bulk.deletes, ['c2']);
eq('批量删除 updates 只剩 c1', bulk.updates.map((x) => x.id), ['c1']);
eq('批量删除 c1 剩余周次', bulk.updates[0].body.weeks, [17, 18]);
const bulkTxt = u.bulkDeleteConfirm(bulk);
eq('批量删除文案含「2 个时间块 / 影响 2 个周次」', bulkTxt.indexOf('2 个时间块 / 影响 2 个周次') >= 0, true);
eq('批量删除文案说明只减周/整块删', /只移除这几周/.test(bulkTxt) && /整块删除/.test(bulkTxt), true);
// 全选某块的所有周 → 整块删
const bulkAllWeeks = u.bulkDeletePlan(['c1@15', 'c1@16', 'c1@17', 'c1@18'], blocks);
eq('某块所有周都选中 → 整块删', [bulkAllWeeks.deletes, bulkAllWeeks.updates.length], [['c1'], 0]);
eq('只选单周日程 → 全整块删文案', /选中的都是单周日程/.test(u.bulkDeleteConfirm(u.bulkDeletePlan(['c2@15'], blocks))), true);
eq('批量删除忽略不存在的 key', u.bulkDeletePlan(['ghost@15'], blocks).blocks, 0);
eq('批量删除空选择', u.bulkDeletePlan([], blocks), { rows: 0, blocks: 0, weeks: 0, fullDeletes: 0, trims: 0, deletes: [], updates: [] });

// ---------- 1.7 批量移动到某天：时间不变、只改 day；多天块要警告 ----------
const move = u.bulkMovePlan(['c1@15', 'c5@15'], blocks, 5);
eq('批量移动 更新块数', move.updates.length, 2);
eq('批量移动 目标星期', move.day, 5);
eq('批量移动 days 变成 [5]', move.updates.map((x) => x.body.days), [[5], [5]]);
eq('批量移动 时间不变', move.updates.map((x) => [x.body.start, x.body.end]), [['08:00', '09:40'], ['08:50', '10:25']]);
eq('批量移动 多天块被列出警告', move.multiDay.map((x) => x.id), ['c1']);
eq('批量移动 单天块不警告', move.multiDay.length, 1);
const moveTxt = u.bulkMoveConfirm(move);
eq('批量移动文案含目标星期', moveTxt.indexOf('移动到周五') >= 0, true);
eq('批量移动文案说明收敛为单日', moveTxt.indexOf('收敛为只留周五') >= 0, true);
eq('批量移动 目标星期越界夹取', [u.bulkMovePlan([], blocks, 0).day, u.bulkMovePlan([], blocks, 9).day], [1, 7]);
eq('批量移动 同一块多行只更新一次', u.bulkMovePlan(['c1@15', 'c1@16'], blocks, 2).updates.length, 1);

// ---------- 1.8 批量改周次：覆盖各自 weeks ----------
const bw = u.bulkWeekPlan(['c1@15', 'c2@15'], blocks, [1, 2, 3]);
eq('批量改周次 块数', bw.blocks, 2);
eq('批量改周次 周数', bw.weeks, 3);
eq('批量改周次 覆盖 weeks', bw.updates.map((x) => x.body.weeks), [[1, 2, 3], [1, 2, 3]]);
eq('批量改周次 去重同一块', u.bulkWeekPlan(['c1@15', 'c1@16'], blocks, [4]).updates.length, 1);
eq('批量改周次 保持排序', u.bulkWeekPlan(['c1@15'], blocks, [5, 3]).updates[0].body.weeks, [3, 5]);

// ---------- 1.9 周次网格快捷函数（全选 / 清空 / 单周 / 双周 / 1–8 / 9–16）----------
eq('周次网格上限 20', u.WEEK_GRID_MAX, 20);
eq('快捷 全选', u.weekGridShortcut('all'), [1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17, 18, 19, 20]);
eq('快捷 单周', u.weekGridShortcut('odd'), [1, 3, 5, 7, 9, 11, 13, 15, 17, 19]);
eq('快捷 双周', u.weekGridShortcut('even'), [2, 4, 6, 8, 10, 12, 14, 16, 18, 20]);
eq('快捷 1–8', u.weekGridShortcut('1-8'), [1, 2, 3, 4, 5, 6, 7, 8]);
eq('快捷 9–16', u.weekGridShortcut('9-16'), [9, 10, 11, 12, 13, 14, 15, 16]);
eq('快捷 清空（clear 不在快捷表 → 空）', u.weekGridShortcut('clear'), []);
eq('快捷 未知 key → 空', u.weekGridShortcut('nope'), []);
eq('网格勾选 加一周', u.weekGridToggle([15], 16), [15, 16]);
eq('网格勾选 减一周', u.weekGridToggle([15, 16], 15), [16]);
eq('网格勾选 越界忽略', u.weekGridToggle([15], 21), [15]);
eq('网格勾选 0 周忽略', u.weekGridToggle([15], 0), [15]);
eq('网格摘要 3 周', u.weekGridSummary([1, 2, 3]), '将影响 3 周（勾上=加周，取消=删周）');
eq('网格摘要 空', u.weekGridSummary([]), '还没有勾选任何周次');
eq('网格摘要 null', u.weekGridSummary(null), '还没有勾选任何周次');

// ---------- 1.10 作用域三选一：仅本周 / 本课程全部 / 自定义周次 ----------
// 新增：没有原块，按自定义周次或输入框落库
const seedNew = u.scopeSavePlan({ title: '', days: [3], start: '08:00', end: '09:40', weeks: [15] }, { title: '新单周' }, 'all', 15, []);
eq('新增 1 个 save', seedNew.ops.length, 1);
eq('新增 不是拆分', seedNew.mode, 'new');
eq('新增 保留种子周次', seedNew.ops[0].body.weeks, [15]);
// 仅本周（多周块）→ 原块减周 + 新建单周块（不带 id）
const split = u.scopeSavePlan(c1, { title: '高等代数（改）' }, 'week', 15, []);
eq('仅本周 → 两次保存（拆）', split.ops.length, 2);
eq('仅本周 mode=split', split.mode, 'split');
eq('仅本周 原块剩余周次', split.ops[0].body.weeks, [16, 17, 18]);
eq('仅本周 新建块 weeks=[该周]', split.ops[1].body.weeks, [15]);
eq('仅本周 新建块不带 id', Object.prototype.hasOwnProperty.call(split.ops[1].body, 'id'), false);
eq('仅本周 修改落到新建块', split.ops[1].body.title, '高等代数（改）');
eq('仅本周 新建块复制 days', split.ops[1].body.days, [1, 3]);
eq('仅本周 有影响摘要', /第 15 周/.test(split.note) && /剩 3 周/.test(split.impact), true);
// 仅本周（本来就只有一周）→ 整块保存，不拆
const singleScope = u.scopeSavePlan(c2, { title: '程序设计（改）' }, 'week', 15, []);
eq('仅本周 单周块不拆', [singleScope.ops.length, singleScope.mode, singleScope.ops[0].body.id], [1, 'all', 'c2']);
eq('仅本周 单周块保留 weeks', singleScope.ops[0].body.weeks, [15]);
// 仅本周（每周重复 weeks=null）→ 整块保存
const everyWeek = u.scopeSavePlan({ id: 'x', title: 't', days: [1], start: '08:00', end: '09:00', weeks: null }, { title: 't2' }, 'week', 15, []);
eq('仅本周 每周重复块整块保存', [everyWeek.ops.length, everyWeek.mode], [1, 'all']);
// 本课程全部 → 整块保存，周次来自输入框
const allScope = u.scopeSavePlan(c1, { title: '全部改', weeks: '1-16' }, 'all', 15, []);
eq('本课程全部 一次保存', allScope.ops.length, 1);
eq('本课程全部 mode=all', allScope.mode, 'all');
eq('本课程全部 用输入框周次', allScope.ops[0].body.weeks, '1-16');
eq('本课程全部 影响摘要', allScope.impact, '整块保存：影响 4 周');
// 自定义周次 → 覆盖成网格勾选结果
const custom = u.scopeSavePlan(c1, { title: '自定义改' }, 'custom', 15, [9, 3, 5]);
eq('自定义周次 一次保存', custom.ops.length, 1);
eq('自定义周次 mode=custom', custom.mode, 'custom');
eq('自定义周次 覆盖 weeks 且排序', custom.ops[0].body.weeks, [3, 5, 9]);
eq('自定义周次 影响摘要', custom.impact, '将影响 3 周（勾上=加周，取消=删周）');
// 其它字段原样保留
const keep = u.scopeSavePlan(c1, {}, 'all', 15, []).ops[0].body;
eq('作用域保存保留 buffer/配色', [keep.bufferBefore, keep.bufferAfter, keep.color], [10, 30, '#1971c2']);
eq('作用域保存保留 days', keep.days, [1, 3]);

// ---------- 1.11 作用域删除 ----------
const delWeek = u.scopeDeletePlan(c1, 'week', 15);
eq('仅本周删除 → 只减该周', [delWeek.op, delWeek.body.weeks], ['save', [16, 17, 18]]);
eq('仅本周删除 说明保留几周', /保留其余 3 周/.test(delWeek.note), true);
eq('仅本周删除单周块 → 整块删', u.scopeDeletePlan(c2, 'week', 15).op, 'delete');
eq('本课程全部删除 → 整块删', u.scopeDeletePlan(c1, 'all', 15).op, 'delete');
eq('自定义周次删除 → 整块删', u.scopeDeletePlan(c1, 'custom', 15).op, 'delete');
eq('作用域删除 无块 → null', u.scopeDeletePlan(null, 'week', 15), null);

// ---------- 2) 源码结构：议程行内增删 ----------
has('议程行有勾选框', /type="checkbox" class="ag-check" data-agcheck=/);
has('勾选框带可访问名', /aria-label="' \+ esc\(t\("cal\.agendaSelectAria"/);
has('行内 + 按钮（新建单周日程）', /data-agadd="/);
has('行内 × 按钮（删除这一条）', /data-agdel="/);
has('行内 ⋯ 按钮（更多操作）', /data-agmore="/);
has('⋯ 菜单三项 编辑/加一周/减一周', /data-agmenu="edit"[\s\S]{0,400}data-agmenu="addweek"[\s\S]{0,400}data-agmenu="subweek"/);
has('✓ 选中态（.selected 高亮边框）', /\.ag-row\.selected \{ background: var\(--accent-soft\); box-shadow: inset 0 0 0 2px var\(--accent\); \}/);
has('行内操作 hover 才显示', /\.ag-row:hover \.ag-acts/);
has('"+ 单周日程" 语义：days=[该天] + weeks=[该周]', /function agAddFromRow\(key\)[\s\S]{0,900}weeks: wk > 0 \? \[wk\] : null/);
has('新增预填该日期所在周次', /data-agweek=/);
has('× 删除走二次确认', /async function agDeleteRow\(key\)[\s\S]{0,1400}askConfirm/);
has('× 多周只移除该周（确认框写明）', /t\("editor\.removeWeekConfirmTitle", \{ title: title, week: p\.week \}\)/);
has('× 删除调 DeleteCalendar 或 SaveCalendar', /async function agDeleteRow\(key\)[\s\S]{0,2200}DeleteCalendar[\s\S]{0,600}SaveCalendar/);
has('⋯ 加一周/减一周走 SaveCalendar', /async function agShiftWeeks\(key, dir\)[\s\S]{0,1200}SaveCalendar/);

// ---------- 3) 多选与批量操作 ----------
has('窄屏 <720px 勾选框默认隐藏', /@media \(max-width: 719px\)[\s\S]{0,200}\.ag-row \.ag-check \{ display: none; \}/);
has('选择模式后才显示勾选框', /\.cal-agenda\.selecting \.ag-row \.ag-check \{ display: inline-block; \}/);
has('「选择」按钮进选择模式', /id="calSelectBtn"/);
has('选择按钮切换 selMode', /e\.target\.id === "calSelectBtn"\) \{ setSelMode\(!selMode\); return; \}/);
has('Shift 连选（锚点整段）', /e\.shiftKey && ai >= 0 && bi >= 0/);
has('Ctrl 点选切换', /e\.ctrlKey \|\| e\.metaKey/);
has('全选/清除入口', /id="agBulkAll"[\s\S]{0,600}id="agBulkClear"/);
has('Ctrl+A 议程内全选', /e\.key === "a" \|\| e\.key === "A"\) && view === "agenda"/);
has('Space 切换选中', /agRow && e\.key === " "/);
has('Delete 删除选中（多选优先）', /if \(selKeys\.size\) \{ e\.preventDefault\(\); agBulkDelete\(\); \}/);
has('浮动操作条容器', /<div[^>]*data-i18n-aria-label="bulk\.aria"[^>]*id="agBulk"[^>]*role="toolbar"[^>]*hidden>/);
has('浮动条显示「已选 N 项」', /\$\("agBulkN"\)\.textContent = t\("bulk\.selected", \{ n: selKeys\.size \}\)/);
has('浮动条 批量删除按钮', /id="agBulkDel"/);
has('浮动条 批量改周次按钮', /id="agBulkWeeks"/);
has('浮动条 批量移动到某天按钮', /id="agBulkMove"/);
has('浮动条 导出 ICS 按钮', /id="agBulkIcs"/);
has('浮动条 取消按钮', /id="agBulkCancel"/);
has('删除确认含「N 个时间块 / 影响 M 个周次」', /t\("bulk\.deleteHead", \{ blocks: plan\.blocks \|\| 0, weeks: plan\.weeks \|\| 0 \}\)/);
has('批量删除按块归并（块数/周数/只减周/整块删）', /function bulkDeletePlan\(keys, calendar\)[\s\S]{0,1600}fullDeletes/);
has('批量改周次覆盖各自 weeks', /function bulkWeekPlan\(keys, calendar, weeks\)[\s\S]{0,900}weeks: arr\.slice\(\)/);
has('批量移动到某天只改 days', /function bulkMovePlan\(keys, calendar, targetDay\)[\s\S]{0,1200}days: \[day\]/);
has('移动到某天时间不变（只带 days）', /Object\.assign\(calendarBody\(c\), \{ days: \[day\] \}\)/);
has('多天块收敛为单日警告', /function bulkMoveConfirm\(plan\)[\s\S]{0,900}t\("bulk\.moveMulti"/);
has('移动到某天浮层 7 个星期按钮', /data-agmoveday="/);
has('导出 ICS 只导选中项', /function agSelectedICS\(st\)[\s\S]{0,900}icsFor\(blocks/);
has('导出选中 ICS 文件名叫 schedule-selected.ics', /a\.download = "schedule-selected\.ics"/);
has('导出选中前有选中判断', /function agExportICS\(\)[\s\S]{0,200}if \(!selKeys\.size\) return;/);
has('无感验证可读选中 ICS 文本', /window\.__agSelectedICS = \(\) => agSelectedICS\(state\)/);

// ---------- 4) 课程系列编辑（作用域三选一 + 周次网格）----------
has('作用域单选 仅本周', /name="ceScopeR" value="week" \/><span data-i18n="editor\.scopeWeek">仅本周<\/span>/);
has('作用域单选 本课程全部', /name="ceScopeR" value="all" checked \/><span data-i18n="editor\.scopeAll">本课程全部<\/span>/);
has('作用域单选 自定义周次', /name="ceScopeR" value="custom" \/><span data-i18n="editor\.scopeCustom">自定义周次<\/span>/);
has('保存前影响摘要节点', /id="ceImpact"/);
has('影响摘要随作用域更新', /function updateScopeImpact\(\)/);
has('仅本周 = 拆出单周块（scopeSavePlan split）', /mode: "split"/);
has('仅本周新建块不带 id', /delete single\.id;/);
has('本课程全部 = 整块保存', /本课程全部：修改作用于整块/);
has('自定义周次 = 网格覆盖 weeks', /base\.weeks = weeksList\(customWeeks\) \|\| \[\];/);
has('周次网格 1–20 个 checkbox', /for \(let w = 1; w <= WEEK_GRID_MAX; w\+\+\)/);
has('周次网格快捷 全选/清空/单周/双周/1–8/9–16', /\["all", "bulk\.all"\], \["clear", "week\.clear"\], \["odd", "week\.odd"\], \["even", "week\.even"\], \["1-8", "week\.1-8"\], \["9-16", "week\.9-16"\]/);
has('周次网格勾选状态同步', /function weekGridChecked\(host\)/);
has('周次网格提示「将影响 N 周」', /t\("bulk\.weeksImpact", \{ n: n \}\)/);
has('编辑面板里也有周次网格', /id="ceGrid" data-wkgrid="ce"/);
has('删除按钮随作用域改名', /删除本周/);

// ---------- 5) Esc 优先级：确认框 > 弹层 > 选择模式 > 抽屉 ----------
const escBody = find(/if \(e\.key === "Escape"\) \{[\s\S]{0,1200}?\n      \}\n      \/\/ 管理列表条目/);
eq('Esc 分支存在', escBody.length > 0, true);
const escIdx = (s) => escBody.indexOf(s);
eq('Esc 优先级：确认框最前', escIdx('if (!$("mask").hidden) return;') >= 0, true);
eq('Esc 优先级：周次浮层在保留段弹层前', escIdx('if (weekPopOpen())') < escIdx('if (popOpen() && $("mask").hidden)'), true);
eq('Esc 优先级：移动到某天浮层在保留段弹层前', escIdx('if (movePopOpen())') < escIdx('if (popOpen() && $("mask").hidden)'), true);
eq('Esc 优先级：弹层在选择模式前', escIdx('if (popOpen() && $("mask").hidden)') < escIdx('if (selMode || selKeys.size)'), true);
eq('Esc 优先级：选择模式在单块选中前', escIdx('if (selMode || selKeys.size)') < escIdx('if (selectedId) { selectBlock(null); return; }'), true);
has('抽屉 Esc 让路给日历层', /if \(calendarEscOwns\(\)\) return;/);
has('日历层暴露给抽屉判断', /window\.__calEscLayer = calEscLayer;/);
has('确认框 Esc 不再连带关下层（stopImmediatePropagation）', /e\.stopImmediatePropagation\(\); closeDialog\(false\);/);

// ---------- 6) 不破坏既有（T17/T28）----------
has('周/日/议程三视图仍在', /data-calview="week"[\s\S]{0,200}data-calview="day"[\s\S]{0,200}data-calview="agenda"/);
has('议程 14 天窗口仍在', /for \(let i = 0; i < 14; i\+\+\)/);
has('拖选新建仍在', /\.blk\.ghost \{ background: var\(--field\); border: 1px dashed var\(--accent\)/);
has('保留段弹层仍在', /function openResvPop\(anchor, rec\)/);
has('设置抽屉仍在', /id="settingsMask"/);
has('全局 escHtml 仍在', /const escHtml = \(s\) =>/);
has('编辑器取色行仍在', /function renderColors\(\)/);
has('16 色板仍在', /BASE\.forEach\(\(c\) => \{/);
has('重叠标黄仍在', /重叠/);
has('拖拽保存仍在', /if \(d\.end - d\.start < SNAP/);
has('←/→ 切周仍在', /e\.key === "ArrowLeft"[\s\S]{0,200}shiftWeek\(-1\)/);
has('T 回今天仍在', /e\.key === "t" \|\| e\.key === "T"/);
has('/ 聚焦搜索仍在', /e\.key === "\/"[\s\S]{0,300}calSearch/);
has('单块选中仍可 Delete（原行为）', /if \(selectedId\) \{ e\.preventDefault\(\); deleteSelected\(\); return; \}/);
has('视图切换不丢多选（setView 不清 selKeys）', /function setView\(v\)[\s\S]{0,400}agMenuKey = null;[\s\S]{0,200}renderCal\(state\)/);
eq('setView 里没有 selKeys.clear', /function setView\(v\)[\s\S]{0,400}selKeys\.clear/.test(src), false);
has('周/日视图也高亮多选项', /const selByKeys = selKeys\.size > 0/);
has('点议程行编辑默认作用域=仅本周', /scopeWeek: Number\(ag\.dataset\.agweek\) \|\| null, scopeDefault: "week"/);
has('周/日视图点块编辑仍原样（不回退）', /selectedId = d\.id; fillEditor\(\{ \.\.\.cur \}\);/);

// 动态文本一律 escHtml：议程行里没有裸插值
lacks('议程行没有裸插值 c.title', /\$\{c\.title\}/);
lacks('议程行没有裸插值 it.week', /\$\{it\.week\}/);
lacks('没有裸插值 blockId', /\$\{blockId\}/);
has('议程行标题过 esc', /'<span class="tt">' \+ esc\(c\.title \|\| t\("cal\.newEvent"\)\)/);
has('议程行日期头过 esc', /'<div class="ag-day">' \+ esc\(head\)/);
has('批量删除文案走纯函数（不裸拼 title）', /function bulkDeleteConfirm\(plan\)/);
eq('议程相关 esc( 使用 ≥8 处', count(/esc\(it\.key\)/g) >= 8, true);

// ---------- 7) 不引入外部资源 / 不改 API ----------
lacks('无外链 script', /<script[^>]+src=/);
lacks('无外部样式表', /<link[^>]+rel="stylesheet"/);
lacks('没有新增 Go 绑定名（仍是 SaveCalendar/DeleteCalendar）', /App\.(SaveCalendar2|DeleteCalendar2|MoveCalendar|BulkCalendar)/);
has('批量操作仍走现有 SaveCalendar', /window\.go\.main\.App\.SaveCalendar\(JSON\.stringify\(b\)\)/);
has('批量删除仍走现有 DeleteCalendar', /window\.go\.main\.App\.DeleteCalendar\(JSON\.stringify\(\{ id \}\)\)/);

console.log(`PASS=${pass} FAIL=${fail}`);
console.log(fail === 0 ? 'RESULT=OK' : 'RESULT=FAILED');
process.exit(fail === 0 ? 0 : 1);
