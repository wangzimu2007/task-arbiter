// T33 审计日志 前端回归测试 —— 仿 backup.test.js / priority.test.js：只读本树的成品 dist/index.html。
//
// 五块：
//   1) 纯函数（vm 抽 dist 里的同一份实现）：类型/操作者本地化映射、分页计算、页码夹取、
//      时间范围换算、前端关键字过滤、detail JSON 拍平、事件时间格式化；
//   2) 源码断言：历史页 tabs / 审计面板 / 表格列 / 过滤控件 / 分页 / 空错载态 / 刷新分发；
//   3) 绑定接线：GetAuditLog(limit, offset, kind, actor, since) 参数与分页偏移；
//   4) i18n：audit.* 的 zh / en 两份字典齐全、中英不同、占位符一致；
//   5) 主题：审计区样式只用主题 token（深色下可读，没有写死颜色）。
// 跑法：node audit.test.js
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

// ---------- 1) 抽「T33 审计日志（纯函数）」区块在 vm 里跑 ----------
const START = '// ---------- T33 审计日志（纯函数）----------';
const END = '// ---------- T33 审计日志（纯函数结束）----------';
const from = src.indexOf(START);
const to = src.indexOf(END, from);
if (from < 0 || to < 0 || to <= from) { console.error('EXTRACT_FAIL'); process.exit(1); }
const chunk = src.slice(from, to) + `
;globalThis.__au = { AUDIT_PAGE_SIZE, AUDIT_KIND_KEYS, AUDIT_ACTOR_KEYS,
  AUDIT_CATEGORY_PATTERNS, AUDIT_CATEGORY_KEYS,
  auditKindKey, auditKindLabel, auditActorLabel, auditPageCount, auditClampPage,
  auditPageInfo, auditRangeSince, auditMatchQuery, auditFilterRows,
  auditCategoryOf, auditCategoryLabel,
  auditFmtValue, auditDetailText, auditAtText };`;

// 测试用 zh 字典（只覆盖纯函数用到的 key），t() 语义与成品一致：缺 key 兜底 key 本身。
const ZH = {
  'audit.kindBackup': '备份',
  'audit.kindRestore': '恢复',
  'audit.kindExport': '导出',
  'audit.kindSecurityPreset': '安全档位',
  'audit.kindPriority': '优先级',
  'audit.kindApproval': '审批',
  'audit.kindDeletion': '删除',
  'audit.kindSettings': '设置',
  'audit.actorDesktop': '桌面端',
  'audit.actorApi': '本机 API',
  'audit.pageInfo': '第 {page} / {pages} 页',
};
const tStub = (k, params) => String(Object.prototype.hasOwnProperty.call(ZH, k) ? ZH[k] : k)
  .replace(/\{(\w+)\}/g, (m, key) => (params && params[key] != null ? String(params[key]) : m));

const ctx = vm.createContext({ Math, String, Number, Array, Object, JSON, Date, isNaN, t: tStub });
vm.runInContext(chunk, ctx);
const u = ctx.__au;
if (!u) { console.error('NO_EXPORTS'); process.exit(1); }

// ---------- 2) 常量 / 类型映射 ----------
eq('每页 50 条', u.AUDIT_PAGE_SIZE, 50);
eq('已认识 9 种事件类型', Object.keys(u.AUDIT_KIND_KEYS).length, 9);
const KIND_CASES = [
  ['backup_created', 'audit.kindBackup'],
  ['backup_restored', 'audit.kindRestore'],
  ['export_created', 'audit.kindExport'],
  ['security_preset_applied', 'audit.kindSecurityPreset'],
  ['force_kill_guard_first_enabled', 'audit.kindForceKillFirstEnabled'],
  ['task_priority_pinned', 'audit.kindPriority'],
  ['task_approved', 'audit.kindApproval'],
  ['task_deleted', 'audit.kindDeletion'],
  ['settings_updated', 'audit.kindSettings'],
];
for (const [kind, key] of KIND_CASES) {
  eq('kind 映射：' + kind, u.auditKindKey(kind), key);
}
// 历史分类（T90）：粗分类映射、跨多种 kind 的 chips 模式、分类显示名。
eq('分类：task_approved → 任务', u.auditCategoryOf('task_approved'), 'task');
eq('分类：lease_expired → 任务', u.auditCategoryOf('lease_expired'), 'task');
eq('分类：backup_created/export_created → 备份与导出',
  [u.auditCategoryOf('backup_created'), u.auditCategoryOf('export_created')], ['backup', 'backup']);
