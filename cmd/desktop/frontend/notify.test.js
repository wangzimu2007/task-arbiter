// T35 通知中心 前端回归测试 —— 仿 audit.test.js：只读本树的成品 dist/index.html。
//
// 五块：
//   1) 纯函数（vm 抽 dist 里的同一份实现）：设置规范化、免打扰判定（含跨零点）、
//      状态差异 → 通知条目、审计事件映射、外部检测、去重/上限/未读数/时间显示、
//      外部通道计划（toast / 微信）；
//   2) 源码断言：顶栏铃铛 + 未读徽标 + 面板 + 设置组（开关/测试按钮/URL/免打扰）；
//   3) 绑定接线：App.Notify / App.WechatPush / GetAuditLog 调用点、5 秒轮询、localStorage 键；
//   4) i18n：notify.* / settings.notify* / settings.quiet* 的 zh / en 两份字典齐全、占位符一致；
//   5) 主题：通知区样式只用主题 token（深色主题下可读，没有写死颜色）。
// 跑法：node notify.test.js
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

// ---------- 1) 抽「T35 通知中心（纯函数）」区块在 vm 里跑 ----------
const START = '// ---------- T35 通知中心（纯函数）----------';
const END = '// ---------- T35 通知中心（纯函数结束）----------';
const from = src.indexOf(START);
const to = src.indexOf(END, from);
if (from < 0 || to < 0 || to <= from) { console.error('EXTRACT_FAIL'); process.exit(1); }
const chunk = src.slice(from, to) + `
;globalThis.__nt = { NOTIFY_STORAGE_KEY, NOTIFY_MAX_ITEMS, NOTIFY_SILENT_KINDS, NOTIFY_IMPORTANT_KINDS,
  NOTIFY_AUDIT_KEYS, notifySettings, notifyParseClock, notifyMinutesOf, notifyInQuietHours, notifyLocalStamp,
  notifyEntry, notifyParseDetail, notifyAuditParams, notifyAuditEntry, notifyAuditEntries, notifyLatestEventAt,
  notifyAuditSince, notifyStateEntries, notifyForeignEntries, foreignNotifyEligible, foreignSnapshotIsEligible, notifyNormalizeStore, notifyMergeEntries,
  notifyUnreadCount, notifyMarkAllRead, notifyClearList, notifyAtText, notifyIsSilent, notifyShouldExternal,
  notifyExternalPlan, notifyInAppMuted, notifyEntryText };`;

// 测试用 zh 字典（只覆盖纯函数用到的 key），t() 语义与成品一致：缺 key 兜底 key 本身。
const ZH = {
  'notify.pending.title': '有新任务待批准',
  'notify.pending.body': '「{title}」需要你批准才能开始',
  'notify.yield.title': '有任务请求让路',
  'notify.yield.body': '「{title}」请求占用资源{by}，请考虑让路',
  'notify.yield.by': '（来自「{by}」）',
  'notify.taskDone.title': '任务完成',
  'notify.taskDone.body': '「{title}」已结束',
  'notify.audit.backupCreated.title': '已创建备份',
  'notify.audit.backupCreated.body': '备份文件：{name}',
  'notify.audit.ruleNotify.title': '规则通知',
  'notify.audit.ruleNotify.body': '规则「{rule}」：{message}',
};
const tStub = (k, params) => String(Object.prototype.hasOwnProperty.call(ZH, k) ? ZH[k] : k)
  .replace(/\{(\w+)\}/g, (m, key) => (params && params[key] != null ? String(params[key]) : ""));

const ctx = vm.createContext({ Math, String, Number, Array, Object, JSON, Date, RegExp, isNaN, t: tStub });
vm.runInContext(chunk, ctx);
const u = ctx.__nt;
if (!u) { console.error('NO_EXPORTS'); process.exit(1); }

// ---------- 2) 常量 ----------
eq('localStorage 键固定', u.NOTIFY_STORAGE_KEY, 'arbiter.notify.v1');
eq('最多保留 100 条', u.NOTIFY_MAX_ITEMS, 100);
eq('静默类型：设置/优先级/模式', u.NOTIFY_SILENT_KINDS, ['settings_updated', 'task_priority_pinned', 'mode']);
eq('重要类型五类', u.NOTIFY_IMPORTANT_KINDS, ['pending', 'yield', 'backup_restored', 'security_preset_applied', 'foreign']);

// ---------- 3) 设置规范化 ----------
const EMPTY_NOTIFY = {
  enabled: true, toast: false, sound: true, wechatURL: '', wechatConfigured: false, wechatHint: '',
  quietFrom: '', quietTo: '', quietMuteAll: false,
};
eq('缺省设置：通知开、toast 关、微信未配置、免打扰空', u.notifySettings({}), EMPTY_NOTIFY);
eq('显式关通知 / 开 toast / 免打扰静音',
  u.notifySettings({ notifyEnabled: false, notifyToast: true, quietFrom: '23:00', quietTo: '07:00', quietMuteAll: true }),
  { enabled: false, toast: true, sound: true, wechatURL: '', wechatConfigured: false, wechatHint: '', quietFrom: '23:00', quietTo: '07:00', quietMuteAll: true });
