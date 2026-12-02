// T83 桌面入口补齐前端回归测试 —— 仿 preempt.test.js / i18n.test.js：只读成品 dist/index.html。
//
// 五块入口：签到窗口 / 令牌待还 / 保护名单 / 规则 DAG / 新建任务。
//
// 覆盖：
//   1) 纯函数（从 dist 抽同一份实现在 vm 里跑）：时段分钟/剩余时间/窗口星期、签到视图、
//      令牌指纹、债务行（两种数据源）、保护名单行、规则触发/动作、DAG 视图、建任务 payload
//      与 400/403 错误码映射；
//   2) 源码断言：五张卡片与关键控件 id、绑定调用（SigninDone/SigninReset/GetDebts/
//      DebtRepayStart/DebtRequestRepay/SaveProtected/DeleteProtected/
//      RestoreProtectedDefaults/ListRules/ToggleRule/RunRules/GetDAG/CreateTask）、
//      写操作错误/只读处理、明文令牌不回显；
//   3) i18n：T83 全部 key 中英都在、占位符一致；
//   4) 安全：动态文本过 escHtml、删除类动作二次确认、read_only 映射到明确文案。
// 跑法：node entries.test.js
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

// ---------- 1) 抽「T83 入口纯函数」区块在 vm 里跑 ----------
const PURE_START = '// ---------- T83 入口纯函数（开始）----------';
const PURE_END = '// ---------- T83 入口纯函数（结束）----------';
const from = src.indexOf(PURE_START);
const to = src.indexOf(PURE_END, from);
if (from < 0 || to < 0 || to <= from) { console.error('EXTRACT_FAIL'); process.exit(1); }
const pureChunk = src.slice(from, to) + `
;globalThis.__ent = {
  entWeekdayNames, entClockMinutes, entRemainMin, entDaysLabel, entWindowRange,
  entSigninView, entTokenFingerprint, entDebtRows, entDebtStateKey, entProtectedKindKey,
  entProtectedRows, entRuleTriggerView, entRuleTriggerKey, entRuleActionKey,
  entDagView, entTaskPayload, entTaskErrorKey
};`;
const ctx = vm.createContext({ Math, String, Number, Array, Object, JSON, isFinite });
vm.runInContext(pureChunk, ctx);
const u = ctx.__ent;
if (!u) { console.error('NO_EXPORTS'); process.exit(1); }

// ---------- 2) 时间/星期：签到窗口的「剩余多少分钟」口径 ----------
eq('HH:MM → 分钟', [u.entClockMinutes('09:30'), u.entClockMinutes('24:00'), u.entClockMinutes('00:00')], [570, 1440, 0]);
eq('非法时间 → null', [u.entClockMinutes('9'), u.entClockMinutes('24:30'), u.entClockMinutes('8:60'), u.entClockMinutes('')], [null, null, null, null]);
eq('普通窗口剩余 60 分钟', u.entRemainMin({ start: '09:00', end: '11:00' }, '2026-11-30T10:00:00'), 60);
eq('跨零点窗口剩余（23:00 → 02:00）', u.entRemainMin({ start: '22:00', end: '02:00' }, '2026-11-30T23:00:00'), 180);
eq('跨零点窗口次日凌晨剩余', u.entRemainMin({ start: '22:00', end: '02:00' }, '2026-12-01T01:00:00'), 60);
eq('窗口外/无窗口 → null', [u.entRemainMin(null, '2026-11-30T10:00:00'), u.entRemainMin({ start: '09:00', end: '11:00' }, '')], [null, null]);
eq('星期：全选 7 天 = 每天（空串交给 everyDay 文案）', u.entDaysLabel([1, 2, 3, 4, 5, 6, 7], u.entWeekdayNames('zh')), '');
eq('星期：空数组也按每天处理', u.entDaysLabel([], u.entWeekdayNames('zh')), '');
eq('星期：中文子集按周一→周日排序', u.entDaysLabel([5, 1, 3], u.entWeekdayNames('zh')), '周一 周三 周五');
eq('星期：英文子集', u.entDaysLabel([2], u.entWeekdayNames('en')), 'Tue');
eq('窗口区间文案', u.entWindowRange({ start: '09:00', end: '11:00' }), '09:00–11:00');

