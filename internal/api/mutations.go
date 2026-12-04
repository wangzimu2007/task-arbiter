package api

import (
	"errors"
	"net/http"

	"github.com/wangzimu2007/task-arbiter/internal/api/tasks"
	"github.com/wangzimu2007/task-arbiter/internal/apibase"
	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// 下面这些方法是「业务动作」的唯一实现：HTTP 处理器与 Wails 桌面壳都调它们，
// 避免两套逻辑漂移。

// ApproveTask 批准一个 pending 任务。
//
// 实现已随任务域迁到 internal/api/tasks/approve.go（HTTP 处理器与桌面壳共用同一份），
// 这里保留原来的 typed 方法名与返回值，桌面壳无需改动。
func (s *Server) ApproveTask(id string) (map[string]any, int) {
	return tasks.ApproveTask(&s.Server, id)
}

// ApproveTaskWithTTL 是桌面 UI 的可调时长批准（5..240 分钟）；ttl=0 用默认 60。
func (s *Server) ApproveTaskWithTTL(id string, ttlMin int) (map[string]any, int) {
	return tasks.ApproveTaskAsTTL(&s.Server, id, ttlMin, "desktop")
}

// DeleteTask 删除任务，并清掉它的租约（v1 语义：不留孤儿）。
//
// 桌面壳的 typed 方法：actor 固定 "desktop"（只有用户自己的界面会走这里）。
// HTTP 端点 POST /api/tasks/delete 有自己的一份实现（v1 历史原因），但两处都写
// 同一种 task_deleted 审计事件（形状由 tasks.RecordTaskDeleted 统一）。
func (s *Server) DeleteTask(id string) (map[string]any, int) {
	var body map[string]any
	code := http.StatusOK
	var deleted *core.Task
	err := s.Store.Update(func(st *core.State) error {
		idx := -1
		for i := range st.Tasks {
			if st.Tasks[i].ID == id {
				idx = i
				break
			}
		}
		if idx < 0 {
			code, body = http.StatusNotFound, apibase.ErrBody("task_not_found", "任务不存在")
			return apibase.ErrSkipSave
		}
		// 删除前留一份副本：审计事件要记标题/原状态。
		cp := st.Tasks[idx]
		deleted = &cp
		st.Tasks = append(st.Tasks[:idx], st.Tasks[idx+1:]...)
		kept := st.Leases[:0]
		for _, l := range st.Leases {
			if l.TaskID != id {
				kept = append(kept, l)
			}
		}
		st.Leases = kept
		body = map[string]any{"ok": true, "deleted": id}
		return nil
	})
	if err != nil && !errors.Is(err, apibase.ErrSkipSave) {
		return apibase.ErrBody("internal_error", err.Error()), http.StatusInternalServerError
	}
	if code == http.StatusOK && deleted != nil {
		tasks.RecordTaskDeleted(&s.Server, "desktop", deleted)
	}
	return body, code
}

// ReleaseTask 释放任务的租约（把这台机器让出来）。
func (s *Server) ReleaseTask(id string) (map[string]any, int) {
	var body map[string]any
	code := http.StatusOK
	err := s.Store.Update(func(st *core.State) error {
		idx := -1
		for i := range st.Leases {
			if st.Leases[i].TaskID == id {
				idx = i
				break
			}
		}
		if idx < 0 {
			code, body = http.StatusOK, map[string]any{"ok": true, "released": nil}
			return apibase.ErrSkipSave
		}
		st.Leases = append(st.Leases[:idx], st.Leases[idx+1:]...)
		if t := tasks.FindTask(st, id); t != nil {
			t.Status = core.TaskDone
			t.LeaseID = ""
		}
		body = map[string]any{"ok": true, "released": id}
		return nil
	})
	if err != nil && !errors.Is(err, apibase.ErrSkipSave) {
		return apibase.ErrBody("internal_error", err.Error()), http.StatusInternalServerError
	}
	return body, code
}
