package api

import (
	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// 本文件原先还放着 awayWindows（「可用时段」派生）。它现在被两处共用：
// /api/state 的 awayWindows 字段与债务域的 /api/free-slots。实现已搬到
// apibase.AwayWindows，两边报的是同一份结果。

// pendingTasks 返回待批准任务（v1 的 pending 字段）。
func pendingTasks(st *core.State) []core.Task {
	out := []core.Task{}
	for _, t := range st.Tasks {
		if t.Status == core.TaskPending {
			out = append(out, t)
		}
	}
	return out
}

// expiredLeases 返回已过期但仍占槽的租约。
func expiredLeases(st *core.State) []core.Lease {
	out := []core.Lease{}
	for _, l := range st.Leases {
		if l.Expired {
			out = append(out, l)
		}
	}
	return out
}
