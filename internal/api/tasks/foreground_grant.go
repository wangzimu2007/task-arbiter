package tasks

import (
	"net/http"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// handleTaskForegroundGrant 是「用户手势授权前台接管」的桌面入口：
// 只允许带 foreground 的 pending 任务；由桌面身份调用后，把任务转为
// manual/approved，调用方再用 foregroundIntent=takeover + targetPid 正常 acquire。
//
// 这不是模型自批：RequireDesktopIdentity 要求完整桌面身份链；非桌面调用一律 403。
func (s *Server) handleTaskForegroundGrant(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, errBody("method_not_allowed", "只支持 POST"))
		return
	}
	if !s.RequireDesktopIdentity(w, r) {
		return
	}
	id := r.PathValue("id")
	if id == "" {
		writeJSON(w, http.StatusBadRequest, errBody("invalid_param", "缺少任务 id"))
		return
	}
	s.WithState(w, func(st *core.State) (int, map[string]any) {
		t := FindTask(st, id)
		if t == nil {
			return http.StatusNotFound, errBody("not_found", "任务不存在")
		}
		// R3-V5 C24 / C1 C11：除普通 pending 外，允许 V2 遗留的「approved+失效标记+
		// ApprovedAt 为空」旧组合直接前台授权（待批列表把它当 pending 展示）；这只是桌面
		// 特别授权入口的旧组合兼容，不把列表可见等同于已获接管权，也不允许普通客户端。
		legacyInvalidated := t.Status == core.TaskApproved && t.ApprovedAt == nil && t.ApprovalInvalidatedAt != nil
		if t.Status != core.TaskPending && !legacyInvalidated {
			return http.StatusConflict, map[string]any{"error": "bad_state", "detail": "只有待批准（或旧版失效待批）任务可授权前台接管"}
		}
		if !requiresForeground(t) {
			return http.StatusBadRequest, map[string]any{"error": "invalid_param", "detail": "任务未声明 foreground 资源"}
		}
		now := s.CurTime()
		approved := core.TimeOf(now)
		t.Manual = true
		t.Status = core.TaskApproved
		t.Reason = "桌面授权前台接管"
		t.ApprovedAt = &approved
		// 成功授权重建批准：清掉旧的失效标记（R3-V4 / C1 C11），避免后续被误判为“可重批”。
		t.ApprovalInvalidatedAt = nil
		t.ApprovalScope = scheduleRevision(st)
		_ = s.Store.AppendEvent("task_foreground_grant", "desktop", `{"taskId":"`+t.ID+`"}`, now.Format("2006-01-02T15:04:05"))
		return http.StatusOK, map[string]any{"ok": true, "task": t}
	})
}
