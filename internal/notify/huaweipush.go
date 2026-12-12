package notify

// 华为 Push Kit provider（T44）：**骨架实现，默认不启用**。
//
// 适用范围：HarmonyOS NEXT（纯血鸿蒙）设备。HarmonyOS 4 及以下没有 Push Kit 的
// 设备 token 体系，请改用微信 / 邮件 / webhook 等渠道（见 docs/NOTIFICATIONS.md）。
//
// 官方发送流程（两步）：
//  1. 用 appId + appSecret 走 OAuth2 client_credentials 换 access_token：
//     POST https://oauth-login.cloud.huawei.com/oauth2/v3/token
//     Content-Type: application/x-www-form-urlencoded
//     grant_type=client_credentials&client_id=<appId>&client_secret=<appSecret>
//     返回 {"access_token":"...","expires_in":3600}，缓存到过期前；
//  2. 带 Authorization: Bearer <token> POST 到
//     https://push-api.cloud.huawei.com/v1/{appId}/messages:send，
//     发一条 notification + data 消息（target token / title / body / importance）。
//
// 「默认禁用」的实现语义：provider 注册后**不会自动创建渠道**；未配置时
// Validate / Send 直接返回「未配置」错误，**不发起任何网络请求**。用户必须在
// 设置 → 通知 → 通知渠道里显式新建，并自己打开启用开关。
//
// 安全约定（与其它 provider 一致）：
//   - appSecret / deviceToken / access_token 绝不写日志、不进错误文本、不进审计；
//   - 错误只含 HTTP 状态码 / 华为业务错误码，不拼 URL、响应正文；
//   - 8s 超时、响应体 64KB 上限（见 http.go），不跟随重定向；
//   - tokenURL / pushURL 只允许 https，是本 provider 的实现细节兼测试注入点。
//
// 本文件只用标准库（net/http），不引入任何第三方依赖。

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	// huaweiPushTokenURLDefault 是华为 OAuth2 token 端点（官方）。
	huaweiPushTokenURLDefault = "https://oauth-login.cloud.huawei.com/oauth2/v3/token" //nolint:gosec // 请求头/文件名/公开端点/环境变量前缀，不是凭据
	// huaweiPushSendURLDefault 是华为 Push Kit 发消息端点；{appId} 会在发送前替换。
	huaweiPushSendURLDefault = "https://push-api.cloud.huawei.com/v1/{appId}/messages:send"
	// huaweiPushNotConfigured 是「未配置」的固定中文错误（需求原文）。
	huaweiPushNotConfigured = "华为 Push Kit 未配置：需要 appId/appSecret/deviceToken（AppGallery Connect 创建应用并启用 Push Kit）"
	// huaweiPushSuccessCode 是华为 Push API 的成功业务码。
	huaweiPushSuccessCode = "80000000"
	// huaweiPushMaxAppIDLen 是 appId 长度防呆上限（AGC 应用 ID 是纯数字）。
	huaweiPushMaxAppIDLen = 64
	// huaweiPushTokenTTLFallback 是响应缺 expires_in 时的保守缓存时长。
	huaweiPushTokenTTLFallback = time.Hour
	// huaweiPushTokenSafetyWindow 是 token 缓存提前量（避免边界上用到刚过期的 token）。
	huaweiPushTokenSafetyWindow = time.Minute
)

// huaweiPushConfigKeys 是允许的配置键（与 UI 字段 schema 必须一致）。
var huaweiPushConfigKeys = []string{"appid", "appsecret", "devicetoken", "tokenurl", "pushurl"}

// huaweiPushProvider 是华为 Push Kit 渠道实现（无状态；token 缓存是包级共享的）。
type huaweiPushProvider struct{}

// Kind 返回渠道类型。
func (huaweiPushProvider) Kind() string { return "huaweipush" }

// Validate 校验华为 Push Kit 配置。
//
// 错误文本只描述字段问题，绝不回显配置值（appSecret/deviceToken 可能是密钥）。
func (huaweiPushProvider) Validate(cfg map[string]string) error {
	cfg = normalizeConfig(cfg)
	if err := checkConfigKeys(cfg, huaweiPushConfigKeys...); err != nil {
		return err
	}
	appID := strings.TrimSpace(cfg["appid"])
	if appID == "" || strings.TrimSpace(cfg["appsecret"]) == "" || strings.TrimSpace(cfg["devicetoken"]) == "" {
		return errors.New(huaweiPushNotConfigured)
	}
	if !validHuaweiPushAppID(appID) {
		return errors.New("华为 Push Kit appId 必须是数字（AppGallery Connect 应用 ID）")
	}
	if tokenURL := strings.TrimSpace(cfg["tokenurl"]); tokenURL != "" {
		if err := ValidateHTTPSEndpoint(tokenURL); err != nil {
			return fmt.Errorf("华为 Push Kit tokenURL 不合法：%w", err)
		}
	}
	if pushURL := strings.TrimSpace(cfg["pushurl"]); pushURL != "" {
		// 默认地址带 {appId} 占位符，先替换再校验。
		if err := ValidateHTTPSEndpoint(strings.ReplaceAll(pushURL, "{appId}", appID)); err != nil {
			return fmt.Errorf("华为 Push Kit pushURL 不合法：%w", err)
		}
	}
	return nil
}

