package api

// 手机端移动 facade（A2）测试：state 白名单、calendar 只读、approve pending、
// approve 非 pending 拒绝、scope、无会话 401、CSRF、以及「移动凭证不能访问桌面端点」。
//
// 测试约定沿用 A1（mobile_auth_test.go）：
//   - 模拟 Tailscale Serve：RemoteAddr 是 127.0.0.1、Host 是 ARBITER_MOBILE_HOSTS 里
//     配置的 tailnet 主机名 —— 证明 loopback 不是授权，cookie 才是唯一凭证；
//   - 配对/会话用 A1 的 helper（issueMobilePairingCode / pairMobileSession）；
//   - 时间用可控的 mobileTestClock。

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// mobileFacadeState 是移动 facade 测试状态：pending/approved/running 三种任务、
// 一条活跃租约、一条保留段 + 一个课程块，以及**敏感设置**（证明 state 投影不泄露）。
func mobileFacadeState(now time.Time) *core.State {
	st := freeState()
	// 敏感字段：任何 state 投影都不许出现（原始 JSON 子串断言会用到）。
	st.Settings.NotifyWechatURL = "https://secret-notify.example/hook"
	st.Settings.NotifyMutedSources = []string{"secret-muted-source"}
	st.Timetable = core.Timetable{
		DefaultPolicy: core.PolicyFree,
		TermStart:     "2026-09-01",
		Blocks: []core.Block{
			{ID: "r1", Label: "保留：游戏时间", Days: []int{1, 2, 3, 4, 5, 6, 7}, Start: "09:00", End: "24:00", Policy: core.PolicyBusy},
			{ID: "c1", Label: "课程：数学", Days: []int{1, 3, 5}, Start: "08:00", End: "09:30", Policy: core.PolicyFree, BufferBefore: 10, BufferAfter: 15},
		},
	}
	st.Tasks = []core.Task{
		{
			ID: "t-pending", Title: "待批准：出图", Kind: "gpu", Priority: "P0",
			Status: core.TaskPending, Resources: map[string]int{"gpu": 1},
			DurationMin: 10, CreatedAt: core.TimeOf(now.Add(-5 * time.Minute)),
			Reason: "等待人工批准", LeaseID: "should-not-leak",
		},
		{
			ID: "t-approved", Title: "已批准任务", Kind: "cpu", Priority: "P2",
			Status: core.TaskApproved, Resources: map[string]int{"cpu": 1},
			CreatedAt: core.TimeOf(now.Add(-time.Hour)),
		},
		{
			ID: "t-running", Title: "运行中任务", Kind: "gpu", Priority: "P1",
			Status: core.TaskRunning, LeaseID: "lease-1",
			Resources: map[string]int{"gpu": 1}, CreatedAt: core.TimeOf(now.Add(-30 * time.Minute)),
		},
	}
	st.Leases = []core.Lease{{
		ID: "lease-1", TaskID: "t-running", Title: "运行中任务",
		Resources: map[string]int{"gpu": 1},
		StartedAt: core.TimeOf(now.Add(-10 * time.Minute)),
		ExpiresAt: core.TimeOf(now.Add(50 * time.Minute)),
	}}
	return st
}

// newMobileFacadeServer 建一个启用移动 lane、状态可预期的测试 Server。
func newMobileFacadeServer(t *testing.T) (*Server, *mobileTestClock) {
	t.Helper()
	s, clock := newMobileTestServer(t)
	if err := s.Store.Update(func(st *core.State) error {
		*st = *mobileFacadeState(clock.now)
		return nil
	}); err != nil {
		t.Fatalf("写入测试状态失败：%v", err)
	}
	return s, clock
}

// mobileJSONReq 发一次带移动会话的 JSON/读请求。
func mobileJSONReq(t *testing.T, s *Server, method, path string, cookie *http.Cookie, body any, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	return doMobileReq(t, s, mobileReqOpts{
		method:  method,
		path:    path,
		host:    mobileTestHost,
		cookie:  cookie,
		body:    body,
		headers: headers,
	})
}

