// T48 设备事实（前端）回归测试 —— 仿 cpui.test.js / metrics.test.js：只读本树的成品 dist/index.html。
//
// 三块：
//   1) 抽「T48 设备事实（纯函数）」区块在 vm 里跑断言：null/缺字段归一（不把未知当 0）、
//      GPU duplicate/'核显独显/温度功耗、磁盘低空间阈值、电源/网络/会话/虚拟化/安全行、
//      警告文案优先 i18n、缺 key 回退服务端 Message、level 归一。
//   2) 源码文本断言：卡片位置与结构、renderDevices 接入 render + I18N_RENDERERS、
//      空态显示「不可用」、CSS 只用主题 token（设备块内无写死色值）、
//      设备渲染代码里没有裸中文字面量（全部走 t()）。
//   3) i18n：devices.* 全部 key 在 zh / en 两份字典里齐全、非空、占位符一致、英文不含中文。
// 跑法：node devices.test.js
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

// ---------- 1) 抽「T48 设备事实（纯函数）」区块在 vm 里跑 ----------
const START = '// ---------- T48 设备事实（纯函数）----------';
const END = '// ---------- T48 设备事实（纯函数结束）----------';
const from = src.indexOf(START);
const to = src.indexOf(END, from);
if (from < 0 || to < 0 || to <= from) { console.error('EXTRACT_FAIL'); process.exit(1); }
const chunk = src.slice(from, to) + `
;globalThis.__dev = { DEVICE_GPU_KIND_KEYS, DEVICE_DISK_TYPE_KEYS, DEVICE_NET_TYPE_KEYS,
  devicesNum, devicesGB, devicesHasData, devicesUnavailableReason, devicesGpuRows, devicesDiskRows,
  devicesPowerInfo, devicesNetRows, devicesSessionInfo, devicesVirtRows, devicesSecurityRows,
  devicesWarningRows, devicesWarningLevelKey, devicesWarningText };`;
const ctx = vm.createContext({ Math, String, Number, Array, Object, JSON, Boolean });
vm.runInContext(chunk, ctx);
const u = ctx.__dev;
if (!u) { console.error('NO_EXPORTS'); process.exit(1); }

// 1.0 null / 缺字段归一：未知 !== 0
eq('num null → null', u.devicesNum(null), null);
eq('num undefined → null', u.devicesNum(undefined), null);
eq('num 空串 → null', u.devicesNum(''), null);
eq('num 0 → 0（真实读数保留）', u.devicesNum(0), 0);
eq('num 数字字符串 → 数字', u.devicesNum('3.5'), 3.5);
eq('num 非法 → null', u.devicesNum('x'), null);
eq('GB 24GiB → 24', u.devicesGB(24 * 1024 * 1024 * 1024), 24);
eq('GB null → null', u.devicesGB(null), null);

// 1.1 有数据判定 / 不可用原因
eq('无 devices → 不可用', u.devicesHasData(null), false);
eq('ok=true → 有数据', u.devicesHasData({ ok: true }), true);
eq('ok=false 但分类 available → 有数据', u.devicesHasData({ ok: false, session: { available: true } }), true);
eq('ok=false 且全不可用 → 不可用', u.devicesHasData({ ok: false, gpusAvailable: false, power: { available: false } }), false);
eq('不可用原因优先 gpusError', u.devicesUnavailableReason({ gpusError: 'no dxgi', audio: { error: 'wasapi' } }), 'no dxgi');
eq('不可用原因回退分类 error', u.devicesUnavailableReason({ audio: { error: 'wasapi' } }), 'wasapi');
eq('无原因 → 空串', u.devicesUnavailableReason({}), '');
eq('null → 空串', u.devicesUnavailableReason(null), '');

