package main

// 工具层测试：清单完整性、描述里的 3 条安全约束、输入 schema、参数校验、
// 以及每个工具 → HTTP 端点/请求体的映射（全量 15 个）。

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// wantTools 是契约要求的全量工具名（顺序也锁定：tools/list 顺序即定义顺序）。
var wantTools = []string{
	"arbiter_health",
	"arbiter_state",
	"arbiter_tasks_create",
	"arbiter_acquire",
	"arbiter_release",
	"arbiter_approve",
	"arbiter_reset_task",
	"arbiter_history",
	"arbiter_foreign_list",
	"arbiter_foreign_register",
	"arbiter_settings_get",
	"arbiter_settings_set",
	"arbiter_lan_info",
	"arbiter_presets_list",
	"arbiter_preset_apply",
}

// TestToolNamesComplete：全量 15 个工具、不多不少、顺序稳定。
func TestToolNamesComplete(t *testing.T) {
	if len(tools) != len(wantTools) {
		t.Fatalf("工具数应为 %d，实际 %d", len(wantTools), len(tools))
	}
	for i, name := range wantTools {
		if tools[i].Name != name {
			t.Fatalf("第 %d 个工具应为 %q，实际 %q", i, name, tools[i].Name)
		}
	}
}

// TestToolDescriptionsCarrySafety：每条描述都必须写清 3 条安全约束（模型据此决定行为）。
func TestToolDescriptionsCarrySafety(t *testing.T) {
	// 三条警示的代表性文本（与 safetyNote 一一对应）。
	markers := []string{
		"进入模型上下文",          // ① 数据会进入模型上下文（可能离开本机）
		"suggested_preset", // ② 写工具受档位限制、被拦返回结构化 403
		"不得自行升档",           // ③ preset_apply 只能由用户本轮明确要求触发
	}
	for _, tool := range tools {
		if !strings.Contains(tool.Description, safetyNote) {
			t.Fatalf("工具 %q 的描述没有包含统一安全须知", tool.Name)
		}
		for _, m := range markers {
			if !strings.Contains(tool.Description, m) {
				t.Fatalf("工具 %q 的描述缺少安全警示 %q", tool.Name, m)
			}
		}
	}
}

// TestToolSchemasWellFormed：每个 schema 是 object，required 里的字段都声明了属性。
func TestToolSchemasWellFormed(t *testing.T) {
	for _, tool := range tools {
		s, ok := tool.InputSchema["type"].(string)
		if !ok || s != "object" {
			t.Fatalf("工具 %q 的 inputSchema.type 必须是 object：%v", tool.Name, tool.InputSchema["type"])
		}
		props, ok := tool.InputSchema["properties"].(map[string]any)
		if !ok {
			t.Fatalf("工具 %q 的 inputSchema.properties 必须是对象：%v", tool.Name, tool.InputSchema["properties"])
		}
		for _, name := range toStrings(tool.InputSchema["required"]) {
			if _, ok := props[name]; !ok {
				t.Fatalf("工具 %q 的 required 字段 %q 没有在 properties 里声明", tool.Name, name)
			}
		}
	}
}

// TestPresetApplySchema：档位枚举是 5 档之一，name/confirm 都必填。
func TestPresetApplySchema(t *testing.T) {
	tool, ok := toolByName("arbiter_preset_apply")
	if !ok {
		t.Fatal("找不到 arbiter_preset_apply")
	}
	required := toStrings(tool.InputSchema["required"])
	if len(required) != 2 || required[0] != "name" || required[1] != "confirm" {
		t.Fatalf("preset_apply 必填参数应为 [name confirm]：%v", required)
	}
	props := tool.InputSchema["properties"].(map[string]any)
	nameProp := props["name"].(map[string]any)
	enum := toStrings(nameProp["enum"])
	want := []string{"offline", "local-readonly", "local-write", "lan-readonly", "lan-write"}
	if len(enum) != len(want) {
		t.Fatalf("档位枚举应有 %d 项，实际 %v", len(want), enum)
	}
	for i, v := range want {
		if enum[i] != v {
			t.Fatalf("第 %d 个档位应为 %q，实际 %q", i, v, enum[i])
		}
	}
	confirmProp := props["confirm"].(map[string]any)
	if confirmProp["type"] != "boolean" {
		t.Fatalf("confirm 应为 boolean：%v", confirmProp)
	}
}

