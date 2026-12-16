package tasks

import (
	"strings"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// reapDeadLeases 在 acquire 前做一次轻量扫描：未到期但持有进程已死的租约立即回收，
// 并把它对应的 running 任务标 failed。使用 s.HolderPIDAlive（生产注入 adapters.PIDAlive）；
// 未注入时 no-op，保持测试/旧环境行为。有进程树 root 仍活着的租约由 core 保留。
// 只修改待提交的状态，调用方在保存成功后记录回收事件。
func (s *Server) reapDeadLeases(st *core.State, now time.Time) []core.Lease {
	if st == nil || s.HolderPIDAlive == nil {
		return nil
	}
	kept, reaped := core.ReapDeadHolders(st.Leases, s.HolderPIDAlive)
	if len(reaped) == 0 {
		return nil
	}
	st.Leases = kept
	byTask := make(map[string]string, len(reaped))
	for _, l := range reaped {
		if strings.TrimSpace(l.TaskID) != "" {
			byTask[l.TaskID] = l.ID
		}
	}
	for i := range st.Tasks {
		t := &st.Tasks[i]
		if t.Status != core.TaskRunning {
			continue
		}
		if _, ok := byTask[t.ID]; !ok {
			continue
		}
		t.Status = core.TaskFailed
		t.FailureReason = core.DeadHolderReapReason
		t.LeaseID = ""
	}
	_ = now
	return reaped
}

func (s *Server) recordReapedLeases(reaped []core.Lease) {
	for _, l := range reaped {
		RecordEvent(s.Server, "lease_reaped_dead_holder", "arbiter", map[string]any{
			"taskId": l.TaskID, "leaseId": l.ID, "title": l.Title,
			"holderPid": l.HolderPID, "expiresAt": l.ExpiresAt, "reason": core.DeadHolderReapReason,
		})
	}
}
