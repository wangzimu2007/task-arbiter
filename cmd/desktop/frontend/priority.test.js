// T20 任务优先级（机器打分 + 人工钉住）前端回归测试 —— 仿 ui.test.js / i18n.test.js：
// 只读本树的成品 dist/index.html。
//
// 三块：
//   1) 纯函数（vm 抽 dist 里的同一份实现）：分数→档位、档位规范化、生效档位/来源、
//      排序（tasksByPriority 优先 + 同档按分数 + 先到先得）、徽标文案/类名、pinned 下拉
//      取值与请求体、评分依据行；
//   2) 源码断言：徽标 / 钉住标记 / 下拉 / 评分依据展开 / t() 接线 / 主题 token 都在；
//   3) i18n：task.priority.* 的 zh / en 两份字典都有、中英不同、占位符一致。
// 跑法：node priority.test.js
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
const count = (re) => (src.match(re) || []).length;

// ---------- 1) 抽「T20 任务优先级（纯函数）」区块在 vm 里跑 ----------
const START = '// ---------- T20 任务优先级（纯函数）----------';
const END = '// ---------- T20 任务优先级（纯函数结束）----------';
const from = src.indexOf(START);
const to = src.indexOf(END, from);
if (from < 0 || to < 0 || to <= from) { console.error('EXTRACT_FAIL'); process.exit(1); }
const chunk = src.slice(from, to) + `
;globalThis.__prio = { PRIO_TIERS, PRIO_AUTO, prioNormalizeTier, prioTierFor, prioEffective,
  prioRank, prioScoreOf, prioIsPinned, prioHasData, prioBadgeText, prioBadgeClass,
  prioSelectValue, prioOptionValues, prioReasonLines, prioPayload, prioSortTasks };`;
const ctx = vm.createContext({ Math, String, Number, Array, Object, JSON, isNaN });
vm.runInContext(chunk, ctx);
const u = ctx.__prio;
if (!u) { console.error('NO_EXPORTS'); process.exit(1); }

// ---------- 2) 档位映射：与 Go 的 priority.TierFor 同口径 ----------
eq('档位表顺序（强度从高到低）', u.PRIO_TIERS, ['P-1', 'P0', 'P1', 'P2', 'P3']);
eq('自动 = 空串（清除钉住）', u.PRIO_AUTO, '');
const tierCases = [[-5, 'P3'], [0, 'P3'], [14, 'P3'], [15, 'P2'], [39, 'P2'], [40, 'P1'], [69, 'P1'], [70, 'P0'], [100, 'P0'], [999, 'P0']];
eq('分数→档位边界与 Go 一致', tierCases.map(([s]) => u.prioTierFor(s)), tierCases.map(([, t]) => t));
eq('非法分数按 0 处理', [u.prioTierFor(''), u.prioTierFor(null), u.prioTierFor(undefined), u.prioTierFor('abc')], ['P3', 'P3', 'P3', 'P3']);
eq('P-1 永不由分数自动产生', [u.prioTierFor(100), u.prioTierFor(200), u.prioTierFor(1e9)].indexOf('P-1'), -1);

// ---------- 3) 档位规范化 / 排序序号 ----------
eq('Normalize 大小写容错', [u.prioNormalizeTier('p-1'), u.prioNormalizeTier(' P2 '), u.prioNormalizeTier('p3')], ['P-1', 'P2', 'P3']);
eq('Normalize 非法值 → 空串', [u.prioNormalizeTier(''), u.prioNormalizeTier(null), u.prioNormalizeTier('P9'), u.prioNormalizeTier('high')], ['', '', '', '']);
eq('排序序号 P-1 最强 P3 最弱', ['P-1', 'P0', 'P1', 'P2', 'P3'].map((t) => u.prioRank(t)), [0, 1, 2, 3, 4]);
eq('未知档位按 P2 处理', [u.prioRank('bogus'), u.prioRank('')], [3, 3]);

