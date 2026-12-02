package api

// 通知渠道 API 测试（T42）：CRUD/脱敏/权限/审计/迁移/分发/wechat 兼容。

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/wangzimu2007/task-arbiter/internal/apibase"
	"github.com/wangzimu2007/task-arbiter/internal/core"
	"github.com/wangzimu2007/task-arbiter/internal/notify"
)

// fakeNotifyEndpoint 是渠道发送用的 TLS 假服务（webhook 只允许 https）。
type fakeNotifyEndpoint struct {
	mu      sync.Mutex
	status  int
	count   int
	path    string
	headers http.Header
	body    []byte
}

func (f *fakeNotifyEndpoint) handler(w http.ResponseWriter, r *http.Request) {
	raw := new(bytes.Buffer)
	_, _ = raw.ReadFrom(r.Body)
	f.mu.Lock()
	f.count++
	f.path = r.URL.Path
	f.headers = r.Header.Clone()
	f.body = raw.Bytes()
	status := f.status
	f.mu.Unlock()
	if status == 0 {
		status = http.StatusOK
	}
	w.WriteHeader(status)
	_, _ = w.Write([]byte(`{"code":0}`))
}

// newFakeNotifyEndpoint 起 TLS 假服务，返回 endpoint 与可注入 Server 的客户端。
func newFakeNotifyEndpoint(t *testing.T, status int) (*fakeNotifyEndpoint, *httptest.Server, *http.Client) {
	t.Helper()
	ep := &fakeNotifyEndpoint{status: status}
	ts := httptest.NewTLSServer(http.HandlerFunc(ep.handler))
	t.Cleanup(ts.Close)
	client := ts.Client()
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return ep, ts, client
}

// doAPI 以「桌面端」或「普通本机」身份调用真实路由（桌面端自动带 cap）。
func doAPI(t *testing.T, s *Server, method, path string, body any, desktop bool) (int, map[string]any) {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			t.Fatalf("编码请求体失败：%v", err)
		}
	}
	rec := httptest.NewRecorder()
	req := localReq(httptest.NewRequest(method, path, &buf))
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if desktop {
		req.Header.Set(apibase.HeaderClient, apibase.ClientDesktop)
		req.Header.Set(apibase.HeaderDesktopCap, s.DesktopCapability())
	}
	s.Handler().ServeHTTP(rec, req)
	out := map[string]any{}
	if rec.Body.Len() > 0 {
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
	}
	return rec.Code, out
}

// createWebhookChannel 通过 API 建一个 webhook 渠道，返回脱敏摘要。
func createWebhookChannel(t *testing.T, s *Server, id, url string, extra map[string]any) map[string]any {
	t.Helper()
	body := map[string]any{
		"id": id, "type": "webhook", "name": "测试渠道", "enabled": true,
		"minSeverity": "info", "config": map[string]string{"url": url},
	}
	for k, v := range extra {
		body[k] = v
	}
	code, out := doAPI(t, s, http.MethodPost, "/api/notify/channels", body, true)
	if code != 200 {
		t.Fatalf("建渠道失败：%d %v", code, out)
	}
	ch, _ := out["channel"].(map[string]any)
	if ch == nil {
		t.Fatalf("响应缺 channel：%v", out)
	}
	return ch
}

