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
		// R3-V4 / C1 C11：V2 遗留的 approved+失效标记+ApprovedAt 空，在未归一化前也纳入
		// pending 视图（旧桌面按 pending 列表提供重批入口）；acquire/重批后会转 pending。
		if t.Status == core.TaskPending ||
			(t.Status == core.TaskApproved && t.ApprovedAt == nil && t.ApprovalInvalidatedAt != nil) {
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
