package main

// MCP 协议层测试：initialize / 通知 / ping / tools.list / tools.call / 错误码。
//
// 不依赖真实 arbiter：tools/call 的 HTTP 目标用 httptest 假服务。

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// newServerForBase 建一个指向指定基址的 MCP Server（短超时，测试不会卡 8 秒）。
func newServerForBase(base string) *Server {
	c := newClient(base, "")
	c.HTTP = &http.Client{Timeout: 2 * time.Second}
	return &Server{client: c}
}

// runRPC 把若干行请求喂给 Serve，返回解析后的全部响应（按行）。
func runRPC(t *testing.T, s *Server, requests ...string) []map[string]any {
	t.Helper()
	input := strings.Join(requests, "\n") + "\n"
	var out bytes.Buffer
	if err := s.Serve(strings.NewReader(input), &out); err != nil {
		t.Fatalf("Serve 返回错误：%v", err)
	}
	var responses []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			t.Fatalf("响应不是单行 JSON：%q", line)
		}
		responses = append(responses, m)
	}
	return responses
}

// runOne 发一条请求并断言恰好一条响应。
func runOne(t *testing.T, s *Server, request string) map[string]any {
	t.Helper()
	resp := runRPC(t, s, request)
	if len(resp) != 1 {
		t.Fatalf("期望 1 条响应，实际 %d 条：%v", len(resp), resp)
	}
	return resp[0]
}

// errorCodeOf 取出 JSON-RPC 错误码（没有 error 对象返回 0）。
func errorCodeOf(resp map[string]any) int {
	e, ok := resp["error"].(map[string]any)
	if !ok {
		return 0
	}
	code, _ := e["code"].(float64)
	return int(code)
}

// toolText 取出 tools/call 结果的文本与 isError。
func toolText(t *testing.T, resp map[string]any) (text string, isError bool) {
	t.Helper()
	result, ok := resp["result"].(map[string]any)
	if !ok {
		t.Fatalf("响应没有 result：%v", resp)
	}
	if v, ok := result["isError"]; ok {
		isError, _ = v.(bool)
	}
	content, ok := result["content"].([]any)
	if !ok || len(content) == 0 {
		t.Fatalf("result.content 结构不对：%v", result)
	}
	item, _ := content[0].(map[string]any)
	if item["type"] != "text" {
		t.Fatalf("content[0].type 应为 text：%v", item)
	}
	text, _ = item["text"].(string)
	return text, isError
}

