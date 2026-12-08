// T43 通知渠道管理 前端回归测试 —— 仿 notify.test.js：只读本树的成品 dist/index.html。
//
// 五块：
//   1) 纯函数（vm 抽 dist 里的同一份实现）：9 类型字段 schema（含 T44 华为 Push Kit）、
//      预设模板、URL/端口/密码/appId 校验、
//      新建与编辑的 payload 语义（编辑留空 = 保持原值、清空免打扰的零值绕行）、发送记录归并、
//      状态映射、时间格式、legacy 识别；
//   2) 源码断言：设置→通知组里的渠道卡（列表 / 空态 / 发送记录 / legacy 提示 / 添加按钮）、
//      新增·编辑弹窗（类型下拉 / 字段容器 / 密钥 password / 删除二次确认）；
//   3) 桌面绑定接线：ListNotifyChannels / SaveNotifyChannel / DeleteNotifyChannel /
//      TestNotifyChannel / ListNotifyDeliveries 的调用点与 state.notifyChannels legacy 检测；
//   4) i18n：notifyCh.* 中英 key 集合一致、占位符一致、关键文案齐全；
//   5) 主题：渠道区样式只用主题 token（深色主题可读，没有写死颜色）。
// 跑法：node notifych.test.js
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

// ---------- 1) 抽「T43 通知渠道管理（纯函数）」区块在 vm 里跑 ----------
const START = '// ---------- T43 通知渠道管理（纯函数）----------';
const END = '// ---------- T43 通知渠道管理（纯函数结束）----------';
const from = src.indexOf(START);
const to = src.indexOf(END, from);
if (from < 0 || to < 0 || to <= from) { console.error('EXTRACT_FAIL'); process.exit(1); }
const chunk = src.slice(from, to) + `
;globalThis.__nch = {
  NOTIFY_CH_TYPES, NOTIFY_CH_LEGACY_ID, NOTIFY_CH_SEVERITIES, NOTIFY_CH_WEBHOOK_PRESETS,
  NOTIFY_CH_PRESET_BODY, NOTIFY_CH_STATUS_KEYS,
  notifyChTypeMeta, notifyChTypeLabelKey, notifyChTypeDescKey, notifyChPresetLabelKey,
  notifyChPresetBody, notifyChPresetHeaders, notifyChCanonicalType, notifyChSelectLabelKey,
  notifyChFields, notifyChValidEndpoint, notifyChValidateField, notifyChAllowPrivate,
  notifyChValidateQuiet, notifyChValidate, notifyChPayload, notifyChParse, notifyChRespError,
  notifyChDefaultEnabled,
  notifyChLatestByChannel, notifyChStatusKey, notifyChStatusIsFailure, notifyChStatusTone,
  notifyChQuietText, notifyChIsLegacy, notifyChAtText
};`;

const ctx = vm.createContext({ Math, String, Number, Array, Object, JSON, Date, RegExp, isNaN, URL });
vm.runInContext(chunk, ctx);
const u = ctx.__nch;
if (!u) { console.error('NO_EXPORTS'); process.exit(1); }

// ---------- 2) 常量与类型 schema ----------
eq('11 种渠道类型，顺序固定', u.NOTIFY_CH_TYPES.map((m) => m.type),
  ['webhook', 'serverchan', 'smtp', 'pushplus', 'qqbot', 'wxpusher', 'ntfy', 'gotify', 'bark', 'telegram', 'huaweipush']);
