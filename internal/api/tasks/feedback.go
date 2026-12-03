package tasks

// C（2026-12-03）：自动化任务发起方的反馈接口。
//
// GET /api/tasks/{id}/notify-feedback?limit=N
//
// 背景：任务失败的通知会走外部渠道（手机），但自动化发起方（wrapper/MCP/脚本）需要一个
// 可查询的“这次任务到底失败没有、通知发得怎么样”的事实面。本接口只读：
//   - 返回任务状态/failureReason/reportedFailure/lastResult（含普通 release=failed 的附加事实）；
//   - 返回按 taskId 过滤的持久化通知记录（标题/状态/渠道/错误码/时间，不含正文/密钥）；
//   - 仅本机（loopback）；不要求桌面 capability；GET 在只读档放行；
//   - 未知任务 404；limit 1..100；不写审计（只读查询，访问日志已有）。

import (
	"net/http"
	"strconv"
	"strings"

	"github.com/wangzimu2007/task-arbiter/internal/apibase"
	"github.com/wangzimu2007/task-arbiter/internal/core"
)

const feedbackDefaultLimit = 50

// handleTaskNotifyFeedback 处理 GET /api/tasks/{id}/notify-feedback。
func (s *Server) handleTaskNotifyFeedback(w http.ResponseWriter, r *http.Request) {
	if !s.RequireLoopback(w, r) {
		return
	}
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, errBody("method_not_allowed", "只支持 GET"))
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" || len(id) > 128 {
		writeJSON(w, http.StatusBadRequest, errBody("invalid_param", "任务 id 不能为空且最长 128"))
		return
	}
	limit := feedbackDefaultLimit
	if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > 100 {
			writeJSON(w, http.StatusBadRequest, errBody("invalid_param", "limit 必须是 1..100 的整数"))
			return
		}
		limit = n
	}
	st, err := s.Store.Load()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, errBody("internal_error", "读取任务状态失败"))
		return
	}
	task := FindTask(st, id)
	if task == nil {
		writeJSON(w, http.StatusNotFound, errBody("task_not_found", "任务不存在"))
		return
	}

	// 从持久化通知记录里按 taskId 过滤；Recent 返回新→旧，保留该顺序。
	all := s.NotifyRecords(1000)
	matched := make([]any, 0, limit)
	statuses := map[string]int{}
	lastAt := ""
	total := 0
	for _, rec := range all {
		if rec.TaskID != id {
			continue
		}
		total++
		statuses[rec.Status]++
		if lastAt == "" {
			lastAt = rec.At
		}
		if len(matched) < limit {
			matched = append(matched, rec)
		}
	}

	taskView := map[string]any{
		"id":              task.ID,
		"title":           task.Title,
		"kind":            task.Kind,
		"status":          string(task.Status),
		"failureReason":   task.FailureReason,
		"reportedFailure": task.ReportedFailure,
		"lastResult":      task.LastResult,
		"leaseId":         task.LeaseID,
		"origin":          task.Origin,
	}
	if strings.HasPrefix(strings.TrimSpace(task.Origin), "rule:") {
		taskView["ruleId"] = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(task.Origin), "rule:"))
	}
	apibase.WriteJSON(w, http.StatusOK, map[string]any{
		"ok":            true,
		"task":          taskView,
		"notifications": matched,
		"summary": map[string]any{
			"count":    total,
			"returned": len(matched),
			"statuses": statuses,
			"lastAt":   lastAt,
		},
		"note": "通知记录来自持久化 notifylog；正文默认只存标题/hash，不返回正文与密钥。",
	})
}

var _ = core.TaskRunning // 保持 core 导入（任务状态常量在文件注释/契约里使用）
