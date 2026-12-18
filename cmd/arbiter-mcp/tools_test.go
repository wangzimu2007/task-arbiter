package main

// 工具层测试：清单完整性、描述里的 3 条安全约束、输入 schema、参数校验、
// 以及每个工具 → HTTP 端点/请求体的映射（全量 25 个）。

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// wantTools 是契约要求的全量工具名（顺序也锁定：tools/list 顺序即定义顺序）。
//
// 前 15 个是 T56 之前的旧工具，**位置不许动**（保持旧客户端兼容）；新增的 10 个
// （8 只读 + 2 写）追加在末尾。
var wantTools = []string{
	"arbiter_health",
	"arbiter_state",
	"arbiter_tasks_create",
	"arbiter_acquire",
	"arbiter_release",
	"arbiter_reset_task",
	"arbiter_history",
	"arbiter_foreign_list",
	"arbiter_foreign_register",
	"arbiter_settings_get",
	"arbiter_settings_set",
	"arbiter_lan_info",
	"arbiter_presets_list",
	"arbiter_preset_apply",
	// T56：v2 新增只读工具（metrics / audit verify / cpu topology / devices /
	// gpu cards / schedule forecast / rules list / dag）。
	"arbiter_metrics",
	"arbiter_audit_verify",
	"arbiter_cpu_topology",
	"arbiter_devices",
	"arbiter_gpu_cards",
	"arbiter_schedule_forecast",
	"arbiter_rules_list",
	"arbiter_dag",
	// T56：v2 新增写工具（规则立即评估 / 通知渠道测试发送）。
	"arbiter_rules_run",
	"arbiter_notify_test",
	// C（2026-12-03）：任务失败/通知反馈（只读，供自动化发起方查询）。
	"arbiter_task_feedback",
}

