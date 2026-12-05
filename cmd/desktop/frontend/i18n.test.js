// T26 全局语言（i18n）回归测试 —— 仿 ui.test.js / theme.test.js：只读本树的成品 dist/index.html。
//
// 四块：
//   1) 字典完整性：zh / en key 集合完全一致、无空值、占位符一致、关键区域 key 齐全；
//   2) 纯函数：resolveLang（跟随系统的解析规则）/ formatDate、formatTime（按语言格式化）；
//   3) 翻译函数：t()（当前语言、参数替换、缺 key 兜底）、errText（错误码 → 本地化短句，detail 原样透传）；
//   4) 源码断言：静态文案都带 data-i18n（动态计数除外）、动态文案走 t()（关键渲染函数无裸中文）、
//      escHtml 仍在用、语言切换会写 SaveUIPrefs 并同步 <html lang>。
// 跑法：node i18n.test.js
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

// ---------- 1) 抽 i18n 区块（成品源码里的同一份实现）----------
const I18N_START = '// ---------- T26 i18n';
const I18N_END = 'const fmtGB =';
const from = src.indexOf(I18N_START);
const to = src.indexOf(I18N_END, from);
if (from < 0 || to <= from) { console.error('EXTRACT_FAIL'); process.exit(1); }
const chunk = src.slice(from, to) + `
;globalThis.__i18n = { I18N, I18N_LANG_IDS, I18N_ERR_CODE_KEYS, resolveLang, normalizeLangPref,
  t, tr, hasI18n, errText, formatDate, formatTime, formatWeekday, applyLang, onLangChange,
  setLangPref, applyLangPref, i18nParseDay };
;globalThis.__setLang = (l) => { LANG = l; };`;
const ctx = vm.createContext({ Math, String, Number, Array, Object, JSON, Date, RegExp, Intl });
vm.runInContext(chunk, ctx);
const u = ctx.__i18n;
if (!u) { console.error('NO_EXPORTS'); process.exit(1); }

