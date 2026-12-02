// T89 未来排期（两层可视化）回归测试。
// 仿 schedule.test.js / ui.test.js：只读本树的成品 dist/index.html。
//
// 四块：
//   1) 纯函数：时间解析/日期加减/列下标/块几何/区间条/优先级/置信度/窗口/来源/阻塞原因/
//      三态过滤/响应解析（含 404、error、形状不符 → 降级原因）；
//   2) 结构：卡位置（状态区之后、排期建议之前）、三态切换、天数选择、刷新、时间轴/窗口带/
//      fixed vs projected/置信度/区间条/当前时间线/详情/去批准/空态/降级文案的锚点；
//   3) i18n：fc.* 中英 key 齐全、占位符一致、en 无中文、静态文案都挂 data-i18n、动态文案走 t()；
//   4) 主题/响应式：颜色全部走主题 token（无写死色值）、深色主题块覆盖、窄屏内部滚动。
// 跑法：node scheduleui.test.js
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

// ---------- 1) 抽出「T89 未来排期纯函数」区块在 vm 里跑 ----------
const START = '// ---------- T89 未来排期纯函数（开始）----------';
const END = '// ---------- T89 未来排期纯函数（结束）----------';
const from = src.indexOf(START);
const to = src.indexOf(END, from);
if (from < 0 || to < 0 || to <= from) { console.error('EXTRACT_FAIL'); process.exit(1); }
const chunk = src.slice(from + START.length, to) + `
;globalThis.__fc = { fcISOFields, fcDateUTC, fcAddDays, fcToday, fcDayStart, fcHorizonDays,
  fcDayIndex, fcClampPct, fcParseForecast, fcBlockGeom, fcRangeSegments, fcColumnDays, fcTierClass,
  fcReasonKey, fcDurationKey, fcVisible, fcWindowAt, fcConfidenceKey, fcConfClass,
  fcWindowKey, fcWinClass, fcSourceKey, fcWindowLayer, fcIsScheduled };`;
const ctx = vm.createContext({ Math, String, Number, Array, Object, JSON, Date, RegExp, isFinite, NaN });
vm.runInContext(chunk, ctx);
const u = ctx.__fc;
if (!u) { console.error('NO_EXPORTS'); process.exit(1); }

// 1.1 ISO 解析 / 日期加减
eq('fcISOFields 解析 RFC3339 +08:00', u.fcISOFields('2026-12-07T09:00:00+08:00'),
  { date: '2026-12-07', hhmm: '09:00', minutes: 540 });
eq('fcISOFields 解析空格分隔', u.fcISOFields('2026-12-07 09:00:00'),
  { date: '2026-12-07', hhmm: '09:00', minutes: 540 });
eq('fcISOFields 无秒也认', u.fcISOFields('2026-12-07T23:05'), { date: '2026-12-07', hhmm: '23:05', minutes: 1385 });
eq('fcISOFields 非法串 → null', u.fcISOFields('明天早上'), null);
eq('fcISOFields 空串 / null → null', [u.fcISOFields(''), u.fcISOFields(null)], [null, null]);
eq('fcAddDays 同日 +1', u.fcAddDays('2026-12-07', 1), '2026-12-08');
eq('fcAddDays 跨月进位', u.fcAddDays('2026-01-31', 1), '2026-02-01');
eq('fcAddDays 跨年进位', u.fcAddDays('2026-12-31', 1), '2027-01-01');
eq('fcAddDays 负数回退', u.fcAddDays('2026-03-01', -1), '2026-02-28');
eq('fcAddDays 非法日期 → 空串', u.fcAddDays('not-a-date', 1), '');
eq('fcDateUTC 合法日期是数字', Number.isFinite(u.fcDateUTC('2026-12-07')), true);
eq('fcDateUTC 非法 → NaN', Number.isNaN(u.fcDateUTC('2026/12/07')), true);
eq('fcDayIndex 同一天 = 0', u.fcDayIndex('2026-12-07', '2026-12-07', 7), 0);
eq('fcDayIndex 第 3 天 = 2', u.fcDayIndex('2026-12-09', '2026-12-07', 7), 2);
eq('fcDayIndex horizon 之外 → -1', u.fcDayIndex('2026-12-20', '2026-12-07', 7), -1);
eq('fcDayIndex 早于起点 → -1', u.fcDayIndex('2026-12-06', '2026-12-07', 7), -1);
eq('fcClampPct 夹到 0..100', [u.fcClampPct(-5), u.fcClampPct(150), u.fcClampPct(42.5), u.fcClampPct('x')],
  [0, 100, 42.5, 0]);