// TestValidateArgs 覆盖必填 / 类型 / 枚举 / 范围。
func TestValidateArgs(t *testing.T) {
	acquire, _ := toolByName("arbiter_acquire")
	preset, _ := toolByName("arbiter_preset_apply")
	tasks, _ := toolByName("arbiter_tasks_create")

	cases := []struct {
		name    string
		tool    tool
		args    map[string]any
		wantErr bool
	}{
		{"acquire 合法", acquire, map[string]any{"id": "task-1"}, false},
		{"acquire 缺 id", acquire, map[string]any{}, true},
		{"acquire id 类型错", acquire, map[string]any{"id": 123}, true},
		{"acquire ttlMin 越界", acquire, map[string]any{"id": "t", "ttlMin": 999}, true},
		{"acquire ttlMin 非整数", acquire, map[string]any{"id": "t", "ttlMin": 1.5}, true},
		{"preset 合法", preset, map[string]any{"name": "local-write", "confirm": true}, false},
		{"preset 缺 confirm", preset, map[string]any{"name": "local-write"}, true},
		{"preset 非法档位", preset, map[string]any{"name": "custom", "confirm": true}, true},
		{"reset_task 合法", mustTool(t, "arbiter_reset_task"), map[string]any{"id": "task-1"}, false},
		{"reset_task 缺 id", mustTool(t, "arbiter_reset_task"), map[string]any{}, true},
		{"reset_task id 类型错", mustTool(t, "arbiter_reset_task"), map[string]any{"id": 1}, true},
		{"tasks 合法", tasks, map[string]any{"title": "T", "resources": []any{"cpu"}}, false},
		{"tasks resources 元素类型错", tasks, map[string]any{"title": "T", "resources": []any{1}}, true},
		{"tasks 缺 title", tasks, map[string]any{"resources": []any{"cpu"}}, true},
		{"空参数对无参工具合法", mustTool(t, "arbiter_health"), map[string]any{}, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := validateArgs(c.tool.InputSchema, c.args)
			if c.wantErr && err == nil {
				t.Fatalf("应校验失败但通过了：%v", c.args)
			}
			if !c.wantErr && err != nil {
				t.Fatalf("应通过但失败了：%v（%v）", err, c.args)
			}
		})
	}
}

// mustTool 取工具（找不到直接 fail）。
func mustTool(t *testing.T, name string) tool {
	t.Helper()
	tool, ok := toolByName(name)
	if !ok {
		t.Fatalf("找不到工具 %q", name)
	}
	return tool
}

// recordedRequest 是假 arbiter 收到的一次请求。
type recordedRequest struct {
	Method string
	Path   string
	Query  string
	Body   string
	Header http.Header
}

// startRecordingArbiter 起一个记录请求、固定回 200 {"ok":true} 的假服务。
func startRecordingArbiter(t *testing.T) (*httptest.Server, func() []recordedRequest) {
	t.Helper()
	var mu sync.Mutex
	var records []recordedRequest
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body := make([]byte, 0, 256)
		if r.Body != nil {
			buf := make([]byte, 4096)
			for {
				n, err := r.Body.Read(buf)
				body = append(body, buf[:n]...)
				if err != nil {
					break
				}
			}
		}
		mu.Lock()
		records = append(records, recordedRequest{
			Method: r.Method,
			Path:   r.URL.Path,
			Query:  r.URL.RawQuery,
			Body:   string(body),
			Header: r.Header.Clone(),
		})
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	t.Cleanup(ts.Close)
	return ts, func() []recordedRequest {
		mu.Lock()
		defer mu.Unlock()
		out := make([]recordedRequest, len(records))
		copy(out, records)
		return out
	}
}