eq('legacy 渠道 id 与服务端一致', u.NOTIFY_CH_LEGACY_ID, 'serverchan-legacy');
eq('严重级别三档', u.NOTIFY_CH_SEVERITIES, ['info', 'warn', 'critical']);
eq('webhook 预设 = 空(自定义)+5 家', u.NOTIFY_CH_WEBHOOK_PRESETS, ['', 'wecom', 'dingtalk', 'feishu', 'slack', 'discord']);
eq('10 个类型都有中文名 key', u.NOTIFY_CH_TYPES.every((m) => /^notifyCh\.type\.[a-z]+\.label$/.test(u.notifyChTypeLabelKey(m.type))), true);
eq('10 个类型都有说明 key', u.NOTIFY_CH_TYPES.every((m) => /^notifyCh\.type\.[a-z]+\.desc$/.test(u.notifyChTypeDescKey(m.type))), true);
eq('华为 Push Kit 有独立适用性警示 key', u.notifyChTypeDescKey('huaweipush'), 'notifyCh.type.huaweipush.desc');
// 类型别名（type 直接写 wecom 等）：不能显示裸 i18n key，借用预设名 / webhook 说明。
eq('别名类型名借用预设文案', ['wecom', 'slack'].map((x) => u.notifyChTypeLabelKey(x)), ['notifyCh.presetWecom', 'notifyCh.presetSlack']);
eq('别名说明借用 webhook 说明', u.notifyChTypeDescKey('wecom'), 'notifyCh.type.webhook.desc');
eq('别名类型 icon 用 webhook 的', u.notifyChTypeMeta('wecom').icon, u.notifyChTypeMeta('webhook').icon);
eq('未知类型元信息 → null（不抛错）', [u.notifyChTypeMeta('nope'), u.notifyChTypeMeta(null)], [null, null]);
eq('类型元信息大小写不敏感', u.notifyChTypeMeta('SMTP').type, 'smtp');

// 每个类型字段键必须与服务端 provider 白名单完全一致（多一个键服务端会拒绝）。
const fieldKeys = (type) => u.notifyChFields(type).map((f) => f.key);
eq('webhook 字段', fieldKeys('webhook'), ['preset', 'url', 'method', 'headers', 'body']);
eq('serverchan 字段', fieldKeys('serverchan'), ['url']);
eq('smtp 字段', fieldKeys('smtp'), ['host', 'port', 'user', 'pass', 'from', 'to', 'tls']);
eq('pushplus 字段', fieldKeys('pushplus'), ['token', 'server']);
eq('ntfy 字段', fieldKeys('ntfy'), ['server', 'topic', 'token']);
eq('gotify 字段', fieldKeys('gotify'), ['server', 'token']);
eq('bark 字段', fieldKeys('bark'), ['server', 'key']);
eq('telegram 字段', fieldKeys('telegram'), ['bottoken', 'chatid', 'apibase']);
eq('huaweipush 字段', fieldKeys('huaweipush'), ['appid', 'appsecret', 'devicetoken', 'tokenurl', 'pushurl']);
eq('未知类型没有字段（不抛错）', u.notifyChFields('nope'), []);
// 别名（type 直接写预设名）按 webhook 渲染，保存时类型仍原样回传。
eq('wecom 别名收敛到 webhook 字段', fieldKeys('wecom'), fieldKeys('webhook'));
eq('canonicalType：别名 → webhook', ['wecom', 'dingtalk', 'feishu', 'slack', 'discord'].map((x) => u.notifyChCanonicalType(x)),
  ['webhook', 'webhook', 'webhook', 'webhook', 'webhook']);
eq('canonicalType：webhook 自己是 webhook', u.notifyChCanonicalType('webhook'), 'webhook');
// 必填 / 密钥标记
const specOf = (type, key) => u.notifyChFields(type).find((f) => f.key === key);
eq('smtp 必填字段 = host / to', u.notifyChFields('smtp').filter((f) => f.required).map((f) => f.key), ['host', 'to']);
eq('smtp pass 是密钥字段', specOf('smtp', 'pass').secret, true);
eq('webhook url 必填', specOf('webhook', 'url').required, true);
eq('gotify token 必填且是密钥', [specOf('gotify', 'token').required, specOf('gotify', 'token').secret], [true, true]);
eq('ntfy server 允许私网 http', specOf('ntfy', 'server').allowPrivateHTTP, true);
eq('webhook url 不允许私网 http', !!specOf('webhook', 'url').allowPrivateHTTP, false);
// T44 华为 Push Kit：3 个必填（appId/appSecret/deviceToken），两个密钥字段，URL 默认官方。
eq('huaweipush 必填字段 = appid / appsecret / devicetoken',
  u.notifyChFields('huaweipush').filter((f) => f.required).map((f) => f.key),
  ['appid', 'appsecret', 'devicetoken']);
eq('huaweipush 两个密钥字段都标记 secret',
  ['appsecret', 'devicetoken'].map((k) => specOf('huaweipush', k).secret), [true, true]);
