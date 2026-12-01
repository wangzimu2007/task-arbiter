// Package rules 是「规则引擎 + 任务队列 DAG」领域的 HTTP 处理器（T24）：
// rules / rules/delete / rules/toggle / rules/run / dag。
//
// 路由与响应形状见 docs/API-v1.md「规则引擎」「任务队列 DAG」。
// 依赖边界与其它领域子包一致：只 import internal/apibase、internal/core、
// internal/ruleengine（引擎纯函数）、internal/taskqueue（DAG 纯函数）与标准库；
// **不得** import internal/api（否则成环）。
package rules

import (
	"net/http"

	"github.com/wangzimu2007/task-arbiter/internal/apibase"
)

// Server = 规则领域处理器 + 共享基座。
type Server struct {
	*apibase.Server
}

// Register 把规则引擎 / DAG 的路由挂到 mux 上（只增端点，不改既有路由）。
func Register(mux *http.ServeMux, base *apibase.Server) {
	s := &Server{Server: base}
	mux.HandleFunc("/api/rules", s.handleRules)
	mux.HandleFunc("/api/rules/delete", s.handleRuleDelete)
	mux.HandleFunc("/api/rules/toggle", s.handleRuleToggle)
	mux.HandleFunc("/api/rules/run", s.handleRuleRun)
	mux.HandleFunc("/api/dag", s.handleDAG)
}

// writeJSON / errBody 与其它领域包同一套薄别名（响应字节与基座一致）。
func writeJSON(w http.ResponseWriter, status int, v any) { apibase.WriteJSON(w, status, v) }

func errBody(code string, detail string) map[string]any { return apibase.ErrBody(code, detail) }
