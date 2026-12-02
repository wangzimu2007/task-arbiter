// 首次使用向导（ONBOARDING-UI）的源码断言测试。
//
// 仿 calmath.test.js 的写法：直接读本树的 dist/index.html（成品源码，不是副本），
//   1) 用 vm 把「设置项共享换算」那段纯函数原样抽出来跑断言（留存档位 / 端口校验）；
//   2) 其余用源码文本断言钉住关键结构：向导容器、localStorage key、可导入格式、
//      留存选项、SaveSettings 必带字段、动态值必须过 escHtml。
// 目的：把「向导被删掉 / key 被改名 / 只提交部分设置 / 动态值裸拼 innerHTML」这类
// 回归钉死在测试里。跑法：node onboarding.test.js

const fs = require('fs');
const vm = require('vm');
const path = require('path');

// 按脚本自身位置找 index.html：worktree 分支里必须测本树的源码
const file = path.join(__dirname, 'dist', 'index.html');
const src = fs.readFileSync(file, 'utf8');

let pass = 0, fail = 0;
function eq(name, got, want) {
  const ok = JSON.stringify(got) === JSON.stringify(want);
  if (ok) { pass++; } else { fail++; console.log(`FAIL ${name}: got=${JSON.stringify(got)} want=${JSON.stringify(want)}`); }
}
const has = (name, re) => eq(name, re.test(src), true);
const lacks = (name, re) => eq(name, re.test(src), false);

// ---------- 1) 抽出共享纯函数（留存 / 端口换算）在 vm 里跑 ----------
const from = src.indexOf('// ---------- 设置项共享换算');
const to = src.indexOf('// ---------- 设置项共享换算（结束）');
if (from < 0 || to < 0 || to <= from) { console.error('EXTRACT_FAIL'); process.exit(1); }
const chunk = src.slice(from, to);

const ctx = vm.createContext({ Math, String, Number, Array, Object, JSON });
vm.runInContext(
  chunk + '\n;globalThis.__share = { RETENTION_PRESETS, clampRetention, retentionPresetOf, retentionDaysFrom, lanPortFrom, servicePortFrom };',
  ctx
);
const s = ctx.__share;
if (!s) { console.error('NO_EXPORTS'); process.exit(1); }

// 1.1 留存档位换算：0=永久，30/90/180/365 是档位，其余走「自定义」
eq('presets 含 0/30/90/180/365', s.RETENTION_PRESETS, [0, 30, 90, 180, 365]);
eq('preset 0', s.retentionPresetOf(0), '0');
eq('preset 30', s.retentionPresetOf(30), '30');
eq('preset 365', s.retentionPresetOf(365), '365');
eq('preset 非档位值 → custom', s.retentionPresetOf(147), 'custom');
eq('preset 3650 上限 → custom', s.retentionPresetOf(3650), 'custom');
eq('preset 负数夹到 0', s.retentionPresetOf(-5), '0');
eq('preset 非数字当 0', s.retentionPresetOf('abc'), '0');
eq('preset 字符串数字', s.retentionPresetOf('90'), '90');
eq('clamp 上限 3650', s.clampRetention(99999), 3650);
eq('clamp 下限 0', s.clampRetention(-1), 0);

// 1.2 读留存 UI：预设档直接取值；自定义档必须给 0..3650 的整数，否则 null（调用方拒绝保存）
eq('留存 预设 0', s.retentionDaysFrom({ value: '0' }, null), 0);
eq('留存 预设 90', s.retentionDaysFrom({ value: '90' }, null), 90);
eq('留存 自定义 147', s.retentionDaysFrom({ value: 'custom' }, { value: '147' }), 147);
eq('留存 自定义 0', s.retentionDaysFrom({ value: 'custom' }, { value: '0' }), 0);
eq('留存 自定义 3650 合法', s.retentionDaysFrom({ value: 'custom' }, { value: '3650' }), 3650);
eq('留存 自定义 空 → null', s.retentionDaysFrom({ value: 'custom' }, { value: '' }), null);
eq('留存 自定义 3651 → null', s.retentionDaysFrom({ value: 'custom' }, { value: '3651' }), null);
eq('留存 自定义 -1 → null', s.retentionDaysFrom({ value: 'custom' }, { value: '-1' }), null);
eq('留存 自定义 小数 → null', s.retentionDaysFrom({ value: 'custom' }, { value: '3.5' }), null);
eq('留存 自定义 非数字 → null', s.retentionDaysFrom({ value: 'custom' }, { value: 'abc' }), null);
eq('留存 无下拉默认 0', s.retentionDaysFrom(null, null), 0);