// 1.2 时间轴起点 / 覆盖天数
eq('fcISOFields 解析 T88 的本地 naive ISO（无时区）', u.fcISOFields('2026-12-02T09:00:00'),
  { date: '2026-12-02', hhmm: '09:00', minutes: 540 });
eq('fcDayStart 优先 horizonStart（T88 预测区间真实起点）',
  u.fcDayStart({ horizonStart: '2026-12-07T21:30:00', generatedAt: '2026-12-07T21:00:00' }), '2026-12-07');
eq('fcDayStart 缺 horizonStart 时回退 generatedAt',
  u.fcDayStart({ generatedAt: '2026-12-07T08:00:00' }), '2026-12-07');
eq('fcDayStart 都没有 → 本地今天', /^\d{4}-\d{2}-\d{2}$/.test(u.fcDayStart({})), true);
eq('fcHorizonDays 响应 days 优先', u.fcHorizonDays({ days: 7 }, 3), 7);
eq('fcHorizonDays 缺省回退界面选择', u.fcHorizonDays({}, 3), 3);
eq('fcHorizonDays 夹到 1..14', [u.fcHorizonDays({ days: 99 }, 7), u.fcHorizonDays({ days: 0 }, 0)], [14, 7]);

// 1.3 块几何（时间轴定位）
const g1 = u.fcBlockGeom({ start: '2026-12-07T09:00:00+08:00', end: '2026-12-07T10:00:00+08:00' }, '2026-12-07', 7);
eq('fcBlockGeom 09:00–10:00 的 top/height', [g1.day, Math.round(g1.topPct * 100) / 100, Math.round(g1.heightPct * 100) / 100],
  [0, 37.5, 4.17]);
eq('fcBlockGeom 缺 start → null', u.fcBlockGeom({ end: '2026-12-07T10:00:00+08:00' }, '2026-12-07', 7), null);
eq('fcBlockGeom 不在 horizon 内 → null',
  u.fcBlockGeom({ start: '2026-12-20T09:00:00+08:00', end: '2026-12-20T10:00:00+08:00' }, '2026-12-07', 7), null);
const gCross = u.fcBlockGeom({ start: '2026-12-07T23:00:00+08:00', end: '2026-12-08T01:00:00+08:00' }, '2026-12-07', 7);
eq('fcBlockGeom 跨天 end 截到 24:00', [Math.round(gCross.heightPct * 100) / 100, gCross.crossDay], [4.17, true]);
const gNoEnd = u.fcBlockGeom({ start: '2026-12-07T09:00:00+08:00' }, '2026-12-07', 7);
eq('fcBlockGeom 缺 end → 按 30 分钟画', Math.round(gNoEnd.heightPct * 100) / 100, 2.08);
const gBad = u.fcBlockGeom({ start: '2026-12-07T10:00:00+08:00', end: '2026-12-07T09:00:00+08:00' }, '2026-12-07', 7);
eq('fcBlockGeom end 早于 start → 至少 1 分钟', gBad.endMin > gBad.startMin && gBad.heightPct < 0.1, true);
const gProj = u.fcBlockGeom({ estimatedStart: '2026-12-07T13:00:00+08:00', estimatedEnd: '2026-12-07T14:30:00+08:00' }, '2026-12-07', 7);
eq('fcBlockGeom 兼容预计项字段（estimatedStart/estimatedEnd）',
  [gProj.day, Math.round(gProj.topPct * 100) / 100, Math.round(gProj.heightPct * 100) / 100], [0, 54.17, 6.25]);
// T88 允许 fixed/window 跨零点（end 落在次日）；起点早于预测区间时从区间首日 00:00 画。
const gClip = u.fcBlockGeom({ start: '2026-12-06T23:00:00', end: '2026-12-07T01:00:00' }, '2026-12-07', 7);
eq('fcBlockGeom 起点早于 horizonStart → 裁到首日 00:00', [gClip.day, gClip.topPct, Math.round(gClip.heightPct * 100) / 100],
  [0, 0, 4.17]);
eq('fcBlockGeom 裁剪后按首日 00:00–01:00 画（不再跨天）', [gClip.crossDay, gClip.endMin], [false, 60]);

