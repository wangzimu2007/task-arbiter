// T19 安全档位预设前端回归测试。
// 仿 ui.test.js / theme.test.js：只读本树的成品 dist/index.html，不需要浏览器。
//
// 两块：
//   1) vm 抽出「UI 纯函数」区块跑断言 —— 兜底档位表（6 张卡片 = 5 档 + 自定义显示态）、
//      slug→中文名、当前设置→预设匹配、风险说明文案、二次确认分级、自定义（原为 X）文案。
//   2) 源码文本断言 —— 设置抽屉「访问与安全」里的预设卡片区 / 风险说明表 / 二次确认 /
//      ApplySecurityPreset 调用 / 手动改单项后切自定义 / 动态文本过 escHtml / 既有 7 组不回退。
// 跑法：node presets.test.js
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
const count = (re) => (src.match(re) || []).length;

// ---------- 1) 抽出「UI 纯函数」区块在 vm 里跑 ----------
const START = 'const $ = (id) =>';
const END = '// ---------- UI 纯函数（结束）----------';
const from = src.indexOf(START);
const to = src.indexOf(END, from);
if (from < 0 || to < 0 || to <= from) { console.error('EXTRACT_FAIL'); process.exit(1); }
const chunk = src.slice(from, to) +
  '\n;globalThis.__presets = { SECURITY_PRESET_FALLBACK, SECURITY_PRESET_CUSTOM, SECURITY_PRESET_NAMES,' +
  ' SECURITY_RISK_ROWS, aiModeNorm, securityPresetList, securityPresetBySlug, securityPresetLabel,' +
  ' matchSecurityPreset, securityCustomNote, securityConfirmSpec };';
const ctx = vm.createContext({ Math, String, Number, Array, Object, JSON, Date, RegExp, isFinite, Set });
vm.runInContext(chunk, ctx);
const u = ctx.__presets;
if (!u) { console.error('NO_EXPORTS'); process.exit(1); }

// ---------- 2) 档位表：5 个可应用档位 + 自定义显示态 = 6 张卡片 ----------
const WANT_SLUGS = ['local-readonly', 'local-write', 'offline', 'lan-readonly', 'lan-write'];
eq('兜底档位表 5 个可应用档位', u.SECURITY_PRESET_FALLBACK.length, 5);
eq('档位 slug 顺序固定', u.SECURITY_PRESET_NAMES, WANT_SLUGS);
eq('自定义显示态 = 第 6 张卡片', u.SECURITY_PRESET_CUSTOM.name, 'custom');
eq('6 张卡片 = 5 档 + 自定义', u.SECURITY_PRESET_NAMES.length + 1, 6);
u.SECURITY_PRESET_FALLBACK.forEach((p) => {
  eq(`档位 ${p.name} 中文名非空`, typeof p.label === 'string' && p.label.length > 0, true);
  eq(`档位 ${p.name} 一句话说明非空`, typeof p.description === 'string' && p.description.length > 0, true);
  eq(`档位 ${p.name} 风险文案非空`, typeof p.risk === 'string' && p.risk.length > 0, true);
  eq(`档位 ${p.name} 模式合法`, ['readonly', 'readwrite', 'off'].indexOf(p.aiAccessMode) >= 0, true);
  eq(`档位 ${p.name} 风险等级合法`, ['low', 'medium', 'high'].indexOf(p.danger) >= 0, true);
});
// 高风险 = 需要二次确认（A 类 offline + D/D+ 类 lan-*）
const needConfirm = u.SECURITY_PRESET_FALLBACK.filter((p) => p.requiresConfirm).map((p) => p.name);
eq('需要二次确认的档位 = offline / lan-readonly / lan-write', needConfirm, ['offline', 'lan-readonly', 'lan-write']);
eq('需要确认的档位都是高风险', u.SECURITY_PRESET_FALLBACK.filter((p) => p.requiresConfirm).every((p) => p.danger === 'high'), true);
// 三个开关的语义与后端表一致（每档固定组合，不出现重复三元组）
const triples = u.SECURITY_PRESET_FALLBACK.map((p) => [p.aiAccessMode, p.localAuthRequired, p.lanAccess].join('|'));
eq('5 档三元组两两不同', new Set(triples).size, 5);

