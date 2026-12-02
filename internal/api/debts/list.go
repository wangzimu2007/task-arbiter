package debts

import (
	"net/http"

	"github.com/wangzimu2007/task-arbiter/internal/apibase"
)

// handleDebtList 是 v1 的 GET /api/debts（审计 P0：v2 曾经只有 POST，生产 405）。
//
// 响应形状与 v1 server.py:1068 完全一致 —— **是对象不是数组**：
//
//	{
//	  "debts": [ <原始 debt 对象>, ... ],      // 含 id/holder/resource/snapshot/state/...
//	  "ledger": {...},                         // 与 /api/state.ledger 同一份
//	  "check": {"<debt-id>": {"repayable":bool,"hint":str,"freeRealGB":num|null}}
//	}
//
// v1 消费方 `_debt.ps1` 的 Get-ArbiterDebts 读的就是 $r.debts；任何把这里改成裸数组的
// 改动都会再把它弄坏（scripts/ab_compare.py 有逐字段断言）。
func (s *Server) handleDebtList(w http.ResponseWriter, r *http.Request) {
	s.Lock()
	defer s.Unlock()
	st, err := s.Store.Load()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, errBody("state_corrupted", err.Error()))
		return
	}
	p := s.probe()
	debts := make([]map[string]any, 0, len(st.Debts))
	check := make(map[string]any, len(st.Debts))
	for i := range st.Debts {
		d := &st.Debts[i]
		debts = append(debts, apibase.DebtView(*d))
		check[d.ID] = apibase.DebtCheckView(st, d, p)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"debts":  debts,
		"ledger": s.Ledger(st, p),
		"check":  check,
	})
}
