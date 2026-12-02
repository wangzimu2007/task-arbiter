// T47 CPU 拓扑与预留核心（前端）回归测试 —— 仿 metrics.test.js / priority.test.js：
// 只读本树的成品 dist/index.html。
//
// 三块：
//   1) 用 vm 把「T47 CPU 拓扑（纯函数）」区块原样抽出来跑断言 —— 按物理核分组 /
//      预留核展开与切换（默认连带 SMT 兄弟、高级单线程）/ 占用热力分级 / P-E 标签 /
//      置信度 / 放置建议归一。
//   2) 源码文本断言：卡片位置（资源状态区）、点击预留 → SaveSettings(cpuReservedCores)、
//      高级语义 cpuReservedThreads、400 失败回滚 + 中文 toast、策略下拉与自动绑定开关、
//      建议核组 + 理由 + 重新计算、空态降级、主题 token（无写死颜色）。
//   3) i18n：cpuTopo.* / cpuReserved.* / cpuPlacement.* / cpuStrategy.* / cpuAffinityAuto.*
//      在 zh / en 两份字典都齐全、值非空、占位符一致、英文不含中文。
// 跑法：node cpui.test.js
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

// ---------- 1) 抽「T47 CPU 拓扑（纯函数）」区块在 vm 里跑 ----------
const START = '// ---------- T47 CPU 拓扑（纯函数）----------';
const END = '// ---------- T47 CPU 拓扑（纯函数结束）----------';
const from = src.indexOf(START);
const to = src.indexOf(END, from);
if (from < 0 || to < 0 || to <= from) { console.error('EXTRACT_FAIL'); process.exit(1); }
const chunk = src.slice(from, to) + `
;globalThis.__cpu = { CPU_STRATEGY_DEFAULT, CPU_STRATEGY_IDS, CPU_HEAT_MID_PCT, CPU_HEAT_HIGH_PCT,
  cpuNormalizeStrategy, cpuStrategyKey, cpuGroupByPhys, cpuExpandReserved, cpuStoredReserved,
  cpuThreadsOnlyFromState, cpuToggleReserved, cpuReservedPhysCount, cpuHeatLevel, cpuUtilPct,
  cpuClassKey, cpuConfidenceLevel, cpuConfidenceKey, cpuUtilSourceKey, cpuPlacementSummary };`;
const ctx = vm.createContext({ Math, String, Number, Array, Object, JSON, Set, isFinite });
vm.runInContext(chunk, ctx);
const u = ctx.__cpu;
if (!u) { console.error('NO_EXPORTS'); process.exit(1); }

// 夹具：4 个物理核（P/P/E/E 各一对 SMT 兄弟）+ 1 个亲和性之外的核（8 号，无兄弟）。
const CORES = [
  { index: 0, physId: 0, class: 'P', siblings: [1], usable: true, reserved: false, excludedReason: '', utilPctAvg30s: 12 },
  { index: 1, physId: 0, class: 'P', siblings: [0], usable: true, reserved: false, excludedReason: '', utilPctAvg30s: 20 },
  { index: 2, physId: 1, class: 'P', siblings: [3], usable: true, reserved: false, excludedReason: '', utilPctAvg30s: 66 },
  { index: 3, physId: 1, class: 'P', siblings: [2], usable: true, reserved: false, excludedReason: '', utilPctAvg30s: 72 },
  { index: 4, physId: 2, class: 'E', siblings: [5], usable: true, reserved: true, excludedReason: 'reserved', utilPctAvg30s: 5 },
  { index: 5, physId: 2, class: 'E', siblings: [4], usable: true, reserved: true, excludedReason: 'reserved', utilPctAvg30s: 9 },
  { index: 6, physId: 3, class: 'E', siblings: [7], usable: true, reserved: false, excludedReason: '', utilPctAvg30s: 30 },
  { index: 7, physId: 3, class: 'E', siblings: [6], usable: true, reserved: false, excludedReason: 'busy', utilPctAvg30s: 96 },
  { index: 8, physId: 4, class: 'unknown', siblings: [], usable: false, reserved: false, excludedReason: 'affinity', utilPctAvg30s: null },
];

