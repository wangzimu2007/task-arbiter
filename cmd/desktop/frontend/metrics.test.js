// T34 资源趋势 前端回归测试 —— 仿 ui.test.js / priority.test.js：只读本树的成品 dist/index.html。
//
// 两块：
//   1) 用 vm 把「metrics 纯函数」区块原样抽出来跑断言 —— 桶自动选择 / 点序列转换 /
//      百分比与时间格式化 / 折线·面积 SVG path / hover 最近点 / 图表几何。
//      抽的是**成品源码里的同一份实现**，不是测试里另抄一份，所以界面改坏了这里会红。
//   2) 源码文本断言：卡片在状态卡之后、24h/7d 切换、三色主题 token（深色变体）、
//      三态、i18n key（zh/en 都有）、GetMetricsHistory 调参、动态文本过 escHtml。
// 跑法：node metrics.test.js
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

// ---------- 1) 抽出「metrics 纯函数」区块在 vm 里跑 ----------
const START = '// ---------- metrics 纯函数（开始）----------';
const END = '// ---------- metrics 纯函数（结束）----------';
const from = src.indexOf(START);
const to = src.indexOf(END, from);
if (from < 0 || to < 0 || to <= from) { console.error('EXTRACT_FAIL'); process.exit(1); }
const chunk = src.slice(from, to) +
  '\n;globalThis.__metrics = { METRICS_RANGES, METRICS_BUCKETS, METRICS_GEOM,' +
  ' metricsRangeMs, metricsBucketForRange, metricsHistoryQuery, metricsBucketKey,' +
  ' metricsPointsToSeries, metricsHasValue, metricsHasGpu, metricsTotalSamples,' +
  ' metricsPctText, metricsClock, metricsDay, metricsAxisLabel, metricsDateTime, metricsRound1,' +
  ' metricsX, metricsY, metricsLinePath, metricsAreaPath, metricsNearestIndex,' +
  ' metricsChartGeom };';
const ctx = vm.createContext({ Math, String, Number, Array, Object, JSON, Date, RegExp, isFinite });
vm.runInContext(chunk, ctx);
const u = ctx.__metrics;
if (!u) { console.error('NO_EXPORTS'); process.exit(1); }

// 1.1 range → 自动桶：必须与服务端默认一致（24h→5m、7d→15m、30d→1h）
eq('bucket 24h → 5m', u.metricsBucketForRange('24h'), '5m');
eq('bucket 7d → 15m', u.metricsBucketForRange('7d'), '15m');
eq('bucket 30d → 1h', u.metricsBucketForRange('30d'), '1h');
eq('bucket 未知 range 兜底 5m', u.metricsBucketForRange('week'), '5m');
eq('range 毫秒 24h', u.metricsRangeMs('24h'), 24 * 3600 * 1000);
eq('range 毫秒 7d', u.metricsRangeMs('7d'), 7 * 24 * 3600 * 1000);
eq('range 毫秒未知兜底 24h', u.metricsRangeMs('x'), 24 * 3600 * 1000);
eq('historyQuery(7d) → {7d, 15m}', u.metricsHistoryQuery('7d'), { range: '7d', bucket: '15m' });
eq('historyQuery(空) → 24h', u.metricsHistoryQuery(undefined), { range: '24h', bucket: '5m' });
eq('historyQuery(未知) 兜底 24h', u.metricsHistoryQuery('90d'), { range: '24h', bucket: '5m' });
eq('bucketKey 5m', u.metricsBucketKey('5m'), 'metrics.bucket.5m');
eq('bucketKey 非法兜底 5m', u.metricsBucketKey('2m'), 'metrics.bucket.5m');