// ---------- 3) slug → 中文名 ----------
eq('local-readonly 中文名', u.securityPresetLabel('local-readonly'), '本机只读（推荐）');
eq('local-write 中文名', u.securityPresetLabel('local-write'), '本机可写');
eq('offline 中文名', u.securityPresetLabel('offline'), '离线最严');
eq('lan-readonly 中文名', u.securityPresetLabel('lan-readonly'), '局域网只读共享');
eq('lan-write 中文名', u.securityPresetLabel('lan-write'), '局域网可写共享');
eq('未知 slug → 自定义', u.securityPresetLabel('bogus'), '自定义');
eq('custom → 自定义', u.securityPresetLabel('custom'), '自定义');
eq('null slug → 自定义', u.securityPresetLabel(null), '自定义');
eq('securityPresetBySlug 命中', !!u.securityPresetBySlug('offline', null), true);
eq('securityPresetBySlug custom 不命中', u.securityPresetBySlug('custom', null), null);
eq('securityPresetList 空数组 → 兜底表', u.securityPresetList([]).length, 5);

// ---------- 4) 当前设置 → 预设匹配（三种典型组合 + 不匹配） ----------
eq('默认空设置（空串=readonly）→ 本机只读', u.matchSecurityPreset({}), 'local-readonly');
eq('readwrite → 本机可写', u.matchSecurityPreset({ aiAccessMode: 'readwrite' }), 'local-write');
eq('off + 严格模式 → 离线最严', u.matchSecurityPreset({ aiAccessMode: 'off', localAuthRequired: true }), 'offline');
eq('readonly+严格+局域网 → 局域网只读', u.matchSecurityPreset({ aiAccessMode: 'readonly', localAuthRequired: true, lanAccess: true }), 'lan-readonly');
eq('readwrite+严格+局域网 → 局域网可写', u.matchSecurityPreset({ aiAccessMode: 'readwrite', localAuthRequired: true, lanAccess: true }), 'lan-write');
eq('readonly + 局域网但未严格 → 不匹配（自定义）', u.matchSecurityPreset({ aiAccessMode: 'readonly', lanAccess: true }), 'custom');
eq('lanPort 不参与匹配', u.matchSecurityPreset({ aiAccessMode: 'readwrite', lanPort: 19999 }), 'local-write');
eq('未知模式按 readonly 归一', u.matchSecurityPreset({ aiAccessMode: 'wat' }), 'local-readonly');
eq('后端表优先于兜底表', u.matchSecurityPreset({ aiAccessMode: 'off', localAuthRequired: true }, [
  { name: 'offline', label: 'X', aiAccessMode: 'off', localAuthRequired: true, lanAccess: false },
]), 'offline');

// ---------- 5) 风险说明：只读 ≠ 防外泄 / 带走 / off 才是防看 ----------
eq('风险说明表 3 条', u.SECURITY_RISK_ROWS.length, 3);
const riskText = u.SECURITY_RISK_ROWS.map((r) => r.key + '：' + r.text).join('\n');
eq('风险表含「只读 ≠ 防外泄」', /只读\s*≠\s*防外泄/.test(riskText), true);
eq('风险表写明「能读就能被带走」', riskText.indexOf('能读就能被带走') >= 0, true);
eq('风险表写明只有 off 才是防看', /off.*防看|防看.*off/.test(riskText), true);
eq('风险表解释严格模式不等于加密', riskText.indexOf('严格模式') >= 0 && riskText.indexOf('加密') >= 0, true);
eq('风险表解释局域网同网段可达', riskText.indexOf('局域网') >= 0 && riskText.indexOf('同网段') >= 0, true);

// ---------- 6) 二次确认分级（高风险写清后果，普通给一般确认） ----------
const specOffline = u.securityConfirmSpec(u.securityPresetBySlug('offline'));
eq('offline 确认：标为高风险', specOffline.danger, true);
eq('offline 确认标题含「高风险档位」', /高风险档位/.test(specOffline.title), true);
eq('offline 确认正文写清「代理完全禁止」', /AI 代理将完全禁止/.test(specOffline.body), true);
eq('offline 确认正文写清「本机也要令牌」', /严格模式/.test(specOffline.body), true);
eq('offline 确认正文写清「局域网保持关闭」', /局域网保持关闭/.test(specOffline.body), true);
eq('offline 确认按钮文案「确认切换」', specOffline.okText, '确认切换');
const specLanR = u.securityConfirmSpec(u.securityPresetBySlug('lan-readonly'));
eq('lan-readonly 确认：标为高风险', specLanR.danger, true);
eq('lan-readonly 确认正文写清「开放局域网」', /局域网访问将打开/.test(specLanR.body), true);
eq('lan-readonly 确认正文写清「需要重启」', /重启/.test(specLanR.body), true);
const specLanW = u.securityConfirmSpec(u.securityPresetBySlug('lan-write'));
eq('lan-write 确认正文写清「可读写」', /可读写/.test(specLanW.body), true);
const specLocalR = u.securityConfirmSpec(u.securityPresetBySlug('local-readonly'));
eq('local-readonly 确认：不是高风险', specLocalR.danger, false);
eq('local-readonly 确认标题不带「高风险」', /高风险/.test(specLocalR.title), false);
eq('local-readonly 确认正文写清「只能读」', /只能读/.test(specLocalR.body), true);
eq('一般档位按钮文案「切换」', specLocalR.okText, '切换');
const specLocalW = u.securityConfirmSpec(u.securityPresetBySlug('local-write'));
eq('local-write 确认：不是高风险', specLocalW.danger, false);
eq('local-write 确认正文写清「可读写」', /可读写/.test(specLocalW.body), true);
eq('securityConfirmSpec(null) → null', u.securityConfirmSpec(null), null);