// mobileApproveHeaders 是移动审批要求的头：lane 统一强制的 X-Arbiter-Mobile。
func mobileApproveHeaders() map[string]string {
	return map[string]string{HeaderMobileClient: MobileClientValue}
}

// findTaskByID 从库里读任务（断言最终状态用）。
func findTaskByID(t *testing.T, s *Server, id string) *core.Task {
	t.Helper()
	st, err := s.Store.Load()
	if err != nil {
		t.Fatalf("读状态失败：%v", err)
	}
	for i := range st.Tasks {
		if st.Tasks[i].ID == id {
			cp := st.Tasks[i]
			return &cp
		}
	}
	return nil
}

// ---- state：白名单投影 ----

func TestMobileStateWhitelist(t *testing.T) {
	s, _ := newMobileFacadeServer(t)
	cookie := pairMobileSession(t, s)

	rec := mobileJSONReq(t, s, http.MethodGet, MobileStatePath, cookie, nil, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("移动 state 应 200，实际 %d %s", rec.Code, rec.Body.String())
	}
	body := decodeMobileBody(t, rec)

	// 服务器时间 + mode（保留段 09:00-24:00 覆盖 12:00 → reserved）。
	if body["now"] == nil || body["now"] == "" {
		t.Fatalf("state 必须带服务器时间：%v", body)
	}
	if body["mode"] != "reserved" {
		t.Fatalf("当前应处于保留段（reserved），实际 %v", body["mode"])
	}

	// pending：只有 pending，且字段是白名单。
	pending, ok := body["pending"].([]any)
	if !ok || len(pending) != 1 {
		t.Fatalf("pending 应只有 1 条待批准任务：%v", body["pending"])
	}
	taskObj, _ := pending[0].(map[string]any)
	if taskObj["id"] != "t-pending" || taskObj["title"] != "待批准：出图" {
		t.Fatalf("pending 投影内容不对：%v", taskObj)
	}
	allowedTaskKeys := map[string]bool{
		"id": true, "title": true, "kind": true, "priority": true, "manual": true,
		"durationMin": true, "resources": true, "onBehalfOf": true, "createdAt": true,
	}
	for k := range taskObj {
		if !allowedTaskKeys[k] {
			t.Fatalf("pending 投影出现未列入白名单的字段 %q：%v", k, taskObj)
		}
	}
	if body["pendingTotal"] != float64(1) {
		t.Fatalf("pendingTotal 应为 1：%v", body["pendingTotal"])
	}

	// leases：白名单字段。
	leases, ok := body["leases"].([]any)
	if !ok || len(leases) != 1 {
		t.Fatalf("leases 应有 1 条：%v", body["leases"])
	}
	leaseObj, _ := leases[0].(map[string]any)
	if leaseObj["id"] != "lease-1" || leaseObj["taskId"] != "t-running" {
		t.Fatalf("lease 投影内容不对：%v", leaseObj)
	}
	allowedLeaseKeys := map[string]bool{
		"id": true, "taskId": true, "title": true, "resources": true,
		"startedAt": true, "expiresAt": true, "expired": true, "overrun": true, "renews": true,
	}
	for k := range leaseObj {
		if !allowedLeaseKeys[k] {
			t.Fatalf("lease 投影出现未列入白名单的字段 %q：%v", k, leaseObj)
		}
	}

	// calendar/reserved 只读摘要。
	cal, ok := body["calendar"].(map[string]any)
	if !ok {
		t.Fatalf("state 必须带 calendar 只读摘要：%v", body)
	}
	if cal["mode"] != "reserved" || cal["currentReserved"] == nil {
		t.Fatalf("calendar 投影缺 mode/currentReserved：%v", cal)
	}
	reserved, _ := cal["reserved"].([]any)
	if len(reserved) != 1 {
		t.Fatalf("calendar.reserved 应有 1 条：%v", cal["reserved"])
	}
	blocks, _ := cal["calendar"].([]any)
	if len(blocks) != 1 {
		t.Fatalf("calendar.calendar 应有 1 个课程块：%v", cal["calendar"])
	}

	// session 摘要只含非秘密字段；绝不出现会话 token。
	sess, ok := body["session"].(map[string]any)
	if !ok || sess["id"] == "" || sess["expiresAt"] == nil {
		t.Fatalf("session 摘要不完整：%v", body["session"])
	}
	raw := rec.Body.String()
	if strings.Contains(raw, cookie.Value) {
		t.Fatalf("state 响应泄露了会话 token")
	}

	// 白名单硬断言：settings/notifyChannels/devices/secrets 等一个都不许出现。
	forbidden := []string{
		"settings", "notifyChannels", "devices", "notifyWechatURL",
		"secret-notify.example", "secret-muted-source",
		"registry", "protected", "debts", "signinWindows", "signinDone",
		"policy", "backupAuto", "dag", "rules", "timetable",
		"leaseId", "should-not-leak", "holderPid", "processReport", "reportToken",
	}
	for _, bad := range forbidden {
		if strings.Contains(raw, bad) {
			t.Fatalf("移动 state 泄露了非白名单内容 %q：%s", bad, raw)
		}
	}
}