// ---------- 2) 字典完整性 ----------
const zhKeys = Object.keys(u.I18N.zh).sort();
const enKeys = Object.keys(u.I18N.en).sort();
eq('zh / en key 集合完全一致', enKeys, zhKeys);
eq('字典条目数（zh）与 en 相同且 ≥ 600', zhKeys.length >= 600 && zhKeys.length === enKeys.length, true);
eq('没有空 key', zhKeys.every((k) => k.length > 0), true);
eq('zh 值全部非空', zhKeys.every((k) => typeof u.I18N.zh[k] === 'string' && u.I18N.zh[k].trim().length > 0), true);
eq('en 值全部非空', enKeys.every((k) => typeof u.I18N.en[k] === 'string' && u.I18N.en[k].trim().length > 0), true);
// zh 侧允许不含汉字的只有：标点/分隔符/占位模板，以及专有名词（GitHub / English / 域名）
const ZH_NO_CJK = ['bulk.deleteConfirmFull', 'cat.bettergi', 'devices.detail.mac', 'devices.detail.vpn', 'editor.deleteNoteSuffix', 'fold.titleCount', 'metrics.gpuName', 'metrics.groupGpu', 'metrics.unitC', 'metrics.unitGB', 'metrics.unitKbps', 'metrics.unitMHz', 'metrics.unitMbps', 'metrics.unitW', 'misc.none', 'notifyCh.healthLatency', 'preset.join', 'preset.period', 'settings.diagErrorLine', 'settings.ghOwner', 'settings.ghRepo', 'settings.languageEn', 'settings.manifestPlaceholder', 'settings.notifyWechatPlaceholder', 'settings.updateGitHub', 'stats.cpuSep', 'tok.amount', 'week.1-8', 'week.9-16', 'week.join', 'week.quote'];
eq('zh 值里不含汉字的是已知的标点/专有名词', zhKeys.filter((k) => !/[\u4e00-\u9fff]/.test(u.I18N.zh[k])), ZH_NO_CJK);
// en 里允许保留中文的只有「语言选项」本身（中文 / English 两个选项要显示各自文字）
const enCJK = enKeys.filter((k) => /[\u4e00-\u9fff]/.test(u.I18N.en[k]));
eq('en 里只有语言选项保留中文', enCJK, ['settings.languageZh']);
// 占位符 {name}：两种语言必须一致，否则切语言后参数会丢
const ph = (s) => [...String(s).matchAll(/\{(\w+)\}/g)].map((m) => m[1]).sort().join(',');
eq('zh / en 占位符集合完全一致', zhKeys.filter((k) => ph(u.I18N.zh[k]) !== ph(u.I18N.en[k])), []);
// 关键区域 key（工具栏 / 状态 / 设置 / 日历 / 议程 / 弹层 / 向导 / 风险表 / 错误码）
const CRITICAL_KEYS = [
  // 工具栏 / 连接状态 / 徽标
  'app.docTitle', 'app.brand', 'toolbar.modeTitle', 'toolbar.settingsTitle', 'mode.connecting', 'mode.readFailed',
  'badge.available', 'badge.reserved', 'footer.updated',
  // 状态卡 / 小栏目 / 表头
  'stats.vram', 'stats.ram', 'stats.cpu', 'stats.span', 'stats.week', 'stats.away', 'stats.reserved', 'stats.free',
  'fold.leases', 'fold.pending', 'fold.away', 'fold.titleCount', 'table.task', 'table.status', 'table.actions',
  // 设置抽屉（7 组 + 语言入口 + 更新/安全）
  'settings.title', 'settings.closeTitle', 'settings.navGeneral', 'settings.navCalendar', 'settings.navResource',
  'settings.navAccess', 'settings.navNotify', 'settings.navData', 'settings.navAbout',
  'settings.language', 'settings.languageAuto', 'settings.languageZh', 'settings.languageEn', 'settings.languageHint',
  'settings.theme', 'settings.background', 'settings.strict', 'settings.token', 'settings.update',
  'settings.presetTitle', 'settings.presetNote', 'settings.riskTitle',
  // 日历 / 议程
  'cal.week', 'cal.day', 'cal.agenda', 'cal.today', 'cal.prev', 'cal.next', 'cal.weekLabel',
  'cal.searchPlaceholder', 'cal.exportIcs', 'cal.select', 'cal.new', 'cal.dragHint', 'cal.agendaEmpty',
  'bulk.selected', 'bulk.delete', 'bulk.weeks', 'bulk.move', 'cal.menuEdit', 'cal.menuAddWeek', 'cal.menuSubWeek',
  // 保留段弹层
  'resv.popEditTitle', 'resv.popNewTitle', 'resv.name', 'resv.start', 'resv.end', 'resv.save', 'resv.cancel',
  'resv.delete', 'resv.deleteConfirmTitle', 'resv.deleteConfirmBody', 'resv.emptyRow',
  // 首次向导
  'onb.title', 'onb.lead', 'onb.step1', 'onb.step2', 'onb.step3', 'onb.step4', 'onb.step5',
  'onb.tip1', 'onb.later', 'onb.saveStart',
  // 安全预设 + 风险表（T19）
  'preset.local-readonly.label', 'preset.local-readonly.desc', 'preset.local-readonly.risk',
  'preset.offline.label', 'preset.offline.desc', 'preset.offline.risk',
  'preset.custom.label', 'preset.custom.desc',
  'preset.riskReadonlyKey', 'preset.riskReadonlyText', 'preset.riskStrictKey', 'preset.riskStrictText',
  'preset.riskLanKey', 'preset.riskLanText',
  // 历史 / 外部占用 / 错误码
  'history.title', 'history.byTask', 'history.recent', 'foreign.title', 'foreign.hint', 'foreign.register', 'foreign.ignore',
  'err.readOnly', 'err.unauthorized', 'err.badHost', 'err.confirmRequired', 'common.ok', 'common.save', 'common.cancel'
];
eq('关键区域 key 全部存在（zh+en）', CRITICAL_KEYS.filter((k) => !u.I18N.zh[k] || !u.I18N.en[k]), []);
// 抽样：英文与中文确实不同（不是漏翻复制）
const SAMPLES = ['app.docTitle', 'badge.reserved', 'settings.title', 'cal.today', 'resv.save', 'onb.saveStart', 'foreign.register', 'common.cancel'];
eq('抽样 key 中英不同', SAMPLES.filter((k) => u.I18N.zh[k] === u.I18N.en[k]), []);
eq('抽样英文不含中文', SAMPLES.filter((k) => /[\u4e00-\u9fff]/.test(u.I18N.en[k])), []);

