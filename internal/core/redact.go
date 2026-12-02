package core

// 敏感字段与「可公开副本」规则（T36：敏感字段脱敏）。
//
// 边界（重要）：
//   - core.Settings 里的敏感字段**照旧落库**（内部需要真实值发微信/推送），
//     脱敏只发生在「输出给 API 调用方 / 写入导出物」的那一步；
//   - 所有返回 settings 的端点必须走 RedactSettings，所有导出审计事件必须走
//     RedactAuditDetail —— 别在 handler 里手工删字段（以后加字段会漏）。
//
// 为什么脱敏而不是加密：先止血（只读 AI / MCP / 局域网令牌持有者本来能读到
// /api/state，等于拿到 Server酱 key）；密钥加密/DPAPI 属后续加固（T38）。

import (
	"encoding/json"
	"net/url"
	"strings"
)

// SensitiveSettingFields 是「API 响应必须脱敏」的设置字段（json 字段名）。
//
// 加新敏感字段时：① 在这里登记；② 在 RedactSettings 里补派生标记字段（如 xxxConfigured）；
// ③ 在 docs/API-v1.md 的脱敏小节补一行。
var SensitiveSettingFields = []string{
	"notifyWechatURL",
}

// IsSensitiveSettingField 判断 json 字段名是否是敏感字段（大小写不敏感，
// 因为审计 detail 是历史文本，可能出现手工写的变体）。
func IsSensitiveSettingField(name string) bool {
	name = strings.TrimSpace(name)
	for _, f := range SensitiveSettingFields {
		if strings.EqualFold(f, name) {
			return true
		}
	}
	return false
}

// RedactedSettings 是 core.Settings 的「可公开副本」：所有 API 响应里用这个类型，
// 而不是直接序列化 core.Settings。
//
// 用匿名字段嵌入而不是复制一份结构体：以后 Settings 加新字段时这里自动带上，
// 不会出现「响应里少了某个字段」的漂移。敏感字段在 RedactSettings 里清空，
// 靠 core.Settings 自己的 omitempty 从 JSON 里消失。
type RedactedSettings struct {
	Settings
	// NotifyWechatConfigured 表示「服务端已配置微信推送 URL」，供前端显示开关/状态。
	// 用 omitempty：默认未配置时响应字节与加脱敏前一致。
	NotifyWechatConfigured bool `json:"notifyWechatConfigured,omitempty"`
	// NotifyWechatHint 是配置值的核对提示：主机 + key 末尾 4 位（如
	// `sctapi.ftqq.com…CRET`），用于人工核对「配的是不是这条」，不足以还原密钥。
	// 未配置时省略。
	NotifyWechatHint string `json:"notifyWechatHint,omitempty"`
}

// RedactSettings 生成 settings 的可公开副本：敏感字段清空 + 补派生标记字段。
func RedactSettings(s Settings) RedactedSettings {
	out := RedactedSettings{Settings: s}
	if s.NotifyWechatURL != "" {
		out.NotifyWechatConfigured = true
		out.NotifyWechatHint = WechatURLHint(s.NotifyWechatURL)
	}
	// 关键一步：清空真实值（omitempty 会把它从 JSON 里去掉）。
	out.Settings.NotifyWechatURL = ""
	// T50：backupEncrypted 是「默认开」的三态指针（nil = 没设置过 = 开）。
	// API 必须回传**生效值**，否则前端开关无法回显默认状态（nil 被 omitempty 吞掉）。
	// 这里只补一个布尔值，不涉及任何密钥材料。
	if s.BackupEncrypted == nil {
		v := DefaultBackupEncrypted
		out.Settings.BackupEncrypted = &v
	}
	return out
}

// SecretHint 返回密钥类字符串的「末尾 4 位」提示（带前导省略号）。
//
// 太短的值（≤4 字符）不返回任何字符，避免提示本身就等于全量；空串返回空串。
func SecretHint(secret string) string {
	secret = strings.TrimSpace(secret)
	if secret == "" {
		return ""
	}
	if len(secret) <= 4 {
		return "…"
	}
	return "…" + secret[len(secret)-4:]
}