eq('huaweipush appId 是纯数字字段', specOf('huaweipush', 'appid').digits, true);
eq('huaweipush tokenurl / pushurl 可选且必须是 https',
  ['tokenurl', 'pushurl'].map((k) => [specOf('huaweipush', k).optional === true, !!specOf('huaweipush', k).allowPrivateHTTP]),
  [[true, false], [true, false]]);
eq('华为 appId 非数字 → 客户端拦下', u.notifyChValidateField(specOf('huaweipush', 'appid'), '12ab', { editing: false }), 'notifyCh.invalidAppID');
eq('华为 appId 纯数字 → 通过', u.notifyChValidateField(specOf('huaweipush', 'appid'), '691234567890123456', { editing: false }), '');
const hwBad = u.notifyChValidate('huaweipush', {}, { editing: false });
eq('新建 huaweipush：3 个必填都报错', Object.keys(hwBad.errors).sort(), ['appid', 'appsecret', 'devicetoken']);
eq('新建 huaweipush：整体不通过', hwBad.ok, false);
eq('新建 huaweipush：填齐后通过', u.notifyChValidate('huaweipush', {
  appid: '691234567890123456', appsecret: 's', devicetoken: 't',
}, { editing: false }).ok, true);
eq('huaweipush 默认地址字段留空合法', u.notifyChValidate('huaweipush', {
  appid: '1', appsecret: 's', devicetoken: 't', tokenurl: '', pushurl: '',
}, { editing: false }).ok, true);
// T44 默认禁用：huaweipush 新建时启用开关默认关（用户必须显式打开），其它类型保持默认开。
eq('huaweipush 新建默认不启用', u.notifyChDefaultEnabled('huaweipush'), false);
eq('其它类型新建默认启用', ['webhook', 'smtp', 'telegram'].map((x) => u.notifyChDefaultEnabled(x)), [true, true, true]);
eq('huaweipush 大小写不敏感', u.notifyChDefaultEnabled('HuaweiPush'), false);

// ---------- 3) webhook 预设模板 / 选择项文案 ----------
eq('5 个预设都有 body 模板', u.NOTIFY_CH_WEBHOOK_PRESETS.filter((p) => p).every((p) => u.notifyChPresetBody(p).indexOf('{title}') >= 0), true);
eq('wecom 模板是 msgtype=text', u.notifyChPresetBody('wecom').indexOf('"msgtype":"text"') >= 0, true);
eq('feishu 模板是 msg_type=text', u.notifyChPresetBody('feishu').indexOf('"msg_type":"text"') >= 0, true);
eq('slack 模板含 *{title}*', u.notifyChPresetBody('slack').indexOf('*{title}*') >= 0, true);
eq('discord 模板含 **{title}**', u.notifyChPresetBody('discord').indexOf('**{title}**') >= 0, true);
eq('自定义（空预设）没有模板', u.notifyChPresetBody(''), '');
eq('未知预设没有模板', u.notifyChPresetBody('nope'), '');
eq('预设自动填 Content-Type', u.NOTIFY_CH_WEBHOOK_PRESETS.filter((p) => p).every((p) => u.notifyChPresetHeaders(p) === 'Content-Type: application/json'), true);
eq('自定义不自动填 headers', u.notifyChPresetHeaders(''), '');
eq('预设文案 key', ['', 'wecom', 'dingtalk', 'feishu', 'slack', 'discord'].map((p) => u.notifyChPresetLabelKey(p)),
  ['notifyCh.presetCustom', 'notifyCh.presetWecom', 'notifyCh.presetDingtalk', 'notifyCh.presetFeishu', 'notifyCh.presetSlack', 'notifyCh.presetDiscord']);
eq('tls 文案 key', ['auto', 'none', 'starttls'].map((v) => u.notifyChSelectLabelKey({ key: 'tls' }, v)),
  ['notifyCh.tlsAuto', 'notifyCh.tlsNone', '']);
eq('method 是字面量（无文案 key）', u.notifyChSelectLabelKey({ key: 'method' }, 'POST'), '');

