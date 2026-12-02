// 保留段弹层 + 小栏目折叠的回归测试（仿 ui.test.js：只读本树的成品 dist/index.html）。
//
// 两块：
//   1) 用 vm 把「UI 纯函数」区块原样抽出来跑断言 —— foldTitle（租约（0））/
//      placePopover（块旁定位 + 避让视口）/ resvInputValue（24:00 ↔ 23:59）/
//      resvPopError（非法输入不提交）/ resvPayload（SaveReserved 请求体）。
//   2) 其余用源码文本断言钉住结构：弹层字段与按钮、点块不滚动、二次确认文案、
//      Esc / 点外部关闭、Enter 提交、管理列表、三个小栏目的折叠 + 滚动容器 CSS、escHtml。
// 跑法：node popover.test.js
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
const find = (re) => { const m = re.exec(src); return m ? m[0] : ''; };

// ---------- 1) 抽出「UI 纯函数」区块在 vm 里跑 ----------
const START = 'const $ = (id) =>';
const END = '// ---------- UI 纯函数（结束）----------';
const from = src.indexOf(START);
const to = src.indexOf(END, from);
if (from < 0 || to < 0 || to <= from) { console.error('EXTRACT_FAIL'); process.exit(1); }
const chunk = src.slice(from, to) +
  '\n;globalThis.__ui = { foldTitle, placePopover, resvInputValue, resvEndForSubmit,' +
  ' resvPopError, resvPayload, RESV_DAYS, minsOf };';
const ctx = vm.createContext({ Math, String, Number, Array, Object, JSON, Date, RegExp, isFinite });
vm.runInContext(chunk, ctx);
const u = ctx.__ui;
if (!u) { console.error('NO_EXPORTS'); process.exit(1); }

// 1.1 折叠标题数量：租约（0）/ 待批准（0）/ 今日可用时段（3），边界值全归到 ≥0 的整数
eq('foldTitle 租约 0', u.foldTitle('租约', 0), '租约（0）');
eq('foldTitle 待批准 0', u.foldTitle('待批准', 0), '待批准（0）');
eq('foldTitle 今日可用时段 3', u.foldTitle('今日可用时段', 3), '今日可用时段（3）');
eq('foldTitle 缺数量按 0', u.foldTitle('租约'), '租约（0）');
eq('foldTitle 负数量归 0', u.foldTitle('租约', -5), '租约（0）');
eq('foldTitle 字符串数字', u.foldTitle('租约', '12'), '租约（12）');
eq('foldTitle 非数字归 0', u.foldTitle('租约', 'abc'), '租约（0）');
eq('foldTitle 小数向下取整', u.foldTitle('租约', 2.9), '租约（2）');
eq('foldTitle null 标签', u.foldTitle(null, 1), '（1）');
eq('foldTitle 括号是中文全角', /（/.test(u.foldTitle('x', 1)) && /）/.test(u.foldTitle('x', 1)), true);

// 1.2 时间值归一：input[type=time] 只收 00:00–23:59 → 保留段的结束 24:00 显示成 23:59
eq('resvInputValue 普通时间', u.resvInputValue('19:00', false), '19:00');
eq('resvInputValue 补零小时', u.resvInputValue('9:05', false), '09:05');
eq('resvInputValue ISO 取时分', u.resvInputValue('2026-12-01T19:00:00', false), '19:00');
eq('resvInputValue 结束 24:00 → 23:59', u.resvInputValue('24:00', true), '23:59');
eq('resvInputValue 开始 24:00 非法 → 空', u.resvInputValue('24:00', false), '');
eq('resvInputValue 空 → 空', u.resvInputValue('', false), '');
eq('resvInputValue 越界小时 → 空', u.resvInputValue('25:00', false), '');
eq('resvInputValue 越界分钟 → 空', u.resvInputValue('23:75', false), '');
eq('resvInputValue 垃圾值 → 空', u.resvInputValue('abc', false), '');