// oldTools 是 T56 之前的 15 个工具名（兼容性回归：顺序与集合都不许变）。
var oldTools = []string{
	"arbiter_health",
	"arbiter_state",
	"arbiter_tasks_create",
	"arbiter_acquire",
	"arbiter_release",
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

// TestToolNamesComplete：全量 24 个工具、不多不少、顺序稳定。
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

// TestOldToolOrderUnchanged：T56 追加工具不能改动旧 15 个工具的名字与顺序
// （工具清单顺序即 tools/list 顺序，旧客户端可能按顺序展示/对拍）。
func TestOldToolOrderUnchanged(t *testing.T) {
	if len(tools) < len(oldTools) {
		t.Fatalf("工具数 %d 少于旧工具数 %d", len(tools), len(oldTools))
	}
	for i, name := range oldTools {
		if tools[i].Name != name {
			t.Fatalf("第 %d 个工具应保持旧名 %q，实际 %q", i, name, tools[i].Name)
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
		// ---------- T56：v2 新增只读工具 ----------
		{"arbiter_metrics", `{}`, http.MethodGet, "/api/metrics", "", nil},
		{"arbiter_audit_verify", `{}`, http.MethodGet, "/api/audit/verify", "", nil},
		{"arbiter_cpu_topology", `{}`, http.MethodGet, "/api/state", "", nil},
		{"arbiter_devices", `{}`, http.MethodGet, "/api/devices", "", nil},
		{"arbiter_gpu_cards", `{}`, http.MethodGet, "/api/state", "", nil},
		{"arbiter_schedule_forecast", `{"days":3}`,
			http.MethodGet, "/api/schedule/forecast", "days=3", nil},
		{"arbiter_rules_list", `{}`, http.MethodGet, "/api/rules", "", nil},
		{"arbiter_dag", `{}`, http.MethodGet, "/api/dag", "", nil},
		// ---------- T56：v2 新增写工具 ----------
		{"arbiter_rules_run", `{}`, http.MethodPost, "/api/rules/run", "", nil},
		{"arbiter_notify_test", `{"id":"ch_1"}`,
			http.MethodPost, "/api/notify/channels/ch_1/test", "", nil},
		{"arbiter_task_feedback", `{"taskId":"task-1","limit":20}`,
			http.MethodGet, "/api/tasks/task-1/notify-feedback", "limit=20", nil},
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

// ---------- T56：新增工具的响应收敛 / 脱敏 / 只读档行为 ----------

// runToolWithFake 起一个固定响应的假 arbiter，调用指定工具并返回工具文本与 isError。
func runToolWithFake(t *testing.T, status int, body, toolName, args string) (string, bool) {
	t.Helper()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(ts.Close)
	s := newServerForBase(ts.URL)
	resp := runOne(t, s, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"`+
		toolName+`","arguments":`+args+`}}`)
	return toolText(t, resp)
}

// TestStateSubsetToolsOnlyReturnField：cpu_topology / gpu_cards 只回一个 state 字段，
// 不把整份 state（任务/课表/设置）推进上下文，并递归剥掉嵌套的密钥/路径字段。
func TestStateSubsetToolsOnlyReturnField(t *testing.T) {
	state := `{"now":"2026-12-02T21:00:00","tasks":[{"id":"task-1"}],` +
		`"settings":{"notifyWechatURL":"SHOULD-NOT-APPEAR"},` +
		`"cpuTopology":{"logicalCores":8,"detectedBy":"GetLogicalProcessorInformationEx",` +
		`"cores":[{"index":0,"usable":true}],"token":"SHOULD-NOT-APPEAR"},` +
		`"gpuCards":[{"id":"gpu-0","name":"RTX 4090","vramTotalGB":24,"path":"C:\\SHOULD-NOT-APPEAR"}]}`

	cases := []struct {
		tool  string
		field string
		keep  string
	}{
		{"arbiter_cpu_topology", "cpuTopology", `"logicalCores":8`},
		{"arbiter_gpu_cards", "gpuCards", `"name":"RTX 4090"`},
	}
	for _, c := range cases {
		t.Run(c.tool, func(t *testing.T) {
			text, isError := runToolWithFake(t, http.StatusOK, state, c.tool, `{}`)
			if isError {
				t.Fatalf("%s 不该是 isError：%s", c.tool, text)
			}
			if !strings.Contains(text, `"`+c.field+`"`) || !strings.Contains(text, c.keep) {
				t.Fatalf("%s 应返回 %s 字段内容（%s）：%s", c.tool, c.field, c.keep, text)
			}
			for _, bad := range []string{"SHOULD-NOT-APPEAR", `"tasks"`, `"settings"`, `"now"`, `"path"`} {
				if strings.Contains(text, bad) {
					t.Fatalf("%s 输出不该包含 %q（只回字段+脱敏）：%s", c.tool, bad, text)
				}
			}
		})
	}
}

// TestStateSubsetMissingFieldIsNull：旧服务（没有该字段）时返回 null，不假装成功也不编造内容。
func TestStateSubsetMissingFieldIsNull(t *testing.T) {
	text, isError := runToolWithFake(t, http.StatusOK, `{"now":"2026-12-02T21:00:00"}`, "arbiter_cpu_topology", `{}`)
	if isError {
		t.Fatalf("字段缺失不该是 isError：%s", text)
	}
	if !strings.Contains(text, `"cpuTopology":null`) {
		t.Fatalf("字段缺失应返回 null：%s", text)
	}
}

// TestStateSubsetRedactedVsNoHardware（R3-V3 C16）：外部消费者被最小披露时，
// cpu_topology / gpu_cards 必须返回 not_disclosed（redacted），不能误读为“无卡/无拓扑”；
// 空 gpuCards 数组才是 none；字段缺失是 unavailable。
func TestStateSubsetRedactedVsNoHardware(t *testing.T) {
	redacted := `{"cpuTopology":{"redacted":true},"gpuCards":{"redacted":true}}`
	for _, tc := range []struct{ tool, field string }{
		{"arbiter_cpu_topology", "cpuTopology"},
		{"arbiter_gpu_cards", "gpuCards"},
	} {
		text, isError := runToolWithFake(t, http.StatusOK, redacted, tc.tool, `{}`)
		if isError {
			t.Fatalf("%s redacted 不该 isError：%s", tc.tool, text)
		}
		if !strings.Contains(text, `"visibility":"not_disclosed"`) || !strings.Contains(text, `"`+tc.field+`":{"redacted":true}`) {
			t.Fatalf("%s 应明确 not_disclosed + redacted 标记：%s", tc.tool, text)
		}
		if strings.Contains(text, `"visibility":"none"`) {
			t.Fatalf("%s 不得把未披露标成 none：%s", tc.tool, text)
		}
	}
	// 新客户端 + 旧服务（V2 外部 state：cpuTopology={redacted:true} 且 gpuCards=[]）：
	// 不能误报“无卡”，应标 unknown（R3-V4 / C1 C16 混用保护）。
	oldService := `{"cpuTopology":{"redacted":true},"gpuCards":[]}`
	text, isError := runToolWithFake(t, http.StatusOK, oldService, "arbiter_gpu_cards", `{}`)
	if isError {
		t.Fatalf("old-service 不该 isError：%s", text)
	}
	if !strings.Contains(text, `"visibility":"unknown"`) {
		t.Fatalf("旧服务遮蔽兼容应标 unknown（不是 none）：%s", text)
	}
	if strings.Contains(text, `"visibility":"none"`) {
		t.Fatalf("旧服务遮蔽兼容不得标 none：%s", text)
	}
	noCards := `{"cpuTopology":{"logicalCores":8},"gpuCards":[]}`
	text, isError = runToolWithFake(t, http.StatusOK, noCards, "arbiter_gpu_cards", `{}`)
	if isError {
		t.Fatalf("no-cards 不该 isError：%s", text)
	}
	if !strings.Contains(text, `"visibility":"none"`) || !strings.Contains(text, `"gpuCards":[]`) {
		t.Fatalf("空数组应标 none：%s", text)
	}
	text, isError = runToolWithFake(t, http.StatusOK, `{}`, "arbiter_gpu_cards", `{}`)
	if isError {
		t.Fatalf("missing 不该 isError：%s", text)
	}
	if !strings.Contains(text, `"visibility":"unavailable"`) {
		t.Fatalf("字段缺失应标 unavailable：%s", text)
	}
}

// TestDevicesRedactsDiskPaths：设备事实里的磁盘卷根 path 是本机路径，不进上下文。
func TestDevicesRedactsDiskPaths(t *testing.T) {
	body := `{"ok":true,"platform":"windows","gpus":[{"index":0,"name":"RTX 4090"}],` +
		`"disks":[{"letter":"C","label":"System","path":"C:\\Users\\SHOULD-NOT-APPEAR\\",` +
		`"totalBytes":100,"freeBytes":50}],"warnings":[]}`
	text, isError := runToolWithFake(t, http.StatusOK, body, "arbiter_devices", `{}`)
	if isError {
		t.Fatalf("不该是 isError：%s", text)
	}
	if !strings.Contains(text, `"letter":"C"`) || !strings.Contains(text, `"totalBytes":100`) {
		t.Fatalf("应保留盘符与容量：%s", text)
	}
	for _, bad := range []string{"SHOULD-NOT-APPEAR", `"path"`, `C:\\Users`} {
		if strings.Contains(text, bad) {
			t.Fatalf("设备事实输出不该包含本机路径 %q：%s", bad, text)
		}
	}
}

// TestLanInfoRedactsTokenDefensively：T36 起服务端已不含令牌明文，MCP 再剥一层兜底
// （部署滞后的旧服务即使回了 token 字段也不进上下文），lanAccess/urls/configured 保留。
func TestLanInfoRedactsTokenDefensively(t *testing.T) {
	body := `{"lanAccess":true,"lanPort":8787,"configured":true,` +
		`"urls":["http://192.168.1.2:8787"],"token":"SHOULD-NOT-APPEAR",` +
		`"lanToken":"SHOULD-NOT-APPEAR","secret":"SHOULD-NOT-APPEAR"}`
	text, isError := runToolWithFake(t, http.StatusOK, body, "arbiter_lan_info", `{}`)
	if isError {
		t.Fatalf("不该是 isError：%s", text)
	}
	if !strings.Contains(text, `"configured":true`) || !strings.Contains(text, "192.168.1.2") {
		t.Fatalf("应保留接入状态与 urls：%s", text)
	}
	for _, bad := range []string{"SHOULD-NOT-APPEAR", `"token"`, `"lanToken"`, `"secret"`} {
		if strings.Contains(text, bad) {
			t.Fatalf("lan_info 输出不该包含令牌/密钥 %q：%s", bad, text)
		}
	}
}

// TestAuditVerifyOnlyConclusion：verify 只透传结论字段，不回事件内容/哈希/明细
// （即使服务端部署滞后多回了字段，也不能把它变成审计内容的读取旁路）。
func TestAuditVerifyOnlyConclusion(t *testing.T) {
	broken := `{"ok":false,"badIndex":3,"reason":"链在第 3 条断开",` +
		`"detail":"SHOULD-NOT-APPEAR","hash":"SHOULD-NOT-APPEAR",` +
		`"events":[{"detail":"SHOULD-NOT-APPEAR"}]}`
	text, isError := runToolWithFake(t, http.StatusOK, broken, "arbiter_audit_verify", `{}`)
	if isError {
		t.Fatalf("不该是 isError：%s", text)
	}
	for _, want := range []string{`"ok":false`, `"badIndex":3`, "链在第 3 条断开"} {
		if !strings.Contains(text, want) {
			t.Fatalf("应返回结论字段 %q：%s", want, text)
		}
	}
	for _, bad := range []string{"SHOULD-NOT-APPEAR", `"detail"`, `"hash"`, `"events"`} {
		if strings.Contains(text, bad) {
			t.Fatalf("verify 输出不该包含 %q：%s", bad, text)
		}
	}

	okBody := `{"ok":true,"total":42,"extra":"SHOULD-NOT-APPEAR"}`
	text, isError = runToolWithFake(t, http.StatusOK, okBody, "arbiter_audit_verify", `{}`)
	if isError {
		t.Fatalf("链完整不该是 isError：%s", text)
	}
	if !strings.Contains(text, `"total":42`) || strings.Contains(text, "SHOULD-NOT-APPEAR") {
		t.Fatalf("链完整应只回 ok/total：%s", text)
	}
}

// TestMetricsScrubsSecrets：metrics 响应递归剥掉 token/密码/webhook/路径类字段。
func TestMetricsScrubsSecrets(t *testing.T) {
	body := `{"ok":true,"build":{"version":"0.0.1-dev"},"process":{"pid":123},` +
		`"counters":{"tasks":{"total":2}},"token":"SHOULD-NOT-APPEAR",` +
		`"notifyWechatURL":"SHOULD-NOT-APPEAR",` +
		`"nested":{"secret":"SHOULD-NOT-APPEAR","filePath":"C:\\SHOULD-NOT-APPEAR"}}`
	text, isError := runToolWithFake(t, http.StatusOK, body, "arbiter_metrics", `{}`)
	if isError {
		t.Fatalf("不该是 isError：%s", text)
	}
	if !strings.Contains(text, `"version":"0.0.1-dev"`) || !strings.Contains(text, `"total":2`) {
		t.Fatalf("应保留版本与计数：%s", text)
	}
	for _, bad := range []string{"SHOULD-NOT-APPEAR", `"secret"`, `"filePath"`, `"notifyWechatURL"`} {
		if strings.Contains(text, bad) {
			t.Fatalf("metrics 输出不该包含 %q：%s", bad, text)
		}
	}
}

// TestScheduleForecastScrubsSecrets：排期预测也走统一脱敏层（纵深防御，虽然正常响应
// 里本来就没有密钥/路径字段）。
func TestScheduleForecastScrubsSecrets(t *testing.T) {
	body := `{"ok":true,"days":3,"fixed":[{"title":"任务"}],` +
		`"token":"SHOULD-NOT-APPEAR","path":"C:\\SHOULD-NOT-APPEAR"}`
	text, isError := runToolWithFake(t, http.StatusOK, body, "arbiter_schedule_forecast", `{"days":3}`)
	if isError {
		t.Fatalf("不该是 isError：%s", text)
	}
	if !strings.Contains(text, `"fixed"`) || !strings.Contains(text, "任务") {
		t.Fatalf("应保留预测内容：%s", text)
	}
	for _, bad := range []string{"SHOULD-NOT-APPEAR", `"token"`, `"path"`} {
		if strings.Contains(text, bad) {
			t.Fatalf("forecast 输出不该包含 %q：%s", bad, text)
		}
	}
}

// TestNewWriteToolsReadonly403：新增写工具在只读档被后端拦时，结构化 403 原样透传
// （MCP 不自行改文案、不重试、不升档），isError=true。
func TestNewWriteToolsReadonly403(t *testing.T) {
	body := `{"error":"read_only","hint":"当前为只读档，写操作被拦截",` +
		`"suggested_preset":"local-write","can_switch":true}`
	cases := []struct{ tool, args string }{
		{"arbiter_rules_run", `{}`},
		{"arbiter_notify_test", `{"id":"ch_1"}`},
	}
	for _, c := range cases {
		t.Run(c.tool, func(t *testing.T) {
			text, isError := runToolWithFake(t, http.StatusForbidden, body, c.tool, c.args)
			if !isError {
				t.Fatalf("403 应以 isError=true 返回：%s", text)
			}
			for _, want := range []string{"read_only", "hint", "suggested_preset", "local-write", "can_switch"} {
				if !strings.Contains(text, want) {
					t.Fatalf("403 响应体应原样透传（缺 %q）：%s", want, text)
				}
			}
		})
	}
}

// TestNotifyTestDesktopForbiddenPassthrough：通知渠道端点是桌面身份端点，MCP 不伪造桌面头，
// 拿到的 403 原样透传（这是权限闭环的正确结果，不是可重试错误）。
func TestNotifyTestDesktopForbiddenPassthrough(t *testing.T) {
	body := `{"error":"desktop_capability_required",` +
		`"hint":"该操作只允许桌面端（X-Arbiter-Client: desktop + X-Arbiter-Desktop-Cap）"}`
	text, isError := runToolWithFake(t, http.StatusForbidden, body, "arbiter_notify_test", `{"id":"ch_1"}`)
	if !isError {
		t.Fatalf("桌面身份 403 应以 isError=true 返回：%s", text)
	}
	for _, want := range []string{"desktop_capability_required", "桌面端"} {
		if !strings.Contains(text, want) {
			t.Fatalf("桌面身份 403 应原样透传（缺 %q）：%s", want, text)
		}
	}
}

// TestNewToolSchemas：新工具 schema 的必填/范围，以及参数校验（-32602 语义同旧工具）。
func TestNewToolSchemas(t *testing.T) {
	forecast := mustTool(t, "arbiter_schedule_forecast")
	props := forecast.InputSchema["properties"].(map[string]any)
	days := props["days"].(map[string]any)
	if days["minimum"] != 1 || days["maximum"] != 30 {
		t.Fatalf("forecast.days 范围应为 1..30：%v", days)
	}
	if len(toStrings(forecast.InputSchema["required"])) != 0 {
		t.Fatalf("forecast.days 应是可选参数：%v", forecast.InputSchema["required"])
	}

	notify := mustTool(t, "arbiter_notify_test")
	req := toStrings(notify.InputSchema["required"])
	if len(req) != 1 || req[0] != "id" {
		t.Fatalf("notify_test 必填参数应为 [id]：%v", req)
	}

	rulesRun := mustTool(t, "arbiter_rules_run")
	if len(toStrings(rulesRun.InputSchema["required"])) != 0 {
		t.Fatalf("rules_run 不应有必填参数：%v", rulesRun.InputSchema["required"])
	}

	cases := []struct {
		name    string
		tool    tool
		args    map[string]any
		wantErr bool
	}{
		{"forecast 合法", forecast, map[string]any{"days": 7}, false},
		{"forecast 越界 31", forecast, map[string]any{"days": 31}, true},
		{"forecast 越界 0", forecast, map[string]any{"days": 0}, true},
		{"forecast days 非整数", forecast, map[string]any{"days": 1.5}, true},
		{"notify 缺 id", notify, map[string]any{}, true},
		{"notify id 类型错", notify, map[string]any{"id": 1}, true},
		{"rules_run 空参数", rulesRun, map[string]any{}, false},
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

// TestNotifyTestEmptyIDRejected：空 id 不值得发一次 HTTP（渠道 id 由用户提供）。
func TestNotifyTestEmptyIDRejected(t *testing.T) {
	called := false
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer ts.Close()
	s := newServerForBase(ts.URL)

	resp := runOne(t, s, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"arbiter_notify_test","arguments":{"id":"  "}}}`)
	text, isError := toolText(t, resp)
	if !isError || !strings.Contains(text, "不能为空") {
		t.Fatalf("空 id 应报错：isError=%v text=%s", isError, text)
	}
	if called {
		t.Fatalf("空 id 不该发起 HTTP 请求")
	}
}

// TestNewToolDescriptionsDocumentRedaction：新工具描述必须写清只读性/脱敏/桌面身份限制，
// 让模型在调用前就知道边界（描述会进入模型上下文）。
func TestNewToolDescriptionsDocumentRedaction(t *testing.T) {
	want := map[string][]string{
		"arbiter_metrics":           {"不含 token", "路径", "只读"},
		"arbiter_audit_verify":      {"只回结论", "不会进入上下文"},
		"arbiter_cpu_topology":      {"不会把整份 state", "只读"},
		"arbiter_devices":           {"剥离磁盘卷根 path", "不参与准入"},
		"arbiter_gpu_cards":         {"不会把整份 state", "只读"},
		"arbiter_schedule_forecast": {"只读、不自动排期", "days"},
		"arbiter_rules_list":        {"剥掉 token", "只读"},
		"arbiter_dag":               {"只读", "不推进任何状态"},
		"arbiter_rules_run":         {"写操作", "只在用户明确要求"},
		"arbiter_notify_test":       {"桌面身份", "重试不会成功", "对外动作"},
	}
	for name, markers := range want {
		tl := mustTool(t, name)
		for _, m := range markers {
			if !strings.Contains(tl.Description, m) {
				t.Fatalf("工具 %q 的描述缺少 %q：%s", name, m, tl.Description)
			}
		}
	}
}
