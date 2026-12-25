package api

import (
	"testing"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// runtime-batch 声明 GPU 时必须带 vramGB；否则 Admit 看到 0 会绕过显存余量。
func TestRuntimeBatchCreateRequiresVramGB(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())
	code, body := post(t, s, "/api/tasks", map[string]any{
		"title": "rb-missing-vram", "kind": "runtime-batch",
		"resources": map[string]int{"gpu": 1}, "durationMin": 10,
	})
	if code != 400 {
		t.Fatalf("runtime-batch 无 vramGB 应 400，实际 %d %v", code, body)
	}
	if body["error"] != "invalid_param" {
		t.Fatalf("应 invalid_param，实际 %v", body["error"])
	}
	// 带 vramGB 的同 kind 任务应正常创建（不误伤正常 C-core 提交）。
	code, body = post(t, s, "/api/tasks", map[string]any{
		"title": "rb-with-vram", "kind": "runtime-batch",
		"resources": map[string]int{"gpu": 1}, "vramGB": 14, "durationMin": 10,
	})
	if code != 200 {
		t.Fatalf("runtime-batch 带 vramGB 应 200，实际 %d %v", code, body)
	}
	// 非 runtime-batch 旧行为不变（普通 game 可不写 vramGB）。
	code, body = post(t, s, "/api/tasks", map[string]any{
		"title": "ordinary-game", "kind": "game",
		"resources": map[string]int{"gpu": 1}, "durationMin": 10,
	})
	if code != 200 {
		t.Fatalf("普通 game 不应被 runtime-batch 校验误伤：%d %v", code, body)
	}
}

// 旧 runtime-batch（已 approved 但无 vramGB）acquire 必须拒绝，不给遗留绕过口。
func TestRuntimeBatchLegacyAcquireRequiresVramGB(t *testing.T) {
	st := freeState()
	now := time.Now()
	at := core.TimeOf(now)
	st.Tasks = append(st.Tasks, core.Task{
		ID: "task-rb-legacy", Title: "legacy-rb", Kind: "runtime-batch",
		Resources: map[string]int{"gpu": 1}, DurationMin: 10,
		Status: core.TaskApproved, CreatedAt: core.TimeOf(now), ApprovedAt: &at,
	})
	s := newTestServer(t, st, goodProbe())
	code, body := postAgent(t, s, "/api/acquire", map[string]any{"id": "task-rb-legacy", "ttlMin": 5})
	if code != 409 || body["code"] != "vram_declaration_required" {
		t.Fatalf("旧 runtime-batch 无 vramGB 应 409 vram_declaration_required，实际 %d %v", code, body)
	}
}
