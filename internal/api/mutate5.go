package api

import (
	"net/http"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

const (
	restoreFloorVramGB = 0.5
	restoreFloorRamGB  = 2.0
	restoreLeaseMin    = 5
)

// canRepay 判断令牌现在能不能还。
// 归还只是 reserved→used，不新增占用，所以看「装得下吗」而不是「装完剩多少」。
func canRepay(st *core.State, d *core.Debt, p core.ProbeResult) (bool, float64, string) {
	kind := d.Resource.Kind
	if kind == "" {
		kind = "vram"
	}
	if kind != "vram" && kind != "ram" {
		return true, 0, "服务类无需计量"
	}
	amount := d.Resource.AmountGB
	var avail, floor float64
	if kind == "vram" {
		if !p.VramOK {
			return false, 0, "GPU 探针不可用（degraded），拒绝归还（fail-closed）"
		}
		avail = p.VramTotalGB - p.VramUsedGB
		floor = restoreFloorVramGB
	} else {
		if !p.RamOK {
			return false, 0, "内存探针不可用（degraded），拒绝归还（fail-closed）"
		}
		avail = p.RamFreeGB
		floor = restoreFloorRamGB
	}
	// 扣掉别的令牌（自己这条不算）
	var other float64
	for _, x := range st.Debts {
		if x.ID == d.ID || (x.State != core.DebtOpen && x.State != core.DebtRepaying) {
			continue
		}
		if x.Resource.Kind == kind {
			other += x.Resource.AmountGB
		}
	}
	avail -= other
	if avail >= amount+floor {
		return true, avail, "装得下：" + "可用 " + f1(avail) + "GB"
	}
	return false, avail, "装不下：可用 " + f1(avail) + "GB，需要 " + f1(amount+floor) + "GB"
}

func f1(v float64) string {
	neg := ""
	if v < 0 {
		neg = "-"
		v = -v
	}
	whole := int(v)
	frac := int((v-float64(whole))*10 + 0.5)
	if frac == 10 {
		whole++
		frac = 0
	}
	return neg + itoa(whole) + "." + itoa(frac)
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	digits := []byte{}
	for n > 0 {
		digits = append([]byte{byte('0' + n%10)}, digits...)
		n /= 10
	}
	return string(digits)
}

func (s *Server) probe() core.ProbeResult {
	if s.Probes == nil {
		return core.ProbeResult{}
	}
	return s.Probes.Snapshot()
}

// handleDebtDue 给后台执行器轮询：现在能还的令牌。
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
	due := []map[string]any{}
	for i := range st.Debts {
		d := &st.Debts[i]
		if ok, avail, why := canRepay(st, d, p); ok {
			due = append(due, map[string]any{"debt": d, "freeRealGB": avail, "hint": why})
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "due": due})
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
		// 幂等：已在还且还原租约还有效 → 复用
		if d.State == core.DebtRepaying && d.RestoreLeaseID != "" {
			for i := range st.Leases {
				if st.Leases[i].ID == d.RestoreLeaseID {
					return http.StatusOK, map[string]any{"ok": true, "lease": st.Leases[i], "reused": true}
				}
			}
		}
		if ok, avail, why := canRepay(st, d, p); !ok {
			d.RepayRequested = true
			return http.StatusConflict, map[string]any{
				"error": "not_repayable", "detail": why,
				"freeRealGB": avail, "repayRequested": true,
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
			ExpiresAt: core.TimeOf(now.Add(restoreLeaseMin * time.Minute)),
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