// ---------- 3) resolveLang（纯函数）----------
eq('auto + zh-CN → zh', u.resolveLang('auto', 'zh-CN'), 'zh');
eq('auto + zh-TW → zh', u.resolveLang('auto', 'zh-TW'), 'zh');
eq('auto + en-US → en', u.resolveLang('auto', 'en-US'), 'en');
eq('auto + ja-JP → en', u.resolveLang('auto', 'ja-JP'), 'en');
eq('auto + 空串 → zh（兜底）', u.resolveLang('auto', ''), 'zh');
eq('auto + null → zh（兜底）', u.resolveLang('auto', null), 'zh');
eq('auto + undefined → zh（兜底）', u.resolveLang('auto', undefined), 'zh');
eq('显式 zh 优先于系统 en', u.resolveLang('zh', 'en-US'), 'zh');
eq('显式 en 优先于系统 zh', u.resolveLang('en', 'zh-CN'), 'en');
eq('非法偏好按 auto 处理（zh 系统）', u.resolveLang('bogus', 'zh-Hans'), 'zh');
eq('非法偏好按 auto 处理（en 系统）', u.resolveLang('bogus', 'en-GB'), 'en');
eq('偏好大小写不敏感', u.resolveLang('EN', 'zh-CN'), 'en');
eq('空偏好按 auto（zh 系统）', u.resolveLang('', 'zh-CN'), 'zh');
eq('normalizeLangPref 合法值保留', [u.normalizeLangPref('auto'), u.normalizeLangPref('zh'), u.normalizeLangPref('en')], ['auto', 'zh', 'en']);
eq('normalizeLangPref 非法/空 → auto', [u.normalizeLangPref(''), u.normalizeLangPref(null), u.normalizeLangPref('bogus')], ['auto', 'auto', 'auto']);
eq('I18N_LANG_IDS 三档', u.I18N_LANG_IDS, ['auto', 'zh', 'en']);

// ---------- 4) 日期 / 时间按语言格式化（纯函数）----------
// 2026-12-01 是周二（与 ui.test.js 的 dayLabel 断言同一日期）
eq('formatDate zh 中文格式（与 dayLabel 同规则）', u.formatDate('2026-12-01', 'zh'), '12月1日 周二');
const enDate = u.formatDate('2026-12-01', 'en');
eq('formatDate en 用英文 → 含 Dec / Tue 且无中文', /Dec/.test(enDate) && /Tue/.test(enDate) && !/[\u4e00-\u9fff]/.test(enDate), true);
eq('formatDate 两种语言结果不同', enDate !== u.formatDate('2026-12-01', 'zh'), true);
eq('formatDate 空输入 → 空串', u.formatDate('', 'zh'), '');
eq('formatDate 非法输入 → 空串', u.formatDate('不是日期', 'zh'), '');
eq('formatDate 接受 Date 对象', u.formatDate(new Date(2026, 11, 1), 'zh'), '12月1日 周二');
eq('formatTime zh 24 小时制', u.formatTime('21:45', 'zh'), '21:45');
eq('formatTime en 12 小时制 PM', u.formatTime('21:45', 'en'), '9:45 PM');
eq('formatTime en 12 小时制 AM', u.formatTime('09:05', 'en'), '9:05 AM');
eq('formatTime en 正午', u.formatTime('12:00', 'en'), '12:00 PM');
eq('formatTime en 午夜', u.formatTime('00:00', 'en'), '12:00 AM');
eq('formatTime 两种语言结果不同', u.formatTime('21:45', 'zh') !== u.formatTime('21:45', 'en'), true);
eq('formatTime 非法输入原样返回', u.formatTime('晚上', 'en'), '晚上');
// 星期名（0 = 周一，与日历 days 下标一致）
eq('formatWeekday zh 周一下标 0', u.formatWeekday(0), '周一');
eq('formatWeekday zh 周日下标 6', u.formatWeekday(6), '周日');

// ---------- 5) t()（当前语言 / 参数 / 兜底）----------
// 区块里 LANG 默认 zh（与线上「跟随系统但系统是中文」一致）
u.setLangForTest = undefined;
eq('t(zh) 取中文', u.t('app.docTitle'), '任务仲裁');
eq('t(zh) 参数替换', u.t('stats.week', { n: 5 }), '第 5 周');
eq('t(zh) 多个参数', u.t('footer.updated', { time: '21:45', leases: 3, pending: 1 }), '更新于 21:45 · 3 条租约 · 1 条待批准');
eq('t 缺 key 回退 key 本身（不抛错）', u.t('no.such.key'), 'no.such.key');
eq('t 空 key → 空串', u.t(''), '');
eq('hasI18n 认识字典 key', u.hasI18n('cal.today'), true);
eq('hasI18n 不认识未知 key', u.hasI18n('no.such.key'), false);
eq('t() 与 tr() 是同一份实现', u.tr('cal.today'), u.t('cal.today'));

