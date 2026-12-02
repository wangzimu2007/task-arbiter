package core

import "time"

// OrphanTaskReason 是租约过期自动清理时写入任务的原因（给人看，不含路径/密钥）。
const OrphanTaskReason = "租约过期且持有进程已不在，已自动清理（可重新提交任务）"

// ReconcileOrphanTasks 把「租约已被过期清理释放、但任务仍 running」的孤儿任务标记为 failed。
//
// 背景（T6，2026-12-03）：MarkExpired 在宽限期后释放持有进程已死的租约，但不会改任务状态；
// 任务会永远停在 running（界面残留、按 running 统计泄漏）。本函数只处理调用方明确给出的
// released 租约，不扫描活跃租约，避免误伤正常任务。
//
// 返回被修正的任务数。
func ReconcileOrphanTasks(st *State, released []Lease) int {
	if st == nil || len(released) == 0 {
		return 0
	}
	byID := make(map[string]string, len(released)) // leaseID → taskID
	for _, l := range released {
		if l.ID != "" && l.TaskID != "" {
			byID[l.ID] = l.TaskID
		}
	}
	if len(byID) == 0 {
		return 0
	}
	fixed := 0
	for i := range st.Tasks {
		t := &st.Tasks[i]
		if t.Status != TaskRunning {
			continue
		}
		if _, ok := byID[t.LeaseID]; !ok {
			continue
		}
		t.Status = TaskFailed
		t.FailureReason = OrphanTaskReason
		t.LeaseID = ""
		fixed++
	}
	return fixed
}

// OrphanTaskRecord 是给审计/日志用的最小事实（不含任务标题等可能敏感内容）。
type OrphanTaskRecord struct {
	TaskID  string `json:"taskId"`
	LeaseID string `json:"leaseId"`
}

// ReleasedLeases 返回 before 中存在、after 中已不存在的租约（用于识别过期清理释放）。
func ReleasedLeases(before, after []Lease) []Lease {
	if len(before) == 0 {
		return nil
	}
	keep := make(map[string]struct{}, len(after))
	for _, l := range after {
		keep[l.ID] = struct{}{}
	}
	out := make([]Lease, 0, 2)
	for _, l := range before {
		if _, ok := keep[l.ID]; !ok {
			out = append(out, l)
		}
	}
	return out
}

// OrphanTaskRecords 把 released 租约转成审计记录（taskID/leaseID 都非空才记）。
func OrphanTaskRecords(released []Lease) []OrphanTaskRecord {
	out := make([]OrphanTaskRecord, 0, len(released))
	for _, l := range released {
		if l.ID != "" && l.TaskID != "" {
			out = append(out, OrphanTaskRecord{TaskID: l.TaskID, LeaseID: l.ID})
		}
	}
	return out
}

// NowRFC3339 是给调用方统一审计时间格式的小工具（避免每个调用点各写一遍）。
func NowRFC3339(now time.Time) string { return now.Format(time.RFC3339) }