eq('微信 URL 去首尾空白、字段 null 兜住', u.notifySettings({ notifyWechatURL: '  https://x/y  ', quietFrom: null, quietTo: undefined }).wechatURL, 'https://x/y');
eq('notifyEnabled 只认显式 false', [u.notifySettings({ notifyEnabled: 0 }).enabled, u.notifySettings({ notifyEnabled: 'false' }).enabled], [true, true]);
eq('null / 非对象输入不抛错', u.notifySettings(null), EMPTY_NOTIFY);
// T36：服务端读回只有 configured / hint（不含原值）时，规范化结果要能表达「已配置」
const redacted = u.notifySettings({ notifyWechatConfigured: true, notifyWechatHint: '…abcd' });
eq('脱敏读回：已配置 + 末尾提示，wechatURL 为空（不回显）',
  [redacted.wechatConfigured, redacted.wechatHint, redacted.wechatURL], [true, '…abcd', '']);
eq('未配置时 configured=false / hint 空',
  [u.notifySettings({}).wechatConfigured, u.notifySettings({}).wechatHint], [false, '']);
eq('旧库保留原值：仍能识别已配置并从原值推导「主机+key 末 4 位」提示',
  (() => { const n = u.notifySettings({ notifyWechatURL: 'https://sctapi.ftqq.com/SCT123.send' }); return [n.wechatConfigured, n.wechatHint]; })(),
  [true, 'sctapi.ftqq.com…T123']);
// 幂等：DOM 轮询里会把规范化后的对象再喂一次（notifyExternalPlan / notifyInAppMuted），
// 不幂等会把 toast / 微信 URL / 已配置状态丢了（t35 场景真实踩过）。
eq('notifySettings 幂等（再规范化一次不丢字段）',
  u.notifySettings(u.notifySettings({
    notifyToast: true, notifyWechatURL: 'https://x/y',
    quietFrom: '23:00', quietTo: '07:00', quietMuteAll: true,
  })),
  { enabled: true, toast: true, sound: true, wechatURL: 'https://x/y', wechatConfigured: true, wechatHint: 'x…y', quietFrom: '23:00', quietTo: '07:00', quietMuteAll: true });

// ---------- 4) 成对时间解析 / 免打扰 ----------
eq('HH:MM 解析', [u.notifyParseClock('00:00'), u.notifyParseClock('23:59'), u.notifyParseClock(' 07:05 ')], [0, 1439, 425]);
eq('非法时间 → -1', ['9:00', '24:00', '12:60', '', 'x', null, undefined].map((x) => u.notifyParseClock(x)), [-1, -1, -1, -1, -1, -1, -1]);
const at = (h, m) => new Date(2026, 11, 2, h, m, 0);
const quietCases = [
  ['未配置', '', '', at(23, 30), false],
  ['只填一端', '23:00', '', at(23, 30), false],
  ['非法格式', 'x', 'y', at(23, 30), false],
  ['两端相同视为未启用', '08:00', '08:00', at(8, 0), false],
  ['同日区间内', '09:30', '12:00', at(10, 0), true],
  ['同日起点算静音', '09:30', '12:00', at(9, 30), true],
  ['同日终点恢复', '09:30', '12:00', at(12, 0), false],
  ['同日区间前', '09:30', '12:00', at(9, 29), false],
  ['跨零点 23:30', '23:00', '07:00', at(23, 30), true],
  ['跨零点 00:00', '23:00', '07:00', at(0, 0), true],
  ['跨零点 06:59', '23:00', '07:00', at(6, 59), true],
  ['跨零点 07:00 恢复', '23:00', '07:00', at(7, 0), false],
  ['跨零点中午不静音', '23:00', '07:00', at(12, 0), false],
];
for (const [name, f, t2, now, want] of quietCases) {
  eq('免打扰：' + name, u.notifyInQuietHours(f, t2, now), want);
}
eq('时间戳格式与后端 events.at 一致', u.notifyLocalStamp(new Date(2026, 11, 2, 3, 4, 5)), '2026-12-02T03:04:05');