// 1.1 策略归一与文案 key
eq('策略默认 = balanced-stagger', u.CPU_STRATEGY_DEFAULT, 'balanced-stagger');
eq('策略枚举 4 个且顺序固定', u.CPU_STRATEGY_IDS, ['balanced-stagger', 'prefer-p', 'background-aware', 'off']);
eq('策略空串 → 默认', u.cpuNormalizeStrategy(''), 'balanced-stagger');
eq('策略大小写/空白归一', u.cpuNormalizeStrategy(' Prefer-P '), 'prefer-p');
eq('非法策略 → 默认', u.cpuNormalizeStrategy('random'), 'balanced-stagger');
eq('策略文案 key', [u.cpuStrategyKey(''), u.cpuStrategyKey('prefer-p'), u.cpuStrategyKey('background-aware'), u.cpuStrategyKey('off')],
  ['cpuStrategy.balanced', 'cpuStrategy.preferP', 'cpuStrategy.backgroundAware', 'cpuStrategy.off']);

// 1.2 按物理核分组：SMT 兄弟同组、组顺序跟随 cores 顺序
const groups = u.cpuGroupByPhys(CORES);
eq('物理核分组数（4 对 + 1 单 = 5）', groups.length, 5);
eq('每组物理核编号', groups.map((g) => g.physId), [0, 1, 2, 3, 4]);
eq('每组逻辑核数（SMT 兄弟同组）', groups.map((g) => g.cores.length), [2, 2, 2, 2, 1]);
eq('phys0 组内是 0/1 号兄弟', groups[0].cores.map((c) => c.index), [0, 1]);
eq('空 cores 不炸', u.cpuGroupByPhys([]), []);
eq('非数组 cores 不炸', u.cpuGroupByPhys(null), []);

// 1.3 预留核展开：默认按物理核连带 SMT 兄弟；高级语义只留单线程
eq('展开 [4]（默认语义）→ 连带兄弟 5', u.cpuExpandReserved([4], CORES, false), [4, 5]);
eq('展开 [0,3]（默认语义）→ 两个物理核', u.cpuExpandReserved([0, 3], CORES, false), [0, 1, 2, 3]);
eq('展开 [4]（线程语义）→ 只有 4', u.cpuExpandReserved([4], CORES, true), [4]);
eq('展开接受字符串编号', u.cpuExpandReserved(['4'], CORES, false), [4, 5]);
eq('展开忽略不存在/非法编号', u.cpuExpandReserved([99, -1, 'x', 8], CORES, false), [8]);
eq('展开去重升序', u.cpuExpandReserved([5, 4, 4], CORES, false), [4, 5]);
eq('展开空输入', u.cpuExpandReserved(null, CORES, false), []);

// 1.4 状态里的原始预留列表 / 线程语义
eq('原始列表优先 settings', u.cpuStoredReserved({ cpuReservedCores: [2, 4] }, { reservedCores: [0, 1] }), [2, 4]);
eq('缺 settings 时退回 topo.reservedCores', u.cpuStoredReserved({}, { reservedCores: [5, 4] }), [4, 5]);
eq('两者都缺 → 空数组', u.cpuStoredReserved({}, {}), []);
eq('线程语义优先 settings true', u.cpuThreadsOnlyFromState({ cpuReservedThreads: true }, { reservedThreads: false }), true);
eq('线程语义优先 settings false', u.cpuThreadsOnlyFromState({ cpuReservedThreads: false }, { reservedThreads: true }), false);
eq('线程语义缺 settings 时用 topo', u.cpuThreadsOnlyFromState({}, { reservedThreads: true }), true);
eq('线程语义全缺 → false', u.cpuThreadsOnlyFromState({}, {}), false);

// 1.5 点击切换预留：默认按物理核（连带兄弟），高级按单线程
eq('点已预留的 4（默认语义）→ 整对移除', u.cpuToggleReserved([4, 5], CORES, 4, false), []);
eq('点未预留的 0（默认语义）→ 整对加入', u.cpuToggleReserved([4, 5], CORES, 0, false), [0, 1, 4, 5]);
eq('点 0（线程语义）→ 只加 0', u.cpuToggleReserved([4, 5], CORES, 0, true), [0, 4, 5]);
eq('点 1（线程语义）→ 只加 1', u.cpuToggleReserved([0], CORES, 1, true), [0, 1]);
eq('空集点 0（默认语义）→ 0/1 成对', u.cpuToggleReserved([], CORES, 0, false), [0, 1]);
eq('点不存在的核 → 原样（升序）', u.cpuToggleReserved([4], CORES, 99, false), [4]);
eq('切换结果升序', u.cpuToggleReserved([7], CORES, 2, false), [2, 3, 7]);