func TestNotifyChannelsCRUDAndRedaction(t *testing.T) {
	const token = "SCT-super-secret-9876"
	s := newTestServer(t, nil, core.ProbeResult{})
	ep, ts, client := newFakeNotifyEndpoint(t, 0)
	s.NotifyHTTPClient = client

	ch := createWebhookChannel(t, s, "ch-a", ts.URL+"/hook/"+token, nil)
	if ch["id"] != "ch-a" || ch["configured"] != true {
		t.Fatalf("创建响应不对：%v", ch)
	}
	if _, has := ch["config"]; has {
		t.Fatalf("响应不能含 config（可能含密钥）：%v", ch)
	}
	hint, _ := ch["hint"].(string)
	if strings.Contains(hint, token) {
		t.Fatalf("hint 泄漏 token：%q", hint)
	}

	// 列表 + /api/state 都只能看到脱敏摘要。
	code, list := doAPI(t, s, http.MethodGet, "/api/notify/channels", nil, true)
	if code != 200 || len(list["channels"].([]any)) != 1 {
		t.Fatalf("渠道列表不对：%d %v", code, list)
	}
	if types, _ := list["types"].([]any); len(types) < 8 {
		t.Fatalf("types 应列出支持的渠道类型：%v", list["types"])
	}
	code, state := doAPI(t, s, http.MethodGet, "/api/state", nil, false)
	if code != 200 {
		t.Fatalf("/api/state 失败：%d", code)
	}
	channels, _ := state["notifyChannels"].([]any)
	if len(channels) != 1 {
		t.Fatalf("/api/state.notifyChannels 应有 1 条：%v", state["notifyChannels"])
	}
	stateJSON, _ := json.Marshal(state)
	if strings.Contains(string(stateJSON), token) {
		t.Fatalf("/api/state 泄漏渠道密钥：%s", stateJSON)
	}

	// 更新：只改名字 + 追加 headers，config 按键合并（url 保留）。
	code, updated := doAPI(t, s, http.MethodPut, "/api/notify/channels/ch-a", map[string]any{
		"id": "ch-a", "name": "改名后的渠道",
		"config": map[string]string{"headers": "X-Test: 1"},
	}, true)
	if code != 200 {
		t.Fatalf("更新失败：%d %v", code, updated)
	}
	if updated["channel"].(map[string]any)["name"] != "改名后的渠道" {
		t.Fatalf("更新没生效：%v", updated)
	}
	if ep.count != 0 {
		t.Fatalf("更新不应触发发送：%d", ep.count)
	}

	// 删除后再删应 404。
	if code, _ := doAPI(t, s, http.MethodDelete, "/api/notify/channels/ch-a", nil, true); code != 200 {
		t.Fatalf("删除失败：%d", code)
	}
	if code, body := doAPI(t, s, http.MethodDelete, "/api/notify/channels/ch-a", nil, true); code != http.StatusNotFound {
		t.Fatalf("重复删除应 404：%d %v", code, body)
	}
}

func TestNotifyChannelPermissions(t *testing.T) {
	s := newTestServer(t, nil, core.ProbeResult{})
	if code, body := doAPI(t, s, http.MethodGet, "/api/notify/channels", nil, false); code != http.StatusForbidden {
		t.Fatalf("非桌面读渠道应 403：%d %v", code, body)
	}
	if code, _ := doAPI(t, s, http.MethodPost, "/api/notify/channels", map[string]any{
		"type": "webhook", "name": "x", "config": map[string]string{"url": "https://example.com/h"},
	}, false); code != http.StatusForbidden {
		t.Fatalf("非桌面写渠道应 403：%d", code)
	}
	if code, _ := doAPI(t, s, http.MethodPost, "/api/notify/send", map[string]any{
		"severity": "warn", "title": "x",
	}, false); code != http.StatusForbidden {
		t.Fatalf("非桌面分发应 403：%d", code)
	}
	if code, _ := doAPI(t, s, http.MethodGet, "/api/notify/deliveries", nil, false); code != http.StatusForbidden {
		t.Fatalf("非桌面读发送记录应 403：%d", code)
	}
}