// ---------- 4) 生效档位与来源 ----------
// 服务端字段优先（事实源）
eq('服务端 auto 字段', u.prioEffective({ priorityTier: 'P0', prioritySource: 'auto', priorityScore: 85 }), { tier: 'P0', source: 'auto' });
eq('服务端 explicit 字段（P-1）', u.prioEffective({ priorityTier: 'P-1', prioritySource: 'explicit', priorityScore: 80 }), { tier: 'P-1', source: 'explicit' });
// 缺服务端字段时兜底：显式 priority → 机器分
eq('兜底：显式 priority 优先于分数', u.prioEffective({ priority: 'P1', priorityScore: 99 }), { tier: 'P1', source: 'explicit' });
eq('兜底：空 priority 用分数映射', u.prioEffective({ priority: '', priorityScore: 72 }), { tier: 'P0', source: 'auto' });
eq('兜底：非法 priority 忽略、走分数', u.prioEffective({ priority: 'P9', priorityScore: 5 }), { tier: 'P3', source: 'auto' });
eq('空任务按 0 分 P3', u.prioEffective({}), { tier: 'P3', source: 'auto' });
eq('null 任务不抛错', u.prioEffective(null), { tier: 'P3', source: 'auto' });

// ---------- 5) 徽标文案 / 类名 / 钉住 / 数据存在性 ----------
eq('徽标文案 = 档位', ['P-1', 'P0', 'P1', 'P2', 'P3'].map((t) => u.prioBadgeText({ priorityTier: t, prioritySource: 'auto' })), ['P-1', 'P0', 'P1', 'P2', 'P3']);
eq('徽标 class = prio-<档位小写>', ['P-1', 'P0', 'P1', 'P2', 'P3'].map((t) => u.prioBadgeClass({ priorityTier: t, prioritySource: 'auto' })),
  ['prio-p-1', 'prio-p0', 'prio-p1', 'prio-p2', 'prio-p3']);
eq('显式 = 钉住', u.prioIsPinned({ priorityTier: 'P2', prioritySource: 'explicit' }), true);
eq('自动 = 未钉住', u.prioIsPinned({ priorityTier: 'P2', prioritySource: 'auto' }), false);
eq('有数据：tier', u.prioHasData({ priorityTier: 'P2' }), true);
eq('有数据：source', u.prioHasData({ prioritySource: 'auto' }), true);
eq('有数据：priority（老任务）', u.prioHasData({ priority: 'P1' }), true);
eq('有数据：分数 0 也算有数据', u.prioHasData({ priorityScore: 0 }), true);
eq('没数据：整格留空（不伪造 P3）', u.prioHasData({ id: 'x', title: 't' }), false);

// ---------- 6) 下拉：当前值 / 选项 / 请求体 ----------
eq('钉住时下拉值 = 档位', u.prioSelectValue({ priorityTier: 'P-1', prioritySource: 'explicit' }), 'P-1');
eq('自动时下拉值 = 空串', u.prioSelectValue({ priorityTier: 'P1', prioritySource: 'auto' }), '');
eq('下拉选项 = 自动 + 五档', u.prioOptionValues(), ['', 'P-1', 'P0', 'P1', 'P2', 'P3']);
eq('payload：钉住 P0', u.prioPayload('task-1', 'P0'), '{"id":"task-1","pinned":"P0"}');
eq('payload：清除钉住', u.prioPayload('task-1', ''), '{"id":"task-1","pinned":""}');
eq('payload：小写/空格规范化', u.prioPayload('task-2', ' p-1 '), '{"id":"task-2","pinned":"P-1"}');
eq('payload：非法值 = 清除', u.prioPayload('task-3', 'P9'), '{"id":"task-3","pinned":""}');
eq('payload 解析回对象', JSON.parse(u.prioPayload('t', 'P2')), { id: 't', pinned: 'P2' });