func TestMobileStateRequiresSession(t *testing.T) {
	s, _ := newMobileFacadeServer(t)

	// 没有 cookie：lane 401（不是 404 —— 未认证请求不能枚举移动路径）。
	rec := mobileJSONReq(t, s, http.MethodGet, MobileStatePath, nil, nil, nil)
	if rec.Code != http.StatusUnauthorized || mobileErrCode(t, rec) != "unauthorized" {
		t.Fatalf("未配对访问 state 应 401 unauthorized：%d %s", rec.Code, rec.Body.String())
	}

	// 伪造 cookie 同样 401。
	forged := &http.Cookie{Name: mobileCookieName, Value: strings.Repeat("ab", 32)} //nolint:gosec // 测试 Cookie 故意省略 Secure
	rec = mobileJSONReq(t, s, http.MethodGet, MobileStatePath, forged, nil, nil)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("伪造会话访问 state 应 401，实际 %d", rec.Code)
	}
}

// ---- calendar：只读投影 ----

func TestMobileActivityEndpoint(t *testing.T) {
	s, _ := newMobileFacadeServer(t)
	cookie := pairMobileSession(t, s)
	rec := doMobileReq(t, s, mobileReqOpts{method: http.MethodGet, path: MobileActivityPath, host: mobileTestHost, cookie: cookie})
	if rec.Code != http.StatusOK {
		t.Fatalf("activity 应 200，实际 %d %s", rec.Code, rec.Body.String())
	}
	body := decodeMobileBody(t, rec)
	if _, ok := body["items"].([]any); !ok {
		t.Fatalf("activity.items 应为数组：%v", body)
	}
	raw := rec.Body.String()
	for _, bad := range []string{"settings", "notifyChannels", "devices", "token", "cookie"} {
		if strings.Contains(raw, bad) {
			t.Fatalf("activity 泄露 %q：%s", bad, raw)
		}
	}
}

