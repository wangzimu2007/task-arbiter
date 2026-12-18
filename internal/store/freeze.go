package store

// R3-V4 / C10：恢复双失败后的「停写保全副本」与审计旁路闸。
//
// 背景（C1 R3-V3 复审 §3 C10）：
//   - 恢复流程（预检→预备份→替换→迁移→失败回滚）在维护期写屏障内；但回滚本身也要
//     RestoreWith 预备份，磁盘不足等情况下可能再次失败。此时返回 rollbackError 后若
//     已释放锁、继续接受写，主库可能处于“目标库内容 + 迁移失败/未回滚”的混合态，
//     继续写会破坏现场并让人工恢复更难。
//   - 直接 AppendEvent 之前走独立 auditMu，不参与维护期写屏障；恢复中旁路事件可能落在
//     被替换/回滚的事件表窗口里而被覆盖。
//
// 本文件提供：
//   1. 写冻结：FreezeWrites(reason) 后所有状态写（Save/Update*/UpdateWithAudit/
//      AppendEvent/RestoreFrom/MigrateTo/Ensure*/WithMaintenance）返回 ErrWritesFrozen；
//      读（Load/快照）仍可用；同时落哨兵文件 <db>.write-frozen，进程崩溃/重启后 Open
//      检测到哨兵即拒绝启动（不写库），直到人工恢复并删除哨兵。
//   2. 人工恢复说明已暂停（C1 R3-V4 复审）：默认 pre-restore 可能是加密封装，不能
//      按文件名直接替换主库、删除哨兵/日志或解除冻结；保留现场与冻结，等待经复核的
//      恢复方案。ClearWriteFreeze() 仅受控测试/隔离用，不是人工恢复指引。
//   3. 审计旁路闸：AppendEvent 取 auditGate 读锁；WithMaintenance 取 auditGate 写锁
//      （在 writeGate 之后），使维护期内直接 AppendEvent 等待维护结束，不再落入被恢复
//      覆盖的窗口；若维护以双失败冻结结束，等待的 AppendEvent 醒来后返回 ErrWritesFrozen。

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
)

// ErrWritesFrozen 表示写已冻结（恢复双失败后停写保全副本），需人工恢复。
var ErrWritesFrozen = errors.New("写已冻结（恢复失败后停写保全副本，需人工恢复）")

// restoreFromFailHook 仅供隔离测试注入「回滚再次 RestoreWith 失败」（C10 双故障）。
// 生产为 nil；测试通过 SetRestoreFromFailHookForTest 设置并在 defer 清空。
var (
	restoreHookMu       sync.RWMutex
	restoreFromFailHook func(path string) error
)

// SetRestoreFromFailHookForTest 供跨包测试注入 RestoreFrom 失败（验证双失败停写）。
func SetRestoreFromFailHookForTest(fn func(path string) error) {
	restoreHookMu.Lock()
	restoreFromFailHook = fn
	restoreHookMu.Unlock()
}

func restoreFromFailHookCheck(path string) error {
	restoreHookMu.RLock()
	fn := restoreFromFailHook
	restoreHookMu.RUnlock()
	if fn != nil {
		return fn(path)
	}
	return nil
}

// freezeFilePath 返回停写哨兵路径；内存库/空路径不落哨兵。
func freezeFilePath(path string) string {
	if path == "" || strings.HasPrefix(path, ":memory:") || strings.Contains(path, "mode=memory") {
		return ""
	}
	return path + ".write-frozen"
}

// checkWrite 是所有写入口的统一冻结检查；返回的 error 可 errors.Is(err, ErrWritesFrozen)。
func (d *DB) checkWrite() error {
	if d == nil || !d.frozen.Load() {
		return nil
	}
	reason := ""
	if v := d.freezeReason.Load(); v != nil {
		reason, _ = v.(string)
	}
	if reason == "" {
		return ErrWritesFrozen
	}
	return fmt.Errorf("%w（%s）", ErrWritesFrozen, reason)
}

// initFreezeSentinel 在 Open 时检测停写哨兵；存在则置冻结并返回 ErrWritesFrozen，
// 让服务拒绝启动/拒绝写库，保全现场等人工恢复。
func (d *DB) initFreezeSentinel() error {
	d.freezeFile = freezeFilePath(d.path)
	if d.freezeFile == "" {
		return nil
	}
	raw, err := os.ReadFile(d.freezeFile) //nolint:gosec // 受控路径：<db>.write-frozen，由本包冻结逻辑写出
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("读取停写哨兵失败（按冻结处理）：%w", err)
	}
	reason := strings.TrimSpace(string(raw))
	if reason == "" {
		reason = "恢复双失败后停写保全副本"
	}
	d.frozen.Store(true)
	d.freezeReason.Store(reason)
	return fmt.Errorf("%w：检测到停写哨兵 %s（%s）；人工恢复说明已暂停（默认 pre-restore 可能为加密封装，不能直接替库/删哨兵/解冻）；请保留现场与冻结，等待经复核的恢复方案（见 docs/R3-V4-CLOSURE.md）",
		ErrWritesFrozen, d.freezeFile, reason)
}

// FreezeWrites 冻结写并落哨兵（先置内存态，哨兵写失败也保持冻结；返回哨兵错误供日志）。
func (d *DB) FreezeWrites(reason string) error {
	if d == nil {
		return nil
	}
	reason = strings.TrimSpace(reason)
	if reason == "" {
		reason = "恢复双失败后停写保全副本"
	}
	d.frozen.Store(true)
	d.freezeReason.Store(reason)
	if d.freezeFile == "" {
		d.freezeFile = freezeFilePath(d.path)
	}
	if d.freezeFile == "" {
		return nil
	}
	if err := os.WriteFile(d.freezeFile, []byte(reason+"\n"), 0o600); err != nil {
		return fmt.Errorf("写停写哨兵失败（内存冻结仍生效）：%w", err)
	}
	return nil
}

// ClearWriteFreeze 清除写冻结并删哨兵：仅用于受控测试/隔离；不是人工恢复指引（C1
// R3-V4 复审后已暂停直接替库说明）；双失败现场不得直接调用它继续写。
func (d *DB) ClearWriteFreeze() error {
	if d == nil {
		return nil
	}
	d.frozen.Store(false)
	d.freezeReason.Store("")
	if d.freezeFile == "" {
		d.freezeFile = freezeFilePath(d.path)
	}
	if d.freezeFile == "" {
		return nil
	}
	if err := os.Remove(d.freezeFile); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("删除停写哨兵失败：%w", err)
	}
	return nil
}

// WritesFrozen 报告当前是否处于停写冻结。
func (d *DB) WritesFrozen() bool { return d != nil && d.frozen.Load() }

// WriteFreezeInfo 返回冻结状态与原因（供 health/state/日志/人工恢复使用）。
func (d *DB) WriteFreezeInfo() (bool, string) {
	if d == nil || !d.frozen.Load() {
		return false, ""
	}
	reason := ""
	if v := d.freezeReason.Load(); v != nil {
		reason, _ = v.(string)
	}
	return true, reason
}