// 1.2 点序列转换：按时间升序、坏时间跳过、数值缺失 → null（断线，不画 0）
const pts = [
  { t: '2026-12-02T09:10:00+08:00', cpu: 30, ramPct: 44.4, vramPct: null, gpuUtil: null, samples: 5 },
  { t: '2026-12-02T09:00:00+08:00', cpu: 10, ramPct: 40, vramPct: 25.5, gpuUtil: 7, samples: 5 },
  { t: '2026-12-02T09:05:00+08:00', cpu: null, ramPct: 42, samples: 5 },
  { t: 'not-a-time', cpu: 99, samples: 5 },
];
const cpuSeries = u.metricsPointsToSeries(pts, 'cpu');
eq('点序列条数（坏时间跳过）', cpuSeries.length, 3);
eq('点序列按时间升序', cpuSeries.map((p) => p.v), [10, null, 30]);
eq('点序列 t 是毫秒', cpuSeries[0].t, Date.parse('2026-12-02T09:00:00+08:00'));
eq('点序列空输入', u.metricsPointsToSeries(null, 'cpu'), []);
eq('hasValue 有值 true', u.metricsHasValue(u.metricsPointsToSeries(pts, 'ramPct')), true);
eq('hasValue 全 null false', u.metricsHasValue(u.metricsPointsToSeries([{ t: '2026-12-02T09:00:00+08:00', vramPct: null }], 'vramPct')), false);
eq('hasGpu 有 vram 数据 true', u.metricsHasGpu(pts), true);
eq('hasGpu 全空 false', u.metricsHasGpu([{ vramPct: null, gpuUtil: null }, { vramPct: null }]), false);
eq('hasGpu 只有 gpuUtil 也算有', u.metricsHasGpu([{ vramPct: null, gpuUtil: 7 }]), true);
eq('totalSamples 求和', u.metricsTotalSamples(pts), 20);
eq('totalSamples 空/坏值不炸', u.metricsTotalSamples([null, { samples: 3 }, {}]), 3);

// 1.3 百分比 / 时间格式化
eq('pct 四舍五入', u.metricsPctText(42.4), '42%');
eq('pct 保留 0 位', u.metricsPctText(0), '0%');
eq('pct null → —', u.metricsPctText(null), '—');
eq('pct NaN → —', u.metricsPctText(NaN), '—');
eq('clock zh 24 小时制', u.metricsClock(new Date(2026, 11, 2, 21, 5).getTime(), 'zh'), '21:05');
eq('clock en 12 小时制', u.metricsClock(new Date(2026, 11, 2, 21, 5).getTime(), 'en'), '9:05 PM');
eq('clock en 午夜 12', u.metricsClock(new Date(2026, 11, 2, 0, 7).getTime(), 'en'), '12:07 AM');
eq('day zh', u.metricsDay(new Date(2026, 11, 2, 10, 0).getTime(), 'zh'), '12月2日');
eq('day en', u.metricsDay(new Date(2026, 0, 9, 10, 0).getTime(), 'en'), 'Jan 9');
eq('axis 24h 用时钟', u.metricsAxisLabel(new Date(2026, 11, 2, 8, 3).getTime(), '24h', 'zh'), '08:03');
eq('axis 7d 用日期', u.metricsAxisLabel(new Date(2026, 11, 2, 8, 3).getTime(), '7d', 'zh'), '12月2日');
eq('axis 非数字为空', u.metricsAxisLabel(NaN, '24h', 'zh'), '');
// 24h 图左端用「日期 + 时钟」：跨天时首尾不会都是同一个 10:00
eq('datetime zh', u.metricsDateTime(new Date(2026, 11, 1, 10, 0).getTime(), 'zh'), '12月1日 10:00');
eq('datetime en', u.metricsDateTime(new Date(2026, 11, 1, 22, 5).getTime(), 'en'), 'Dec 1 10:05 PM');
eq('datetime 非数字为空', u.metricsDateTime(NaN, 'zh'), '');

// 1.4 图表几何：from/to 优先；缺失时退回首尾点
const g = u.metricsChartGeom(
  { from: '2026-12-02T00:00:00+08:00', to: '2026-12-02T10:00:00+08:00' },
  [{ t: '2026-12-02T01:00:00+08:00' }]
);
eq('geom from', g.from, Date.parse('2026-12-02T00:00:00+08:00'));
eq('geom to', g.to, Date.parse('2026-12-02T10:00:00+08:00'));
eq('geom 默认 viewBox 1000×220', [g.w, g.h], [1000, 220]);
const g2 = u.metricsChartGeom({}, [
  { t: '2026-12-02T02:00:00+08:00' },
  { t: '2026-12-02T01:00:00+08:00' },
]);
eq('geom 缺 from/to → 首尾点', [g2.from, g2.to],
  [Date.parse('2026-12-02T01:00:00+08:00'), Date.parse('2026-12-02T02:00:00+08:00')]);
eq('metricsX 左端 = padL', u.metricsX(g.from, g), g.padL);
eq('metricsX 右端 = w-padR', u.metricsX(g.to, g), g.w - g.padR);
eq('metricsY 0% 在底', u.metricsY(0, g), g.h - g.padB);
eq('metricsY 100% 在顶', u.metricsY(100, g), g.padT);
eq('metricsY 超界夹取', u.metricsY(150, g), g.padT);

