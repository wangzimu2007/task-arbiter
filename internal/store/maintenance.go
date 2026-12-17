package store

import "errors"

// WithMaintenance 在维护期写屏障内执行 fn（R3-V3 C10 / R2-08）。
//
// 语义：持有 writeGate 写锁 → 阻塞所有普通状态写（Save/Update/UpdateIf/UpdateAlways/
// UpdateWithAudit）直到 fn 返回；fn 内可安全调用 RestoreFrom / MigrateTo / SnapshotTo
// 等维护原语（它们只取 d.mu，不再取 writeGate，避免自锁）。
//
// 调用方（handleRestore）必须同时持有服务锁，把「预检→预备份→替换→迁移→失败回滚」
// 包在同一个维护窗内；审批（ApproveTaskAsTTLWithReason 直接 Store.Update）与 acquire
// 等写入口都在屏障内等待，不会在回滚前成功提交随后被覆盖。
func (d *DB) WithMaintenance(fn func() error) error {
	if d.readonly {
		return errors.New("只读连接不允许维护操作")
	}
	if fn == nil {
		return nil
	}
	d.writeGate.Lock()
	defer d.writeGate.Unlock()
	return fn()
}