func TestNotifyChannelAuditShape(t *testing.T) {
	s := newTestServer(t, nil, core.ProbeResult{})
	_, ts, client := newFakeNotifyEndpoint(t, 0)
	s.NotifyHTTPClient = client
	createWebhookChannel(t, s, "ch-audit", ts.URL+"/hook", nil)
	if code, _ := doAPI(t, s, http.MethodPost, "/api/notify/channels/ch-audit/test", nil, true); code != 200 {
		t.Fatalf("测试发送失败：%d", code)
	}
	if code, _ := doAPI(t, s, http.MethodDelete, "/api/notify/channels/ch-audit", nil, true); code != 200 {
		t.Fatalf("删除失败：%d", code)
	}
	events, err := s.Store.RecentEvents(100)
	if err != nil {
		t.Fatalf("读审计失败：%v", err)
	}
	want := map[string]bool{
		"notify_channel_created": false,
		"notify_channel_tested":  false,
		"notify_channel_deleted": false,
	}
	for _, ev := range events {
		if _, ok := want[ev.Kind]; !ok {
			continue
		}
		want[ev.Kind] = true
		if ev.Actor != "desktop" {
			t.Fatalf("%s actor 应为 desktop：%q", ev.Kind, ev.Actor)
		}
		var detail map[string]any
		if err := json.Unmarshal([]byte(ev.Detail), &detail); err != nil {
			t.Fatalf("%s detail 不是 JSON：%q", ev.Kind, ev.Detail)
		}
		if len(detail) != 3 {
			t.Fatalf("%s detail 只应有 id/type/name：%v", ev.Kind, detail)
		}
		for _, key := range []string{"id", "type", "name"} {
			if _, ok := detail[key]; !ok {
				t.Fatalf("%s detail 缺 %s：%v", ev.Kind, key, detail)
			}
		}
		if strings.Contains(ev.Detail, "url") || strings.Contains(ev.Detail, "token") {
			t.Fatalf("%s detail 泄漏配置键：%s", ev.Kind, ev.Detail)
		}
	}
	for kind, seen := range want {
		if !seen {
			t.Fatalf("缺少审计事件 %s：%v", kind, events)
		}
	}
}

func TestNotifyChannelTestSendMergeKeepsSecret(t *testing.T) {
	s := newTestServer(t, nil, core.ProbeResult{})
	ep, ts, client := newFakeNotifyEndpoint(t, 0)
	s.NotifyHTTPClient = client
	createWebhookChannel(t, s, "ch-merge", ts.URL+"/hook", nil)
	// 只更新 headers，不回传 url（前端不会拿到密钥）。
	if code, out := doAPI(t, s, http.MethodPut, "/api/notify/channels/ch-merge", map[string]any{
		"id": "ch-merge", "config": map[string]string{"headers": "X-Trace: abc"},
	}, true); code != 200 {
		t.Fatalf("更新失败：%d %v", code, out)
	}
	code, out := doAPI(t, s, http.MethodPost, "/api/notify/channels/ch-merge/test", nil, true)
	if code != 200 || out["ok"] != true {
		t.Fatalf("测试发送失败：%d %v", code, out)
	}
	if ep.count != 1 || ep.headers.Get("X-Trace") != "abc" {
		t.Fatalf("合并后的配置没生效：count=%d header=%q", ep.count, ep.headers.Get("X-Trace"))
	}
	// 发送记录里应有这条测试发送。
	code, deliveries := doAPI(t, s, http.MethodGet, "/api/notify/deliveries?limit=10", nil, true)
	if code != 200 {
		t.Fatalf("读发送记录失败：%d", code)
	}
	list, _ := deliveries["deliveries"].([]any)
	if len(list) == 0 {
		t.Fatal("发送记录为空")
	}
	first := list[0].(map[string]any)
	if first["channelId"] != "ch-merge" || first["status"] != "sent" || first["attempts"].(float64) < 1 {
		t.Fatalf("发送记录形状不对：%v", first)
	}
}

func TestNotifyChannelTestSendFailure(t *testing.T) {
	s := newTestServer(t, nil, core.ProbeResult{})
	_, ts, client := newFakeNotifyEndpoint(t, http.StatusUnauthorized)
	s.NotifyHTTPClient = client
	createWebhookChannel(t, s, "ch-bad", ts.URL+"/hook", nil)
	code, out := doAPI(t, s, http.MethodPost, "/api/notify/channels/ch-bad/test", nil, true)
	if code != http.StatusBadGateway || out["ok"] != false {
		t.Fatalf("401 测试发送应 502：%d %v", code, out)
	}
	detail, _ := out["detail"].(string)
	if strings.Contains(detail, ts.URL) || strings.Contains(detail, "SCT") {
		t.Fatalf("错误泄漏 URL/密钥：%q", detail)
	}
}

