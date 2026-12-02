package notify

// 其余内置 Provider 实现（T42）：Server酱 / PushPlus / ntfy / Gotify / Bark /
// Telegram / SMTP 邮件。
//
// 统一约定：
//   - 配置键在 Validate 里用 checkConfigKeys 白名单校验，未知键直接拒绝；
//   - URL 用 ValidateEndpoint 校验：绝大多数只允许 https，自建 ntfy/gotify/bark
//     允许 http 但仅限 loopback/私网；
//   - Send 的错误只能是 *SendError，文本不拼原始 err/URL/token/响应正文。

import (
	"context"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"mime"
	"net"
	"net/http"
	"net/smtp"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// serverChanProvider 是 Server酱渠道（兼容旧 settings.notifyWechatURL 的 URL 形态）。
type serverChanProvider struct{}

// Kind 返回渠道类型。
func (serverChanProvider) Kind() string { return "serverchan" }

// Validate 校验 Server酱配置（只要一个 https URL）。
func (serverChanProvider) Validate(cfg map[string]string) error {
	cfg = normalizeConfig(cfg)
	if err := checkConfigKeys(cfg, "url"); err != nil {
		return err
	}
	if strings.TrimSpace(cfg["url"]) == "" {
		return errors.New("Server酱推送 URL 不能为空")
	}
	return ValidateHTTPSEndpoint(cfg["url"])
}

// Send 向 Server酱兼容 URL POST {title,desp}。
func (serverChanProvider) Send(ctx context.Context, cfg map[string]string, msg Message) error {
	cfg = normalizeConfig(cfg)
	rawURL := strings.TrimSpace(cfg["url"])
	if rawURL == "" {
		return newSendError(CategoryPermanent, 0, "未配置 Server酱推送 URL")
	}
	if err := ValidateHTTPSEndpoint(rawURL); err != nil {
		return newSendError(CategoryPermanent, 0, "Server酱推送 URL 不合法")
	}
	msg = NormalizeMessage(msg)
	result, err := postJSON(ctx, rawURL, map[string]string{"title": msg.Title, "desp": msg.Body})
	if err != nil {
		return err
	}
	// Server酱成功响应 {"code":0,...}；code 非 0 视为业务失败。
	if code, ok := businessErrorCode(result.Body); ok && code != 0 {
		return newSendError(CategoryPermanent, result.Status, fmt.Sprintf("Server酱返回业务错误码 %d", code))
	}
	return nil
}

// pushPlusEndpoint 是 PushPlus 的默认发送地址（可用 server 配置覆盖，便于自建代理）。
const pushPlusEndpoint = "https://www.pushplus.plus/send"

// pushPlusProvider 是 PushPlus 渠道。
type pushPlusProvider struct{}

// Kind 返回渠道类型。
func (pushPlusProvider) Kind() string { return "pushplus" }

// Validate 校验 PushPlus 配置（token 必填，server 可选）。
func (pushPlusProvider) Validate(cfg map[string]string) error {
	cfg = normalizeConfig(cfg)
	if err := checkConfigKeys(cfg, "token", "server"); err != nil {
		return err
	}
	if strings.TrimSpace(cfg["token"]) == "" {
		return errors.New("PushPlus token 不能为空")
	}
	if server := strings.TrimSpace(cfg["server"]); server != "" {
		return ValidateHTTPSEndpoint(server)
	}
	return nil
}

// Send 向 PushPlus 发送一条文本通知。
func (pushPlusProvider) Send(ctx context.Context, cfg map[string]string, msg Message) error {
	cfg = normalizeConfig(cfg)
	token := strings.TrimSpace(cfg["token"])
	if token == "" {
		return newSendError(CategoryPermanent, 0, "未配置 PushPlus token")
	}
	endpoint := strings.TrimSpace(cfg["server"])
	if endpoint == "" {
		endpoint = pushPlusEndpoint
	}
	msg = NormalizeMessage(msg)
	result, err := postJSON(ctx, endpoint, map[string]string{
		"token":    token,
		"title":    msg.Title,
		"content":  msg.Body,
		"template": "txt",
	})
	if err != nil {
		return err
	}
	if code, ok := businessErrorCode(result.Body); ok && code != 200 {
		return newSendError(CategoryPermanent, result.Status, fmt.Sprintf("PushPlus 返回业务错误码 %d", code))
	}
	return nil
}

// ntfyProvider 是 ntfy 渠道（server + topic，可选 token）。
type ntfyProvider struct{}

// Kind 返回渠道类型。
func (ntfyProvider) Kind() string { return "ntfy" }

// Validate 校验 ntfy 配置。
func (ntfyProvider) Validate(cfg map[string]string) error {
	cfg = normalizeConfig(cfg)
	if err := checkConfigKeys(cfg, "server", "topic", "token"); err != nil {
		return err
	}
	if err := ValidateEndpoint(cfg["server"], true); err != nil {
		return err
	}
	topic := strings.TrimSpace(cfg["topic"])
	if topic == "" {
		return errors.New("ntfy 主题（topic）不能为空")
	}
	if strings.ContainsAny(topic, "/ \t\r\n?#") {
		return errors.New("ntfy 主题不能包含空白、/、?、#")
	}
	return nil
}

// Send 向 ntfy POST 纯文本消息（标题走 Title 头，优先级按严重级别映射）。
func (ntfyProvider) Send(ctx context.Context, cfg map[string]string, msg Message) error {
	cfg = normalizeConfig(cfg)
	server := strings.TrimRight(strings.TrimSpace(cfg["server"]), "/")
	topic := strings.TrimSpace(cfg["topic"])
	if err := ValidateEndpoint(server, true); err != nil {
		return newSendError(CategoryPermanent, 0, "ntfy 服务地址不合法")
	}
	if topic == "" {
		return newSendError(CategoryPermanent, 0, "ntfy 主题不能为空")
	}
	msg = NormalizeMessage(msg)
	headers := map[string]string{
		"Content-Type": "text/plain; charset=utf-8",
		"Title":        msg.Title,
		"Priority":     ntfyPriority(msg.Severity),
	}
	if token := strings.TrimSpace(cfg["token"]); token != "" {
		headers["Authorization"] = "Bearer " + token
	}
	_, err := sendHTTP(ctx, nil, http.MethodPost, server+"/"+url.PathEscape(topic), headers, []byte(msg.Body))
	return err
}

// ntfyPriority 把严重级别映射成 ntfy 的 priority 头。
func ntfyPriority(severity string) string {
	switch NormalizeSeverity(severity) {
	case SeverityCritical:
		return "urgent"
	case SeverityWarn:
		return "high"
	default:
		return "default"
	}
}

// gotifyProvider 是 Gotify 渠道（server + token）。
type gotifyProvider struct{}

// Kind 返回渠道类型。
func (gotifyProvider) Kind() string { return "gotify" }

// Validate 校验 Gotify 配置。
func (gotifyProvider) Validate(cfg map[string]string) error {
	cfg = normalizeConfig(cfg)
	if err := checkConfigKeys(cfg, "server", "token"); err != nil {
		return err
	}
	if err := ValidateEndpoint(cfg["server"], true); err != nil {
		return err
	}
	if strings.TrimSpace(cfg["token"]) == "" {
		return errors.New("Gotify token 不能为空")
	}
	return nil
}

// Send 向 Gotify POST /message（token 走 X-Gotify-Key 头）。
func (gotifyProvider) Send(ctx context.Context, cfg map[string]string, msg Message) error {
	cfg = normalizeConfig(cfg)
	server := strings.TrimRight(strings.TrimSpace(cfg["server"]), "/")
	token := strings.TrimSpace(cfg["token"])
	if err := ValidateEndpoint(server, true); err != nil {
		return newSendError(CategoryPermanent, 0, "Gotify 服务地址不合法")
	}
	if token == "" {
		return newSendError(CategoryPermanent, 0, "未配置 Gotify token")
	}
	msg = NormalizeMessage(msg)
	body, err := json.Marshal(map[string]any{
		"title":    msg.Title,
		"message":  msg.Body,
		"priority": gotifyPriority(msg.Severity),
	})
	if err != nil {
		return newSendError(CategoryPermanent, 0, "构造请求体失败")
	}
	_, err = sendHTTP(ctx, nil, http.MethodPost, server+"/message", map[string]string{
		"Content-Type": "application/json; charset=utf-8",
		"X-Gotify-Key": token,
	}, body)
	return err
}

// gotifyPriority 把严重级别映射成 Gotify 的整数优先级。
func gotifyPriority(severity string) int {
	switch NormalizeSeverity(severity) {
	case SeverityCritical:
		return 8
	case SeverityWarn:
		return 6
	default:
		return 3
	}
}

// barkDefaultServer 是 Bark 官方服务地址（可被配置覆盖，便于自建）。
const barkDefaultServer = "https://api.day.app"

// barkProvider 是 Bark（iOS）渠道。
type barkProvider struct{}

// Kind 返回渠道类型。
func (barkProvider) Kind() string { return "bark" }

// Validate 校验 Bark 配置（key 必填，server 可省略用官方地址）。
func (barkProvider) Validate(cfg map[string]string) error {
	cfg = normalizeConfig(cfg)
	if err := checkConfigKeys(cfg, "server", "key"); err != nil {
		return err
	}
	server := strings.TrimSpace(cfg["server"])
	if server != "" {
		if err := ValidateEndpoint(server, true); err != nil {
			return err
		}
	}
	if strings.TrimSpace(cfg["key"]) == "" {
		return errors.New("Bark key 不能为空")
	}
	return nil
}

// Send 向 Bark POST /push。
func (barkProvider) Send(ctx context.Context, cfg map[string]string, msg Message) error {
	cfg = normalizeConfig(cfg)
	server := strings.TrimRight(strings.TrimSpace(cfg["server"]), "/")
	if server == "" {
		server = barkDefaultServer
	}
	key := strings.TrimSpace(cfg["key"])
	if key == "" {
		return newSendError(CategoryPermanent, 0, "未配置 Bark key")
	}
	msg = NormalizeMessage(msg)
	result, err := postJSON(ctx, server+"/push", map[string]string{
		"device_key": key,
		"title":      msg.Title,
		"body":       msg.Body,
	})
	if err != nil {
		return err
	}
	if code, ok := businessErrorCode(result.Body); ok && code != 200 {
		return newSendError(CategoryPermanent, result.Status, fmt.Sprintf("Bark 返回业务错误码 %d", code))
	}
	return nil
}

// telegramAPIBase 是 Telegram Bot API 默认地址（可用 apiBase 配置覆盖，便于镜像）。
const telegramAPIBase = "https://api.telegram.org"

// telegramProvider 是 Telegram Bot 渠道。
type telegramProvider struct{}

// Kind 返回渠道类型。
func (telegramProvider) Kind() string { return "telegram" }

// Validate 校验 Telegram 配置。
func (telegramProvider) Validate(cfg map[string]string) error {
	cfg = normalizeConfig(cfg)
	if err := checkConfigKeys(cfg, "bottoken", "chatid", "apibase"); err != nil {
		return err
	}
	token := strings.TrimSpace(cfg["bottoken"])
	if token == "" {
		return errors.New("Telegram bot token 不能为空")
	}
	if !validTelegramToken(token) {
		return errors.New("Telegram bot token 含有非法字符")
	}
	if strings.TrimSpace(cfg["chatid"]) == "" {
		return errors.New("Telegram chat_id 不能为空")
	}
	if base := strings.TrimSpace(cfg["apibase"]); base != "" {
		return ValidateHTTPSEndpoint(base)
	}
	return nil
}

// Send 调 Telegram sendMessage。
func (telegramProvider) Send(ctx context.Context, cfg map[string]string, msg Message) error {
	cfg = normalizeConfig(cfg)
	token := strings.TrimSpace(cfg["bottoken"])
	chatID := strings.TrimSpace(cfg["chatid"])
	if token == "" || chatID == "" {
		return newSendError(CategoryPermanent, 0, "Telegram 配置不完整")
	}
	base := strings.TrimRight(strings.TrimSpace(cfg["apibase"]), "/")
	if base == "" {
		base = telegramAPIBase
	}
	msg = NormalizeMessage(msg)
	text := msg.Title
	if msg.Body != "" {
		text += "\n" + msg.Body
	}
	result, err := postJSON(ctx, base+"/bot"+token+"/sendMessage", map[string]any{
		"chat_id":                  chatID,
		"text":                     text,
		"disable_web_page_preview": true,
	})
	if err != nil {
		return err
	}
	// Telegram 错误响应 {"ok":false,"error_code":401,...}；正文可能含描述，不对外回显。
	var resp struct {
		OK        bool `json:"ok"`
		ErrorCode int  `json:"error_code"`
	}
	if json.Unmarshal(result.Body, &resp) == nil && !resp.OK {
		code := resp.ErrorCode
		if code == 0 {
			code = result.Status
		}
		if code == http.StatusUnauthorized || code == http.StatusForbidden {
			return newSendError(CategoryCredentials, result.Status, fmt.Sprintf("凭据被拒绝（HTTP %d）", result.Status))
		}
		return newSendError(CategoryPermanent, result.Status, fmt.Sprintf("Telegram 返回错误码 %d", code))
	}
	return nil
}

// validTelegramToken 校验 bot token 的字符集（防止拼进 URL 路径时注入）。
func validTelegramToken(token string) bool {
	if len(token) > 200 {
		return false
	}
	for _, r := range token {
		ok := r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == ':' || r == '_' || r == '-'
		if !ok {
			return false
		}
	}
	return true
}

// smtpProvider 是 SMTP 邮件渠道。
type smtpProvider struct{}

// Kind 返回渠道类型。
func (smtpProvider) Kind() string { return "smtp" }

// Validate 校验 SMTP 配置。
func (smtpProvider) Validate(cfg map[string]string) error {
	cfg = normalizeConfig(cfg)
	if err := checkConfigKeys(cfg, "host", "port", "user", "pass", "from", "to", "tls"); err != nil {
		return err
	}
	if strings.TrimSpace(cfg["host"]) == "" {
		return errors.New("SMTP 服务器地址不能为空")
	}
	if port := strings.TrimSpace(cfg["port"]); port != "" {
		n, err := strconv.Atoi(port)
		if err != nil || n < 1 || n > 65535 {
			return errors.New("SMTP 端口必须是 1..65535 的整数")
		}
	}
	switch strings.ToLower(strings.TrimSpace(cfg["tls"])) {
	case "", "auto", "starttls", "ssl", "none":
	default:
		return errors.New("SMTP 加密方式只支持 auto / starttls / ssl / none")
	}
	to := splitAddresses(cfg["to"])
	if len(to) == 0 {
		return errors.New("SMTP 收件人（to）不能为空")
	}
	for _, addr := range to {
		if !strings.Contains(addr, "@") {
			return errors.New("SMTP 收件人（to）里有不合法的邮箱地址")
		}
	}
	if from := strings.TrimSpace(cfg["from"]); from != "" && !strings.Contains(from, "@") {
		return errors.New("SMTP 发件人（from）不是合法邮箱地址")
	}
	if user := strings.TrimSpace(cfg["user"]); user != "" && cfg["pass"] == "" {
		return errors.New("SMTP 填了用户名就必须填密码")
	}
	return nil
}

// Send 发送一封纯文本邮件。
//
// 8s 超时由 net.DialTimeout + SetDeadline 保证；STARTTLS/SSL 按配置或端口自动选择。
func (smtpProvider) Send(ctx context.Context, cfg map[string]string, msg Message) error {
	cfg = normalizeConfig(cfg)
	host := strings.TrimSpace(cfg["host"])
	port := strings.TrimSpace(cfg["port"])
	if port == "" {
		port = "587"
	}
	user := strings.TrimSpace(cfg["user"])
	pass := cfg["pass"]
	from := strings.TrimSpace(cfg["from"])
	if from == "" {
		from = user
	}
	to := splitAddresses(cfg["to"])
	if host == "" || len(to) == 0 || from == "" {
		return newSendError(CategoryPermanent, 0, "SMTP 配置不完整")
	}
	msg = NormalizeMessage(msg)

	mode := strings.ToLower(strings.TrimSpace(cfg["tls"]))
	if mode == "" || mode == "auto" {
		if port == "465" {
			mode = "ssl"
		} else {
			mode = "starttls"
		}
	}

	deadline := time.Now().Add(SendTimeout)
	if ctx != nil {
		if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
			deadline = d
		}
	}
	addr := net.JoinHostPort(host, port)
	conn, err := net.DialTimeout("tcp", addr, time.Until(deadline))
	if err != nil {
		if isTimeoutErr(err) {
			return newSendError(CategoryTransient, 0, "SMTP 连接超时")
		}
		return newSendError(CategoryTransient, 0, "SMTP 连接失败")
	}
	defer conn.Close()
	_ = conn.SetDeadline(deadline)

	if mode == "ssl" {
		tlsConn := tls.Client(conn, tlsConfigFor(host))
		if err := tlsConn.Handshake(); err != nil {
			return newSendError(CategoryTransient, 0, "SMTP TLS 握手失败")
		}
		conn = tlsConn
	}
	client, err := smtp.NewClient(conn, host)
	if err != nil {
		return newSendError(CategoryTransient, 0, "SMTP 服务握手失败")
	}
	defer func() { _ = client.Close() }()
	if mode == "starttls" {
		if ok, _ := client.Extension("STARTTLS"); ok {
			if err := client.StartTLS(tlsConfigFor(host)); err != nil {
				return newSendError(CategoryTransient, 0, "SMTP STARTTLS 失败")
			}
		}
	}
	if user != "" {
		auth := smtp.PlainAuth("", user, pass, host)
		if err := client.Auth(auth); err != nil {
			// 认证失败不给底层错误（可能含服务器回显），统一按凭据失败处理。
			return newSendError(CategoryCredentials, 0, "SMTP 认证失败（请检查用户名/密码）")
		}
	}
	if err := client.Mail(from); err != nil {
		return newSendError(CategoryPermanent, 0, "SMTP 发件人被拒绝")
	}
	for _, addr := range to {
		if err := client.Rcpt(addr); err != nil {
			return newSendError(CategoryPermanent, 0, "SMTP 收件人被拒绝")
		}
	}
	w, err := client.Data()
	if err != nil {
		return newSendError(CategoryTransient, 0, "SMTP 数据通道建立失败")
	}
	if _, err := w.Write(buildMailMessage(from, to, msg)); err != nil {
		_ = w.Close()
		return newSendError(CategoryTransient, 0, "SMTP 发送正文失败")
	}
	if err := w.Close(); err != nil {
		return newSendError(CategoryTransient, 0, "SMTP 发送结束失败")
	}
	return nil
}