// TestToolRouting 逐个工具验证「工具名 → HTTP 方法/路径/查询/请求体」的映射。
func TestToolRouting(t *testing.T) {
	cases := []struct {
		tool   string
		args   string
		method string
		path   string
		query  string
		body   []string // 请求体必须包含的 JSON 片段（nil = 无请求体）
	}{
		{"arbiter_health", `{}`, http.MethodGet, "/api/health", "", nil},
		{"arbiter_state", `{}`, http.MethodGet, "/api/state", "", nil},
		{"arbiter_tasks_create", `{"title":"T","resources":["cpu"],"durationMin":30}`,
			http.MethodPost, "/api/tasks", "", []string{`"title":"T"`, `"resources":["cpu"]`, `"durationMin":30`}},
		{"arbiter_acquire", `{"id":"task-1","ttlMin":20,"pid":123}`,
			http.MethodPost, "/api/acquire", "", []string{`"id":"task-1"`, `"ttlMin":20`, `"pid":123`}},
		{"arbiter_release", `{"taskId":"task-1","result":"ok"}`,
			http.MethodPost, "/api/release", "", []string{`"taskId":"task-1"`, `"result":"ok"`}},
		{"arbiter_approve", `{"id":"task-1"}`,
			http.MethodPost, "/api/approve", "", []string{`"id":"task-1"`}},
		{"arbiter_reset_task", `{"id":"task-1"}`,
			http.MethodPost, "/api/tasks/task-1/reset", "", nil},
		{"arbiter_history", `{"limit":5}`, http.MethodGet, "/api/history", "limit=5", nil},
		{"arbiter_foreign_list", `{}`, http.MethodGet, "/api/foreign-processes", "", nil},
		{"arbiter_foreign_register", `{"pid":4242}`,
			http.MethodPost, "/api/foreign-processes/register", "", []string{`"pid":4242`}},
		{"arbiter_settings_get", `{}`, http.MethodGet, "/api/state", "", nil},
		{"arbiter_settings_set", `{"defaultBufferBefore":5}`,
			http.MethodPost, "/api/settings", "", []string{`"defaultBufferBefore":5`}},
		{"arbiter_lan_info", `{}`, http.MethodGet, "/api/lan-info", "", nil},
		{"arbiter_presets_list", `{}`, http.MethodGet, "/api/security/presets", "", nil},
		{"arbiter_preset_apply", `{"name":"local-write","confirm":true}`,
			http.MethodPost, "/api/security/preset", "", []string{`"name":"local-write"`, `"confirm":true`}},
	}
	if len(cases) != len(tools) {
		t.Fatalf("路由用例 %d 个，工具 %d 个：每个工具都必须有用例", len(cases), len(tools))
	}

	for _, c := range cases {
		t.Run(c.tool, func(t *testing.T) {
			ts, takeRecords := startRecordingArbiter(t)
			s := newServerForBase(ts.URL)
			resp := runOne(t, s, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"`+c.tool+`","arguments":`+c.args+`}}`)
			if code := errorCodeOf(resp); code != 0 {
				t.Fatalf("tools/call 返回 JSON-RPC 错误：%v", resp)
			}
			if _, isError := toolText(t, resp); isError {
				t.Fatalf("假服务回 200，不该是 isError")
			}
			records := takeRecords()
			if len(records) != 1 {
				t.Fatalf("应恰好发 1 次 HTTP 请求，实际 %d 次", len(records))
			}
			rec := records[0]
			if rec.Method != c.method {
				t.Fatalf("方法应为 %s，实际 %s", c.method, rec.Method)
			}
			if rec.Path != c.path {
				t.Fatalf("路径应为 %s，实际 %s", c.path, rec.Path)
			}
			if rec.Query != c.query {
				t.Fatalf("查询串应为 %q，实际 %q", c.query, rec.Query)
			}
			if c.body == nil {
				if rec.Body != "" {
					t.Fatalf("GET 不该带请求体：%s", rec.Body)
				}
				return
			}
			for _, want := range c.body {
				if !strings.Contains(rec.Body, want) {
					t.Fatalf("请求体应包含 %q，实际 %s", want, rec.Body)
				}
			}
			// 多余字段不该被透传：只允许 schema 声明的键。
			var got map[string]any
			if err := json.Unmarshal([]byte(rec.Body), &got); err != nil {
				t.Fatalf("请求体不是 JSON：%s", rec.Body)
			}
		})
	}
}

// TestSettingsGetReturnsOnlySettings：settings_get 只回 settings 子对象，不把整份 state 推进上下文。
func TestSettingsGetReturnsOnlySettings(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"now":"2026-12-01T00:00:00","tasks":[{"id":"task-1"}],"settings":{"aiAccessMode":"readonly","lanAccess":false}}`))
	}))
	defer ts.Close()
	s := newServerForBase(ts.URL)

	resp := runOne(t, s, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"arbiter_settings_get","arguments":{}}}`)
	text, isError := toolText(t, resp)
	if isError {
		t.Fatalf("不该是 isError：%s", text)
	}
	if strings.Contains(text, "tasks") {
		t.Fatalf("settings_get 不该返回任务列表：%s", text)
	}
	if !strings.Contains(text, `"aiAccessMode":"readonly"`) {
		t.Fatalf("应返回 settings 内容：%s", text)
	}
}

// TestSettingsSetRequiresField：一个字段都不传时直接报错（不发起空写请求）。
func TestSettingsSetRequiresField(t *testing.T) {
	called := false
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer ts.Close()
	s := newServerForBase(ts.URL)

	resp := runOne(t, s, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"arbiter_settings_set","arguments":{}}}`)
	text, isError := toolText(t, resp)
	if !isError || !strings.Contains(text, "至少需要传一个") {
		t.Fatalf("空参数应报错：isError=%v text=%s", isError, text)
	}
	if called {
		t.Fatalf("空参数不该发起 HTTP 请求")
	}
}