func TestNotifySendDispatchAndDedupe(t *testing.T) {
	s := newTestServer(t, nil, core.ProbeResult{})
	ep, ts, client := newFakeNotifyEndpoint(t, 0)
	s.NotifyHTTPClient = client
	createWebhookChannel(t, s, "ch-warn", ts.URL+"/hook", map[string]any{"minSeverity": "warn"})

	// info 级别被渠道最低级别过滤。
	code, out := doAPI(t, s, http.MethodPost, "/api/notify/send", map[string]any{
		"severity": "info", "title": "低级别", "body": "x", "event": "test",
	}, true)
	if code != 200 || out["reason"] != notify.SkipNoChannels {
		t.Fatalf("info 应被过滤：%d %v", code, out)
	}
	if ep.count != 0 {
		t.Fatalf("被过滤时不应发送：%d", ep.count)
	}

	send := map[string]any{"severity": "warn", "title": "重要通知", "body": "渲染失败", "event": "task_done"}
	code, out = doAPI(t, s, http.MethodPost, "/api/notify/send", send, true)
	if code != 200 || out["sent"].(float64) != 1 {
		t.Fatalf("warn 应发送成功：%d %v", code, out)
	}
	if ep.count != 1 {
		t.Fatalf("应发出 1 次请求：%d", ep.count)
	}
	// 去重窗口内重复同一消息。
	if _, out := doAPI(t, s, http.MethodPost, "/api/notify/send", send, true); out["reason"] != notify.SkipDuplicate {
		t.Fatalf("重复消息应去重：%v", out)
	}
	// 显式 dedupeKey 不同则照发。
	send["dedupeKey"] = "another"
	if _, out := doAPI(t, s, http.MethodPost, "/api/notify/send", send, true); out["sent"].(float64) != 1 {
		t.Fatalf("不同 dedupeKey 应发送：%v", out)
	}
	if ep.count != 2 {
		t.Fatalf("应累计 2 次请求：%d", ep.count)
	}

	// 通知总开关关闭 → 整体跳过。
	off := false
	if err := s.Store.UpdateAlways(func(st *core.State) { st.Settings.NotifyEnabled = &off }); err != nil {
		t.Fatalf("改设置失败：%v", err)
	}
	if _, out := doAPI(t, s, http.MethodPost, "/api/notify/send", map[string]any{
		"severity": "warn", "title": "关掉后", "body": "x", "dedupeKey": "off",
	}, true); out["reason"] != notify.SkipNotifyDisabled {
		t.Fatalf("总开关关闭时应跳过：%v", out)
	}
}

func TestNotifySendFailureWritesNotificationEvent(t *testing.T) {
	s := newTestServer(t, nil, core.ProbeResult{})
	_, ts, client := newFakeNotifyEndpoint(t, http.StatusInternalServerError)
	s.NotifyHTTPClient = client
	createWebhookChannel(t, s, "ch-fail", ts.URL+"/hook/secret-token", nil)
	code, out := doAPI(t, s, http.MethodPost, "/api/notify/send", map[string]any{
		"severity": "critical", "title": "重要失败", "body": "x", "dedupeKey": "fail-1",
	}, true)
	if code != 200 || out["failed"].(float64) != 1 {
		t.Fatalf("投递失败应如实上报：%d %v", code, out)
	}
	events, err := s.Store.RecentEvents(50)
	if err != nil {
		t.Fatalf("读审计失败：%v", err)
	}
	found := false
	for _, ev := range events {
		if ev.Kind != "rule_notify" {
			continue
		}
		found = true
		var detail map[string]any
		if err := json.Unmarshal([]byte(ev.Detail), &detail); err != nil {
			t.Fatalf("通知事件 detail 不是 JSON：%q", ev.Detail)
		}
		msg, _ := detail["message"].(string)
		if !strings.Contains(msg, "通知投递失败") {
			t.Fatalf("通知事件文案不对：%q", msg)
		}
		if strings.Contains(ev.Detail, "secret-token") || strings.Contains(ev.Detail, ts.URL) {
			t.Fatalf("通知事件泄漏 URL/token：%s", ev.Detail)
		}
	}
	if !found {
		t.Fatal("重要投递失败应写 rule_notify 事件进通知中心")
	}
	// 发送记录里的错误文本也不能带 token/URL。
	_, deliveries := doAPI(t, s, http.MethodGet, "/api/notify/deliveries", nil, true)
	deliveryJSON, _ := json.Marshal(deliveries)
	if strings.Contains(string(deliveryJSON), "secret-token") || strings.Contains(string(deliveryJSON), ts.URL) {
		t.Fatalf("发送记录泄漏 URL/token：%s", deliveryJSON)
	}
}