// 1.5 折线 path：M 起头、断线处重新 M、单点/空序列不画假线、无 NaN
const line = u.metricsLinePath(cpuSeries, g);
eq('line 以 M 开头', line.indexOf('M') === 0, true);
eq('line 无 NaN', /NaN|undefined|Infinity/.test(line), false);
eq('line 有断线 → 2 段', (line.match(/M/g) || []).length, 2);
const solid = u.metricsLinePath(u.metricsPointsToSeries(pts, 'ramPct'), g);
eq('line 连续 → 1 段', (solid.match(/M/g) || []).length, 1);
eq('line 单点返回空', u.metricsLinePath([{ t: g.from, v: 10 }], g), '');
eq('line 空序列返回空', u.metricsLinePath([], g), '');
eq('line 时间窗非法返回空', u.metricsLinePath(u.metricsPointsToSeries(pts, 'ramPct'), Object.assign({}, g, { to: g.from })), '');

// 1.6 面积 path：连续 ≥2 点才填充、断开后各段独立闭合；单点/空序列不画
const areaSeries = [
  { t: Date.parse('2026-12-02T09:00:00+08:00'), v: 10 },
  { t: Date.parse('2026-12-02T09:05:00+08:00'), v: 20 },
  { t: Date.parse('2026-12-02T09:10:00+08:00'), v: null },
  { t: Date.parse('2026-12-02T09:15:00+08:00'), v: 30 },
  { t: Date.parse('2026-12-02T09:20:00+08:00'), v: 40 },
];
const area = u.metricsAreaPath(areaSeries, g);
eq('area 以 M 开头', area.indexOf('M') === 0, true);
eq('area 闭合 Z', area.slice(-1), 'Z');
eq('area 有断线 → 2 段（各一个 Z）', (area.match(/Z/g) || []).length, 2);
eq('area 单点返回空', u.metricsAreaPath([{ t: g.from, v: 10 }], g), '');
eq('area 空序列返回空', u.metricsAreaPath([], g), '');

// 1.7 hover 最近点
const hoverSeries = u.metricsPointsToSeries(pts, 'cpu');
eq('最近点：靠中间取中间', u.metricsNearestIndex(hoverSeries, u.metricsX(Date.parse('2026-12-02T09:10:00+08:00'), g), g), 2);
eq('最近点：最左取第一个有效点', u.metricsNearestIndex(hoverSeries, g.padL, g), 0);
eq('最近点：空序列 -1', u.metricsNearestIndex([], g.padL, g), -1);
eq('round1 收敛', u.metricsRound1(12.345), 12.3);

// ---------- 2) 源码断言：卡片 / 切换 / 三态 / 三色 / i18n ----------
// 2.1 卡片位置：状态卡之后（id="week" 的卡）、折叠列表之前
const cardAt = src.indexOf('id="trendCard"');
eq('有资源趋势卡片', cardAt > 0, true);
eq('卡片在状态卡之后', cardAt > src.indexOf('id="week"'), true);
eq('卡片在租约折叠之前', cardAt < src.indexOf('id="foldLeases"'), true);
has('卡片标题走 data-i18n', /class="trend-title" data-i18n="metrics\.title"/);
eq('24h / 7 天 切换按钮（data-range）',
  /id="trendRange24h"[^>]*data-range="24h"/.test(src) && /id="trendRange7d"[^>]*data-range="7d"/.test(src), true);
has('默认 24h 高亮', /class="trend-tab active"[^>]*id="trendRange24h"/);
has('右上 meta 容器', /class="trend-meta" id="trendMeta"/);
has('无 GPU 数据提示节点', /id="trendNoGpu"[^>]*data-i18n="metrics\.noGpu"/);
has('三态容器', /class="trend-state" id="trendState"/);

