package api

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/apibase"
	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// T20 任务优先级（机器打分 + 人工钉住）的 API 层回归。
//
// 覆盖四块：
//  1) /api/state 现场填充计算字段 + tasksByPriority（且 tasks 数组顺序不变）；
//  2) POST /api/tasks 建任务不伪造 priority、响应带计算字段；
//  3) POST /api/tasks/priority 设置/清除/404/400 + 只读档白名单可用；
//  4) 计算字段不落库（重新读库时存储里仍是用户输入，不能把打分快照固化）。
//
// 时间基准：newTestServer 注入 Now = 2026-11-30 10:00（周一）。

// prioState 造一个含不同因子任务的库：签到 / 手动钉住 P-1 / 普通 / 长任务带告警。
func prioState() *core.State {
	now := time.Date(2026, 11, 30, 10, 0, 0, 0, time.Local)
	return &core.State{
		SchemaVersion: 1,
		Resources:     map[string]core.Resource{"cpu": {Capacity: 2}, "foreground": {Capacity: 1}},
		Timetable:     core.Timetable{DefaultPolicy: core.PolicyFree},
		Tasks: []core.Task{
			{
				ID: "t-signin", Title: "每日签到", Kind: "signin",
				Resources: map[string]int{"cpu": 1}, DurationMin: 5,
				Status: core.TaskApproved, CreatedAt: core.TimeOf(now.Add(-5 * time.Minute)),
			},
			{
				ID: "t-pinned", Title: "用户钉住的任务", Kind: "file", Priority: "P-1", Manual: true,
				Resources: map[string]int{"cpu": 1}, DurationMin: 30,
				Status: core.TaskApproved, CreatedAt: core.TimeOf(now.Add(-1 * time.Minute)),
			},
			{
				ID: "t-plain", Title: "普通后台任务", Kind: "file",
				Resources: map[string]int{"cpu": 1}, DurationMin: 30,
				Status: core.TaskApproved, CreatedAt: core.TimeOf(now.Add(-30 * time.Minute)),
			},
			{
				ID: "t-long", Title: "长任务", Kind: "file",
				Resources: map[string]int{"cpu": 1}, DurationMin: 90,
				Warnings: []string{"上次失败"},
				Status:   core.TaskPending, CreatedAt: core.TimeOf(now),
			},
		},
	}
}

// stateTasks 从 /api/state 响应里取 tasks 数组（[]any）。
func stateTasks(t *testing.T, body map[string]any) []any {
	t.Helper()
	raw, ok := body["tasks"].([]any)
	if !ok {
		t.Fatalf("/api/state 的 tasks 不是数组：%v", body["tasks"])
	}
	return raw
}

// taskByID 在 tasks 数组里按 id 找任务对象。
func taskByID(t *testing.T, list []any, id string) map[string]any {
	t.Helper()
	for _, it := range list {
		m, ok := it.(map[string]any)
		if ok && m["id"] == id {
			return m
		}
	}
	t.Fatalf("tasks 里找不到 %s", id)
	return nil
}

