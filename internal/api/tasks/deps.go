package tasks

import (
	"net/http"
	"strings"

	"github.com/wangzimu2007/task-arbiter/internal/apibase"
	"github.com/wangzimu2007/task-arbiter/internal/core"
	"github.com/wangzimu2007/task-arbiter/internal/priority"
	"github.com/wangzimu2007/task-arbiter/internal/taskqueue"
)

// 任务依赖关系的修改入口（T24 任务队列 DAG）：POST /api/tasks/deps。
//
// 为什么单独开一个端点而不是改 POST /api/tasks：建任务时新 id 还没被别人依赖，
// 不可能成环；只有「给已有任务改前驱」才会造出环，所以防环校验必须落在这里。
// 只允许改还没开始跑的任务（pending/approved）；running/done/failed 的依赖冻结
// （改了也无法影响已经/即将发生的执行，只会让 DAG 快照自相矛盾）。
func (s *Server) handleTaskDeps(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ID        string   `json:"id"`
		DependsOn []string `json:"dependsOn"`
	}
	if !s.Decode(w, r, &req) {
		return
	}
	id := strings.TrimSpace(req.ID)
	if id == "" {
		writeJSON(w, http.StatusBadRequest, errBody("invalid_param", "id 必填"))
		return
	}
	var deps []string
	for _, dep := range req.DependsOn {
		deps = append(deps, strings.TrimSpace(dep))
	}

	s.WithState(w, func(st *core.State) (int, map[string]any) {
		t := FindTask(st, id)
		if t == nil {
			return http.StatusNotFound, errBody("task_not_found", "任务不存在")
		}
		if t.Status != core.TaskPending && t.Status != core.TaskApproved {
			return http.StatusConflict, errBody("bad_state",
				"只有 pending/approved 的任务可以改依赖，当前状态 "+string(t.Status))
		}
		// 防环：未知依赖 / 自依赖 / 重复 / 环 → 400。校验用「应用本次依赖后的图」，
		// 因此既覆盖新建的边，也能发现历史脏数据里已经有环的情况。
		if err := taskqueue.ValidateDeps(st.Tasks, id, deps); err != nil {
			return http.StatusBadRequest, errBody("invalid_param", err.Error())
		}
		t.DependsOn = deps
		if err := s.Store.Save(st); err != nil {
			return http.StatusInternalServerError, errBody("internal_error", err.Error())
		}
		RecordEvent(s.Server, KindTaskDepsUpdated, ActorOfRequest(r), WithRequestID(r, map[string]any{
			"id": t.ID, "title": t.Title, "dependsOn": deps,
		}))
		cp := *t
		return http.StatusOK, map[string]any{
			"ok":   true,
			"task": priority.Enrich(cp, apibase.PriorityContext(st, s.CurTime())),
		}
	})
}
