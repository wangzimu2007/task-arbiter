// T18 桌面主题 / 背景 / 更新检查回归测试。
// 仿 ui.test.js / agenda.test.js：只读本树的成品 dist/index.html。
//
// 两块：
//   1) 用 vm 把「UI 纯函数」区块原样抽出来跑断言 —— 7 套主题预设表 / 强调色归一与派生 /
//      背景参数 clamp / 内置纹理表 / 更新版本比较（纯函数，覆盖 -dev 与非法版本）。
//   2) 源码文本断言：设置抽屉里主题 / 背景 / 更新控件存在且位置正确、动态文本过 escHtml、
//      没有外部字体/图片资源、更新只提示不自动下载安装、既有 7 组抽屉不回退。
// 跑法：node theme.test.js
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
const find = (re) => { const m = re.exec(src); return m ? m[0] : ''; };

// ---------- 1) 抽出「UI 纯函数」区块在 vm 里跑 ----------
const START = 'const $ = (id) =>';
const END = '// ---------- UI 纯函数（结束）----------';
const from = src.indexOf(START);
const to = src.indexOf(END, from);
if (from < 0 || to < 0 || to <= from) { console.error('EXTRACT_FAIL'); process.exit(1); }
const chunk = src.slice(from, to) +
  '\n;globalThis.__theme = { THEME_PRESETS, THEME_IDS, DEFAULT_THEME, DEFAULT_ACCENT,' +
  ' BG_TEXTURES, BG_TEXTURE_IDS, BG_MODES, UPDATE_SOURCES, DESK_BG_DEFAULT_TEXTURE,' +
  ' clampOpacity, clampBlur, isHexColor, normalizeAccent, hexToRgb, rgbaFromHex, accentInk,' +
  ' normalizeDeskPrefs, parseVersionParts, cmpVersion, versionIsNewer };';
const ctx = vm.createContext({ Math, String, Number, Array, Object, JSON, Date, RegExp, isFinite, Set });
vm.runInContext(chunk, ctx);
const u = ctx.__theme;
if (!u) { console.error('NO_EXPORTS'); process.exit(1); }

// WCAG 相对亮度 / 对比度（主题可读性用，和 harness 场景里的算法一致）
function lin(v) { v /= 255; return v <= 0.03928 ? v / 12.92 : Math.pow((v + 0.055) / 1.055, 2.4); }
function lum(hex) {
  const n = parseInt(String(hex).slice(1), 16);
  return 0.2126 * lin((n >> 16) & 255) + 0.7152 * lin((n >> 8) & 255) + 0.0722 * lin(n & 255);
}
function contrast(a, b) {
  const x = lum(a), y = lum(b);
  return (Math.max(x, y) + 0.05) / (Math.min(x, y) + 0.05);
}

