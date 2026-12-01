// T25 自动排期建议的回归测试（仿 ui.test.js：只读本树的成品 dist/index.html）。
//
// 两块：
//   1) 把页面里「T25 移动/排期纯函数」区块原样抽出来在 vm 里跑断言：
//      置信度 → i18n key、ISO 时间窗格式化、ICS 订阅地址拼接。
//   2) 源码文本断言：建议面板接线（只读调用 / 样本不足文案 / escHtml / 天数选择）、
//      i18n 双语言 key 成对、T25 脚本没有把令牌写进 localStorage。
// 跑法：node schedule.test.js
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
const has = (name, val) => eq(name, typeof val === 'boolean' ? val : val.test(src), true);

// ---------- 1) 抽出 T25 纯函数区块（成品源码里的同一份实现） ----------
const START = '// ---------- T25 移动/排期纯函数（开始）';
const END = '// ---------- T25 移动/排期纯函数（结束）';
const from = src.indexOf(START);
const to = src.indexOf(END, from);
if (from < 0 || to < 0 || to <= from) {
  console.error('EXTRACT_FAIL');
  process.exit(1);
}
const chunk = src.slice(from, to) +
  '\n;globalThis.__t25 = { schedConfidenceKey, schedISOFields, schedWindowText, icsSubscriptionURL };';
const ctx = vm.createContext({ String, RegExp, encodeURIComponent });
vm.runInContext(chunk, ctx);
const u = ctx.__t25;
if (!u) {
  console.error('NO_EXPORTS');
  process.exit(1);
}

// 1.1 置信度 → i18n key（未知值必须保守降级成「样本不足」）
eq('高置信度 key', u.schedConfidenceKey('high'), 'sched.high');
eq('中置信度 key', u.schedConfidenceKey('medium'), 'sched.medium');
eq('低置信度 key', u.schedConfidenceKey('low'), 'sched.low');
eq('样本不足 key', u.schedConfidenceKey('insufficient'), 'sched.insufficientLabel');
eq('未知置信度降级为样本不足', u.schedConfidenceKey('whatever'), 'sched.insufficientLabel');
eq('空置信度降级为样本不足', u.schedConfidenceKey(''), 'sched.insufficientLabel');
eq('null 置信度不炸', u.schedConfidenceKey(null), 'sched.insufficientLabel');
eq('大写置信度也认', u.schedConfidenceKey('HIGH'), 'sched.high');

// 1.2 ISO 字段解析（只做字符串切片，不做时区换算）
eq('解析 RFC3339', u.schedISOFields('2026-12-07T09:00:00+08:00'), { date: '2026-12-07', hhmm: '09:00' });
eq('解析空格分隔', u.schedISOFields('2026-12-07 09:00:00'), { date: '2026-12-07', hhmm: '09:00' });
eq('解析只有日期时间（无秒）', u.schedISOFields('2026-12-07T09:00'), { date: '2026-12-07', hhmm: '09:00' });
eq('非法串返回 null', u.schedISOFields('明天早上'), null);
eq('空串返回 null', u.schedISOFields(''), null);
eq('null 返回 null', u.schedISOFields(null), null);

// 1.3 时间窗文案：同日用短横线，跨天补结束日期；格式化函数由调用方注入
const fmtDate = (d) => d;
const fmtTime = (t) => t;
eq('同日时间窗', u.schedWindowText({ start: '2026-12-07T09:00:00+08:00', end: '2026-12-07T10:12:00+08:00' }, fmtDate, fmtTime), '2026-12-07 09:00–10:12');
eq('跨天时间窗', u.schedWindowText({ start: '2026-12-07T23:00:00+08:00', end: '2026-12-08T01:00:00+08:00' }, fmtDate, fmtTime), '2026-12-07 23:00 – 2026-12-08 01:00');
eq('缺 end 返回空串', u.schedWindowText({ start: '2026-12-07T09:00:00+08:00' }, fmtDate, fmtTime), '');
eq('空 window 返回空串', u.schedWindowText(null, fmtDate, fmtTime), '');
// 运行时注入的是真 formatter：这里确认参数顺序确实是 (日期, 时间)
const sawDates = [];
const sawTimes = [];
u.schedWindowText({ start: '2026-12-07T09:00:00+08:00', end: '2026-12-07T10:00:00+08:00' },
  (d) => { sawDates.push(d); return 'D'; },
  (t) => { sawTimes.push(t); return 'T'; });
eq('formatter 收到日期', sawDates[0], '2026-12-07');
eq('formatter 收到起止时间', sawTimes, ['09:00', '10:00']);

