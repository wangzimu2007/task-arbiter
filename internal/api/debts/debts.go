// Package debts 是「资源令牌 / 债务」领域的 HTTP 处理器：
// debts、debts/done、debts/delete、debts/due、debts/take、debts/repay-start、
// debts/request-repay 与 free-slots。
//
// 从 internal/api/mutate3.go、mutate5.go 原样搬来：路由路径、HTTP 方法、状态码与
// 响应形状全部保持与 v1 一致（字段级对照见 docs/API-v1.md；关键端点由
// scripts/ab_compare.py 逐字段比对，字节级一致不作为要求——JSON 对象键序与
// 动态的 id/时间戳本来就不可能逐字节相同）。
//
// 依赖边界：只 import internal/apibase、internal/core 与标准库；**不得**
// import internal/api（否则成环）。还原租约的几条数值（RestoreFloor* / RestoreLeaseMin）
// 与 /api/state 的 policy 输出共用，已放在 apibase；awayWindows 同理放在 apibase，
// 因为 /api/state 与 /api/free-slots 报的是同一份派生结果。
package debts

import (
	"net/http"

	"github.com/wangzimu2007/task-arbiter/internal/apibase"
)

// Server = 令牌领域的处理器 + 共享基座（依赖容器与 WithState/Decode 等事务设施）。
type Server struct {
	*apibase.Server
}

// Register 把令牌/空闲槽位路由挂到 mux 上（路径与拆分前完全一致）。
func Register(mux *http.ServeMux, base *apibase.Server) {
	s := &Server{Server: base}
	mux.HandleFunc("/api/debts", s.handleDebts)
	mux.HandleFunc("/api/debts/done", s.handleDebtDone)
	mux.HandleFunc("/api/debts/delete", s.handleDebtDelete)
	mux.HandleFunc("/api/debts/due", s.handleDebtDue)
	mux.HandleFunc("/api/debts/take", s.handleDebtTake)
	mux.HandleFunc("/api/debts/repay-start", s.handleDebtRepayStart)
	mux.HandleFunc("/api/debts/request-repay", s.handleDebtRequestRepay)
	mux.HandleFunc("/api/free-slots", s.handleFreeSlots)
}

// handleDebts 分派 /api/debts 的 GET（令牌列表）与 POST（建令牌）。
//
// v1 在同一个路径上同时挂了 GET 与 POST（server.py 的 _handle_get / _handle_post）。
// 拆分后这里曾经只挂 POST，导致 GET 落到 Decode 打分返回 400/405——v1 消费方
// `_debt.ps1` 的 Get-ArbiterDebts 直接失效（审计 P0，T82 修复）。非 GET 继续走
// 原来的建令牌逻辑，保持既有客户端行为不变。
func (s *Server) handleDebts(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet {
		s.handleDebtList(w, r)
		return
	}
	s.handleDebtCreate(w, r)
}

// writeJSON / errBody 是基座同名函数的包内薄别名：让搬过来的 handler 正文
// 与 internal/api 里逐字一致，响应字节不变。
func writeJSON(w http.ResponseWriter, status int, v any) { apibase.WriteJSON(w, status, v) }

func errBody(code string, detail string) map[string]any { return apibase.ErrBody(code, detail) }
