package store

// R3-V5 / C1 R3-V4 复审 §2 C10：恢复失败→冻结时序、持久维护标志、哨兵/解除失败与审计旁路。
//
// 关键改动（相对 R3-V4）：
//  1. 维护期开始（替换前）就建立持久冻结：`WithMaintenance` 持锁后，handleRestore 调用
//     `BeginMaintenanceFreeze`，先置内存冻结并写 `<db>.write-frozen`；写失败则不进行替换。
//     内部 `RestoreFrom/MigrateTo` 因 `maintenanceActive` 放行；其他写/直接 AppendEvent 在
//     `writeGate`/`auditGate` 上等待（检查放在拿锁之后），成功恢复/回滚时在锁内解除冻结，
//     等待者随后各生效一次；双失败则保持冻结，等待者醒来全部被拒，不存在“解锁后才冻结”的窗口。
//  2. 失败审计不阻塞停写：双失败时在维护锁内用 `AppendEventUnderMaintenance`（跳过 auditGate，
//     只取 auditMu）写 `backup_restore_migration_failed`；另落独立故障记录
//     `<db>.restore-failure.json`。审计写失败/文件写失败都继续冻结。
//  3. 失败与解除：`ClearWriteFreeze`/`EndMaintenanceFreeze` 先删哨兵、删除成功后才清内存冻结；
//     删除失败保持冻结。`Open` 在 sql.Open/PRAGMA 之前检查哨兵，存在即拒绝写启动。
//  4. 人工恢复说明已暂停（C1 R3-V4 复审）：默认 pre-restore 可能是加密封装（ABK1），
//     不能按文件名直接替换主库、删哨兵/日志或解冻；恢复须在独立副本用受支持路径核验后再决定
//     是否切换（见 docs/R3-V5-RECOVERY.md）。ClearWriteFreeze 仅受控测试/隔离用。
//
// 边界（不冒称）：单进程/单写者；未证明跨进程、所有读、审计与事件表替换的完全原子性；
// 不注入生产故障。

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"
)

// ErrWritesFrozen 表示写已冻结（恢复流程/双失败后停写保全副本），需按恢复流程处理。
var ErrWritesFrozen = errors.New("写已冻结（恢复失败后停写保全副本，需人工恢复）")

// ---------- 隔离测试钩子（生产 nil） ----------

var (
	testHookMu sync.RWMutex

	restoreFromFailHook           func(path string) error
	restorePreFreezeSyncHook      func()
	freezeMarkerFailHook          error
	freezeMarkerRemoveFailHook    error
	auditUnderMaintenanceFailHook error
)

// SetRestoreFromFailHookForTest 注入 RestoreFrom 失败（验证双失败停写）。
func SetRestoreFromFailHookForTest(fn func(path string) error) {
	testHookMu.Lock()
	restoreFromFailHook = fn
	testHookMu.Unlock()
}

func restoreFromFailHookCheck(path string) error {
	testHookMu.RLock()
	fn := restoreFromFailHook
	testHookMu.RUnlock()
	if fn != nil {
		return fn(path)
	}
	return nil
}

// SetRestorePreFreezeSyncHookForTest 在 handleRestore 进入维护期、尚未开始冻结/替换时调用；
// 测试用它排队审批/取租/直接审计/第二次维护，验证“解锁前冻结”时序（C1 §4 序 1）。
func SetRestorePreFreezeSyncHookForTest(fn func()) {
	testHookMu.Lock()
	restorePreFreezeSyncHook = fn
	testHookMu.Unlock()
}

// RunRestorePreFreezeSyncHook 由恢复处理器在维护锁内、冻结前调用（仅测试钩子）。
func RunRestorePreFreezeSyncHook() {
	testHookMu.RLock()
	fn := restorePreFreezeSyncHook
	testHookMu.RUnlock()
	if fn != nil {
		fn()
	}
}

// SetFreezeMarkerFailHookForTest 模拟持久冻结哨兵创建失败（C1 §4 序 2）。
func SetFreezeMarkerFailHookForTest(err error) {
	testHookMu.Lock()
	freezeMarkerFailHook = err
	testHookMu.Unlock()
}

func freezeMarkerFailHookCheck() error {
	testHookMu.RLock()
	err := freezeMarkerFailHook
	testHookMu.RUnlock()
	return err
}

// SetFreezeMarkerRemoveFailHookForTest 模拟解除失败/删除哨兵失败（C1 §4 序 2）。
func SetFreezeMarkerRemoveFailHookForTest(err error) {
	testHookMu.Lock()
	freezeMarkerRemoveFailHook = err
	testHookMu.Unlock()
}

func freezeMarkerRemoveFailHookCheck() error {
	testHookMu.RLock()
	err := freezeMarkerRemoveFailHook
	testHookMu.RUnlock()
	return err
}

// SetAuditUnderMaintenanceFailHookForTest 模拟维护内失败审计写失败（C1 §4 序 2）。
func SetAuditUnderMaintenanceFailHookForTest(err error) {
	testHookMu.Lock()
	auditUnderMaintenanceFailHook = err
	testHookMu.Unlock()
}