eq('分类：security_preset_applied → 安全', u.auditCategoryOf('security_preset_applied'), 'security');
eq('分类：force_kill_guard_first_enabled → 安全', u.auditCategoryOf('force_kill_guard_first_enabled'), 'security');
eq('分类：rule_notify / notify_channel_created → 规则与通知',
  [u.auditCategoryOf('rule_notify'), u.auditCategoryOf('notify_channel_created')], ['notify', 'notify']);
eq('分类：settings_updated → 设置', u.auditCategoryOf('settings_updated'), 'settings');
eq('分类：未知/系统事件 → 系统',
  [u.auditCategoryOf('http_panic_recovered'), u.auditCategoryOf('future_kind'), u.auditCategoryOf('')],
  ['system', 'system', 'system']);
eq('分类 chips 模式跨多个 kind（任务/备份）',
  [u.AUDIT_CATEGORY_PATTERNS.task, u.AUDIT_CATEGORY_PATTERNS.backup],
  ['task*,lease_expired', 'backup*,export*']);
eq('分类显示名走 i18n',
  [u.auditCategoryLabel('task', (k) => 'T:' + k), u.auditCategoryLabel('system', (k) => 'T:' + k)],
  ['T:audit.catTask', 'T:audit.catSystem']);

eq('未知 kind 不映射（界面回退原样显示）', [u.auditKindKey('future_kind'), u.auditKindKey(''), u.auditKindKey(null), u.auditKindKey(undefined)], ['', '', '', '']);
eq('kind 两侧空白会被 trim', u.auditKindKey('  task_approved  '), 'audit.kindApproval');
eq('类型显示名走 t()', u.auditKindLabel('backup_created'), '备份');
eq('类型显示名未知 kind 原样返回', u.auditKindLabel('future_kind'), 'future_kind');
eq('类型显示名可注入翻译函数', u.auditKindLabel('task_deleted', (k) => 'L:' + k), 'L:audit.kindDeletion');

// ---------- 3) 操作者映射 ----------
eq('desktop → 桌面端', u.auditActorLabel('desktop'), '桌面端');
eq('api → 本机 API', u.auditActorLabel('api'), '本机 API');
eq('未知操作者原样返回', u.auditActorLabel('lan-client'), 'lan-client');
eq('空操作者显示破折号', [u.auditActorLabel(''), u.auditActorLabel(null), u.auditActorLabel(undefined)], ['—', '—', '—']);
eq('操作者显示名可注入翻译函数', u.auditActorLabel('api', (k) => 'L:' + k), 'L:audit.actorApi');

// ---------- 4) 分页计算 ----------
eq('0 条也算 1 页', u.auditPageCount(0, 50), 1);
eq('负数按 0', u.auditPageCount(-5, 50), 1);
eq('50 条 1 页', u.auditPageCount(50, 50), 1);
eq('51 条 2 页', u.auditPageCount(51, 50), 2);
eq('120 条 3 页', u.auditPageCount(120, 50), 3);
eq('非数字 total 按 0', u.auditPageCount('abc', 50), 1);
eq('size 非法时回退 50', u.auditPageCount(120, 0), 3);
eq('页码夹取：0 → 1', u.auditClampPage(0, 120, 50), 1);
eq('页码夹取：负数 → 1', u.auditClampPage(-3, 120, 50), 1);
eq('页码夹取：正常范围原样', [u.auditClampPage(2, 120, 50), u.auditClampPage(3, 120, 50)], [2, 3]);
eq('页码夹取：越界 → 最后一页', u.auditClampPage(9, 120, 50), 3);
eq('页码夹取：非数字 → 1', u.auditClampPage('abc', 120, 50), 1);
eq('页码文案', u.auditPageInfo(2, 120, 50), '第 2 / 3 页');
eq('页码文案会自动夹取', u.auditPageInfo(99, 120, 50), '第 3 / 3 页');
eq('页码文案可注入翻译函数', u.auditPageInfo(1, 10, 50, (k, p) => k + ':' + p.page + '/' + p.pages), 'audit.pageInfo:1/1');