// ---------- 2) 主题预设表：7 套，每套变量齐全、深底浅字可读 ----------
const THEME_KEYS = ['paper', 'card', 'ink', 'muted', 'line', 'accent', 'free', 'busy'];
const THEME_ORDER = ['paper', 'dark', 'morandi', 'indigo', 'forest', 'amber', 'mono'];
eq('主题预设 7 套', u.THEME_PRESETS.length, 7);
eq('主题 id 齐全且顺序固定', u.THEME_IDS, THEME_ORDER);
eq('主题中文名', u.THEME_PRESETS.map((t) => t.label), ['纸白', '深色', '莫兰迪', '靛蓝', '森绿', '暖橙', '极简黑白']);
eq('默认主题 = 纸白', u.DEFAULT_THEME, 'paper');
u.THEME_PRESETS.forEach((t) => {
  eq(`主题 ${t.id} 变量键齐全`, Object.keys(t.vars).sort(), THEME_KEYS.slice().sort());
  const bad = Object.keys(t.vars).filter((k) => !/^#[0-9a-fA-F]{6}$/.test(t.vars[k]));
  eq(`主题 ${t.id} 变量都是 6 位十六进制`, bad, []);
  eq(`主题 ${t.id} 正文对比度 ≥ 7`, contrast(t.vars.ink, t.vars.paper) >= 7, true);
  eq(`主题 ${t.id} 次要文字对比度 ≥ 4.5`, contrast(t.vars.muted, t.vars.paper) >= 4.5, true);
  eq(`主题 ${t.id} 强调色与卡片有区分度`, t.vars.accent !== t.vars.card, true);
});
// 深色主题必须是深底浅字（不是只改个名字）
const darkVars = u.THEME_PRESETS.find((t) => t.id === 'dark').vars;
eq('深色主题底色很暗（亮度 < 0.05）', lum(darkVars.paper) < 0.05, true);
eq('深色主题正文很亮（亮度 > 0.6）', lum(darkVars.ink) > 0.6, true);
const lightThemes = u.THEME_PRESETS.filter((t) => t.id !== 'dark');
eq('非深色主题都是浅底（亮度 > 0.8）', lightThemes.every((t) => lum(t.vars.paper) > 0.8), true);

// 每套主题在 CSS 里都有对应的变量块，且 8 个核心变量都定义（不只是 JS 表里写写）
THEME_ORDER.forEach((id) => {
  const m = new RegExp('html\\[data-theme="' + id + '"\\]\\s*\\{([\\s\\S]*?)\\}').exec(src);
  eq(`CSS 有 html[data-theme="${id}"] 变量块`, !!m, true);
  const block = m ? m[1] : '';
  const missing = THEME_KEYS.filter((k) => block.indexOf('--' + k + ':') < 0);
  eq(`CSS ${id} 块变量齐全`, missing, []);
});

// ---------- 3) 自定义强调色：归一 / 派生 / 覆盖逻辑 ----------
eq('默认强调色 #c93b3b', u.DEFAULT_ACCENT, '#c93b3b');
eq('normalizeAccent 3 位展开', u.normalizeAccent('#ABC'), '#aabbcc');
eq('normalizeAccent 小写 + 去空白', u.normalizeAccent(' #FFF '), '#ffffff');
eq('normalizeAccent 6 位原样', u.normalizeAccent('#12ab34'), '#12ab34');
eq('normalizeAccent 非法 → 空串', u.normalizeAccent('red'), '');
eq('normalizeAccent 5 位非法 → 空串', u.normalizeAccent('#12345'), '');
eq('isHexColor 合法', u.isHexColor('#abc'), true);
eq('isHexColor 缺 # 非法', u.isHexColor('abc'), false);
eq('hexToRgb 拆分', u.hexToRgb('#1a7f37'), { r: 26, g: 127, b: 55 });
eq('hexToRgb 非法 → null', u.hexToRgb('nope'), null);
eq('rgbaFromHex 派生淡底', u.rgbaFromHex('#1a7f37', 0.1), 'rgba(26, 127, 55, 0.1)');
eq('rgbaFromHex alpha 夹紧', u.rgbaFromHex('#1a7f37', 5), 'rgba(26, 127, 55, 1)');
eq('accentInk 深色强调 → 白字', u.accentInk('#1a7f37'), '#ffffff');
eq('accentInk 浅色强调 → 近黑字', u.accentInk('#ffffff'), '#12161d');
eq('accentInk 非法 → 白字', u.accentInk('bad'), '#ffffff');
// 偏好归一：accent 覆盖（非法回默认 / 合法小写保留）
eq('偏好：自定义 accent 归一', u.normalizeDeskPrefs({ accent: '#ABC' }).accent, '#aabbcc');
eq('偏好：非法 accent 回默认', u.normalizeDeskPrefs({ accent: 'red' }).accent, '#c93b3b');
eq('偏好：默认主题纸白', u.normalizeDeskPrefs({}).theme, 'paper');
eq('偏好：非法主题回默认', u.normalizeDeskPrefs({ theme: 'neon' }).theme, 'paper');
eq('偏好：合法主题保留', u.normalizeDeskPrefs({ theme: 'dark' }).theme, 'dark');
// 覆盖逻辑源码：默认强调色时清掉内联变量（让主题自己的 accent 生效），自定义时才写内联
has('默认 accent 走 removeProperty（跟随主题）', /style\.removeProperty\("--accent"\)/);
has('自定义 accent 走 setProperty("--accent")', /style\.setProperty\("--accent", p\.accent\)/);
has('强调色派生 --accent-soft', /--accent-soft", rgbaFromHex\(p\.accent, 0\.1\)/);
has('设置抽屉有 color 选择器', /id="setAccent" type="color"/);
has('设置抽屉有「恢复默认」按钮', /id="setAccentReset"[^>]*>恢复默认</);

// ---------- 4) 背景：三模式 / 4 种内置纹理 / 不透明度与模糊 clamp ----------
eq('背景三模式', u.BG_MODES, ['none', 'texture', 'image']);
eq('内置纹理 ≥ 4 种', u.BG_TEXTURES.length >= 4, true);
eq('内置纹理 id', u.BG_TEXTURES.map((t) => t.id), ['dots', 'grid', 'diagonal', 'aurora']);
eq('内置纹理 id 不重复', new Set(u.BG_TEXTURE_IDS).size, u.BG_TEXTURE_IDS.length);
eq('内置纹理都有中文名', u.BG_TEXTURES.every((t) => String(t.label).length > 0), true);
eq('内置纹理都是纯 CSS 渐变（无外部图片）', u.BG_TEXTURES.every((t) => /gradient/.test(t.css) && !/url\(/.test(t.css)), true);
eq('内置纹理互斥默认（纹理与图片只留一个）', u.normalizeDeskPrefs({ backgroundMode: 'texture', backgroundImage: 'bg-1.png' }).backgroundImage, '');
eq('图片模式保留文件名', u.normalizeDeskPrefs({ backgroundMode: 'image', backgroundImage: 'bg-1.png' }).backgroundImage, 'bg-1.png');
eq('默认背景模式无', u.normalizeDeskPrefs({}).backgroundMode, 'none');
eq('默认不透明度 35%', u.normalizeDeskPrefs({}).backgroundOpacity, 35);
eq('默认模糊 0px', u.normalizeDeskPrefs({}).backgroundBlur, 0);
eq('clampOpacity 下限', u.clampOpacity(-5), 0);
eq('clampOpacity 上限', u.clampOpacity(150), 100);
eq('clampOpacity 字符串数字', u.clampOpacity('60'), 60);
eq('clampOpacity 小数四舍五入', u.clampOpacity(35.6), 36);
eq('clampOpacity NaN 回 0', u.clampOpacity('x'), 0);
eq('clampBlur 下限', u.clampBlur(-1), 0);
eq('clampBlur 上限', u.clampBlur(21), 20);
eq('clampBlur 合法值', u.clampBlur('8'), 8);
eq('clampBlur NaN 回 0', u.clampBlur(undefined), 0);
eq('偏好读入时 clamp 越界值', u.normalizeDeskPrefs({ backgroundOpacity: 150, backgroundBlur: -2 }), Object.assign(
  u.normalizeDeskPrefs({}), { backgroundOpacity: 100, backgroundBlur: 0 }
));
// 源码：背景层用 body 伪元素 + 半透明纸色遮罩，且不透明度/模糊走变量
has('背景层 body::before', /body::before\s*\{/);
has('可读性遮罩 body::after', /body::after\s*\{/);
has('背景 opacity 用变量', /opacity: var\(--bg-opacity, \.35\)/);
has('背景 blur 用变量', /filter: blur\(var\(--bg-blur, 0px\)\)/);
has('三种背景模式输入', /name="bgMode" value="none"[\s\S]{0,120}name="bgMode" value="texture"[\s\S]{0,120}name="bgMode" value="image"/);
has('纹理缩略图容器', /id="bgTexGrid"/);
has('导入 / 清除背景按钮', /id="bgImportBtn"[\s\S]{0,200}id="bgClearBtn"/);
has('不透明度滑块 0–100', /id="bgOpacity" type="range" min="0" max="100"/);
has('模糊滑块 0–20', /id="bgBlur" type="range" min="0" max="20"/);
has('图片落盘位置在注释/文案里说明', /%LOCALAPPDATA%\\arbiter\\backgrounds/);

// ---------- 5) 版本比较（与 Go 同规则）：-dev / v 前缀 / 非法版本 ----------
eq('parseVersionParts 基本', u.parseVersionParts('1.2.3'), [1, 2, 3]);
eq('parseVersionParts 去 v 前缀', u.parseVersionParts('v1.2.3'), [1, 2, 3]);
eq('parseVersionParts 去 -dev 后缀', u.parseVersionParts('1.2.3-dev'), [1, 2, 3]);
eq('parseVersionParts 去 +build', u.parseVersionParts('1.2.3+build.5'), [1, 2, 3]);
eq('parseVersionParts 非法 → null', u.parseVersionParts('abc'), null);
eq('parseVersionParts 空 → null', u.parseVersionParts(''), null);
eq('cmpVersion v1.2.3 < 1.2.4', u.cmpVersion('v1.2.3', '1.2.4'), -1);
eq('cmpVersion 1.2.4 > 1.2.3', u.cmpVersion('1.2.4', '1.2.3'), 1);
eq('cmpVersion 同版本 = 0', u.cmpVersion('v1.2.3', '1.2.3'), 0);
eq('cmpVersion -dev 与正式版同数字 = 0', u.cmpVersion('1.2.3-dev', '1.2.3'), 0);
eq('cmpVersion 1.2 = 1.2.0', u.cmpVersion('1.2', '1.2.0'), 0);
eq('cmpVersion 跨大版本', u.cmpVersion('2.0.0', '1.9.9'), 1);
eq('cmpVersion 非法版本 → null', u.cmpVersion('abc', '1.0.0'), null);
eq('cmpVersion 含字母段 → null', u.cmpVersion('1.2.x', '1.2.3'), null);
eq('cmpVersion 空串 → null', u.cmpVersion('', '1.0.0'), null);
eq('cmpVersion 段数过多 → null', u.cmpVersion('1.2.3.4.5', '1.0.0'), null);
eq('versionIsNewer 0.0.1-dev → 0.0.2', u.versionIsNewer('0.0.1-dev', '0.0.2'), true);
eq('versionIsNewer 同数字（-dev）不更新', u.versionIsNewer('0.0.1-dev', '0.0.1'), false);
eq('versionIsNewer 降级不算更新', u.versionIsNewer('2.0.0', '1.0.0'), false);
eq('versionIsNewer 非法版本不提示', u.versionIsNewer('1.0.0', 'not-a-version'), false);
eq('更新源三态', u.UPDATE_SOURCES, ['none', 'github', 'custom']);
eq('偏好：更新源默认 none', u.normalizeDeskPrefs({}).updateSource, 'none');
eq('偏好：更新源保留 github', u.normalizeDeskPrefs({ updateSource: 'github' }).updateSource, 'github');
eq('偏好：非法更新源回 none', u.normalizeDeskPrefs({ updateSource: 'ftp' }).updateSource, 'none');

// ---------- 6) 源码：设置抽屉里的主题 / 背景 / 更新控件存在且位置正确 ----------
const iGeneral = src.indexOf('id="setPaneGeneral"');
const iThemeGrid = src.indexOf('id="themeGrid"');
const iBgCard = src.indexOf('id="setBackgroundCard"');
const iCalendarPane = src.indexOf('id="setPaneCalendar"');
eq('主题选择器在「常规」组顶部（在界面缩放/背景之前）', iGeneral > 0 && iThemeGrid > iGeneral && iThemeGrid < iBgCard, true);
eq('背景卡片也在「常规」组内', iBgCard > iThemeGrid && iBgCard < iCalendarPane, true);
const iAbout = src.indexOf('id="setPaneAbout"');
const iUpdateCard = src.indexOf('id="setUpdateCard"');
eq('更新设置在「关于与更新」组内', iUpdateCard > iAbout && iUpdateCard < src.indexOf('id="setDrawerCancel"'), true);
has('更新源选择（未配置/GitHub/自定义）', /id="setUpdateSource"[\s\S]{0,400}<option[^>]*value="none"[^>]*>未配置<\/option>[\s\S]{0,240}<option[^>]*value="github"[^>]*>GitHub Release<\/option>[\s\S]{0,240}<option[^>]*value="custom"[^>]*>自定义 manifest URL<\/option>/);
has('GitHub owner/repo 输入', /id="setGhOwner"[\s\S]{0,400}id="setGhRepo"/);
has('自定义 manifest URL 输入', /id="setManifestURL"/);
has('启动时检查更新开关（默认关）', /id="setUpdateCheckEnabled" type="checkbox"/);
has('检查更新按钮', /id="setUpdateCheckBtn"/);
has('更新结果 / notes 容器', /id="setUpdateResult"[\s\S]{0,200}id="setUpdateNotes"/);
has('顶部更新横幅', /id="updateBanner"/);
eq('横幅「去下载」链接新窗口 + noopener', /id="updateBannerLink"[^>]*target="_blank"[^>]*rel="noopener noreferrer"/.test(src), true);
has('横幅不自动下载说明文案', /绝不自动下载/);
eq('设置抽屉仍有 7 组导航', count(/data-setgroup="/g), 7);
eq('设置抽屉仍有 7 个面板', count(/class="set-pane[^"]*" id="setPane/g), 7);

// ---------- 7) 动态文本转义 & 安全（所有新 UI 走 escHtml / textContent） ----------
has('主题色块预览过 esc', /esc\(p\.vars\.card\)/);
has('主题名过 esc', /esc\(t\("theme\." \+ p\.id\)\)/);
has('纹理预览过 esc', /esc\(p\.css\)/);
has('更新版本号过 esc', /esc\(res\.latestVersion\)/);
has('更新说明过 esc（详情 HTML）', /esc\(url\)/);
has('横幅文案用 textContent（纯文本节点）', /text\.textContent = t\("update\.bannerNewVer"/);
has('横幅链接只接受 http(s)', /\/\^https\?:\\\/\\\/\/i\.test\(url\)/);
lacks('没有把偏好 JSON 直接 innerHTML', /innerHTML\s*=\s*[^;]*deskPrefs/);
// 更新检查绝不自动下载/安装：没有自动跳转、没有 window.open、没有下载调用
lacks('没有自动改 location 跳转', /location\.(href|assign|replace)\s*=/);
eq('没有自动 window.open（仅 T73 外链点击处理器允许 1 处）',
  src.split('\n').filter((line) => /window\.open\(/.test(line) && !/^\s*\/\//.test(line)).length <= 1 &&
  /T73：外部链接一律交给系统浏览器/.test(src), true);
lacks('没有自动点击下载链接', /updateBannerLink\.click\(\)/);
lacks('没有下载/安装调用', /(AutoUpdater|autoupdate|downloadFile|DownloadAndInstall)/);

// ---------- 8) 不引入外部字体/图片/JS（零依赖、零外部资源） ----------
lacks('无外链 script', /<script[^>]+src=/);
lacks('无外部样式表', /<link[^>]+rel="stylesheet"/);
// T25 起允许本地 PWA 资源（manifest / 图标），但必须相对路径、不能是外链；
// 这条断言从「没有任何 link」放宽成「没有任何外部 link」，语义仍是零外部依赖。
lacks('无外部 <link>（http(s) 或协议相对）', /<link\b[^>]*href="(?:https?:)?\/\//);
eq('所有 <link> 都指向本地相对资源', (src.match(/<link\b[^>]*>/g) || []).every((tag) => /href="\.\//.test(tag)), true);
lacks('无 @import', /@import/);
lacks('无 @font-face（只用系统字体）', /@font-face/);
lacks('无 Google Fonts', /fonts\.(googleapis|gstatic)/);
lacks('无 <img> 外链', /<img\b[^>]*src=["']https?:/i);
lacks('无 CSS 外链背景图', /url\(\s*["']?https?:/i);
lacks('无 React/Vue/CDN 依赖', /react|vue\.js|cdn\./i);
// 主题预设表本身也不该带外部资源
eq('主题预设表只有颜色变量', u.THEME_PRESETS.every((t) => Object.keys(t).every((k) => ['id', 'label', 'vars'].includes(k))), true);
// 背景参数默认值在 UI 控件上也是 35% / 0px
has('不透明度控件默认值 35', /id="bgOpacity" type="range" min="0" max="100" step="1" value="35"/);

// ---------- 9) Go 绑定清单（只增不改，不动既有 SaveCalendar 等） ----------
['GetUIPrefs', 'SaveUIPrefs', 'ImportBackgroundImage', 'ClearBackgroundImage', 'GetBackgroundImageDataURL', 'CheckUpdate'].forEach((name) => {
  has(`前端调用了 ${name}`, new RegExp('AppBridge\\(\\)\\.' + name + '\\('));
});
has('既有服务端设置保存没被替换', /\.SaveSettings\(JSON\.stringify\(body\)\)/);

console.log(`PASS=${pass} FAIL=${fail}`);
console.log(fail === 0 ? 'RESULT=OK' : 'RESULT=FAILED');
process.exit(fail === 0 ? 0 : 1);
