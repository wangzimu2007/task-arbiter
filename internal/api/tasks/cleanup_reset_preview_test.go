package tasks

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// S1-B：刚重置、近期重新排队、尚未消费的重试（即使已到点）都要保护；七天边界按严格 <
// 处理（恰满 7 天不再命中），有可靠活动时间才放行；真正空闲对照可清。
func TestTaskCleanupResetRetryBoundary(t *testing.T) {
	now := time.Now()
	old := now.Add(-10 * 24 * time.Hour)
	resetRecent := core.TimeOf(now.Add(-1 * time.Hour))
	resetOld := core.TimeOf(now.Add(-7*24*time.Hour - time.Minute))
	resetExact := core.TimeOf(now.Add(-7 * 24 * time.Hour))
	requeued := core.TimeOf(now.Add(-2 * time.Hour))
	retryPast := core.TimeOf(now.Add(-5 * time.Minute))
	retryFuture := core.TimeOf(now.Add(5 * time.Minute))
	tasks := []core.Task{
		{ID: "t-reset", Status: core.TaskApproved, CreatedAt: core.TimeOf(old), ResetAt: &resetRecent},
		{ID: "t-reset-old", Status: core.TaskApproved, CreatedAt: core.TimeOf(old), ResetAt: &resetOld},
		{ID: "t-reset-exact", Status: core.TaskApproved, CreatedAt: core.TimeOf(old), ResetAt: &resetExact},
		{ID: "t-requeue", Status: core.TaskApproved, CreatedAt: core.TimeOf(old), RequeuedAt: &requeued},
		{ID: "t-retry-due", Status: core.TaskApproved, CreatedAt: core.TimeOf(old),
			MaxAttempts: 3, Attempts: 1, NextRetryAt: &retryPast},
		{ID: "t-retry-pending", Status: core.TaskApproved, CreatedAt: core.TimeOf(old),
			MaxAttempts: 3, Attempts: 1, NextRetryAt: &retryFuture},
		{ID: "t-idle", Status: core.TaskApproved, CreatedAt: core.TimeOf(old)},
		// failed 且重试耗尽：重试计数不清零也不该被 retry_unconsumed 保护（终态可清）。
		{ID: "t-failed-exhausted", Status: core.TaskFailed, CreatedAt: core.TimeOf(old),
			MaxAttempts: 3, Attempts: 3},
	}
	s, db := cleanupFixture(t, now, tasks, nil)
	rec := postCleanup(s, `{"status":"approved","olderThanMin":10080,"dryRun":true}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("dry-run code=%d body=%s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, `"matched":["t-reset-old","t-reset-exact","t-idle"]`) {
		t.Fatalf("应只匹配 t-reset-old/t-reset-exact/t-idle：%s", body)
	}
	for _, want := range []string{
		`"id":"t-reset","reason":"recently_reset"`,
		`"id":"t-requeue","reason":"recently_requeued"`,
		`"id":"t-retry-due","reason":"retry_unconsumed"`,
		`"id":"t-retry-pending","reason":"retry_pending"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("skipped 应含 %s：%s", want, body)
		}
	}
	if strings.Contains(body, `"t-failed-exhausted"`) {
		t.Errorf("status=approved 过滤不应涉及 failed：%s", body)
	}
	// 执行后 4 个受保护任务都还在；3 个候选被删。
	rec2 := postCleanup(s, `{"status":"approved","olderThanMin":10080,"dryRun":false}`)
	if !strings.Contains(rec2.Body.String(), `"deleted":["t-idle","t-reset-exact","t-reset-old"]`) {
		t.Fatalf("应只删 3 个空闲候选：%s", rec2.Body.String())
	}
	st, _ := db.Load()
	remain := map[string]bool{}
	for _, task := range st.Tasks {
		remain[task.ID] = true
	}
	for _, id := range []string{"t-reset", "t-requeue", "t-retry-due", "t-retry-pending", "t-failed-exhausted"} {
		if !remain[id] {
			t.Errorf("%s 不应被删除", id)
		}
	}
}

