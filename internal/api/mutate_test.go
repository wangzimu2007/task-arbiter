package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/wangzimu2007/task-arbiter/internal/apibase"
	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// post 以**桌面端**身份发 POST：这些用例验证的是业务逻辑（创建/删除/校验报文），
// 不是访问控制。默认 AI 访问模式已改成 readonly，非桌面端的审批/改设置/课表类写
// 请求会被 403 read_only 拦掉；桌面端标记是服务端明确豁免的"用户自己的界面"路径。
//
// T22 加固：敏感操作（settings 写 / processes / force-kill / guard / P-1）在桌面端
// 标记之外还要带本进程的 capability —— 这里统一带上，业务用例不必各自处理。
//
// 访问控制本身由 internal/apibase 的 access_test + settings_access_test 覆盖；
// 这里需要验证"非桌面端被拦"的用例请用 postAgent。
func post(t *testing.T, s *Server, path string, body any) (int, map[string]any) {
	t.Helper()
	return postAs(t, s, path, body, map[string]string{
		apibase.HeaderClient:     apibase.ClientDesktop,
		apibase.HeaderDesktopCap: s.DesktopCapability(),
	})
}

// postAgent 以**普通本机 AI 代理**身份发 POST（不带桌面端标记），用于验证访问模式。
func postAgent(t *testing.T, s *Server, path string, body any) (int, map[string]any) {
	t.Helper()
	return postAs(t, s, path, body, nil)
}

// postAs 发 POST 并附加 headers（nil = 不加任何标记头）。
func postAs(t *testing.T, s *Server, path string, body any, headers map[string]string) (int, map[string]any) {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			t.Fatal(err)
		}
	}
	rec := httptest.NewRecorder()
	req := localReq(httptest.NewRequest(http.MethodPost, path, &buf))
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	s.Handler().ServeHTTP(rec, req)
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

// getWithHeaders 发 GET 并附加 headers（严格模式要令牌时用）。
func getWithHeaders(t *testing.T, s *Server, path string, headers map[string]string) (int, map[string]any) {
	t.Helper()
	rec := httptest.NewRecorder()
	req := localReq(httptest.NewRequest(http.MethodGet, path, nil))
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	s.Handler().ServeHTTP(rec, req)
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

func freeState() *core.State {
	return &core.State{
		Resources: map[string]core.Resource{"gpu": {Capacity: 1}, "cpu": {Capacity: 2}, "foreground": {Capacity: 1}},
		Timetable: core.Timetable{DefaultPolicy: core.PolicyFree},
	}
}

func reservedState() *core.State {
	st := freeState()
	st.Timetable = core.Timetable{
		DefaultPolicy: core.PolicyFree,
		Blocks: []core.Block{{ID: "r1", Days: []int{1, 2, 3, 4, 5, 6, 7},
			Start: "09:00", End: "24:00", Policy: core.PolicyBusy}},
	}
	return st
}

func goodProbe() core.ProbeResult {
	return core.ProbeResult{
		VramTotalGB: 24, VramUsedGB: 4, VramUtilPct: 10, VramOK: true,
		RamTotalGB: 64, RamFreeGB: 48, RamLoadPct: 20, RamOK: true,
		CPUUtilPct: 10, CPUOK: true, ForegroundOK: true,
	}
}

func TestCreateAndAcquireRelease(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())
	code, body := post(t, s, "/api/tasks", map[string]any{
		"title": "出图", "resources": map[string]int{"gpu": 1}, "durationMin": 10,
	})
	if code != 200 {
		t.Fatalf("创建失败：%d %v", code, body)
	}
	task := body["task"].(map[string]any)
	if task["status"] != "approved" {
		t.Fatalf("空闲时段应直接 approved：%v", task["status"])
	}
	id := task["id"].(string)

	code, body = post(t, s, "/api/acquire", map[string]any{"id": id, "ttlMin": 5})
	if code != 200 {
		t.Fatalf("申请失败：%d %v", code, body)
	}
	lease := body["lease"].(map[string]any)
	leaseID := lease["id"].(string)

	code, body = post(t, s, "/api/release", map[string]any{"leaseId": leaseID})
	if code != 200 {
		t.Fatalf("释放失败：%d %v", code, body)
	}
	_, st := getDesktop(t, s, "/api/state")
	if len(st["leases"].([]any)) != 0 {
		t.Fatalf("释放后不应有租约")
	}
}