// ---------- 4) URL 校验（与服务端同口径）----------
eq('https 合法', u.notifyChValidEndpoint('https://example.com/hook', false), true);
eq('webhook 拒绝 http', u.notifyChValidEndpoint('http://example.com/hook', false), false);
eq('私网渠道允许 http localhost', u.notifyChValidEndpoint('http://localhost:8080/topic', true), true);
eq('私网渠道允许 http 192.168', u.notifyChValidEndpoint('http://192.168.1.9/topic', true), true);
eq('私网渠道允许 http 10.x', u.notifyChValidEndpoint('http://10.0.0.5/topic', true), true);
eq('私网渠道拒绝公网 http', u.notifyChValidEndpoint('http://example.com/topic', true), false);
eq('拒绝非 http(s) scheme', ['ftp://x/y', 'mailto:a@b', 'javascript:alert(1)'].map((x) => u.notifyChValidEndpoint(x, true)),
  [false, false, false]);
eq('拒绝空串 / 非法串', ['', '   ', 'not a url', null].map((x) => u.notifyChValidEndpoint(x, false)), [false, false, false, false]);
eq('拒绝 URL 里带用户名密码', u.notifyChValidEndpoint('https://user:pass@example.com/x', false), false);
eq('拒绝超长 URL（>500）', u.notifyChValidEndpoint('https://example.com/' + 'a'.repeat(490), false), false);

// ---------- 5) 字段 / 整表校验 ----------
const msgSpec = { key: 'url', kind: 'url', required: true };
eq('新建必填为空 → 必填错误', u.notifyChValidateField(msgSpec, '', { editing: false }), 'notifyCh.required');
eq('编辑必填留空 → 通过（保持原值）', u.notifyChValidateField(msgSpec, '', { editing: true }), '');
eq('必填但格式错 → URL 错误', u.notifyChValidateField(msgSpec, 'http://example.com/x', { editing: false }), 'notifyCh.invalidURL');
eq('可选字段留空 → 通过', u.notifyChValidateField({ kind: 'server' }, '', { editing: false }), '');
eq('端口非法 → 端口错误', ['x', '0', '70000', '12.5'].map((v) => u.notifyChValidateField({ kind: 'number' }, v, { editing: false })),
  ['notifyCh.invalidPort', 'notifyCh.invalidPort', 'notifyCh.invalidPort', 'notifyCh.invalidPort']);
eq('免打扰两端都空 → 不启用', u.notifyChValidateQuiet('', ''), '');
eq('免打扰只填一端 → 报错', [u.notifyChValidateQuiet('23:00', ''), u.notifyChValidateQuiet('', '07:00')],
  ['notifyCh.invalidQuiet', 'notifyCh.invalidQuiet']);
eq('免打扰格式非法 → 报错', u.notifyChValidateQuiet('9:00', '07:00'), 'notifyCh.invalidQuiet');
eq('免打扰合法 → 通过', u.notifyChValidateQuiet('23:00', '07:00'), '');
const badCreate = u.notifyChValidate('smtp', { host: '', to: '' }, { editing: false, quietFrom: '', quietTo: '' });
eq('新建 smtp：host / to 两个必填错误', Object.keys(badCreate.errors).sort(), ['host', 'to']);
eq('新建 smtp：整体不通过', badCreate.ok, false);
const goodCreate = u.notifyChValidate('smtp', { host: 'smtp.example.com', to: 'me@example.com' }, { editing: false });
eq('新建 smtp：填齐后通过', [goodCreate.ok, goodCreate.errors], [true, {}]);
eq('新建 smtp：填了用户名没填密码 → 拦下', u.notifyChValidate('smtp', { host: 'h', to: 'a@b', user: 'u' }, { editing: false }).errors.pass, 'notifyCh.required');
eq('编辑 smtp：全空也通过（保持原值）', u.notifyChValidate('smtp', {}, { editing: true }).ok, true);
eq('免打扰只填一端时整表不通过', u.notifyChValidate('smtp', { host: 'h', to: 'a@b' }, { editing: false, quietFrom: '23:00', quietTo: '' }).ok, false);

