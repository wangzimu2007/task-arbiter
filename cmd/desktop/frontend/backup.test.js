// T32 备份与恢复 前端回归测试 —— 仿 priority.test.js / i18n.test.js：只读本树的成品 dist/index.html。
//
// 四块：
//   1) 纯函数（vm 抽 dist 里的同一份实现）：字节数格式化、时间格式化、数字输入解析、
//      保留策略文案、恢复确认文案、常量与默认值；
//   2) 源码断言：设置抽屉「数据与历史」组的备份卡片 / 列表 / 按钮 / 双重确认 / 危险样式；
//   3) 绑定接线：BackupNow / ListBackups / RestoreBackup / ExportData 都真的被调用；
//   4) i18n：backup.* 的 zh / en 两份字典都有、中英不同、占位符一致，且保存设置带上
//      备份字段。
// 跑法：node backup.test.js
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

// ---------- 1) 抽「T32 备份与恢复（纯函数）」区块在 vm 里跑 ----------
const START = '// ---------- T32 备份与恢复（纯函数）----------';
const END = '// ---------- T32 备份与恢复（纯函数结束）----------';
const from = src.indexOf(START);
const to = src.indexOf(END, from);
if (from < 0 || to < 0 || to <= from) { console.error('EXTRACT_FAIL'); process.exit(1); }
const chunk = src.slice(from, to) + `
;globalThis.__bk = { BACKUP_MAX_ROWS, BACKUP_DEFAULT_RETENTION, BACKUP_DEFAULT_INTERVAL_HOURS,
  backupFmtBytes, backupFmtTime, backupSettingInt, backupRetentionText, backupRestoreConfirm };`;

// 测试用的 zh 字典（只覆盖纯函数用到的 key），t() 语义与成品一致：缺 key 兜底 key 本身。
const ZH = {
  'backup.retentionOff': '不自动删除（保留全部）',
  'backup.retentionKeep': '自动快照最多保留最近 {n} 份',
  'backup.restoreConfirmTitle': '恢复备份「{name}」？',
  'backup.restoreConfirmBody': '「{name}」会覆盖当前数据（任务 / 日程表 / 设置 / 审计事件）。',
  'backup.restoreConfirmOk': '确认恢复',
};
const tStub = (k, params) => String(Object.prototype.hasOwnProperty.call(ZH, k) ? ZH[k] : k)
  .replace(/\{(\w+)\}/g, (m, key) => (params && params[key] != null ? String(params[key]) : m));

const ctx = vm.createContext({ Math, String, Number, Array, Object, JSON, isFinite, t: tStub });
vm.runInContext(chunk, ctx);
const u = ctx.__bk;
if (!u) { console.error('NO_EXPORTS'); process.exit(1); }

// ---------- 2) 常量与默认值（与 Go core 侧一致）----------
eq('列表最多显示 10 条', u.BACKUP_MAX_ROWS, 10);
eq('默认保留份数 = 7', u.BACKUP_DEFAULT_RETENTION, 7);
eq('默认间隔小时 = 24', u.BACKUP_DEFAULT_INTERVAL_HOURS, 24);

// ---------- 3) 字节数格式化 ----------
eq('0 字节', u.backupFmtBytes(0), '0 B');
eq('负数/非法按 0 B', [u.backupFmtBytes(-5), u.backupFmtBytes('abc'), u.backupFmtBytes(null), u.backupFmtBytes(undefined)], ['0 B', '0 B', '0 B', '0 B']);
eq('1023 字节仍是 B', u.backupFmtBytes(1023), '1023 B');
eq('1024 → 1.0 KB', u.backupFmtBytes(1024), '1.0 KB');
eq('1536 → 1.5 KB', u.backupFmtBytes(1536), '1.5 KB');
eq('1MiB → 1.0 MB', u.backupFmtBytes(1024 * 1024), '1.0 MB');
eq('5MiB → 5.0 MB', u.backupFmtBytes(5 * 1024 * 1024), '5.0 MB');
eq('1.5GiB → 1.50 GB', u.backupFmtBytes(1.5 * 1024 * 1024 * 1024), '1.50 GB');
eq('字符串数字也认', u.backupFmtBytes('2048'), '2.0 KB');