// ---------- 5) 审计事件 → 通知条目 ----------
const AUDIT_CASES = [
  ['backup_created', { name: 'arbiter-1.db' }, 'audit:7', 'info',
    'notify.audit.backupCreated.title', 'notify.audit.backupCreated.body', { name: 'arbiter-1.db' }],
  ['backup_restored', { name: 'b.db', preRestoreBackup: 'pre.db' }, 'audit:8', 'warn',
    'notify.audit.backupRestored.title', 'notify.audit.backupRestored.body', { name: 'b.db', pre: 'pre.db' }],
  ['security_preset_applied', { preset: 'lan-readonly' }, 'audit:9', 'warn',
    'notify.audit.securityPreset.title', 'notify.audit.securityPreset.body', { preset: 'lan-readonly' }],
  ['task_approved', { id: 't1', title: '渲染' }, 'audit:10', 'info',
    'notify.audit.taskApproved.title', 'notify.audit.taskApproved.body', { title: '渲染' }],
  ['task_deleted', { id: 't2', title: '旧任务' }, 'audit:11', 'warn',
    'notify.audit.taskDeleted.title', 'notify.audit.taskDeleted.body', { title: '旧任务' }],
  ['task_priority_pinned', { id: 't3', from: '', pinned: 'P0' }, 'audit:12', 'info',
    'notify.audit.priorityPinned.title', 'notify.audit.priorityPinned.body', { id: 't3', tier: 'P0' }],
  ['rule_notify', { ruleName: '显存告警', message: '显存不足' }, 'audit:14', 'info',
    'notify.audit.ruleNotify.title', 'notify.audit.ruleNotify.body', { rule: '显存告警', message: '显存不足' }],
  ['settings_updated', { changes: [{ field: 'a' }, { field: 'b' }] }, 'audit:13', 'info',
    'notify.audit.settingsUpdated.title', 'notify.audit.settingsUpdated.body', { n: 2 }],
];
const evAt = '2026-12-02T10:00:00';
for (const [kind, detail, wantId, level, titleKey, bodyKey, params] of AUDIT_CASES) {
  const e = u.notifyAuditEntry({ id: Number(wantId.split(':')[1]), kind, at: evAt, detail: JSON.stringify(detail) });
  eq('审计映射 id/kind：' + kind, [e.id, e.kind], [wantId, kind]);
  eq('审计映射 level：' + kind, e.level, level);
  eq('审计映射模板：' + kind, [e.titleKey, e.bodyKey, e.at], [titleKey, bodyKey, evAt]);
  eq('审计映射参数：' + kind, e.params, params);
  eq('审计条目初始未读：' + kind, e.read, false);
}
eq('未知 kind 不生成条目', u.notifyAuditEntry({ id: 1, kind: 'future_kind' }), null);
eq('缺 id / 空 id 不生成', [u.notifyAuditEntry({ kind: 'backup_created' }), u.notifyAuditEntry({ id: '', kind: 'backup_created' })], [null, null]);
eq('坏 detail 不抛错', u.notifyAuditEntry({ id: 2, kind: 'backup_created', detail: '{bad json' }).params, { name: '—' });
eq('一批事件映射并跳过未知', u.notifyAuditEntries([
  { id: 1, kind: 'backup_created', at: evAt, detail: '{}' },
  { id: 2, kind: 'unknown_kind', at: evAt },
]).map((x) => x.id), ['audit:1']);
eq('最新事件时间', u.notifyLatestEventAt([{ at: '2026-12-02T09:00:00' }, { at: '2026-12-02T10:00:00' }]), '2026-12-02T10:00:00');
eq('按游标过滤新事件', u.notifyAuditSince([
  { id: 3, at: '2026-12-02T10:00:00' },
  { id: 2, at: '2026-12-02T09:00:00' },
], '2026-12-02T09:30:00').map((x) => x.id), [3]);

// ---------- 6) /api/state 差异 → 通知条目 ----------
const baseState = () => ({
  mode: 'reserved',
  pending: [{ id: 'p1', title: '任务一' }],
  leases: [{ id: 'l1', taskId: 't1', title: '任务一' }],
  tasks: [{ id: 't1', title: '任务一', status: 'running' }, { id: 't2', title: '任务二', status: 'pending' }],
});
eq('首次轮询（prev=null）不补报历史', u.notifyStateEntries(null, baseState(), '2026-12-02T10:00:00'), []);

const prev1 = baseState();
const next1 = baseState();
next1.pending.push({ id: 'p2', title: '任务二' });
const e1 = u.notifyStateEntries(prev1, next1, '2026-12-02T10:00:01');
eq('pending 增加生成一条通知', e1.map((x) => [x.id, x.kind, x.level, x.params.title]),
  [['state:pending:p2', 'pending', 'warn', '任务二']]);
eq('pending 数量不变但换了任务也会报', (() => {
  const a = { pending: [{ id: 'p1', title: 'A' }], leases: [], tasks: [] };
  const b = { pending: [{ id: 'p2', title: 'B' }], leases: [], tasks: [] };
  return u.notifyStateEntries(a, b, '2026-12-02T10:00:00').map((x) => x.id);
})(), ['state:pending:p2']);
eq('pending 不变不生成', u.notifyStateEntries(baseState(), baseState(), '2026-12-02T10:00:00'), []);

