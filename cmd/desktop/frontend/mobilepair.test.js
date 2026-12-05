// D1 手机配对（桌面端一次性码）前端回归测试 —— 仿 foreign.test.js：只读本树的成品 dist/index.html。
//
// 只做静态断言：卡片/绑定调用/分组显示/清除语义/无第三方依赖/无持久化都靠源码结构钉住；
// 交互路径由 tools/run-scenarios.mjs 的 d1-mobile-pairing 场景在 headless Edge 里点真 DOM。
//
// 安全边界（对应 BRIEF/SPEC）：
//   · 只调桌面绑定 App.IssueMobilePairing（服务端做完整桌面身份链校验），前端不自己生成码；
//   · 码只在本页内存 + 文本节点出现，不写 localStorage / 不发 HTTP / 不引二维码或 CDN；
//   · 关闭设置抽屉即清除界面与内存中的码（一次性码只显示这一次）。
const fs = require('fs');
const path = require('path');

// 按脚本自身位置找 index.html：worktree 分支里必须测本树的源码。
const file = path.join(__dirname, 'dist', 'index.html');
const src = fs.readFileSync(file, 'utf8');

let pass = 0, fail = 0;
function eq(name, got, want) {
  const ok = JSON.stringify(got) === JSON.stringify(want);
  if (ok) { pass++; } else { fail++; console.log(`FAIL ${name}: got=${JSON.stringify(got)} want=${JSON.stringify(want)}`); }
}
const has = (name, re) => eq(name, re.test(src), true);

// 抽出 D1 那段抽屉脚本（从本功能注释到 T19 区块），后面只看这段，避免命中别的区块。
const START = '// ---------- D1：手机配对（签发一次性码；只走桌面绑定） ----------';
const END = '// ---------- T19：安全档位预设';
const from = src.indexOf(START);
const to = src.indexOf(END, from);
if (from < 0 || to <= from) {
  console.error('EXTRACT_FAIL');
  process.exit(1);
}
const chunk = src.slice(from, to);
// 反面断言只看代码（去掉 // 注释）：注释里写「不写 localStorage」不该被当成违规代码。
const code = chunk.replace(/\/\/.*$/gm, '');
const hasC = (name, re) => eq(name, re.test(chunk), true);
const hasNotC = (name, re) => eq(name, re.test(code), false);

// ---------- 1) 卡片在「访问与安全」面板里，控件 id 齐全 ----------
const paneStart = src.indexOf('id="setPaneAccess"');
const paneEnd = src.indexOf('id="setPaneNotify"', paneStart);
const pane = paneStart >= 0 && paneEnd > paneStart ? src.slice(paneStart, paneEnd) : '';
has('卡片 id 存在', /id="setCardMobilePair"/);
eq('卡片在访问与安全面板内', /id="setCardMobilePair"/.test(pane), true);
['mobilePairIssue', 'mobilePairCopy', 'mobilePairCode', 'mobilePairExpires', 'mobilePairScopes', 'mobilePairMsg', 'mobilePairCodeRow'].forEach((id) => {
  has('控件 id=' + id, new RegExp('id="' + id + '"'));
});
has('生成按钮是 button', /id="mobilePairIssue"[^>]*type="button"/);
has('复制按钮默认隐藏', /id="mobilePairCopy"[^>]*hidden/);
has('未签发的码/有效期占位是 —', /id="mobilePairCode">—<\/code>/);
has('配对卡有唯一标题锚点', /id="setCardMobilePair">\s*<h5 data-i18n="mobilePair\.title">/);

// ---------- 2) i18n：中英词条都齐（key 出现两次 = zh + en）----------
const KEYS = [
  'mobilePair.title', 'mobilePair.hint', 'mobilePair.issue', 'mobilePair.issueTitle',
  'mobilePair.codeLabel', 'mobilePair.expiresLabel', 'mobilePair.expiresValue',
  'mobilePair.scopesLabel', 'mobilePair.scopeRead', 'mobilePair.scopeApprove',
  'mobilePair.issuing', 'mobilePair.issued', 'mobilePair.issueFailed',
  'mobilePair.bridgeMissing', 'mobilePair.copied',
];
KEYS.forEach((k) => {
  const n = (src.match(new RegExp('"' + k.replace(/\./g, '\\.') + '":', 'g')) || []).length;
  eq('i18n 词条 zh+en 各一份：' + k, n, 2);
});
// 占位符两语言一致（{minutes}/{at}/{detail}）由 i18n.test.js 全局校验；这里只钉关键模板存在。
has('有效期模板有 minutes/at 占位', /"mobilePair\.expiresValue": "[^"]*\{minutes\}[^"]*\{at\}/);
has('失败模板有 detail 占位', /"mobilePair\.issueFailed": "[^"]*\{detail\}/);