func TestMobileCalendarReadOnly(t *testing.T) {
	s, _ := newMobileFacadeServer(t)
	cookie := pairMobileSession(t, s)

	rec := mobileJSONReq(t, s, http.MethodGet, MobileCalendarPath, cookie, nil, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("移动 calendar 应 200，实际 %d %s", rec.Code, rec.Body.String())
	}
	body := decodeMobileBody(t, rec)
	if body["mode"] != "reserved" {
		t.Fatalf("calendar.mode 应为 reserved：%v", body["mode"])
	}
	cur, _ := body["currentReserved"].(map[string]any)
	if cur == nil || cur["title"] != "保留：游戏时间" {
		t.Fatalf("calendar.currentReserved 不对：%v", body["currentReserved"])
	}
	reserved, _ := body["reserved"].([]any)
	if len(reserved) != 1 || reserved[0].(map[string]any)["id"] != "r1" {
		t.Fatalf("calendar.reserved 应含 r1：%v", body["reserved"])
	}

	// 只读投影：不含 pending/leases/settings 等非日程内容。
	raw := rec.Body.String()
	for _, bad := range []string{"pending", "leases", "settings", "notifyWechatURL", "devices"} {
		if strings.Contains(raw, bad) {
			t.Fatalf("移动 calendar 不应包含 %q：%s", bad, raw)
		}
	}

	// 写方法一律 405（日程编辑是第二阶段，不在移动端）。
	rec = mobileJSONReq(t, s, http.MethodPost, MobileCalendarPath, cookie, map[string]any{}, mobileApproveHeaders())
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST calendar 应 405，实际 %d %s", rec.Code, rec.Body.String())
	}
}

// ---- approve：pending 成功 + 审计 ----

func TestMobileApprovePending(t *testing.T) {
	s, _ := newMobileFacadeServer(t)
	cookie := pairMobileSession(t, s)
	sess, ok := mobileSessionFor(t, s, cookie)
	if !ok {
		t.Fatalf("测试会话应有效")
	}

	rec := mobileJSONReq(t, s, http.MethodPost, MobileApprovePath, cookie,
		map[string]any{"taskId": "t-pending", "ttlMin": 5}, mobileApproveHeaders())
	if rec.Code != http.StatusOK {
		t.Fatalf("批准 pending 应 200，实际 %d %s", rec.Code, rec.Body.String())
	}
	body := decodeMobileBody(t, rec)
	if body["ok"] != true || body["status"] != "approved" || body["ttlMin"] != float64(5) {
		t.Fatalf("批准响应不对：%v", body)
	}
	if body["taskId"] != "t-pending" {
		t.Fatalf("批准响应 taskId 不对：%v", body)
	}

	// 库里的任务确实被批准，且记录了 TTL。
	approved := findTaskByID(t, s, "t-pending")
	if approved == nil || approved.Status != core.TaskApproved || approved.ApprovalTTLMin != 5 {
		t.Fatalf("任务未被正确批准：%+v", approved)
	}
	if approved.ApprovedAt == nil {
		t.Fatalf("批准应记录 approvedAt")
	}

	// 移动安全审计：mobile_approve，actor=mobile，detail 含任务与会话，且无 token 明文。
	events := recentEventsByKind(t, s, KindMobileApprove)
	if len(events) != 1 {
		t.Fatalf("应写 1 条 mobile_approve，实际 %d：%+v", len(events), events)
	}
	e := events[0]
	if e.Actor != "mobile" {
		t.Fatalf("mobile_approve 的 actor 应为 mobile，实际 %q", e.Actor)
	}
	if e.Fields["id"] != "t-pending" || e.Fields["title"] != "待批准：出图" {
		t.Fatalf("mobile_approve detail 应含 id/title：%v", e.Fields)
	}
	if e.Fields["from"] != "pending" || e.Fields["to"] != "approved" {
		t.Fatalf("mobile_approve detail 应写清 from→to：%v", e.Fields)
	}
	if e.Fields["sessionId"] != sess.ID {
		t.Fatalf("mobile_approve detail 应记录会话 id：%v", e.Fields)
	}
	if e.Fields["ttlMin"] != float64(5) {
		t.Fatalf("mobile_approve detail ttlMin 应为 5：%v", e.Fields)
	}
	detailRaw, _ := json.Marshal(e.Fields)
	if strings.Contains(string(detailRaw), cookie.Value) {
		t.Fatalf("mobile_approve 审计泄露了会话 token：%s", detailRaw)
	}

	// 任务域事实也写了 task_approved（actor=mobile 标明来源）。
	taskEvents := recentEventsByKind(t, s, "task_approved")
	if len(taskEvents) != 1 || taskEvents[0].Actor != "mobile" {
		t.Fatalf("任务域应写 1 条 actor=mobile 的 task_approved：%+v", taskEvents)
	}

	// 再批一次同一任务：不再是 pending → 409，且不写第二条 mobile_approve。
	rec = mobileJSONReq(t, s, http.MethodPost, MobileApprovePath, cookie,
		map[string]any{"taskId": "t-pending"}, mobileApproveHeaders())
	if rec.Code != http.StatusConflict || mobileErrCode(t, rec) != "bad_state" {
		t.Fatalf("重复批准应 409 bad_state：%d %s", rec.Code, rec.Body.String())
	}
	if got := recentEventsByKind(t, s, KindMobileApprove); len(got) != 1 {
		t.Fatalf("失败的批准不应写 mobile_approve：%+v", got)
	}

	// state 里 pending 列表也同步清空。
	rec = mobileJSONReq(t, s, http.MethodGet, MobileStatePath, cookie, nil, nil)
	pending, _ := decodeMobileBody(t, rec)["pending"].([]any)
	if len(pending) != 0 {
		t.Fatalf("批准后 state.pending 应为空：%v", pending)
	}
}