// WechatURLHint 返回微信推送 URL 的「主机 + key 末 4 位」提示（如
// `sctapi.ftqq.com…CRET`）。
//
// 为什么不用整条 URL 的末 4 位：Server酱 URL 形如
// `https://sctapi.ftqq.com/<SENDKEY>.send`，末 4 位恒为 ".send"（展示成
// "…send"），对用户核对「配的是不是那条 key」没有任何价值。
//
// 解析失败/取不到主机时返回 "…"（不泄漏原值）。
func WechatURLHint(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return "…"
	}
	hint := u.Hostname()
	// Server酱 key 在 path（/SCTxxxx.send）或 query（?key=xxx）里；去掉 ".send" 尾巴。
	key := strings.TrimSuffix(u.Path, "/")
	key = strings.TrimSuffix(key, ".send")
	if i := strings.LastIndex(key, "/"); i >= 0 {
		key = key[i+1:]
	}
	if key == "" {
		key = u.Query().Get("key")
	}
	if key != "" {
		if len(key) > 4 {
			key = key[len(key)-4:]
		}
		hint += "…" + key
	}
	return hint
}

// redactedPlaceholder 是导出/审计响应里替换敏感值用的占位符。
const redactedPlaceholder = "[REDACTED]"

// RedactAuditDetail 对审计事件的 detail 做**防御性**脱敏（导出 zip 与 GET /api/audit 共用）。
//
// 新写入的 settings_updated 已经只记 {field,secret,changed}，不含旧值/新值；
// 但历史事件里可能还有 {"field":"notifyWechatURL","from":"https://…","to":"https://…"}
// —— 这里做两层清洗：
//  1. 结构化：解析成 JSON 后递归处理 —— 键名命中敏感字段的值、以及
//     「field=敏感字段」对象里的 from/to 一律替换成 [REDACTED]；
//  2. 文本级兜底：把调用方给的已知敏感值（当前设置的密钥）在 detail 里出现的
//     原文替换掉；解析失败的非 JSON detail 也靠这一层。
//
// secretValues 是「当前已知的敏感原值」（可传 0..N 个），由调用方从 settings 里取。
func RedactAuditDetail(detail string, secretValues ...string) string {
	trimmed := strings.TrimSpace(detail)
	if trimmed == "" {
		return detail
	}
	out := trimmed
	// 结构化清洗：只对 JSON detail 生效；失败就保持原文交给文本级兜底。
	if strings.HasPrefix(trimmed, "{") || strings.HasPrefix(trimmed, "[") {
		var v any
		if err := json.Unmarshal([]byte(trimmed), &v); err == nil {
			if b, err := json.Marshal(redactJSONValue(v)); err == nil {
				out = string(b)
			}
		}
	}
	// 文本级兜底：把已知原值替换掉（detail 可能不是 JSON，或值出现在字符串里）。
	for _, secret := range secretValues {
		secret = strings.TrimSpace(secret)
		if secret == "" {
			continue
		}
		out = strings.ReplaceAll(out, secret, redactedPlaceholder)
	}
	return out
}

// redactJSONValue 递归清洗 JSON 值里的敏感字段。
func redactJSONValue(v any) any {
	switch val := v.(type) {
	case map[string]any:
		// 先判断「这是不是一个 field 描述对象」：field 指向敏感字段时，from/to 都是原值。
		if f, ok := val["field"].(string); ok && IsSensitiveSettingField(f) {
			if _, has := val["from"]; has {
				val["from"] = redactedPlaceholder
			}
			if _, has := val["to"]; has {
				val["to"] = redactedPlaceholder
			}
		}
		for k, child := range val {
			if IsSensitiveSettingField(k) {
				val[k] = redactedPlaceholder
				continue
			}
			val[k] = redactJSONValue(child)
		}
		return val
	case []any:
		for i := range val {
			val[i] = redactJSONValue(val[i])
		}
		return val
	default:
		return v
	}
}

// ---------- T78：请求载荷 / 查询串脱敏（影子日志等） ----------