// 1.3 结束时间提交：只有「原本 24:00 且仍是 23:59」才还原成 24:00（后端允许保留段 24:00）
eq('resvEndForSubmit 原来 24:00 未改 → 24:00', u.resvEndForSubmit('23:59', '24:00'), '24:00');
eq('resvEndForSubmit 原来 24:00 改成 22:00 → 22:00', u.resvEndForSubmit('22:00', '24:00'), '22:00');
eq('resvEndForSubmit 原来 22:00 的 23:59 仍是 23:59', u.resvEndForSubmit('23:59', '22:00'), '23:59');
eq('resvEndForSubmit 新增（无原值）23:59', u.resvEndForSubmit('23:59', ''), '23:59');
eq('resvEndForSubmit 空值', u.resvEndForSubmit('', '24:00'), '');

// 1.4 弹层校验：返回空串才能提交（非法输入绝不发 SaveReserved）
eq('校验 名称必填', u.resvPopError('', '19:00', '22:00'), '名称必填');
eq('校验 名称全空格', u.resvPopError('   ', '19:00', '22:00'), '名称必填');
eq('校验 开始必填', u.resvPopError('课', '', '22:00'), '开始/结束时间必填（HH:MM）');
eq('校验 结束必填', u.resvPopError('课', '19:00', ''), '开始/结束时间必填（HH:MM）');
eq('校验 结束早于开始', u.resvPopError('课', '22:00', '19:00'), '结束时间必须晚于开始时间');
eq('校验 结束等于开始', u.resvPopError('课', '19:00', '19:00'), '结束时间必须晚于开始时间');
eq('校验 合法区间', u.resvPopError('课', '19:00', '22:00'), '');
eq('校验 结束 24:00 合法', u.resvPopError('课', '19:00', '24:00'), '');
eq('校验 非法格式', u.resvPopError('课', '19', '22:00'), '开始/结束时间必填（HH:MM）');

// 1.5 请求体：新建 = 全周；编辑 = 带 id / enabled，不碰其它字段
const newBody = u.resvPayload(null, '  晚自习  ', '19:00', '24:00');
eq('payload 新建 title 去空格', newBody.title, '晚自习');
eq('payload 新建 days 全周', newBody.days, [1, 2, 3, 4, 5, 6, 7]);
eq('payload 新建 start/end', [newBody.start, newBody.end], ['19:00', '24:00']);
eq('payload 新建不带 id', Object.prototype.hasOwnProperty.call(newBody, 'id'), false);
const editBody = u.resvPayload({ id: 'r1', enabled: false, title: '旧', start: '08:00', end: '09:00' }, '新', '20:00', '22:00');
eq('payload 编辑带 id', editBody.id, 'r1');
eq('payload 编辑保留停用态', editBody.enabled, false);
eq('payload 编辑没有多带字段', Object.keys(editBody).sort(), ['days', 'enabled', 'end', 'id', 'start', 'title']);
eq('payload 编辑启用态', u.resvPayload({ id: 'r2', enabled: true }, 'x', '20:00', '22:00').enabled, true);
eq('payload 编辑 enabled 缺失按启用', u.resvPayload({ id: 'r3' }, 'x', '20:00', '22:00').enabled, true);
eq('RESV_DAYS 是周一..周日', u.RESV_DAYS, [1, 2, 3, 4, 5, 6, 7]);

