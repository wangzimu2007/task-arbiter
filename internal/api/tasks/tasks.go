// Package tasks 是「任务与租约」领域的 HTTP 处理器：
// tasks / tasks/delete / approve / acquire / release / renew / yield。
//
// 从 internal/api/mutate.go、mutate2.go 原样搬来：路由路径、HTTP 方法、状态码与
// 响应体全部保持不变（v1 契约逐字节兼容，见 docs/API-v1.md）。
//
// 依赖边界：只 import internal/apibase、internal/core 与标准库；**不得**
// import internal/api（否则成环）。跨领域共用（tasks 准入 / signin 动作 /
// /api/state 快照）的签到窗口逻辑放在 internal/apibase/signin.go。
package tasks

import (
	"net/http"
	"sync"

	"github.com/wangzimu2007/task-arbiter/internal/apibase"
)

// Server = 任务领域的处理器 + 共享基座（依赖容器与 WithState/Decode 等事务设施）。
type Server struct {
	*apibase.Server

	approveMu     sync.Mutex
	approveTokens map[string]userApproveToken
}

// Register 把任务/租约路由挂到 mux 上（路径与拆分前完全一致）。
func Register(mux *http.ServeMux, base *apibase.Server) {
	s := &Server{Server: base}
	mux.HandleFunc("/api/tasks", s.handleTasks)
	mux.HandleFunc("/api/tasks/delete", s.handleTaskDelete)
	mux.HandleFunc("/api/tasks/cleanup", s.handleTaskCleanup)
	mux.HandleFunc("/api/tasks/priority", s.handleTaskPriority)
	// T24：修改任务依赖（DAG 防环校验的入口；建任务时新节点不可能成环）。
	mux.HandleFunc("/api/tasks/deps", s.handleTaskDeps)
	// T21：人工恢复被让路中断（preempted）的任务，立即重新排队。
	mux.HandleFunc("/api/tasks/resume", s.handleTaskResume)
	// T63：把 failed 任务重置回队列（重新过批准规则、清失败痕迹、写 task_reset 审计）。
	mux.HandleFunc("/api/tasks/{id}/reset", s.handleTaskReset)
	mux.HandleFunc("/api/tasks/{id}/foreground-grant", s.handleTaskForegroundGrant)
	// C（2026-12-03）：任务失败/通知反馈（只读，供自动化发起方查询）。
	mux.HandleFunc("/api/tasks/{id}/notify-feedback", s.handleTaskNotifyFeedback)
	mux.HandleFunc("/api/approve", s.handleApprove)
	mux.HandleFunc("/api/approve/token", s.handleIssueUserApproveToken)
	mux.HandleFunc("/api/acquire", s.handleAcquire)
	mux.HandleFunc("/api/release", s.handleRelease)
	mux.HandleFunc("/api/renew", s.handleRenew)
	mux.HandleFunc("/api/yield", s.handleYield)
	// T22 抢占阶段 2：进程树上报 + 宽限期后强制终止（只增端点，v1 客户端不会调用）。
	mux.HandleFunc("/api/processes", s.handleProcessReport)
	mux.HandleFunc("/api/preempt/force-kill", s.handleForceKill)
	// T22 加固第一轮：强制终止的开关/密码/短时令牌（全部只允许桌面 capability）。
	mux.HandleFunc("/api/preempt/guard", s.handlePreemptGuardStatus)
	mux.HandleFunc("/api/preempt/guard/enable", s.handlePreemptGuardEnable)
	mux.HandleFunc("/api/preempt/guard/disable", s.handlePreemptGuardDisable)
	mux.HandleFunc("/api/preempt/guard/password", s.handlePreemptGuardPassword)
	mux.HandleFunc("/api/preempt/auth", s.handlePreemptAuth)
}

// writeJSON / errBody 是基座同名函数的包内薄别名：让搬过来的 handler 正文
// 与 internal/api 里逐字一致，响应字节不变。
func writeJSON(w http.ResponseWriter, status int, v any) { apibase.WriteJSON(w, status, v) }

func errBody(code string, detail string) map[string]any { return apibase.ErrBody(code, detail) }
