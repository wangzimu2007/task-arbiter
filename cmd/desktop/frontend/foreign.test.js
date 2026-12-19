// 外部占用检测 UI 的源码断言（仿 calmath.test.js：直接读成品 dist/index.html，不是副本）。
//
// 只做静态断言：这条 UI 依赖 wails 注入的 window.go 与真实 DOM，跑不了纯函数，
// 所以钉住「section 存在 + 位置在历史之前 + 动态文本过 escHtml + 三个 App 调用 +
// 忽略下拉两个选项 + 10 秒刷新 + 没有任何结束进程的代码路径」。
const fs = require('fs');
const path = require('path');

// 按脚本自身位置找 index.html：worktree 分支里必须测本树的源码（2026-12-01 T4 教训）。
const file = path.join(__dirname, 'dist', 'index.html');
const src = fs.readFileSync(file, 'utf8');

// 抽「外部占用检测」那段脚本，后面几条断言只看这段，避免命中别的区块。
const START = '// ---------- 外部占用检测';
const from = src.indexOf(START);
const to = src.indexOf('</script>', from);
if (from < 0 || to < 0) {
  console.error('EXTRACT_FAIL');
  process.exit(1);
}
const chunk = src.slice(from, to);

let pass = 0, fail = 0;
function eq(name, got, want) {
  const ok = JSON.stringify(got) === JSON.stringify(want);
  if (ok) { pass++; } else { fail++; console.log(`FAIL ${name}: got=${JSON.stringify(got)} want=${JSON.stringify(want)}`); }
}
const has = (name, re) => eq(name, re.test(src), true);
const hasIn = (name, text) => eq(name, src.includes(text), true);
const hasChunk = (name, re) => eq(name, re.test(chunk), true);
const hasNotChunk = (name, re) => eq(name, re.test(chunk), false);

// 1) 区块存在，且在「历史（实测耗时）」之前（用 h2 定位，样式表里的同名注释不算）
hasIn('section id 存在', 'id="foreignSection"');
eq('section 在历史之前', src.indexOf('id="foreignSection"') < src.indexOf('data-i18n="history.title"'), true);
hasIn('表格 tbody id', 'id="foreignRows"');
hasIn('状态标语节点 id', 'id="foreignStatus"');
hasIn('刷新按钮 id', 'id="foreignRefresh"');

// 2) 表格列：进程 / 类别 / 已运行 / 内存 / 前台 / 状态 / 操作
const COL_KEYS = [['进程', 'foreign.colProcess'], ['类别', 'foreign.colCategory'], ['已运行', 'foreign.colUptime'], ['内存', 'foreign.colMemory'], ['前台', 'foreign.colForeground'], ['状态', 'table.status'], ['操作', 'table.actions']];
COL_KEYS.forEach((pair) => {
  hasIn('表头列:' + pair[0], '<th data-i18n="' + pair[1] + '" >' + pair[0] + '</th>');
});

