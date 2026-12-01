// 临时：把 dist/index.html 里课表周视图的常量与纯函数「原样抽出来」跑断言。
// 目的：验证指针位移 -> 分钟数 -> 5 分钟吸附 -> 边界夹取 这段换算（成品源码，不是副本）。
const fs = require('fs');
const vm = require('vm');
const path = require('path');

// 按脚本自身位置找 index.html：worktree 分支里必须测本树的源码，
// 否则改完 index.html 跑测试仍然在读主工作树，等于没测（2026-12-01 T4 发现）。
const file = path.join(__dirname, 'dist', 'index.html');
const src = fs.readFileSync(file, 'utf8');

// T26：被抽的区块里 validation 文案走 t()，所以先抽 i18n 区块一起跑（成品里的同一份实现）
const i18nFrom = src.indexOf('// ---------- T26 i18n');
const i18nTo = src.indexOf('const fmtGB =');
if (i18nFrom < 0 || i18nTo <= i18nFrom) { console.error('I18N_EXTRACT_FAIL'); process.exit(1); }
const i18nChunk = src.slice(i18nFrom, i18nTo);

const from = src.indexOf('const DAYS');
const to = src.indexOf('// ---------- 骨架');
if (from < 0 || to < 0) { console.error('EXTRACT_FAIL'); process.exit(1); }
let chunk = src.slice(from, to);

// 去掉依赖 DOM 的变量声明（保留纯算术部分）
chunk = chunk.replace(/let state = null;/, '')
             .replace(/let editing = null;/, '')
             .replace(/let isNew = false;/, '')
             .replace(/let drag = null;/, '');

// 沙箱需要 script 1 提供的全局转义函数（script 2 里 `const esc = escHtml` 在加载期就会求值）。
// 这里给个透传占位：本测试不验证转义，只要让引用成立。
const ctx = vm.createContext({ Math, String, Array, Object, Number, escHtml: (s) => String(s == null ? "" : s) });
vm.runInContext(i18nChunk + '\n' + chunk + '\n;globalThis.__cal = { DAYS, H0, H1, PXH, SNAP, LAST, toMin, toHHMM, snapTo, clamp, BASE, HEX, baseFor, mixWhite, styleFor, swapDay, nextDayMove, weeksError, textToWeeks };', ctx);
const c = ctx.__cal;
if (!c) { console.error('NO_EXPORTS'); process.exit(1); }

let pass = 0, fail = 0;
function eq(name, got, want) {
  const ok = JSON.stringify(got) === JSON.stringify(want);
  if (ok) { pass++; } else { fail++; console.log(`FAIL ${name}: got=${JSON.stringify(got)} want=${JSON.stringify(want)}`); }
}

// 1) 常量
eq('H0', c.H0, 7);
eq('H1', c.H1, 24);
eq('PXH', c.PXH, 46);
eq('SNAP', c.SNAP, 5);
eq('LAST(23:55)', c.LAST, 1435);

// 2) 时间 <-> 分钟
eq('toMin 08:00', c.toMin('08:00'), 480);
eq('toMin 10:25', c.toMin('10:25'), 625);
eq('toHHMM 585', c.toHHMM(585), '09:45');
eq('toHHMM 1435', c.toHHMM(1435), '23:55');

// 3) 吸附到 5 分钟
eq('snapTo 477', c.snapTo(477), 475);
eq('snapTo 478', c.snapTo(478), 480);
eq('snapTo 0', c.snapTo(0), 0);

// 4) 夹取
eq('clamp below', c.clamp(400, 420, 1000), 420);
eq('clamp above', c.clamp(1200, 420, 1000), 1000);

// 5) 往下拖一小时：46px = 60min，时长保持（08:00-10:25, 145min）
const orig = { start: c.toMin('08:00'), end: c.toMin('10:25') };
const dur = orig.end - orig.start;
eq('duration', dur, 145);
function moveDrag(dyPx) {
  const dMin = c.snapTo(dyPx / c.PXH * 60);
  const s = c.clamp(orig.start + dMin, c.H0 * 60, c.LAST - dur);
  return { start: c.toHHMM(s), end: c.toHHMM(s + dur) };
}
eq('drag +46px (1h)', moveDrag(46), { start: '09:00', end: '11:25' });
eq('drag +23px (30m)', moveDrag(23), { start: '08:30', end: '10:55' });
eq('drag -100px (clamp top 07:00)', moveDrag(-1000), { start: '07:00', end: '09:25' });
eq('drag +9999px (clamp 23:55 end)', moveDrag(99999), { start: '21:30', end: '23:55' });

// 6) 拉下边：只改 end，最小 +5 分钟，最大 23:55
function resizeBot(dyPx) {
  const dMin = c.snapTo(dyPx / c.PXH * 60);
  return c.toHHMM(c.clamp(orig.end + dMin, orig.start + c.SNAP, c.LAST));
}
eq('resize bot +30m', resizeBot(23), '10:55');
eq('resize bot -huge (min +5m)', resizeBot(-99999), '08:05');
eq('resize bot +huge (23:55)', resizeBot(99999), '23:55');

// 7) 拉上边：只改 start，最大 end-5
function resizeTop(dyPx) {
  const dMin = c.snapTo(dyPx / c.PXH * 60);
  return c.toHHMM(c.clamp(orig.start + dMin, c.H0 * 60, orig.end - c.SNAP));
}
eq('resize top +30m', resizeTop(23), '08:30');
eq('resize top +huge (max end-5)', resizeTop(99999), '10:20');
eq('resize top -huge (07:00)', resizeTop(-99999), '07:00');