// ---------- 4) 时间格式化 ----------
eq('ISO 秒 → 到分', u.backupFmtTime('2026-12-02T01:02:03'), '2026-12-02 01:02');
eq('空格分隔也认', u.backupFmtTime('2026-12-02 01:02:03'), '2026-12-02 01:02');
eq('空值显示破折号', [u.backupFmtTime(''), u.backupFmtTime(null), u.backupFmtTime(undefined)], ['—', '—', '—']);
eq('解析不了原样返回', u.backupFmtTime('not-a-time'), 'not-a-time');
eq('只有日期原样返回', u.backupFmtTime('2026-12-02'), '2026-12-02');

// ---------- 5) 数字输入解析（空 = 默认值；越界/小数 = null）----------
eq('空串用默认值', u.backupSettingInt('', 7, 0, 90), 7);
eq('null 用默认值', u.backupSettingInt(null, 24, 0, 720), 24);
eq('0 合法（显式关闭）', u.backupSettingInt('0', 7, 0, 90), 0);
eq('边界值合法', [u.backupSettingInt('90', 7, 0, 90), u.backupSettingInt('720', 24, 0, 720)], [90, 720]);
eq('超上限 = null', [u.backupSettingInt('91', 7, 0, 90), u.backupSettingInt('721', 24, 0, 720)], [null, null]);
eq('负数 = null', u.backupSettingInt('-1', 7, 0, 90), null);
eq('小数 = null', u.backupSettingInt('3.5', 7, 0, 90), null);
eq('非数字 = null', u.backupSettingInt('abc', 7, 0, 90), null);
eq('带空格的可解析', u.backupSettingInt(' 24 ', 7, 0, 720), 24);

// ---------- 6) 保留策略文案 ----------
eq('0 = 不自动删除', u.backupRetentionText(0), '不自动删除（保留全部）');
eq('负数按 0 处理', u.backupRetentionText(-3), '不自动删除（保留全部）');
eq('非法按 0 处理', u.backupRetentionText('abc'), '不自动删除（保留全部）');
eq('7 份文案', u.backupRetentionText(7), '自动快照最多保留最近 7 份');
eq('小数向下取整', u.backupRetentionText(3.9), '自动快照最多保留最近 3 份');
eq('可注入翻译函数', u.backupRetentionText(5, (k, p) => (k === 'backup.retentionKeep' ? 'keep:' + p.n : 'off')), 'keep:5');

// ---------- 7) 恢复确认文案 ----------
const firstConfirm = u.backupRestoreConfirm('arbiter-20261202-010203.db');
eq('确认标题带备份名', firstConfirm.title, '恢复备份「arbiter-20261202-010203.db」？');
eq('确认正文说明会覆盖数据', /覆盖当前数据/.test(firstConfirm.body), true);
eq('确认正文带备份名', firstConfirm.body.indexOf('arbiter-20261202-010203.db') >= 0, true);
eq('确认按钮文案', firstConfirm.ok, '确认恢复');
eq('可注入翻译函数', u.backupRestoreConfirm('x', (k, p) => k + ':' + (p && p.name)).title, 'backup.restoreConfirmTitle:x');

// ---------- 8) 源码断言：设置抽屉「数据与历史」组 ----------
has('备份卡片在数据与历史面板内', /id="setPaneData"[\s\S]{0,9000}id="setCardBackup"/);
has('「立即备份」按钮', /id="setBackupNow"[^>]*type="button"/);
has('「刷新」按钮', /id="setBackupRefresh"/);
has('「导出全量数据」按钮', /id="setExportBtn"/);
has('备份列表容器（名称/大小/时间/操作）', /id="setBackupRows"/);
has('列表表头四列', /backup\.colName[\s\S]{0,300}backup\.colSize[\s\S]{0,300}backup\.colTime[\s\S]{0,300}backup\.colAction/);
has('保留份数输入（0–90）', /id="setBackupRetention"[^>]*min="0"[^>]*max="90"/);
has('间隔小时输入（0–720）', /id="setBackupInterval"[^>]*min="0"[^>]*max="720"/);
has('保留策略文案容器', /id="setBackupPolicy"/);
has('危险操作按钮使用现有 danger 样式', /class="danger" data-backup-restore=/);
has('列表最多显示 10 条（slice + 常量）', /lastItems\.slice\(0, BACKUP_MAX_ROWS\)/);