// 1.4 earliest–latest 区间条（T88 允许跨多天 → 按天切片）
const r1 = u.fcRangeSegments({ earliestStart: '2026-12-07T09:30:00', latestStart: '2026-12-07T11:00:00' }, '2026-12-07', 7);
eq('fcRangeSegments 同日区间 → 1 段', [r1.length, Math.round(r1[0].topPct * 100) / 100, Math.round(r1[0].heightPct * 100) / 100], [1, 39.58, 6.25]);
const rCross = u.fcRangeSegments({ earliestStart: '2026-12-07T23:00:00', latestStart: '2026-12-08T01:00:00' }, '2026-12-07', 7);
eq('fcRangeSegments 跨零点 → 切成 2 段（当天 + 次日）',
  rCross.map((s) => [s.day, Math.round(s.topPct * 100) / 100, Math.round(s.heightPct * 100) / 100]),
  [[0, 95.83, 4.17], [1, 0, 4.17]]);
const rWeek = u.fcRangeSegments({ earliestStart: '2026-12-07T22:00:00', latestStart: '2026-12-09T02:00:00' }, '2026-12-07', 7);
eq('fcRangeSegments 跨 3 天 → 3 段（中间整天满列）', rWeek.map((s) => s.day), [0, 1, 2]);
eq('fcRangeSegments 中间整天是满列', Math.round(rWeek[1].heightPct * 100) / 100, 100);
const rEq = u.fcRangeSegments({ earliestStart: '2026-12-07T09:00:00', latestStart: '2026-12-07T09:00:00' }, '2026-12-07', 7);
eq('fcRangeSegments 起止相同 → 至少 1 分钟高', rEq.length === 1 && rEq[0].heightPct > 0 && rEq[0].heightPct < 0.1, true);
eq('fcRangeSegments 缺字段 → []', u.fcRangeSegments({ earliestStart: '2026-12-07T09:00:00' }, '2026-12-07', 7), []);
const rRev = u.fcRangeSegments({ earliestStart: '2026-12-07T11:00:00', latestStart: '2026-12-07T09:00:00' }, '2026-12-07', 7);
eq('fcRangeSegments 最晚早于最早 → 自动交换', [rRev.length, Math.round(rRev[0].topPct * 100) / 100], [1, 37.5]);
eq('fcRangeSegments 超出 horizon 的部分被裁掉',
  u.fcRangeSegments({ earliestStart: '2026-12-07T22:00:00', latestStart: '2026-12-20T10:00:00' }, '2026-12-07', 3)
    .every((s) => s.day >= 0 && s.day < 3), true);
// 列数：horizon 跨几个自然日画几列（now 不是 0 点时 days=7 跨 8 个日期）
eq('fcColumnDays horizon 跨 8 个自然日', u.fcColumnDays({
  days: 7, horizonStart: '2026-12-02T20:27:00', horizonEnd: '2026-12-09T20:27:00',
}, 7), 8);
eq('fcColumnDays horizon 从 0 点开始 → 7 列', u.fcColumnDays({
  days: 7, horizonStart: '2026-12-02T00:00:00', horizonEnd: '2026-12-09T00:00:00',
}, 7), 7);
eq('fcColumnDays 缺 horizon → 回退 days', u.fcColumnDays({ days: 3 }, 7), 3);
eq('fcColumnDays 夹到 1..14', u.fcColumnDays({ days: 30, horizonStart: '2026-12-02T10:00:00', horizonEnd: '2027-01-01T10:00:00' }, 7), 14);

// 1.5 优先级 / 置信度 / 窗口 / 来源
eq('fcTierClass P-1..P3', ['P-1', 'P0', 'P1', 'P2', 'P3'].map((p) => u.fcTierClass(p, '')),
  ['prio-p-1', 'prio-p0', 'prio-p1', 'prio-p2', 'prio-p3']);
eq('fcTierClass priority 为空时用 tier', u.fcTierClass('', 'P1'), 'prio-p1');
eq('fcTierClass 小写 / 未知 → 默认 P2', [u.fcTierClass('p0'), u.fcTierClass('weird'), u.fcTierClass(null)],
  ['prio-p0', 'prio-p2', 'prio-p2']);
eq('fcConfidenceKey 三档', ['high', 'medium', 'low'].map(u.fcConfidenceKey), ['fc.confHigh', 'fc.confMedium', 'fc.confLow']);
eq('fcConfidenceKey 未知 / 空 → 低（不吹高）', [u.fcConfidenceKey('whatever'), u.fcConfidenceKey(''), u.fcConfidenceKey(null)],
  ['fc.confLow', 'fc.confLow', 'fc.confLow']);