func TestReservedBlocksForeground(t *testing.T) {
	s := newTestServer(t, reservedState(), goodProbe())
	code, body := post(t, s, "/api/tasks", map[string]any{
		"title": "日常", "resources": map[string]int{"foreground": 1, "cpu": 1},
		"preapproved": true,
	})
	if code != 200 {
		t.Fatalf("创建失败：%d %v", code, body)
	}
	task := body["task"].(map[string]any)
	// A 线：preapproved 只覆盖后台任务；前台任务创建时就要 pending，
	// 与 acquire 的判据一致，不能返回 approved 误导调用方。
	if task["status"] != "pending" {
		t.Fatalf("前台 preapproved 在保留时段应为 pending：%v", task["status"])
	}
	id := task["id"].(string)

	// 保留时段仍会挡住前台任务
	// create 已是 pending；acquire 在进入保留段判据前会先拒绝非 approved。
	// 关键是“创建状态与可 acquire 能力一致”，具体错误码可以是 not approved。
	if code, body = post(t, s, "/api/acquire", map[string]any{"id": id}); code != 409 || body["error"] != "not approved" {
		t.Fatalf("pending 前台任务应 not approved：%d %v", code, body)
	}
}

func TestManualBypassesReserved(t *testing.T) {
	s := newTestServer(t, reservedState(), goodProbe())
	r3fixAway(s)
	code, body := post(t, s, "/api/tasks", map[string]any{
		"title": "手动前台", "resources": map[string]int{"foreground": 1}, "manual": true,
	})
	if code != 200 {
		t.Fatalf("创建失败：%d %v", code, body)
	}
	id := body["task"].(map[string]any)["id"].(string)
	if code, body = post(t, s, "/api/acquire", map[string]any{"id": id}); code != 200 {
		t.Fatalf("手动任务不应被保留时段拦住：%d %v", code, body)
	}
}

func TestSigninBypassesEverything(t *testing.T) {
	s := newTestServer(t, reservedState(), goodProbe())
	code, body := post(t, s, "/api/tasks", map[string]any{
		"title": "签到", "kind": "signin", "resources": map[string]int{"foreground": 1},
	})
	if code != 200 {
		t.Fatalf("创建失败：%d %v", code, body)
	}
	task := body["task"].(map[string]any)
	if task["status"] != "approved" {
		t.Fatalf("签到应直接 approved：%v", task["status"])
	}
	if code, body = post(t, s, "/api/acquire", map[string]any{"id": task["id"]}); code != 200 {
		t.Fatalf("签到不该被拦：%d %v", code, body)
	}
}

func TestSigninWindowBlocksForeground(t *testing.T) {
	st := freeState()
	st.SigninWindows = []core.Window{{ID: "s1", Days: []int{1, 2, 3, 4, 5, 6, 7},
		Start: "00:00", End: "24:00", Enabled: true}}
	s := newTestServer(t, st, goodProbe())
	code, body := post(t, s, "/api/tasks", map[string]any{
		"title": "前台任务", "resources": map[string]int{"foreground": 1}, "manual": true,
	})
	if code != 200 {
		t.Fatalf("创建失败：%d %v", code, body)
	}
	id := body["task"].(map[string]any)["id"].(string)
	code, body = post(t, s, "/api/acquire", map[string]any{"id": id})
	if code != 409 || body["error"] != "signin_window" {
		t.Fatalf("签到窗口应拦非签到前台任务：%d %v", code, body)
	}
	if body["retryAfterSec"].(float64) <= 0 {
		t.Fatalf("应给 retryAfterSec：%v", body)
	}
}

func TestYieldAndNonYieldable(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())
	// 持有者：普通后台任务
	_, body := post(t, s, "/api/tasks", map[string]any{
		"title": "占用", "resources": map[string]int{"gpu": 1}, "durationMin": 30,
	})
	holder := body["task"].(map[string]any)["id"].(string)
	if code, _ := post(t, s, "/api/acquire", map[string]any{"id": holder}); code != 200 {
		t.Fatalf("持有者申请失败")
	}
	// 抢的人：手动（可要求让路）
	_, body = post(t, s, "/api/tasks", map[string]any{
		"title": "抢的", "resources": map[string]int{"gpu": 1}, "manual": true,
	})
	reqID := body["task"].(map[string]any)["id"].(string)
	code, body := post(t, s, "/api/acquire", map[string]any{"id": reqID})
	if code != 409 || body["error"] != "yield_requested" {
		t.Fatalf("应请求让路：%d %v", code, body)
	}
	// 让路标记落到持有者租约上
	_, st := getDesktop(t, s, "/api/state")
	leases := st["leases"].([]any)
	if len(leases) != 1 {
		t.Fatalf("租约数应为 1：%d", len(leases))
	}
	if leases[0].(map[string]any)["yieldRequested"] == nil {
		t.Fatalf("租约上应有让路标记")
	}

	// 不可让路：持有者换成游戏
	s2 := newTestServer(t, freeState(), goodProbe())
	_, body = post(t, s2, "/api/tasks", map[string]any{
		"title": "游戏", "kind": "game", "resources": map[string]int{"gpu": 1},
	})
	gameID := body["task"].(map[string]any)["id"].(string)
	if code, _ := post(t, s2, "/api/acquire", map[string]any{"id": gameID}); code != 200 {
		t.Fatalf("游戏申请失败")
	}
	_, body = post(t, s2, "/api/tasks", map[string]any{
		"title": "抢的", "resources": map[string]int{"gpu": 1}, "manual": true,
	})
	code, body = post(t, s2, "/api/acquire", map[string]any{"id": body["task"].(map[string]any)["id"]})
	if code != 409 || body["error"] != "blocked_by_non_yieldable" {
		t.Fatalf("游戏不可让路：%d %v", code, body)
	}
}