// TestInitialize：返回固定协议版本、tools 能力与 serverInfo。
func TestInitialize(t *testing.T) {
	s := newServerForBase("http://127.0.0.1:1")
	resp := runOne(t, s, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05","capabilities":{},"clientInfo":{"name":"dsh","version":"x"}}}`)

	if resp["jsonrpc"] != jsonrpcVersion {
		t.Fatalf("jsonrpc 应为 %q：%v", jsonrpcVersion, resp["jsonrpc"])
	}
	if resp["id"] != float64(1) {
		t.Fatalf("id 应原样回显 1：%v", resp["id"])
	}
	result, ok := resp["result"].(map[string]any)
	if !ok {
		t.Fatalf("没有 result：%v", resp)
	}
	if result["protocolVersion"] != protocolVersion {
		t.Fatalf("protocolVersion 应为 %q：%v", protocolVersion, result["protocolVersion"])
	}
	caps, ok := result["capabilities"].(map[string]any)
	if !ok {
		t.Fatalf("capabilities 结构不对：%v", result["capabilities"])
	}
	if _, ok := caps["tools"].(map[string]any); !ok {
		t.Fatalf("capabilities.tools 应为空对象：%v", caps["tools"])
	}
	info, ok := result["serverInfo"].(map[string]any)
	if !ok {
		t.Fatalf("serverInfo 结构不对：%v", result["serverInfo"])
	}
	if info["name"] != serverName {
		t.Fatalf("serverInfo.name 应为 %q：%v", serverName, info["name"])
	}
	if v, _ := info["version"].(string); v == "" {
		t.Fatalf("serverInfo.version 不能为空：%v", info)
	}
}

// TestInitializedNotificationNoResponse：notifications/initialized 是通知，不产生响应。
func TestInitializedNotificationNoResponse(t *testing.T) {
	s := newServerForBase("http://127.0.0.1:1")
	// 通知 + 一条 ping 混合：只有 ping 有响应，说明通知确实没被回。
	responses := runRPC(t, s,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":"p1","method":"ping"}`,
	)
	if len(responses) != 1 {
		t.Fatalf("通知不该产生响应，期望 1 条（ping），实际 %d 条：%v", len(responses), responses)
	}
	if responses[0]["id"] != "p1" {
		t.Fatalf("唯一的响应应来自 ping：%v", responses[0])
	}
}

// TestPing：ping 返回空对象，字符串 id 原样回显。
func TestPing(t *testing.T) {
	s := newServerForBase("http://127.0.0.1:1")
	resp := runOne(t, s, `{"jsonrpc":"2.0","id":"abc","method":"ping"}`)
	result, ok := resp["result"].(map[string]any)
	if !ok {
		t.Fatalf("ping 应返回 result 对象：%v", resp)
	}
	if len(result) != 0 {
		t.Fatalf("ping 结果应为空对象：%v", result)
	}
	if resp["id"] != "abc" {
		t.Fatalf("字符串 id 应原样回显：%v", resp["id"])
	}
}

// TestToolsList：返回全量 25 个工具，字段齐全（name/description/inputSchema）。
func TestToolsList(t *testing.T) {
	s := newServerForBase("http://127.0.0.1:1")
	resp := runOne(t, s, `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`)
	result, ok := resp["result"].(map[string]any)
	if !ok {
		t.Fatalf("tools/list 应有 result：%v", resp)
	}
	list, ok := result["tools"].([]any)
	if !ok {
		t.Fatalf("result.tools 应为数组：%v", result["tools"])
	}
	if len(list) != len(tools) || len(list) != 25 {
		t.Fatalf("应返回全部 25 个工具，实际 %d 个", len(list))
	}
	for i, item := range list {
		tool, ok := item.(map[string]any)
		if !ok {
			t.Fatalf("第 %d 个工具不是对象：%v", i, item)
		}
		if tool["name"] != tools[i].Name {
			t.Fatalf("第 %d 个工具名应为 %q，实际 %v", i, tools[i].Name, tool["name"])
		}
		if _, ok := tool["description"].(string); !ok {
			t.Fatalf("工具 %q 缺 description", tool["name"])
		}
		schema, ok := tool["inputSchema"].(map[string]any)
		if !ok || schema["type"] != "object" {
			t.Fatalf("工具 %q 的 inputSchema 必须是 object：%v", tool["name"], tool["inputSchema"])
		}
	}
}

// TestToolsCallHealth：成功调用把响应体作为文本返回，不带 isError。
func TestToolsCallHealth(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/health" {
			t.Errorf("意外路径：%s", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"pid":123,"stateReadable":true,"version":"0.0.1-dev"}`))
	}))
	defer ts.Close()
	s := newServerForBase(ts.URL)

	resp := runOne(t, s, `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"arbiter_health","arguments":{}}}`)
	text, isError := toolText(t, resp)
	if isError {
		t.Fatalf("health 成功调用不该是 isError：%s", text)
	}
	if !strings.Contains(text, `"ok":true`) {
		t.Fatalf("应透传响应体原文，实际：%s", text)
	}
}

// TestToolsCallForbiddenPassthrough：403 结构化提示原样透传给客户端（isError=true）。
func TestToolsCallForbiddenPassthrough(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"error":"read_only","hint":"当前为只读档，写操作被拦截","suggested_preset":"local-write","can_switch":true}`))
	}))
	defer ts.Close()
	s := newServerForBase(ts.URL)

	resp := runOne(t, s, `{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"arbiter_reset_task","arguments":{"id":"task-1"}}}`)
	text, isError := toolText(t, resp)
	if !isError {
		t.Fatalf("403 应以 isError=true 返回：%s", text)
	}
	for _, want := range []string{"read_only", "hint", "suggested_preset", "local-write", "can_switch"} {
		if !strings.Contains(text, want) {
			t.Fatalf("403 响应体应原样透传（缺 %q）：%s", want, text)
		}
	}
}

