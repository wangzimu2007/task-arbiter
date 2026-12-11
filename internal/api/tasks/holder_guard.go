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
	callerPID, callerProc := s.CallerInfo(r)
	if callerPID <= 0 || lease.HolderPID <= 0 || callerPID == lease.HolderPID {
		return true
	}
	detail, _ := json.Marshal(map[string]any{
		"action": action, "taskId": lease.TaskID, "leaseId": lease.ID,
		"holderPid": lease.HolderPID, "callerPid": callerPID, "callerProcess": callerProc,
		"result": "denied",
	})
	_ = s.Store.InsertEvent(action+"_by_nonholder_rejected", ActorOfRequest(r), string(detail), s.CurTime().Format("2006-01-02T15:04:05"))
	return false
}

func notLeaseHolderBody() map[string]any {
	return apibase.ErrBody("not_lease_holder",
		"调用方不是租约持有者；桌面端可豁免，或先取得租约再操作")
}
