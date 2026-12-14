package tasks

import (
	"encoding/json"
	"net/http"

	"github.com/wangzimu2007/task-arbiter/internal/apibase"
	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// checkLeaseHolder 在 release/renew/delete 这类租约写操作前做持有者校验。
//
// 边界（T1）：
// - 桌面身份（中间件已校验 capability + 进程身份）是用户自己的逃生口，放行；
// - 能反查到 callerPID，且 lease.HolderPID 已知且不同 → false + 审计；
// - callerPID=0（平台不支持反查/测试环境）→ 保持旧行为，记残余风险；
// - lease.HolderPID=0（旧租约）→ 不拦，避免历史数据误伤。
func (s *Server) checkLeaseHolder(r *http.Request, lease *core.Lease, action string) bool {
	if lease == nil || apibase.IsDesktopRequest(r) {
		return true
	}
	// per-lease reportToken 是比 PID 更强的持有者证明；未知 PID 时用它兜底。
	token := r.Header.Get("X-Arbiter-Report-Token")
	if token == "" {
		token = r.Header.Get("X-Arbiter-Lease-Token")
	}
	if s.ValidateLeaseReportToken(lease.ID, token) {
		return true
	}
	callerPID, callerProc := s.CallerInfo(r)
	if lease.HolderPID <= 0 {
		return true // 旧租约没有持有者 PID，无法比对
	}
	if callerPID > 0 && callerPID == lease.HolderPID {
		return true
	}
	// 模型/自动化便捷通道：holder 进程明确已死时，普通本机调用方也可 release
	// （包括未到期租约，便于提前收尾），不再要求桌面 token 或同 PID。
	// 只对 release 开放，renew/delete 不放；若 ProcessReport.root 仍活着则保留，避免误伤子进程。
	if action == "lease_release" && s.HolderPIDAlive != nil && !s.HolderPIDAlive(lease.HolderPID) {
		rootAlive := lease.ProcessReport != nil &&
			lease.ProcessReport.Root.PID > 0 && s.HolderPIDAlive(lease.ProcessReport.Root.PID)
		if !rootAlive {
			detail, _ := json.Marshal(map[string]any{
				"action": action, "taskId": lease.TaskID, "leaseId": lease.ID,
				"holderPid": lease.HolderPID, "callerPid": callerPID, "callerProcess": callerProc,
				"result": "allowed_dead_holder",
			})
			_ = s.Store.AppendEvent("lease_release_by_dead_holder", ActorOfRequest(r), string(detail), s.CurTime().Format("2006-01-02T15:04:05"))
			return true
		}
	}
	detail, _ := json.Marshal(map[string]any{
		"action": action, "taskId": lease.TaskID, "leaseId": lease.ID,
		"holderPid": lease.HolderPID, "callerPid": callerPID, "callerProcess": callerProc,
		"result": "denied",
	})
	_ = s.Store.AppendEvent(action+"_by_nonholder_rejected", ActorOfRequest(r), string(detail), s.CurTime().Format("2006-01-02T15:04:05"))
	return false
}

func notLeaseHolderBody() map[string]any {
	return apibase.ErrBody("not_lease_holder",
		"调用方不是租约持有者；桌面端可豁免，或先取得租约再操作")
}
