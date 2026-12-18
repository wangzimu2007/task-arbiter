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
	if err := d.checkWrite(); err != nil {
		return err
	}
	if fn == nil {
		return nil
	}
	// 锁序：writeGate → auditGate。先挡住状态写，再挡住直接 AppendEvent 旁路；
	// 维护回调内不得调用 AppendEvent（否则会等自己持有的 auditGate 写锁）。
	// 维护失败并被冻结时，等待 auditGate 的 AppendEvent 醒来后由 checkWrite 拒绝。
	d.writeGate.Lock()
	defer d.writeGate.Unlock()
	d.auditGate.Lock()
	defer d.auditGate.Unlock()
	return fn()
}