const withYield = baseState();
withYield.leases[0].yieldRequested = { by: 'holder', byTitle: '大任务', at: '2026-12-02T09:59:00' };
const yieldEntries = u.notifyStateEntries(baseState(), withYield, '2026-12-02T10:00:02');
eq('新让路请求生成通知（带请求方标题）', yieldEntries.map((x) => [x.kind, x.params.title, x.params.byTitle]),
  [['yield', '任务一', '大任务']]);
eq('同一让路请求重复轮询不重复报',
  u.notifyStateEntries(withYield, withYield, '2026-12-02T10:00:03').map((x) => x.kind).filter((k) => k === 'yield'), []);

const donePrev = baseState();
const doneNext = baseState();
doneNext.tasks[0].status = 'done';
const doneEntries = u.notifyStateEntries(donePrev, doneNext, '2026-12-02T10:00:04');
eq('running→done 生成任务完成通知', doneEntries.map((x) => [x.id, x.kind]), [['state:task-done:t1', 'taskDone']]);
eq('pending→done 不算 running→done', (() => {
  const a = baseState();
  const b = baseState();
  b.tasks[1].status = 'done';
  return u.notifyStateEntries(a, b, '2026-12-02T10:00:00').filter((x) => x.kind === 'taskDone');
})(), []);

const modeEntries = u.notifyStateEntries({ mode: 'reserved' }, { mode: 'available' }, '2026-12-02T10:00:05');
eq('模式切换只记一条 info（静默类型）', modeEntries.map((x) => [x.kind, x.level, u.notifyIsSilent(x)]),
  [['mode', 'info', true]]);

// ---------- 7) 外部占用检测（F1-S1-01/02：严格资格 + 有效快照门禁） ----------
const flags = { registered: false, protected: false, ignored: false };
const foreignData = { items: [
  { name: 'BetterGI.exe', role: 'automation', confidence: 'high', match: 'name', notifyEligible: true, ...flags },
  { name: 'ok-ww.exe', role: 'automation', confidence: 'high', match: 'name', notifyEligible: true, ...flags },
  { name: 'yuanshen.exe', category: 'game', role: 'game', confidence: 'high', match: 'name', notifyEligible: false, ...flags },
  { name: 'March7th Launcher.exe', role: 'automation', confidence: 'low', match: 'name', notifyEligible: false, ...flags },
  { name: 'pythonw.exe', role: 'unknown', confidence: 'low', match: 'path', notifyEligible: false, ...flags },
  { name: 'legacy-name-only.exe' },
  { name: 'registered.exe', role: 'automation', confidence: 'high', match: 'name', notifyEligible: false, registered: true, protected: false, ignored: false },
  { name: 'ignored.exe', role: 'automation', confidence: 'high', match: 'name', notifyEligible: true, registered: false, protected: false, ignored: true },
  { name: 'protected.exe', role: 'automation', confidence: 'high', match: 'name', notifyEligible: true, registered: false, protected: true, ignored: false },
  { name: 'tampered.exe', role: 'game', confidence: 'high', match: 'name', notifyEligible: true, ...flags },
] };
const fe1 = u.notifyForeignEntries([], foreignData, '2026-12-02T10:00:00');
eq('首次只记高置信合格项', fe1.entries.map((x) => x.id), ['state:foreign:BetterGI.exe', 'state:foreign:ok-ww.exe']);
eq('已见名单只含合格项（低置信/游戏/旧服务/排除项不进名单）', fe1.seen, ['BetterGI.exe', 'ok-ww.exe']);
eq('低置信/游戏/旧服务/排除/不一致项不报也不进名单', (() => {
  const r = u.notifyForeignEntries([], { items: foreignData.items.slice(2) }, '2026-12-02T10:00:00');
  return [r.entries.length, r.seen.length];
})(), [0, 0]);
eq('同一进程不重复报', u.notifyForeignEntries(fe1.seen, foreignData, '2026-12-02T10:00:01').entries, []);
eq('新合格进程（名单外）会报', u.notifyForeignEntries(['a.exe'], { items: [{ name: 'b.exe', role: 'automation', confidence: 'high', match: 'name', notifyEligible: true, ...flags }] }, '2026-12-02T10:00:00')
  .entries.map((x) => x.params.name), ['b.exe']);