// 1.2 GPU 归一：duplicate 过滤、NVIDIA 细节、核显独显、null 保留
const GPU_DEV = {
  gpusAvailable: true,
  gpuSource: 'dxgi',
  gpuDuplicates: 2,
  gpus: [
    { index: 0, name: 'NVIDIA GeForce RTX 5090 Laptop GPU', vendor: 'nvidia', kind: 'discrete',
      dedicatedVramGB: 23.6, sharedVramGB: 32, luid: '0x0000000000015108', available: true,
      nvidia: { available: true, tempC: 51, powerW: 51.7, powerLimitW: null, utilPct: 9, encoderPct: 0, decoderPct: 0 } },
    { index: 1, name: 'Intel(R) Graphics', vendor: 'intel', kind: 'integrated',
      dedicatedVramGB: 0.1, sharedVramGB: 16, available: true },
    { index: 2, name: 'NVIDIA GeForce RTX 5090 Laptop GPU', vendor: 'nvidia', kind: 'discrete',
      dedicatedVramGB: 23.6, duplicate: true, available: true },
    { index: 3, name: 'NVIDIA GeForce RTX 5090 Laptop GPU', vendor: 'nvidia', kind: 'discrete',
      dedicatedVramGB: 23.6, duplicate: true, available: true },
  ],
};
const gpu = u.devicesGpuRows(GPU_DEV);
eq('GPU 重复项不重复展示', gpu.rows.length, 2);
eq('GPU 重复计数（declared 优先）', gpu.duplicates, 2);
eq('GPU 来源', gpu.source, 'dxgi');
eq('GPU available', gpu.available, true);
eq('独显 kindKey', gpu.rows[0].kindKey, 'devices.gpu.kindDiscrete');
eq('核显 kindKey', gpu.rows[1].kindKey, 'devices.gpu.kindIntegrated');
eq('NVIDIA 温度归一', gpu.rows[0].tempC, 51);
eq('power.limit 为 null → null（不伪造 0）', gpu.rows[0].powerLimitW, null);
eq('无 NVIDIA 细节 → tempC null', gpu.rows[1].tempC, null);
eq('GPU 不可用状态', u.devicesGpuRows({ gpusAvailable: false, gpus: [] }).available, false);
eq('GPUs 缺省 → 空行', u.devicesGpuRows({}).rows, []);
eq('kind 未知 → unknown key', u.devicesGpuRows({ gpusAvailable: true, gpus: [{ index: 0, kind: 'weird' }] }).rows[0].kindKey, 'devices.gpu.kindUnknown');

// 1.3 磁盘：低空间阈值 <5、容量换算、类型 key
const DISKS = u.devicesDiskRows({
  disksAvailable: true,
  disks: [
    { path: 'C:\\', letter: 'C:', label: 'OS', filesystem: 'NTFS', driveType: 'fixed', totalBytes: 878 * 1024 * 1024 * 1024, freeBytes: 345 * 1024 * 1024 * 1024, freePct: 39.3, lowSpace: false },
    { path: 'D:\\', letter: 'D:', driveType: 'fixed', totalBytes: 1000 * 1024 * 1024 * 1024, freeBytes: 19 * 1024 * 1024 * 1024, freePct: 1.9, lowSpace: true },
    { letter: 'E:', driveType: 'removable', totalBytes: 0, freeBytes: 0, freePct: 4.9 },
  ],
});
eq('磁盘行数', DISKS.length, 3);
eq('固定盘类型 key', DISKS[0].typeKey, 'devices.disk.typeFixed');
eq('低空间标记（服务端）', DISKS[1].low, true);
eq('低空间前端兜底（4.9% < 5）', DISKS[2].low, true);
eq('可移动盘类型 key', DISKS[2].typeKey, 'devices.disk.typeRemovable');
eq('容量换算 C 盘 totalGB', DISKS[0].totalGB, 878);
eq('盘符回退 path', DISKS[0].letter, 'C:');
eq('未知盘类型', u.devicesDiskRows({ disks: [{ letter: 'X:', driveType: 'weirdnow' }] })[0].typeKey, 'devices.disk.typeUnknown');

// 1.4 电源 / 网络 / 会话
const P1 = u.devicesPowerInfo({ power: { available: true, ac: false, acKnown: true, batteryPresent: true, batteryPercent: 20, batteryCharging: false, batterySaver: true, batteryTimeLeftMin: 95 } });
eq('电池供电', P1.ac, false);
eq('电量保留', P1.batteryPct, 20);
eq('节电模式', P1.saver, true);
eq('剩余时间', P1.timeLeftMin, 95);
eq('电源不可用', u.devicesPowerInfo({ power: { available: false } }).available, false);
eq('未知电量（缺字段）→ null', u.devicesPowerInfo({ power: { available: true } }).batteryPct, null);
eq('未知电量（缺字段）→ null', u.devicesPowerInfo({ power: { available: true } }).batteryPct, null);

const NET = u.devicesNetRows({ network: { available: true, adapters: [
  { name: '以太网', type: 'ethernet', up: true, linkSpeedMbps: 1000, metered: false, meteredKnown: true },
  { name: 'WLAN', type: 'wifi', up: true, linkSpeedMbps: 0, metered: true, meteredKnown: true },
  { name: 'Tailscale', type: 'vpn', up: true, vpn: true, virtual: true, metered: true, meteredKnown: false },
] } });
eq('网络类型 key', [NET[0].typeKey, NET[1].typeKey, NET[2].typeKey],
  ['devices.network.typeEthernet', 'devices.network.typeWifi', 'devices.network.typeVpn']);
eq('meteredKnown=false 时不算计量', NET[2].metered, false);
eq('meteredKnown=true 计量', NET[1].metered, true);
eq('VPN 标记', NET[2].vpn, true);
eq('0 速率 → null（不显示 0 Mbps）', NET[1].speedMbps, null);
eq('网络空列表', u.devicesNetRows({ network: {} }), []);