// ---- approve：非 pending / 不存在 / 参数错误全部拒绝 ----

func TestMobileApproveRejectsNonPending(t *testing.T) {
	s, _ := newMobileFacadeServer(t)
	cookie := pairMobileSession(t, s)

	cases := []struct {
		name    string
		body    any
		want    int
		wantErr string
	}{
		{"已批准任务", map[string]any{"taskId": "t-approved"}, http.StatusConflict, "bad_state"},
		{"运行中任务", map[string]any{"taskId": "t-running"}, http.StatusConflict, "bad_state"},
		{"不存在的任务", map[string]any{"taskId": "no-such-task"}, http.StatusNotFound, "task_not_found"},
		{"空 taskId", map[string]any{"taskId": ""}, http.StatusBadRequest, "invalid_param"},
		{"TTL 小于下限", map[string]any{"taskId": "t-pending", "ttlMin": 3}, http.StatusBadRequest, "invalid_param"},
		{"TTL 大于上限", map[string]any{"taskId": "t-pending", "ttlMin": 999}, http.StatusBadRequest, "invalid_param"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			rec := mobileJSONReq(t, s, http.MethodPost, MobileApprovePath, cookie, c.body, mobileApproveHeaders())
			if rec.Code != c.want || mobileErrCode(t, rec) != c.wantErr {
				t.Fatalf("%s：期望 %d %s，实际 %d %s", c.name, c.want, c.wantErr, rec.Code, rec.Body.String())
			}
		})
	}

	// 所有失败都不能有副作用：pending 仍 pending、没有 mobile_approve 审计。
	if got := findTaskByID(t, s, "t-pending"); got == nil || got.Status != core.TaskPending {
		t.Fatalf("失败请求不应改变任务状态：%+v", got)
	}
	if got := recentEventsByKind(t, s, KindMobileApprove); len(got) != 0 {
		t.Fatalf("失败请求不应写 mobile_approve：%+v", got)
	}

	// 失败若干次后仍能正常批准，说明没有把任务/会话搞坏。
	rec := mobileJSONReq(t, s, http.MethodPost, MobileApprovePath, cookie,
		map[string]any{"taskId": "t-pending"}, mobileApproveHeaders())
	if rec.Code != http.StatusOK {
		t.Fatalf("合法请求应仍能批准：%d %s", rec.Code, rec.Body.String())
	}
}

// ---- CSRF：lane 统一要求 X-Arbiter-Mobile；handler 只额外要求 JSON ----

