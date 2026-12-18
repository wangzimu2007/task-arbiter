package api

import (
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/apibase"
	"github.com/wangzimu2007/task-arbiter/internal/core"
	"github.com/wangzimu2007/task-arbiter/internal/store"
)

// ServeLeaseKeep POST /api/leases/keep {taskId,until}，桌面身份专用。
// 只允许 P-1/model 任务；until 最长 7 天。到期只停止续命，不杀进程。
func (s *Server) ServeLeaseKeep(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		apibase.WriteJSON(w, http.StatusMethodNotAllowed, apibase.ErrBody("method_not_allowed", "只支持 POST"))
		return
	}
	if !s.RequireDesktopIdentity(w, r) {
		return
	}
	var req struct {
		TaskID string `json:"taskId"`
		Until  string `json:"until"`
	}
	if !s.Decode(w, r, &req) {
		return
	}
	taskID := strings.TrimSpace(req.TaskID)
	if taskID == "" {
		apibase.WriteJSON(w, http.StatusBadRequest, apibase.ErrBody("invalid_param", "taskId 必填"))
		return
	}
	now := s.CurTime()
	var until time.Time
	if strings.TrimSpace(req.Until) != "" {
		t, err := time.Parse(time.RFC3339, strings.TrimSpace(req.Until))
		if err != nil {
			apibase.WriteJSON(w, http.StatusBadRequest, apibase.ErrBody("invalid_param", "until 必须是 RFC3339"))
			return
		}
		if !t.After(now) || t.After(now.Add(7*24*time.Hour)) {
			apibase.WriteJSON(w, http.StatusBadRequest, apibase.ErrBody("invalid_param", "保留时间必须在未来 7 天内"))
			return
		}
		until = t
	}
	var out core.Task
	if err := s.Store.Update(func(st *core.State) error {
		var task *core.Task
		for i := range st.Tasks {
			if st.Tasks[i].ID == taskID {
				task = &st.Tasks[i]
				break
			}
		}
		if task == nil {
			return errTaskNotFound
		}
		if task.Priority != "P-1" && task.Kind != "model" {
			return errKeepNotAllowed
		}
		if until.IsZero() {
			task.KeepUntil = nil
		} else {
			task.KeepUntil = core.TimePtr(until)
			for i := range st.Leases {
				if st.Leases[i].TaskID == taskID && st.Leases[i].ExpiresAt.Std().Before(until) {
					st.Leases[i].ExpiresAt = core.TimeOf(until)
				}
			}
		}
		out = *task
		return nil
	}); err != nil {
		switch {
		case errors.Is(err, errTaskNotFound):
			apibase.WriteJSON(w, http.StatusNotFound, apibase.ErrBody("task_not_found", "任务不存在"))
		case errors.Is(err, errKeepNotAllowed):
			apibase.WriteJSON(w, http.StatusConflict, apibase.ErrBody("keep_not_allowed", "只有 P-1/model 任务可保留"))
		case errors.Is(err, store.ErrWritesFrozen):
			body := apibase.ErrBody("write_frozen", "写已冻结（恢复流程/双失败后停写保全副本），需人工恢复；请查看 /api/health 或 docs/R3-V5-RECOVERY.md")
			body["writesFrozen"] = true
			body["restartProtected"] = s.Store.RestartProtected()
			apibase.WriteJSON(w, http.StatusServiceUnavailable, body)
		default:
			apibase.WriteJSON(w, http.StatusInternalServerError, apibase.ErrBody("internal_error", err.Error()))
		}
		return
	}
	apibase.WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "task": out})
}

var (
	errTaskNotFound   = &simpleErr{"task_not_found"}
	errKeepNotAllowed = &simpleErr{"keep_not_allowed"}
)

type simpleErr struct{ s string }

func (e *simpleErr) Error() string { return e.s }
