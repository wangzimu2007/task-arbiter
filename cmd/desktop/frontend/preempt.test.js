// T22 抢占阶段 2 前端回归测试 —— 仿 priority.test.js / i18n.test.js：只读成品 dist/index.html。
//
// 四块：
//   1) 纯函数（vm 抽 dist 里的同一份实现）：强杀入口条件、进程树摘要、中断快照事实、
//      请求参数、短时间格式；
//   2) 源码断言：让路中断折叠区、恢复按钮、强制终止按钮、二次确认弹窗接线、绑定调用；
//   3) i18n：preempt.* / fold.preempted 中英两份都在、占位符一致、风险文案说清「仅 P-1」；
//   4) 安全断言：动态文本都过 escHtml；删/强杀类破坏性动作都先 askConfirm。
// 跑法：node preempt.test.js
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

// ---------- 1) 抽「T22 抢占阶段 2（纯函数）」区块在 vm 里跑 ----------
const START = '// ---------- T22 抢占阶段 2（纯函数）----------';
const END = '// ---------- T22 抢占阶段 2（纯函数结束）----------';
const from = src.indexOf(START);
const to = src.indexOf(END, from);
if (from < 0 || to < 0 || to <= from) { console.error('EXTRACT_FAIL'); process.exit(1); }
const chunk = src.slice(from, to) + `
;globalThis.__p2 = { p2ForceKillEligible, p2ProcessTreeSummary, p2InterruptInfo, p2ForceKillArgs, p2ShortTime };`;
const ctx = vm.createContext({ Math, String, Number, Array, Object, JSON, isNaN });
vm.runInContext(chunk, ctx);
const u = ctx.__p2;
if (!u) { console.error('NO_EXPORTS'); process.exit(1); }

// ---------- 2) 强杀入口条件（与 Go 端 prepareForceKill 同口径）----------
const p1 = { id: 'task-p1', priorityTier: 'P-1', prioritySource: 'explicit', title: 'P-1 任务' };
const p0 = { id: 'task-p0', priorityTier: 'P0', prioritySource: 'auto', title: 'P0 任务' };
const tree = { root: { pid: 5000, name: 'powershell.exe' }, children: [{ pid: 5001 }, { pid: 5002 }] };
const byId = { 'task-p1': p1, 'task-p0': p0 };
const baseLease = {
  id: 'lease-1', taskId: 'task-h', processReport: tree,
  yieldRequested: { by: 'task-p1', byTitle: 'P-1 任务', timedOut: true },
};
eq('P-1 + 宽限已过 + 已上报 → 可强杀', u.p2ForceKillEligible(baseLease, byId), { eligible: true, code: '', byTaskId: 'task-p1', byTitle: 'P-1 任务' });
eq('没有租约 → no_request', u.p2ForceKillEligible(null, byId), { eligible: false, code: 'no_request' });
eq('没有让路请求 → no_request', u.p2ForceKillEligible({ id: 'l' }, byId), { eligible: false, code: 'no_request' });
eq('宽限期未过 → grace_not_expired', u.p2ForceKillEligible({ yieldRequested: { by: 'task-p1', timedOut: false }, processReport: tree }, byId), { eligible: false, code: 'grace_not_expired' });
eq('没有进程树上报 → no_process_report', u.p2ForceKillEligible({ yieldRequested: { by: 'task-p1', timedOut: true } }, byId), { eligible: false, code: 'no_process_report' });
eq('请求方 P0 → not_p1', u.p2ForceKillEligible({ yieldRequested: { by: 'task-p0', timedOut: true }, processReport: tree }, byId), { eligible: false, code: 'not_p1' });
eq('请求方不存在 → not_p1（不能凭空强杀）', u.p2ForceKillEligible({ yieldRequested: { by: 'task-gone', timedOut: true }, processReport: tree }, byId), { eligible: false, code: 'not_p1' });
// 老服务端没有 priorityTier：退回显式 priority 字段（P-1 只能人工设置）。
eq('老服务端 fallback priority=P-1', u.p2ForceKillEligible(
  { yieldRequested: { by: 'old-p1', timedOut: true }, processReport: tree },
  { 'old-p1': { id: 'old-p1', priority: 'p-1', title: '旧 P-1' } }),
  { eligible: true, code: '', byTaskId: 'old-p1', byTitle: '旧 P-1' });