func TestMobileApproveCSRFAndContentType(t *testing.T) {
	s, _ := newMobileFacadeServer(t)
	cookie := pairMobileSession(t, s)

	// 缺 X-Arbiter-Mobile：lane 层 403。
	rec := mobileJSONReq(t, s, http.MethodPost, MobileApprovePath, cookie,
		map[string]any{"taskId": "t-pending"}, nil)
	if rec.Code != http.StatusForbidden || mobileErrCode(t, rec) != "csrf_header_required" {
		t.Fatalf("缺自定义头应 403 csrf_header_required：%d %s", rec.Code, rec.Body.String())
	}
	if got := findTaskByID(t, s, "t-pending"); got == nil || got.Status != core.TaskPending {
		t.Fatalf("CSRF 拒绝后任务不应被批准：%+v", got)
	}

	// 带自定义头但用表单 content-type：写接口只收 JSON → 415。
	rec = doMobileReq(t, s, mobileReqOpts{
		method:          http.MethodPost,
		path:            MobileApprovePath,
		host:            mobileTestHost,
		cookie:          cookie,
		headers:         mobileApproveHeaders(),
		rawBody:         `{"taskId":"t-pending"}`,
		formContentType: true,
	})
	if rec.Code != http.StatusUnsupportedMediaType || mobileErrCode(t, rec) != "json_required" {
		t.Fatalf("表单请求应 415 json_required：%d %s", rec.Code, rec.Body.String())
	}

	// GET approve：405（read 方法不需要 CSRF 头，但不是合法方法）。
	rec = mobileJSONReq(t, s, http.MethodGet, MobileApprovePath, cookie, nil, nil)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET approve 应 405，实际 %d %s", rec.Code, rec.Body.String())
	}

	// 没有会话：lane 401。
	rec = mobileJSONReq(t, s, http.MethodPost, MobileApprovePath, nil,
		map[string]any{"taskId": "t-pending"}, mobileApproveHeaders())
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("无会话审批应 401，实际 %d %s", rec.Code, rec.Body.String())
	}
}

// ---- facade 路由同样受移动 lane 的 Host/Origin 闸门约束 ----

func TestMobileFacadeHostAndOrigin(t *testing.T) {
	s, _ := newMobileFacadeServer(t)
	cookie := pairMobileSession(t, s)

	cases := []struct {
		name    string
		method  string
		path    string
		host    string
		origin  string
		want    int
		wantErr string
	}{
		{"state 坏 Host", http.MethodGet, MobileStatePath, "evil.example.com", "", http.StatusMisdirectedRequest, "bad_host"},
		{"state 跨源 Origin", http.MethodGet, MobileStatePath, mobileTestHost, "https://evil.example.com", http.StatusForbidden, "bad_origin"},
		{"calendar 坏 Host", http.MethodGet, MobileCalendarPath, "evil.example.com", "", http.StatusMisdirectedRequest, "bad_host"},
		{"approve 坏 Host", http.MethodPost, MobileApprovePath, "evil.example.com", "", http.StatusMisdirectedRequest, "bad_host"},
		{"approve 跨源 Origin", http.MethodPost, MobileApprovePath, mobileTestHost, "https://evil.example.com", http.StatusForbidden, "bad_origin"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			headers := mobileApproveHeaders()
			if c.origin != "" {
				headers["Origin"] = c.origin
			}
			var body any
			if c.method == http.MethodPost {
				body = map[string]any{"taskId": "t-pending"}
			}
			rec := doMobileReq(t, s, mobileReqOpts{
				method:  c.method,
				path:    c.path,
				host:    c.host,
				cookie:  cookie,
				body:    body,
				headers: headers,
			})
			if rec.Code != c.want || mobileErrCode(t, rec) != c.wantErr {
				t.Fatalf("%s：期望 %d %s，实际 %d %s", c.name, c.want, c.wantErr, rec.Code, rec.Body.String())
			}
		})
	}

	// 被拦的请求不能产生副作用：任务仍是 pending。
	if got := findTaskByID(t, s, "t-pending"); got == nil || got.Status != core.TaskPending {
		t.Fatalf("Host/Origin 拒绝后任务不应被批准：%+v", got)
	}
}

