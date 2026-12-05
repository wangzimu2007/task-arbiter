package api

import (
	_ "embed"
	"net/http"

	"github.com/wangzimu2007/task-arbiter/internal/apibase"
)

//go:embed mobileui/index.html
var mobileIndexHTML []byte

// handleMobileUI 托管手机端 M0 静态壳（不接 Wails、不带任何数据权限）。
// M1 会在此基础上加配对会话与只读/审批接口。
func (s *Server) handleMobileUI(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		apibase.WriteJSON(w, http.StatusMethodNotAllowed, apibase.ErrBody("method_not_allowed", "只支持 GET"))
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Security-Policy", "default-src 'self'; style-src 'self' 'unsafe-inline'; script-src 'self' 'unsafe-inline'; connect-src 'self'; img-src 'self' data:; base-uri 'none'; frame-ancestors 'none'")
	w.WriteHeader(http.StatusOK)
	if r.Method == http.MethodHead {
		return
	}
	_, _ = w.Write(mobileIndexHTML)
}