// 1.6 预留覆盖的物理核数（摘要文案）
eq('预留 [4,5] → 1 个物理核', u.cpuReservedPhysCount([4, 5], CORES), 1);
eq('预留 [0,1,2,3] → 2 个物理核', u.cpuReservedPhysCount([0, 1, 2, 3], CORES), 2);
eq('空预留 → 0', u.cpuReservedPhysCount([], CORES), 0);
eq('不存在的编号不计入', u.cpuReservedPhysCount([99], CORES), 0);

// 1.7 占用热力分级（阈值 40 / 80，与 CSS .heat-* 一致）
eq('热力阈值常量', [u.CPU_HEAT_MID_PCT, u.CPU_HEAT_HIGH_PCT], [40, 80]);
eq('0% → low', u.cpuHeatLevel(0), 'low');
eq('39% → low', u.cpuHeatLevel(39), 'low');
eq('40% → mid', u.cpuHeatLevel(40), 'mid');
eq('79% → mid', u.cpuHeatLevel(79), 'mid');
eq('80% → high', u.cpuHeatLevel(80), 'high');
eq('100% → high', u.cpuHeatLevel(100), 'high');
eq('字符串数字也分级', u.cpuHeatLevel('66'), 'mid');
eq('null → none', u.cpuHeatLevel(null), 'none');
eq('undefined → none', u.cpuHeatLevel(undefined), 'none');
eq('NaN → none', u.cpuHeatLevel('x'), 'none');

// 1.8 占用百分比格式化（夹紧 0..100、四舍五入）
eq('12.4 → 12', u.cpuUtilPct(12.4), 12);
eq('42.6 → 43', u.cpuUtilPct(42.6), 43);
eq('负数夹到 0', u.cpuUtilPct(-5), 0);
eq('超过 100 夹到 100', u.cpuUtilPct(150), 100);
eq('null → null（显示 —）', u.cpuUtilPct(null), null);
eq('非法 → null', u.cpuUtilPct('x'), null);

// 1.9 P/E 标签只在探测到差异时显示（AMD / 同质机器不显示）
eq('P 核标签 key', u.cpuClassKey('P', true), 'cpuTopo.classP');
eq('E 核标签 key', u.cpuClassKey('E', true), 'cpuTopo.classE');
eq('unknown 标签 key', u.cpuClassKey('unknown', true), 'cpuTopo.classUnknown');
eq('无 P/E 差异 → 空（只显示编号与占用）', u.cpuClassKey('P', false), '');

// 1.10 置信度分档
eq('置信度 1 → high', u.cpuConfidenceLevel(1), 'high');
eq('置信度 0.9 → high', u.cpuConfidenceLevel(0.9), 'high');
eq('置信度 0.89 → mid', u.cpuConfidenceLevel(0.89), 'mid');
eq('置信度 0.6 → mid', u.cpuConfidenceLevel(0.6), 'mid');
eq('置信度 0.59 → low', u.cpuConfidenceLevel(0.59), 'low');
eq('置信度缺失 → low', u.cpuConfidenceLevel(null), 'low');
eq('置信度文案 key', [u.cpuConfidenceKey(1), u.cpuConfidenceKey(0.7), u.cpuConfidenceKey(0.3)],
  ['cpuPlacement.confHigh', 'cpuPlacement.confMid', 'cpuPlacement.confLow']);

// 1.11 占用来源说明
eq('utilSource avg30s', u.cpuUtilSourceKey('avg30s'), 'cpuTopo.utilAvg30s');
eq('utilSource instant', u.cpuUtilSourceKey('instant'), 'cpuTopo.utilInstant');
eq('utilSource none / 未知', [u.cpuUtilSourceKey('none'), u.cpuUtilSourceKey('')], ['cpuTopo.utilNone', 'cpuTopo.utilNone']);

