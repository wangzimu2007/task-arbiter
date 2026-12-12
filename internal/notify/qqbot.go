package notify

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// qqbotProvider 是 QQ 官方机器人渠道（QQ 开放平台 Bot API v2）。
// 只走官方 OpenAPI，不使用个人 QQ / OneBot 等非官方协议。
type qqbotProvider struct{}

func (qqbotProvider) Kind() string { return "qqbot" }

const (
	qqBotDefaultTokenURL = "https://bots.qq.com/app/getAppAccessToken" //nolint:gosec // 令牌字段名/前缀，不是密钥
	qqBotDefaultAPIBase  = "https://api.sgroup.qq.com"
)

type qqBotToken struct {
	token   string
	expires time.Time
}

var qqBotTokens = struct {
	sync.Mutex
	m map[string]qqBotToken
}{m: map[string]qqBotToken{}}

func qqBotConfig(cfg map[string]string) (appID, secret, targetType, targetID, tokenURL, apiBase string) {
	cfg = normalizeConfig(cfg)
	appID = strings.TrimSpace(cfg["appid"])
	secret = strings.TrimSpace(cfg["secret"])
	targetType = strings.ToLower(strings.TrimSpace(cfg["targettype"]))
	if targetType == "" {
		targetType = "group"
	}
	targetID = strings.TrimSpace(cfg["targetid"])
	tokenURL = strings.TrimSpace(cfg["tokenurl"])
	if tokenURL == "" {
		tokenURL = qqBotDefaultTokenURL
	}
	apiBase = strings.TrimSpace(cfg["apibase"])
	if apiBase == "" {
		apiBase = qqBotDefaultAPIBase
	}
	return
}

func (qqbotProvider) Validate(cfg map[string]string) error {
	if err := checkConfigKeys(normalizeConfig(cfg), "appid", "secret", "targettype", "targetid", "tokenurl", "apibase"); err != nil {
		return err
	}
	appID, secret, targetType, targetID, tokenURL, apiBase := qqBotConfig(cfg)
	if appID == "" || secret == "" {
		return errors.New("QQ 机器人需要 appid 与 secret")
	}
	if targetType != "group" && targetType != "user" {
		return errors.New("QQ 机器人 targetType 只能是 group/user")
	}
	if targetID == "" {
		return errors.New("QQ 机器人需要 targetId（群 group_openid 或用户 openid）")
	}
	if err := ValidateHTTPSEndpoint(tokenURL); err != nil {
		return errors.New("QQ 机器人 tokenUrl 不合法")
	}
	if err := ValidateHTTPSEndpoint(apiBase); err != nil {
		return errors.New("QQ 机器人 apiBase 不合法")
	}
	return nil
}

func qqBotAccessToken(ctx context.Context, appID, secret, tokenURL string) (string, error) {
	qqBotTokens.Lock()
	if hit, ok := qqBotTokens.m[appID]; ok && time.Now().Before(hit.expires) {
		token := hit.token
		qqBotTokens.Unlock()
		return token, nil
	}
	qqBotTokens.Unlock()

	body, _ := json.Marshal(map[string]string{"appId": appID, "clientSecret": secret})
	res, err := sendHTTP(ctx, nil, http.MethodPost, tokenURL, map[string]string{
		"Content-Type": "application/json",
	}, body)
	if err != nil {
		return "", err
	}
	if res.Status == http.StatusUnauthorized || res.Status == http.StatusForbidden {
		return "", newSendError(CategoryCredentials, res.Status, "QQ 机器人 appid/secret 鉴权失败")
	}
	if res.Status < 200 || res.Status >= 300 {
		return "", newSendError(CategoryPermanent, res.Status, fmt.Sprintf("QQ 机器人 token 端点返回 HTTP %d", res.Status))
	}
	var out struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int    `json:"expires_in"`
	}
	if err := json.Unmarshal(res.Body, &out); err != nil || out.AccessToken == "" {
		return "", newSendError(CategoryPermanent, res.Status, "QQ 机器人 token 响应缺少 access_token")
	}
	ttl := time.Duration(out.ExpiresIn) * time.Second
	if ttl <= 0 {
		ttl = 60 * time.Second
	}
	// 提前刷新，避免边界过期。
	ttl -= 30 * time.Second
	if ttl < 30*time.Second {
		ttl = 30 * time.Second
	}
	qqBotTokens.Lock()
	qqBotTokens.m[appID] = qqBotToken{token: out.AccessToken, expires: time.Now().Add(ttl)}
	qqBotTokens.Unlock()
	return out.AccessToken, nil
}

func (qqbotProvider) Send(ctx context.Context, cfg map[string]string, msg Message) error {
	appID, secret, targetType, targetID, tokenURL, apiBase := qqBotConfig(cfg)
	if appID == "" || secret == "" || targetID == "" {
		return newSendError(CategoryPermanent, 0, "QQ 机器人配置不完整")
	}
	token, err := qqBotAccessToken(ctx, appID, secret, tokenURL)
	if err != nil {
		return err
	}
	path := "/v2/groups/" + url.PathEscape(targetID) + "/messages"
	if targetType == "user" {
		path = "/v2/users/" + url.PathEscape(targetID) + "/messages"
	}
	msg = NormalizeMessage(msg)
	content := strings.TrimSpace(msg.Title)
	if content != "" {
		content += "\n"
	}
	content += msg.Body
	body, _ := json.Marshal(map[string]any{"content": content, "msg_type": 0})
	res, err := sendHTTP(ctx, nil, http.MethodPost, strings.TrimRight(apiBase, "/")+path, map[string]string{
		"Authorization": "QQBot " + token,
		"Content-Type":  "application/json; charset=utf-8",
	}, body)
	if err != nil {
		return err
	}
	if res.Status == http.StatusUnauthorized || res.Status == http.StatusForbidden {
		return newSendError(CategoryCredentials, res.Status, "QQ 机器人 access_token 无效或无发送权限")
	}
	if res.Status < 200 || res.Status >= 300 {
		return newSendError(CategoryPermanent, res.Status, fmt.Sprintf("QQ 机器人发送返回 HTTP %d", res.Status))
	}
	var out struct {
		ErrCode int    `json:"err_code"`
		Message string `json:"message"`
	}
	if json.Unmarshal(res.Body, &out) == nil && out.ErrCode != 0 {
		return newSendError(CategoryPermanent, res.Status, fmt.Sprintf("QQ 机器人业务错误 %d：%s", out.ErrCode, out.Message))
	}
	return nil
}