// ---------- 3) 进程树摘要 ----------
eq('进程树摘要：根 + 子进程数', u.p2ProcessTreeSummary(tree), { rootPid: 5000, childCount: 2 });
eq('进程树摘要：空', u.p2ProcessTreeSummary(null), { rootPid: 0, childCount: 0 });
eq('进程树摘要：只有根', u.p2ProcessTreeSummary({ root: { pid: 42 } }), { rootPid: 42, childCount: 0 });
eq('进程树摘要：坏 children 不抛错', u.p2ProcessTreeSummary({ root: { pid: 42 }, children: 'x' }), { rootPid: 42, childCount: 0 });

// ---------- 4) 中断快照事实 ----------
const snapTask = {
  id: 'task-h', interrupt: {
    forceKilled: true,
    requeueAt: '2026-12-01T10:02:00',
    processReport: tree,
    forceKill: { success: true, killed: [{ pid: 5000 }, { pid: 5001 }], failed: [] },
  },
};
eq('中断快照：强杀数量/重排队/进程树', u.p2InterruptInfo(snapTask),
  { forceKilled: true, killedCount: 2, failedCount: 0, requeueAt: '2026-12-01T10:02:00', recoveredAt: '', requeueReason: '', processTree: { rootPid: 5000, childCount: 2 } });
eq('中断快照：没有 task → 全空', u.p2InterruptInfo(null).forceKilled, false);
eq('中断快照：普通让路（无强杀）', u.p2InterruptInfo({ interrupt: { requeueAt: '2026-12-01T10:02:00' } }),
  { forceKilled: false, killedCount: 0, failedCount: 0, requeueAt: '2026-12-01T10:02:00', recoveredAt: '', requeueReason: '', processTree: { rootPid: 0, childCount: 0 } });
eq('中断快照：恢复方式', u.p2InterruptInfo({ interrupt: { recoveredAt: '2026-12-01T10:03:00', requeueReason: 'manual' } }).requeueReason, 'manual');

// ---------- 5) 强杀请求参数 ----------
eq('强杀参数：taskId/leaseId/byTaskId', u.p2ForceKillArgs(baseLease), { taskId: 'task-h', leaseId: 'lease-1', byTaskId: 'task-p1' });
eq('强杀参数：空租约', u.p2ForceKillArgs(null), { taskId: '', leaseId: '', byTaskId: '' });

// ---------- 6) 短时间 ----------
eq('短时间：取 HH:MM:SS', u.p2ShortTime('2026-12-01T10:02:03'), '10:02:03');
eq('短时间：短串/非串 → 空', [u.p2ShortTime('2026'), u.p2ShortTime(null), u.p2ShortTime(123)], ['', '', '']);

