package tasks

import (
	"errors"
	"net/http"
	"strconv"

	"github.com/wangzimu2007/task-arbiter/internal/apibase"
	"github.com/wangzimu2007/task-arbiter/internal/core"
	"github.com/wangzimu2007/task-arbiter/internal/store"
)

// ApproveTask 批准一个 pending 任务。
//
// 从 internal/api/mutations.go 原样搬来：HTTP 处理器（二跳）与 Wails 桌面壳共用这份实现，
// 避免两套逻辑漂移。actor 固定 "desktop"：这个函数只剩桌面壳在用。
func ApproveTask(base *apibase.Server, id string) (map[string]any, int) {
	return ApproveTaskAs(base, id, "desktop")
}

// ApproveTaskAs 与 ApproveTask 相同，额外指定审计事件的 actor。
//
// HTTP 处理器用 ActorOfRequest(r) 区分桌面端/本机 API；桌面壳仍走 ApproveTask
// （actor=desktop）。审计事件在保存成功之后写，不影响响应体与状态码（v1 契约不变）。
// requestID（可选，T70）来自发起请求，写进审计 detail 便于与结构化日志关联。
func ApproveTaskAs(base *apibase.Server, id, actor string, requestID ...string) (map[string]any, int) {
	return ApproveTaskAsTTL(base, id, 0, actor, requestID...)
}

// ApproveTaskAsTTL 是带有效期的批准：ttlMin=0 表示旧语义 60 分钟。
func ApproveTaskAsTTL(base *apibase.Server, id string, ttlMin int, actor string, requestID ...string) (map[string]any, int) {
	return ApproveTaskAsTTLWithReason(base, id, ttlMin, actor, "", requestID...)
}

// ApproveTaskAsTTLWithReason 额外把「用户授权原话」写进 task_approved 审计。
func ApproveTaskAsTTLWithReason(base *apibase.Server, id string, ttlMin int, actor, reason string, requestID ...string) (map[string]any, int) {
	if ttlMin <= 0 {
		ttlMin = 60
	}
	var body map[string]any
	code := http.StatusOK
	var approved *core.Task
	var priorStatus core.TaskStatus
	var reapproval bool
	var invalidatedAt *core.Time
	err := base.Store.Update(func(st *core.State) error {
		t := FindTask(st, id)
		if t == nil {
			code, body = http.StatusNotFound, errBody("task_not_found", "任务不存在")
			return apibase.ErrSkipSave
		}
		// 只有 pending 能批准；另保留对「旧版遗留的 approved+失效标记」重批兼容：
		// R3-V3 C11 起 acquire 失效会把任务转为 pending（桌面 pending 列表可见），普通
		// pending 直接可批；普通已批准任务（无失效标记）仍 409 bad_state，保持既有语义。
		// 仅“旧版遗留的 approved+失效标记+ApprovedAt 为空”可重批；若 grant/前台授权已重建
		// ApprovedAt（成功授权统一清失效标记），则按普通已批准任务拒绝（R3-V4 / C1 C11）。
		reapprovable := t.Status == core.TaskApproved && t.ApprovalInvalidatedAt != nil && t.ApprovedAt == nil
		if t.Status != core.TaskPending && !reapprovable {
			code, body = http.StatusConflict, errBody("bad_state", "只有 pending 能批准，当前 "+string(t.Status))
			return apibase.ErrSkipSave
		}
		priorStatus = t.Status
		reapproval = t.ApprovalInvalidatedAt != nil
		invalidatedAt = t.ApprovalInvalidatedAt
		now := base.CurTime()
		t.Status = core.TaskApproved
		at := core.TimeOf(now)
		t.ApprovedAt = &at
		t.ApprovalInvalidatedAt = nil
		t.ApprovalScope = scheduleRevision(st)
		t.ApprovalTTLMin = ttlMin
		t.Reason = "人工批准（" + strconv.Itoa(ttlMin) + " 分钟）"
		cp := *t
		approved = &cp
		body = map[string]any{"ok": true, "task": t}
		return nil
	})
	if err != nil && !errors.Is(err, apibase.ErrSkipSave) {
		if errors.Is(err, store.ErrWritesFrozen) {
			return errBody("write_frozen", "写已冻结（恢复双失败后停写保全副本），需人工恢复；请查看 /api/health 或服务日志/运维文档"), http.StatusServiceUnavailable
		}
		return errBody("internal_error", err.Error()), http.StatusInternalServerError
	}
	if code == http.StatusOK && approved != nil {
		detail := map[string]any{
			"id":    approved.ID,
			"title": approved.Title,
			"from":  string(priorStatus), // 真实前态：普通 pending / （兼容旧状态）approved+失效标记
			"to":    string(core.TaskApproved),
		}
		if reapproval {
			detail["reapproval"] = true
			if invalidatedAt != nil {
				detail["approvalInvalidatedAt"] = *invalidatedAt
			}
		}
		if reason != "" {
			detail["reason"] = reason
		}
		addRequestID(detail, requestID...)
		RecordEvent(base, KindTaskApproved, actor, detail)
	}
	return body, code
}