eq('fcConfidenceKey 大小写不敏感', u.fcConfidenceKey('HIGH'), 'fc.confHigh');
eq('fcConfClass 归一', [u.fcConfClass('high'), u.fcConfClass('MEDIUM'), u.fcConfClass('x')], ['high', 'medium', 'low']);
eq('fcWindowKey 五类 + 未知', ['free', 'reserved', 'signin', 'away', 'class', 'weird'].map(u.fcWindowKey),
  ['fc.winFree', 'fc.winReserved', 'fc.winSignin', 'fc.winAway', 'fc.winClass', 'fc.winOther']);
eq('fcWinClass 只映射已知类型', ['free', 'class', 'weird', null].map(u.fcWinClass), ['free', 'class', 'other', 'other']);
eq('fcSourceKey 五类 + 未知', ['rule', 'window', 'signin', 'away', 'calendar', 'x'].map(u.fcSourceKey),
  ['fc.srcRule', 'fc.srcWindow', 'fc.srcSignin', 'fc.srcAway', 'fc.srcCalendar', 'fc.srcOther']);

// 1.6 时长来源 / 阻塞原因映射
eq('fcDurationKey history / fallback / 未知', ['history', 'fallback', 'weird', ''].map(u.fcDurationKey),
  ['fc.durationHistory', 'fc.durationFallback', 'fc.durationUnknown', 'fc.durationUnknown']);
eq('fcReasonKey 常见 code → i18n key', ['pending_approval', 'reserved_window', 'gpu_busy', 'blocked_by_dependency', 'signin_window', 'low_confidence'].map(u.fcReasonKey),
  ['fc.whyPendingApproval', 'fc.whyReserved', 'fc.whyGpu', 'fc.whyDependencyBlocked', 'fc.whySignin', 'fc.whyLowConfidence']);
// T88 的 6 个稳定阻塞码（docs/SCHEDULE-FORECAST.md §3.6）必须有中文映射
eq('fcReasonKey 覆盖 T88 全部 6 个稳定码',
  ['pending_approval', 'dependency_blocked', 'resource_conflict', 'window_wait', 'signin_window', 'insufficient_history'].map(u.fcReasonKey),
  ['fc.whyPendingApproval', 'fc.whyDependencyBlocked', 'fc.whyResourceConflict', 'fc.whyWindowWait', 'fc.whySignin', 'fc.whyInsufficientHistory']);
eq('fcReasonKey 大写也认', u.fcReasonKey('PENDING_APPROVAL'), 'fc.whyPendingApproval');
eq('fcReasonKey 未知 code → 空串（调用方原样显示）', [u.fcReasonKey('weird_code'), u.fcReasonKey('')], ['', '']);
// 窗口带层级：free 最底 → away → class → signin → reserved 最上
eq('fcWindowLayer 层级顺序', ['free', 'away', 'class', 'signin', 'reserved'].map(u.fcWindowLayer), [0, 1, 2, 3, 4]);
eq('fcWindowLayer 未知类型放最上层之后', [u.fcWindowLayer('weird'), u.fcWindowLayer('')], [5, 5]);
// estimatedStart 缺失 = 预测区间内排不上
eq('fcIsScheduled 有 estimatedStart → true', u.fcIsScheduled({ estimatedStart: '2026-12-07T10:00:00' }), true);
eq('fcIsScheduled 空 estimatedStart / 缺失 → false',
  [u.fcIsScheduled({ estimatedStart: '' }), u.fcIsScheduled({}), u.fcIsScheduled(null)], [false, false, false]);

// 1.7 三态过滤 / 窗口查找
eq('fcVisible fixed 模式', [u.fcVisible('fixed', 'fixed'), u.fcVisible('fixed', 'projected')], [true, false]);
eq('fcVisible projected 模式', [u.fcVisible('projected', 'fixed'), u.fcVisible('projected', 'projected')], [false, true]);
eq('fcVisible all / 非法模式都显示', [u.fcVisible('all', 'fixed'), u.fcVisible('', 'projected')], [true, true]);
const wins = [
  { type: 'free', start: '2026-12-07T00:00:00', end: '2026-12-07T07:00:00' },
  { type: 'class', start: '2026-12-07T08:00:00', end: '2026-12-07T09:40:00' },
];
eq('fcWindowAt 命中上课窗口', (u.fcWindowAt(wins, '2026-12-07', 8 * 60) || {}).type, 'class');
eq('fcWindowAt 命中免费窗口', (u.fcWindowAt(wins, '2026-12-07', 6 * 60) || {}).type, 'free');
eq('fcWindowAt 无窗口 → null', u.fcWindowAt(wins, '2026-12-07', 12 * 60), null);
eq('fcWindowAt 日期不匹配 → null', u.fcWindowAt(wins, '2026-12-08', 6 * 60), null);
// 跨天窗口：结束时间落在次日时，按「当天到 24:00」匹配（保守）
eq('fcWindowAt 跨天窗口按当天末尾处理',
  (u.fcWindowAt([{ type: 'signin', start: '2026-12-07T23:00:00', end: '2026-12-08T01:00:00' }], '2026-12-07', 23 * 60 + 30) || {}).type,
  'signin');