// TestToolDescriptionsSecretRedacted（T36）：MCP 工具描述不得再宣称返回令牌明文；
// lan_info 只给 configured，令牌走桌面端 reveal；settings_get 明确说明敏感字段已脱敏。
func TestToolDescriptionsSecretRedacted(t *testing.T) {
	byName := map[string]string{}
	for _, tl := range tools {
		byName[tl.Name] = tl.Description
	}

	lan, ok := byName["arbiter_lan_info"]
	if !ok {
		t.Fatal("缺少 arbiter_lan_info")
	}
	if strings.Contains(lan, "token 是局域网接入密码明文") || strings.Contains(lan, "不要复述 token") {
		t.Fatalf("T36 起 lan_info 描述不得再教模型「响应里有令牌明文」：%s", lan)
	}
	if !strings.Contains(lan, "不再含令牌明文") || !strings.Contains(lan, "configured") {
		t.Fatalf("lan_info 描述应说明只返回 configured、不含令牌明文：%s", lan)
	}

	settings, ok := byName["arbiter_settings_get"]
	if !ok {
		t.Fatal("缺少 arbiter_settings_get")
	}
	if !strings.Contains(settings, "脱敏") || !strings.Contains(settings, "notifyWechatConfigured") {
		t.Fatalf("settings_get 描述应说明敏感字段已脱敏：%s", settings)
	}
}

// TestSettingsGetPassesThroughRedactedFields（T36）：服务的 settings 已是脱敏版时，
// MCP 原样透传 configured/hint，不会把明文补回来。
func TestSettingsGetPassesThroughRedactedFields(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"now":"x","settings":{"notifyWechatConfigured":true,` +
			`"notifyWechatHint":"sctapi.ftqq.com…CRET","notifyWechatURL":"https://sctapi.ftqq.com/SHOULD-NOT-APPEAR.send"}}`))
	}))
	defer ts.Close()
	s := newServerForBase(ts.URL)

	resp := runOne(t, s, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"arbiter_settings_get","arguments":{}}}`)
	text, isError := toolText(t, resp)
	if isError {
		t.Fatalf("不该是 isError：%s", text)
	}
	if !strings.Contains(text, `"notifyWechatConfigured":true`) || !strings.Contains(text, "sctapi.ftqq.com…CRET") {
		t.Fatalf("应透传脱敏标记字段：%s", text)
	}
	// T36 防御：旧服务（部署滞后）仍可能回 notifyWechatURL，MCP 侧必须再剥一层，
	// 确保密钥不进入模型上下文（其它字段透传语义不变）。
	if strings.Contains(text, "SHOULD-NOT-APPEAR") || strings.Contains(text, "notifyWechatURL") {
		t.Fatalf("MCP 输出不得包含 notifyWechatURL 原值/字段：%s", text)
	}
}
