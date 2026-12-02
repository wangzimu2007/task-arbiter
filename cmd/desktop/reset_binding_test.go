//go:build windows

package main

// T63：桌面端 ResetTask 绑定（Wails → POST /api/tasks/{id}/reset）。
//
// 官方 HTTP 语义在 internal/api 有专项测试；这里只钉住「绑定转发到正确路径、
// 业务错误体原样回到前端、重复重置是 400 不是 500」。

import (
	"strings"
	"testing"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/core"
	"github.com/wangzimu2007/task-arbiter/internal/taskqueue"
)

// TestAppResetTask：pending → 标记 failed → App.ResetTask 成功 → 再重置 400；
// 不存在 404。桌面壳走 HandleJSON，断言返回的 JSON 字符串与状态语义。
func TestAppResetTask(t *testing.T) {
	app, srv := newTestApp(t)
	id := createPending(t, srv)

	// 直接落库改成 failed（含失败痕迹），模拟重试用尽。
	now := srv.CurTime()
	err := srv.Store.Update(func(st *core.State) error {
		task := taskqueue.FindTask(st.Tasks, id)
		if task == nil {
			t.Fatalf("找不到任务 %s", id)
		}
		next := core.TimeOf(now.Add(-time.Minute))
		task.Status = core.TaskFailed
		task.Attempts = 3
		task.MaxAttempts = 3
		task.NextRetryAt = &next
		task.FailureReason = "执行失败（已尝试 3 次，放弃）"
		task.Reason = task.FailureReason
		task.NeedsManual = true
		task.ManualReason = "依赖任务失败"
		return nil
	})
	if err != nil {
		t.Fatalf("标记 failed 失败：%v", err)
	}

	res, err := app.ResetTask(id)
	if err != nil {
		t.Fatalf("ResetTask 不应返回 error：%v", err)
	}
	if !strings.Contains(res, `"ok":true`) || !strings.Contains(res, `"fromStatus":"failed"`) {
		t.Fatalf("重置应返回 ok 且带 fromStatus：%s", res)
	}
	// 测试环境是保留时段（PolicyBusy）：重置后应回 pending 等批准，而不是直接 approved。
	if !strings.Contains(res, `"status":"pending"`) {
		t.Fatalf("保留时段重置后应 pending：%s", res)
	}

	// 再重置一次：已经不是 failed → 400 业务体（不是 500）。
	res, _ = app.ResetTask(id)
	if !strings.Contains(res, "invalid_param") || !strings.Contains(res, "只有 failed") {
		t.Fatalf("非 failed 重置应 400 invalid_param：%s", res)
	}
	// 不存在：404 业务体。
	res, _ = app.ResetTask("task-nope")
	if !strings.Contains(res, "task_not_found") {
		t.Fatalf("不存在应 task_not_found：%s", res)
	}
}