// 3) 三个 App 调用都出现
hasChunk('调用 GetForeignProcesses', /App\(\)\.GetForeignProcesses\(\)/);
hasChunk('调用 RegisterForeignProcess', /App\(\)\.RegisterForeignProcess\(/);
hasChunk('调用 IgnoreForeignProcess', /App\(\)\.IgnoreForeignProcess\(/);

// 4) 忽略下拉两个选项（仅本次 / 永久）
hasIn('忽略下拉 id', 'id="foreignIgnoreMode"');
hasIn('忽略选项:仅本次', '>忽略：仅本次<');
hasIn('忽略选项:永久', '>忽略：永久<');
hasChunk('忽略按下拉值决定 permanent', /foreignIgnoreMode[\s\S]{0,200}=== "permanent"/);

// 5) 10 秒自动刷新 + 页面可见才刷
hasChunk('10 秒刷新常量', /const FOREIGN_REFRESH_MS = 10000;/);
hasChunk('刷新前检查页面可见', /document\.visibilityState !== "visible"/);
hasChunk('切回前台立即刷新', /visibilitychange/);

// 6) 动态文本全部经过 escHtml（进程名/镜像/类别/状态/运行时长/内存）
hasChunk('esc(p.name)', /esc\(p\.name\)/);
hasChunk('esc(p.image)', /esc\(p\.image\)/);
hasChunk('esc(roleLabel(...))', /esc\(roleLabel\(p\)\)/);
hasChunk('roleLabel 回退旧 category', /categoryLabel\(p\.category\)/);
hasIn('角色标签 automation', '"foreign.roleAutomation"');
hasIn('未评估标签', '"foreign.notEvaluated"');
has('严格 notifyEligible 前置', /p\.notifyEligible === true/);
has('通知前校验 role/confidence/match', /p\.role === "automation" && p\.confidence === "high" && p\.match === "name"/);
hasChunk('esc(st.text)', /esc\(st\.text\)/);
hasChunk('esc(fmtRun(...))', /esc\(fmtRun\(p\.runningMin\)\)/);
hasChunk('esc(fmtMem(...))', /esc\(fmtMem\(p\.workingSetMB\)\)/);
hasChunk('登记按钮 pid 过 esc', /data-freg="' \+ esc\(String\(p\.pid\)\)/);
hasIn('所有动态文本走 escHtml 的约定注释', '动态文本插进 innerHTML 前一律过 escHtml');

// 7) 设置卡两个复选框
hasIn('设置项:启用外部占用检测', 'id="setForeignScan"');
hasIn('设置项:启用外部占用检测文案', '启用外部占用检测');
hasIn('设置项:同时显示高占用未知进程', 'id="setForeignUnknown"');
hasIn('设置项:高占用未知进程文案', '同时显示高占用未知进程');
hasChunk('复选框变化即保存', /addEventListener\("change", saveForeignSettings\)/);
hasChunk('保存时带两个字段', /foreignScanEnabled: !!\(\$?\("setForeignScan"\)/);

// 7b) F1-S1：首次静默只由真实、已启用、成功扫描快照（含空数组/服务端 scanEnabled）触发；重绘/关闭/失败/异常对象/非数组不 seed。
has('重绘不通知', /notify: false/);
has('真实扫描标记来源与启用状态', /scan: true, notify: foreignScanEnabled && sameSettings, enabled: foreignScanEnabled && sameSettings/);
eq('不按 items.length 拦截首次 seed（真实启用空快照是有效首快照）', /if \(!items\.length\) return;/.test(src), false);
has('快照门禁共用 helper', /foreignSnapshotIsEligible\(data, meta\)/);
has('快照门禁要求 scanEnabled 与数组 items', /data\.scanEnabled === true/);
has('快照门禁要求 scan+enabled', /meta\.scan === true && meta\.enabled === true/);
has('快照门禁拒绝 error 对象', /!data\.error && Array\.isArray\(data\.items\)/);
has('同代设置检查', /gen === foreignSettingsGen/);
has('三排除标志严格 false', /p\.registered === false && p\.protected === false && p\.ignored === false/);
has('名称必须是非空字符串', /typeof p\.name === "string" && p\.name\.trim\(\) !== ""/);
has('面板与通知共用资格检查', /foreignNotifyEligible\(p\)/);

// 8) 安全红线：这一段里没有任何结束/清理进程的调用（只匹配代码路径，不匹配说明文字）
hasNotChunk('没有 kill 类调用', /\.kill\(|process\.kill|taskkill|TerminateProcess|pkill/i);
hasNotChunk('没有 Stop-Process 调用', /Stop-Process/i);

// 9) 无外部资源（不引入 CDN/外链脚本样式）
eq('无外链 script（允许本地相对脚本 qrcode-generator.js）', /<script[^>]+src=["']?(https?:)?\/\//.test(src), false);
eq('无外链 stylesheet', /<link[^>]+href=["']?https?:/.test(src), false);

console.log(`PASS=${pass} FAIL=${fail}`);
console.log(fail === 0 ? 'RESULT=OK' : 'RESULT=FAILED');
process.exit(fail === 0 ? 0 : 1);