// 1.4 ICS 订阅地址拼接（令牌 URL 编码；去尾部斜杠；缺参数返回空串）
eq('基本拼接', u.icsSubscriptionURL('http://192.168.1.20:8787', 'abc123'), 'http://192.168.1.20:8787/api/ics?token=abc123');
eq('去尾部斜杠', u.icsSubscriptionURL('http://192.168.1.20:8787/', 'abc'), 'http://192.168.1.20:8787/api/ics?token=abc');
eq('去多个尾部斜杠', u.icsSubscriptionURL('https://arbiter.lan///', 'abc'), 'https://arbiter.lan/api/ics?token=abc');
eq('令牌做 URL 编码', u.icsSubscriptionURL('http://h:1', 'a b&c'), 'http://h:1/api/ics?token=a%20b%26c');
eq('缺 base 返回空串', u.icsSubscriptionURL('', 'tok'), '');
eq('缺 token 返回空串', u.icsSubscriptionURL('http://h:1', ''), '');
eq('null 参数不炸', u.icsSubscriptionURL(null, null), '');
eq('两端空格被 trim', u.icsSubscriptionURL('  http://h:1  ', '  tok  '), 'http://h:1/api/ics?token=tok');

// ---------- 2) 源码接线 ----------
// 只读：调用的 binding 是 GetScheduleSuggestions，且传 days/hourFrom/hourTo
has('调用 GetScheduleSuggestions 绑定', /app\.GetScheduleSuggestions\(String\(days\), hours\.from, hours\.to\)/);
has('天数选择传给服务端', /const days = \$\("schedDays"\) \? \$\("schedDays"\)\.value : "7"/);
has('工作时段取设置抽屉的显示时段', /function schedHours\(\)[\s\S]{0,400}\$\("setHourFrom"\)[\s\S]{0,200}\$\("setHourTo"\)/);
has('建议项文本经 escHtml 转义', /sched-title">' \+ escHtml\(/);
has('渲染样本不足/无空闲窗两种无窗原因', /sched\.insufficient/.test(src) && /sched\.noFreeWindow/.test(src));
has('置信度徽标按置信度分支', /sched-badge ' \+ badgeClass/);
has('renderSchedule 负责列表与空态', /function renderSchedule\(data\)/);
has('只在最后请求生效（防止旧响应覆盖）', /if \(seq !== schedSeq\) return;/);
has('刷新按钮只读（不提交任何设置）', /id="schedRefresh"/);
has('建议面板默认展开', /id="foldSuggest" data-fold="suggest" open/);
has('ICS 地址只读输入框', /id="icsUrl" type="text" readonly/);
has('复制后有成功/降级两种提示', /ics\.copied/.test(src) && /ics\.copyFailed/.test(src));
has('语言切换后重画建议/订阅', /onLangChange\(\(\) => \{[\s\S]{0,120}loadSchedule\(\);[\s\S]{0,120}loadICSInfo\(\);/);

// ---------- 3) i18n：T25 新增 key 中英成对 ----------
const KEYS = [
  'pwa.install', 'pwa.installTitle', 'pwa.installed', 'pwa.installHint', 'pwa.installUnavailable',
  'pwa.offlineTitle', 'pwa.offlineHint', 'pwa.offlineReady', 'pwa.swFailed',
  'sched.title', 'sched.titleCount', 'sched.hint', 'sched.refresh', 'sched.refreshTitle',
  'sched.daysAria', 'sched.days3', 'sched.days7', 'sched.days14', 'sched.loading', 'sched.empty',
  'sched.error', 'sched.noBridge', 'sched.insufficient', 'sched.noFreeWindow',
  'sched.high', 'sched.medium', 'sched.low', 'sched.insufficientLabel',
  'sched.samples', 'sched.estimate', 'sched.median', 'sched.max', 'sched.window',
  'sched.summary', 'sched.sourceRegistry', 'sched.sourceQueue', 'sched.updated',
  'ics.title', 'ics.hint', 'ics.urlLabel', 'ics.copy', 'ics.copied', 'ics.copyFailed',
  'ics.rangeHint', 'ics.notEnabled', 'ics.localMode', 'ics.tokenMissing', 'ics.bridgeError',
];
const missing = KEYS.filter((k) => (src.match(new RegExp('"' + k.replace(/\./g, '\\.') + '":', 'g')) || []).length !== 2);
eq('T25 i18n key 中英各一份', missing, []);

// 占位符一致（同一 key 的 zh/en 模板参数集合必须相同，否则切语言丢参数）
function placeholders(key) {
  const re = new RegExp('"' + key.replace(/\./g, '\\.') + '": "([^"]*)"', 'g');
  const found = [];
  let m;
  while ((m = re.exec(src)) !== null) found.push(m[1]);
  const ph = (s) => [...String(s).matchAll(/\{(\w+)\}/g)].map((x) => x[1]).sort().join(',');
  return found.length === 2 && ph(found[0]) === ph(found[1]);
}
eq('T25 带参数 key 中英占位符一致', KEYS.filter((k) => !placeholders(k)), []);

// ---------- 4) 安全：令牌不落盘 ----------
const t25Start = src.indexOf('// ---------- T25：移动与外部生态');
const t25End = src.indexOf('// ---------- 6) 语言切换后重画动态区块', t25Start);
const t25Script = src.slice(t25Start, t25End);
eq('T25 脚本不写 localStorage（注释提到不算）', /localStorage\s*\.\s*(setItem|removeItem|clear)/.test(t25Script), false);
eq('订阅地址只写进输入框 value（不拼 DOM 持久属性）', /input\.value = url/.test(t25Script), true);

console.log(`schedule.test.js: ${pass} passed, ${fail} failed`);
if (fail) process.exit(1);
console.log('RESULT=OK');
