package notify

// 微信推送的**发送层**（T36 补：从桌面端挪到服务端）。
//
// 为什么挪：T36 把 settings.notifyWechatURL 从所有 API 响应里脱敏后，桌面端
// 再也读不到真实 URL，`App.WechatPush` 直接发微信必然 skipped。现在由服务端
// 读库里的真实 URL 发送（只有服务端持有密钥），桌面端只调
// `POST /api/notify/wechat` 转发（前端调用方式不变）。
//
// 约定：
//   - 本文件只做网络 I/O + 消息规范化，不读库/不判断免打扰（调用方负责）；
//   - 错误信息**不含推送 URL**（响应会到前端、日志会落盘，URL 等同密码）。

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

const (
	// WechatTimeout 是微信推送单次请求超时（需求硬约束 8 秒）。
	WechatTimeout = 8 * time.Second
	// MaxWechatRespBytes 是推送响应读取上限（正常响应只有几十字节，防呆）。
	MaxWechatRespBytes = 1 << 20
	// MaxWechatTitleLen / MaxWechatBodyLen 是推送正文上限（应用内通知中心不限）。
	MaxWechatTitleLen = 100
	MaxWechatBodyLen  = 2000
	// DefaultWechatTitle 是标题为空时的兜底（不能给用户推一条无标题通知）。
	DefaultWechatTitle = "任务仲裁"
)

// NormalizeWechatMessage 规范推送标题/正文：trim、按 rune 截断、空标题兜底。
func NormalizeWechatMessage(title, desp string) (string, string) {
	title = clipRunes(strings.TrimSpace(title), MaxWechatTitleLen)
	desp = clipRunes(strings.TrimSpace(desp), MaxWechatBodyLen)
	if title == "" {
		title = DefaultWechatTitle
	}
	return title, desp
}

// clipRunes 截断到最多 n 个字符（按 rune，不切坏多字节字符）。
func clipRunes(s string, n int) string {
	if n <= 0 {
		return ""
	}
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n])
}

// SendWechat 向 rawURL POST JSON {title,desp}（Server酱 v3 等兼容服务）。
//
// 返回的错误文本**不含 URL**（URL 等同密码：会出现在前端提示、desktop.log /
// service.log 里）；具体网络错误只给分类，不拼底层 err（底层 err 也常带 URL）。
func SendWechat(client *http.Client, rawURL, title, desp string) error {
	rawURL = strings.TrimSpace(rawURL)
	if rawURL == "" {
		return errors.New("未配置微信推送 URL")
	}
	if err := ValidateWechatURL(rawURL); err != nil {
		return errors.New("推送 URL 不合法")
	}
	title, desp = NormalizeWechatMessage(title, desp)
	payload, err := json.Marshal(map[string]string{"title": title, "desp": desp})
	if err != nil {
		return errors.New("构造推送请求体失败")
	}
	req, err := http.NewRequest(http.MethodPost, rawURL, bytes.NewReader(payload))
	if err != nil {
		return errors.New("推送 URL 不合法")
	}
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	req.Header.Set("User-Agent", "task-arbiter-server")
	if client == nil {
		client = &http.Client{Timeout: WechatTimeout}
	}
	resp, err := client.Do(req)
	if err != nil {
		if isTimeoutErr(err) {
			return fmt.Errorf("请求超时（%d 秒），请检查网络或推送地址", int(WechatTimeout/time.Second))
		}
		return errors.New("网络请求失败（地址不可达或被拒绝）")
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, MaxWechatRespBytes))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("推送服务返回 HTTP %d", resp.StatusCode)
	}
	return nil
}

// isTimeoutErr 判断是否超时（context deadline 或 net.Error.Timeout）。
func isTimeoutErr(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var ne interface{ Timeout() bool }
	return errors.As(err, &ne) && ne.Timeout()
}
