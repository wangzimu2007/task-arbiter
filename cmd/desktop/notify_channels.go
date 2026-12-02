//go:build windows

// 桌面通知渠道绑定（T42；给 T43 渠道管理 UI 用）。
//
// 分工：规则/存储/发送全在服务端（internal/notify + internal/apibase），桌面层只把
// 请求转发到同一套 HTTP 路由（本地库模式经 HandleJSON 进程内直达，服务模式走 HTTP）。
// 这样渠道密钥永远不经过前端/桌面进程，UI 拿到的只有脱敏摘要。
package main

import (
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"
	"strings"
)

// ListNotifyChannels 返回渠道列表（脱敏）+ 支持的渠道类型。
//
// 响应形状：{"channels":[ChannelSummary...],"types":["webhook",...]}。
func (a *App) ListNotifyChannels() (string, error) {
	out, code := a.srv.HandleJSON("GET", "/api/notify/channels", nil)
	return a.result(out, code)
}

// SaveNotifyChannel 新建或更新一个渠道。
//
// body 是渠道 JSON（字段见 docs/NOTIFICATIONS.md）：带非空 id → PUT 更新，否则 POST 新建。
// 更新时 config 按键合并（空值删除该键），未提到的配置保持原值 —— 前端不需要回填密钥。
func (a *App) SaveNotifyChannel(body string) (string, error) {
	var req struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal([]byte(body), &req); err != nil {
		return "", fmt.Errorf("渠道配置不是合法 JSON：%v", err)
	}
	method := "POST"
	path := "/api/notify/channels"
	if id := strings.TrimSpace(req.ID); id != "" {
		method = "PUT"
		path += "/" + url.PathEscape(id)
	}
	out, code := a.srv.HandleJSON(method, path, []byte(body))
	return a.result(out, code)
}

// DeleteNotifyChannel 删除一个渠道（密钥随文件一起消失）。
func (a *App) DeleteNotifyChannel(id string) (string, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return "", fmt.Errorf("渠道 id 不能为空")
	}
	out, code := a.srv.HandleJSON("DELETE", "/api/notify/channels/"+url.PathEscape(id), nil)
	return a.result(out, code)
}

// TestNotifyChannel 向指定渠道发一条测试消息（不受开关/级别/免打扰影响）。
func (a *App) TestNotifyChannel(id string) (string, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return "", fmt.Errorf("渠道 id 不能为空")
	}
	out, code := a.srv.HandleJSON("POST", "/api/notify/channels/"+url.PathEscape(id)+"/test", []byte("{}"))
	return a.result(out, code)
}

// ListNotifyDeliveries 返回最近发送记录（新的在前；limit 0 = 默认 50）。
func (a *App) ListNotifyDeliveries(limit int) (string, error) {
	path := "/api/notify/deliveries"
	if limit > 0 {
		path += "?limit=" + strconv.Itoa(limit)
	}
	out, code := a.srv.HandleJSON("GET", path, nil)
	return a.result(out, code)
}