// 1.12 放置建议归一：核组过滤、理由转字符串、置信度兜底
const plc = u.cpuPlacementSummary({
  strategy: 'prefer-p', suggestedCores: [2, '3', 'x'], reasons: ['策略=prefer-p', 42], confidence: '0.8',
}, { strategy: 'balanced-stagger' });
eq('建议核组过滤非法值', plc.cores, [2, 3]);
eq('理由转字符串', plc.reasons, ['策略=prefer-p', '42']);
eq('置信度字符串归一', plc.confidence, 0.8);
eq('策略归一', plc.strategy, 'prefer-p');
const plcEmpty = u.cpuPlacementSummary(null, { strategy: 'background-aware' });
eq('缺 placement 时策略退回 topology', plcEmpty.strategy, 'background-aware');
eq('缺 placement 时核组为空', plcEmpty.cores, []);
eq('缺 placement 时理由为空', plcEmpty.reasons, []);
eq('缺 placement 时置信度 0', plcEmpty.confidence, 0);

// ---------- 2) 源码断言：卡片结构 / 交互接线 / 失败回滚 / 主题 token ----------
// 2.1 卡片位置：资源状态卡之后（资源趋势卡 —— CPU 拓扑卡）、排期建议之前
const atRow = src.indexOf('<div class="row">');
const atTrend = src.indexOf('id="trendCard"');
const atCpu = src.indexOf('id="cpuCard"');
const atSuggest = src.indexOf('id="foldSuggest"');
eq('CPU 拓扑卡在四张状态卡之后', atRow >= 0 && atCpu > atRow, true);
eq('CPU 拓扑卡在资源趋势卡之后（资源状态区内）', atTrend >= 0 && atCpu > atTrend, true);
eq('CPU 拓扑卡在小栏目（排期建议）之前', atSuggest >= 0 && atCpu < atSuggest, true);
has('卡片标题 i18n', /data-i18n="cpuTopo\.title"/);
has('拓扑不可用空态节点', /id="cpuTopoEmpty"[\s\S]{0,120}data-i18n="cpuTopo\.unavailable"/);
has('空态时隐藏主体', /\$\("cpuTopoBody"\)\.hidden = !ready/);
has('有数据时显示主体', /\$\("cpuTopoEmpty"\)\.hidden = ready/);