// TestStatePriorityFieldsFilled：每个任务都带分/明细/档位/来源，且口径正确。
func TestStatePriorityFieldsFilled(t *testing.T) {
	s := newTestServer(t, prioState(), core.ProbeResult{})
	code, body := getDesktop(t, s, "/api/state")
	if code != http.StatusOK {
		t.Fatalf("/api/state 应 200，got %d", code)
	}
	tasks := stateTasks(t, body)

	// 签到：50 分 + 短任务 10 分 + 等待 5 分钟（连续折算 2 分）= 62 → P1（40..69）
	signin := taskByID(t, tasks, "t-signin")
	if signin["priorityScore"].(float64) != 62 {
		t.Fatalf("签到任务分数应为 62：%v", signin["priorityScore"])
	}
	if signin["priorityTier"] != "P1" || signin["prioritySource"] != "auto" {
		t.Fatalf("签到任务档位/来源错：tier=%v source=%v", signin["priorityTier"], signin["prioritySource"])
	}
	reasons, _ := signin["priorityReasons"].([]any)
	if len(reasons) < 2 || reasons[0] != "签到类 +50" {
		t.Fatalf("签到任务 reasons 应可解释：%v", signin["priorityReasons"])
	}

	// 钉住 P-1：档位/来源显式，机器分照样给出（手动任务 +30、等待 1 分钟 0 分）
	pinned := taskByID(t, tasks, "t-pinned")
	if pinned["priorityTier"] != "P-1" || pinned["prioritySource"] != "explicit" {
		t.Fatalf("钉住任务应为 P-1/explicit：tier=%v source=%v", pinned["priorityTier"], pinned["prioritySource"])
	}
	if pinned["priorityScore"].(float64) != 30 {
		t.Fatalf("钉住任务仍应有机器分 30：%v", pinned["priorityScore"])
	}

	// 普通任务：等待 30 分钟 → 15 分 → P2（15..39）
	plain := taskByID(t, tasks, "t-plain")
	if plain["priorityScore"].(float64) != 15 || plain["priorityTier"] != "P2" {
		t.Fatalf("普通任务应 15 分/P2：score=%v tier=%v", plain["priorityScore"], plain["priorityTier"])
	}

	// 长任务：90 分钟 -10、告警 1 条 -5、等待 0 → 裁到 0 → P3
	long := taskByID(t, tasks, "t-long")
	if long["priorityScore"] != nil {
		// 0 分带 omitempty，JSON 里不出现这个键
		t.Fatalf("0 分应被 omitempty 省略：%v", long["priorityScore"])
	}
	if long["priorityTier"] != "P3" || long["prioritySource"] != "auto" {
		t.Fatalf("长任务应 P3/auto：tier=%v source=%v", long["priorityTier"], long["prioritySource"])
	}

	// 时间窗：签到窗口只剩 10 分钟 → 普通任务 +25（这是 Context 链路的端到端验证）
	st2 := prioState()
	st2.SigninWindows = []core.Window{{
		ID: "w1", Title: "签到窗口", Days: []int{1}, Start: "09:50", End: "10:10", Enabled: true,
	}}
	s2 := newTestServer(t, st2, core.ProbeResult{})
	_, body2 := getDesktop(t, s2, "/api/state")
	plain2 := taskByID(t, stateTasks(t, body2), "t-plain")
	if plain2["priorityScore"].(float64) != 40 { // 15 + 25
		t.Fatalf("签到窗口剩余 10 分钟应 +25：%v", plain2["priorityScore"])
	}
}

// TestStateTasksByPriority：tasksByPriority 按「档位→分数→先到先得」排序；
// tasks 数组保持库里顺序（A/B 契约：只加字段、不重排）。
func TestStateTasksByPriority(t *testing.T) {
	s := newTestServer(t, prioState(), core.ProbeResult{})
	_, body := getDesktop(t, s, "/api/state")

	// tasks 原顺序不变
	var ids []string
	for _, it := range stateTasks(t, body) {
		ids = append(ids, it.(map[string]any)["id"].(string))
	}
	want := []string{"t-signin", "t-pinned", "t-plain", "t-long"}
	if len(ids) != len(want) {
		t.Fatalf("tasks 数量变了：%v", ids)
	}
	for i := range want {
		if ids[i] != want[i] {
			t.Fatalf("tasks 数组顺序必须保持库里顺序：got %v want %v", ids, want)
		}
	}

	// tasksByPriority：P-1 → P1(52) → P2(15) → P3(0)
	raw, ok := body["tasksByPriority"].([]any)
	if !ok {
		t.Fatalf("tasksByPriority 不是数组：%v", body["tasksByPriority"])
	}
	var order []string
	for _, it := range raw {
		order = append(order, it.(string))
	}
	wantOrder := []string{"t-pinned", "t-signin", "t-plain", "t-long"}
	if len(order) != len(wantOrder) {
		t.Fatalf("tasksByPriority 数量错：%v", order)
	}
	for i := range wantOrder {
		if order[i] != wantOrder[i] {
			t.Fatalf("tasksByPriority 排序错：got %v want %v", order, wantOrder)
		}
	}
}

// TestCreateTaskNoPriorityDefault：建任务不伪造 P2，响应带机器计算字段。
func TestCreateTaskNoPriorityDefault(t *testing.T) {
	s := newTestServer(t, freeState(), core.ProbeResult{})
	code, body := post(t, s, "/api/tasks", map[string]any{
		"title": "后台任务", "resources": []string{"cpu"}, "durationMin": 30,
	})
	if code != http.StatusOK {
		t.Fatalf("建任务应 200，got %d %v", code, body)
	}
	task, _ := body["task"].(map[string]any)
	if task == nil {
		t.Fatalf("响应缺 task：%v", body)
	}
	// 不再写入默认 P2：库里 priority 为空（响应里 priority 键存在但为空串）
	if task["priority"] != "" {
		t.Fatalf("建任务不应伪造 priority，got %v", task["priority"])
	}
	if task["prioritySource"] != "auto" {
		t.Fatalf("未指定优先级应走机器判断：%v", task["prioritySource"])
	}
	if _, ok := task["priorityTier"].(string); !ok {
		t.Fatalf("响应应带 priorityTier：%v", task)
	}

	// 显式传 P0 → 人工钉住
	code, body = post(t, s, "/api/tasks", map[string]any{
		"title": "前台任务", "resources": []string{"foreground"}, "durationMin": 10, "priority": "P1",
	})
	if code != http.StatusOK {
		t.Fatalf("建任务应 200：%d %v", code, body)
	}
	task = body["task"].(map[string]any)
	if task["priority"] != "P1" || task["priorityTier"] != "P1" || task["prioritySource"] != "explicit" {
		t.Fatalf("显式 priority 应原样钉住：%v", task)
	}
}