// 1.8 响应解析 / 降级原因
const okRaw = JSON.stringify({ ok: true, generatedAt: '2026-12-07T08:00:00+08:00', days: 7, fixed: [], projected: [], windows: [] });
eq('fcParseForecast 合法响应 → ok', u.fcParseForecast(okRaw).ok, true);
eq('fcParseForecast 合法响应保留 days', u.fcParseForecast(okRaw).data.days, 7);
eq('fcParseForecast 直接吃对象', u.fcParseForecast({ days: 3, fixed: [] }).ok, true);
eq('fcParseForecast 404 / not_found → notfound', u.fcParseForecast(JSON.stringify({ error: 'not_found', detail: '404' })).reason, 'notfound');
eq('fcParseForecast 端口缺失（字符串 error 带 404）→ notfound', u.fcParseForecast(JSON.stringify({ error: '404 not found' })).reason, 'notfound');
eq('fcParseForecast 其它 error → server + detail',
  [u.fcParseForecast(JSON.stringify({ error: 'internal', detail: '坏了' })).reason,
    u.fcParseForecast(JSON.stringify({ error: 'internal', detail: '坏了' })).detail], ['server', '坏了']);
eq('fcParseForecast 老服务端 {ok:true} → noshape', u.fcParseForecast('{"ok":true}').reason, 'noshape');
eq('fcParseForecast 非法 JSON → badjson', u.fcParseForecast('{bad').reason, 'badjson');
eq('fcParseForecast 空串 / null → noshape', [u.fcParseForecast(''), u.fcParseForecast(null)].map((r) => r.reason), ['noshape', 'noshape']);
eq('fcParseForecast null 对象 → noshape', u.fcParseForecast('null').reason, 'noshape');
eq('fcParseForecast 只有 days 也算有形状', u.fcParseForecast('{"days":7}').ok, true);

// ---------- 2) 结构锚点 ----------
eq('卡片位置：设备卡之后、排期建议之前',
  src.indexOf('id="devicesCard"') < src.indexOf('id="forecastCard"') &&
  src.indexOf('id="forecastCard"') < src.indexOf('id="foldSuggest"'), true);
has('卡片是 .card + data-state（降级状态可断言）', /<section class="card fc-card" id="forecastCard" data-state="loading">/);
has('三态切换按钮（已设定 / 预计 / 全部）',
  /id="fcModeFixed"[^>]*data-fcmode="fixed"[\s\S]{0,400}id="fcModeProjected"[^>]*data-fcmode="projected"[\s\S]{0,400}id="fcModeAll"[^>]*data-fcmode="all"/);