// ---------- 路径/检查 ----------

// isMemoryPath 按**明确的打开写法**判内存库，不按路径子串（R3-V6 C28 / C1 P2）：
//   - 仅 `:memory:`、`file::memory:`（可带 ?cache=...）、或 `file:` URI 且 query 显式含
//     `mode=memory` 才视为内存库；
//   - 普通磁盘路径（哪怕目录名含 "mode=memory"）一律按持久库处理，必须落哨兵/重启预检。
func isMemoryPath(path string) bool {
	p := strings.TrimSpace(path)
	if p == ":memory:" {
		return true
	}
	if !strings.HasPrefix(p, "file:") {
		return false
	}
	rest := strings.TrimPrefix(p, "file:")
	if strings.HasPrefix(rest, ":memory:") {
		return true
	}
	if i := strings.Index(rest, "?"); i >= 0 {
		query := rest[i+1:]
		for _, part := range strings.Split(query, "&") {
			if strings.EqualFold(part, "mode=memory") {
				return true
			}
		}
	}
	return false
}

// freezeFilePath 返回停写哨兵路径；内存库/空路径不落哨兵。
func freezeFilePath(path string) string {
	if path == "" || isMemoryPath(path) {
		return ""
	}
	return path + ".write-frozen"
}

// precheckFreezeMarker 在 Open 打开 SQLite / 执行 PRAGMA 之前检查哨兵（C1 §2.3）。
func precheckFreezeMarker(path string) error {
	f := freezeFilePath(path)
	if f == "" {
		return nil
	}
	raw, err := os.ReadFile(f) //nolint:gosec // 受控路径：<db>.write-frozen
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("%w：读取停写哨兵失败（按冻结处理）：%v", ErrWritesFrozen, err)
	}
	reason := strings.TrimSpace(string(raw))
	if reason == "" {
		reason = "恢复失败后停写保全副本"
	}
	return fmt.Errorf("%w：检测到停写哨兵 %s（%s）；人工恢复说明已暂停（默认 pre-restore 可能加密，不能直接替库/删哨兵/解冻）；请保留现场与冻结，等待经复核的恢复方案（见 docs/R3-V5-RECOVERY.md）",
		ErrWritesFrozen, f, reason)
}

