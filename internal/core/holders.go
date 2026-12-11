package core

import "strings"

// IsQueueBatchTask 识别运行时 .jobs 的批任务（holderKind=queue-batch）。
// 现有运行时标题是 Runtime-Batch-Manual / Runtime-Batch-Auto；兼容 batchId 前缀。
func IsQueueBatchTask(t *Task) bool {
	if t == nil {
		return false
	}
	return strings.HasPrefix(t.Title, "Runtime-Batch-") ||
		strings.HasPrefix(t.BatchID, "runtime-batch:")
}

// IsLocalModelHolder 识别 local-model external holder（BatchID=local-model:<id>）。
func IsLocalModelHolder(t *Task) bool {
	return t != nil && strings.HasPrefix(t.BatchID, "local-model:")
}

// HasManualEngineHolder 判断是否存在活跃 manual-engine holder。
func HasManualEngineHolder(st *State) bool {
	if st == nil {
		return false
	}
	for i := range st.Tasks {
		if st.Tasks[i].HolderKind == "manual-engine" && st.Tasks[i].Status == TaskRunning {
			return true
		}
	}
	return false
}

// HasLocalModelHolder 判断是否存在活跃 local-model holder。
func HasLocalModelHolder(st *State) bool {
	if st == nil {
		return false
	}
	active := map[string]bool{}
	for i := range st.Tasks {
		if IsLocalModelHolder(&st.Tasks[i]) && st.Tasks[i].Status == TaskRunning {
			active[st.Tasks[i].ID] = true
		}
	}
	for i := range st.Leases {
		if active[st.Leases[i].TaskID] {
			return true
		}
	}
	return false
}

// HasQueueBatchLease 判断是否存在活跃 queue-batch lease。
func HasQueueBatchLease(st *State) bool {
	if st == nil {
		return false
	}
	tasks := map[string]*Task{}
	for i := range st.Tasks {
		tasks[st.Tasks[i].ID] = &st.Tasks[i]
	}
	for i := range st.Leases {
		if IsQueueBatchTask(tasks[st.Leases[i].TaskID]) {
			return true
		}
	}
	return false
}