func TestNotifyChannelsLegacyMigration(t *testing.T) {
	const legacyKey = "SCTmigratedTokenABCD"
	_, ts, client := newFakeNotifyEndpoint(t, 0)
	s := newTestServer(t, &core.State{
		SchemaVersion: 1,
		Settings:      core.Settings{NotifyWechatURL: ts.URL + "/" + legacyKey + ".send"},
	}, core.ProbeResult{})
	s.NotifyHTTPClient = client
	s.WechatHTTPClient = client

	// 迁移前：state 里没有渠道，但 legacy URL 仍是脱敏的。
	_, state := doAPI(t, s, http.MethodGet, "/api/state", nil, false)
	if len(state["notifyChannels"].([]any)) != 0 {
		t.Fatalf("迁移前不应有渠道：%v", state["notifyChannels"])
	}
	s.EnsureNotifyChannels()
	s.EnsureNotifyChannels() // 幂等：不重复创建
	_, list := doAPI(t, s, http.MethodGet, "/api/notify/channels", nil, true)
	channels := list["channels"].([]any)
	if len(channels) != 1 {
		t.Fatalf("迁移后应有 1 条渠道：%v", channels)
	}
	ch := channels[0].(map[string]any)
	if ch["id"] != notify.LegacyChannelID || ch["type"] != "serverchan" || ch["name"] != notify.LegacyChannelName {
		t.Fatalf("迁移渠道形状不对：%v", ch)
	}
	// state 脱敏：只有主机名 + token 末 4 位。
	_, state = doAPI(t, s, http.MethodGet, "/api/state", nil, false)
	stateJSON, _ := json.Marshal(state)
	if strings.Contains(string(stateJSON), legacyKey) {
		t.Fatalf("/api/state 泄漏 legacy 微信 URL：%s", stateJSON)
	}
	if !strings.Contains(string(stateJSON), "ABCD") {
		t.Fatalf("/api/state 应给核对提示（末 4 位）：%s", stateJSON)
	}
	// legacy settings 仍走 T36 脱敏。
	settings, _ := state["settings"].(map[string]any)
	if _, has := settings["notifyWechatURL"]; has {
		t.Fatalf("settings 不得回读 notifyWechatURL：%v", settings)
	}
	if settings["notifyWechatConfigured"] != true {
		t.Fatalf("settings 应标记 notifyWechatConfigured：%v", settings)
	}
	// 审计只写了一次迁移。
	events, _ := s.Store.RecentEvents(100)
	migrated := 0
	for _, ev := range events {
		if ev.Kind == "notify_channel_migrated" {
			migrated++
			if strings.Contains(ev.Detail, legacyKey) {
				t.Fatalf("迁移审计泄漏 URL：%s", ev.Detail)
			}
		}
	}
	if migrated != 1 {
		t.Fatalf("迁移审计应只写一次，实际 %d", migrated)
	}
}

func TestNotifyWechatCompatUsesChannel(t *testing.T) {
	const key = "SCTcompatTokenWXYZ"
	ep, ts, client := newFakeNotifyEndpoint(t, 0)
	s := newTestServer(t, &core.State{
		SchemaVersion: 1,
		Settings:      core.Settings{NotifyWechatURL: ts.URL + "/" + key + ".send"},
	}, core.ProbeResult{})
	s.NotifyHTTPClient = client
	s.WechatHTTPClient = client
	s.EnsureNotifyChannels()

	code, out := doAPI(t, s, http.MethodPost, "/api/notify/wechat",
		map[string]string{"title": "任务完成", "desp": "渲染结束"}, true)
	if code != 200 || out["ok"] != true {
		t.Fatalf("渠道兼容发送失败：%d %v", code, out)
	}
	if ep.count != 1 {
		t.Fatalf("应通过渠道发出 1 次：%d", ep.count)
	}
	var payload map[string]string
	if err := json.Unmarshal(ep.body, &payload); err != nil || payload["title"] != "任务完成" {
		t.Fatalf("兼容层请求体不对：%v %s", err, ep.body)
	}
}