// 1.6 定位：默认贴块下方、左对齐；下方放不下翻上方；左右越界贴边；整数像素
const view = { width: 1000, height: 800 };
const pop = { width: 240, height: 180 };
const below = u.placePopover({ top: 100, left: 100, width: 120, height: 40 }, pop, view, 8);
eq('定位 默认下方', { top: below.top, left: below.left, side: below.side }, { top: 148, left: 100, side: 'bottom' });
eq('定位 默认左对齐', below.align, 'start');
const flipped = u.placePopover({ top: 700, left: 100, width: 120, height: 40 }, pop, view, 8);
eq('定位 底部空间不足翻上方', { top: flipped.top, side: flipped.side }, { top: 512, side: 'top' });
const rightEdge = u.placePopover({ top: 100, left: 900, width: 80, height: 40 }, pop, view, 8);
eq('定位 右侧越界贴右边', rightEdge.left, 752);
eq('定位 右侧越界标记', rightEdge.align, 'shift-left');
const leftEdge = u.placePopover({ top: 100, left: 2, width: 80, height: 40 }, pop, view, 8);
eq('定位 左侧越界贴左边', leftEdge.left, 8);
eq('定位 左侧越界标记', leftEdge.align, 'shift-right');
const narrow = u.placePopover({ top: 100, left: 100, width: 120, height: 40 }, pop, { width: 300, height: 500 }, 8);
eq('定位 窄窗口夹进视口右边', narrow.left, 52);   // 300 - 240 - 8
eq('定位 窄窗口标记右移', narrow.align, 'shift-left');
// 上下都放不下：夹在视口内（宁可压住一点也不能跑出屏幕）
const cramped = u.placePopover({ top: 20, left: 100, width: 120, height: 40 }, { width: 200, height: 180 }, { width: 400, height: 200 }, 8);
eq('定位 上下都放不下仍留在视口内', cramped.top >= 8 && cramped.top + 180 <= 200 - 8, true);
eq('定位 结果都是整数', [below.top, below.left, flipped.top, rightEdge.left].every((n) => Number.isInteger(n)), true);
eq('定位 默认 margin=8', u.placePopover({ top: 100, left: 100, width: 0, height: 0 }, pop, view).top, 108);

// ---------- 2) 弹层结构：字段 / 按钮 / 标题 / 定位 ----------
has('弹层容器存在', /<div id="resvPop" class="pop" role="dialog"[^>]*hidden>/);
has('弹层可访问名', /aria-labelledby="resvPopTitle"/);
has('弹层 CSS 是 absolute 定位', /\.pop \{\s*position: absolute;/);
has('弹层有阴影卡片样式', /\.pop \{[^}]*border-radius: 12px;[^}]*box-shadow/);
eq('标题节点', /<div[^>]*data-i18n="resv\.popEditTitle"[^>]*id="resvPopTitle"[^>]*>编辑保留段<\/div>/.test(src), true);
has('名称字段是文本框', /<input[^>]*data-i18n-placeholder="resv\.namePlaceholder"[^>]*id="rpTitle" type="text"/);
has('开始是 input[type=time]', /<input id="rpStart" type="time" step="300"/);
has('结束是 input[type=time]', /<input id="rpEnd" type="time" step="300"/);
has('保存按钮 submit', /<button[^>]*data-i18n="common\.save"[^>]*id="rpSave" type="submit" class="primary">保存<\/button>/);
has('取消按钮', /<button[^>]*data-i18n="bulk\.cancel"[^>]*id="rpCancel" type="button">取消<\/button>/);
has('删除按钮只在已有条目显示（默认 hidden）', /<button[^>]*data-i18n="common\.delete"[^>]*id="rpDelete" type="button" class="danger" hidden>删除<\/button>/);
has('表单包住字段（Enter 提交）', /<form id="resvForm" class="pop-form" novalidate>/);
has('按钮顺序 删除→取消→保存', /id="rpDelete"[\s\S]{0,200}id="rpCancel"[\s\S]{0,200}id="rpSave"/);
has('字段顺序 名称→开始→结束', /id="rpTitle"[\s\S]{0,400}id="rpStart"[\s\S]{0,300}id="rpEnd"/);
has('错误提示节点', /<div class="pop-msg hint" id="rpMsg" role="status"><\/div>/);