// ---------- 3) 签到视图：窗口内 / 窗口外 / 今日完成 ----------
const signinState = {
  now: '2026-11-30T10:00:00',
  currentSignin: { id: 'signin-1', title: '早间签到', days: [1], start: '09:00', end: '11:00', enabled: true },
  signinWindows: [
    { id: 'signin-1', title: '早间签到', days: [1], start: '09:00', end: '11:00', enabled: true },
    { id: 'signin-2', title: '晚间签到', days: [1, 2, 3, 4, 5], start: '21:00', end: '22:00', enabled: false },
  ],
  signinDone: [{ date: '2026-11-30', windowId: 'signin-0', title: '午间签到', doneAt: '2026-11-30T12:30:00', ok: true }],
};
const sv = u.entSigninView(signinState, 'zh');
eq('签到：窗口内 active + 剩余 60 分钟', [sv.active, sv.remainMin, sv.range], [true, 60, '09:00–11:00']);
eq('签到：今日完成 1 条（时间截取 HH:MM）', [sv.doneCount, sv.doneRows[0].title, sv.doneRows[0].time], [1, '午间签到', '12:30']);
eq('签到：窗口列表 2 条、第二条停用、工作日拼星期', [sv.rows.length, sv.rows[1].enabled, sv.rows[1].days], [2, false, '周一 周二 周三 周四 周五']);
const svOut = u.entSigninView({ now: '2026-11-30T12:00:00', currentSignin: null, signinWindows: [], signinDone: [] }, 'zh');
eq('签到：窗口外 + 空列表 + 无记录', [svOut.active, svOut.remainMin, svOut.rows.length, svOut.doneCount], [false, null, 0, 0]);

// ---------- 4) 令牌指纹：稳定、8 位 hex、不返回明文 ----------
const fp1 = u.entTokenFingerprint('0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef');
const fp2 = u.entTokenFingerprint('0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdee');
eq('指纹是 8 位十六进制', [fp1.length, /^[0-9a-f]{8}$/.test(fp1)], [8, true]);
eq('指纹稳定（同输入同结果）', u.entTokenFingerprint('abc'), fp1 === fp2 ? 'BUG' : u.entTokenFingerprint('abc'));
eq('不同令牌指纹不同', fp1 === fp2, false);
eq('空令牌 → 空指纹', u.entTokenFingerprint(''), '');
eq('指纹里不含令牌子串', fp1.indexOf('0123456') < 0, true);

// ---------- 5) 债务行：GET /api/debts 的 check 优先，state.debts 的读时字段兜底 ----------
const debtFromAPI = u.entDebtRows(
  [{ id: 'd1', holder: 'task-a', holderName: '任务 A', state: 'open', resource: { kind: 'vram', amountGB: 8, label: '显存' } }],
  { d1: { repayable: false, hint: '装不下：可用 2.0 GB', freeRealGB: 2 } });
eq('债务：check 的 repayable/hint 生效', [debtFromAPI[0].repayable, debtFromAPI[0].hint, debtFromAPI[0].holder], [false, '装不下：可用 2.0 GB', '任务 A']);
eq('债务：资源 label + 数量', [debtFromAPI[0].label, debtFromAPI[0].amountGB], ['显存', 8]);
const debtFromState = u.entDebtRows([{ id: 'd2', holder: 'x', state: 'open', repayable: true, repayHint: '装得下', resource: { kind: 'service' } }], {});
eq('债务：state.debts 的 repayable/repayHint 兜底', [debtFromState[0].repayable, debtFromState[0].hint], [true, '装得下']);
const debtUnknown = u.entDebtRows([{ id: 'd3', state: 'open', resource: {} }], {});
eq('债务：两边都没有可还信息 → null（显示未知，不冒充可还）', debtUnknown[0].repayable, null);
eq('债务：state 文案 key', [u.entDebtStateKey('open'), u.entDebtStateKey('repaying'), u.entDebtStateKey('done')], ['tok.stateOpen', 'tok.stateRepaying', 'tok.stateOther']);

