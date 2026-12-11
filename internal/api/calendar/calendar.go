// Package calendar 是「课表（calendar + reserved）」领域的 HTTP 处理器。
//
// 从 internal/api/mutate2.go 原样搬来：路由路径、HTTP 方法、状态码与响应体
// 全部保持不变（v1 契约逐字节兼容，见 docs/API-v1.md）。
//
// 依赖边界：只 import internal/apibase、internal/core 与标准库；**不得**
// import internal/api（否则成环）。settings / yield 不属于课表域，留在 internal/api。
package calendar

import (
	"net/http"
	"strings"

	"github.com/wangzimu2007/task-arbiter/internal/apibase"
	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// Server = 课表领域的处理器 + 共享基座（依赖容器与 WithState/Decode 等事务设施）。
type Server struct {
	*apibase.Server
}

// Register 把课表/保留段路由挂到 mux 上（路径与拆分前完全一致）。
func Register(mux *http.ServeMux, base *apibase.Server) {
	s := &Server{Server: base}
	mux.HandleFunc("/api/calendar/meta", s.handleSchoolCalendarMeta)
	mux.HandleFunc("/api/calendar", s.handleCalendar)
	mux.HandleFunc("/api/calendar/delete", s.handleCalendarDelete)
	mux.HandleFunc("/api/reserved", s.handleReserved)
	mux.HandleFunc("/api/reserved/delete", s.handleReservedDelete)
}

// writeJSON / errBody 是基座同名函数的包内薄别名：让搬过来的 handler 正文
// 与 internal/api 里逐字一致，响应字节不变。
func writeJSON(w http.ResponseWriter, status int, v any) { apibase.WriteJSON(w, status, v) }

func errBody(code string, detail string) map[string]any { return apibase.ErrBody(code, detail) }

func parseAutomation(raw *string) (core.Automation, bool) {
	if raw == nil || strings.TrimSpace(*raw) == "" {
		return core.AutomationInherit, true
	}
	a := core.NormalizeAutomation(core.Automation(*raw))
	if a == core.AutomationInherit {
		return "", false
	}
	return a, true
}