func TestRenewAndExpired(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())
	code := 0
	_, body := post(t, s, "/api/tasks", map[string]any{
		"title": "长任务", "resources": map[string]int{"cpu": 1}, "durationMin": 5,
	})
	id := body["task"].(map[string]any)["id"].(string)
	if code, _ := post(t, s, "/api/acquire", map[string]any{"id": id, "ttlMin": 5}); code != 200 {
		t.Fatalf("申请失败")
	}
	if code, body = post(t, s, "/api/renew", map[string]any{"id": id, "ttlMin": 30}); code != 200 {
		t.Fatalf("续租失败：%d %v", code, body)
	}
	if code, body = post(t, s, "/api/renew", map[string]any{"id": id, "ttlMin": 0}); code != 400 {
		t.Fatalf("非法 ttl 应 400：%d %v", code, body)
	}
	if code, body = post(t, s, "/api/renew", map[string]any{"id": "nope"}); code != 404 {
		t.Fatalf("没有租约应 404：%d %v", code, body)
	}
}

func TestTaskValidation(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())
	cases := []map[string]any{
		{"title": "", "resources": map[string]int{"gpu": 1}},
		{"title": "x", "resources": map[string]int{}},
		{"title": "x", "resources": map[string]int{"bogus": 1}},
		{"title": "x", "resources": map[string]int{"gpu": 0}},
		{"title": "x", "resources": map[string]int{"gpu": 1}, "durationMin": 0},
		{"title": "x", "resources": map[string]int{"gpu": 1}, "durationMin": 9999},
	}
	for _, c := range cases {
		if code, body := post(t, s, "/api/tasks", c); code != 400 {
			t.Errorf("非法输入应 400：%v → %d %v", c, code, body)
		}
	}
}

func TestEmptyArraysSerializeAsArray(t *testing.T) {
	// v1 的 Python 列表空值序列化成 []，Go 的 nil slice 默认是 null —— 客户端会崩。
	s := newTestServer(t, freeState(), core.ProbeResult{})
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, localReq(httptest.NewRequest(http.MethodGet, "/api/state", nil)))
	body := rec.Body.String()
	for _, k := range []string{"tasks", "leases", "debts", "registry", "protected",
		"calendar", "reserved", "signinWindows"} {
		if strings.Contains(body, `"`+k+`":null`) {
			t.Fatalf("%s 不能是 null（v1 是 []）：%s", k, body)
		}
	}
}

func TestNotApprovedStringAndIdempotentRelease(t *testing.T) {
	// v1 的 acquire 对非 approved 任务返回字符串 "not approved" + status
	s := newTestServer(t, reservedState(), goodProbe())
	_, body := post(t, s, "/api/tasks", map[string]any{
		"title": "后台", "resources": map[string]int{"cpu": 1},
	})
	task := body["task"].(map[string]any)
	if task["status"] != "pending" {
		t.Fatalf("保留时段非预批准应 pending：%v", task["status"])
	}
	if reason, _ := task["reason"].(string); !strings.Contains(reason, "（") {
		t.Fatalf("pending 原因应带保留段标题：%v", task["reason"])
	}
	code, errBody := post(t, s, "/api/acquire", map[string]any{"id": task["id"]})
	if code != 409 || errBody["error"] != "not approved" || errBody["status"] != "pending" {
		t.Fatalf("应为 not approved + status：%d %v", code, errBody)
	}

	// release 幂等：没有租约也 200
	code, body = post(t, s, "/api/release", map[string]any{"id": "nope"})
	if code != 200 || body["ok"] != true {
		t.Fatalf("release 应幂等：%d %v", code, body)
	}
}