// ---------- 9) 源码断言：绑定接线 + 双重确认 ----------
has('点「立即备份」调 BackupNow', /app\.BackupNow\(\)/);
has('调列表绑定 ListBackups', /app\.ListBackups\(\)/);
has('点「恢复」调 RestoreBackup', /app\.RestoreBackup\(name\)/);
has('点「导出」调 ExportData', /app\.ExportData\(\)/);
has('恢复按钮用事件委托', /closest\("\[data-backup-restore\]"\)/);
has('第一次确认', /const first = backupRestoreConfirm\(name\)/);
has(
  '第一次取消 → 直接 return（不发请求）',
  /if \(!\(await askConfirm\(first\.title, first\.body, first\.ok\)\)\) return;/
);
has('第二次确认（再次确认）', /await askConfirm\(t\("backup\.restoreConfirm2Title"\), t\("backup\.restoreConfirm2Body"\)/);
has(
  '第二次取消也不发请求',
  /backup\.restoreConfirm2Body"\)[^;]*\)\)\) return;/
);
has('两次确认通过后才调 RestoreBackup', /if \(!\(await askConfirm\(t\("backup\.restoreConfirm2Title"\)[\s\S]{0,600}app\.RestoreBackup\(name\)/);
has('备份成功走 toast', /showToast\(t\("backup\.createdToast"/);
has('恢复成功走 toast', /showToast\(t\("backup\.restoredToast"/);
has('导出成功走 toast', /showToast\(t\("backup\.exportedToast"/);
has('取消导出有独立提示', /res\.canceled[\s\S]{0,200}backup\.exportCanceled/);
has('选择保存位置由桌面端负责（前端只显示路径）', /backup\.exported", \{ path: res\.path/);
has('列表动态内容过 esc', /esc\(name\)/);
has('设置回填钩子存在', /window\.__backupApplySettings = function \(settings\)/);
has('保存设置带上 backupRetention', /body\.backupRetention = backupRetention/);
has('保存设置带上 backupIntervalHours', /body\.backupIntervalHours = backupInterval/);
has('设置保存前校验保留份数', /backup\.invalidRetention/);
has('设置保存前校验间隔小时', /backup\.invalidInterval/);
has('applySettings 调备份回填钩子', /window\.__backupApplySettings\(s\)/);
has('语言切换重画备份列表', /I18N_RENDERERS\.push\(\(\) => \{\s*\n\s*renderRows\(lastItems\)/);
has('打开设置/切组时刷新列表', /#settingsOpen[\s\S]{0,200}#setNavData/);

// ---------- 10) i18n：backup.* zh / en 两份字典 ----------
const zhStart = src.indexOf('const I18N = {');
const zhEnd = src.indexOf('const I18N_ERR_CODE_KEYS');
if (zhStart < 0 || zhEnd < 0) { console.error('I18N_EXTRACT_FAIL'); process.exit(1); }
const i18nChunk = src.slice(zhStart, zhEnd) + `;globalThis.__dict = I18N;`;
const dctx = vm.createContext({ Object, JSON, String, Array });
vm.runInContext(i18nChunk, dctx);
const dict = dctx.__dict;
if (!dict || !dict.zh || !dict.en) { console.error('I18N_NO_DICT'); process.exit(1); }
const zhKeys = Object.keys(dict.zh).filter((k) => k.indexOf('backup.') === 0).sort();
const enKeys = Object.keys(dict.en).filter((k) => k.indexOf('backup.') === 0).sort();
eq('backup.* zh / en key 集合一致', enKeys, zhKeys);
eq('backup.* key 数量 ≥ 30', zhKeys.length >= 30, true);
const placeholders = (s) => [...String(s).matchAll(/\{(\w+)\}/g)].map((m) => m[1]).sort().join(',');
eq('backup.* zh / en 占位符一致', zhKeys.filter((k) => placeholders(dict.zh[k]) !== placeholders(dict.en[k])), []);
eq('backup.* zh 值非空', zhKeys.filter((k) => !String(dict.zh[k] || '').trim()), []);
eq('backup.* en 值非空', enKeys.filter((k) => !String(dict.en[k] || '').trim()), []);
eq('backup.* 中英不同（没有漏翻复制）', zhKeys.filter((k) => dict.zh[k] === dict.en[k]), []);
eq('backup.* en 不含中文', enKeys.filter((k) => /[\u4e00-\u9fff]/.test(dict.en[k])), []);
for (const k of ['backup.title', 'backup.now', 'backup.restore', 'backup.export', 'backup.empty',
  'backup.retentionOff', 'backup.retentionKeep', 'backup.restoreConfirmTitle', 'backup.restoreConfirm2Title']) {
  eq('关键 key 存在：' + k, typeof dict.zh[k] === 'string' && typeof dict.en[k] === 'string', true);
}

// ---------- 11) 汇总 ----------
console.log(`backup.test.js: ${pass} passed, ${fail} failed`);
if (fail > 0) process.exit(1);
console.log('RESULT=OK');
