package backup

// 备份计数（T71 可观测性）。
//
// 只统计「快照尝试」的成功/失败：手动备份（POST /api/backup）与自动备份
// （backup.Manager.RunOnce → Snapshot）都会走 Snapshot，两条路径同一口径。
// 恢复前的 pre-restore 快照不计入（它属于恢复动作的一部分，失败由恢复端点报错）；
// 恢复/导出次数与失败原因看审计事件（backup_restored / export_created）。
//
// 计数在进程内存里，重启清零；持久事实看 <数据目录>/backups 目录与审计事件。
// 不保存错误文本：错误里可能带本机绝对路径，GET /api/metrics 不做路径脱敏之外的
// 二次兜底，所以干脆不在这里存。

// Stats 是备份动作的进程内计数快照（JSON 字段与 GET /api/metrics 对齐）。
type Stats struct {
	// SnapshotOK 是成功生成的一致性快照数。
	SnapshotOK int64 `json:"ok"`
	// SnapshotFailed 是快照尝试失败数（备份目录不可写 / 快照 SQL 失败等）。
	SnapshotFailed int64 `json:"failed"`
}

// recordSnapshotResult 按快照结果累加计数。
func (m *Manager) recordSnapshotResult(err error) {
	m.statsMu.Lock()
	defer m.statsMu.Unlock()
	if err != nil {
		m.stats.SnapshotFailed++
		return
	}
	m.stats.SnapshotOK++
}

// Stats 返回当前计数快照（值拷贝，调用方可安全使用）。
func (m *Manager) Stats() Stats {
	if m == nil {
		return Stats{}
	}
	m.statsMu.Lock()
	defer m.statsMu.Unlock()
	return m.stats
}