// ---------- 7) 手动改单项 → 自定义（原为 X）/ 无历史 → 自定义（当前组合） ----------
eq('原为 offline', u.securityCustomNote('offline'), '自定义（原为 离线最严）');
eq('原为 local-readonly', u.securityCustomNote('local-readonly'), '自定义（原为 本机只读（推荐））');
eq('没有原档位 → 自定义（当前组合）', u.securityCustomNote('custom'), '自定义（当前组合）');
eq('未知原档位 → 自定义（当前组合）', u.securityCustomNote('bogus'), '自定义（当前组合）');
eq('空原档位 → 自定义（当前组合）', u.securityCustomNote(null), '自定义（当前组合）');

// ---------- 8) 源码断言：DOM 结构 / 交互接线 / 转义 ----------
has('访问与安全面板仍在', /id="setPaneAccess"[^>]*data-pane="access"/);
has('预设卡片容器 #presetGrid', /id="presetGrid"/);
has('风险说明表 tbody #riskTableBody', /id="riskTableBody"/);
has('当前档位行 #presetCurrent', /id="presetCurrent"/);
has('预设提示 #presetMsg', /id="presetMsg"/);
eq('设置抽屉仍是 7 组导航', count(/data-setgroup="/g), 7);
eq('设置抽屉仍是 7 个内容面板', count(/class="set-pane[\s"]/g), 7);

has('前端从后端拉档位表（GetSecurityPresets）', /App\(\)\.GetSecurityPresets\(\)/);
has('前端调后端应用档位（ApplySecurityPreset）', /App\(\)\.ApplySecurityPreset\(/);
has('应用时带上 name + confirm', /name:\s*p\.name,\s*confirm:\s*true/);
has('二次确认走应用内确认框 askConfirm', /askConfirm\(spec\.title,\s*spec\.body,\s*spec\.okText\)/);
has('卡片数据来自 data-preset', /data-preset="/);
has('6 张卡片由档位表 + 自定义态生成', /renderSecurityPresets/);
has('高风险档位带「需确认」标签', /需确认/);
has('手动改单项后切自定义（原为 X）', /onAccessControlChanged/);
has('监听 AI 档位/严格模式/局域网三个控件', /\["setAi",\s*"setStrict",\s*"setLan"\]/);
has('restartRequired 时给提示', /需要重启服务才生效/);
has('打开抽屉时加载档位表', /window\.__loadSecurityPresets/);
has('设置回填时同步选择器', /window\.__syncSecurityPresetUI/);
// 动态文本必须过 escHtml：风险表 / 卡片名称 / 说明 / 提示文案都不许裸插
has('风险表文案过 esc', /esc\(t\(r\.keyId \|\| r\.key\)\)/);
has('风险表说明过 esc', /esc\(t\(r\.textId \|\| r\.text\)\)/);
has('卡片名称过 esc', /esc\(securityPresetText\(p, "label"\)\)/);
has('卡片说明过 esc', /esc\(securityPresetText\(p, "description"\)\)/);
has('卡片 title 过 esc', /esc\(securityPresetText\(p, "risk"\)\)/);
has('当前档位文案过 esc', /esc\(label\)/);
has('切换失败详情过 esc', /t\("err\.switchPreset", \{ detail: esc\(res\.detail \|\| res\.error \|\| t\("common\.unknownError"\)\) \}\)/);
// 「自定义」不可点击应用（只是显示态）
has('自定义卡片点击只提示', /name === "custom"/);
// 不碰危险 API：预设交互不直接写 innerHTML 未转义值（模板里的静态标签除外）
lacks('预设区没有 eval', /eval\(/);
// 既有能力不回退：主题 / 背景 / 更新检查仍在
has('主题网格仍在', /id="themeGrid"/);
has('更新检查仍在', /id="setUpdateCheckBtn"/);
has('局域网令牌仍在', /id="setToken"/);

// ---------- 输出 ----------
console.log(`presets.test.js: ${pass} passed, ${fail} failed`);
if (fail > 0) process.exit(1);