const lowRow = { name: 'late.exe', role: 'automation', confidence: 'low', match: 'name', notifyEligible: false, ...flags };
const lowR = u.notifyForeignEntries([], { items: [lowRow] }, '2026-12-02T10:00:00');
eq('低置信不报/不进名单', [lowR.entries.length, lowR.seen.length], [0, 0]);
const highRow = { name: 'late.exe', role: 'automation', confidence: 'high', match: 'name', notifyEligible: true, ...flags };
eq('低转高后可提醒', u.notifyForeignEntries(lowR.seen, { items: [highRow] }, '2026-12-02T10:00:01').entries.map((x) => x.id), ['state:foreign:late.exe']);
// F1-S1-02：不完整标志/错误类型/空名称/矛盾组合一律不报、不进名单。
const badRows = [
  { name: 'missing-flags.exe', role: 'automation', confidence: 'high', match: 'name', notifyEligible: true },
  { name: 'null-flag.exe', role: 'automation', confidence: 'high', match: 'name', notifyEligible: true, registered: null, protected: false, ignored: false },
  { name: 'zero-flag.exe', role: 'automation', confidence: 'high', match: 'name', notifyEligible: true, registered: 0, protected: false, ignored: false },
  { name: 'string-flag.exe', role: 'automation', confidence: 'high', match: 'name', notifyEligible: true, registered: 'false', protected: false, ignored: false },
  { name: '', role: 'automation', confidence: 'high', match: 'name', notifyEligible: true, ...flags },
  { name: '   ', role: 'automation', confidence: 'high', match: 'name', notifyEligible: true, ...flags },
  { name: 123, role: 'automation', confidence: 'high', match: 'name', notifyEligible: true, ...flags },
  { name: 'contradiction.exe', role: 'game', confidence: 'high', match: 'name', notifyEligible: true, ...flags },
  { name: 'not-eligible.exe', role: 'automation', confidence: 'high', match: 'name', notifyEligible: false, ...flags },
];
const badR = u.notifyForeignEntries([], { items: badRows }, '2026-12-02T10:00:00');
eq('缺字段/错类型/空名/矛盾不报不进名单', [badR.entries.length, badR.seen.length], [0, 0]);
eq('名称为字符串且 trim 非空才合格', u.foreignNotifyEligible({ name: '  ok.exe  ', role: 'automation', confidence: 'high', match: 'name', notifyEligible: true, ...flags }), true);
eq('名单最多保留 200 个', u.notifyForeignEntries(new Array(200).fill('x'), { items: [] }, '2026-12-02T10:00:00').seen.length, 200);
// F1-S1-01：快照门禁（坏对象/错误对象/非数组 items/缺 scanEnabled 不消耗首次静默；有效空数组可 seed）。
const goodMeta = { scan: true, enabled: true };
eq('有效空数组快照可 seed', u.foreignSnapshotIsEligible({ scanEnabled: true, items: [] }, goodMeta), true);
eq('有效非空数组快照可 seed', u.foreignSnapshotIsEligible({ scanEnabled: true, items: [{ name: 'x' }] }, goodMeta), true);
eq('坏快照不 seed', [
  [null, goodMeta], [{}, goodMeta], [{ error: 'scan_failed', items: [] }, goodMeta],
  [{ items: [] }, goodMeta], [{ scanEnabled: true, items: null }, goodMeta], [{ scanEnabled: true, items: {} }, goodMeta],
  [{ scanEnabled: false, items: [] }, goodMeta], [{ scanEnabled: true, items: [] }, { scan: true, enabled: false }],
  [{ scanEnabled: true, items: [] }, { scan: false, enabled: true }], [{ scanEnabled: true, items: [] }, null],
].map(([d, m]) => u.foreignSnapshotIsEligible(d, m)), [false, false, false, false, false, false, false, false, false, false]);
// 坏快照不推进状态后，已有合格项 → 后续新合格项：坏快照不产生通知；有效首扫 seed；新增项通知。
eq('坏快照不产生通知（门禁 false）', u.foreignSnapshotIsEligible({ error: 'x', items: [] }, goodMeta), false);
eq('有效首扫后新增合格项可通知', u.notifyForeignEntries([], { items: [highRow] }, '2026-12-02T10:00:00').entries.map((x) => x.id), ['state:foreign:late.exe']);

// ---------- 8) 持久化：规范化 / 去重 / 上限 / 已读 ----------
const rawStore = {
  items: [
    { id: 'a', kind: 'pending', level: 'warn', titleKey: 'k', bodyKey: 'b', params: { title: 'A' }, at: '2026-12-02T10:00:00', read: false },
    { id: 'a', kind: 'pending', at: '2026-12-02T09:00:00' },   // 重复 id 丢弃
    { id: 'b', kind: 'taskDone', at: '2026-12-02T09:30:00', read: true },
  ],
  lastEventAt: '2026-12-02T09:59:00',
  seenForeign: ['x.exe'],
};
const norm = u.notifyNormalizeStore(rawStore);
eq('规范化保留 2 条（重复 id 去重）', norm.items.map((x) => x.id), ['a', 'b']);
eq('规范化保留已读/游标/外部名单', [norm.items[1].read, norm.lastEventAt, norm.seenForeign], [true, '2026-12-02T09:59:00', ['x.exe']]);
eq('坏 JSON 字符串 → 空结构', u.notifyNormalizeStore('{bad'), { items: [], lastEventAt: '', seenForeign: [] });
eq('null → 空结构', u.notifyNormalizeStore(null), { items: [], lastEventAt: '', seenForeign: [] });