// 2.2 拓扑可视化：按物理核分组、同物理核标注、热力/P/E/三态样式
has('按物理核分组渲染', /cpuGroupByPhys\(topo\.cores\)/);
has('SMT 兄弟同组标注「同物理核」', /cpuTopo\.samePhys/);
has('单核按钮带逻辑核编号', /data-cpu-index="\$\{core\.index\}"/);
has('单核显示占用百分比', /data-util="\$\{pct == null \? "" : pct\}"/);
has('热力低中高三档 class', /heat-mid[\s\S]{0,600}heat-high/);
has('可用样式（--free）', /\.cpu-core[^{]*\{[\s\S]{0,400}--field/);
has('预留样式：边框 + 斜纹', /\.cpu-core\.reserved \{[\s\S]{0,400}repeating-linear-gradient\(45deg, var\(--resv-line\)/);
has('亲和性排除样式：灰化 + 虚线', /\.cpu-core\.excluded \{[\s\S]{0,260}border-style: dashed/);
has('排除核不可点击（disabled）', /core\.usable \? "" : " disabled"/);
has('预留核 tooltip 含「已预留」', /cpuTopo\.tipReserved/);
has('亲和性排除 tooltip 含原因', /cpuTopo\.tipAffinity/);
has('高占用核 tooltip 建议避开', /cpuTopo\.tipBusy/);
has('P/E 图例按 hasEfficiencyClasses 显隐', /\$\("cpuLegendPE"\)\.hidden = !topo\.hasEfficiencyClasses/);
has('同质机器图例显示「同质核」而不是 P/E', /\$\("cpuLegendHomogeneous"\)\.hidden = !!topo\.hasEfficiencyClasses/);
has('图例含可用/预留/排除/占用色阶', /cpuTopo\.legendUsable[\s\S]{0,400}cpuTopo\.legendHeat/);

// 2.3 预留交互：默认物理核粒度、高级单线程、提交 settings、失败回滚
has('点击核心走预留切换', /\[data-cpu-index\][\s\S]{0,900}cpuToggleReserved/);
has('默认按物理核（点 P 核连带 SMT 兄弟）', /cpuToggleReserved\([\s\S]{0,120}threads\)/);
has('高级选项「只预留单逻辑线程」', /id="cpuResvThreads"[\s\S]{0,220}data-i18n="cpuReserved\.threadsOnly"/);
has('提交 cpuReservedCores + cpuReservedThreads', /saveSettingsRequest\(\{ cpuReservedCores: next, cpuReservedThreads: !!threadsOnly \}\)/);
has('提交 cpuReservedThreads', /saveSettingsRequest\(\{ cpuReservedThreads: want \}\)/);
has('成功提示「自动化不会使用这些核」', /"cpuReserved\.saved": "已保存，自动化不会使用这些核"/);
has('失败回滚：回滚到点击前的已保存集合并提示', /cpuResvOverride = Array\.isArray\(prev\)[\s\S]{0,180}cpuReserved\.saveFailed/);
has('点击时快照前值（失败回滚依据）', /const prev = cpuResvSel \? Array\.from\(cpuResvSel\) : \[\];[\s\S]{0,700}cpuSaveReserved\(next, prev, threads\)/);
has('保存中不让 tick 冲掉勾选状态', /if \(cpuResvSaving && cpuResvSel\) return cpuResvSel/);
has('页面加载回显已有预留核（从 settings + 拓扑展开）', /cpuExpandReserved\(cpuStoredReserved\(settings, topo\)/);
has('预留摘要显示逻辑核数与物理核数', /cpuReserved\.summary/);

// 2.4 放置建议：核组 chip + 理由（可折叠）+ 置信度 + 重新计算
has('放置建议标题', /data-i18n="cpuPlacement\.title"/);
has('建议核组 chip 渲染', /id="cpuPlacementCores"[\s\S]{0,60}/);
has('建议核组按核号渲染', /cpuPlacement\.coreChip/);
has('理由用可折叠 details', /<details class="cpu-reasons" id="cpuPlacementReasons">/);
has('理由逐条过 escHtml', /p\.reasons\.map\(\(r\) => `<li>\$\{escHtml\(r\)\}<\/li>`\)/);
has('置信度百分比渲染', /cpuPlacement\.confidence/);
has('重新计算按钮', /id="cpuTopoRefresh"/);
has('重新计算重拉 state（桌面壳无 /api/cpu/placement 绑定）', /cpuTopoRefresh"\)\.addEventListener[\s\S]{0,900}App\.GetState\(\)/);

// 2.5 策略设置：4 种枚举 + 自动绑定开关（默认关、打开显示警告）
has('策略下拉 4 个枚举值', /id="cpuStrategy"[\s\S]{0,900}value="balanced-stagger"[\s\S]{0,200}value="prefer-p"[\s\S]{0,200}value="background-aware"[\s\S]{0,200}value="off"/);
has('策略提交 cpuPlacementStrategy', /saveSettingsRequest\(\{ cpuPlacementStrategy: want \}\)/);
has('自动绑定开关', /id="cpuAffinityAuto"/);
has('自动绑定提交 cpuAffinityAuto', /saveSettingsRequest\(\{ cpuAffinityAuto: want \}\)/);
has('打开时显示醒目警告（含跳过项与审计）', /"cpuAffinityAuto\.warning": "[^"]*前台[^"]*保护名单[^"]*预留核[^"]*审计/);
has('策略 off 时提示自动绑定不生效', /cpuAffinityAuto\.strategyOff/);
has('自动绑定失败回滚开关', /e\.target\.checked = !want;[\s\S]{0,200}cpuAffinityWarn"\)\.hidden = true/);
has('注册语言切换重渲染', /onLangChange\(\(\) => \{ renderCPUTopology/);
has('主 render 调用 CPU 拓扑渲染', /notifyLeaseChanges\(st\);\s*renderCPUTopology\(st\);/);

// 2.6 主题 token：CPU 卡 CSS 不写死颜色，只引用主题变量
const cssFrom = src.indexOf('/* ---------- T47 CPU 拓扑卡');
const cssTo = src.indexOf('section h2 { font-size: 13px;', cssFrom);
eq('能定位 CPU 卡 CSS 区块', cssFrom > 0 && cssTo > cssFrom, true);
const cpuCss = cssFrom >= 0 && cssTo > cssFrom ? src.slice(cssFrom, cssTo) : '';
eq('CPU 卡 CSS 没有写死十六进制颜色', /#[0-9a-fA-F]{3,8}\b/.test(cpuCss), false);
eq('CPU 卡 CSS 没有写死 rgb()/hsl()', /\b(?:rgb|hsl)a?\(/.test(cpuCss), false);
eq('CPU 卡 CSS 引用的主题 token', ['--free', '--busy', '--warn-bg', '--warn-line', '--resv-bg', '--resv-line', '--field', '--ink', '--soft', '--muted', '--line']
  .filter((v) => cpuCss.indexOf('var(' + v + ')') < 0), []);
has('深色主题下优先用 --ink / --muted 保证可读', /\.cpu-core \{[^}]*color: var\(--ink\)/);
has('深色主题有预留色变体（--resv-line/--resv-ink 覆盖）', /html\[data-theme="dark"\] \{[\s\S]{0,900}--resv-ink: #ffc9c9/);

// ---------- 3) i18n：新增 key 双语齐全 / 占位符一致 / 英文无中文 ----------
const i18nFrom = src.indexOf('const I18N = {');
const i18nTo = src.indexOf('const I18N_ERR_CODE_KEYS', i18nFrom);
if (i18nFrom < 0 || i18nTo <= i18nFrom) { console.error('I18N_EXTRACT_FAIL'); process.exit(1); }
const i18nChunk = src.slice(i18nFrom, i18nTo) + '\n;globalThis.__dict = I18N;';
const ictx = vm.createContext({});
vm.runInContext(i18nChunk, ictx);
const D = ictx.__dict;
const CPU_KEY_RE = /^(cpuTopo|cpuReserved|cpuPlacement|cpuStrategy|cpuAffinityAuto)\./;
const cpuKeys = Object.keys(D.zh).filter((k) => CPU_KEY_RE.test(k)).sort();
eq('新增 CPU 相关 i18n key 数量 ≥ 55', cpuKeys.length >= 55, true);
eq('zh / en 的 CPU key 集合完全一致', Object.keys(D.en).filter((k) => CPU_KEY_RE.test(k)).sort(), cpuKeys);
eq('zh CPU 文案全部非空', cpuKeys.filter((k) => typeof D.zh[k] !== 'string' || !D.zh[k].trim()), []);
eq('en CPU 文案全部非空', cpuKeys.filter((k) => typeof D.en[k] !== 'string' || !D.en[k].trim()), []);
eq('zh CPU 文案都含汉字（不是漏翻）', cpuKeys.filter((k) => !/[\u4e00-\u9fff]/.test(D.zh[k])), []);
eq('en CPU 文案不含中文', cpuKeys.filter((k) => /[\u4e00-\u9fff]/.test(D.en[k])), []);
const ph = (s) => [...String(s).matchAll(/\{(\w+)\}/g)].map((m) => m[1]).sort().join(',');
eq('zh / en 占位符集合一致', cpuKeys.filter((k) => ph(D.zh[k]) !== ph(D.en[k])), []);
eq('中英文案不是互相复制（抽样）', ['cpuTopo.title', 'cpuReserved.saved', 'cpuStrategy.label', 'cpuAffinityAuto.warning']
  .filter((k) => D.zh[k] === D.en[k]), []);
eq('关键交互文案 key 齐全', ['cpuTopo.title', 'cpuTopo.unavailable', 'cpuTopo.physGroup', 'cpuTopo.samePhys',
  'cpuTopo.classP', 'cpuTopo.classE', 'cpuTopo.legendUsable', 'cpuTopo.legendReserved', 'cpuTopo.legendExcluded',
  'cpuReserved.threadsOnly', 'cpuReserved.saved', 'cpuReserved.saveFailed',
  'cpuPlacement.title', 'cpuPlacement.refresh', 'cpuPlacement.reasons', 'cpuPlacement.confidence',
  'cpuStrategy.label', 'cpuStrategy.off', 'cpuAffinityAuto.label', 'cpuAffinityAuto.warning']
  .filter((k) => !D.zh[k] || !D.en[k]), []);

console.log(`cpui.test.js: ${pass} passed, ${fail} failed`);
if (fail) process.exit(1);
console.log('RESULT=OK');