// TestPinTaskPriority：设置/清除、响应字段、落库语义（计算字段不落库）。
func TestPinTaskPriority(t *testing.T) {
	s := newTestServer(t, prioState(), core.ProbeResult{})

	// 1) 钉住 P-1
	code, body := post(t, s, "/api/tasks/priority", map[string]any{"id": "t-plain", "pinned": "P-1"})
	if code != http.StatusOK || body["ok"] != true {
		t.Fatalf("钉住应 200 ok：%d %v", code, body)
	}
	task := body["task"].(map[string]any)
	if task["priority"] != "P-1" || task["priorityTier"] != "P-1" || task["prioritySource"] != "explicit" {
		t.Fatalf("钉住后字段错：%v", task)
	}
	if _, ok := task["priorityReasons"].([]any); !ok {
		// 普通任务等待 30 分钟有 aging 明细，应有 reasons
		t.Fatalf("钉住响应应带 priorityReasons：%v", task)
	}

	// /api/state 能读回钉住结果，且 tasksByPriority 里它排到最前
	_, stBody := getDesktop(t, s, "/api/state")
	plain := taskByID(t, stateTasks(t, stBody), "t-plain")
	if plain["priorityTier"] != "P-1" || plain["prioritySource"] != "explicit" {
		t.Fatalf("state 应读回钉住：%v", plain)
	}
	first := stBody["tasksByPriority"].([]any)[0]
	if first != "t-plain" && first != "t-pinned" {
		t.Fatalf("钉住 P-1 的任务应排最前：%v", stBody["tasksByPriority"])
	}

	// 2) 清除钉住 → 回到机器判断
	code, body = post(t, s, "/api/tasks/priority", map[string]any{"id": "t-plain", "pinned": ""})
	if code != http.StatusOK {
		t.Fatalf("清除应 200：%d %v", code, body)
	}
	task = body["task"].(map[string]any)
	if task["priority"] != "" || task["prioritySource"] != "auto" || task["priorityTier"] != "P2" {
		t.Fatalf("清除后应回到机器判断：%v", task)
	}

	// 3) 落库语义：重新 Load 时存储里只有用户输入，没有计算字段
	loaded, err := s.Store.Load()
	if err != nil {
		t.Fatalf("Load 失败：%v", err)
	}
	for _, x := range loaded.Tasks {
		if x.PriorityScore != 0 || x.PriorityTier != "" || x.PrioritySource != "" || len(x.PriorityReasons) != 0 {
			t.Fatalf("计算字段不应落库：%+v", x)
		}
	}

	// 4) 审计事件（可选字段，但写了就要能查到）
	events, err := s.Store.RecentEvents(5)
	if err != nil {
		t.Fatalf("RecentEvents 失败：%v", err)
	}
	found := false
	for _, e := range events {
		if e.Kind == "task_priority_pinned" {
			found = true
		}
	}
	if !found {
		t.Fatalf("应有 task_priority_pinned 审计事件：%v", events)
	}
}

// TestPinTaskPriorityInvalid：非法档位 / 缺 id → 400 invalid_param；不存在 → 404。
func TestPinTaskPriorityInvalid(t *testing.T) {
	s := newTestServer(t, prioState(), core.ProbeResult{})
	cases := []struct {
		name string
		body map[string]any
		want int
		code string
	}{
		{"非法档位", map[string]any{"id": "t-plain", "pinned": "P9"}, http.StatusBadRequest, "invalid_param"},
		{"档位乱写", map[string]any{"id": "t-plain", "pinned": "high"}, http.StatusBadRequest, "invalid_param"},
		{"缺 id", map[string]any{"pinned": "P0"}, http.StatusBadRequest, "invalid_param"},
		{"空 id", map[string]any{"id": "  ", "pinned": "P0"}, http.StatusBadRequest, "invalid_param"},
		{"任务不存在", map[string]any{"id": "nope", "pinned": "P0"}, http.StatusNotFound, "task_not_found"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			code, body := post(t, s, "/api/tasks/priority", c.body)
			if code != c.want || body["error"] != c.code {
				t.Fatalf("应 %d/%s，got %d %v", c.want, c.code, code, body)
			}
		})
	}
	// 非法请求不改任何任务
	_, stBody := getDesktop(t, s, "/api/state")
	plain := taskByID(t, stateTasks(t, stBody), "t-plain")
	if plain["prioritySource"] != "auto" {
		t.Fatalf("非法请求不应改任务：%v", plain)
	}
}

