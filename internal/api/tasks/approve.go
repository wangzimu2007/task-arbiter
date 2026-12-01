package tasks

import (
	"errors"
	"net/http"

	"github.com/wangzimu2007/task-arbiter/internal/apibase"
	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// ApproveTask 批准一个 pending 任务。
//
// 从 internal/api/mutations.go 原样搬来：HTTP 处理器（二跳）与 Wails 桌面壳共用这份实现，
// 避免两套逻辑漂移。api.Server.ApproveTask 保留原名、只做一行转发（桌面壳的 typed
// 方法名与返回值不变）。
func ApproveTask(base *apibase.Server, id string) (map[string]any, int) {
	var body map[string]any
	code := http.StatusOK
	err := base.Store.Update(func(st *core.State) error {
		t := FindTask(st, id)
		if t == nil {
			code, body = http.StatusNotFound, errBody("task_not_found", "任务不存在")
			return apibase.ErrSkipSave
		}
		if t.Status != core.TaskPending {
			code, body = http.StatusConflict, errBody("bad_state", "只有 pending 能批准，当前 "+string(t.Status))
			return apibase.ErrSkipSave
		}
		now := base.CurTime()
		t.Status = core.TaskApproved
		at := core.TimeOf(now)
		t.ApprovedAt = &at
		t.Reason = "人工批准"
		body = map[string]any{"ok": true, "task": t}
		return nil
	})
	if err != nil && !errors.Is(err, apibase.ErrSkipSave) {
		return errBody("internal_error", err.Error()), http.StatusInternalServerError
	}
	return body, code
}
