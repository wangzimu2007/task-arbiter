package core

import "time"

// OrphanTaskReason 是租约过期自动清理时写入任务的原因（给人看，不含路径/密钥）。
const OrphanTaskReason = "租约过期且持有进程已不在，已自动清理（可重新提交任务）"

// LegacyManualHolderReason 是旧 manual-engine 记录缺少 LeaseID、且已无活跃租约时
// 被自动清理的原因（R1-09：新登记已补 LeaseID；旧记录靠本兜底/清理恢复）。
const LegacyManualHolderReason = "旧 manual-engine 记录缺少租约关联，且已无活跃租约，已自动清理（可重新提交任务）"

func isManualEngineTask(t *Task) bool {
	return t != nil && (t.Kind == "manual-engine" || t.HolderKind == "manual-engine")
}

func hasActiveLeaseForTask(st *State, taskID string) bool {
	if st == nil || taskID == "" {
		return false
	}
	for i := range st.Leases {
		if st.Leases[i].TaskID == taskID {
			return true
		}
	}
	return false
}

// ReconcileOrphanTasks 把「租约已被清理释放、但任务仍 running」的孤儿任务标记为 failed。
//
// 背景（T6，2026-12-03）：MarkExpired 在宽限期后释放持有进程已死的租约，但不会改任务状态；
// 任务会永远停在 running（界面残留、按 running 统计泄漏）。
//
// R1-09：旧 manual-engine 任务的 LeaseID 为空，按 leaseID 匹配不到；这里对
// 「manual-engine + LeaseID 为空 + released 中有同 TaskID 租约」按 TaskID 兜底。
// 不扫描活跃租约，避免误伤正常任务；已无租约可匹配的旧孤儿由 ReconcileLegacyManualHolders 处理。
//
// 返回被修正的任务数。
func ReconcileOrphanTasks(st *State, released []Lease) int {
	if st == nil || len(released) == 0 {
		return 0
	}
	byID := make(map[string]string, len(released)) // leaseID → taskID
	byTask := make(map[string]struct{}, len(released))
	for _, l := range released {
		if l.ID != "" && l.TaskID != "" {
			byID[l.ID] = l.TaskID
		}
		if l.TaskID != "" {
			byTask[l.TaskID] = struct{}{}
		}
	}
	if len(byID) == 0 && len(byTask) == 0 {
		return 0
	}
	fixed := 0
	for i := range st.Tasks {
		t := &st.Tasks[i]
		if t.Status != TaskRunning {
			continue
		}
		matched := false
		if t.LeaseID != "" {
			_, matched = byID[t.LeaseID]
		} else if isManualEngineTask(t) {
			// 旧 manual 记录：released 含同 TaskID 才兜底；若同任务另有活跃租约
			// （例如旧轮与新轮并存），不能因旧轮释放把仍有保护的新轮标 failed。
			if _, ok := byTask[t.ID]; ok && !hasActiveLeaseForTask(st, t.ID) {
				matched = true
			}
		}
		if !matched {
			continue
		}
		t.Status = TaskFailed
		t.FailureReason = OrphanTaskReason
		t.LeaseID = ""
		fixed++
	}
	return fixed
}

// ReconcileLegacyManualHolders 清理 R1-09 之前遗留的 manual-engine 孤儿：
// running + LeaseID 为空 + 已无任何活跃租约。这类记录已经没有资源保护，继续留着只会
// 阻塞队列（engine_owned_by_manual）；标 failed 并清 LeaseID，返回审计记录。
//
// 仍持有活跃租约的旧记录不在此处理（等租约自然释放后由本函数/ReconcileOrphanTasks 收口）；
// 已有 LeaseID 的新记录也不在此处理（走正常的 released 匹配）。
func ReconcileLegacyManualHolders(st *State) []OrphanTaskRecord {
	if st == nil {
		return nil
	}
	var out []OrphanTaskRecord
	for i := range st.Tasks {
		t := &st.Tasks[i]
		if t.Status != TaskRunning || t.LeaseID != "" || !isManualEngineTask(t) {
			continue
		}
		if hasActiveLeaseForTask(st, t.ID) {
			continue
		}
		t.Status = TaskFailed
		t.FailureReason = LegacyManualHolderReason
		t.LeaseID = ""
		out = append(out, OrphanTaskRecord{TaskID: t.ID, Reason: LegacyManualHolderReason})
	}
	return out
}

// OrphanTaskRecord 是给审计/日志用的最小事实（不含任务标题等可能敏感内容）。
type OrphanTaskRecord struct {
	TaskID  string `json:"taskId"`
	LeaseID string `json:"leaseId"`
	// Reason 为空时沿用 OrphanTaskReason（租约释放导致的孤儿）；旧 manual-engine
	// 无租约孤儿由 ReconcileLegacyManualHolders 填 LegacyManualHolderReason。
	Reason string `json:"reason,omitempty"`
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
