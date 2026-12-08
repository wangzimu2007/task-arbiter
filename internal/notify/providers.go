package notify

// 渠道 Provider 接口与内置实现（T42）。
//
// 9 个内置 provider：
//  1. webhook     通用 Webhook（含 企业微信/钉钉/飞书/Slack/Discord 预设）
//  2. serverchan  Server酱（兼容旧 settings.notifyWechatURL）
//  3. smtp        邮件（STARTTLS / SSL）
//  4. pushplus    PushPlus
//  5. ntfy        ntfy（自建/公共）
//  6. gotify      Gotify
//  7. bark        Bark（iOS）
//  8. telegram    Telegram Bot
//  9. huaweipush  华为 Push Kit（HarmonyOS NEXT；骨架实现，默认不启用）
//
// 约定：Validate 只校验配置（错误文本不含配置值）；Send 只做网络 I/O，错误必须是
// 脱敏的 *SendError。不加第三方依赖，全部用标准库。

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	// MaxTitleLen / MaxBodyLen 是渠道消息的标题/正文上限（按 rune 截断）。
	MaxTitleLen = 100
	MaxBodyLen  = 2000
	// MaxEventLen 是事件标识上限。
	MaxEventLen = 100
	// DefaultTitle 是标题为空时的兜底。
	DefaultTitle = DefaultWechatTitle
)

// Message 是一条待分发的通知。
type Message struct {
	// Severity 是严重级别（info/warn/critical，空=info）。
	Severity string
	Title    string
	Body     string
	// Event 是事件标识（如 pending / yield / backup_restored），供模板与去重使用。
	Event string
	// DedupeKey 是去重键（空则按 title+body+event 自动生成）。
	DedupeKey string
	// Time 是消息时间（空则用当前时间）。
	Time time.Time

	// ---- 来源归属（P0，2026-12-03）----
	// Source 是调用来源：wechat_compat / notify_send / rule / backup / test 等。
	Source string
	// CallerPID/CallerProcess 是发起通知的进程（能拿到时）；规则引擎为空。
	CallerPID     int
	CallerProcess string
	// TaskID/RuleID 是可选关联，供通知历史/排障跳转。
	TaskID string
	RuleID string
}

// Provider 是通知渠道的发送实现。
type Provider interface {
	// Kind 返回渠道类型标识（如 "telegram"）。
	Kind() string
	// Validate 校验配置；错误文本不得含配置值。
	Validate(cfg map[string]string) error
	// Send 发送一条消息；错误必须是脱敏的 *SendError。
	Send(ctx context.Context, cfg map[string]string, msg Message) error
}

// NormalizeMessage 规范化消息：trim、按 rune 截断、空标题兜底、严重级别归一。
func NormalizeMessage(msg Message) Message {
	title, body := NormalizeWechatMessage(msg.Title, msg.Body)
	out := msg
	out.Title = title
	out.Body = body
	out.Severity = NormalizeSeverity(msg.Severity)
	out.Event = clipRunes(strings.TrimSpace(msg.Event), MaxEventLen)
	if out.Time.IsZero() {
		out.Time = time.Now()
	}
	return out
}

// ProviderFor 按渠道类型取 provider；未知类型返回 (nil,false)。
//
// 企业微信/钉钉/飞书/Slack/Discord 是 webhook 的预设别名：同一个实现、不同默认模板。
func ProviderFor(kind string) (Provider, bool) {
	kind = strings.ToLower(strings.TrimSpace(kind))
	switch kind {
	case "webhook":
		return webhookProvider{}, true
	case "wecom", "dingtalk", "feishu", "slack", "discord":
		return webhookProvider{preset: kind}, true
	case "serverchan":
		return serverChanProvider{}, true
	case "smtp":
		return smtpProvider{}, true
	case "pushplus":
		return pushPlusProvider{}, true
	case "ntfy":
		return ntfyProvider{}, true
	case "gotify":
		return gotifyProvider{}, true
	case "bark":
		return barkProvider{}, true
	case "telegram":
		return telegramProvider{}, true
	case "huaweipush":
		return huaweiPushProvider{}, true
	case "qqbot":
		return qqbotProvider{}, true
	case "wxpusher":
		return wxpusherProvider{}, true
	}
	return nil, false
}

// SupportedTypes 返回所有可写入 Channel.Type 的取值（9 个 provider + 5 个 webhook 预设别名）。
//
// huaweipush 只是「可选启用」：provider 注册后不会自动创建渠道，未配置时一律报错。
func SupportedTypes() []string {
	return []string{
		"webhook", "wecom", "dingtalk", "feishu", "slack", "discord",
		"serverchan", "smtp", "pushplus", "ntfy", "gotify", "bark", "telegram",
		"huaweipush", "qqbot", "wxpusher",
	}
}

// DefaultEnabled 返回渠道类型在「新建时未显式指定 enabled」时的默认启用状态。
//
// 历史行为是默认启用；huaweipush（T44）属于「可选启用」渠道，默认不启用 ——
// 创建渠道时必须由用户/调用方显式打开，避免骨架渠道一创建就外发。
func DefaultEnabled(kind string) bool {
	return strings.ToLower(strings.TrimSpace(kind)) != "huaweipush"
}