// 9) 横向换天（reviewer 抓到的 FAIL：跨两列不能把始发天复活）
eq('swapDay single hop', c.swapDay([1], 1, 3), [3]);
eq('swapDay across two cols', c.swapDay(c.swapDay([1], 1, 2), 2, 3), [3]);
eq('swapDay multi-day hop1', c.swapDay([1, 3, 5], 1, 2), [2, 3, 5]);
eq('swapDay multi-day hop2', c.swapDay(c.swapDay([1, 3, 5], 1, 2), 2, 4), [3, 4, 5]);
eq('swapDay dedupes', c.swapDay([2, 2], 2, 3), [3]);
eq('swapDay keeps target when already present', c.swapDay([1, 3], 1, 3), [3]);

// 9b) 换天的"下一步"必须基于当前 days（reviewer #2 的 NIT：只测 swapDay 抓不到调用点被改回初始 days）
function hop(days, day, hit) { return c.nextDayMove({ days, day }, hit); }
eq('nextDayMove single hop', hop([1], 1, 2), { days: [2], day: 2 });
eq('nextDayMove two hops', hop(hop([1], 1, 2).days, 2, 3), { days: [3], day: 3 });
eq('nextDayMove multi-day hop1', hop([1, 3, 5], 1, 2), { days: [2, 3, 5], day: 2 });
eq('nextDayMove multi-day hop2', hop(hop([1, 3, 5], 1, 2).days, 2, 4), { days: [3, 4, 5], day: 4 });
eq('nextDayMove same day keeps all', hop([2, 4], 2, 2), { days: [2, 4], day: 2 });

// 10) 周次输入校验（后端不校验 weeks，必须前端挡）
eq('weeks ok empty', c.weeksError(''), '');
eq('weeks ok 单周', c.weeksError('单周'), '');
eq('weeks ok 双周', c.weeksError('双周'), '');
eq('weeks ok range', c.weeksError('1-16'), '');
eq('weeks ok list', c.weeksError('1,3,5'), '');
// reviewer #2：收紧后别把带空格的旧合法写法拒掉
eq('weeks ok spaced list', c.weeksError('1, 3, 5'), '');
eq('weeks ok spaced range', c.weeksError(' 1 - 16 '), '');
eq('weeks ok mixed spaced', c.weeksError('1-16, 20'), '');
eq('weeks reject spaced reversed', c.weeksError(' 16 - 1 ') !== '', true);
eq('weeks reject reversed', c.weeksError('16-1') !== '', true);
eq('weeks reject zero', c.weeksError('0') !== '', true);
eq('weeks reject suffix', c.weeksError('1-16周') !== '', true);
eq('weeks reject huge', c.weeksError('99') !== '', true);
eq('BASE has 16 colors', c.BASE.length, 16);
eq('BASE all valid hex', c.BASE.every((x) => c.HEX.test(x)), true);
eq('BASE unique', new Set(c.BASE.map((x) => x.toLowerCase())).size, 16);
eq('baseFor stable', c.baseFor('高等代数'), c.baseFor('高等代数'));
eq('baseFor from BASE', c.BASE.includes(c.baseFor('数学分析（Ⅰ）')), true);
eq('mixWhite all white', c.mixWhite('#000000', 1), '#ffffff');
eq('mixWhite keep', c.mixWhite('#000000', 0), '#000000');
eq('styleFor custom bar', c.styleFor({ title: 'x', color: '#123456' }).bar, '#123456');
eq('styleFor custom lightened bg', c.styleFor({ title: 'x', color: '#000000' }).bg, '#dbdbdb');
eq('styleFor auto ignores bad color', c.styleFor({ title: '高等代数', color: 'red' }).bar, c.baseFor('高等代数'));
eq('styleFor auto bar in BASE', c.BASE.includes(c.styleFor({ title: '体育（Ⅰ）' }).bar), true);

// 12) 调用点守卫（reviewer #2 的 NIT：纯函数测试抓不到"调用点被改回初始 days"）
// 这是源码文本断言，故意做得笨：谁能把换天调用改成用初始 days，这里就红。
eq('call site passes live drag', /nextDayMove\(\s*drag\s*,/.test(src), true);
eq('no stale orig.days.filter left', /orig\.days\.filter/.test(src), false);
eq('no stale orig.days in day swap', /nextDayMove\(\s*\{[^}]*orig\.days/.test(src), false);

// 13) 指针丢失兜底（docs/DESKTOP.md §9.10）：
// §9.8 的教训是「无条件挂 blur 会把正常拖拽杀掉」，所以这里必须钉住三条：
//   a) blur 只有在 drag 非空时才处理；
//   b) blur 不能立即 abort —— 本壳每 5 秒自己拉 nvidia-smi/tasklist 会短暂抢焦点约 0.5s，
//      必须延迟并确认 document.hasFocus() 仍为 false 才收尾；
//   c) pointerup 被吞时（按钮已松还收到 pointermove）也要及时收尾。
eq('blur listener exists', /addEventListener\("blur"/.test(src), true);
eq('blur fallback guarded by live drag', /addEventListener\("blur",[\s\S]{0,400}if \(!drag\) return;/.test(src), true);
eq('blur fallback rechecks focus', /document\.hasFocus\(\)/.test(src), true);
eq('blur fallback delayed (not immediate)', /setTimeout\([\s\S]{0,400}abortDrag\(\)/.test(src), true);
eq('pointermove aborts when button released', /e\.buttons\s*===\s*0/.test(src), true);

console.log(`PASS=${pass} FAIL=${fail}`);
console.log(fail === 0 ? 'RESULT=OK' : 'RESULT=FAILED');
process.exit(fail === 0 ? 0 : 1);