// ---------- 3) 需求 1：点保留段块 → 块旁弹层，不再滚动到底部 ----------
has('周视图渲染保留段块', /el\.className = "blk resv-blk"/);
has('保留段块带 id 便于反查', /el\.dataset\.resvid = r\.id;/);
has('保留段块标题走 escHtml', /<span class="t">\$\{esc\(r\.title \|\| t\("resv\.blockLabel"\)\)\}<\/span>/);
has('保留段块时间走 escHtml', /esc\(String\(r\.start\)\)\}/);
has('保留段默认全周（RESV_DAYS）', /\(Array\.isArray\(r\.days\) && r\.days\.length\) \? r\.days : RESV_DAYS/);
has('只渲染启用中的保留段', /r\.enabled !== false && r\.start && r\.end/);
has('点块打开弹层', /const rb = e\.target\.closest\("\.resv-blk"\);[\s\S]{0,80}openResvBlock\(rb\)/);
has('openResvBlock 挂到块上定位', /function openResvBlock\(blk\)[\s\S]{0,500}openResvPop\(blk, r\)/);
// 关键回归：点保留段块不再 scrollIntoView 到底部卡片
const openBlockBody = find(/function openResvBlock\(blk\) \{[\s\S]{0,700}?\n    \}/);
eq('openResvBlock 不含 scrollIntoView', /scrollIntoView/.test(openBlockBody), false);
const openRowBody = find(/function openResvRow\(row\) \{[\s\S]{0,400}?\n    \}/);
eq('openResvRow 不含 scrollIntoView', /scrollIntoView/.test(openRowBody), false);
const savePopBody = find(/async function saveResvPop\(\) \{[\s\S]{0,1600}?\n    \}/);
eq('saveResvPop 不含 scrollIntoView', /scrollIntoView/.test(savePopBody), false);
eq('saveResvPop 不含 cardReserved', /cardReserved/.test(savePopBody), false);
has('底部卡片改成管理列表标题', /<summary[^>]*data-i18n="resv\.cardTitle"[^>]*>保留段（管理列表）<\/summary>/);
has('管理列表条目可点（role/tabindex）', /'<div class="resv-row" data-resvrow="' \+ esc\(r\.id\) \+ '" role="button" tabindex="0"/);
has('管理列表条目名称走 escHtml', /<span class="resv-name">\$\{esc\(r\.title\)\}<\/span>/);
has('管理列表时间走 escHtml', /<span class="resv-time">\$\{esc\(r\.start\)\}-\$\{esc\(r\.end\)\}<\/span>/);
has('管理列表保留启用/停用', /data-togresv="\$\{esc\(r\.id\)\}"/);
lacks('旧的内联新增行已移除', /id="resvAdd"/);
lacks('旧的列表内删除按钮已移除（删除只在弹层）', /data-delresv/);

// ---------- 4) 需求 1：弹层行为（保存 / 删除二次确认 / 关闭 / 键盘） ----------
has('弹层位置由 placePopover 算', /const at = placePopover\(/);
has('absolute 定位要加页面滚动量', /pop\.style\.left = \(at\.left \+ window\.scrollX\)/);
has('定位记录 side 便于断言', /pop\.dataset\.side = at\.side;/);
has('打开时标题区分编辑/新增', /rec \? t\("resv\.popEditTitle"\) : t\("resv\.newBtn"\)/);
has('新增默认 19:00–24:00', /rec \? rec\.start : "19:00"/);
has('删除按钮仅编辑态显示', /\$\("rpDelete"\)\.hidden = !rec;/);
has('打开时聚焦名称（不滚页面）', /\$\("rpTitle"\)\.focus\(\{ preventScroll: true \}\)/);
has('关闭后焦点回锚点（不滚页面）', /a\.focus\(\{ preventScroll: true \}\)/);
has('保存走 SaveReserved', /const res = await call\("SaveReserved", body\)/);
has('保存后关闭弹层', /closeResvPop\(true\);[\s\S]{0,120}await refresh\(\)/);
has('保存成功给提示', /showToast\(editingRec && editingRec\.id \? t\("resv\.saved"\) : t\("resv\.added"\)\);/);
has('校验不过不发请求', /if \(err\) \{ \$\("rpMsg"\)\.textContent = err; return; \}/);
has('提交中有 busy 拦截', /if \(popBusy\) return;/);
has('保存中禁用按钮', /\$\("rpSave"\)\.disabled = true;/);
has('删除走 DeleteReserved', /const res = await call\("DeleteReserved", \{ id: rec\.id \}\)/);
has('删除前二次确认（固定文案）', /askConfirm\(t\("resv\.deleteConfirmTitle"\)/);
has('删除确认后才真正删', /const yes = await askConfirm\(t\("resv\.deleteConfirmTitle"\)[\s\S]{0,400}if \(!yes\) return;[\s\S]{0,200}DeleteReserved/);
has('Esc 关闭弹层', /if \(popOpen\(\) && \$\("mask"\)\.hidden\) \{ e\.preventDefault\(\); closeResvPop\(true\); return; \}/);
has('点外部关闭（pointerdown 捕获）', /document\.addEventListener\("pointerdown", \(e\) => \{[\s\S]{0,600}closeResvPop\(false\);[\s\S]{0,80}\}, true\);/);
has('点弹层内部不关', /if \(e\.target\.closest\("#resvPop"\)\) return;/);
has('确认框/设置抽屉/向导不算外部', /e\.target\.closest\("#mask"\) \|\| e\.target\.closest\("#settingsMask"\) \|\| e\.target\.closest\("#onbMask"\)/);
has('取消按钮关闭', /\$\("rpCancel"\)\.addEventListener\("click", \(\) => closeResvPop\(true\)\)/);
has('Enter 提交（form submit + preventDefault）', /\$\("resvForm"\)\.addEventListener\("submit", \(e\) => \{[\s\S]{0,120}e\.preventDefault\(\);[\s\S]{0,80}saveResvPop\(\);[\s\S]{0,20}\}\);/);
has('窗口缩放重算位置', /window\.addEventListener\("resize", \(\) => \{ if \(popOpen\(\)\) placeResvPop\(popAnchor\); \}\)/);
has('周视图内部滚动时关掉避免错位', /\$\("calScroll"\)\.addEventListener\("scroll", \(\) => \{ if \(popOpen\(\)\) closeResvPop\(false\); \}\)/);
has('保留段块被选中高亮', /document\.querySelectorAll\("\.resv-blk\.sel"\)\.forEach\(\(n\) => n\.classList\.remove\("sel"\)\);/);
has('保留段块不参与拖拽', /if \(e\.target\.closest\("\.resv-blk"\)\) return;/);
has('管理列表键盘激活（Enter/空格）', /const resvRow = e\.target\.closest && e\.target\.closest\("\[data-resvrow\]"\);[\s\S]{0,120}e\.key === "Enter" \|\| e\.key === " "[\s\S]{0,80}openResvRow\(resvRow\)/);
has('新增按钮打开新增弹层', /if \(e\.target\.id === "resvNewBtn"\) \{ openResvPop\(e\.target, null\); return; \}/);
has('新增按钮存在', /<button[^>]*data-i18n="resv\.newBtn"[^>]*id="resvNewBtn" type="button">新增保留段<\/button>/);
has('空白处（空态）也能打开新增', /data-resvnew="1">' \+ esc\(t\("resv\.emptyRow"\)\) \+ '<\/button>/);
has('空态点击打开新增弹层', /const resvEmpty = e\.target\.closest\("\[data-resvnew\]"\);[\s\S]{0,80}openResvPop\(resvEmpty, null\)/);
has('保留段块先画、日程块盖在上面（不挡日程）', /const resvList = \(st\.reserved[\s\S]{0,2000}const f = filterBlocks\(items, searchQuery\)/);
has('未启用的保留段在列表里有标记', /r\.enabled === false \? '<span class="pill pending">' \+ esc\(t\("resv\.statusDisabled"\)\)/);

// ---------- 5) 需求 2：三个小栏目可折叠 + 数量 + 滚动 ----------
has('租约栏目可折叠', /<details class="fold" id="foldLeases" data-fold="leases"[^>]*\bopen\b/);
has('待批准栏目可折叠', /<details class="fold" id="foldPending" data-fold="pending"[^>]*\bopen\b/);
has('今日可用时段可折叠', /<details class="fold" id="foldAway" data-fold="away"[^>]*\bopen\b/);
has('租约标题带数量容器', /id="foldLeasesTitle" data-foldlabel="租约">租约（0）</);
has('待批准标题带数量容器', /id="foldPendingTitle" data-foldlabel="待批准">待批准（0）</);
has('今日可用时段标题带数量容器', /id="foldAwayTitle" data-foldlabel="今日可用时段">今日可用时段（0）</);
has('折叠箭头', /<span class="fold-arrow">▸<\/span>/);
has('展开后箭头旋转', /\.fold\[open\] \.fold-arrow \{ transform: rotate\(90deg\); \}/);
has('折叠内容区最大高度 320px', /\.fold-body \{ max-height: 320px;/);
has('折叠内容区右侧纵向滚动条', /\.fold-body \{[^}]*overflow-y: auto;/);
has('折叠时内容区不占高度', /\.fold > summary\.fold-head[\s\S]{0,200}list-style: none;/);
has('标题数量随数据更新（租约）', /setFoldCount\("foldLeasesTitle", t\("fold\.leases"\), leases\.length\)/);
has('标题数量随数据更新（待批准）', /setFoldCount\("foldPendingTitle", t\("fold\.pending"\), pending\.length\)/);
has('标题数量随数据更新（今日可用时段）', /setFoldCount\("foldAwayTitle", t\("fold\.away"\), today\.length\)/);
has('数量格式化走纯函数 foldTitle', /el\.textContent = foldTitle\(label, n\)/);
has('折叠状态存 localStorage', /const FOLD_KEY = "arbiter\.desk\.folds\.v1"/);
has('折叠状态读取容错（try/catch）', /try \{[\s\S]{0,120}localStorage\.getItem\(FOLD_KEY\)[\s\S]{0,200}\} catch \(e\) \{ return \{\}; \}/);
has('折叠 toggle 监听写回', /d\.addEventListener\("toggle", \(\) => saveFoldPref\(d\.dataset\.fold, d\.open\)\)/);
has('启动时还原折叠状态', /initFolds\(\);[\s\S]{0,120}buildSkeleton\(\);/);
has('原三个表体仍在（leases/pending/away）', /id="leases"[\s\S]{0,1200}id="pending"[\s\S]{0,1200}id="away"/);
has('折叠容器不再是 h2（标题走 summary）', /<summary class="fold-head"><span class="fold-arrow">▸<\/span><span class="fold-title"/);

// ---------- 6) 转义 / 无外部资源 / 现有结构不回退 ----------
eq('弹层与列表动态文本都过 esc', /esc\(r\.title\)/.test(src) && /esc\(r\.id\)/.test(src) && /esc\(String\(r\.start\)\)/.test(src), true);
lacks('没有把保留段标题裸插模板', /\$\{r\.title\}/);
has('底部保留段卡与提示节点仍在', /id="cardReserved"[\s\S]{0,400}id="resvHint"/);
has('徽标滚动底部卡片的行为未回退（T17）', /card\.scrollIntoView\(\{ block: "center"/);
lacks('无外链 script', /<script[^>]+src=/);
lacks('无外部样式表', /<link[^>]+rel="stylesheet"/);
lacks('无 React/Vue', /react|vue\.js|cdn\./i);
has('保留段块样式（虚线红）', /\.resv-blk \{[^}]*border: 1px dashed var\(--resv-line\);/);
has('保留段块手型光标', /\.resv-blk \{[^}]*cursor: pointer;/);

console.log(`PASS=${pass} FAIL=${fail}`);
console.log(fail === 0 ? 'RESULT=OK' : 'RESULT=FAILED');
process.exit(fail === 0 ? 0 : 1);