// ---------- 5) 时间范围 → since ----------
eq('时间范围 all → 空串（不限）', u.auditRangeSince('all', new Date(2026, 11, 2, 15, 30, 0)), '');
eq('时间范围未知值 → 空串', u.auditRangeSince('bogus', new Date(2026, 11, 2, 15, 30, 0)), '');
const todaySince = u.auditRangeSince('today', new Date(2026, 11, 2, 15, 30, 0));
const todayLocal = new Date(todaySince);
eq('today → 本地当天 0 点',
  [todayLocal.getFullYear(), todayLocal.getMonth(), todayLocal.getDate(), todayLocal.getHours(), todayLocal.getMinutes()],
  [2026, 11, 2, 0, 0]);
const sevenSince = u.auditRangeSince('7d', new Date(2026, 11, 2, 15, 30, 0));
eq('7d → 往前 7 × 24 小时', new Date(sevenSince).getTime(), new Date(2026, 11, 2, 15, 30, 0).getTime() - 7 * 86400000);
eq('today/7d 输出是 RFC3339（可用 Date 解析）', !isNaN(new Date(todaySince).getTime()) && !isNaN(new Date(sevenSince).getTime()), true);
eq('now 非法时用当前时间兜底（不抛错）', typeof u.auditRangeSince('today', null), 'string');

// ---------- 6) 前端关键字过滤 ----------
const ROWS = [
  { id: 1, kind: 'backup_created', actor: 'desktop', detail: '{"name":"arbiter-1.db"}', at: '2026-12-02T10:00:00' },
  { id: 2, kind: 'task_approved', actor: 'api', detail: '{"id":"t1","title":"高数作业"}', at: '2026-12-02T09:00:00' },
  { id: 3, kind: 'settings_updated', actor: 'desktop', detail: '{"changes":[{"field":"historyRetentionDays","from":0,"to":30}]}', at: '2026-12-02T08:00:00' },
];
eq('空关键字返回全部', u.auditFilterRows(ROWS, '').length, 3);
eq('关键字匹配 actor（大小写不敏感）', u.auditFilterRows(ROWS, 'API').map((r) => r.id), [2]);
eq('关键字匹配原始 kind', u.auditFilterRows(ROWS, 'backup').map((r) => r.id), [1]);
eq('关键字匹配本地化类型名（搜「设置」）', u.auditFilterRows(ROWS, '设置').map((r) => r.id), [3]);
eq('关键字匹配详情里的中文', u.auditFilterRows(ROWS, '高数').map((r) => r.id), [2]);
eq('关键字匹配本地化操作者名（搜「桌面端」）', u.auditFilterRows(ROWS, '桌面端').map((r) => r.id), [1, 3]);
eq('关键字无命中返回空数组', u.auditFilterRows(ROWS, 'no-such-keyword'), []);
eq('非数组输入按空处理', [u.auditFilterRows(null, 'x'), u.auditFilterRows(undefined, '')], [[], []]);
eq('auditMatchQuery 空查询恒真', u.auditMatchQuery(null, ''), true);
eq('auditMatchQuery 空行不匹配非空查询', u.auditMatchQuery(null, 'x'), false);

// ---------- 7) detail JSON → 一行文本 ----------
eq('空 detail 显示破折号', [u.auditDetailText(''), u.auditDetailText(null), u.auditDetailText(undefined)], ['—', '—', '—']);
eq('非法 JSON 原样返回', u.auditDetailText('not-json'), 'not-json');
eq('JSON 字符串值原样返回', u.auditDetailText('"hello"'), 'hello');
eq('普通对象拍平 k=v + from→to',
  u.auditDetailText('{"id":"t1","title":"任务","from":"pending","to":"approved"}'),
  'id=t1 · title=任务 · pending→approved');
eq('settings changes 数组拍平',
  u.auditDetailText('{"changes":[{"field":"historyRetentionDays","from":0,"to":30}],"source":"desktop"}'),
  'historyRetentionDays: 0→30 · source=desktop');
eq('null 字段保留 null', u.auditDetailText('{"id":"t1","warn":null}'), 'id=t1 · warn=null');
eq('嵌套对象用 JSON 展示', u.auditDetailText('{"from":{"a":1},"to":"x"}'), '{"a":1}→x');
eq('布尔值转字符串', u.auditDetailText('{"confirm":true}'), 'confirm=true');
eq('数组值 JSON 展示', u.auditFmtValue([1, 2]), '[1,2]');