// S1-A + 空数组形状：
//   - 预览后 A 从 approved 变为 preempted（等待重排、无租约/无人工标记/尚无恢复时间）：
//     执行请求同时带 status=approved、olderThanMin=10080 与固定 ids 时必须跳过 A，不得删除/记审计；
//   - 预览后 B 才获得清理资格：B 不在固定 ids 中，不得被纳入；
//   - 空结果 matched/skipped/deleted 序列化为 []（不是 null）。
func TestTaskCleanupEmptyArraysAndPreviewChanges(t *testing.T) {
	now := time.Now()
	old := now.Add(-10 * 24 * time.Hour)
	tasks := []core.Task{
		{ID: "t-a", Status: core.TaskApproved, CreatedAt: core.TimeOf(old)},
		{ID: "t-b", Status: core.TaskApproved, CreatedAt: core.TimeOf(now.Add(-time.Hour))},
	}
	s, db := cleanupFixture(t, now, tasks, nil)

	// 空结果：matched/skipped/deleted 都是 []。
	empty := postCleanup(s, `{"status":"failed","dryRun":true}`)
	if empty.Code != http.StatusOK {
		t.Fatalf("empty dry-run code=%d", empty.Code)
	}
	for _, want := range []string{`"matched":[]`, `"deleted":[]`, `"skipped":[]`} {
		if !strings.Contains(empty.Body.String(), want) {
			t.Errorf("空结果应序列化为 %s：%s", want, empty.Body.String())
		}
	}
	if strings.Contains(empty.Body.String(), "null") {
		t.Errorf("空结果不应出现 null：%s", empty.Body.String())
	}

	// 预览：只匹配 A（B 太新）。
	prev := postCleanup(s, `{"status":"approved","olderThanMin":10080,"dryRun":true}`)
	if !strings.Contains(prev.Body.String(), `"matched":["t-a"]`) {
		t.Fatalf("预览应只匹配 t-a：%s", prev.Body.String())
	}
	// 预览后：A 进入 preempted（无租约/无人工标记/尚无恢复时间）；B 变老、获得清理资格。
	if err := db.Update(func(st *core.State) error {
		for i := range st.Tasks {
			switch st.Tasks[i].ID {
			case "t-a":
				st.Tasks[i].Status = core.TaskPreempted
				st.Tasks[i].LeaseID = ""
			case "t-b":
				st.Tasks[i].CreatedAt = core.TimeOf(old)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	// 执行：带原筛选 + 固定 A 的 ID。
	rec := postCleanup(s, `{"status":"approved","olderThanMin":10080,"ids":["t-a"],"dryRun":false}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("执行 code=%d body=%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"deleted":[]`) {
		t.Fatalf("A 已 preempted，不应删除：%s", rec.Body.String())
	}
	if ev := cleanupEvents(t, db); len(ev) != 0 {
		t.Fatalf("未删除不应写 task_cleanup 审计：%+v", ev)
	}
	st, _ := db.Load()
	for _, task := range st.Tasks {
		if task.ID == "t-a" && task.Status != core.TaskPreempted {
			t.Errorf("t-a 应保留为 preempted：%+v", task)
		}
		if task.ID == "t-b" && task.Status != core.TaskApproved {
			t.Errorf("t-b 不在 ids 中应保留：%+v", task)
		}
	}
	// 再执行：B 的 ID 仍不在固定清单中，但若显式带 B 则状态/年龄已复核通过 → 可清 B；
	// A 仍未删（不在 ids）。
	rec2 := postCleanup(s, `{"status":"approved","olderThanMin":10080,"ids":["t-b"],"dryRun":false}`)
	if !strings.Contains(rec2.Body.String(), `"deleted":["t-b"]`) {
		t.Fatalf("B 显式 ids 且复核通过应可删：%s", rec2.Body.String())
	}
}