// webhookPresets 是内置 Webhook 预设：决定默认正文模板与 Content-Type。
var webhookPresets = map[string]struct {
	body        string
	contentType string
}{
	"wecom":    {body: `{"msgtype":"text","text":{"content":"{title}\n{body}"}}`, contentType: "application/json"},
	"dingtalk": {body: `{"msgtype":"text","text":{"content":"{title}\n{body}"}}`, contentType: "application/json"},
	"feishu":   {body: `{"msg_type":"text","content":{"text":"{title}\n{body}"}}`, contentType: "application/json"},
	"slack":    {body: `{"text":"*{title}*\n{body}"}`, contentType: "application/json"},
	"discord":  {body: `{"content":"**{title}**\n{body}"}`, contentType: "application/json"},
}

// webhookDefaultBody 是通用 webhook 的默认模板（JSON，占位符会被 JSON 转义）。
const webhookDefaultBody = `{"title":"{title}","body":"{body}","severity":"{severity}","event":"{event}","time":"{time}"}`

// ensurePresetMatchesType 校验 type 与 config.preset 是否自洽。
func ensurePresetMatchesType(typ, preset string) error {
	typ = strings.ToLower(strings.TrimSpace(typ))
	preset = strings.ToLower(strings.TrimSpace(preset))
	if preset == "" {
		return nil
	}
	if _, ok := webhookPresets[preset]; !ok {
		return fmt.Errorf("未知的 webhook 预设 %q（支持：wecom / dingtalk / feishu / slack / discord）", preset)
	}
	if typ == "webhook" {
		return nil
	}
	if typ == preset {
		return nil
	}
	return errors.New("type 与 preset 不一致（要么用 type=webhook + preset，要么直接把 type 写成预设名）")
}

// webhookProvider 是通用 Webhook 实现（企业微信/钉钉/飞书/Slack/Discord 是它的预设）。
type webhookProvider struct {
	// preset 非空时表示该 provider 实例绑定了预设（type 直接写预设名的情况）。
	preset string
}

// Kind 返回 webhook（别名实例也归一到 webhook）。
func (p webhookProvider) Kind() string { return "webhook" }

// Validate 校验 webhook 配置。
func (p webhookProvider) Validate(cfg map[string]string) error {
	cfg = normalizeConfig(cfg)
	if err := checkConfigKeys(cfg, "url", "method", "headers", "body", "preset"); err != nil {
		return err
	}
	if err := ValidateHTTPSEndpoint(cfg["url"]); err != nil {
		return err
	}
	method := strings.ToUpper(strings.TrimSpace(cfg["method"]))
	if method != "" && method != http.MethodPost && method != http.MethodGet {
		return errors.New("method 只支持 POST / GET")
	}
	if headers := cfg["headers"]; headers != "" {
		if _, err := parseHeaderLines(headers); err != nil {
			return err
		}
	}
	body := strings.TrimSpace(cfg["body"])
	if method == http.MethodGet && body != "" {
		return errors.New("GET 请求不支持自定义 body（占位符会作为查询参数发送）")
	}
	preset := strings.ToLower(strings.TrimSpace(cfg["preset"]))
	if p.preset != "" {
		if preset != "" && preset != p.preset {
			return errors.New("type 与 preset 不一致")
		}
		preset = p.preset
	}
	if preset != "" {
		if _, ok := webhookPresets[preset]; !ok {
			return fmt.Errorf("未知的 webhook 预设 %q", preset)
		}
	}
	if body != "" && !json.Valid([]byte(body)) {
		// 只校验 JSON 模板的「结构」：占位符在引号里，替换后仍是合法 JSON。
		if strings.HasPrefix(body, "{") || strings.HasPrefix(body, "[") {
			return errors.New("body 模板不是合法 JSON（占位符需放在 JSON 字符串引号内）")
		}
	}
	return nil
}

// Send 发送 webhook。
func (p webhookProvider) Send(ctx context.Context, cfg map[string]string, msg Message) error {
	cfg = normalizeConfig(cfg)
	msg = NormalizeMessage(msg)
	rawURL := strings.TrimSpace(cfg["url"])
	if err := ValidateHTTPSEndpoint(rawURL); err != nil {
		return newSendError(CategoryPermanent, 0, "webhook 地址不合法")
	}
	method := strings.ToUpper(strings.TrimSpace(cfg["method"]))
	if method == "" {
		method = http.MethodPost
	}
	headers, err := parseHeaderLines(cfg["headers"])
	if err != nil {
		return newSendError(CategoryPermanent, 0, "headers 配置不合法")
	}
	preset := p.preset
	if preset == "" {
		preset = strings.ToLower(strings.TrimSpace(cfg["preset"]))
	}
	contentType := "application/json"
	bodyTemplate := strings.TrimSpace(cfg["body"])
	switch {
	case preset != "":
		pcfg := webhookPresets[preset]
		contentType = pcfg.contentType
		if bodyTemplate == "" {
			bodyTemplate = pcfg.body
		}
	case bodyTemplate == "":
		bodyTemplate = webhookDefaultBody
	}
	if headers == nil {
		headers = map[string]string{}
	}
	if _, ok := headers["Content-Type"]; !ok {
		headers["Content-Type"] = contentType
	}
	if method == http.MethodGet {
		u, err := url.Parse(rawURL)
		if err != nil {
			return newSendError(CategoryPermanent, 0, "webhook 地址不合法")
		}
		q := u.Query()
		q.Set("title", msg.Title)
		q.Set("body", msg.Body)
		q.Set("severity", msg.Severity)
		q.Set("event", msg.Event)
		q.Set("time", msg.Time.Format(time.RFC3339))
		u.RawQuery = q.Encode()
		result, err := sendHTTP(ctx, nil, http.MethodGet, u.String(), headers, nil)
		return classifyWebhookResult(preset, result, err)
	}
	payload := renderTemplate(bodyTemplate, msg)
	result, err := sendHTTP(ctx, nil, http.MethodPost, rawURL, headers, []byte(payload))
	return classifyWebhookResult(preset, result, err)
}