const merged = u.notifyMergeEntries({ items: [rawStore.items[2]], lastEventAt: 'x', seenForeign: [] },
  [rawStore.items[0], rawStore.items[0], { id: 'c', at: '2026-12-02T10:05:00' }]);
eq('合并去重：重复入参只留一份', merged.fresh.map((x) => x.id).sort(), ['a', 'c']);
eq('合并按时间倒序', merged.store.items.map((x) => x.id), ['c', 'a', 'b']);
eq('合并保留游标', merged.store.lastEventAt, 'x');
eq('合并不会重复已存在的条目', u.notifyMergeEntries({ items: [rawStore.items[0]] }, [rawStore.items[0]]).fresh, []);

const many = [];
for (let i = 0; i < 120; i++) many.push({ id: 'n' + i, at: '2026-12-02T10:00:' + String(i % 60).padStart(2, '0') });
eq('合并后最多 100 条', u.notifyMergeEntries(null, many).store.items.length, 100);

eq('未读数', u.notifyUnreadCount([{ read: false }, { read: true }, {}, null]), 2);
const marked = u.notifyMarkAllRead({ items: [{ id: 'a' }, { id: 'b', read: false }], lastEventAt: 'L', seenForeign: ['z'] });
eq('全部已读后未读 0', u.notifyUnreadCount(marked.items), 0);
eq('全部已读保留游标与名单', [marked.lastEventAt, marked.seenForeign], ['L', ['z']]);
const cleared = u.notifyClearList({ items: [{ id: 'a' }], lastEventAt: 'L', seenForeign: ['z'] });
eq('清空列表但保留游标（不会补报旧事件）', [cleared.items.length, cleared.lastEventAt], [0, 'L']);

// ---------- 9) 时间显示 ----------
const nowDay = new Date(2026, 11, 2, 15, 0, 0);
eq('今天的条目显示 HH:MM', u.notifyAtText('2026-12-02T10:00:00', nowDay), '10:00');
eq('今年的条目显示 MM-DD HH:MM', u.notifyAtText('2026-11-30T10:00:00', nowDay), '11-30 10:00');
eq('往年的条目显示 YYYY-MM-DD', u.notifyAtText('2025-01-02T10:00:00', nowDay), '2025-01-02');
eq('无效时间显示空串', [u.notifyAtText('', nowDay), u.notifyAtText(null, nowDay), u.notifyAtText('x', nowDay)], ['', '', '']);

// ---------- 10) 外部通道计划 / 应用内静音 ----------
const important = [
  { id: '1', kind: 'pending' },
  { id: '2', kind: 'backup_restored' },
  { id: '3', kind: 'settings_updated' },   // 静默
  { id: '4', kind: 'task_priority_pinned' }, // 静默
  { id: '5', kind: 'mode' },               // 静默
];
eq('静默类型判定', [u.notifyIsSilent({ kind: 'settings_updated' }), u.notifyIsSilent({ kind: 'pending' })], [true, false]);
eq('重要类型判定', important.map((x) => u.notifyShouldExternal(x)), [true, true, false, false, false]);
eq('通知关掉：不发外部通道', u.notifyExternalPlan(important, { notifyEnabled: false, notifyToast: true }, nowDay),
  { enabled: false, quiet: false, important: true, toast: false, wechat: false });
eq('没有重要通知：不发外部通道', u.notifyExternalPlan([{ id: '1', kind: 'settings_updated' }], { notifyToast: true }, nowDay).important, false);
eq('开 toast + 配微信：都发', u.notifyExternalPlan(important, { notifyToast: true, notifyWechatURL: 'https://x/y' }, nowDay),
  { enabled: true, quiet: false, important: true, toast: true, wechat: true });
const quietNow = new Date(2026, 11, 2, 3, 0, 0);
eq('免打扰：toast 与微信都不发', u.notifyExternalPlan(important, { notifyToast: true, notifyWechatURL: 'https://x/y', quietFrom: '23:00', quietTo: '07:00' }, quietNow),
  { enabled: true, quiet: true, important: true, toast: false, wechat: false });
// T36：读回脱敏后只有 configured——「已配置」判断不能依赖 wechatURL 原值
eq('脱敏读回（只有 configured）→ 微信仍发', u.notifyExternalPlan(important, { notifyToast: true, notifyWechatConfigured: true }, nowDay),
  { enabled: true, quiet: false, important: true, toast: true, wechat: true });