// ---------- 6) payload（新建 / 编辑语义）----------
const createBody = u.notifyChPayload({
  type: 'smtp', name: ' 工作邮箱 ', enabled: true, minSeverity: 'warn',
  quietFrom: '23:00', quietTo: '07:00',
  values: { host: 'smtp.example.com', port: '587', pass: '', to: 'me@example.com', tls: 'auto', user: '  ' },
});
eq('新建：不带 id', 'id' in createBody, false);
eq('新建：名称 trim / 类型 / 级别', [createBody.name, createBody.type, createBody.minSeverity], ['工作邮箱', 'smtp', 'warn']);
eq('新建：config 只含非空值（空密钥不写）', createBody.config,
  { host: 'smtp.example.com', port: '587', to: 'me@example.com', tls: 'auto' });
eq('新建：免打扰原样', createBody.quietHours, { from: '23:00', to: '07:00', muteAll: false });
eq('新建：enabled=false 保留', u.notifyChPayload({ type: 'bark', name: 'b', enabled: false, values: { key: 'k' } }).enabled, false);
eq('新建：非法级别回退 info', u.notifyChPayload({ type: 'bark', name: 'b', minSeverity: 'nope', values: { key: 'k' } }).minSeverity, 'info');

const editBody = u.notifyChPayload({
  id: 'ch-mail', type: 'smtp', name: '工作邮箱', enabled: true, minSeverity: 'info',
  quietFrom: '', quietTo: '', values: { host: '', pass: '', to: '' },
});
eq('编辑：带 id', editBody.id, 'ch-mail');
eq('编辑：未填的字段不进 config（= 保持原值）', editBody.config, {});
eq('编辑：清空免打扰时用 muteAll 打破零值（后端才接受清空）', editBody.quietHours, { from: '', to: '', muteAll: true });
eq('新建：免打扰空时 muteAll=false（普通零值）',
  u.notifyChPayload({ type: 'bark', name: 'b', quietFrom: '', quietTo: '', values: { key: 'k' } }).quietHours,
  { from: '', to: '', muteAll: false });
eq('编辑：只填一个配置键也只发那一个', u.notifyChPayload({ id: 'x', type: 'ntfy', name: 'n', values: { topic: 't' } }).config, { topic: 't' });

// ---------- 7) 响应解析 / 发送记录 / 状态 ----------
eq('响应解析：合法 JSON', u.notifyChParse('{"ok":true}'), { ok: true });
eq('响应解析：坏 JSON → {}', u.notifyChParse('not json'), {});
eq('响应解析：空/对象输入', [u.notifyChParse(''), u.notifyChParse({ a: 1 })], [{}, { a: 1 }]);
eq('错误体取 detail 优先', u.notifyChRespError({ error: 'invalid_param', detail: '端口不合法' }), '端口不合法');
eq('错误体只有 error 码', u.notifyChRespError({ error: 'notify_channel_not_found' }), 'notify_channel_not_found');
eq('错误体空 → 空串', u.notifyChRespError(null), '');
const dels = [
  { channelId: 'a', status: 'failed', at: '2026-12-02T10:00:00' },
  { channelId: 'a', status: 'sent', at: '2026-12-02T09:00:00' },
  { channelId: 'b', status: 'sent', at: '2026-12-02T08:00:00' },
  { status: 'sent' },
];
const latest = u.notifyChLatestByChannel(dels);
eq('每个渠道取最近一条（新的在前）', [latest.a.status, latest.b.status], ['failed', 'sent']);
eq('缺 channelId 的记录被跳过', Object.keys(u.notifyChLatestByChannel([{ status: 'sent' }])), []);
eq('非数组输入不抛错', u.notifyChLatestByChannel(null), {});
eq('8 种发送状态都有中文 key', ['sent', 'failed', 'auth_failed', 'rate_limited', 'skipped_disabled', 'skipped_severity', 'skipped_quiet', 'invalid_config']
  .map((s) => u.notifyChStatusKey(s)),
  ['notifyCh.statusSent', 'notifyCh.statusFailed', 'notifyCh.statusAuthFailed', 'notifyCh.statusRateLimited',
    'notifyCh.statusSkippedDisabled', 'notifyCh.statusSkippedSeverity', 'notifyCh.statusSkippedQuiet', 'notifyCh.statusInvalidConfig']);
