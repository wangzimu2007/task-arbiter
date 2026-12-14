package tasks

import (
	"net/http"
	"sort"
	"strings"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// cleanupStatuses 是模型/自动化可清理的「未运行/已停」状态。
// running 必须有 active lease，done 是历史，二者都不在允许范围。
var cleanupStatuses = map[core.TaskStatus]bool{
	core.TaskApproved:  true,
	core.TaskFailed:    true,
	core.TaskExpired:   true,
	core.TaskPreempted: true,
}

type cleanupRequest struct {
	IDs          []string `json:"ids"`
	Status       string   `json:"status"`
	OlderThanMin int      `json:"olderThanMin"`
	// DryRun 用指针区分「未传=默认预览」与「显式 false=确认删除」。
	DryRun *bool `json:"dryRun"`
	Limit  int   `json:"limit"`
}

type cleanupSkip struct {
	ID     string `json:"id"`
	Reason string `json:"reason"`
}

// handleTaskCleanup 处理 POST /api/tasks/cleanup。
//
// 面向模型/自动化：清理无 active lease 的 approved/failed/expired/preempted 任务。
// 默认 dry-run 必须显式传 dryRun=false 才删除；最多 200 条；写 task_cleanup 审计。
func (s *Server) handleTaskCleanup(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, errBody("method_not_allowed", "只支持 POST"))
		return
	}
	var req cleanupRequest
	if !s.Decode(w, r, &req) {
		return
	}
	dryRun := true
	if req.DryRun != nil {
		dryRun = *req.DryRun
	}
	if req.Limit <= 0 {
		req.Limit = 50
	}
	if req.Limit > 200 {
		req.Limit = 200
	}
	if len(req.IDs) > 200 {
		writeJSON(w, http.StatusBadRequest, errBody("invalid_param", "ids 最多 200 条"))
		return
	}
	status := core.TaskStatus(strings.TrimSpace(req.Status))
	if status != "" && !cleanupStatuses[status] {
		writeJSON(w, http.StatusBadRequest, errBody("invalid_param", "cleanable status: approved/failed/expired/preempted"))
		return
	}
	now := s.CurTime()
	var (
		deleted []string
		skipped []cleanupSkip
		matched []string
	)
	s.WithState(w, func(st *core.State) (int, map[string]any) {
		activeLease := map[string]bool{}
		for _, l := range st.Leases {
			if l.TaskID != "" {
				activeLease[l.TaskID] = true
			}
		}
		want := map[string]bool{}
		for _, id := range req.IDs {
			if id = strings.TrimSpace(id); id != "" {
				want[id] = true
			}
		}
		kept := make([]core.Task, 0, len(st.Tasks))
		for _, t := range st.Tasks {
			if len(want) > 0 && !want[t.ID] {
				kept = append(kept, t)
				continue
			}
			if status != "" && t.Status != status {
				kept = append(kept, t)
				continue
			}
			if !cleanupStatuses[t.Status] {
				kept = append(kept, t)
				if len(want) > 0 {
					skipped = append(skipped, cleanupSkip{ID: t.ID, Reason: "status_" + string(t.Status)})
				}
				continue
			}
			if activeLease[t.ID] || strings.TrimSpace(t.LeaseID) != "" {
				kept = append(kept, t)
				skipped = append(skipped, cleanupSkip{ID: t.ID, Reason: "active_lease"})
				continue
			}
			if req.OlderThanMin > 0 && now.Sub(t.CreatedAt.Std()).Minutes() < float64(req.OlderThanMin) {
				kept = append(kept, t)
				continue
			}
			if len(matched) >= req.Limit {
				kept = append(kept, t)
				continue
			}
			matched = append(matched, t.ID)
			if dryRun {
				kept = append(kept, t)
				continue
			}
			deleted = append(deleted, t.ID)
		}
		st.Tasks = kept
		if dryRun || len(deleted) == 0 {
			return http.StatusOK, map[string]any{
				"ok": true, "dryRun": dryRun, "matched": matched,
				"deleted": []string{}, "skipped": skipped,
			}
		}
		sort.Strings(deleted)
		RecordEvent(s.Server, "task_cleanup", ActorOfRequest(r), map[string]any{
			"status": string(status), "dryRun": false, "count": len(deleted),
			"ids": deleted,
		})
		return http.StatusOK, map[string]any{
			"ok": true, "dryRun": false, "matched": matched,
			"deleted": deleted, "skipped": skipped,
		}
	})
	if !dryRun {
		for _, id := range deleted {
			s.RevokeExecutionTokensForTask(id)
		}
	}
}