const S1 = u.devicesSessionInfo({ session: { available: true, locked: true, lockedKnown: true, remote: false, remoteKnown: true, idleSeconds: 3, displayOffKnown: false } });
eq('锁屏', S1.locked, true);
eq('本地会话', S1.remote, false);
eq('空闲秒数', S1.idleSeconds, 3);
eq('显示开关未知', S1.displayOffKnown, false);
eq('会话不可用', u.devicesSessionInfo({ session: {} }).available, false);

// 1.5 虚拟化 / 安全 / 警告
const VIRT = u.devicesVirtRows({ virtualization: { available: true, vtFirmwareEnabled: true, vtFirmwareKnown: true, hyperVPresent: true, hyperVKnown: true, whpxAvailable: false, whpxKnown: true, wslRunning: true, wslKnown: false } });
eq('虚拟化四行', VIRT.length, 4);
eq('VT on', VIRT[0].stateKey, 'devices.virt.on');
eq('Hyper-V on', VIRT[1].stateKey, 'devices.virt.on');
eq('WHPX off', VIRT[2].stateKey, 'devices.virt.off');
eq('WSL 未知（known=false）', VIRT[3].stateKey, 'devices.virt.unknown');

const SEC = u.devicesSecurityRows({ security: { available: true, defenderScanning: true, defenderScanningKnown: true, defenderRealtime: true, defenderRealtimeKnown: true, windowsUpdateBusy: false, windowsUpdateBusyKnown: true, pendingReboot: true, pendingRebootKnown: true } });
eq('安全行数', SEC.length, 4);
eq('Defender 扫描中', SEC[0].stateKey, 'devices.security.defenderScan');
eq('Defender 扫描 level=warn', SEC[0].level, 'warn');
eq('实时保护 on', SEC[1].stateKey, 'devices.security.on');
eq('WU idle', SEC[2].stateKey, 'devices.security.wuIdle');
eq('待重启', SEC[3].stateKey, 'devices.security.pendingReboot');

const WARN = u.devicesWarningRows({ warnings: [
  { code: 'disk_low', level: 'critical', i18nKey: 'devices.warn.diskLow', params: { disk: 'D:', freePct: 1.9, freeGB: 19 }, message: '磁盘 D: 剩余 1.9%' },
  { code: 'defender_scanning', level: 'weird', i18nKey: 'devices.warn.defenderScanning', params: { pct: 80 } },
] });
eq('警告行数', WARN.length, 2);
eq('critical 保留', WARN[0].level, 'critical');
eq('未知 level 归一到 warn', WARN[1].level, 'warn');
eq('warning 参数保留', WARN[0].params, { disk: 'D:', freePct: 1.9, freeGB: 19 });
eq('level key critical', u.devicesWarningLevelKey('critical'), 'devices.warn.levelCritical');
eq('level key info', u.devicesWarningLevelKey('info'), 'devices.warn.levelInfo');
eq('level key 缺省 warn', u.devicesWarningLevelKey('nope'), 'devices.warn.levelWarn');
// 文案：字典命中优先；缺 key 回退服务端 Message；null 安全
const fakeT = (k, p) => (k === 'devices.warn.diskLow' ? '磁盘 ' + p.disk + ' 剩余 ' + p.freePct + '%' : k);
eq('警告文案走 t()', u.devicesWarningText(WARN[0], fakeT), '磁盘 D: 剩余 1.9%');
eq('缺 i18nKey 回退 Message', u.devicesWarningText({ i18nKey: 'missing.key', message: '服务端中文' }, (k) => k), '服务端中文');
eq('null 警告 → 空串', u.devicesWarningText(null, fakeT), '');