eq('未知状态 → 带参数的 unknown', u.notifyChStatusKey('weird'), 'notifyCh.statusUnknown');
eq('失败类状态集合', ['failed', 'auth_failed', 'rate_limited', 'invalid_config'].map((s) => u.notifyChStatusIsFailure(s)), [true, true, true, true]);
eq('成功/跳过不算失败', ['sent', 'skipped_quiet', 'skipped_disabled', 'skipped_severity'].map((s) => u.notifyChStatusIsFailure(s)), [false, false, false, false]);
eq('状态色档', [u.notifyChStatusTone('sent'), u.notifyChStatusTone('failed'), u.notifyChStatusTone('skipped_quiet')], ['ok', 'err', 'warn']);
eq('免打扰文本', [u.notifyChQuietText({ from: '23:00', to: '07:00' }), u.notifyChQuietText({}), u.notifyChQuietText(null)], ['23:00–07:00', '', '']);
eq('legacy 识别', [u.notifyChIsLegacy([{ id: 'serverchan-legacy' }]), u.notifyChIsLegacy([{ id: 'x' }]), u.notifyChIsLegacy(null)], [true, false, false]);
const nowAt = new Date(2026, 11, 2, 12, 0, 0);
eq('发送时间今天 → HH:MM', u.notifyChAtText('2026-12-02T09:58:00', nowAt), '09:58');
eq('发送时间今年 → MM-DD HH:MM', u.notifyChAtText('2026-11-30T09:58:00', nowAt), '11-30 09:58');
eq('发送时间更早 → YYYY-MM-DD', u.notifyChAtText('2025-11-30T09:58:00', nowAt), '2025-11-30');
eq('非法时间 → 空串', u.notifyChAtText('nope', nowAt), '');

// ---------- 8) 源码断言：设置 → 通知组里的渠道卡 ----------
const iNotifyPane = src.indexOf('id="setPaneNotify"');
const iChCard = src.indexOf('id="setCardNotifyChannels"');
const iToastCard = src.indexOf('id="setCardNotifyToast"');
eq('渠道卡在「通知」组内（在 Windows toast 卡之前）', iNotifyPane > 0 && iChCard > iNotifyPane && iChCard < iToastCard, true);
has('渠道卡标题 / 说明', /data-i18n="notifyCh\.title"/);
has('添加渠道按钮', /id="notifyChAdd"/);
has('空态容器 + 引导标题 + 添加按钮', /id="notifyChEmpty"[\s\S]{0,400}data-i18n="notifyCh\.emptyTitle"[\s\S]{0,600}id="notifyChEmptyAdd"/);
has('说明本机通知中心 / Toast 始终可用', /notifyCh\.centerAlwaysNote/);
has('列表容器', /id="notifyChList"/);
has('legacy 迁移提示节点', /id="notifyChLegacyHint"[\s\S]{0,200}data-i18n="notifyCh\.legacyHint"/);
has('发送记录折叠区 + 刷新按钮', /id="notifyChDelivWrap"[\s\S]{0,400}id="notifyChDelivRefresh"/);
has('发送记录空态', /id="notifyChDelivEmpty"/);
has('legacy 微信卡保留并加「已迁移为渠道」说明', /id="setCardNotifyWechat"[\s\S]{0,3000}data-i18n="notifyCh\.legacyWechatNote"/);

// 弹窗
has('新增 / 编辑弹窗容器', /id="notifyChMask"[\s\S]{0,300}id="notifyChDlgTitle"/);
has('类型下拉（由 JS 生成 8 项）', /id="notifyChType"><\/select>/);
has('类型说明节点', /id="notifyChTypeDesc"/);
has('T44 华为 Push Kit 琥珀色适用性提示节点', /id="notifyChTypeWarn"[\s\S]{0,120}data-i18n|id="notifyChTypeWarn"[\s\S]{0,120}nch-warn/);
has('警示只在选中 huaweipush 时显示（renderFields 里按类型切换）', /notifyChTypeWarn[\s\S]{0,200}huaweipush/);
has('警示文案 key 被渲染', /notifyCh\.type\.huaweipush\.warn/);
has('appId 数字校验接线', /spec\.digits/);
has('huaweipush 新建时启用开关默认关（用户显式打开）', /notifyChDefaultEnabled\(currentType\(\)\)/);
has('切换类型时同步启用开关默认值', /notifyChType[\s\S]{0,600}notifyChDefaultEnabled\(currentType\(\)\)/);
has('名称 / 级别 / 启用 / 免打扰输入', /id="notifyChName"[\s\S]{0,800}id="notifyChSeverity"[\s\S]{0,800}id="notifyChEnabled"[\s\S]{0,800}id="notifyChQuietFrom"[\s\S]{0,800}id="notifyChQuietTo"/);
has('按类型渲染的字段容器', /id="notifyChFields"/);
has('保存 / 取消按钮', /id="notifyChDlgCancel"[\s\S]{0,300}id="notifyChDlgSave"/);
has('密钥字段渲染成 password（不回显）', /spec\.kind === "password" \? "password"/);
lacks('DOM 段没有读取 / 展示渠道 config 原值', /\.config\b/);
eq('密钥不回显用「已配置（末4位）」文案', /secretConfiguredPh/.test(src), true);
eq('编辑态留空文案存在', /notifyCh\.keepExisting/.test(src), true);

