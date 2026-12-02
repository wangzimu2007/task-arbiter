package backup

import (
	"os"
	"testing"
)

// 手动/自动共用的 Snapshot 出口：成功+1、失败+1，且失败原因不落进计数器。
func TestStatsCountsSnapshotResults(t *testing.T) {
	m, _ := newTestManager(t, nil)

	if _, err := m.Snapshot(); err != nil {
		t.Fatalf("首次快照应成功：%v", err)
	}
	if st := m.Stats(); st.SnapshotOK != 1 || st.SnapshotFailed != 0 {
		t.Fatalf("成功计数不对：%+v", st)
	}

	// 把 backups 目录换成一个普通文件：MkdirAll 失败 → 快照失败。
	dir := m.BackupDir()
	if err := os.RemoveAll(dir); err != nil {
		t.Fatalf("清理备份目录失败：%v", err)
	}
	if err := os.WriteFile(dir, []byte("not a dir"), 0o644); err != nil {
		t.Fatalf("造坏目录失败：%v", err)
	}
	if _, err := m.Snapshot(); err == nil {
		t.Fatalf("备份目录是文件时应失败")
	}
	if st := m.Stats(); st.SnapshotOK != 1 || st.SnapshotFailed != 1 {
		t.Fatalf("失败计数不对：%+v", st)
	}
}