eq('脱敏读回未配置 → 微信不发', u.notifyExternalPlan(important, { notifyWechatConfigured: false }, nowDay).wechat, false);
eq('免打扰 + 全部静音 → 应用内轻提示也停', u.notifyInAppMuted({ quietFrom: '23:00', quietTo: '07:00', quietMuteAll: true }, quietNow), true);
eq('免打扰但未勾全部静音 → 应用内仍提示', u.notifyInAppMuted({ quietFrom: '23:00', quietTo: '07:00' }, quietNow), false);
eq('通知总开关关掉 → 应用内也静音', u.notifyInAppMuted({ notifyEnabled: false }, nowDay), true);
eq('非免打扰时段应用内正常提示', u.notifyInAppMuted({ quietFrom: '23:00', quietTo: '07:00', quietMuteAll: true }, nowDay), false);

// ---------- 11) 条目文案（按当前语言渲染，参数替换）----------
const pendTxt = u.notifyEntryText(u.notifyEntry('state:pending:x', 'pending', 'warn',
  'notify.pending.title', 'notify.pending.body', { title: '渲染夜景' }, evAt));
eq('待批准文案', pendTxt, { title: '有新任务待批准', body: '「渲染夜景」需要你批准才能开始' });
const yieldTxt = u.notifyEntryText(u.notifyEntry('state:yield:x', 'yield', 'warn',
  'notify.yield.title', 'notify.yield.body', { title: '渲染夜景', byTitle: '大任务' }, evAt));
eq('让路文案拼上请求方', yieldTxt.body, '「渲染夜景」请求占用资源（来自「大任务」），请考虑让路');
eq('无请求方标题时不拼括号', u.notifyEntryText(u.notifyEntry('x', 'yield', 'warn', 'notify.yield.title', 'notify.yield.body',
  { title: 'A', byTitle: '' }, evAt)).body, '「A」请求占用资源，请考虑让路');
eq('缺正文模板时 body 为空', u.notifyEntryText(u.notifyEntry('x', 'pending', 'warn', 'notify.pending.title', '', {}, evAt)).body, '');
eq('bodyKey 为空不调用 t(bodyKey)', u.notifyEntryText({ titleKey: '', bodyKey: '', kind: 'x', params: {} }).title, '');