// ---------- 6) 保护名单：类型 key / 行归一 ----------
eq('保护名单：类型 key 映射', [u.entProtectedKindKey('process'), u.entProtectedKindKey('window'), u.entProtectedKindKey('both'), u.entProtectedKindKey('nope')],
  ['prot.kindProcess', 'prot.kindWindow', 'prot.kindBoth', 'prot.kindUnknown']);
const protRows = u.entProtectedRows([{ id: 'p1', name: 'RustDesk', match: 'rustdesk', enabled: true }, { id: 'p2', name: 'X', match: 'x', kind: 'window', enabled: false }, null]);
eq('保护名单：行归一（默认 kind=process、默认启用）', [protRows.length, protRows[0].kind, protRows[0].enabled, protRows[1].kind, protRows[1].enabled], [2, 'process', true, 'window', false]);

// ---------- 7) 规则 / DAG ----------
const trigProbe = u.entRuleTriggerView({ trigger: { kind: 'probe', probe: 'vramFreeGB', op: 'lt', value: 4 } });
eq('规则：探针触发文本由服务端事实拼出', [trigProbe.kind, trigProbe.text], ['probe', 'vramFreeGB lt 4']);
eq('规则：时间触发（at）', u.entRuleTriggerView({ trigger: { kind: 'time', at: '03:00' } }).text, '03:00');
eq('规则：事件触发', u.entRuleTriggerView({ trigger: { kind: 'event', event: 'task_done' } }).text, 'task_done');
eq('规则：未知触发 key 回退', [u.entRuleTriggerKey('probe'), u.entRuleTriggerKey('time'), u.entRuleTriggerKey('event'), u.entRuleTriggerKey('x')],
  ['rule.triggerProbe', 'rule.triggerTime', 'rule.triggerEvent', 'rule.triggerOther']);
eq('规则：动作 key 映射', [u.entRuleActionKey('queue_task'), u.entRuleActionKey('notify'), u.entRuleActionKey('pause_rules'), u.entRuleActionKey('resume_rules'), u.entRuleActionKey('yield'), u.entRuleActionKey('x')],
  ['rule.actionQueue', 'rule.actionNotify', 'rule.actionPause', 'rule.actionResume', 'rule.actionYield', 'rule.actionOther']);
const dag = u.entDagView({
  nodes: [{ id: 't1', title: '任务一' }, { id: 't2', title: '任务二' }],
  edges: [{ from: 't1', to: 't2' }],
  order: ['t1', 't2'], running: 1, maxConcurrent: 2, cycles: [], failed: [],
});
eq('DAG：节点/边/运行数', [dag.nodes, dag.edges, dag.running, dag.maxConcurrent], [2, 1, 1, 2]);
eq('DAG：拓扑序与边都换成任务标题', [dag.order, dag.edgePairs], [['任务一', '任务二'], [{ from: '任务一', to: '任务二' }]]);
const dagSummary = u.entDagView({ order: ['id-x'], running: 0, maxConcurrent: 0, cycles: [['a']], failed: [] });
eq('DAG：state.dag 摘要（无 nodes/edges）也能渲染', [dagSummary.nodes, dagSummary.edges, dagSummary.cycles, dagSummary.order], [0, 0, 1, ['id-x']]);

