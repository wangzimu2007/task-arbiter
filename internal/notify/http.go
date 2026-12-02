package notify

// 渠道发送的 HTTP 基础设施（T42）：URL 安全校验、统一超时、响应上限、错误分类。
//
// 安全要求（硬约束）：
//   - 默认只允许 https://；http:// 仅当主机是 loopback/私网（本机假服务、自建 ntfy
//     /gotify/bark 常见），且由各 provider 显式声明「允许私网 http」；
//   - 不跟随重定向（避免 token 被 302 带到别的域）；
//   - 单次请求 8s 超时、响应体最多读 64KB；
//   - 错误文本**不含 URL / token / 响应正文**（会进 API 响应、日志、发送记录）。
//
// 错误分类决定分发器是否重试：
//   - 临时错误（超时 / 网络不可达 / 429 / 5xx）：指数退避重试；
//   - 永久错误（其它 4xx / 3xx）：不重试；
//   - 凭据错误（401/403 或 provider 判定的认证失败）：不重试、记 auth_failed，
//     **不自动禁用渠道**（用户可能只是临时改错/服务端抖动；自动禁用会让故障静默，
//     改为在发送记录里显式标出，由用户在渠道页处理）。

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	// SendTimeout 是单次渠道发送的 HTTP 超时（需求硬约束 8 秒）。
	SendTimeout = 8 * time.Second
	// MaxRespBytes 是响应体读取上限（正常响应只有几十~几百字节，防呆）。
	MaxRespBytes = 64 << 10
	// MaxEndpointLen 是渠道 URL 长度上限（与旧微信 URL 校验同口径）。
	MaxEndpointLen = 500
)

// ErrorCategory 是发送错误分类（分发器据此决定重试）。
type ErrorCategory int

const (
	// CategoryPermanent 永久错误：配置/请求本身有问题，重试无意义。
	CategoryPermanent ErrorCategory = iota + 1
	// CategoryTransient 临时错误：超时/网络/5xx/429，可重试。
	CategoryTransient
	// CategoryCredentials 凭据失败：401/403 或认证被拒，重试无意义。
	CategoryCredentials
)

// SendError 是渠道发送的结构化错误。
//
// Message 必须是**脱敏后的固定文案**（可带 HTTP 状态码），绝不能拼接原始错误
// （url.Error 会带完整 URL，可能含 token）。
type SendError struct {
	Category ErrorCategory
	// Status 是 HTTP 状态码（非 HTTP 渠道为 0）。
	Status  int
	Message string
}

// Error 实现 error。
func (e *SendError) Error() string { return e.Message }

// newSendError 构造结构化发送错误。
func newSendError(cat ErrorCategory, status int, msg string) *SendError {
	return &SendError{Category: cat, Status: status, Message: msg}
}

// IsRetryable 判断错误是否值得重试（只有临时错误重试）。
func IsRetryable(err error) bool {
	var se *SendError
	if errors.As(err, &se) {
		return se.Category == CategoryTransient
	}
	return false
}

// IsCredentialError 判断是否凭据失败（发送记录标记 auth_failed）。
func IsCredentialError(err error) bool {
	var se *SendError
	return errors.As(err, &se) && se.Category == CategoryCredentials
}

// DefaultHTTPClient 返回渠道发送用的 HTTP 客户端：
// 8s 超时、不跟随重定向、**不读系统代理**（避免 token 经过不可信的本地代理）。
func DefaultHTTPClient() *http.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	return &http.Client{
		Timeout:   SendTimeout,
		Transport: transport,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			// 不跟随任何重定向：webhook 的安全前提是「发到我校验过的那一个地址」。
			return http.ErrUseLastResponse
		},
	}
}

// ValidateHTTPSEndpoint 校验只允许 https 的渠道 URL（webhook/Server酱/pushplus 等）。
func ValidateHTTPSEndpoint(raw string) error {
	return validateEndpoint(raw, false)
}

// ValidateEndpoint 校验渠道 URL：scheme 必须是 https；allowPrivateHTTP=true 时允许
// http:// 但仅限 loopback/私网主机（本机自建 ntfy/gotify/bark）。
func ValidateEndpoint(raw string, allowPrivateHTTP bool) error {
	return validateEndpoint(raw, allowPrivateHTTP)
}

// validateEndpoint 是 URL 校验的实现。
func validateEndpoint(raw string, allowPrivateHTTP bool) error {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return errors.New("服务地址不能为空")
	}
	if len(raw) > MaxEndpointLen {
		return fmt.Errorf("服务地址太长（上限 %d 字符）", MaxEndpointLen)
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return errors.New("服务地址不是合法的 URL")
	}
	if u.User != nil {
		// URL 里带 user:pass 会进日志/发送记录，且各 provider 都用 header/body 传凭据。
		return errors.New("服务地址不能包含用户名/密码（请用单独的 token 字段）")
	}
	switch strings.ToLower(u.Scheme) {
	case "https":
		return nil
	case "http":
		if !allowPrivateHTTP {
			return errors.New("服务地址必须是 https://（该渠道不支持 http 明文）")
		}
		if !isPrivateHost(u.Hostname()) {
			return errors.New("http:// 只允许本机或私网地址（否则请用 https://）")
		}
		return nil
	default:
		return errors.New("服务地址必须以 https:// 开头")
	}
}