// classifyWebhookResult 在 HTTP 2xx 之后继续检查业务错误码（企业微信/钉钉/飞书习惯
// 用 200 + errcode!=0 表示失败）。
func classifyWebhookResult(preset string, result *httpResult, err error) error {
	if err != nil {
		return err
	}
	if result == nil {
		return newSendError(CategoryTransient, 0, "没有收到响应")
	}
	switch preset {
	case "wecom", "dingtalk", "feishu":
		if code, ok := businessErrorCode(result.Body); ok && code != 0 {
			return newSendError(CategoryPermanent, result.Status, fmt.Sprintf("服务返回业务错误码 %d", code))
		}
	}
	return nil
}

// businessErrorCode 从响应 JSON 里取 errcode / code（整数，缺失返回 false）。
func businessErrorCode(body []byte) (int64, bool) {
	var m map[string]any
	if err := json.Unmarshal(body, &m); err != nil {
		return 0, false
	}
	for _, key := range []string{"errcode", "code"} {
		raw, ok := m[key]
		if !ok {
			continue
		}
		switch v := raw.(type) {
		case float64:
			return int64(v), true
		case string:
			if n, err := strconv.ParseInt(v, 10, 64); err == nil {
				return n, true
			}
		}
	}
	return 0, false
}

// renderTemplate 替换消息占位符 {title}/{body}/{severity}/{event}/{time}。
//
// 模板看起来是 JSON（以 { 或 [ 开头）时对值做 JSON 转义，避免正文里的引号/换行
// 把请求体弄坏；纯文本模板按原样替换。
//
// 按固定顺序替换（而不是遍历 map）：这样某段正文里恰好含有 "{body}" 之类的字面量
// 时，不会因为 map 随机顺序被二次替换。
func renderTemplate(tpl string, msg Message) string {
	jsonMode := strings.HasPrefix(strings.TrimSpace(tpl), "{") || strings.HasPrefix(strings.TrimSpace(tpl), "[")
	type placeholder struct{ key, value string }
	values := []placeholder{
		{"title", msg.Title},
		{"body", msg.Body},
		{"severity", msg.Severity},
		{"event", msg.Event},
		{"time", msg.Time.Format(time.RFC3339)},
	}
	if jsonMode {
		for i := range values {
			values[i].value = jsonEscape(values[i].value)
		}
	}
	out := tpl
	for _, p := range values {
		out = strings.ReplaceAll(out, "{"+p.key+"}", p.value)
	}
	return out
}

// jsonEscape 把字符串转义成「可放进 JSON 字符串字面量内部」的形式（不带首尾引号）。
func jsonEscape(s string) string {
	b, err := json.Marshal(s)
	if err != nil {
		return ""
	}
	quoted := string(b)
	if len(quoted) >= 2 {
		return quoted[1 : len(quoted)-1]
	}
	return ""
}

// parseHeaderLines 解析 "Key: Value" 逐行格式的 headers 配置（CRLF/LF 都认）。
func parseHeaderLines(raw string) (map[string]string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	out := map[string]string{}
	for _, line := range strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		idx := strings.Index(line, ":")
		if idx <= 0 {
			return nil, errors.New("headers 每行必须是 Key: Value")
		}
		key := strings.TrimSpace(line[:idx])
		val := strings.TrimSpace(line[idx+1:])
		if key == "" || strings.ContainsAny(key, " \t\r\n") || strings.ContainsAny(val, "\r\n") {
			return nil, errors.New("headers 含非法字符")
		}
		out[key] = val
	}
	return out, nil
}

// postJSON 是 JSON POST 的公共封装（自动带 Content-Type，错误分类统一）。
func postJSON(ctx context.Context, rawURL string, payload any) (*httpResult, error) {
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, newSendError(CategoryPermanent, 0, "构造请求体失败")
	}
	return sendHTTP(ctx, nil, http.MethodPost, rawURL, map[string]string{
		"Content-Type": "application/json; charset=utf-8",
	}, body)
}
