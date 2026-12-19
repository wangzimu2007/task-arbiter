package debts

import (
	"net/http"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/apibase"
	"github.com/wangzimu2007/task-arbiter/internal/core"
)

func (s *Server) probe() core.ProbeResult {
	if s.Probes == nil {
		return core.ProbeResult{}
	}
	return s.Probes.Snapshot()
}

// handleDebtDue 给后台执行器轮询：现在能还的令牌。
//
// T82 兼容契约（审计 P0）：
//   - v1 元素字段 id / resource / snapshot / hint 必须保留 —— 后台执行器
//     `arbiter-executor.ps1` 读的正是 $d.id 与 $d.snapshot；v2 曾经只返回
//     {debt,freeRealGB,hint}，执行器两个字段都拿不到 → 显存自动恢复链断。
//   - v2 新字段 debt / freeRealGB 继续保留（不替换，只叠加）。
//   - 顶层补回 v1 也有的 ledger（v2 原来只有 ok/due；只增字段，不删不改）。
func (s *Server) handleDebtDue(w http.ResponseWriter, r *http.Request) {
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
	p := s.probe()
	due := make([]map[string]any, 0, len(st.Debts))
	for i := range st.Debts {
		d := &st.Debts[i]
		// v1 只把 open/repaying 的令牌列入可还列表。
		if d.State != core.DebtOpen && d.State != core.DebtRepaying {
			continue
		}
		ok, avail, why := apibase.CanRepay(st, d, p)
		if !ok {
			continue
		}
		due = append(due, map[string]any{
			// ---- v1 字段（执行器依赖 id/snapshot）----
			"id":       d.ID,
			"resource": apibase.DebtResourceView(d.Resource),
			"snapshot": apibase.DebtSnapshotView(d.Snapshot),
			"hint":     why,
			// ---- v2 字段（只增，不替换）----
			"debt":       d,
			"freeRealGB": apibase.FreeRealVal(d.Resource.Kind, avail, p),
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":     true,
		"due":    due,
		"ledger": s.Ledger(st, p),
	})
}

// handleDebtTake 把 arbiter 代持的令牌转给某个任务。
func (s *Server) handleDebtTake(w http.ResponseWriter, r *http.Request) {
	var req struct {
		TaskID   string `json:"taskId"`
		TaskName string `json:"taskName"`
	}
	if !s.Decode(w, r, &req) {
		return
	}
	if req.TaskID == "" {
		writeJSON(w, http.StatusBadRequest, errBody("invalid_param", "taskId 必填"))
		return
	}
	s.WithState(w, func(st *core.State) (int, map[string]any) {
		changed := []string{}
		for i := range st.Debts {
			if st.Debts[i].Holder != "arbiter" {
				continue
			}
			st.Debts[i].Holder = req.TaskID
			if req.TaskName != "" {
				st.Debts[i].HolderName = req.TaskName
			}
			st.Debts[i].Chain = append(st.Debts[i].Chain, core.DebtEvent{
				At: core.TimeOf(s.CurTime()), Who: req.TaskID, Action: "taken",
			})
			changed = append(changed, st.Debts[i].ID)
		}
		return http.StatusOK, map[string]any{"ok": true, "taken": changed}
	})
}

// handleDebtRepayStart 试还：成功则拿 5 分钟还原租约；幂等。
func (s *Server) handleDebtRepayStart(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ID string `json:"id"`
	}
	if !s.Decode(w, r, &req) {
		return
	}
	p := s.probe()
	s.WithState(w, func(st *core.State) (int, map[string]any) {
		var d *core.Debt
		for i := range st.Debts {
			if st.Debts[i].ID == req.ID {
				d = &st.Debts[i]
				break
			}
		}
		if d == nil {
			return http.StatusNotFound, errBody("debt not found", "没有这个令牌")
		}
		// 幂等：已在还且还原租约还有效 → 复用；复用前必须核对租约确实属于本债务（R3-V8 §2.1）。
		if d.State == core.DebtRepaying && d.RestoreLeaseID != "" {
			for i := range st.Leases {
				if st.Leases[i].ID == d.RestoreLeaseID {
					if !leaseOwnedByDebt(st, d, &st.Leases[i]) {
						return http.StatusConflict, map[string]any{
							"error":  "debt_lease_mismatch",
							"detail": "归还租约归属不一致（租约不属于本债务或指向普通任务租约），拒绝复用；请人工核查，未改动租约",
						}
					}
					return http.StatusOK, map[string]any{"ok": true, "lease": st.Leases[i], "reused": true}
				}
			}
		}
		if ok, avail, why := apibase.CanRepay(st, d, p); !ok {
			d.RepayRequested = true
			return http.StatusConflict, map[string]any{
				"error": "not_repayable", "detail": why,
				"freeRealGB":     apibase.FreeRealVal(d.Resource.Kind, avail, p),
				"repayRequested": true,
			}
		}
		capacity := map[string]int{}
		for k, v := range st.Resources {
			capacity[k] = v.Capacity
		}
		if ok, why := core.Allocate(st.Leases, map[string]int{"gpu": 1}, capacity); !ok {
			return http.StatusConflict, errBody("resource_busy", why)
		}
		now := s.CurTime()
		lease := core.Lease{
			ID:        "lease-" + core.NewID(8),
			TaskID:    d.ID,
			Title:     "还原 " + d.Resource.Label,
			Resources: map[string]int{"gpu": 1},
			StartedAt: core.TimeOf(now),
			ExpiresAt: core.TimeOf(now.Add(apibase.RestoreLeaseMin * time.Minute)),
		}
		st.Leases = append(st.Leases, lease)
		d.State = core.DebtRepaying
		d.RestoreLeaseID = lease.ID
		d.Chain = append(d.Chain, core.DebtEvent{At: core.TimeOf(now), Who: d.Holder, Action: "repay_start"})
		return http.StatusOK, map[string]any{"ok": true, "lease": lease}
	})
}

// handleDebtRequestRepay 只打标记，不建租约。
func (s *Server) handleDebtRequestRepay(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ID string `json:"id"`
	}
	if !s.Decode(w, r, &req) {
		return
	}
	s.WithState(w, func(st *core.State) (int, map[string]any) {
		for i := range st.Debts {
			if st.Debts[i].ID == req.ID {
				st.Debts[i].RepayRequested = true
				return http.StatusOK, map[string]any{"ok": true, "id": req.ID}
			}
		}
		return http.StatusNotFound, errBody("debt not found", "没有这个令牌")
	})
}
