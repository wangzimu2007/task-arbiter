package main

// arbiter HTTP 客户端：把 MCP 工具调用翻译成 arbiter 的 REST 调用。
//
// 设计要点：
//   - **不发送 X-Arbiter-Client: desktop**。桌面端豁免 AI 访问模式，MCP 若带这个头
//     就等于绕过了档位限制；普通工具必须受当前档位约束（被拦时拿结构化 403，
//     由上层决定是否让用户批准切档）。
//   - 令牌启动时读一次（见 main.go 的 loadToken），有就带 X-Arbiter-Token：
//     严格模式 / 局域网档位下所有请求都要令牌，等 403 再读会让第一次调用必然失败。
//   - 非 2xx 把响应体**原样**透传并置 isError：403 里的 hint / suggested_preset /
//     can_switch 要能被 DSH 看到，不能改写成自定义错误文案。
//   - 超时 8s：本机回环正常是毫秒级，8s 只兜住「进程在但不回话」。
//   - 服务地址为空时每次调用前重新发现一次：用户可以先起 DSH、后起 arbiter。

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

const (
	// requestTimeout 是单次 HTTP 请求超时。
	requestTimeout = 8 * time.Second
	// maxResponseBytes 防御异常大响应（正常 /api/state 是几十 KB；给到 8MB 足够）。
	maxResponseBytes = 8 << 20
)

// headerLANToken 是局域网令牌头（与 apibase.HeaderLANToken 一致；不 import 是为了精简依赖）。
const headerLANToken = "X-Arbiter-Token"

// Client 是 arbiter HTTP 客户端。
type Client struct {
	// BaseURL 是显式指定的基址（-url / ARBITER_URL）；空 = 按公布文件自动发现。
	BaseURL string
	// Token 是局域网令牌；空 = 不发令牌头。
	Token string
	// HTTP 是底层客户端（测试可换成短超时）。
	HTTP *http.Client
	// Debugf 非空时把请求日志写 stderr（-debug）。
	Debugf func(format string, args ...any)

	mu   sync.Mutex
	base string // 自动发现成功后缓存；找不到时保持空，下次调用再发现
}

// newClient 建客户端；base 为空表示走服务发现。
func newClient(base, token string) *Client {
	return &Client{
		BaseURL: normalizeBase(base),
		Token:   strings.TrimSpace(token),
		HTTP:    &http.Client{Timeout: requestTimeout},
	}
}

// debugf 在 -debug 时打一行日志到 stderr（绝不写 stdout，stdout 只跑 JSON-RPC）。
func (c *Client) debugf(format string, args ...any) {
	if c.Debugf != nil {
		c.Debugf(format, args...)
	}
}

// Base 返回当前要连的基址；找不到服务返回空串（调用方负责报错）。
func (c *Client) Base() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.BaseURL != "" {
		return c.BaseURL
	}
	if c.base != "" {
		return c.base
	}
	if base, source := discoverBase(""); base != "" {
		c.base = base
		c.debugf("服务发现命中：%s（来源 %s）", base, source)
	}
	return c.base
}

// errServiceNotFound 是「一个候选都没有」的规范化错误：带上排查指引与 arbiter_health 提示。
func errServiceNotFound() error {
	return errors.New("未发现 task-arbiter 服务：已尝试 -url / ARBITER_URL、" +
		"%PROGRAMDATA%\\arbiter\\service-addr.json、%LOCALAPPDATA%\\arbiter\\service-addr.json " +
		"与 data\\addr.txt。请先启动 arbiter 服务（arbiter serve 或 Windows 服务），" +
		"或用 -url / ARBITER_URL 指定地址；启动后可用 arbiter_health 复检连接（本进程会自动重新发现）。")
}

// doRequest 发一次请求，返回状态码与响应体原文。
//
// body 为 nil 时不带请求体（GET）；否则序列化成 JSON。
// 连接层错误会包装成带排查提示的中文错误（tool 结果里置 isError=true）。
func (c *Client) doRequest(ctx context.Context, method, path string, query url.Values, body any) (int, []byte, error) {
	base := c.Base()
	if base == "" {
		return 0, nil, errServiceNotFound()
	}
	target := base + path
	if len(query) > 0 {
		target += "?" + query.Encode()
	}

	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return 0, nil, fmt.Errorf("序列化请求体失败：%w", err)
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, target, reader)
	if err != nil {
		return 0, nil, fmt.Errorf("构造请求失败：%w", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json; charset=utf-8")
	}
	// 令牌只在启动时读到才带；没有就不带（默认档位根本不需要）。
	if c.Token != "" {
		req.Header.Set(headerLANToken, c.Token)
	}
	// 故意不设置 X-Arbiter-Client: desktop —— 见文件头注释。

	c.debugf("→ %s %s", method, target)
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return 0, nil, fmt.Errorf("无法连接 task-arbiter 服务（%s）：%w；请确认服务已启动，连接恢复后可用 arbiter_health 复检", target, err)
	}
	defer resp.Body.Close()

	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return resp.StatusCode, nil, fmt.Errorf("读取 %s %s 的响应失败：%w", method, path, err)
	}
	c.debugf("← %d %s（%d 字节）", resp.StatusCode, path, len(data))
	return resp.StatusCode, data, nil
}

// toolRequest 执行一次 HTTP 调用并转成「工具结果文本 + isError」：
//   - 2xx：响应体原文（JSON 字符串）
//   - 非 2xx：响应体原文 + isError=true（403 的 hint / suggested_preset 原样透传）
func (c *Client) toolRequest(ctx context.Context, method, path string, query url.Values, body any) (string, bool, error) {
	status, data, err := c.doRequest(ctx, method, path, query, body)
	if err != nil {
		return "", true, err
	}
	text := strings.TrimSpace(string(data))
	if text == "" {
		text = "{}"
	}
	return text, status < 200 || status > 299, nil
}

// stateSettings 读 GET /api/state 并只返回 settings 子对象。
//
// 为什么要绕一下：服务没有独立的 GET /api/settings（只有 POST），而整份 state
// 包含任务/租约/课表/登记表等大量数据，全塞进模型上下文既浪费又扩大暴露面。
// 解析失败时原样透传响应体（不假装成功）。
func (c *Client) stateSettings(ctx context.Context) (string, bool, error) {
	status, data, err := c.doRequest(ctx, http.MethodGet, "/api/state", nil, nil)
	if err != nil {
		return "", true, err
	}
	text := strings.TrimSpace(string(data))
	if status < 200 || status > 299 {
		return text, true, nil
	}
	var full map[string]json.RawMessage
	if err := json.Unmarshal(data, &full); err != nil {
		return text, false, nil
	}
	raw, ok := full["settings"]
	if !ok {
		return text, false, nil
	}
	// T36 防御性剥离：部署滞后（旧服务）时 settings 里可能还带微信推送 URL 原值。
	// 服务端正常响应已经脱敏，这里再剥一层兜底 —— 密钥绝不进入模型上下文。
	var settings map[string]any
	if err := json.Unmarshal(raw, &settings); err != nil || settings == nil {
		return text, false, nil
	}
	delete(settings, "notifyWechatURL")
	delete(settings, "wechatURL")
	out, err := json.Marshal(map[string]any{"settings": settings})
	if err != nil {
		return text, false, nil
	}
	return string(out), false, nil
}