// ---- scope：缺 read / approve 时 403（直接调 handler，模拟 lane 已注入会话） ----

func TestMobileFacadeScopeDenied(t *testing.T) {
	s, _ := newMobileFacadeServer(t)
	ma := mobileAuthFor(s)

	// 只有 approve scope → state（read）拒绝。
	r := httptest.NewRequest(http.MethodGet, MobileStatePath, nil)
	r = r.WithContext(contextWithMobileSession(MobileSession{ID: "ms-scope-test", Scopes: []string{MobileScopeApprove}}))
	rec := httptest.NewRecorder()
	ma.handleMobileState(rec, r)
	if rec.Code != http.StatusForbidden || mobileErrCode(t, rec) != "mobile_scope_denied" {
		t.Fatalf("缺 read scope 应 403 mobile_scope_denied：%d %s", rec.Code, rec.Body.String())
	}

	// 只有 read scope → approve 拒绝，且任务保持 pending。
	r = httptest.NewRequest(http.MethodPost, MobileApprovePath, strings.NewReader(`{"taskId":"t-pending"}`))
	r.Header.Set("Content-Type", "application/json")
	r = r.WithContext(contextWithMobileSession(MobileSession{ID: "ms-scope-test", Scopes: []string{MobileScopeRead}}))
	rec = httptest.NewRecorder()
	ma.handleMobileApprove(rec, r)
	if rec.Code != http.StatusForbidden || mobileErrCode(t, rec) != "mobile_scope_denied" {
		t.Fatalf("缺 approve scope 应 403 mobile_scope_denied：%d %s", rec.Code, rec.Body.String())
	}
	if got := findTaskByID(t, s, "t-pending"); got == nil || got.Status != core.TaskPending {
		t.Fatalf("scope 拒绝后任务不应被批准：%+v", got)
	}
}

// ---- 移动凭证不能访问桌面端点（grants/settings/force-kill/desktop approve） ----

func TestMobileCannotReachDesktopEndpoints(t *testing.T) {
	s, _ := newMobileFacadeServer(t)
	cookie := pairMobileSession(t, s)

	// 经 Serve（Host 是 tailnet）访问任何非 /m、非 /api/mobile 路径：桌面侧 Host 白名单
	// 直接 421 —— 移动 cookie 不会被这些端点当作授权。
	desktopPaths := []struct {
		method string
		path   string
	}{
		{http.MethodGet, "/api/settings"},
		{http.MethodGet, "/api/approval/grants"},
		{http.MethodGet, "/api/state"},
		{http.MethodPost, "/api/preempt/force-kill"},
		{http.MethodPost, "/api/approve"},
	}
	for _, c := range desktopPaths {
		body := map[string]any{"id": "t-pending", "confirm": true, "taskId": "t-pending"}
		rec := mobileJSONReq(t, s, c.method, c.path, cookie, body, mobileApproveHeaders())
		if rec.Code != http.StatusMisdirectedRequest || mobileErrCode(t, rec) != "bad_host" {
			t.Fatalf("%s %s 应被桌面 Host 闸门拦成 421 bad_host，实际 %d %s",
				c.method, c.path, rec.Code, rec.Body.String())
		}
	}

	// 即使把 cookie 硬塞给本机回环请求，桌面 /api/approve 的权限也不来自移动会话：
	// 默认 readonly 档下写操作 403 read_only（桌面审批还要求桌面 capability）。
	rec := doMobileReq(t, s, mobileReqOpts{
		method:  http.MethodPost,
		path:    "/api/approve",
		headers: mobileApproveHeaders(),
		cookie:  cookie,
		body:    map[string]any{"id": "t-pending"},
	})
	if rec.Code != http.StatusForbidden || mobileErrCode(t, rec) != "read_only" {
		t.Fatalf("移动 cookie 不应解锁桌面 /api/approve：%d %s", rec.Code, rec.Body.String())
	}
	if got := findTaskByID(t, s, "t-pending"); got == nil || got.Status != core.TaskPending {
		t.Fatalf("桌面 approve 被拒后任务不应被批准：%+v", got)
	}

	// 路径穿越也不能把移动 lane 变成桌面入口：清理路径后 ServeMux 只会重定向，
	// 不会把这个请求交给 /api/settings（断言不是 200 且不含设置内容）。
	rec = doMobileReq(t, s, mobileReqOpts{
		method: http.MethodGet,
		path:   "/api/mobile/../settings",
		host:   mobileTestHost,
		cookie: cookie,
	})
	if rec.Code == http.StatusOK {
		t.Fatalf("路径穿越不应返回 200：%d %s", rec.Code, rec.Body.String())
	}
}