// ---------- 7) 排序：tasksByPriority 优先 + 同档分数 + 先到先得 ----------
const A = { id: 'a', priorityTier: 'P2', prioritySource: 'auto', priorityScore: 20, createdAt: '2026-12-02T09:50:00' };
const B = { id: 'b', priorityTier: 'P0', prioritySource: 'auto', priorityScore: 90, createdAt: '2026-12-02T09:40:00' };
const C = { id: 'c', priorityTier: 'P1', prioritySource: 'auto', priorityScore: 50, createdAt: '2026-12-02T09:55:00' };
const D = { id: 'd', priorityTier: 'P1', prioritySource: 'auto', priorityScore: 45, createdAt: '2026-12-02T09:30:00' };
const E = { id: 'e', priorityTier: 'P-1', prioritySource: 'explicit', priorityScore: 0, createdAt: '2026-12-02T09:59:00' };
eq('按 tasksByPriority 顺序', u.prioSortTasks([A, B, C, D, E], ['e', 'b', 'c', 'd', 'a']).map((x) => x.id), ['e', 'b', 'c', 'd', 'a']);
eq('不在清单里的排最后（内部仍按优先级/分数）', u.prioSortTasks([A, B, C], ['c']).map((x) => x.id), ['c', 'b', 'a']);
eq('没有清单时按档位/分数/先到先得', u.prioSortTasks([A, B, C, D, E], []).map((x) => x.id), ['e', 'b', 'c', 'd', 'a']);
eq('同档同分按 createdAt 升序', u.prioSortTasks(
  [{ id: 'late', priorityTier: 'P2', prioritySource: 'auto', priorityScore: 20, createdAt: '2026-12-02T10:00:00' },
   { id: 'early', priorityTier: 'P2', prioritySource: 'auto', priorityScore: 20, createdAt: '2026-12-02T09:00:00' }], []).map((x) => x.id), ['early', 'late']);
eq('不改原数组（返回新切片）', (() => { const list = [A, B]; u.prioSortTasks(list, ['b']); return list.map((x) => x.id); })(), ['a', 'b']);
eq('空 / null 输入不抛错', [u.prioSortTasks(null, null).length, u.prioSortTasks([], ['x']).length], [0, 0]);

// ---------- 8) 评分依据 ----------
eq('reasons 原样返回', u.prioReasonLines({ priorityReasons: ['签到类 +50', '等待 25 分钟 +12'] }), ['签到类 +50', '等待 25 分钟 +12']);
eq('没有 reasons → 空数组', [u.prioReasonLines({}), u.prioReasonLines(null), u.prioReasonLines({ priorityReasons: 'x' })], [[], [], []]);
eq('分数缺省为 0', [u.prioScoreOf({}), u.prioScoreOf({ priorityScore: 62 }), u.prioScoreOf(null)], [0, 62, 0]);