// TestUnknownMethod：未知方法回 -32601。
func TestUnknownMethod(t *testing.T) {
	s := newServerForBase("http://127.0.0.1:1")
	resp := runOne(t, s, `{"jsonrpc":"2.0","id":5,"method":"resources/list"}`)
	if code := errorCodeOf(resp); code != codeMethodNotFound {
		t.Fatalf("未知方法应 -32601，实际 %d：%v", code, resp)
	}
}

// TestInvalidJSON：坏 JSON 回 -32700，id 为 null。
func TestInvalidJSON(t *testing.T) {
	s := newServerForBase("http://127.0.0.1:1")
	resp := runOne(t, s, `{"jsonrpc":`)
	if code := errorCodeOf(resp); code != codeParseError {
		t.Fatalf("坏 JSON 应 -32700，实际 %d：%v", code, resp)
	}
	if v, ok := resp["id"]; !ok || v != nil {
		t.Fatalf("解析失败时 id 应为 null：%v", resp["id"])
	}
}

// TestUnknownTool：未知工具回 -32602，并给出可用工具名。
func TestUnknownTool(t *testing.T) {
	s := newServerForBase("http://127.0.0.1:1")
	resp := runOne(t, s, `{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"arbiter_nope","arguments":{}}}`)
	if code := errorCodeOf(resp); code != codeInvalidParams {
		t.Fatalf("未知工具应 -32602，实际 %d：%v", code, resp)
	}
	e := resp["error"].(map[string]any)
	if !strings.Contains(e["message"].(string), "arbiter_nope") {
		t.Fatalf("错误信息应包含工具名：%v", e["message"])
	}
	data, _ := e["data"].([]any)
	if len(data) != len(tools) {
		t.Fatalf("错误 data 应列出全部工具名：%v", e["data"])
	}
}

// TestToolsCallMissingRequiredArg：缺必填参数回 -32602（不发起 HTTP 调用）。
func TestToolsCallMissingRequiredArg(t *testing.T) {
	called := false
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
		w.WriteHeader(http.StatusOK)
	}))
	defer ts.Close()
	s := newServerForBase(ts.URL)

	resp := runOne(t, s, `{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"arbiter_acquire","arguments":{}}}`)
	if code := errorCodeOf(resp); code != codeInvalidParams {
		t.Fatalf("缺必填参数应 -32602，实际 %d：%v", code, resp)
	}
	if called {
		t.Fatalf("参数校验失败时不该发起 HTTP 调用")
	}
}

// TestToolsCallInvalidEnum：枚举值非法回 -32602。
func TestToolsCallInvalidEnum(t *testing.T) {
	s := newServerForBase("http://127.0.0.1:1")
	resp := runOne(t, s, `{"jsonrpc":"2.0","id":8,"method":"tools/call","params":{"name":"arbiter_preset_apply","arguments":{"name":"root","confirm":true}}}`)
	if code := errorCodeOf(resp); code != codeInvalidParams {
		t.Fatalf("非法档位应 -32602，实际 %d：%v", code, resp)
	}
}

// TestToolsCallServiceUnreachable：连不上服务时 isError 文本带 arbiter_health 指引。
func TestToolsCallServiceUnreachable(t *testing.T) {
	// 端口 1 本机必然拒绝；短超时客户端保证快速失败。
	s := newServerForBase("http://127.0.0.1:1")
	resp := runOne(t, s, `{"jsonrpc":"2.0","id":9,"method":"tools/call","params":{"name":"arbiter_health","arguments":{}}}`)
	text, isError := toolText(t, resp)
	if !isError {
		t.Fatalf("连接失败应是 isError：%s", text)
	}
	if !strings.Contains(text, "arbiter_health") || !strings.Contains(text, "无法连接") {
		t.Fatalf("连接失败文本应带排查指引与 arbiter_health：%s", text)
	}
}

// TestStdioLoopMultipleLines：一次输入多行，按行、按序返回，且每条都是单行 JSON。
func TestStdioLoopMultipleLines(t *testing.T) {
	s := newServerForBase("http://127.0.0.1:1")
	responses := runRPC(t, s,
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`,
	)
	if len(responses) != 2 {
		t.Fatalf("期望 2 条响应（initialize + tools/list），实际 %d：%v", len(responses), responses)
	}
	if responses[0]["id"] != float64(1) || responses[1]["id"] != float64(2) {
		t.Fatalf("响应顺序应与请求一致：%v", responses)
	}
}
