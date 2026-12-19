package debts

import "github.com/wangzimu2007/task-arbiter/internal/core"

// R3-V8 / C1 R3-V7 §2.1：复用/释放前核对租约实际归属。
// 只有“本债务为 repaying、回指等于该租约、租约 TaskID 等于债务 ID、且无同 ID 任务”
// 才认定为属于本债务的归还租约；普通任务租约或别的债务的租约一律拒绝复用/释放。
func leaseByID(st *core.State, id string) *core.Lease {
	if st == nil || id == "" {
		return nil
	}
	for i := range st.Leases {
		if st.Leases[i].ID == id {
			return &st.Leases[i]
		}
	}
	return nil
}

func leaseOwnedByDebt(st *core.State, d *core.Debt, l *core.Lease) bool {
	if st == nil || d == nil || l == nil {
		return false
	}
	if d.State != core.DebtRepaying || d.RestoreLeaseID != l.ID || l.TaskID != d.ID {
		return false
	}
	for i := range st.Tasks {
		if st.Tasks[i].ID == l.TaskID {
			return false
		}
	}
	return true
}
