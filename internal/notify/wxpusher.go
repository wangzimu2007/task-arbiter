package notify

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
)

// wxpusherProvider 是 WxPusher 免费个人微信推送渠道。
// 官方标准推送：appToken 放 JSON body，不依赖 Authorization 头。
type wxpusherProvider struct{}

func (wxpusherProvider) Kind() string { return "wxpusher" }

const wxPusherDefaultAPI = "https://wxpusher.zjiecode.com/api/send/message"

func wxPusherSplit(raw string) []string {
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

func (wxpusherProvider) Validate(cfg map[string]string) error {
	cfg = normalizeConfig(cfg)
	if err := checkConfigKeys(cfg, "apptoken", "uids", "topicids", "url", "apiurl"); err != nil {
		return err
	}
	if strings.TrimSpace(cfg["apptoken"]) == "" {
		return errors.New("WxPusher appToken 不能为空")
	}
	uids := wxPusherSplit(cfg["uids"])
	topicIDs := wxPusherSplit(cfg["topicids"])
	if len(uids) == 0 && len(topicIDs) == 0 {
		return errors.New("WxPusher 需要 uids 或 topicIds")
	}
	if len(uids) > 2000 {
		return errors.New("WxPusher 单条消息 UID 不能超过 2000")
	}
	if len(topicIDs) > 5 {
		return errors.New("WxPusher 单条消息 topicId 不能超过 5")
	}
	if err := ValidateHTTPSEndpoint(cfg["apiurl"]); err != nil && strings.TrimSpace(cfg["apiurl"]) != "" {
		return errors.New("WxPusher apiurl 不合法")
	}
	if err := ValidateHTTPSEndpoint(cfg["url"]); err != nil && strings.TrimSpace(cfg["url"]) != "" {
		return errors.New("WxPusher url 不合法")
	}
	return nil
}

func (wxpusherProvider) Send(ctx context.Context, cfg map[string]string, msg Message) error {
	cfg = normalizeConfig(cfg)
	appToken := strings.TrimSpace(cfg["apptoken"])
	uids := wxPusherSplit(cfg["uids"])
	topicIDs := wxPusherSplit(cfg["topicids"])
	if appToken == "" || (len(uids) == 0 && len(topicIDs) == 0) {
		return newSendError(CategoryPermanent, 0, "WxPusher 配置不完整")
	}
	apiURL := strings.TrimSpace(cfg["apiurl"])
	if apiURL == "" {
		apiURL = wxPusherDefaultAPI
	}
	msg = NormalizeMessage(msg)
	content := strings.TrimSpace(msg.Title)
	if content != "" {
		content += "\n"
	}
	content += msg.Body
	bodyMap := map[string]any{
		"appToken":    appToken,
		"content":     content,
		"summary":     clipRunes(strings.TrimSpace(msg.Title), 100),
		"contentType": 1,
	}
	if len(uids) > 0 {
		bodyMap["uids"] = uids
	}
	if len(topicIDs) > 0 {
		bodyMap["topicIds"] = topicIDs
	}
	if u := strings.TrimSpace(cfg["url"]); u != "" {
		bodyMap["url"] = u
	}
	body, _ := json.Marshal(bodyMap)
	res, err := sendHTTP(ctx, nil, http.MethodPost, apiURL, map[string]string{
		"Content-Type": "application/json; charset=utf-8",
	}, body)
	if err != nil {
		return err
	}
	if res.Status < 200 || res.Status >= 300 {
		cat := CategoryPermanent
		if res.Status == http.StatusUnauthorized || res.Status == http.StatusForbidden || res.Status == http.StatusTooManyRequests || res.Status >= 500 {
			cat = CategoryTransient
		}
		return newSendError(cat, res.Status, fmt.Sprintf("WxPusher 返回 HTTP %d", res.Status))
	}
	var out struct {
		Code int    `json:"code"`
		Msg  string `json:"msg"`
	}
	if err := json.Unmarshal(res.Body, &out); err != nil {
		return newSendError(CategoryPermanent, res.Status, "WxPusher 响应不是合法 JSON")
	}
	if out.Code != 1000 {
		cat := CategoryPermanent
		if out.Code == 1003 || out.Code == 1004 { // 频控/临时失败
			cat = CategoryTransient
		}
		return newSendError(cat, res.Status, fmt.Sprintf("WxPusher 业务错误 %d：%s", out.Code, out.Msg))
	}
	return nil
}
