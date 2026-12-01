package debts

import (
	"net/http"

	"github.com/wangzimu2007/task-arbiter/internal/apibase"
	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// ---------- 空闲槽位 ----------

func (s *Server) handleFreeSlots(w http.ResponseWriter, r *http.Request) {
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
	usage := core.Usage(st.Leases)
	slots := map[string]any{}
	for name, res := range st.Resources {
		slots[name] = map[string]any{
			"capacity": res.Capacity,
			"used":     usage[name],
			"free":     max0(res.Capacity - usage[name]),
		}
	}
	// v1 这个接口返回 {mode, awayWindows}；slots 是 v2 附加字段
	now := s.CurTime()
	away := apibase.AwayWindows(st, now)
	writeJSON(w, http.StatusOK, map[string]any{
		"mode":        string(st.Timetable.ModeAt(now)),
		"awayWindows": away,
		"slots":       slots,
	})
}

func max0(n int) int {
	if n < 0 {
		return 0
	}
	return n
}