// ---------- 6) 错误码映射（服务端中文 detail 原样透传）----------
eq('errText read_only → 本地化短句含「只读」', /只读/.test(u.errText({ error: 'read_only' })), true);
eq('errText unauthorized → 本地化短句含「未授权」', /未授权/.test(u.errText({ error: 'unauthorized' })), true);
eq('errText bad_host → 本地化短句', /主机/.test(u.errText({ error: 'bad_host' })), true);
eq('errText confirm_required → 本地化短句', /确认/.test(u.errText({ error: 'confirm_required' })), true);
eq('errText 未知错误码保留原详情', u.errText({ error: 'weird_code', detail: '后端返回的中文详情' }), '后端返回的中文详情');
eq('errText 未知错误码无详情 → 原样码', u.errText({ error: 'weird_code' }), 'weird_code');
eq('errText 字符串原样返回', u.errText('已经是一个字符串'), '已经是一个字符串');
eq('errText null → 空串', u.errText(null), '');
eq('errText 已知码 + detail：短句 + 原详情', /只读/.test(u.errText({ error: 'read_only', detail: '字段 x 不可写' })) && u.errText({ error: 'read_only', detail: '字段 x 不可写' }).indexOf('字段 x 不可写') >= 0, true);
eq('错误码映射表覆盖四个常见码', ['bad_host', 'confirm_required', 'read_only', 'unauthorized'].every((k) => !!u.I18N_ERR_CODE_KEYS[k]), true);
eq('错误码映射表每个码都指向存在的字典 key', Object.keys(u.I18N_ERR_CODE_KEYS).filter((c) => !u.hasI18n(u.I18N_ERR_CODE_KEYS[c])), []);

