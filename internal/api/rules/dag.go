package rules

import (
	"net/http"

	"github.com/wangzimu2007/task-arbiter/internal/core"
	"github.com/wangzimu2007/task-arbiter/internal/taskqueue"
)

// dagResponse 是 GET /api/dag 的响应：在纯状态快照上加评估时刻与上限来源。
type dagResponse struct {
	Now core.Time `json:"now"`
	// ConcurrencyLimited 表示全局并发上限是否启用（maxConcurrent > 0）。
	ConcurrencyLimited bool `json:"concurrencyLimited"`
	taskqueue.Status
}

// handleDAG 返回任务队列 DAG 的状态快照。
//
// 内容：节点（状态/依赖/等待项/重试信息）、依赖边、稳定拓扑序、当前运行数、
// 全局并发上限、脏数据环检测。只读端点，不推进任何状态。
func (s *Server) handleDAG(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, errBody("method_not_allowed", "只支持 GET"))
		return
	}
	s.Lock()
	defer s.Unlock()
	st, err := s.Store.Load()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, errBody("state_corrupted", err.Error()))
		return
	}
	snap := taskqueue.Snapshot(st)
	writeJSON(w, http.StatusOK, dagResponse{
		Now:                core.TimeOf(s.CurTime()),
		ConcurrencyLimited: st.Settings.MaxConcurrentTasks > 0,
		Status:             snap,
	})
}