// Send 发送一条 notification + data 消息（骨架实现：取 token → 发 push）。
//
// 未配置 / 配置非法时直接返回错误且**不发起网络请求**；发送错误均为脱敏的
// *SendError（不含 appSecret / deviceToken / access_token / URL）。
func (p huaweiPushProvider) Send(ctx context.Context, cfg map[string]string, msg Message) error {
	cfg = normalizeConfig(cfg)
	// 先做完整校验：未配置在这里短路，保证「默认禁用」语义（不发任何请求）。
	if err := p.Validate(cfg); err != nil {
		return newSendError(CategoryPermanent, 0, err.Error())
	}
	appID := strings.TrimSpace(cfg["appid"])
	appSecret := strings.TrimSpace(cfg["appsecret"])
	deviceToken := strings.TrimSpace(cfg["devicetoken"])
	tokenURL := strings.TrimSpace(cfg["tokenurl"])
	if tokenURL == "" {
		tokenURL = huaweiPushTokenURLDefault
	}
	pushURL := strings.TrimSpace(cfg["pushurl"])
	if pushURL == "" {
		pushURL = huaweiPushSendURLDefault
	}
	pushURL = strings.ReplaceAll(pushURL, "{appId}", appID)

	msg = NormalizeMessage(msg)
	accessToken, err := fetchHuaweiPushToken(ctx, appID, appSecret, tokenURL)
	if err != nil {
		return err
	}
	payload, err := json.Marshal(huaweiPushPayload(msg, deviceToken))
	if err != nil {
		return newSendError(CategoryPermanent, 0, "构造华为 Push 请求体失败")
	}
	result, err := sendHTTP(ctx, nil, http.MethodPost, pushURL, map[string]string{
		"Authorization": "Bearer " + accessToken,
		"Content-Type":  "application/json; charset=utf-8",
	}, payload)
	if err != nil {
		return err
	}
	if len(result.Body) >= MaxRespBytes {
		return newSendError(CategoryPermanent, result.Status, "华为 Push 响应体超过上限")
	}
	return classifyHuaweiPushResult(result)
}