// ---------- 7) 源码断言：i18n 接线 ----------
has('i18n 区块存在', /\/\/ ---------- T26 i18n/);
has('I18N 是 zh / en 两份字典', /const I18N = \{\s*zh: \{/);
has('默认跟随系统（LANG_PREF = auto）', /let LANG_PREF = "auto"/);
has('按 data-i18n 替换文本', /querySelectorAll\("\[data-i18n\]"\)/);
has('支持 data-i18n-title / placeholder / aria-label', /data-i18n-title/.test(src) && /data-i18n-placeholder/.test(src) && /data-i18n-aria-label/.test(src));
has('切换语言同步 <html lang>', /documentElement\.lang = LANG/);
has('语言切换后通知各区块重渲染', /const I18N_RENDERERS = \[\]/);
has('语言注册表 onLangChange', /function onLangChange/);
has('应用语言入口 applyLangPref', /function applyLangPref/);
eq('静态文案 data-i18n 数量 ≥ 250（全量覆盖）', (src.match(/data-i18n="/g) || []).length >= 250, true);
eq('data-i18n-title 数量 ≥ 10', (src.match(/data-i18n-title="/g) || []).length >= 10, true);
eq('data-i18n-placeholder 数量 ≥ 10', (src.match(/data-i18n-placeholder="/g) || []).length >= 10, true);
eq('data-i18n-aria-label 数量 ≥ 5', (src.match(/data-i18n-aria-label="/g) || []).length >= 5, true);
has('escHtml 仍在使用（转义没被 i18n 绕过）', /const escHtml = \(s\) => String/);
eq('escHtml 使用次数 ≥ 30（动态文本仍全量转义）', (src.match(/escHtml\(/g) || []).length + (src.match(/esc\(/g) || []).length >= 30, true);
has('设置抽屉有语言下拉（auto / zh / en）', /id="setLanguage"[\s\S]{0,400}value="auto"[\s\S]{0,200}value="zh"[\s\S]{0,200}value="en"/);
has('语言切换写桌面端偏好（SaveUIPrefs）', /updateDeskPrefs\(\{ language: nextPref \}, \{ immediate: true \}\)/);
has('启动读偏好并应用语言', /applyLangPref\(deskPrefs\.language/);
has('偏好里 language 归一（auto/zh/en）', /language: normalizeLangPref\(r\.language\)/);
has('语言说明：服务端错误详情保持原语言', /settings\.languageHint/);

// 动态文案必须走 t()：这几类「直接写中文」的写法在脚本里必须为 0
const scripts = [...src.matchAll(/<script[^>]*>([\s\S]*?)<\/script>/g)].map((m) => m[1]).join('\n');
const directWrite = [
  ['showToast 里直接写中文', /showToast\("[^"]*[\u4e00-\u9fff]/],
  ['textContent 直接写中文', /\.textContent = "[^"]*[\u4e00-\u9fff]/],
  ['innerHTML 直接写中文开头', /\.innerHTML = '[^']*[\u4e00-\u9fff]/],
  ['askConfirm 文案直接写中文', /askConfirm\("[^"]*[\u4e00-\u9fff]/],
  ['HTML title 属性直接写中文', / title="[^"]*[\u4e00-\u9fff]/],
];
eq('脚本里没有直接写中文的提示/文案（全部走 t()）', directWrite.filter(([, re]) => re.test(scripts)).map(([n]) => n), []);

// 静态 markup：每个含中文的文本节点都必须被 data-i18n 覆盖（动态计数 4 处除外）
const bodyStart = src.indexOf('<body>'), scriptAt = src.indexOf('<script>');
const body = src.slice(bodyStart, scriptAt);
const TOKEN = /<!--[\s\S]*?-->|<(?:[^>"']|"[^"]*"|'[^']*')*>|[^<]+/g;
const stack = [];
const uncovered = [];
let m;
while ((m = TOKEN.exec(body)) !== null) {
  const s = m[0];
  if (s[0] === '<') {
    if (/^<!--/.test(s)) continue;
    if (/^<\//.test(s)) {
      const name = (/^<\/([a-zA-Z0-9-]+)/.exec(s) || [])[1];
      for (let i = stack.length - 1; i >= 0; i--) if (stack[i].name === name) { stack.length = i; break; }
      continue;
    }
    const name = ((/^<([a-zA-Z0-9-]+)/.exec(s) || [])[1] || '').toLowerCase();
    const self = /\/>$/.test(s) || ['area', 'base', 'br', 'col', 'embed', 'hr', 'img', 'input', 'link', 'meta', 'param', 'source', 'track', 'wbr'].indexOf(name) >= 0;
    if (!self) stack.push({ name: name, i18n: /data-i18n="/.test(s) });
    continue;
  }
  const text = s.trim();
  if (!/[\u4e00-\u9fff]/.test(text)) continue;
  if (!stack.some((f) => f.i18n)) uncovered.push(text.slice(0, 30));
}
// 动态节点（折叠标题的初始计数 + 批量操作条初始「已选 0 项」）由 JS 渲染时重写，允许中文兜底
const DYN_FALLBACK = ['租约（0）', '待批准（0）', '今日可用时段（0）', '让路中断（0）', '已选 0 项'];
eq('静态中文文本节点全部带 data-i18n（仅动态兜底节点除外）', uncovered.filter((x) => DYN_FALLBACK.indexOf(x) < 0), []);

// 关键渲染函数里不再有裸中文（抽样：这些函数改坏了这里会红）
const FUNCS = ['function badgeTextFor', 'function bulkDeleteConfirm', 'function bulkMoveConfirm', 'function renderRiskRows',
  'function renderSecurityPresets', 'function importTimetableFile', 'async function saveResvPop', 'const statusOf',
  'function updateScopeImpact', 'function renderRuntime'];
const funcBodies = FUNCS.map((sig) => {
  const at = src.indexOf(sig);
  if (at < 0) return { sig: sig, ok: false, reason: 'missing' };
  const end = src.indexOf('\n    }', at);
  const body = src.slice(at, end > 0 ? end + 6 : at + 3000);
  // 去掉 // 注释再查中文（注释本来就可以是中文）
  const codeOnly = body.replace(/\/\/.*$/gm, '');
  return { sig: sig, ok: !/[\u4e00-\u9fff]/.test(codeOnly) };
});
eq('关键渲染函数里没有裸中文字面量', funcBodies.filter((f) => !f.ok).map((f) => f.sig), []);

console.log(`i18n.test.js: ${pass} passed, ${fail} failed`);
if (fail) process.exit(1);
console.log('RESULT=OK');