// ---------- 7) 源码断言：折叠区 / 按钮 / 二次确认 / 绑定 ----------
has('新增「让路中断」折叠区', /<details class="fold" id="foldPreempted" data-fold="preempted" open>/);
has('折叠标题带数量容器', /id="foldPreemptedTitle" data-foldlabel="让路中断">让路中断（0）</);
has('中断快照表体', /<tbody id="preempted">/);
has('租约行渲染出「让路超时」徽标', /t\("preempt\.timedOut"\)/);
has('租约行有强制终止按钮（data-forcekill + leaseId）', /data-forcekill="\$\{tid\}" data-lease="\$\{escHtml\(l\.id \|\| ""\)\}"/);
has('强杀入口条件走 p2ForceKillEligible', /const fk = p2ForceKillEligible\(l, taskById\);/);
has('中断快照渲染走 p2InterruptInfo', /const info = p2InterruptInfo\(it\);/);
has('恢复按钮（data-resume）', /data-resume="\$\{id\}"/);
has('恢复调用 App.ResumeTask', /App\.ResumeTask\(rv\.dataset\.resume\)/);
has('强杀调用桌面绑定 ForceKillTask（四个参数，含短时令牌）', /App\.ForceKillTask\(args\.taskId, args\.leaseId, args\.byTaskId, token\)/);
has('强杀前第二次确认（askConfirm 两次）', /const yes1 = await askConfirm\([\s\S]{0,260}const yes2 = await askConfirm\(/);
has('折叠数量随数据更新（让路中断）', /setFoldCount\("foldPreemptedTitle", t\("fold\.preempted"\), preempted\.length\)/);
has('中断任务从 tasksByPriority 之外单独渲染（读 st.preempted）', /const preempted = st\.preempted \|\| \[\];/);

// ---------- 7.1) T22 加固第二轮：guard 状态 / 第三层密码 / 令牌复用 / 错误码处理 ----------
has('tick 会并行刷新 guard 状态（按钮可用性依赖它）', /const jobs = \[window\.go\.main\.App\.GetState\(\), p2RefreshGuard\(\)\];/);
has('guard 未启用时强制终止按钮 disabled（附提示）', /data-forcekill="\$\{tid\}" data-lease="\$\{escHtml\(l\.id \|\| ""\)\}" class="danger" disabled title=/);
has('点击强杀入口先看 guard 是否启用', /if \(!fkGuard \|\| !fkGuard\.enabled\) \{ showToast\(t\("forcekill\.disabledHint"\)\); return; \}/);
has('第三层密码 → PreemptAuth 换令牌', /window\.go\.main\.App\.PreemptAuth\(v\.one\)/);
has('密码弹窗：单密码 / 旧+新密码两种模式', /title: firstTime \? t\("forcekill\.setTitle"\) : t\("forcekill\.enableTitle"\)/);
has('首次启用弹窗额外警告「唯一凭据 / 其它程序调用」', /firstTime[\s\S]{0,260}forcekill\.firstEnableWarning/);
has('改密码弹窗用双输入框（旧 + 新）', /mode: "two",\s*\n\s*submit: forceKillSubmit\(\(v\) => App\(\)\.ChangeForceKillGuardPassword\(v\.old, v\.next\)\)/);
has('令牌保存进本会话（p2SetPreemptToken）', /p2SetPreemptToken\(out\.token, out\.expiresAt\)/);
has('本会话令牌有效则跳过密码', /let token = p2ValidPreemptToken\(\);[\s\S]{0,160}token = await p2AskPreemptToken\(\);/);
has('bad_auth_token → 清令牌并重输一次密码重试', /code === "bad_auth_token" && attempt === 0/);
has('force_kill_disabled → 提示去设置启用', /code === "force_kill_disabled"/);
has('preempt_locked → 显示锁定倒计时', /t\("forcekill\.locked", \{ sec:/);
has('bad_password → 弹窗里显示本地化错误', /if \(code === "bad_password"\) return t\("forcekill\.badPassword"\);/);
has('密码弹窗关闭时清空输入（不滞留 DOM）', /if \(pwOne\) pwOne\.value = "";/);
has('设置卡片有启用 / 改密 / 关闭三个入口', /id="setForceKillEnable"[\s\S]{0,320}id="setForceKillChange"[\s\S]{0,220}id="setForceKillDisable"/);
has('guard 卡片状态行（未启用 / 已启用 / 锁定倒计时）', /t\("forcekill\.lockedStatus", \{ sec: g\.lockedSeconds \}\)/);
has('启用/关闭/改密都走密码弹窗', /App\(\)\.EnableForceKillGuard\(v\.one\)[\s\S]{0,1200}App\(\)\.DisableForceKillGuard\(v\.one\)[\s\S]{0,1200}App\(\)\.ChangeForceKillGuardPassword\(v\.old, v\.next\)/);

// ---------- 8) i18n：新增 key 中英都在、占位符一致、风险文案说清「仅 P-1」----------
const I18N_START = '// ---------- T26 i18n';
const I18N_END = 'const fmtGB =';
const i18nFrom = src.indexOf(I18N_START);
const i18nTo = src.indexOf(I18N_END, i18nFrom);
if (i18nFrom < 0 || i18nTo <= i18nFrom) { console.error('I18N_EXTRACT_FAIL'); process.exit(1); }
const i18nChunk = src.slice(i18nFrom, i18nTo) + ';globalThis.__i18n = { I18N };';
const ictx = vm.createContext({ Math, String, Number, Array, Object, JSON, Date, RegExp });
vm.runInContext(i18nChunk, ictx);
const dict = ictx.__i18n.I18N;
const KEYS = [
  'fold.preempted', 'fold.emptyPreempted', 'preempt.colSnapshot', 'preempt.forceKill', 'preempt.recover',
  'preempt.timedOut', 'preempt.needsManual', 'preempt.forceKilled', 'preempt.requeueAt', 'preempt.processTree',
  'preempt.killConfirmTitle', 'preempt.killConfirmBody', 'preempt.killFinalTitle', 'preempt.killFinalBody',
  'preempt.killDone', 'preempt.killFailed', 'preempt.recoverFailed', 'preempt.recovered',
  'preempt.noProcessReport', 'preempt.notP1', 'preempt.graceNotExpired', 'preempt.noSnapshot',
  // T22 加固第二轮：guard 卡片 / 密码弹窗 / 错误码
  'settings.forceKillTitle', 'settings.forceKillRisk', 'settings.forceKillStatus', 'settings.forceKillDefaultOff',
  'settings.forceKillEnable', 'settings.forceKillChange', 'settings.forceKillDisable',
  'settings.forceKillPasswordNote', 'settings.forceKillCapNote',
  'forcekill.authTitle', 'forcekill.authBody', 'forcekill.setTitle', 'forcekill.setBody',
  'forcekill.enableTitle', 'forcekill.enableBody', 'forcekill.disableTitle', 'forcekill.disableBody',
  'forcekill.changeTitle', 'forcekill.changeBody', 'forcekill.hint', 'forcekill.confirmPassword',
  'forcekill.badPassword', 'forcekill.badToken', 'forcekill.locked', 'forcekill.lockedStatus',
  'forcekill.disabledHint', 'forcekill.enabled', 'forcekill.notEnabled', 'forcekill.passwordRequired',
  'forcekill.oldRequired', 'forcekill.newRequired', 'forcekill.tooShort', 'forcekill.working',
  'forcekill.enableDone', 'forcekill.disableDone', 'forcekill.passwordChanged', 'forcekill.capMissing',
];
eq('新增 key 在 zh/en 两份字典都有', KEYS.filter((k) => !(k in dict.zh) || !(k in dict.en)), []);
const ph = (s) => [...String(s).matchAll(/\{(\w+)\}/g)].map((m) => m[1]).sort().join(',');
eq('新增 key 中英占位符一致', KEYS.filter((k) => ph(dict.zh[k]) !== ph(dict.en[k])), []);
has('风险文案中文说清「仅 P-1」', /仅对人工钉住的 P-1 任务/);
has('风险文案英文说清 P-1 only', /Only available for manually pinned P-1 tasks/);
has('二次确认文案中文说不可撤销', /此操作不可撤销/);
has('二次确认文案英文说不可撤销', /This cannot be undone/);

// ---------- 9) 安全约定 ----------
// 强杀/恢复渲染出的动态文本必须 escHtml（title 名称、快照内容、进程树）。
has('强杀确认弹窗里的任务名来自 taskTitle（不裸拼）', /const name = taskTitle\(lease\.taskId\);/);
has('进程树/强杀结果渲染走 escHtml', /\$\{bits\.join\("<br>"\) \|\| escHtml\(t\("preempt\.noSnapshot"\)\)\}/);
has('动态渲染仍用 escHtml', /\$\{escHtml\(it\.title\)\}/);

// T22 加固第二轮：密码 / 令牌的安全约定（不许落持久存储、不许回显）
eq('强杀令牌不写 localStorage（只放本页内存，刷新即失效）', /localStorage[\s\S]{0,80}preemptToken/.test(src), false);
eq('密码不写 localStorage / sessionStorage', /(localStorage|sessionStorage)[\s\S]{0,90}password/i.test(src), false);
has('密码弹窗输入框 type=password（不回显）', /<input id="pwOne" type="password" autocomplete="current-password"/);
has('密码弹窗关闭/失败后清空输入', /if \(pwOld\) pwOld\.value = "";[\s\S]{0,140}if \(pwNew\) pwNew\.value = "";[\s\S]{0,140}if \(pwOne\) pwOne\.value = "";/);
has('强杀按钮点击前有 guard 启用闸门（未启用直接提示）', /if \(!fkGuard \|\| !fkGuard\.enabled\) \{ showToast\(t\("forcekill\.disabledHint"\)\); return; \}/);

console.log(`preempt.test.js: ${pass} passed, ${fail} failed`);
process.exit(fail ? 1 : 0);