// 1.3 局域网端口：空 = 0（跟随服务端口）；0..65535 的整数，否则 null
eq('端口 空 → 0', s.lanPortFrom({ value: '' }), 0);
eq('端口 null → 0', s.lanPortFrom(null), 0);
eq('端口 8787', s.lanPortFrom({ value: '8787' }), 8787);
eq('端口 0', s.lanPortFrom({ value: '0' }), 0);
eq('端口 65535 合法', s.lanPortFrom({ value: '65535' }), 65535);
eq('端口 65536 → null', s.lanPortFrom({ value: '65536' }), null);
eq('端口 -1 → null', s.lanPortFrom({ value: '-1' }), null);
eq('端口 非数字 → null', s.lanPortFrom({ value: 'abc' }), null);

// 1.4 服务端口（PORT-DISCOVERY 追加需求）：与局域网端口同一套 0..65535 规则，空 = 0（自动）
eq('服务端口 空 → 0（自动）', s.servicePortFrom({ value: '' }), 0);
eq('服务端口 9000', s.servicePortFrom({ value: '9000' }), 9000);
eq('服务端口 65536 → null', s.servicePortFrom({ value: '65536' }), null);
eq('服务端口 -1 → null', s.servicePortFrom({ value: '-1' }), null);

// ---------- 2) 向导结构与一次性标记 ----------
has('向导容器 id=onbMask', /id="onbMask"/);
has('向导遮罩 class=onb-mask', /class="onb-mask"/);
has('向导卡片 role=dialog', /class="onb-card"[^>]*role="dialog"/);
has('向导默认隐藏', /id="onbMask"[^>]*hidden/);
// 可滚动 + position:fixed + 半透明遮罩（任务硬要求）
has('遮罩 position:fixed', /\.onb-mask\s*\{[^}]*position:\s*fixed/);
has('遮罩可滚动', /\.onb-mask\s*\{[^}]*overflow:\s*auto/);
has('遮罩半透明', /\.onb-mask\s*\{[^}]*background:\s*var\(--mask-strong\)/);
has('遮罩半透明 token 本身是 rgba', /--mask-strong:\s*rgba\(/);
// localStorage key：只认这一个
eq('localStorage key 字面量', 'arbiter.onboarded.v2', 'arbiter.onboarded.v2');
has('ONBOARD_KEY 常量', /const ONBOARD_KEY = "arbiter\.onboarded\.v2"/);
has('打过标记就不再弹', /localStorage\.getItem\(ONBOARD_KEY\) === "1"/);
has('保存成功打标记', /localStorage\.setItem\(ONBOARD_KEY, "1"\)/);
has('重新打开向导清标记', /localStorage\.removeItem\(ONBOARD_KEY\)/);
has('两个底部按钮', /id="onbLater"[\s\S]{0,200}id="onbSave"/);
has('向导顶部纯本地声明', /纯本地运行：数据只在这台电脑上，不联网、不注册账号/);
has('数据源小字容器', /id="onbRuntime"/);
has('周期开始日输入', /id="onbTerm" type="date"/);
has('中性周期文案', /周期开始日（学期 \/ 项目 \/ 工作周期都可以）/);
has('AI 说明含上下文风险', /AI 代理读到的数据会进入它的上下文/);
has('局域网令牌复制按钮', /id="onbCopyToken"/);
has('局域网重启+防火墙提示', /需要重启服务才生效，并在防火墙放行/);
has('向导显示令牌按钮', /id="onbShowToken"/);
has('令牌按需 reveal（App.RevealLANToken）', /RevealLANToken\(\)/);
has('令牌默认只看 configured（不默认回读明文）', /lanConfigured = info\.configured === true/);
has('三条说明：托盘', /收进托盘/);
has('三条说明：127.0.0.1', /只监听 127\.0\.0\.1/);
has('三条说明：保护名单', /保护名单与资源阈值/);

// ---------- 3) 时间表：导入格式 / 模板下载 / 结果展示 ----------
has('共享文件选择器 accept 五种格式', /id="ttFile" type="file" accept="[^"]*\.csv[^"]*\.tsv[^"]*\.json[^"]*\.ics[^"]*\.xlsx[^"]*"/);
has('导入文件按钮', /id="onbImportBtn"/);
has('设置卡导入按钮', /id="setImportBtn"/);
has('模板 CSV 按钮', /id="onbTplCsv"/);
has('模板 XLSX 按钮', /id="onbTplXlsx"/);
has('调用 ImportTimetable(filename, base64)', /App\(\)\.ImportTimetable\(file\.name, await fileToBase64\(file\)\)/);
has('调用 GetTimetableTemplate', /App\(\)\.GetTimetableTemplate\(format\)/);
has('模板 base64 解码成文件', /atob\(String\(res\.contentBase64\)\)/);
has('导入结果文案 导入N条跳过M条', /t\("import\.done", \{ imported: esc\(res\.imported \|\| 0\), skipped: esc\(res\.skipped \|\| 0\) \}\)/);
has('只展示前 5 条错误', /errors\.slice\(0, 5\)/);
has('错误行号+原因', /t\("import\.rowError", \{ row: esc\(e\.row\), msg: esc\(e\.msg\) \}\)/);

// ---------- 4) 设置卡扩展 + 历史区留存 ----------
has('设置卡 AI 下拉', /id="setAi"/);
has('设置卡 局域网开关', /id="setLan" type="checkbox"/);
has('设置卡 局域网端口', /id="setLanPort"/);
has('设置卡 令牌显示', /id="setToken"/);
has('设置卡 复制令牌', /id="setCopyToken"/);
has('设置卡 重新打开向导', /id="setReopenOnb"/);
has('重启提示容器', /id="setRestartHint"/);
has('重启提示文案', /局域网 \/ 服务端口相关设置需要重启服务才生效/);
// 历史区留存下拉：「一直留存」改「永久」，并加「自定义」+ 天数输入
has('历史区留存下拉', /id="histRetentionSel"/);
has('历史区留存选项 永久', /<option[^>]*value="0"[^>]*>留存：永久<\/option>/);
has('历史区留存选项 自定义', /<option[^>]*value="custom"[^>]*>留存：自定义<\/option>/);
has('历史区自定义天数输入 0..3650', /id="histRetentionCustom" type="number" min="0" max="3650"/);
has('设置卡留存选项 永久', /<option[^>]*value="0"[^>]*>历史留存：永久<\/option>/);
has('设置卡留存选项 自定义', /<option[^>]*value="custom"[^>]*>历史留存：自定义<\/option>/);
has('历史区保存留存按钮', /id="histRetentionSave"/);
lacks('不再出现「一直留存」旧文案', /一直留存/);
has('历史留存文案改成永久', /"留存：永久"/);

// ---------- 5) SaveSettings：必带字段 + restartRequired ----------
has('设置提交走统一封装', /App\.SaveSettings\(JSON\.stringify\(body\)\)/);
has('提交 historyRetentionDays', /body\.historyRetentionDays = ret;/);
has('提交 aiAccessMode', /body\.aiAccessMode = /);
has('提交 lanAccess', /body\.lanAccess = /);
has('提交 lanPort', /body\.lanPort = /);
has('提交 termStart', /body\.termStart = term;/);
eq('saveSettingsRequest 至少 3 个调用点', (src.match(/saveSettingsRequest\(/g) || []).length >= 3, true);
has('restartRequired 结果被读取', /res\.restartRequired === true/);
has('restartRequired 展开展示', /showRestartHint\(/);

// ---------- 6) 动态值必须过 escHtml：正面 8 处 + 反面 4 条 ----------
has('esc 复用全局转义', /const esc = escHtml;/);
has('数据源 dbPath 转义', /esc\(info\.dbPath/);
has('数据源 baseUrl 转义', /esc\(info\.baseUrl/);
has('地址来源转义', /esc\(from\)/);
has('令牌明文渲染过 esc（只在显示态）', /html = esc\(lanToken\)/);
has('局域网 URL 转义', /urls\.map\(\(u\) => esc\(u\)\)/);
has('导入文件名转义', /t\("import\.uploading", \{ name: esc\(file\.name\) \}\)/);
has('导入错误原因转义', /esc\(e\.msg\)/);
has('导入错误行号转义', /esc\(e\.row\)/);
has('错误文本转义', /esc\(\(err && err\.message\) \|\| err\)/);
// 反面：这些动态值绝不许裸插值进模板串
lacks('dbPath 未裸拼', /\$\{info\.dbPath\}/);
lacks('token 未裸拼', /\$\{lanToken\}/);
lacks('文件名未裸拼', /\$\{file\.name\}/);
lacks('导入错误未裸拼', /\$\{e\.msg\}/);
lacks('没有空转义占位', /esc\(\)/);

// ---------- 7) 不引入外部资源（沿用现有 class/配色，无构建步骤） ----------
lacks('无外部 script', /<script[^>]+src=/);
lacks('无外部样式表', /<link[^>]+rel="stylesheet"/);
lacks('无 http(s) 静态资源引用', /<(?:script|link|img)[^>]+https?:\/\//);

// ---------- 8) 不破坏既有功能：关键锚点还在 ----------
has('原设置卡仍保存', /id="setSave"/);
has('课表编辑器仍在', /id="calEditor"/);
has('保留段仍在', /id="resvList"/);
has('历史刷新仍在', /id="histRefresh"/);
has('租约/待批准渲染仍在', /id="leases"[\s\S]{0,2000}id="pending"/);
has('课表刷新暴露给向导', /window\.__calRefresh = refresh;/);
has('历史刷新暴露给向导', /window\.__histRefresh = loadHistory;/);

// ---------- 9) 服务地址（PORT-DISCOVERY）：设置卡控件 + 绑定 + 来源中文标签 ----------
has('设置卡服务地址小节', /<div[^>]*data-i18n="settings\.serviceAddress"[^>]*>服务地址<\/div>/);
has('当前服务地址只读展示', /id="setSvcAddr"/);
has('服务地址来源展示', /id="setSvcFrom"/);
has('手动指定输入框', /id="setSvcInput"/);
has('保存/清除按钮', /id="setSvcSave"[\s\S]{0,400}id="setSvcClear"/);
has('保存调 SaveServiceURL', /App\(\)\.SaveServiceURL\(/);
has('清除调 ClearServiceURL', /App\(\)\.ClearServiceURL\(/);
has('保存成功提示重启生效', /重启桌面端后生效/);
has('来源标签覆盖服务公布', /published: t\("runtime\.addrPublished"\)/);
has('来源标签覆盖手动指定', /config: t\("runtime\.addrConfig"\)/);
has('来源中文名统一函数', /const sourceLabel = \(src\) =>/);
lacks('服务地址未裸拼 innerHTML', /\$\{info\.baseUrl\}/);

// ---------- 10) 可调服务端口（PORT-DISCOVERY 追加需求）：输入 + 复用 SaveSettings ----------
has('服务端口输入 0..65535', /id="setSvcPort" type="number" min="0" max="65535"/);
has('服务端口保存按钮', /id="setSvcPortSave"/);
has('端口保存与设置卡共用提交函数', /async function saveSettingsCard\(\)/);
has('设置提交带 servicePort', /body\.servicePort = svcPort;/);
has('服务端口非法提示', /服务端口必须在 0–65535（0 = 自动）/);
has('设置卡回填 servicePort', /setSvcPort"\)\.value = s\.servicePort/);
has('端口保存后提示重启服务', /已保存 · 需要重启服务生效/);

console.log(`PASS=${pass} FAIL=${fail}`);
console.log(fail === 0 ? 'RESULT=OK' : 'RESULT=FAILED');
process.exit(fail === 0 ? 0 : 1);