// ---------- 9) 源码断言：UI 接线 ----------
has('徽标渲染函数存在', /function prioCellHTML\(task\)/);
has('下拉渲染函数存在', /function prioSelectHTML\(task\)/);
has('徽标是按钮（可点击展开）', /class="prio-badge \$\{escHtml\(prioBadgeClass\(task\)\)\}"/);
has('钉住标记渲染', /class="prio-pin"/);
has('评分依据容器', /class="prio-reasons" hidden/);
has('下拉带 data-priority（事件委托用）', /class="prio-select" data-priority=/);
has('徽标带 data-prio-toggle', /data-prio-toggle=/);
has('点击徽标切换展开', /querySelector\("\.prio-reasons"\)/);
has('下拉 change → App.SetTaskPriority', /App\.SetTaskPriority\(sel\.dataset\.priority, sel\.value\)/);
has('失败提示走 t()', /t\("task\.priority\.setFailed", \{ detail: errText\(res\) \}\)/);
has('待批准列表按 tasksByPriority 排序', /prioSortTasks\(st\.pending \|\| \[\], st\.tasksByPriority \|\| \[\]\)/);
has('租约行按 taskId 找回任务', /prioCellHTML\(taskById\[l\.taskId\] \|\| \{\}\)/);
has('待批准表头加优先级列', /data-i18n="task\.priority\.label" >优先级<\/th>/);
eq('三个任务表都加优先级列（租约 + 待批准 + 让路中断）', count(/data-i18n="task\.priority\.label" >优先级<\/th>/g), 3);
has('主题 token：P-1 红色徽标', /--prio-p-1-bg: #fbe3e3;\s*--prio-p-1-ink: #a32020;/);
has('主题 token：P0 橙色徽标', /--prio-p0-bg:/);
has('主题 token：P3 浅灰徽标', /--prio-p3-bg:/);
has('深色主题覆盖优先级配色', /html\[data-theme="dark"\][\s\S]{0,4000}--prio-p-1-bg: #43242a/);
eq('五个档位各有配色规则', ['prio-p-1', 'prio-p0', 'prio-p1', 'prio-p2', 'prio-p3'].filter((c) => src.indexOf('.prio-badge.' + c) < 0), []);
// 动态渲染里不允许裸中文（i18n 测试也查；这里只钉优先级相关函数）
['function prioSelectHTML', 'function prioCellHTML'].forEach((sig) => {
  const at = src.indexOf(sig);
  const end = src.indexOf('\n    }', at);
  const body = src.slice(at, end > 0 ? end + 6 : at + 4000).replace(/\/\/.*$/gm, '');
  eq(sig + ' 里没有裸中文字面量', /[\u4e00-\u9fff]/.test(body), false);
});

// ---------- 10) i18n：task.priority.* 两份字典 ----------
const PRIO_KEYS = [
  'task.priority.auto', 'task.priority.empty', 'task.priority.label', 'task.priority.manualOnly',
  'task.priority.optionManualOnly', 'task.priority.pinned', 'task.priority.reasonsTitle',
  'task.priority.score', 'task.priority.setFailed', 'task.priority.sourceAuto',
  'task.priority.sourceExplicit', 'task.priority.title',
];
eq('每个新 key 在 zh / en 字典里各出现一次', PRIO_KEYS.filter((k) => count(new RegExp('"' + k.replace(/\./g, '\\.') + '":', 'g')) !== 2), []);
// 抽字典做内容断言（和 i18n.test.js 同一套取法：整块 I18N 定义）
const I18N_START = '// ---------- T26 i18n';
const I18N_END = 'const fmtGB =';
const i18nFrom = src.indexOf(I18N_START);
const i18nTo = src.indexOf(I18N_END, i18nFrom);
const dictChunk = src.slice(i18nFrom, i18nTo) + ';globalThis.__dict = { I18N };';
const dictCtx = vm.createContext({ Math, String, Number, Array, Object, JSON });
vm.runInContext(dictChunk, dictCtx);
const dict = dictCtx.__dict.I18N;
eq('新 key 在 zh 字典里齐全', PRIO_KEYS.filter((k) => !dict.zh[k]), []);
eq('新 key 在 en 字典里齐全', PRIO_KEYS.filter((k) => !dict.en[k]), []);
eq('zh / en 文案确实不同（不是漏翻复制）', PRIO_KEYS.filter((k) => dict.zh[k] === dict.en[k]), []);
eq('en 里没有中文', PRIO_KEYS.filter((k) => /[\u4e00-\u9fff]/.test(dict.en[k])), []);
eq('zh 里都有汉字', PRIO_KEYS.filter((k) => !/[\u4e00-\u9fff]/.test(dict.zh[k])), []);
eq('占位符 zh / en 一致', PRIO_KEYS.filter((k) => {
  const ph = (s) => [...String(s).matchAll(/\{(\w+)\}/g)].map((m) => m[1]).sort().join(',');
  return ph(dict.zh[k]) !== ph(dict.en[k]);
}), []);
eq('P-1 选项标注仅人工', dict.zh['task.priority.optionManualOnly'].indexOf('仅人工') >= 0, true);
eq('钉住文案', [dict.zh['task.priority.pinned'], dict.en['task.priority.pinned']], ['钉住', 'Pinned']);
eq('评分模板带 {score}', dict.zh['task.priority.score'].indexOf('{score}') >= 0 && dict.en['task.priority.score'].indexOf('{score}') >= 0, true);
eq('徽标 title 模板带 {tier} / {source}', ['{tier}', '{source}'].every((p) => dict.zh['task.priority.title'].indexOf(p) >= 0), true);

// 新文案都走 t()：静态骨架里不出现裸中文；渲染代码里用 t("task.priority.
has('列头走 data-i18n', /<th data-i18n="task\.priority\.label"/);
has('徽标 title 走 t()', /t\("task\.priority\.title", \{ tier: eff\.tier, source: sourceText \}\)/);
has('钉住标记走 t()', /t\("task\.priority\.pinned"\)/);
has('评分依据标题走 t()', /t\("task\.priority\.reasonsTitle"\)/);
has('空明细走 t()', /t\("task\.priority\.empty"\)/);
has('评分文案走 t()', /t\("task\.priority\.score", \{ score: prioScoreOf\(task\) \}\)/);
has('自动选项走 t()', /t\("task\.priority\.auto"\)/);
has('仅人工选项走 t()', /t\("task\.priority\.optionManualOnly"\)/);
eq('task.priority.* key 至少 12 个', count(/"task\.priority\.[a-zA-Z]+":/g) >= 24, true); // zh + en 各一套

console.log(`priority.test.js: ${pass} passed, ${fail} failed`);
if (fail) process.exit(1);
console.log('RESULT=OK');