// ---- /m 静态页：配对入口 + 不接 Wails + 无第三方资源 ----

func TestMobileUIPage(t *testing.T) {
	s, _ := newMobileFacadeServer(t)
	rec := doMobileReq(t, s, mobileReqOpts{method: http.MethodGet, path: "/m", host: mobileTestHost})
	if rec.Code != http.StatusOK {
		t.Fatalf("手机端静态页应 200，实际 %d", rec.Code)
	}
	raw := rec.Body.String()

	// 页面必须提供配对入口，并且自己调用移动接口（不依赖 Wails 桥）。
	for _, want := range []string{
		`id="pairCard"`, `id="pairForm"`, `id="codeInput"`,
		`id="pendingList"`, `id="calendarCard"`,
		"/api/mobile/pair", "/api/mobile/state", "/api/mobile/approve",
		"X-Arbiter-Mobile", `id="calGrid"`, `id="calTitle"`,
	} {
		if !strings.Contains(raw, want) {
			t.Fatalf("手机页缺少 %q", want)
		}
	}
	// 不接 Wails / 不引入第三方库或 CDN。
	for _, bad := range []string{"window.go.main", "wails", "cdn.", "unpkg", "jsdelivr", "googleapis"} {
		if strings.Contains(strings.ToLower(raw), strings.ToLower(bad)) {
			t.Fatalf("手机页不应出现 %q（不接 Wails/第三方资源）", bad)
		}
	}
	if strings.Contains(raw, "http://") || strings.Contains(raw, "https://") {
		t.Fatalf("手机页不应引用任何外部 URL")
	}

	// 其它方法 405。
	rec = doMobileReq(t, s, mobileReqOpts{method: http.MethodPost, path: "/m", host: mobileTestHost})
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST /m 应 405，实际 %d", rec.Code)
	}

	// PWA 资源：manifest / 图标 / Service Worker 必须可被浏览器直接取到。
	for _, tc := range []struct {
		path string
		ct   string
	}{
		{"/m/manifest.webmanifest", "application/manifest+json"},
		{"/m/icon-192.png", "image/png"},
		{"/m/icon-512.png", "image/png"},
		{"/m/apple-touch-icon.png", "image/png"},
		{"/m/sw.js", "application/javascript"},
	} {
		rec = doMobileReq(t, s, mobileReqOpts{method: http.MethodGet, path: tc.path, host: mobileTestHost})
		if rec.Code != http.StatusOK {
			t.Fatalf("%s 应 200，实际 %d", tc.path, rec.Code)
		}
		if got := rec.Header().Get("Content-Type"); !strings.HasPrefix(got, tc.ct) {
			t.Fatalf("%s Content-Type=%q，期望 %q", tc.path, got, tc.ct)
		}
	}
	rec = doMobileReq(t, s, mobileReqOpts{method: http.MethodGet, path: "/m/no-such-asset.js", host: mobileTestHost})
	if rec.Code != http.StatusNotFound {
		t.Fatalf("未知 PWA 资源应 404，实际 %d", rec.Code)
	}
}