// ---------- 3) 只走桌面绑定：不自己生成码、不发 HTTP ----------
hasC('调用桌面绑定 IssueMobilePairing', /app\.IssueMobilePairing\(\)/);
hasC('检查桥不存在时给可读提示', /mobilePair\.bridgeMissing/);
hasNotC('没有直连 HTTP（fetch/XHR）', /fetch\(|XMLHttpRequest/);
hasNotC('没有自己生成随机码', /Math\.random|crypto\.getRandomValues/);
has('只引用本地 vendored QR 库', /qrcode-generator\.js/);
  hasNotC('QR 库不来自远程 URL', /https?:\/\/.*qrcode/i);
hasNotC('没有写 localStorage', /localStorage/);
hasNotC('没有写 sessionStorage', /sessionStorage/);
hasNotC('没有 console 打印（码不进日志）', /console\.(log|info|warn|error)/);

// ---------- 4) 展示契约：4 位分组 + 有效期 + 权限 ----------
hasC('码按 4 位分组展示', /replace\(\/\(\.\{4\}\)\/g, "\$1 "\)/);
hasC('分组结果 trim', /\.replace\(\/\(\.\{4\}\)\/g, "\$1 "\)\.trim\(\)/);
hasC('读取响应 code 字段', /res\.code/);
hasC('读取响应 expiresAt', /res\.expiresAt/);
hasC('读取响应 ttlSeconds 并换算分钟', /res\.ttlSeconds[\s\S]{0,600}Math\.round\(ttl \/ 60\)/);
hasC('读取响应 scopes 映射为中文文案', /MOBILE_PAIR_SCOPE_KEYS = \{ read: "mobilePair\.scopeRead", approve: "mobilePair\.scopeApprove" \}/);
hasC('码用 textContent 入 DOM（不拼 innerHTML）', /mobilePairCode"\)\) \$\("mobilePairCode"\)\.textContent = code \? groupMobilePairCode\(code\)/);

// ---------- 5) 一次性语义：关闭抽屉清除（内存 + 界面）----------
const closeAt = src.indexOf('function closeDrawer()');
const closeBody = closeAt >= 0 ? src.slice(closeAt, src.indexOf('\n    }', closeAt) + 6) : '';
eq('closeDrawer 里调用 resetMobilePairCode', /resetMobilePairCode\(\);/.test(closeBody), true);
hasC('reset 清空内存变量', /mobilePairCode = "";/);
hasC('reset 隐藏码行', /mobilePairCodeRow"\)\) \$\("mobilePairCodeRow"\)\.hidden = true/);
hasC('reset 隐藏复制按钮', /mobilePairCopy"\)\) \$\("mobilePairCopy"\)\.hidden = true/);
hasC('签发前先 reset（旧码不残留）', /async function issueMobilePairing\(\) \{[\s\S]{0,400}resetMobilePairCode\(\)/);

// ---------- 6) 事件接线 ----------
has('生成按钮绑 click', /mobilePairIssue"\)\) \$\("mobilePairIssue"\)\.addEventListener\("click", issueMobilePairing\)/);
  has('二维码按钮绑 click', /mobilePairQr"\)\) \$\("mobilePairQr"\)\.addEventListener\("click", issueMobileQRCode\)/);
  has('待确认请求区存在', /mobilePairPendingList/);
has('复制按钮绑 click 且复制原始码', /mobilePairCopy"\)\) \$\("mobilePairCopy"\)\.addEventListener\("click", \(\) => copyText\(mobilePairCode, t\("mobilePair\.copied"\)\)\)/);

// ---------- 7) 卡片块内无外部资源（不引 CDN/二维码/远程图）----------
const cardAt = src.indexOf('id="setCardMobilePair"');
const cardEnd = src.indexOf('<!-- T25 日历订阅', cardAt);
const card = cardAt >= 0 && cardEnd > cardAt ? src.slice(cardAt, cardEnd) : '';
eq('卡片块能抽出', card.length > 200, true);
eq('卡片里没有 http(s) 外链', /https?:\/\//.test(card), false);
eq('卡片里没有外链脚本/图片', /<script|<img|src=/.test(card), false);

console.log(`PASS=${pass} FAIL=${fail}`);
console.log(fail === 0 ? 'RESULT=OK' : 'RESULT=FAILED');
process.exit(fail === 0 ? 0 : 1);