// ---------- 2) 源码断言：卡片结构 / 接入 / 空态 / 主题 token / 无裸中文 ----------
has('设备卡存在', /id="devicesCard"/);
has('设备卡标题 i18n', /id="devicesCard"[\s\S]{0,600}data-i18n="devices\.title"/);
has('设备卡在 CPU 卡之后', /id="cpuCard"[\s\S]*id="devicesCard"/);
for (const id of ['devicesMeta', 'devicesEmpty', 'devicesBody', 'devicesWarnings', 'devGpuList', 'devDiskList', 'devPower', 'devNetwork', 'devSession', 'devVirtualization', 'devSecurity', 'devAudio']) {
  has('设备卡容器 ' + id, new RegExp('id="' + id + '"'));
}
has('render(st) 调用 renderDevices', /renderCPUTopology\(st\);\s*renderDevices\(st\);/);
has('语言切换重渲染注册', /I18N_RENDERERS\.push\(\(\) => \{\s*if \(lastDevicesState\) renderDevices\(lastDevicesState\);/);
has('空态文案走 t(devices.unavailable)', /t\("devices\.unavailable"\)/);
has('不可用原因带 reason 参数', /t\("devices\.reason", \{ reason: reason \}\)/);
has('警告区按 level 加 class', /class="dev-warn ' \+ escHtml\(w\.level\)/);
has('警告文案优先 devicesWarningText', /devicesWarningText\(w, t\)/);
has('GPU 重复适配器会提示', /devices\.gpu\.duplicate/);
has('磁盘低空间红色用 dev-danger', /dev-danger/);
has('空/不可用统一 dev-unavailable 样式', /class="dev-unavailable"/);
has('设备卡 CSS 存在', /\/\* ---------- T48 设备事实卡/);
// 设备 CSS 块里只用主题 token（不写死颜色）
const cssStart = src.indexOf('/* ---------- T48 设备事实卡');
const cssEnd = src.indexOf('/* ---------- 保留段弹层', cssStart);
const cssBlock = src.slice(cssStart, cssEnd);
eq('设备 CSS 块存在', cssBlock.length > 500, true);
eq('设备 CSS 没有写死十六进制色值', /#[0-9a-fA-F]{3,8}\b/.test(cssBlock), false);
has('设备 CSS 使用主题 token', /var\(--(card|line|muted|ink|soft|field|busy|free|warn|resv|pill|hover)/);
eq('设备卡低空间用 --busy', /var\(--busy\)/.test(cssBlock), true);
eq('设备卡警告用 --warn-*', /var\(--warn-(bg|ink|line)\)/.test(cssBlock), true);
// 设备渲染代码里没有裸中文字面量（注释除外；运行时文案全部 t()）
const renderStart = src.indexOf('// ---------- T48 设备事实卡：渲染');
const renderEnd = src.indexOf('// ---------- T47 CPU 拓扑卡：渲染', renderStart);
const renderCode = src.slice(renderStart, renderEnd).replace(/\/\/.*$/gm, '');
eq('设备渲染代码里没有裸中文', /[\u4e00-\u9fff]/.test(renderCode), false);
// 空态/不可用：任何分类为空时用「不可用」文案而不是 0
for (const key of ['devices.gpu.unavailable', 'devices.disk.unavailable', 'devices.power.unavailable', 'devices.network.unavailable', 'devices.session.unavailable', 'devices.virt.unavailable', 'devices.security.unavailable', 'devices.audio.unavailable']) {
  has('不可用文案 ' + key, new RegExp('"' + key.replace(/\./g, '\\.') + '"'));
}

// ---------- 3) i18n：devices.* key 完整性 ----------
const I18N_START = '// ---------- T26 i18n';
const I18N_END = 'const fmtGB =';
const i18nFrom = src.indexOf(I18N_START);
const i18nTo = src.indexOf(I18N_END, i18nFrom);
if (i18nFrom < 0 || i18nTo <= i18nFrom) { console.error('I18N_EXTRACT_FAIL'); process.exit(1); }
const i18nCtx = vm.createContext({ Math, String, Number, Array, Object, JSON, Date, RegExp, Intl });
vm.runInContext(src.slice(i18nFrom, i18nTo) + ';globalThis.__i18n = { I18N };', i18nCtx);
const dict = i18nCtx.__i18n.I18N;
const used = new Set();
for (const m of src.matchAll(/"(devices\.[a-zA-Z0-9.]+)"/g)) used.add(m[1]);
const usedArr = Array.from(used).sort();
eq('devices.* key 数量 ≥ 100', usedArr.length >= 100, true);
eq('devices.* key 在 zh 缺失', usedArr.filter((k) => !dict.zh[k]), []);
eq('devices.* key 在 en 缺失', usedArr.filter((k) => !dict.en[k]), []);
eq('devices.* 值非空', usedArr.filter((k) => !String(dict.zh[k]).trim() || !String(dict.en[k]).trim()), []);
const ph = (s) => [...String(s).matchAll(/\{(\w+)\}/g)].map((m) => m[1]).sort().join(',');
eq('devices.* 占位符 zh/en 一致', usedArr.filter((k) => ph(dict.zh[k]) !== ph(dict.en[k])), []);
eq('devices.* 英文不含中文', usedArr.filter((k) => /[\u4e00-\u9fff]/.test(String(dict.en[k]))), []);
  const TECH_KEYS = ['devices.detail.mac', 'devices.detail.vpn'];
  eq('devices.* 中文含汉字（i18n 规则）', usedArr.filter((k) => TECH_KEYS.indexOf(k) < 0 && !/[\u4e00-\u9fff]/.test(String(dict.zh[k]))), []);

console.log(`devices.test.js: ${pass} passed, ${fail} failed`);
if (fail) process.exit(1);
console.log('RESULT=OK');