// SensitivePayloadKeys 是 HTTP 载荷里「绝不能落原文」的键名关键词（大小写不敏感，
// 先规范化再去掉 _ - 空格）。与 SensitiveSettingFields 的分工：
//
//   - SensitiveSettingFields 是 settings 结构体里的字段，用于审计 detail 脱敏；
//   - 这一组覆盖任意请求体 / 查询串（影子演练日志、以后可能出现的请求快照），
//     除了密码/令牌外还包括整块 config —— 通知渠道的 config 里装着
//     appsecret / devicetoken / sendkey，逐个子键登记容易漏。
//
// 匹配用的是「规范化后包含」（见 IsSensitivePayloadKey），所以 oldPassword /
// clientSecret / deviceToken / sendKey 这类命名变体会被自动带进来。
var SensitivePayloadKeys = []string{
	"password", "passwd", "pwd",
	"token", "secret",
	"sendkey", "appsecret", "devicetoken",
	"apikey", "notifywechaturl",
	"config", "authorization", "cookie",
}

// normalizePayloadKey 把字段名规范成小写、去掉 _ - 空格，便于匹配命名变体。
func normalizePayloadKey(name string) string {
	name = strings.ToLower(strings.TrimSpace(name))
	name = strings.NewReplacer("_", "", "-", "", " ", "").Replace(name)
	return name
}

// IsSensitivePayloadKey 判断请求载荷里的字段名是否敏感。
//
// 规则：规范化后包含 SensitivePayloadKeys 里任一关键词即敏感；另外 "key" 单独精确
// 匹配（?key= 是常见密钥参数名，但不能用包含匹配 —— 那会把 cardKey 这类普通字段
// 也吞掉）。宁可多脱敏一个字段，也不能漏密钥。
func IsSensitivePayloadKey(name string) bool {
	n := normalizePayloadKey(name)
	if n == "" {
		return false
	}
	for _, k := range SensitivePayloadKeys {
		if strings.Contains(n, k) {
			return true
		}
	}
	return n == "key"
}

// RedactJSONPayload 把请求体 JSON 里的敏感字段递归替换成 [REDACTED]。
//
// 返回 ok=false 表示这段 body 不是「对象/数组形态的合法 JSON」——调用方**不应**
// 记录原文，只记长度与摘要（约定见 docs/SHADOW-MODE.md）。空 body 也返回 false，
// 调用方按空处理即可。
func RedactJSONPayload(raw []byte) (redacted string, ok bool) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" {
		return "", false
	}
	// 只接受对象/数组：裸字符串/数字算不上「结构化请求体」，按非 JSON 处理更保守。
	if !strings.HasPrefix(trimmed, "{") && !strings.HasPrefix(trimmed, "[") {
		return "", false
	}
	var v any
	if err := json.Unmarshal([]byte(trimmed), &v); err != nil {
		return "", false
	}
	b, err := json.Marshal(redactPayloadValue(v))
	if err != nil {
		return "", false
	}
	return string(b), true
}

// RedactQueryString 把查询串里敏感参数的值替换成 [REDACTED]，其余参数原样保留。
//
// 只处理 k=v 形态（保留原始顺序与其它参数的转义）；键名按 IsSensitivePayloadKey
// 判定，所以 token= / key= / secret= / sendkey= 都会命中。/api/ics 允许
// ?token= 订阅令牌，影子日志绝不能把它落盘。
func RedactQueryString(rawQuery string) string {
	if rawQuery == "" {
		return ""
	}
	parts := strings.Split(rawQuery, "&")
	changed := false
	for i, part := range parts {
		if part == "" {
			continue
		}
		rawKey, _, _ := strings.Cut(part, "=")
		key := rawKey
		if decoded, err := url.QueryUnescape(rawKey); err == nil {
			key = decoded
		}
		if !IsSensitivePayloadKey(key) {
			continue
		}
		// 值用字面量 [REDACTED]（不转义）：日志里要能直接 grep 到。
		parts[i] = rawKey + "=" + redactedPlaceholder
		changed = true
	}
	if !changed {
		return rawQuery
	}
	return strings.Join(parts, "&")
}

// redactPayloadValue 递归清洗任意 JSON 值里的敏感载荷字段。
func redactPayloadValue(v any) any {
	switch val := v.(type) {
	case map[string]any:
		for k, child := range val {
			if IsSensitivePayloadKey(k) {
				val[k] = redactedPlaceholder
				continue
			}
			val[k] = redactPayloadValue(child)
		}
		return val
	case []any:
		for i := range val {
			val[i] = redactPayloadValue(val[i])
		}
		return val
	default:
		return v
	}
}