func TestNotifyWechatLegacyFallback(t *testing.T) {
	ep, ts, client := newFakeNotifyEndpoint(t, 0)
	s := newTestServer(t, &core.State{
		SchemaVersion: 1,
		Settings:      core.Settings{NotifyWechatURL: ts.URL + "/SCTlegacy.send"},
	}, core.ProbeResult{})
	s.NotifyHTTPClient = client
	s.WechatHTTPClient = client
	// 故意不调用 EnsureNotifyChannels：没有渠道文件时走 legacy URL 发送。
	code, out := doAPI(t, s, http.MethodPost, "/api/notify/wechat",
		map[string]string{"title": "legacy", "desp": "body"}, true)
	if code != 200 || out["ok"] != true || ep.count != 1 {
		t.Fatalf("legacy 回退发送失败：%d %v count=%d", code, out, ep.count)
	}
}

func TestNotifyChannelsInvalidConfigDoesNotLeak(t *testing.T) {
	s := newTestServer(t, nil, core.ProbeResult{})
	const secret = "SECRET-IN-BAD-URL"
	code, out := doAPI(t, s, http.MethodPost, "/api/notify/channels", map[string]any{
		"type": "webhook", "name": "坏配置",
		"config": map[string]string{"url": "http://" + secret + ".example/hook"},
	}, true)
	if code != http.StatusBadRequest {
		t.Fatalf("非法配置应 400：%d %v", code, out)
	}
	bodyJSON, _ := json.Marshal(out)
	if strings.Contains(string(bodyJSON), secret) {
		t.Fatalf("校验错误泄漏配置值：%s", bodyJSON)
	}
}