// ---------- 12) 源码断言：铃铛 / 面板 / 设置组 / 绑定 ----------
has('顶栏铃铛按钮', /id="notifyBell"/);
has('未读徽标', /id="notifyBadge"/);
has('铃铛按钮带 aria-expanded', /id="notifyBell"[^>]*aria-expanded/);
has('通知面板容器', /id="notifyPanel"/);
has('通知列表容器', /id="notifyList"/);
has('全部已读按钮', /id="notifyMarkAll"/);
has('清空按钮', /id="notifyClear"/);
has('面板空态文案', /id="notifyEmpty"[^>]*data-i18n="notify.empty"/);
has('通知项包含级别色条 class', /class="notify-bar"/);
has('通知项未读高亮 class', /notify-item lv-/);
has('localStorage 持久化键', /NOTIFY_STORAGE_KEY = "arbiter\.notify\.v1"/);
has('5 秒轮询间隔', /const POLL_MS = 5000/);
has('轮询 /api/state 差异', /notifyStateEntries\(prevState, st/);
has('轮询审计日志 GetAuditLog', /GetAuditLog\(AUDIT_LIMIT, 0, "", "", toRFC3339\(auditCursor\)\)/);
has('调桌面绑定 App.Notify 发系统通知', /\.Notify\(txt\.title, txt\.body\)/);
has('调桌面绑定 App.WechatPush 发微信', /\.WechatPush\(txt\.title, txt\.body\)/);
has('前端不直接 fetch 外网（微信走桌面绑定）', /只接受 https:/); // 占位：见下方 lacks
lacks('通知脚本里没有直接 fetch 外网', /fetch\(\s*["']https?:/);
has('外部检测回调接线', /__notifyForeignScan/);
has('外部检测脚本调用通知中心', /window\.__notifyForeignScan\(data/);
has('语言切换后重画面板', /onLangChange\(\(\) => \{ renderAll\(\); \}\)/);
// T36：微信 URL 读回脱敏 / 写时才发 / 显式清除
has('微信 URL 输入框不回填服务端值', /if \(input && document\.activeElement !== input && !wechatDirty\) input\.value = "";/);
has('空输入不提交 notifyWechatURL（写时才发）', /if \(typed\) body\.notifyWechatURL = typed;/);
has('显式清除提交 notifyWechatClear 标志（空串单独出现不清除）', /saveSettingsRequest\(\{ notifyWechatClear: true \}\)/);
lacks('清除不再依赖空串', /saveSettingsRequest\(\{ notifyWechatURL: "" \}\)/);
has('清除按钮走二次确认', /askConfirm\(t\("settings\.notifyWechatClearTitle"\)/);
has('状态行显示已配置/末尾提示', /settings\.notifyWechatStateOn/);
has('回填设置时保留已配置状态（body 不含密钥）', /hasWechatInfo/);
has('保存成功提示「密钥不回显」', /settings\.notifyWechatSavedNoEcho/);
// 设置组控件
for (const id of ['setNotifyEnabled', 'setNotifyToast', 'setNotifyToastTest', 'setNotifyWechatURL',
  'setNotifyWechatSave', 'setNotifyWechatTest', 'setNotifyWechatClear', 'setNotifyWechatState',
  'setQuietFrom', 'setQuietTo', 'setQuietMuteAll']) {
  has('通知设置控件 #' + id, new RegExp('id="' + id + '"'));
}
has('设置抽屉回填通知设置', /window\.__applyNotifySettings\(st\)/);
has('底部保存带上通知字段', /window\.__notifyFormBody/);
has('测试通知按钮调 App.Notify', /async function testToast\(\)/);
has('测试微信按钮调 App.WechatPush', /async function testWechat\(\)/);
has('免打扰只填一端时客户端先拦截', /settings\.quietPairRequired/);

// ---------- 13) i18n：notify.* / settings.notify* / settings.quiet* 双语齐全 ----------
const I18N_START = '// ---------- T26 i18n';
const I18N_END = 'const fmtGB =';
const iFrom = src.indexOf(I18N_START);
const iTo = src.indexOf(I18N_END, iFrom);
if (iFrom < 0 || iTo <= iFrom) { console.error('I18N_EXTRACT_FAIL'); process.exit(1); }
const iCtx = vm.createContext({ Math, String, Number, Array, Object, JSON, Date, RegExp, Intl });
vm.runInContext(src.slice(iFrom, iTo) + ';globalThis.__i18n = { I18N };', iCtx);
const zh = iCtx.__i18n.I18N.zh;
const en = iCtx.__i18n.I18N.en;
const notifyKeys = Object.keys(zh).filter((k) => k.indexOf('notify.') === 0).sort();
const settingsNotifyKeys = Object.keys(zh).filter((k) =>
  k.indexOf('settings.notify') === 0 || k.indexOf('settings.quiet') === 0).sort();
eq('notify.* 双语文案数量一致且 ≥ 40', [notifyKeys.length >= 40, notifyKeys.length === Object.keys(en).filter((k) => k.indexOf('notify.') === 0).length], [true, true]);
eq('settings 通知/免打扰文案齐全（≥ 20）', settingsNotifyKeys.length >= 20, true);
eq('notify.* / settings 新 key 在 en 里都有', notifyKeys.concat(settingsNotifyKeys).filter((k) => !Object.prototype.hasOwnProperty.call(en, k)), []);
const ph = (s) => [...String(s).matchAll(/\{(\w+)\}/g)].map((m) => m[1]).sort().join(',');
eq('新文案 zh / en 占位符一致',
  notifyKeys.concat(settingsNotifyKeys).filter((k) => ph(zh[k]) !== ph(en[k])), []);
eq('关键通知 key 存在', [
  'notify.title', 'notify.bellTitle', 'notify.empty', 'notify.markAllRead', 'notify.clear',
  'notify.pending.title', 'notify.yield.title', 'notify.taskDone.title', 'notify.foreign.title',
  'notify.audit.backupRestored.title', 'notify.audit.securityPreset.title', 'notify.audit.ruleNotify.title',
  'notify.toastTestOk', 'notify.wechatTestOk', 'notify.wechatFailed',
  'settings.notifyEnabled', 'settings.notifyToast', 'settings.notifyToastTest',
  'settings.notifyWechat', 'settings.quiet', 'settings.quietMuteAll', 'settings.notifySaved',
].filter((k) => !zh[k] || !en[k]), []);
eq('通知文案中英不同（抽样）', [
  'notify.title', 'notify.pending.title', 'notify.yield.title', 'notify.markAllRead', 'settings.quiet',
].filter((k) => zh[k] === en[k]), []);

// ---------- 14) 主题 token：通知区样式不写死颜色 ----------
const cssFrom = src.indexOf('/* ---------- T35 通知中心：顶栏铃铛');
const cssTo = src.indexOf('/* 带 display 的组件', cssFrom);
if (cssFrom < 0 || cssTo <= cssFrom) { console.error('CSS_EXTRACT_FAIL'); process.exit(1); }
const notifyCss = src.slice(cssFrom, cssTo);
eq('通知区 CSS 不含写死十六进制颜色', /#[0-9a-fA-F]{3,8}\b/.test(notifyCss), false);
eq('通知区 CSS 不含 rgb( 写死颜色', /rgb\(/.test(notifyCss), false);
eq('通知面板用主题色 token', /background: var\(--card\)/.test(notifyCss) && /color: var\(--ink\)/.test(notifyCss), true);
eq('未读徽标用强调色 token', /background: var\(--accent\)/.test(notifyCss), true);

// ---------- 汇总 ----------
console.log(`notify.test.js: ${pass} passed, ${fail} failed`);
if (fail > 0) process.exit(1);
console.log('RESULT=OK');