// ---------- 8) 事件时间格式化 ----------
eq('ISO 秒 → 到分钟', u.auditAtText('2026-12-02T00:45:00'), '2026-12-02 00:45');
eq('空格分隔也认', u.auditAtText('2026-12-02 00:45:00'), '2026-12-02 00:45');
eq('空值显示破折号', [u.auditAtText(''), u.auditAtText(null), u.auditAtText(undefined)], ['—', '—', '—']);
eq('不足 16 字符原样返回', u.auditAtText('2026-12-02'), '2026-12-02');

// ---------- 9) 源码断言：历史页 tabs / 审计面板结构 ----------
has('历史区保留原有标题 h2', /data-i18n="history\.title"/);
has('两个 tab 按钮（统计 / 审计）', /id="histTabStats"[\s\S]{0,400}id="histTabAudit"/);
has('tab 按钮带 role=tab + aria-selected', /id="histTabStats"[^>]*role="tab"[^>]*aria-selected="true"/);
has('tabs 是 tablist 且有本地化 aria-label', /data-i18n-aria-label="audit\.tabsAria"[\s\S]{0,300}role="tablist"/);
has('统计面板容器', /id="histPanelStats"/);
has('审计面板容器默认隐藏', /id="histPanelAudit" hidden/);
has('原有统计表（histStats）仍在', /id="histStats"/);
has('原有最近记录表（histRows）仍在', /id="histRows"/);
has('原有留存下拉仍在', /id="histRetentionSel"/);
has('审计表格容器', /id="auditRows"/);
has('审计表格四列（时间 / 类型 / 操作者 / 详情）',
  /audit\.colTime[\s\S]{0,400}audit\.colKind[\s\S]{0,400}audit\.colActor[\s\S]{0,400}audit\.colDetail/);
has('过滤：类型下拉', /id="auditKind"/);
has('过滤：操作者输入', /id="auditActor"[^>]*type="search"/);
has('过滤：关键字输入', /id="auditSearch"[^>]*type="search"/);
has('过滤：时间范围下拉', /id="auditRange"/);
has('类型下拉含全部 + 常见类型（备份/恢复/安全档位/优先级/审批/删除/设置）',
  /audit\.kindAll[\s\S]{0,1200}audit\.kindBackup[\s\S]{0,300}audit\.kindRestore[\s\S]{0,300}audit\.kindSecurityPreset[\s\S]{0,400}audit\.kindPriority[\s\S]{0,300}audit\.kindApproval[\s\S]{0,300}audit\.kindDeletion[\s\S]{0,300}audit\.kindSettings/);
has('时间范围三档（今天 / 近 7 天 / 全部）',
  /audit\.rangeToday[\s\S]{0,300}audit\.range7d[\s\S]{0,300}audit\.rangeAll/);
has('分页：上一页 / 页码 / 下一页 / 每页 50 条',
  /id="auditPrev"[\s\S]{0,400}id="auditPageInfo"[\s\S]{0,400}id="auditNext"[\s\S]{0,400}audit\.pageSizeHint/);
has('加载态文案走 i18n', /audit\.loading/);
has('空态文案走 i18n', /audit\.empty/);
has('错误态文案走 i18n', /audit\.readFailed/);
has('顶部刷新按 tab 分发（审计页刷审计）', /__histTab === "audit"[\s\S]{0,120}__auditRefresh\(\)/);
has('切 tab 时同步 aria-selected', /setAttribute\("aria-selected", String\(!audit\)\)/);