has('默认「全部」态（active + aria-pressed=true）', /id="fcModeAll"[^>]*aria-pressed="true"/);
has('天数选择 1/3/7，默认 7', /id="fcDays"[\s\S]{0,500}value="1"[\s\S]{0,200}value="3"[\s\S]{0,200}value="7" selected/);
has('刷新按钮', /id="fcRefresh"/);
has('窗口带五类样式', /\.fc-win\.win-class[\s\S]{0,600}\.fc-win\.win-reserved[\s\S]{0,600}\.fc-win\.win-signin[\s\S]{0,600}\.fc-win\.win-away[\s\S]{0,600}\.fc-win\.win-free/);
has('已设定块：实色背景 + 左侧实线（来源色）', /\.fc-blk\.fixed \{[^}]*background: var\(--accent-soft\)[^}]*border-left: 3px solid var\(--accent\)/);
has('预计块：虚线边框 + 斜纹背景', /\.fc-blk\.projected \{[^}]*border: 1px dashed var\(--prio-p1-ink\)[^}]*repeating-linear-gradient/);
has('置信度三档徽标样式', /\.fc-badge\.conf-high[\s\S]{0,200}\.fc-badge\.conf-medium[\s\S]{0,200}\.fc-badge\.conf-low/);
has('优先级色沿用既有 --prio-* token（P-1..P3 全档）',
  /\.fc-blk\.projected\.prio-p-1 \{ background-color: var\(--prio-p-1-bg\)[\s\S]{0,500}\.fc-blk\.projected\.prio-p3 \{ background-color: var\(--prio-p3-bg\)/);
has('earliest–latest 区间条样式', /\.fc-range \{/);
has('T88 conflicts 冲突条样式', /\.fc-conflicts \{[\s\S]{0,400}\.fc-conflict-chip/);
has('conflicts 容器存在', /id="fcConflicts"/);
has('排不上任务区样式', /\.fc-unscheduled \{[\s\S]{0,700}\.fc-unsched-row/);
has('排不上任务区容器存在', /id="fcUnscheduled"/);
has('当前时间线样式 + 「现在」标签', /\.fc-now \{[\s\S]{0,300}\.fc-now-label/);
has('详情面板样式（字段网格 + 阻塞原因 + 理由列表 + 动作区）',
  /\.fc-detail \{[\s\S]{0,900}\.fc-d-grid[\s\S]{0,400}\.fc-d-blocked[\s\S]{0,300}\.fc-d-reasons[\s\S]{0,300}\.fc-d-actions/);
has('时间轴在卡片内部横向滚动（窄屏不撑破页面）', /\.fc-timeline \{ overflow-x: auto;/);
has('窄屏媒体查询调小列高 + 收窄 grid min-width',
  /@media \(max-width: 719px\) \{[\s\S]{0,200}\.fc-card \{ --fc-h: 268px; \}[\s\S]{0,400}\.fc-grid \{ min-width: 560px; \}/);

// 渲染接线的源码断言（T89 脚本块内，按 token 存在性断言，不依赖定义顺序）
const t89Start = src.indexOf('// ---------- T89 未来排期（两层可视化：已设定');
const t89End = src.lastIndexOf('</script>');
if (t89Start < 0 || t89End <= t89Start) { console.error('T89_JS_EXTRACT_FAIL'); process.exit(1); }
const t89js = src.slice(t89Start, t89End);
const hasJs = (name, re) => eq(name, re.test(t89js), true);
hasJs('三通道取数：桌面绑定', /GetScheduleForecast/);
hasJs('三通道取数：HTTP fetch', /fetch\(url, \{/);
hasJs('三通道取数：失败都落到降级', /fcShowUnavailable/);
hasJs('桌面壳无绑定时用 GetRuntimeInfo 的 baseUrl 拼只读 GET',
  /GetRuntimeInfo\(\)[\s\S]{0,300}fcJoinURL\(info\.baseUrl, days\)/);
hasJs('只读 GET 路径是 /api/schedule/forecast?days=', /\/api\/schedule\/forecast\?days=/);
hasJs('同源页面直接用相对路径（浏览器/局域网）', /if \(\/\^https\?:\$\/\.test\(location\.protocol\)\) return fcJoinURL\("", days\)/);
hasJs('同源相对路径不拼空基址（fcJoinURL("") 返回 /api/... 本身）', /return b \? b \+ q : q;/);
hasJs('404 → notfound 单独处理', /if \(res\.status === 404\) return \{ ok: false, reason: "notfound" \}/);
hasJs('降级文案 key 是「排期预测暂不可用」', /fcShowUnavailable[\s\S]{0,800}fc\.unavailable/);
hasJs('三种空态文案 key（无数据 / 无待排任务 / 当前视图无条目）',
  /fc\.emptyNoData[\s\S]{0,500}fc\.emptyNoTasks[\s\S]{0,500}fc\.emptyMode/);
hasJs('fixed 块带来源徽标', /fcSourceKey\(item && item\.kind\)/);
hasJs('fixed 块按高度分级显示时间', /const showTime = geom\.heightPct >= 9\.7/);
hasJs('projected 块带「预计」徽标 + 置信度徽标', /fc\.projBadge/);
hasJs('预计块按优先级上色（fcTierClass）', /fcTierClass\(item && item\.priority, item && item\.tier\)/);
hasJs('earliest–latest 区间条渲染（按天切片）', /fcRangeSegments\(p, dayStart, days\)[\s\S]{0,160}fcRangeHTML/);
hasJs('区间条元素 class', /class="fc-range"/);
hasJs('当前时间线按今天 + 当前分钟定位', /class="fc-now"/);
hasJs('时间轴起点优先 horizonStart（T88 预测区间）', /const h = fcISOFields\(data && data\.horizonStart\)/);
hasJs('conflicts 渲染（条数 + message，只展示不改配置）',
  /function fcConflictsHTML\(conflicts\)[\s\S]{0,900}fc\.conflictCount/);
hasJs('summary 计数进 meta（fixed/projected/scheduled/blocked）',
  /summary\.scheduled[\s\S]{0,400}summary\.blocked[\s\S]{0,600}fcT\("fc\.meta"/);
hasJs('预测区间内排不上的任务单独列出（estimatedStart 为空）',
  /function fcUnscheduledHTML\(projected\)[\s\S]{0,500}fcIsScheduled/);
hasJs('窗口层级常量（free→away→class→signin→reserved）',
  /FC_WIN_LAYERS = \{ free: 0, away: 1, class: 2, signin: 3, reserved: 4 \}/);
hasJs('窗口渲染按层级稳定排序', /layerOrder\.forEach/);
lacks('不做「自动改配置」类入口（冲突只展示）', /fcConflictsHTML[\s\S]{0,900}Save[A-Z][A-Za-z]*\(/);
hasJs('详情展示窗口', /fc\.dFieldWindow/);
hasJs('详情展示阻塞原因（中文映射）', /fc\.dFieldBlocked/);
hasJs('详情展示理由列表', /fc\.dFieldReasons/);
hasJs('详情展示时长来源', /fcDurationKey\(item\.assumedDuration\)/);
hasJs('阻塞原因按中文映射（未知 code 原样显示）', /function fcWhyText\(code\)[\s\S]{0,400}fcReasonKey\(code\)/);
hasJs('「去批准」只定位既有待批准按钮', /function fcGoApprove\(taskId\)[\s\S]{0,900}#pending button\[data-approve\]/);
lacks('「去批准」不直接调用 ApproveTask（写操作留给用户）', /fcGoApprove[\s\S]{0,600}ApproveTask\(/);
hasJs('已设定项可跳到来源（课表 / 保留段 / 今日可用时段）',
  /function fcGoSource\(item\)[\s\S]{0,400}cardCalendar[\s\S]{0,200}cardReserved/);
hasJs('三态切换用 aria-pressed 表达', /setAttribute\("aria-pressed", on \? "true" : "false"\)/);
hasJs('切天数 / 刷新触发重新取数', /addEventListener\("change", \(\) => loadForecast\(\)\)/);
hasJs('只认最后一次请求（防旧响应覆盖）', /if \(seq !== fcSeq\) return;/);
hasJs('语言切换后重画动态区块', /onLangChange\(\(\) => \{[\s\S]{0,300}renderForecast\(fcData\)/);
hasJs('动态文本统一 escHtml 转义', /escHtml\(/);
eq('T89 脚本里 escHtml 使用 ≥ 20 处', (t89js.match(/escHtml\(/g) || []).length >= 20, true);
eq('T89 脚本里没有直接写中文的 textContent/innerHTML 赋值',
  [/\.textContent = "[^"]*[\u4e00-\u9fff]/, /\.innerHTML = '[^']*[\u4e00-\u9fff]/].some((re) => re.test(t89js)), false);

// ---------- 3) i18n：fc.* key 完整性 ----------
const I18N_START = '// ---------- T26 i18n';
const I18N_END = 'const fmtGB =';
const iFrom = src.indexOf(I18N_START);
const iTo = src.indexOf(I18N_END, iFrom);
if (iFrom < 0 || iTo <= iFrom) { console.error('I18N_EXTRACT_FAIL'); process.exit(1); }
const iCtx = vm.createContext({ Math, String, Number, Array, Object, JSON, Date, RegExp, Intl });
vm.runInContext(src.slice(iFrom, iTo) + ';globalThis.__i18n = { I18N };', iCtx);
const D = iCtx.__i18n.I18N;
const fcZh = Object.keys(D.zh).filter((k) => k.indexOf('fc.') === 0).sort();
const fcEn = Object.keys(D.en).filter((k) => k.indexOf('fc.') === 0).sort();
eq('fc.* 中文 key ≥ 70（两层可视化全量走 i18n）', fcZh.length >= 70, true);
eq('fc.* 中英 key 集合完全一致', fcEn, fcZh);
eq('fc.* 中文值全部非空且含汉字',
  fcZh.every((k) => typeof D.zh[k] === 'string' && D.zh[k].trim().length > 0 && /[\u4e00-\u9fff]/.test(D.zh[k])), true);
eq('fc.* 英文值全部非空且不含汉字',
  fcEn.every((k) => typeof D.en[k] === 'string' && D.en[k].trim().length > 0 && !/[\u4e00-\u9fff]/.test(D.en[k])), true);
const ph = (s) => [...String(s).matchAll(/\{(\w+)\}/g)].map((m) => m[1]).sort().join(',');
eq('fc.* 中英占位符一致', fcZh.filter((k) => ph(D.zh[k]) !== ph(D.en[k])), []);
// 静态 markup 里引用的 fc.* key 必须存在
const markupKeys = [...src.matchAll(/data-i18n(?:-title|-aria-label)?="(fc\.[^"]+)"/g)].map((m) => m[1]);
eq('markup 引用的 fc.* key 全部存在（中英）',
  [...new Set(markupKeys)].filter((k) => !D.zh[k] || !D.en[k]), []);
eq('markup 里至少 20 处 fc.* data-i18n', new Set(markupKeys).size >= 20, true);
// 脚本里 fcT("literal") 引用的 key 必须存在
const jsKeys = [...src.matchAll(/fcT\("(fc\.[^"]+)"/g)].map((m) => m[1]);
eq('脚本字面量 fcT 引用的 key 全部存在（中英）',
  [...new Set(jsKeys)].filter((k) => !D.zh[k] || !D.en[k]), []);
eq('脚本字面量 fcT 引用 ≥ 10 处', new Set(jsKeys).size >= 10, true);
// 中英确实不同（抽样，防止漏翻复制）
eq('抽样 fc.* 中英不同', ['fc.title', 'fc.modeFixed', 'fc.unavailable', 'fc.goApprove', 'fc.dFieldBlocked']
  .filter((k) => D.zh[k] === D.en[k]), []);
has('静态文案都挂 data-i18n（标题 / 副标题 / 说明）',
  /data-i18n="fc\.title"[\s\S]{0,400}data-i18n="fc\.subtitle"/);
has('说明行单独挂 data-i18n', /class="fc-note" data-i18n="fc\.note"/);
has('三态按钮 / 天数 / 刷新都挂 data-i18n',
  /data-i18n="fc\.modeFixed"[\s\S]{0,300}data-i18n="fc\.modeProjected"[\s\S]{0,300}data-i18n="fc\.modeAll"[\s\S]{0,600}data-i18n="fc\.days7"[\s\S]{0,400}id="fcRefresh"[^>]*data-i18n="fc\.refresh"/);
has('窗口带图例中英都走 data-i18n', /data-i18n="fc\.legendClass"[\s\S]{0,400}data-i18n="fc\.legendFree"/);
has('按钮 title 走 data-i18n-title', /id="fcRefresh"[^>]*data-i18n-title="fc\.refreshTitle"/);

// ---------- 4) 主题 / 响应式 / 安全 ----------
// 抽 T89 的 CSS 段：从 T89 注释到 T25 响应式注释
const cssFrom = src.indexOf('/* ---------- T89 未来排期（两层时间轴');
const cssTo = src.indexOf('/* ---------- T25 响应式', cssFrom);
if (cssFrom < 0 || cssTo <= cssFrom) { console.error('CSS_EXTRACT_FAIL'); process.exit(1); }
const fcCss = src.slice(cssFrom, cssTo);
eq('T89 样式里没有写死色值（全部主题 token）', (fcCss.match(/#[0-9a-fA-F]{3,8}\b/g) || []), []);
eq('T89 样式引用主题 token（若干）', ['var(--accent)', 'var(--resv-bg)', 'var(--warn-bg)', 'var(--prio-p0-bg)', 'var(--free)', 'var(--muted)']
  .every((v) => fcCss.indexOf(v) >= 0), true);
has('深色主题已覆盖 fc 用到的优先级 token（既有块）', /html\[data-theme="dark"\] \{[\s\S]{0,2600}--prio-p-1-bg: #43242a/);
eq('卡片区不引外部字体/图片', /url\(|@import|https?:\/\//.test(fcCss), false);
eq('T89 脚本里没有写死本机地址', /127\.0\.0\.1|localhost:|192\.168\./.test(src.slice(src.indexOf('T89 未来排期（两层可视化：已设定'), src.lastIndexOf('</script>'))), false);

console.log(`scheduleui.test.js: ${pass} passed, ${fail} failed`);
if (fail) process.exit(1);
console.log('RESULT=OK');