// ---------- 8) 新建任务 payload：字段映射 + 校验 ----------
eq('建任务：必填标题', u.entTaskPayload({ title: '  ', resources: ['cpu'], durationMin: 30 }), { ok: false, error: 'nt.needTitle' });
eq('建任务：至少一个资源', u.entTaskPayload({ title: 'x', resources: [], durationMin: 30 }), { ok: false, error: 'nt.needResource' });
eq('建任务：时长范围', [u.entTaskPayload({ title: 'x', resources: ['cpu'], durationMin: 0 }).error, u.entTaskPayload({ title: 'x', resources: ['cpu'], durationMin: 1441 }).error],
  ['nt.needDuration', 'nt.needDuration']);
eq('建任务：vram 非数字/负数要报错', u.entTaskPayload({ title: 'x', resources: ['cpu'], durationMin: 1, vramGB: '-1' }).error, 'nt.needNumber');
eq('建任务：ram 超上限要报错', u.entTaskPayload({ title: 'x', resources: ['cpu'], durationMin: 1, ramGB: '99999' }).error, 'nt.needNumber');
const built = u.entTaskPayload({
  title: ' 通宵渲染 ', resources: ['cpu', 'gpu', 'cpu'], kind: 'video', priority: 'P2',
  durationMin: '90', vramGB: '8', ramGB: '', dependsOn: ['task-a', ' '], manual: true, preapproved: false,
});
eq('建任务：合法表单 → 请求体', built.ok, true);
eq('建任务：payload 形状（title 去空格 / resources 对象 / 数字转换）',
  [built.payload.title, built.payload.resources, built.payload.durationMin, built.payload.vramGB, built.payload.ramGB],
  ['通宵渲染', { cpu: 1, gpu: 1 }, 90, 8, undefined]);
eq('建任务：可选字段只在有值时出现', [built.payload.kind, built.payload.priority, built.payload.dependsOn, built.payload.manual, 'preapproved' in built.payload],
  ['video', 'P2', ['task-a'], true, false]);
const builtEmpty = u.entTaskPayload({ title: 'x', resources: ['cpu'], durationMin: 5 });
eq('建任务：全可选字段缺省时 payload 干净', ['kind' in builtEmpty.payload, 'priority' in builtEmpty.payload, 'dependsOn' in builtEmpty.payload], [true, false, false]);
eq('建任务：错误码 → 400/403/其它 三档文案', [
  u.entTaskErrorKey('invalid_param'), u.entTaskErrorKey('bad_request'),
  u.entTaskErrorKey('read_only'), u.entTaskErrorKey('p1_requires_desktop'),
  u.entTaskErrorKey('desktop_capability_required'), u.entTaskErrorKey('resource_busy'),
], ['nt.errInvalid', 'nt.errInvalid', 'nt.errDenied', 'nt.errDenied', 'nt.errDenied', 'nt.errConflict']);

// ---------- 9) 源码断言：五张卡片 + 关键控件都在 ----------
[['签到卡', 'signinCard', ['signinChip', 'signinNow', 'signinDoneList', 'signinWindows', 'signinDoneBtn', 'signinResetBtn']],
 ['令牌待还卡', 'tokenCard', ['tokenLan', 'tokenLedger', 'tokenDebts', 'tokenFpBtn', 'tokenRotateBtn']],
 ['保护名单卡', 'protectedCard', ['protectedRows', 'protectedForm', 'protName', 'protMatch', 'protKind', 'protAddBtn', 'protDefaultsBtn']],
 ['规则与 DAG 卡', 'rulesCard', ['rulesRows', 'rulesRunBtn', 'dagMeta', 'dagBody']],
 ['新建任务卡', 'newTaskCard', ['newTaskForm', 'ntTitle', 'ntKind', 'ntPriority', 'ntDuration', 'ntVram', 'ntRam', 'ntResources', 'ntDepends', 'ntManual', 'ntPreapproved', 'ntResult']],
].forEach(([label, cardId, ids]) => {
  eq(`${label}：卡片与 ${ids.length} 个控件 id 都在`, ids.every((id) => src.indexOf(`id="${id}"`) >= 0) && src.indexOf(`id="${cardId}"`) >= 0, true);
});