// validHuaweiPushAppID 校验 appId：AGC 应用 ID 是纯数字（防把密钥填错字段/注入 URL）。
func validHuaweiPushAppID(appID string) bool {
	if appID == "" || len(appID) > huaweiPushMaxAppIDLen {
		return false
	}
	for _, r := range appID {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// huaweiPushToken 是进程内缓存的 access_token。
type huaweiPushToken struct {
	accessToken string
	expiresAt   time.Time
}

// huaweiPushTokenCache 是包级 token 缓存（Manager 串行发送，但仍用锁保证安全）。
//
// 用包级缓存而不是渠道结构体字段：ProviderFor 每次返回新的值类型实例，渠道配置
// 里也不能回写 access_token（那是运行时凭据，不该落盘）。
var huaweiPushTokenCache = struct {
	mu    sync.Mutex
	items map[string]huaweiPushToken
}{items: map[string]huaweiPushToken{}}

// fetchHuaweiPushToken 取 access_token：缓存命中直接返回，否则走 OAuth2
// client_credentials 换新 token 并缓存到过期前（留 1 分钟提前量）。
func fetchHuaweiPushToken(ctx context.Context, appID, appSecret, tokenURL string) (string, error) {
	key := appID + "\x00" + appSecret + "\x00" + tokenURL
	now := time.Now()
	if token, ok := loadHuaweiPushToken(key, now); ok {
		return token, nil
	}
	form := url.Values{}
	form.Set("grant_type", "client_credentials")
	form.Set("client_id", appID)
	form.Set("client_secret", appSecret)
	result, err := sendHTTP(ctx, nil, http.MethodPost, tokenURL, map[string]string{
		"Content-Type": "application/x-www-form-urlencoded; charset=utf-8",
	}, []byte(form.Encode()))
	if err != nil {
		return "", err
	}
	if len(result.Body) >= MaxRespBytes {
		return "", newSendError(CategoryPermanent, result.Status, "华为 Push token 响应体超过上限")
	}
	var resp struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int64  `json:"expires_in"`
	}
	if err := json.Unmarshal(result.Body, &resp); err != nil {
		return "", newSendError(CategoryPermanent, result.Status, "华为 Push token 响应格式不正确")
	}
	accessToken := strings.TrimSpace(resp.AccessToken)
	if accessToken == "" {
		return "", newSendError(CategoryPermanent, result.Status, "华为 Push token 响应格式不正确")
	}
	ttl := huaweiPushTokenTTL(resp.ExpiresIn)
	storeHuaweiPushToken(key, accessToken, now.Add(ttl))
	return accessToken, nil
}

// huaweiPushTokenTTL 把 expires_in 换算成缓存时长（至少留 1 分钟安全窗口的 1/10，
// 短有效期时按比例缩，避免 expires_in 很小时算出负 TTL）。
func huaweiPushTokenTTL(expiresIn int64) time.Duration {
	if expiresIn <= 0 {
		return huaweiPushTokenTTLFallback - huaweiPushTokenSafetyWindow
	}
	ttl := time.Duration(expiresIn) * time.Second
	safety := huaweiPushTokenSafetyWindow
	if ttl/10 < safety {
		safety = ttl / 10
	}
	out := ttl - safety
	if out <= 0 {
		out = ttl
	}
	return out
}

// loadHuaweiPushToken 读缓存（过期视为未命中）。
func loadHuaweiPushToken(key string, now time.Time) (string, bool) {
	huaweiPushTokenCache.mu.Lock()
	defer huaweiPushTokenCache.mu.Unlock()
	tok, ok := huaweiPushTokenCache.items[key]
	if !ok || !now.Before(tok.expiresAt) {
		return "", false
	}
	return tok.accessToken, true
}

// storeHuaweiPushToken 写缓存（顺手清掉过期项，避免长期运行后 map 只增不减）。
func storeHuaweiPushToken(key, accessToken string, expiresAt time.Time) {
	huaweiPushTokenCache.mu.Lock()
	defer huaweiPushTokenCache.mu.Unlock()
	if huaweiPushTokenCache.items == nil {
		huaweiPushTokenCache.items = map[string]huaweiPushToken{}
	}
	now := time.Now()
	for k, tok := range huaweiPushTokenCache.items {
		if !now.Before(tok.expiresAt) {
			delete(huaweiPushTokenCache.items, k)
		}
	}
	huaweiPushTokenCache.items[key] = huaweiPushToken{accessToken: accessToken, expiresAt: expiresAt}
}

// resetHuaweiPushTokenCache 清空进程内 token 缓存（仅供单测使用）。
func resetHuaweiPushTokenCache() {
	huaweiPushTokenCache.mu.Lock()
	defer huaweiPushTokenCache.mu.Unlock()
	huaweiPushTokenCache.items = map[string]huaweiPushToken{}
}

// huaweiPushPayload 构造华为 Push 消息体：
//
//	{validate_only:false, message:{notification:{title,body}, data:"<json 字符串>",
//	 android:{notification:{importance}}, token:[deviceToken]}}
//
// data 必须是 JSON **字符串**（官方要求），只放 event/severity/time，避免正文重复
// 挤占 data 的 4KB 配额；message.notification 负责展示标题与正文。
func huaweiPushPayload(msg Message, deviceToken string) map[string]any {
	dataJSON, err := json.Marshal(map[string]string{
		"severity": msg.Severity,
		"event":    msg.Event,
		"time":     msg.Time.Format(time.RFC3339),
	})
	if err != nil {
		dataJSON = []byte("{}")
	}
	return map[string]any{
		"validate_only": false,
		"message": map[string]any{
			"notification": map[string]string{
				"title": msg.Title,
				"body":  msg.Body,
			},
			"data": string(dataJSON),
			// HarmonyOS 通知渠道不读 android.notification，但该块是官方消息体的一
			// 部分（Android 设备/兼容场景使用）；保留并做 severity→importance 映射。
			"android": map[string]any{
				"notification": map[string]string{
					"importance": huaweiPushImportance(msg.Severity),
				},
			},
			"token": []string{deviceToken},
		},
	}
}

// huaweiPushImportance 把严重级别映射成华为通知重要性（LOW / NORMAL / HIGH）。
func huaweiPushImportance(severity string) string {
	switch NormalizeSeverity(severity) {
	case SeverityCritical:
		return "HIGH"
	case SeverityWarn:
		return "NORMAL"
	default:
		return "LOW"
	}
}

// classifyHuaweiPushResult 检查华为业务码：code=80000000 为成功，其它为失败。
//
// 错误只带业务码（数字字符串），**不带 msg**：msg 可能回显 token 前后缀等敏感内容。
func classifyHuaweiPushResult(result *httpResult) error {
	if result == nil {
		return newSendError(CategoryTransient, 0, "没有收到响应")
	}
	var raw map[string]any
	if err := json.Unmarshal(result.Body, &raw); err != nil {
		// 2xx 但正文不是 JSON：没有业务码可判断，按成功处理（避免误报）。
		return nil
	}
	code := ""
	switch v := raw["code"].(type) {
	case string:
		code = strings.TrimSpace(v)
	case float64:
		if v == float64(int64(v)) {
			code = strconv.FormatInt(int64(v), 10)
		}
	}
	if code == "" {
		return nil
	}
	if code == huaweiPushSuccessCode {
		return nil
	}
	return newSendError(CategoryPermanent, result.Status, fmt.Sprintf("华为 Push 返回业务错误码 %s", code))
}
