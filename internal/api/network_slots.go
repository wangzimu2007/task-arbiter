package api

import (
	"net/http"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/apibase"
	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// handleNetworkSlots 返回 network 权重/速率租约明细（只读）。
// 这是 CARD-A 的可诊断性补口：调度侧不用只看到「可用 0/1」，能看到谁占、占多少、何时释放。
func (s *Server) handleNetworkSlots(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		apibase.WriteJSON(w, http.StatusMethodNotAllowed, apibase.ErrBody("method_not_allowed", "只支持 GET"))
		return
	}
	s.Lock()
	st, err := s.Store.Load()
	s.Unlock()
	if err != nil {
		apibase.WriteJSON(w, http.StatusInternalServerError, apibase.ErrBody("internal_error", err.Error()))
		return
	}
	capacity := 1.0
	if st != nil {
		if res, ok := st.Resources["network"]; ok && res.Capacity > 0 {
			capacity = float64(res.Capacity)
		}
	}
	vertices := make([]map[string]any, 0, 4)
	retryAfterSec := 0
	if st != nil {
		for _, l := range st.Leases {
			if l.Resources["network"] <= 0 {
				continue
			}
			eta := l.ExpiresAt.Std()
			secs := int(time.Until(eta).Seconds())
			if secs < 0 {
				secs = 0
			}
			if retryAfterSec == 0 || (secs > 0 && secs < retryAfterSec) {
				retryAfterSec = secs
			}
			vertices = append(vertices, map[string]any{
				"taskId": l.TaskID, "title": l.Title, "leaseId": l.ID,
				"class": core.NetworkClassOfLease(l), "weight": core.NetworkWeightOfLease(l),
				"networkKBps": core.NetworkKBpsOfLease(l), "expiresAt": eta.Format(time.RFC3339),
			})
		}
	}
	used := 0.0
	rateUsed := 0.0
	if st != nil {
		used = core.NetworkUsed(st.Leases)
		rateUsed = core.NetworkRateUsedKBps(st.Leases)
	}
	apibase.WriteJSON(w, http.StatusOK, map[string]any{
		"ok":           true,
		"slot":         "network",
		"capacity":     capacity,
		"used":         used,
		"free":         maxFloat(0, capacity-used),
		"rateUsedKBps": rateUsed,
		"rateBudgetKBps": func() float64 {
			if st == nil {
				return 0
			}
			return st.Settings.NetworkBudgetKBps
		}(),
		"retryAfterSec": retryAfterSec,
		"holders":       vertices,
	})
}

func maxFloat(a, b float64) float64 {
	if a > b {
		return a
	}
	return b
}