// checkWrite 是所有写入口的统一冻结检查；返回 error 可 errors.Is(err, ErrWritesFrozen)。
// 维护期内（maintenanceActive）放行内部 RestoreFrom/MigrateTo；排队的外部写已被
// writeGate/auditGate 挡住，不会进入这里。
func (d *DB) checkWrite() error {
	if d == nil || !d.frozen.Load() {
		return nil
	}
	if d.maintenanceActive.Load() {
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

// initFreezeSentinel 在 Open 后复检哨兵（precheckFreezeMarker 已先检查；此处兜底）。
func (d *DB) initFreezeSentinel() error {
	d.freezeFile = freezeFilePath(d.path)
	if d.freezeFile == "" {
		return nil
	}
	raw, err := os.ReadFile(d.freezeFile) //nolint:gosec // 受控路径
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("读取停写哨兵失败（按冻结处理）：%w", err)
	}
	reason := strings.TrimSpace(string(raw))
	if reason == "" {
		reason = "恢复失败后停写保全副本"
	}
	d.frozen.Store(true)
	d.freezeReason.Store(reason)
	return fmt.Errorf("%w：检测到停写哨兵 %s（%s）；人工恢复说明已暂停（默认 pre-restore 可能加密，不能直接替库/删哨兵/解冻）；请保留现场与冻结，等待经复核的恢复方案（见 docs/R3-V5-RECOVERY.md）",
		ErrWritesFrozen, d.freezeFile, reason)
}

// FreezeWrites 置内存冻结并写哨兵；即使哨兵写失败也保持内存冻结（并记录持久化错误）。
func (d *DB) FreezeWrites(reason string) error {
	if d == nil {
		return nil
	}
	reason = strings.TrimSpace(reason)
	if reason == "" {
		reason = "恢复失败后停写保全副本"
	}
	d.frozen.Store(true)
	d.freezeReason.Store(reason)
	if d.freezeFile == "" {
		d.freezeFile = freezeFilePath(d.path)
	}
	if err := freezeMarkerFailHookCheck(); err != nil {
		d.freezePersistErr.Store(err.Error())
		return fmt.Errorf("写停写哨兵失败（内存冻结仍生效）：%w", err)
	}
	if d.freezeFile == "" {
		d.freezePersistErr.Store("")
		return nil
	}
	if err := os.WriteFile(d.freezeFile, []byte(reason+"\n"), 0o600); err != nil {
		d.freezePersistErr.Store(err.Error())
		return fmt.Errorf("写停写哨兵失败（内存冻结仍生效）：%w", err)
	}
	d.freezePersistErr.Store("")
	return nil
}

// BeginMaintenanceFreeze 必须在 WithMaintenance 持锁期间调用：替换前先建立持久冻结。
// 失败时内存冻结仍生效、哨兵可能缺失（重启保护未确认）；调用方不得继续替换。
func (d *DB) BeginMaintenanceFreeze(reason string) error {
	if d == nil {
		return errors.New("数据库为空")
	}
	if !d.maintenanceActive.Load() {
		return errors.New("BeginMaintenanceFreeze 必须在维护期内调用")
	}
	return d.FreezeWrites(reason)
}

// EndMaintenanceFreeze 必须在 WithMaintenance 持锁期间调用：仅在恢复/回滚成功并核验后解除。
// 先删哨兵，删除成功后才清内存冻结；删除失败保持冻结并返回错误。
func (d *DB) EndMaintenanceFreeze() error {
	if d == nil {
		return errors.New("数据库为空")
	}
	if !d.maintenanceActive.Load() {
		return errors.New("EndMaintenanceFreeze 必须在维护期内调用")
	}
	return d.clearFreezeLocked()
}

// ClearWriteFreeze 仅受控测试/隔离用；不是人工恢复指引（直接替库说明已暂停）。
// 先删哨兵，删除成功后才清内存冻结。
func (d *DB) ClearWriteFreeze() error {
	if d == nil {
		return nil
	}
	return d.clearFreezeLocked()
}

func (d *DB) clearFreezeLocked() error {
	if d.freezeFile == "" {
		d.freezeFile = freezeFilePath(d.path)
	}
	if err := freezeMarkerRemoveFailHookCheck(); err != nil {
		d.freezePersistErr.Store(err.Error())
		return fmt.Errorf("删除停写哨兵失败（保持冻结）：%w", err)
	}
	if d.freezeFile != "" {
		if err := os.Remove(d.freezeFile); err != nil && !os.IsNotExist(err) {
			d.freezePersistErr.Store(err.Error())
			return fmt.Errorf("删除停写哨兵失败（保持冻结）：%w", err)
		}
	}
	d.frozen.Store(false)
	d.freezeReason.Store("")
	d.freezePersistErr.Store("")
	return nil
}

// WritesFrozen 报告当前是否处于停写冻结。
func (d *DB) WritesFrozen() bool { return d != nil && d.frozen.Load() }

// WriteFreezeInfo 返回冻结状态与原因（供 health/state/日志/恢复响应使用）。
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

// RestartProtected 报告重启保护是否成立（冻结哨兵文件实际存在）。
// 仅内存冻结（哨兵写失败）时为 false → 响应/health 显示“当前进程已停写，重启保护未确认”。
func (d *DB) RestartProtected() bool {
	if d == nil || !d.frozen.Load() {
		return false
	}
	if d.freezeFile == "" {
		d.freezeFile = freezeFilePath(d.path)
	}
	if d.freezeFile == "" {
		return false
	}
	_, err := os.Stat(d.freezeFile)
	return err == nil
}

// FreezePersistenceError 返回最近一次哨兵写/删/解除失败的错误文本（空=无）。
func (d *DB) FreezePersistenceError() string {
	if d == nil {
		return ""
	}
	if v := d.freezePersistErr.Load(); v != nil {
		s, _ := v.(string)
		return s
	}
	return ""
}

// WriteFaultRecord 写独立故障记录（不依赖 SQLite/审计；双失败审计写失败时的可追溯证据）。
func (d *DB) WriteFaultRecord(kind string, detail map[string]any) (string, error) {
	if d == nil || d.path == "" {
		return "", errors.New("数据库路径为空")
	}
	path := d.path + ".restore-failure.json"
	payload := map[string]any{
		"at":     time.Now().Format(time.RFC3339),
		"kind":   kind,
		"detail": detail,
	}
	raw, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		return "", err
	}
	if err := os.WriteFile(path, append(raw, '\n'), 0o600); err != nil {
		return "", err
	}
	return path, nil
}

// AppendEventUnderMaintenance 在维护期内安全追加失败审计（调用方已持 writeGate+auditGate
// 写锁，不能再用 AppendEvent——会自等 auditGate）。绕过 auditGate，但仍受 auditMu 保护；
// 不检查冻结（失败审计需在冻结前/冻结中尽量落盘）；失败由调用方记录并由故障文件兜底。
func (d *DB) AppendEventUnderMaintenance(kind, actor, detail, at string) error {
	if d == nil {
		return errors.New("数据库为空")
	}
	if !d.maintenanceActive.Load() {
		return errors.New("AppendEventUnderMaintenance 必须在维护期内调用")
	}
	testHookMu.RLock()
	hooked := auditUnderMaintenanceFailHook
	testHookMu.RUnlock()
	if hooked != nil {
		return hooked
	}
	d.auditMu.Lock()
	defer d.auditMu.Unlock()
	_, err := d.appendEventLocked(kind, actor, detail, at)
	return err
}