// TestNotifyHuaweiPushStateAndAuditRedaction 覆盖 T44 华为 Push Kit 渠道的
// 脱敏与「默认禁用」语义：
//   - 渠道摘要 / GET 列表 / /api/state / 审计 detail 都不出现 appSecret/deviceToken；
//   - hint 只给 appId 供核对；
//   - 未配置的 huaweipush 渠道无法创建（400 + 未配置中文原因）；
//   - 已配置但 enabled=false 的渠道在分发时记 skipped_disabled，不发起网络请求。
func TestNotifyHuaweiPushStateAndAuditRedaction(t *testing.T) {
	const (
		appID       = "691234567890123456"
		appSecret   = "HW-APP-SECRET-MUST-NOT-LEAK"
		deviceToken = "HW-DEVICE-TOKEN-MUST-NOT-LEAK"
	)
	s := newTestServer(t, nil, core.ProbeResult{})

	code, out := doAPI(t, s, http.MethodPost, "/api/notify/channels", map[string]any{
		"id": "ch-hw", "type": "huaweipush", "name": "鸿蒙推送",
		"enabled": false, "minSeverity": "info",
		"config": map[string]string{"appid": appID, "appsecret": appSecret, "devicetoken": deviceToken},
	}, true)
	if code != http.StatusOK {
		t.Fatalf("创建 huaweipush 渠道失败：%d %v", code, out)
	}
	ch, _ := out["channel"].(map[string]any)
	if ch["configured"] != true || ch["enabled"] != false {
		t.Fatalf("渠道摘要不对（应配置完整且默认不启用）：%v", ch)
	}
	if _, has := ch["config"]; has {
		t.Fatalf("响应不能含 config：%v", ch)
	}
	hint, _ := ch["hint"].(string)
	if !strings.Contains(hint, appID) {
		t.Fatalf("hint 应包含 appId 供核对：%q", hint)
	}
	if strings.Contains(hint, appSecret) || strings.Contains(hint, deviceToken) {
		t.Fatalf("hint 泄漏密钥：%q", hint)
	}

	// GET /api/notify/channels：types 含 huaweipush，列表仍脱敏。
	code, list := doAPI(t, s, http.MethodGet, "/api/notify/channels", nil, true)
	if code != http.StatusOK {
		t.Fatalf("渠道列表失败：%d", code)
	}
	hasType := false
	for _, typ := range list["types"].([]any) {
		if typ == "huaweipush" {
			hasType = true
		}
	}
	if !hasType {
		t.Fatalf("types 应包含 huaweipush：%v", list["types"])
	}
	listJSON, _ := json.Marshal(list)
	if strings.Contains(string(listJSON), appSecret) || strings.Contains(string(listJSON), deviceToken) {
		t.Fatalf("渠道列表泄漏密钥：%s", listJSON)
	}

	// /api/state 的 notifyChannels 只含脱敏摘要。
	code, state := doAPI(t, s, http.MethodGet, "/api/state", nil, false)
	if code != http.StatusOK {
		t.Fatalf("/api/state 失败：%d", code)
	}
	channels, _ := state["notifyChannels"].([]any)
	if len(channels) != 1 {
		t.Fatalf("/api/state.notifyChannels 应有 1 条：%v", state["notifyChannels"])
	}
	stateJSON, _ := json.Marshal(state)
	if strings.Contains(string(stateJSON), appSecret) || strings.Contains(string(stateJSON), deviceToken) {
		t.Fatalf("/api/state 泄漏华为 Push 密钥：%s", stateJSON)
	}

	// 全量审计事件都不得出现密钥。
	events, err := s.Store.RecentEvents(100)
	if err != nil {
		t.Fatalf("读审计失败：%v", err)
	}
	for _, ev := range events {
		if strings.Contains(ev.Detail, appSecret) || strings.Contains(ev.Detail, deviceToken) {
			t.Fatalf("审计 detail 泄漏密钥：kind=%s detail=%s", ev.Kind, ev.Detail)
		}
	}

	// 未配置的 huaweipush 渠道不允许创建：400 + 未配置中文原因，且不触发任何请求。
	code, badOut := doAPI(t, s, http.MethodPost, "/api/notify/channels", map[string]any{
		"id": "ch-hw-empty", "type": "huaweipush", "name": "未配置", "config": map[string]string{},
	}, true)
	if code != http.StatusBadRequest {
		t.Fatalf("未配置的 huaweipush 渠道应 400：%d %v", code, badOut)
	}
	if detail, _ := badOut["detail"].(string); !strings.Contains(detail, "华为 Push Kit 未配置") {
		t.Fatalf("错误原因应说明未配置：%v", badOut)
	}

	// 默认禁用：已配置但 enabled=false 的渠道分发时只记 skipped_disabled，不发请求。
	code, sendOut := doAPI(t, s, http.MethodPost, "/api/notify/send", map[string]any{
		"severity": "warn", "title": "华为渠道默认禁用", "body": "x", "dedupeKey": "hw-default-off",
	}, true)
	if code != http.StatusOK || sendOut["reason"] != notify.SkipNoChannels {
		t.Fatalf("默认禁用的渠道不应发送：%d %v", code, sendOut)
	}
	deliveries, _ := sendOut["deliveries"].([]any)
	if len(deliveries) != 1 || deliveries[0].(map[string]any)["status"] != notify.DeliverySkippedDisabled {
		t.Fatalf("应记 skipped_disabled：%v", deliveries)
	}

	// API 新建时未显式传 enabled：huaweipush 默认关（与 UI 新建弹窗一致），其它类型保持默认开。
	code, autoOut := doAPI(t, s, http.MethodPost, "/api/notify/channels", map[string]any{
		"id": "ch-hw-auto", "type": "huaweipush", "name": "鸿蒙推送（未传 enabled）",
		"config": map[string]string{"appid": appID, "appsecret": appSecret, "devicetoken": deviceToken},
	}, true)
	if code != http.StatusOK {
		t.Fatalf("创建 huaweipush 渠道失败：%d %v", code, autoOut)
	}
	autoCh, _ := autoOut["channel"].(map[string]any)
	if autoCh["enabled"] != false {
		t.Fatalf("未显式传 enabled 的 huaweipush 渠道应默认关：%v", autoCh)
	}
	code, hookOut := doAPI(t, s, http.MethodPost, "/api/notify/channels", map[string]any{
		"id": "ch-hook-auto", "type": "webhook", "name": "普通渠道（未传 enabled）",
		"config": map[string]string{"url": "https://example.com/hook"},
	}, true)
	if code != http.StatusOK {
		t.Fatalf("创建 webhook 渠道失败：%d %v", code, hookOut)
	}
	hookCh, _ := hookOut["channel"].(map[string]any)
	if hookCh["enabled"] != true {
		t.Fatalf("其它类型未传 enabled 时应保持默认开：%v", hookCh)
	}
}
