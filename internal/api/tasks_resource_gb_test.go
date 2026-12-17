package api

// T77：POST /api/tasks 对显式 vramGB / ramGB 的范围校验（防负值绕过准入闸门）。
//
// 审计证据：字段直接落库（mutate.go），而 core.Admit 只在 need.VramGB>0 时判显存、
// 内存判定用 need.RamGB+headroom —— 负值整段跳过闸门。所以入口 400 是主闸。

import (
	"strings"
	"testing"
)

// TestCreateTaskRejectsInvalidResourceGB：负值/超上限 → 400 invalid_param，且不落库。
func TestCreateTaskRejectsInvalidResourceGB(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())
	base := func(extra map[string]any) map[string]any {
		body := map[string]any{"title": "T77 校验", "resources": map[string]int{"cpu": 1}}
		for k, v := range extra {
			body[k] = v
		}
		return body
	}
	cases := []struct {
		name string
		body map[string]any
		want string // detail 里必须出现的字段名
	}{
		{"vramGB 负值", base(map[string]any{"vramGB": -1}), "vramGB"},
		{"ramGB 负值", base(map[string]any{"ramGB": -1}), "ramGB"},
		{"vramGB 超上限", base(map[string]any{"vramGB": 200}), "vramGB"},
		{"ramGB 超上限", base(map[string]any{"ramGB": 129}), "ramGB"},
	}
	for _, c := range cases {
		code, body := post(t, s, "/api/tasks", c.body)
		if code != 400 {
			t.Fatalf("%s：应 400，实际 %d %v", c.name, code, body)
		}
		if body["error"] != "invalid_param" {
			t.Fatalf("%s：error 应 invalid_param，实际 %v", c.name, body["error"])
		}
		detail, _ := body["detail"].(string)
		if !strings.Contains(detail, c.want) {
			t.Fatalf("%s：detail 应含 %q，实际 %q", c.name, c.want, detail)
		}
	}

	// 校验失败不能留下半条任务。
	_, st := getDesktop(t, s, "/api/state")
	if tasks, _ := st["tasks"].([]any); len(tasks) != 0 {
		t.Fatalf("非法参数不该建任务，实际 %d 条：%v", len(tasks), tasks)
	}
}

// TestCreateTaskAcceptsZeroAndBoundaryGB：0 合法（显式「不需要」），上限 128 合法；
// 缺省（不传）仍是 nil 指针，响应里不出现字段。
func TestCreateTaskAcceptsZeroAndBoundaryGB(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())

	code, body := post(t, s, "/api/tasks", map[string]any{
		"title": "T77 显式 0", "resources": map[string]int{"cpu": 1},
		"vramGB": 0, "ramGB": 128,
	})
	if code != 200 {
		t.Fatalf("0 / 上限值应合法，实际 %d %v", code, body)
	}
	task := body["task"].(map[string]any)
	if task["vramGB"] != float64(0) || task["ramGB"] != float64(128) {
		t.Fatalf("显式 0 / 128 应原样落库，实际 vramGB=%v ramGB=%v", task["vramGB"], task["ramGB"])
	}

	// 不传：指针为 nil，响应里不应出现这两个字段（omitempty）。
	code, body = post(t, s, "/api/tasks", map[string]any{
		"title": "T77 缺省", "resources": map[string]int{"cpu": 1},
	})
	if code != 200 {
		t.Fatalf("缺省预算应合法，实际 %d %v", code, body)
	}
	task = body["task"].(map[string]any)
	for _, k := range []string{"vramGB", "ramGB"} {
		if _, has := task[k]; has {
			t.Fatalf("缺省时响应不该出现 %s：%v", k, task)
		}
	}
}
