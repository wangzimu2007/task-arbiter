// Package admin 是「管理域」的 HTTP 处理器：设置（settings）、保护名单（protected）、
// 登记表（registry）与签到窗口（signin）。
//
// 从 internal/api/mutate2.go、mutate3.go、mutate4.go、mutate6.go 原样搬来：路由路径、
// HTTP 方法、状态码与响应体全部保持不变（v1 契约逐字节兼容，见 docs/API-v1.md）。
//
// 依赖边界：只 import internal/apibase、internal/core、兄弟领域包
// internal/api/calendar（签到窗口与课表共用同一套 Block 校验）与标准库；
// **不得** import internal/api（否则成环）。签到窗口的「当前窗口判定 / 标记完成」
// 逻辑在 apibase（state 快照、任务准入、签到动作三处共用），本包只做 HTTP 层。
package admin

import (
	"net/http"

	"github.com/wangzimu2007/task-arbiter/internal/apibase"
)

// Server = 管理域的处理器 + 共享基座（依赖容器与 WithState/Decode 等事务设施）。
type Server struct {
	*apibase.Server
}

// Register 把管理域路由挂到 mux 上（路径与拆分前完全一致）。
func Register(mux *http.ServeMux, base *apibase.Server) {
	s := &Server{Server: base}
	mux.HandleFunc("/api/settings", s.handleSettings)
	// 新增：实测耗时历史（v1 没有这个端点，只增不改）
	mux.HandleFunc("/api/history", s.handleHistory)
	// 新增：审计日志查询（T33，v1 没有这个端点，只增不改）。GET 只读，只读档天然放行。
	mux.HandleFunc("/api/audit", s.handleAudit)
	// 新增：审计哈希链校验（T51，v1 没有这个端点，只增不改）。与 /api/audit 一样是
	// 只读 GET，**不需要桌面身份/capability**：只读档下访问控制中间件只拦写请求。
	mux.HandleFunc("/api/audit/verify", s.handleAuditVerify)
	mux.HandleFunc("/api/registry", s.handleRegistry)
	mux.HandleFunc("/api/registry/delete", s.handleRegistryDelete)
	mux.HandleFunc("/api/protected", s.handleProtected)
	mux.HandleFunc("/api/protected/delete", s.handleProtectedDelete)
	mux.HandleFunc("/api/protected/defaults", s.handleProtectedDefaults)
	// 空机基础容量配置（R2-02/03 / R3-V1 A2/A3）：GET 查看；POST/PUT 显式设置。
	mux.HandleFunc("/api/resources", s.handleResources)
	mux.HandleFunc("/api/signin", s.handleSignin)
	mux.HandleFunc("/api/signin/delete", s.handleSigninDelete)
	mux.HandleFunc("/api/signin/done", s.handleSigninDone)
	mux.HandleFunc("/api/signin/reset", s.handleSigninReset)
	// 新增：课表多格式导入 + 模板下载（v1 没有这两个端点，只增不改）
	mux.HandleFunc("/api/timetable/import", s.handleTimetableImport)
	mux.HandleFunc("/api/timetable/template", s.handleTimetableTemplate)
	// 新增：外部（未登记）自动化进程检测 —— 只提示，不会结束任何进程（v1 没有，只增不改）
	mux.HandleFunc("/api/foreign-processes", s.handleForeignProcesses)
	mux.HandleFunc("/api/foreign-processes/register", s.handleForeignRegister)
	mux.HandleFunc("/api/foreign-processes/ignore", s.handleForeignIgnore)
	// 新增：备份与恢复（T32，v1 没有这四条）—— 快照 / 列表 / 一键恢复 / 全量导出。
	// 恢复与导出是危险操作，**故意不加入 readonly 白名单**：只读档下本机 AI 代理会被
	// 403 拦住，桌面端（X-Arbiter-Client: desktop）豁免。
	mux.HandleFunc("/api/backup", s.handleBackupCreate)
	mux.HandleFunc("/api/backups", s.handleBackupList)
	mux.HandleFunc("/api/restore", s.handleRestore)
	mux.HandleFunc("/api/export", s.handleExport)
}

// writeJSON / errBody 是基座同名函数的包内薄别名：让搬过来的 handler 正文
// 与 internal/api 里逐字一致，响应字节不变。
func writeJSON(w http.ResponseWriter, status int, v any) { apibase.WriteJSON(w, status, v) }

func errBody(code string, detail string) map[string]any { return apibase.ErrBody(code, detail) }