// isPrivateHost 判断主机是否是 loopback / 私网地址（不做 DNS 解析，只看字面量）。
func isPrivateHost(host string) bool {
	host = strings.ToLower(strings.TrimSpace(host))
	if host == "" {
		return false
	}
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(strings.Trim(host, "[]"))
	if ip == nil {
		return false
	}
	return ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast()
}

// httpResult 是一次 HTTP 调用成功（2xx）时的结果。
type httpResult struct {
	Status int
	Body   []byte
}

// httpClientCtxKey 是 context 里携带「带信任测试证书的 HTTP 客户端」的键。
//
// 为什么用 context 而不是包级变量：Manager 与单测可能并存多个实例（不同 httptest
// 服务/不同 TLS 根证书），包级变量会互相覆盖；Provider 接口是需求钉死的（不带
// client 参数），所以用 ctx 随调用传递是侵入最小、并发安全的方式。
type httpClientCtxKey struct{}

// withHTTPClient 把 HTTP 客户端塞进 context（Manager 与单测用）。
func withHTTPClient(ctx context.Context, client *http.Client) context.Context {
	if client == nil {
		return ctx
	}
	return context.WithValue(ctx, httpClientCtxKey{}, client)
}

// httpClientFromContext 取 context 里的 HTTP 客户端（没有返回 nil）。
func httpClientFromContext(ctx context.Context) *http.Client {
	if ctx == nil {
		return nil
	}
	if c, ok := ctx.Value(httpClientCtxKey{}).(*http.Client); ok {
		return c
	}
	return nil
}

// sendHTTP 发一次 HTTP 请求并按状态码分类错误。
//
// 返回：
//   - result != nil 且 err == nil：2xx；
//   - result != nil 且 err != nil：非 2xx（provider 可读 body 判断业务错误码，
//     但不得把 body 拼进对外错误文本）；
//   - result == nil：网络/超时错误。
func sendHTTP(ctx context.Context, client *http.Client, method, rawURL string, headers map[string]string, body []byte) (*httpResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if client == nil {
		client = httpClientFromContext(ctx)
	}
	if client == nil {
		client = DefaultHTTPClient()
	}
	// 单次请求最多 8s：即使分发层的 ctx 更长也不让一个端点占着不放。
	if _, has := ctx.Deadline(); !has {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, SendTimeout)
		defer cancel()
	}
	var reader io.Reader
	if len(body) > 0 {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, rawURL, reader)
	if err != nil {
		return nil, newSendError(CategoryPermanent, 0, "请求地址不合法")
	}
	req.Header.Set("User-Agent", "task-arbiter-notify")
	for k, v := range headers {
		if strings.TrimSpace(k) == "" {
			continue
		}
		req.Header.Set(k, v)
	}
	resp, err := client.Do(req)
	if err != nil {
		if isTimeoutErr(err) || errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return nil, newSendError(CategoryTransient, 0, "发送超时")
		}
		return nil, newSendError(CategoryTransient, 0, "网络请求失败（地址不可达或被拒绝）")
	}
	defer resp.Body.Close()
	raw, readErr := io.ReadAll(io.LimitReader(resp.Body, MaxRespBytes))
	if readErr != nil {
		if isTimeoutErr(readErr) {
			return nil, newSendError(CategoryTransient, resp.StatusCode, "读取响应超时")
		}
		return nil, newSendError(CategoryTransient, resp.StatusCode, "读取响应失败")
	}
	result := &httpResult{Status: resp.StatusCode, Body: raw}
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return result, nil
	}
	// 非 2xx：按状态码分类，错误文本只带状态码，不带响应正文（可能回显 token）。
	return result, classifyStatus(resp.StatusCode)
}

// classifyStatus 把 HTTP 状态码映射成结构化错误。
func classifyStatus(status int) *SendError {
	switch {
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return newSendError(CategoryCredentials, status, fmt.Sprintf("凭据被拒绝（HTTP %d）", status))
	case status == http.StatusTooManyRequests:
		return newSendError(CategoryTransient, status, "服务限流（HTTP 429）")
	case status >= 500:
		return newSendError(CategoryTransient, status, fmt.Sprintf("服务端错误（HTTP %d）", status))
	case status >= 300 && status < 400:
		return newSendError(CategoryPermanent, status, fmt.Sprintf("服务返回重定向（HTTP %d），不支持跟随", status))
	default:
		return newSendError(CategoryPermanent, status, fmt.Sprintf("请求被拒绝（HTTP %d）", status))
	}
}

// tlsConfigFor 构造 SMTP TLS 配置（只信任系统根证书，不做 InsecureSkipVerify）。
func tlsConfigFor(host string) *tls.Config {
	return &tls.Config{ServerName: host, MinVersion: tls.VersionTLS12}
}

// checkConfigKeys 校验 provider 配置只含允许的键（返回未知键名，不返回值）。
func checkConfigKeys(cfg map[string]string, allowed ...string) error {
	allow := make(map[string]bool, len(allowed))
	for _, k := range allowed {
		allow[k] = true
	}
	var unknown []string
	for k := range cfg {
		if !allow[strings.ToLower(strings.TrimSpace(k))] {
			unknown = append(unknown, k)
		}
	}
	if len(unknown) > 0 {
		return fmt.Errorf("未知的配置项：%s", strings.Join(unknown, "、"))
	}
	return nil
}