// ---------- 10) 源码断言：绑定调用（桌面壳只转发，不重复实现后端语义）----------
[['签到完成', /call\("SigninDone", ""\)/], ['签到重置', /call\("SigninReset", "\{\}"\)/],
 ['债务列表', /call\("GetDebts"\)/], ['试还', /call\("DebtRepayStart", id\)/], ['请求归还', /call\("DebtRequestRepay", id\)/],
 ['保护名单保存', /call\("SaveProtected", JSON\.stringify\(body\)\)/], ['保护名单删除', /call\("DeleteProtected", id\)/],
 ['保护名单恢复默认', /call\("RestoreProtectedDefaults"\)/],
 ['规则列表', /call\("ListRules"\)/], ['规则启停', /call\("ToggleRule", String\(id\),/], ['规则立即运行', /call\("RunRules"\)/],
 ['DAG 读取', /call\("GetDAG"\)/], ['新建任务', /call\("CreateTask", JSON\.stringify\(payload\.payload\)\)/],
 ['令牌只读信息', /call\("GetLANInfo"\)/], ['令牌按需回读', /call\("RevealLANToken"\)/], ['令牌轮换', /call\("RotateLANToken"\)/],
].forEach(([label, re]) => has(`绑定调用：${label}`, re));

// ---------- 11) 错误 / 只读 / 权限：每个写动作都有明确失败文案，不静默 ----------
['signinMsg', 'tokenMsg', 'protectedMsg', 'rulesMsg'].forEach((id) => has(`页面有 ${id} 错误/状态区`, new RegExp(`id="${id}"`)));
has('签到完成失败走 signin.doneFailed（带 detail）', /entMsg\("signinMsg", t\("signin\.doneFailed", \{ detail: entErrText\(res\) \}\), "err"\)/);
has('签到无窗口给专门原因（no_window）', /String\(res\.error \|\| ""\) === "no_window"[\s\S]{0,120}signin\.noWindowReason/);
has('签到重置失败走 signin.resetFailed', /signin\.resetFailed/);
has('试还不可还时展示服务端原因（tok.repayBlocked）', /tok\.repayBlocked/);
eq('保护名单删除/启停/恢复失败都有文案', /prot\.deleteFailed/.test(src) && /prot\.toggleFailed/.test(src) && /prot\.restoreFailed/.test(src), true);
eq('规则启停/运行/DAG 读取失败都有文案', /rule\.toggleFailed/.test(src) && /rule\.runFailed/.test(src) && /rule\.dagUnavailable/.test(src), true);
has('建任务失败按错误码分 400/403/其它三档并带 detail', /entTaskErrorKey\(code\)[\s\S]{0,80}entErrText\(res\)/);
has('未知错误码兜底到 nt.errConflict', /return "nt\.errConflict"/);
has('本地只读模式（read_only）提示写在卡片里', /nt\.readonlyHint/);

// ---------- 12) 安全断言 ----------
has('令牌明文转指纹后立刻丢弃（只把指纹存变量）', /tokenFp = entTokenFingerprint\(String\(res\.token\)\)/);
eq('明文令牌从不进 innerHTML', /innerHTML[^;\n]*res\.token/.test(src), false);
eq('令牌/指纹不写 localStorage', /localStorage\.setItem\([^)]*token/i.test(src) || /localStorage\.setItem\([^)]*tokenFp/.test(src), false);
has('保护名单删除是两段式确认（第一次只 arm）', /confirmArmed\["prot:" \+ id\] = Date\.now\(\)/);
has('令牌轮换先二次确认', /entConfirm\(t\("tok\.rotateConfirmTitle"\), t\("tok\.rotateConfirmBody"\)/);
eq('动态文本统一走 escHtml（表格行）',
  /entProtectedRows\([\s\S]{0,600}esc\(p\.name\)/.test(src) && /esc\(d\.hint\)/.test(src) && /esc\(r\.name \|\| r\.id\)/.test(src), true);
has('DAG 文案也过 escHtml', /t\("rule\.dagOrder", \{ order: dag\.order\.join\(" → "\) \}\)/);

// ---------- 13) i18n：T83 全部 key 中英都在、占位符一致 ----------
const I18N_START = '// ---------- T26 i18n';
const I18N_END = 'const fmtGB =';
const iFrom = src.indexOf(I18N_START);
const iTo = src.indexOf(I18N_END, iFrom);
const iChunk = src.slice(iFrom, iTo) + ';globalThis.__i18n = { I18N };';
const ictx = vm.createContext({ Math, String, Number, Array, Object, JSON, Date, RegExp, Intl });
vm.runInContext(iChunk, ictx);
const I18N = ictx.__i18n.I18N;
const prefixes = ['signin.', 'tok.', 'prot.', 'rule.', 'nt.'];
const entKeys = Object.keys(I18N.zh).filter((k) => prefixes.some((p) => k.indexOf(p) === 0)).sort();
const entEnKeys = Object.keys(I18N.en).filter((k) => prefixes.some((p) => k.indexOf(p) === 0)).sort();
eq('T83 key 集合中英一致', entEnKeys, entKeys);
eq('T83 key 数量 ≥ 120', entKeys.length >= 120, true);
eq('T83 每一条 en 都有非空值', entEnKeys.every((k) => typeof I18N.en[k] === 'string' && I18N.en[k].trim().length > 0), true);
eq('T83 每一条 zh 都有非空值', entKeys.every((k) => typeof I18N.zh[k] === 'string' && I18N.zh[k].trim().length > 0), true);
const ph = (s) => [...String(s).matchAll(/\{(\w+)\}/g)].map((m) => m[1]).sort().join(',');
eq('T83 占位符中英一致', entKeys.filter((k) => ph(I18N.zh[k]) !== ph(I18N.en[k])), []);
// 关键 key 必须有（防止以后删了文案只留 UI）
['signin.markDone', 'signin.resetToday', 'signin.noWindowReason', 'tok.showFp', 'tok.rotate',
 'tok.repay', 'tok.requestRepay', 'prot.restoreDefaults', 'rule.runNow', 'rule.dagReadOnly',
 'nt.submit', 'nt.okPending', 'nt.errDenied', 'nt.readonlyHint',
].forEach((k) => has(`关键 key 存在：${k}`, new RegExp(`"${k.replace('.', '\\.')}"`)));
// 静态文案：新增卡片的 data-i18n 值必须都能在字典里解析到
const newI18nAttrs = [...src.matchAll(/data-i18n="((?:signin|tok|prot|rule|nt)\.[^"]+)"/g)].map((m) => m[1]);
eq('卡片上的 data-i18n 全部有 zh 文案', newI18nAttrs.filter((k) => !I18N.zh[k]).sort(), []);
eq('卡片上的 data-i18n 全部有 en 文案', newI18nAttrs.filter((k) => !I18N.en[k]).sort(), []);

// ---------- 14) 渲染/刷新接线：15s 轮询与语言切换重画 ----------
has('启动立即刷新一次', /refreshEntries\(\);\s*\n\s*setInterval\(refreshEntries, 15000\)/);
has('语言切换会重画五块动态内容', /onLangChange\(\(\) => \{\s*\n\s*renderSignin\(\);[\s\S]{0,200}renderRules\(\);/);
has('刷新时四路只读数据并发拉取', /Promise\.all\(\[call\("GetDebts"\), call\("GetLANInfo"\), call\("ListRules"\), call\("GetDAG"\)\]\)/);
has('债务绑定失败退回 state.debts', /Array\.isArray\(lastDebts\.debts\)\) \? lastDebts\.debts : \(Array\.isArray\(st\.debts\)/);

console.log(`entries.test.js: ${pass} passed, ${fail} failed`);
if (fail) process.exit(1);
console.log('RESULT=OK');