// ---------- 9) 桌面绑定接线 ----------
['ListNotifyChannels', 'SaveNotifyChannel', 'DeleteNotifyChannel', 'TestNotifyChannel', 'ListNotifyDeliveries']
  .forEach((name) => has(`前端调用 ${name}`, new RegExp('\\.' + name + '\\(')));
has('legacy 检测走 state.notifyChannels', /st\.notifyChannels/);
has('启用开关即时保存（change → SaveNotifyChannel）', /toggleChannel\(/);
has('删除先走二次确认 askConfirm', /askConfirm\([\s\S]{0,160}notifyCh\.deleteTitle/);
has('测试失败时回读发送记录拿脱敏原因', /testFailedServer/);
has('打开设置 / 切到通知组时加载渠道', /#settingsOpen, #setNavNotify/);
has('语言切换后重画渠道列表与弹窗', /onLangChange\(\(\) => \{[\s\S]{0,200}renderChannels\(\)/);

// ---------- 10) i18n ----------
const zhStart = src.indexOf('// ---------- T43 通知渠道管理（设置 → 通知）----------');
const zhEnd = src.indexOf('// ---------- T43 notification channel management', zhStart);
const enStart = zhEnd;
const enEnd = src.indexOf('"notifyCh.type.huaweipush.desc"', enStart) + 300;
if (zhStart < 0 || zhEnd < 0 || enStart < 0 || enEnd < 0) { console.error('I18N_EXTRACT_FAIL'); process.exit(1); }
function parseKeys(text) {
  const out = {};
  const re = /"(notifyCh\.[^"]+)":\s*"((?:[^"\\]|\\.)*)"/g;
  let m;
  while ((m = re.exec(text)) !== null) {
    out[m[1]] = JSON.parse('"' + m[2] + '"');
  }
  return out;
}
const zh = parseKeys(src.slice(zhStart, zhEnd));
const en = parseKeys(src.slice(enStart, enEnd + 60));
const zhKeys = Object.keys(zh).sort();
const enKeys = Object.keys(en).sort();
eq('notifyCh.* 中文键数量 ≥ 90', zhKeys.length >= 90, true);
eq('notifyCh.* 中英 key 集合完全一致', enKeys, zhKeys);
eq('中文值非空', zhKeys.filter((k) => !zh[k] || !zh[k].trim()), []);
eq('英文值非空', enKeys.filter((k) => !en[k] || !en[k].trim()), []);
eq('英文值不含中文', enKeys.filter((k) => /[\u4e00-\u9fff]/.test(en[k])), []);
const ph = (s) => [...String(s).matchAll(/\{(\w+)\}/g)].map((m) => m[1]).sort().join(',');
eq('中英占位符一致', zhKeys.filter((k) => ph(zh[k]) !== ph(en[k])), []);
const CRITICAL = ['notifyCh.title', 'notifyCh.headHint', 'notifyCh.add', 'notifyCh.addTitle', 'notifyCh.editTitle',
  'notifyCh.emptyTitle', 'notifyCh.emptyHint', 'notifyCh.emptyAdd', 'notifyCh.centerAlwaysNote',
  'notifyCh.legacyHint', 'notifyCh.legacyWechatNote', 'notifyCh.delivTitle', 'notifyCh.delivEmpty',
  'notifyCh.test', 'notifyCh.testOk', 'notifyCh.testFailed', 'notifyCh.save', 'notifyCh.saved', 'notifyCh.saveFailed',
  'notifyCh.delete', 'notifyCh.deleteTitle', 'notifyCh.deleteBody', 'notifyCh.deleteOk', 'notifyCh.deleted',
  'notifyCh.type', 'notifyCh.name', 'notifyCh.severity', 'notifyCh.quietFrom', 'notifyCh.quietTo',
  'notifyCh.configured', 'notifyCh.notConfigured', 'notifyCh.noDelivery', 'notifyCh.invalidConfig'];
eq('关键文案 key 全部存在（中英）', CRITICAL.filter((k) => !zh[k] || !en[k]), []);
eq('10 种类型中英名都在', u.NOTIFY_CH_TYPES.filter((m) => !zh[u.notifyChTypeLabelKey(m.type)] || !en[u.notifyChTypeLabelKey(m.type)]), []);
eq('中文类型名确实不同（不是漏翻复制）', ['notifyCh.type.smtp.label', 'notifyCh.type.bark.label', 'notifyCh.type.telegram.label', 'notifyCh.type.huaweipush.label'].filter((k) => zh[k] === en[k]), []);
// T44 华为 Push Kit：字段文案 + 适用性警示必须中英齐全，且中文警示含关键约束。
['notifyCh.fieldAppID', 'notifyCh.fieldAppSecret', 'notifyCh.fieldDeviceToken',
  'notifyCh.fieldTokenURL', 'notifyCh.fieldPushURL', 'notifyCh.invalidAppID'].forEach((k) => {
  eq(`华为字段文案 ${k} 中英都有`, [!!zh[k], !!en[k]], [true, true]);
});
eq('华为适用性警示中文（纯血鸿蒙 / HarmonyOS 4 / 微信/邮件/webhook）',
  ['纯血鸿蒙', 'HarmonyOS 4', '微信/邮件/webhook'].every((x) => zh['notifyCh.type.huaweipush.warn'].indexOf(x) >= 0), true);
eq('华为适用性警示英文非空且无中文', [en['notifyCh.type.huaweipush.warn'].length > 0, /[\u4e00-\u9fff]/.test(en['notifyCh.type.huaweipush.warn'])], [true, false]);
eq('华为类型说明标注默认不启用', /默认不启用/.test(zh['notifyCh.type.huaweipush.desc']), true);

// ---------- 11) 主题：渠道区样式只用 token ----------
const cssStart = src.indexOf('T43 通知渠道管理（设置 → 通知）：列表 / 弹窗 / 发送记录');
const cssEnd = src.indexOf('T25 离线提示 / 安装入口 / 排期建议 / ICS 订阅', cssStart);
if (cssStart < 0 || cssEnd < 0) { console.error('CSS_EXTRACT_FAIL'); process.exit(1); }
const css = src.slice(cssStart, cssEnd);
eq('渠道区样式引用主题变量', /var\(--card\)/.test(css) && /var\(--line\)/.test(css) && /var\(--muted\)/.test(css), true);
eq('渠道区样式没有写死 hex 颜色', (css.match(/#[0-9a-fA-F]{3,8}\b/g) || []), []);
eq('渠道区样式没有写死 rgb/rgba 颜色', (css.match(/rgba?\(/g) || []), []);
eq('状态色也走 token（ok/warn/err）', /\.nch-tag\.ok[^}]*var\(--accent-soft\)/.test(css) && /\.nch-tag\.err[^}]*var\(--resv-bg\)/.test(css), true);
eq('弹窗背景 / 文字走 token', /\.nch-dlg\s*\{[^}]*background: var\(--card\)[^}]*color: var\(--ink\)/.test(css), true);
eq('深色主题不需要单独覆盖渠道区（全用 token）', /data-theme="dark"[^\n]*nch-/.test(css), false);
eq('T44 华为警示走琥珀色 warn token', /\.nch-warn\s*\{[^}]*var\(--warn-bg\)[^}]*var\(--warn-ink\)[^}]*var\(--warn-line\)/.test(css), true);

console.log(`notifych.test.js: ${pass} passed, ${fail} failed`);
if (fail) process.exit(1);
console.log('RESULT=OK');
