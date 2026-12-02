package admin

// 审计哈希链校验（T51）：GET /api/audit/verify。
//
// 与 /api/audit 同一套访问控制：只读端点，只接受 GET/HEAD；只读档（默认档）下
// 访问控制中间件只拦写请求，所以本端点天然放行 —— **不需要桌面身份/capability**，
// 与 /api/audit 完全一致。
//
// 返回：
//   - 链完整：200 {"ok":true,"total":N}；
//   - 链被破坏：200 {"ok":false,"badIndex":i,"reason":"..."}。
//     ok=false 是**校验结论**而不是请求错误，所以仍返回 200；CLI 用退出码表达失败。
//   - 读库失败：500 {"error":"io_error","detail":"..."}。
//
// 响应不含事件内容与哈希原值：verify 只回答「链是否完整、第一条坏在哪」。
// 读审计内容走 GET /api/audit（那条路径做 T36 脱敏），不在这里开第二条读取旁路。
//
// 校验算法与链定义在 internal/core/audit_chain.go，存储实现在
// internal/store/audit_chain.go；HTTP 层只做方法校验与响应形状。

import (
	"net/http"
)

func (s *Server) handleAuditVerify(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		writeJSON(w, http.StatusMethodNotAllowed, errBody("method_not_allowed", "只支持 GET"))
		return
	}
	res, err := s.Store.VerifyAuditChain()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, errBody("io_error", err.Error()))
		return
	}
	if res.OK {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "total": res.Total})
		return
	}
	// 只回第一个坏节点的链序下标（0 起、按 id 升序）与中文原因；不返回 detail/哈希，
	// 避免把校验端点变成审计内容的读取旁路。
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":       false,
		"badIndex": res.BadIndex,
		"reason":   res.Reason,
	})
}