// TestPinTaskPriorityAllowedInReadonly：只读档下钉住端点仍可用（调度脚本白名单）。
func TestPinTaskPriorityAllowedInReadonly(t *testing.T) {
	st := prioState()
	st.Settings.AIAccessMode = apibase.AccessModeReadOnly
	s := newTestServer(t, st, core.ProbeResult{})

	// 非桌面端（普通本机 AI 代理）调 /api/tasks/priority → 白名单放行
	code, body := postAgent(t, s, "/api/tasks/priority", map[string]any{"id": "t-plain", "pinned": "P0"})
	if code != http.StatusOK || body["ok"] != true {
		t.Fatalf("只读档下钉住应放行：%d %v", code, body)
	}
	// 对照：非白名单写操作仍被拦（证明只读档确实生效，不是测试没设上）
	if code, _ := postAgent(t, s, "/api/approve", map[string]any{"id": "t-plain"}); code != http.StatusForbidden {
		t.Fatalf("只读档下审批应 403，got %d", code)
	}
	// 桌面端在只读档下也能用
	if code, body := post(t, s, "/api/tasks/priority", map[string]any{"id": "t-plain", "pinned": ""}); code != http.StatusOK {
		t.Fatalf("桌面端清除应 200：%d %v", code, body)
	}
}

// TestPriorityFieldsOnlyAdditive：加字段不改既有字段的值/形状。
func TestPriorityFieldsOnlyAdditive(t *testing.T) {
	s := newTestServer(t, prioState(), core.ProbeResult{})
	_, body := getDesktop(t, s, "/api/state")
	for _, it := range stateTasks(t, body) {
		m := it.(map[string]any)
		for _, key := range []string{"id", "title", "kind", "resources", "durationMin", "status", "createdAt", "priority"} {
			if _, ok := m[key]; !ok {
				t.Fatalf("既有字段 %q 不应消失：%v", key, m)
			}
		}
	}
	// 新字段只在计算时出现（有分/有来源）；原始 priority 语义不变（钉住的仍是 P-1）
	pinned := taskByID(t, stateTasks(t, body), "t-pinned")
	if pinned["priority"] != "P-1" {
		t.Fatalf("priority 字段语义不变：%v", pinned["priority"])
	}
}

// TestPriorityPinRoundTripViaJSON：用原始 JSON body 走一遍（防止 Decode 对大小写/空格容错回退）。
func TestPriorityPinRoundTripViaJSON(t *testing.T) {
	s := newTestServer(t, prioState(), core.ProbeResult{})
	raw := []byte(`{"id":"t-plain","pinned":" p-1 "}`)
	code, body := post(t, s, "/api/tasks/priority", json.RawMessage(raw))
	if code != http.StatusOK {
		t.Fatalf("容忍大小写/空格：%d %v", code, body)
	}
	if body["task"].(map[string]any)["priority"] != "P-1" {
		t.Fatalf("应规范化为 P-1：%v", body["task"])
	}
}

// TestStatePriorityExcludesPreempted：已让路中断的任务不再出现在「该跑什么」列表，
// 只在 preempted 列表里出现（T21）。
func TestStatePriorityExcludesPreempted(t *testing.T) {
	s := newTestServer(t, prioState(), core.ProbeResult{})
	var id string
	if err := s.Store.Update(func(st *core.State) error {
		id = st.Tasks[0].ID
		st.Tasks[0].Status = core.TaskPreempted
		return nil
	}); err != nil {
		t.Fatalf("改状态失败：%v", err)
	}
	_, body := getDesktop(t, s, "/api/state")
	for _, it := range body["tasksByPriority"].([]any) {
		if it.(string) == id {
			t.Fatalf("preempted 任务不应出现在 tasksByPriority：%v", body["tasksByPriority"])
		}
	}
	found := false
	for _, it := range body["preempted"].([]any) {
		if it.(map[string]any)["id"] == id {
			found = true
		}
	}
	if !found {
		t.Fatalf("preempted 任务应出现在 preempted 列表：%v", body["preempted"])
	}
}