// buildMailMessage 构造 UTF-8 纯文本邮件（标题 RFC2047 编码，正文 base64）。
func buildMailMessage(from string, to []string, msg Message) []byte {
	subject := mime.BEncoding.Encode("UTF-8", msg.Title)
	var b strings.Builder
	b.WriteString("From: " + from + "\r\n")
	b.WriteString("To: " + strings.Join(to, ", ") + "\r\n")
	b.WriteString("Subject: " + subject + "\r\n")
	b.WriteString("Date: " + msg.Time.Format(time.RFC1123Z) + "\r\n")
	b.WriteString("MIME-Version: 1.0\r\n")
	b.WriteString("Content-Type: text/plain; charset=UTF-8\r\n")
	b.WriteString("Content-Transfer-Encoding: base64\r\n")
	b.WriteString("\r\n")
	encoded := base64.StdEncoding.EncodeToString([]byte(msg.Body))
	for len(encoded) > 76 {
		b.WriteString(encoded[:76] + "\r\n")
		encoded = encoded[76:]
	}
	b.WriteString(encoded + "\r\n")
	return []byte(b.String())
}

// splitAddresses 把收件人配置拆成列表（逗号/分号/空白都认）。
func splitAddresses(raw string) []string {
	fields := strings.FieldsFunc(raw, func(r rune) bool {
		return r == ',' || r == ';' || r == '\n' || r == '\r' || r == ' ' || r == '\t'
	})
	out := make([]string, 0, len(fields))
	for _, f := range fields {
		if v := strings.TrimSpace(f); v != "" {
			out = append(out, v)
		}
	}
	return out
}