// 2.2 三条线走三色 token；深色主题有亮色变体（7 套主题下都可读）
has('CPU token', /--metric-cpu: #c2410c;/);
has('内存 token', /--metric-ram: #2f9e44;/);
has('显存 token', /--metric-vram: #1971c2;/);
const darkBlock = (src.match(/html\[data-theme="dark"\]\s*\{([\s\S]*?)\}/) || [])[1] || '';
eq('深色主题覆盖 CPU 亮色', /--metric-cpu: #ffa94d;/.test(darkBlock), true);
eq('深色主题覆盖内存亮色', /--metric-ram: #69db7c;/.test(darkBlock), true);
eq('深色主题覆盖显存亮色', /--metric-vram: #74c0fc;/.test(darkBlock), true);
eq('三色 token 各定义两次（默认 + 深色）',
  ['--metric-cpu:', '--metric-ram:', '--metric-vram:'].map((k) => count(new RegExp(k, 'g'))), [2, 2, 2]);

// 2.3 内联 SVG：折线 + 面积渐变 + 网格 + y 轴 0/50/100 + x 轴首尾 + hover
has('内联 SVG 生成', /'<svg viewBox="0 0 ' \+ W \+ " " \+ H/);
has('面积渐变用三色 token', /stop-color:var\(' \+ cfg\.token \+ '\);stop-opacity:\.28/);
has('y 轴 0/50/100 网格', /\[0, 50, 100\]\.forEach/);
has('x 轴首尾时间标签', /metricsAxisLabel\(g\.to, range, LANG\)/);
has('24h 左端标签带日期（跨天不重复）', /range === "24h" \? metricsDateTime\(g\.from, LANG\)/);
has('hover 竖线', /id="trendGuide"/);
has('hover 自绘 tooltip', /class="trend-tip" id="trendTip"/);
has('切换范围重拉数据', /range = next;\s*\n\s*loadTrend\(\)/);
eq('no-data 三态：加载/错误/空', /t\("metrics\.loading"\)/.test(src) && /t\("metrics\.error"/.test(src) && /t\("metrics\.empty"\)/.test(src), true);
has('错误态有重试按钮', /id="trendRetry"/);
has('每分钟刷新（页面隐藏跳过）', /document\.hidden\) return;\s*\n\s*loadTrend\(\)/);
has('语言切换重画动态部分', /onLangChange\(\(\) => render\(\)\)/);

// 2.4 API 接线：GetMetricsHistory(range, bucket)，bucket 走 range 自动映射
has('调 GetMetricsHistory 传 range/bucket', /app\.GetMetricsHistory\(q\.range, q\.bucket\)/);
has('查询参数走 metricsHistoryQuery', /const q = metricsHistoryQuery\(range\)/);
has('服务端错误走 errText', /data\.error\) throw new Error\(errText\(data\)\)/);

// 2.5 i18n：metrics.* 中英各一套；动态文本全部走 t()；图标文字过 escHtml
const metricKeys = ['aria', 'bucket.15m', 'bucket.1h', 'bucket.1m', 'bucket.5m', 'cpu', 'empty', 'error',
  'loading', 'meta', 'noBridge', 'noGpu', 'ram', 'range24h', 'range7d', 'rangeAria', 'retry', 'tip', 'title', 'vram'];
eq('metrics.* key 中英各一套', metricKeys.filter((k) => count(new RegExp('"metrics\\.' + k.replace('.', '\\.') + '":', 'g')) !== 2), []);
has('卡片/图例静态文案 key', /data-i18n="metrics\.(title|cpu|ram|vram|range24h|range7d)"/);
has('图表 aria 走 t()', /escHtml\(t\("metrics\.aria"\)\)/);
eq('tooltip 三行文案走 t()', /escHtml\(t\("metrics\.cpu"\)\)/.test(src) && /escHtml\(t\("metrics\.ram"\)\)/.test(src) && /escHtml\(t\("metrics\.vram"\)\)/.test(src), true);
has('meta 文案走 t()', /t\("metrics\.meta", \{/);
has('动态数值/时间过 escHtml 或纯数值函数', /escHtml\(metricsAxisLabel\(/);

// 2.6 不引入第三方依赖 / 外部资源；当前值卡片保持原样（不重复实现）
lacks('无外链 script', /<script[^>]+src=/);
lacks('无外部样式表', /<link[^>]+rel="stylesheet"/);
lacks('趋势图无第三方图表库', /chart\.js|echarts|d3\.js|plotly/i);
has('当前值卡片仍在（VRAM 真可用）', /data-i18n="stats\.vram"/);
has('趋势卡只做历史（注释说明）', /当前值仍在上面 4 张卡里|只画历史/);

console.log(`PASS=${pass} FAIL=${fail}`);
console.log(fail === 0 ? 'RESULT=OK' : 'RESULT=FAILED');
process.exit(fail === 0 ? 0 : 1);