// ---------- 10) 源码断言：渲染逻辑与绑定接线 ----------
has('调桌面绑定 GetAuditLog', /App\.GetAuditLog\(/);
has('分页传 limit=每页条数', /App\.GetAuditLog\(\s*PAGE,/);
has('翻页传 offset=(page-1)*PAGE', /\(page - 1\) \* PAGE/);
has('类型 / 操作者 / since 传服务端', /f\.kind,\s*\n\s*f\.actor,\s*\n\s*auditRangeSince/);
has('关键字只在前端过滤（不发请求）', /auditFilterRows\(lastItems, filters\(\)\.query\)/);
has('动态行内容过 escHtml（XSS 防护）', /esc\(auditKindLabel\(row\.kind\)\)/);
has('详情渲染过 escHtml', /esc\(detail\)/);
has('空态区分「无数据」与「当前页无匹配」', /total > 0 \? "audit\.emptyFiltered" : "audit\.empty"/);
has('翻页按钮在边界禁用', /disabled = page <= 1/);
has('下一页在末页禁用', /disabled = page >= pages/);
has('语言切换后重画审计表格', /I18N_RENDERERS\.push\(\(\) => \{[\s\S]{0,300}renderRows\(auditFilterRows\(lastItems/);
has('刷新钩子暴露给顶部按钮', /window\.__auditRefresh = loadAudit/);
has('操作者输入防抖（不逐字打请求）', /actorTimer = setTimeout/);
has('错误体走 errText 本地化短句', /renderError\(errText\(res\)\)/);

// ---------- 11) 主题：审计区只用 token，不写死颜色 ----------
const cssStart = src.indexOf('/* ---------- T33 审计日志：tabs / 筛选条 / 表格 / 分页 ---------- */');
const cssEnd = src.indexOf('/* ---------- 小栏目：可折叠', cssStart);
eq('审计区 CSS 区块存在', cssStart >= 0 && cssEnd > cssStart, true);
const auditCss = src.slice(cssStart, cssEnd);
eq('审计区样式使用主题 token（--ink/--muted/--line/--field/--card）',
  ['var(--ink)', 'var(--muted)', 'var(--line)', 'var(--field)'].every((tok) => auditCss.indexOf(tok) >= 0), true);
eq('审计区没有写死十六进制颜色（深色主题自动可读）', /#[0-9a-fA-F]{3,8}\b/.test(auditCss), false);

// ---------- 12) i18n：audit.* zh / en 两份字典 ----------
const zhStart = src.indexOf('const I18N = {');
const zhEnd = src.indexOf('const I18N_ERR_CODE_KEYS');
if (zhStart < 0 || zhEnd < 0) { console.error('I18N_EXTRACT_FAIL'); process.exit(1); }
const i18nChunk = src.slice(zhStart, zhEnd) + `;globalThis.__dict = I18N;`;
const dctx = vm.createContext({ Object, JSON, String, Array });
vm.runInContext(i18nChunk, dctx);
const dict = dctx.__dict;
if (!dict || !dict.zh || !dict.en) { console.error('I18N_NO_DICT'); process.exit(1); }
const zhKeys = Object.keys(dict.zh).filter((k) => k.indexOf('audit.') === 0).sort();
const enKeys = Object.keys(dict.en).filter((k) => k.indexOf('audit.') === 0).sort();
eq('audit.* zh / en key 集合一致', enKeys, zhKeys);
eq('audit.* key 数量 ≥ 36', zhKeys.length >= 36, true);
const placeholders = (s) => [...String(s).matchAll(/\{(\w+)\}/g)].map((m) => m[1]).sort().join(',');
eq('audit.* zh / en 占位符一致', zhKeys.filter((k) => placeholders(dict.zh[k]) !== placeholders(dict.en[k])), []);
eq('audit.* zh 值非空', zhKeys.filter((k) => !String(dict.zh[k] || '').trim()), []);
eq('audit.* en 值非空', enKeys.filter((k) => !String(dict.en[k] || '').trim()), []);
eq('audit.* 中英不同（没有漏翻复制）', zhKeys.filter((k) => dict.zh[k] === dict.en[k]), []);
eq('audit.* en 不含中文', enKeys.filter((k) => /[\u4e00-\u9fff]/.test(dict.en[k])), []);
eq('audit.* zh 都含汉字（纯标点/专有名要确认）',
  zhKeys.filter((k) => !/[\u4e00-\u9fff]/.test(dict.zh[k])), []);
for (const k of ['audit.tabStats', 'audit.tabAudit', 'audit.colTime', 'audit.colKind', 'audit.colActor',
  'audit.colDetail', 'audit.kindAll', 'audit.kindBackup', 'audit.kindRestore', 'audit.kindSecurityPreset',
  'audit.kindPriority', 'audit.kindApproval', 'audit.kindDeletion', 'audit.kindSettings',
  'audit.actorDesktop', 'audit.actorApi', 'audit.filterKind', 'audit.filterActor', 'audit.search',
  'audit.filterRange', 'audit.rangeToday', 'audit.range7d', 'audit.rangeAll', 'audit.prevPage',
  'audit.nextPage', 'audit.pageInfo', 'audit.pageSizeHint', 'audit.empty', 'audit.readFailed',
  'audit.loading', 'audit.countHint']) {
  eq('关键 key 存在：' + k, typeof dict.zh[k] === 'string' && typeof dict.en[k] === 'string', true);
}

// ---------- 13) 汇总 ----------
console.log(`audit.test.js: ${pass} passed, ${fail} failed`);
if (fail > 0) process.exit(1);
console.log('RESULT=OK');
