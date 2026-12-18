package backup

// R3-V5 / C21：最小离线恢复入口（`arbiter recover`）。
//
// 目的：C1 R3-V4 复审 §2.2 要求“只在独立位置用受支持的恢复路径生成候选库，检查完整性、
// 版本、关键记录及审计后再决定切换与解除冻结”。默认加密 pre-restore 不能按文件名直接替换
// 主库；隔离实例默认 aiAccessMode=readonly 也会挡住 POST /api/restore。本函数提供不依赖
// HTTP/不修改原现场的最小离线候选生成：
//   - 要求的输入：pre-restore 文件（明文或 ABK1；机器密钥加密时 <DataDir>\backup-key.bin
//     需已复制到隔离 DataDir；口令加密用 Passphrase）；
//   - 输出：一个**必须不存在**的新候选库路径（绝不覆盖原库/原主库）；
//   - 流程：复制 pre-restore 到 <DataDir>\backups → backup.Manager.RestoreWith（受支持路径：
//     格式识别/解密/schema 预检/事务替换）→ MigrateTo(当前 schema) → 校验实际库结构版本、
//     Load、审计链、指定任务 ID → 状态写 + 审计写探针 → 关闭重开再校验；
//   - 不触碰原库/哨兵/日志；失败返回 error（原现场不动）；是否切换/解除冻结仍需另行批准。
//
// 口令只经内存传递，不落日志/错误文本。

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/core"
	"github.com/wangzimu2007/task-arbiter/internal/store"
)

// RecoverOptions 是 RecoverIsolated 的输入。
type RecoverOptions struct {
	From          string   // 要恢复的 pre-restore 文件路径（明文或加密）
	Out           string   // 新候选库路径；必须不存在（不得等于 From/原库）
	DataDir       string   // 隔离数据目录（backups/ 与 backup-key.bin）；空则用 Out 所在目录
	Passphrase    string   // 口令加密备份用
	ExpectTaskIDs []string // 必须存在于候选库的任务 ID（可空）
}

// RecoverResult 是成功后的核验摘要（可安全打印；不含口令/密钥）。
type RecoverResult struct {
	Out            string   `json:"out"`
	From           string   `json:"from"`
	SchemaVersion  int      `json:"schemaVersion"`
	Tasks          int      `json:"tasks"`
	Leases         int      `json:"leases"`
	AuditEvents    int      `json:"auditEvents"`
	AuditOK        bool     `json:"auditOk"`
	ExpectFound    []string `json:"expectFound,omitempty"`
	StateWriteOK   bool     `json:"stateWriteOk"`
	AuditProbeOK   bool     `json:"auditProbeOk"`
	ReopenOK       bool     `json:"reopenOk"`
	BackupName     string   `json:"backupName"`
	PreservedOther string   `json:"note,omitempty"`
}

// RecoverIsolated 在新候选库中经受支持恢复路径还原 pre-restore 并做完整核验。
func RecoverIsolated(opt RecoverOptions) (*RecoverResult, error) {
	from := strings.TrimSpace(opt.From)
	out := strings.TrimSpace(opt.Out)
	if from == "" || out == "" {
		return nil, errors.New("recover: -from 与 -out 必填")
	}
	fromAbs, err := filepath.Abs(from)
	if err != nil {
		return nil, fmt.Errorf("recover: from 路径: %w", err)
	}
	outAbs, err := filepath.Abs(out)
	if err != nil {
		return nil, fmt.Errorf("recover: out 路径: %w", err)
	}
	if fromAbs == outAbs {
		return nil, errors.New("recover: -out 不得等于 -from（候选库必须是新文件，不得覆盖恢复源）")
	}
	fi, err := os.Stat(fromAbs)
	if err != nil || fi.IsDir() {
		return nil, fmt.Errorf("recover: 恢复源不存在或不是文件：%s", from)
	}
	if _, err := os.Stat(outAbs); err == nil {
		return nil, fmt.Errorf("recover: 候选库路径已存在，拒绝覆盖：%s（请指定一个新路径）", outAbs)
	} else if !os.IsNotExist(err) {
		return nil, fmt.Errorf("recover: 检查候选路径失败：%w", err)
	}
	dataDir := strings.TrimSpace(opt.DataDir)
	if dataDir == "" {
		dataDir = filepath.Dir(outAbs)
	}
	dataDirAbs, err := filepath.Abs(dataDir)
	if err != nil {
		return nil, fmt.Errorf("recover: data-dir: %w", err)
	}
	// 护栏（verifier 低风险注记）：-data-dir 必须独立于原现场；否则会往原数据目录写备份/密钥/快照。
	if filepath.Clean(dataDirAbs) == filepath.Clean(filepath.Dir(fromAbs)) {
		return nil, errors.New("recover: -data-dir 不得等于恢复源所在目录（须使用独立恢复目录，保护原现场）")
	}
	if _, err := os.Stat(filepath.Join(dataDirAbs, "arbiter.db")); err == nil {
		return nil, fmt.Errorf("recover: -data-dir 含 arbiter.db（疑似生产/原现场数据目录），拒绝；请指定独立恢复目录：%s", dataDirAbs)
	}
	if _, err := os.Stat(filepath.Join(dataDirAbs, "arbiter.db.write-frozen")); err == nil {
		return nil, fmt.Errorf("recover: -data-dir 含停写哨兵（疑似原现场），拒绝；请指定独立恢复目录：%s", dataDirAbs)
	}
	backupDir := filepath.Join(dataDirAbs, BackupDirName)
	if err := os.MkdirAll(backupDir, 0o750); err != nil {
		return nil, fmt.Errorf("recover: 创建隔离 backups 目录失败：%w", err)
	}
	if err := os.MkdirAll(filepath.Dir(outAbs), 0o750); err != nil {
		return nil, fmt.Errorf("recover: 创建候选库目录失败：%w", err)
	}
	// 把恢复源复制进隔离 backups（Manager.RestoreWith 只认 BackupDir 内的名字）。
	name := filepath.Base(fromAbs)
	if !ValidName(name) {
		return nil, fmt.Errorf("recover: 恢复源文件名不是受支持的 pre-restore/arbiter 名称：%s", name)
	}
	dest := filepath.Join(backupDir, name)
	if filepath.Clean(fromAbs) != filepath.Clean(dest) {
		raw, rerr := os.ReadFile(fromAbs) //nolint:gosec // 用户显式指定的恢复源路径
		if rerr != nil {
			return nil, fmt.Errorf("recover: 读取恢复源失败：%w", rerr)
		}
		if werr := os.WriteFile(dest, raw, 0o600); werr != nil {
			return nil, fmt.Errorf("recover: 写入隔离 backups 失败：%w", werr)
		}
	}
	// 机器密钥加密：要求隔离 DataDir 已有 backup-key.bin（不从生产自动复制/不绕过密钥边界；
	// 缺失/口令错误由 RestoreWith 明确报错）。

	db, err := store.Open(outAbs)
	if err != nil {
		return nil, fmt.Errorf("recover: 创建候选库失败：%w", err)
	}
	// 失败时候选库/中间文件可能保留在独立目录供排障；原现场不受影响；重试请换新 -out。
	defer func() { _ = db.Close() }()
	m := New(db, dataDirAbs)
	preName, rerr := m.RestoreWith(name, opt.Passphrase)
	if rerr != nil {
		return nil, fmt.Errorf("recover: 经受支持恢复路径还原失败（候选库未完成；原现场未动）：%w", rerr)
	}
	if _, merr := db.MigrateTo(store.SchemaVersion); merr != nil {
		// 候选库迁移失败：不返回可用候选；尽量回滚到空候选并报告（原现场不受影响）。
		if _, rbErr := m.RestoreWith(preName, ""); rbErr != nil {
			return nil, fmt.Errorf("recover: 候选库迁移失败且回滚失败（原现场未动；候选/备份保留待查）：%v / rollback=%v", merr, rbErr)
		}
		return nil, fmt.Errorf("recover: 候选库迁移失败（已回滚候选；原现场未动）：%w", merr)
	}
	// 真实库结构版本（不是 Load 里恒定的 StateVersion）。
	stored, err := db.StoredSchemaVersion()
	if err != nil {
		return nil, fmt.Errorf("recover: 读取候选库结构版本失败：%w", err)
	}
	if stored != store.SchemaVersion {
		return nil, fmt.Errorf("recover: 候选库结构版本=%d，期望=%d；拒绝作为候选", stored, store.SchemaVersion)
	}
	st, err := db.Load()
	if err != nil {
		return nil, fmt.Errorf("recover: 读取候选库状态失败：%w", err)
	}
	audit1, err := db.VerifyAuditChain()
	if err != nil || !audit1.OK {
		return nil, fmt.Errorf("recover: 候选库审计链校验失败：%v %+v", err, audit1)
	}
	res := &RecoverResult{
		Out: outAbs, From: fromAbs, SchemaVersion: stored,
		Tasks: len(st.Tasks), Leases: len(st.Leases), AuditEvents: audit1.Total, AuditOK: audit1.OK,
		BackupName: name,
	}
	for _, id := range opt.ExpectTaskIDs {
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		found := false
		for i := range st.Tasks {
			if st.Tasks[i].ID == id {
				found = true
				break
			}
		}
		if !found {
			return nil, fmt.Errorf("recover: 期望任务 %s 不在候选库中（不切换/不解除原冻结）", id)
		}
		res.ExpectFound = append(res.ExpectFound, id)
	}
	// 写探针：状态写（同值保存）+ 审计事件；证明候选库可写且审计链继续成立。
	if err := db.Update(func(*core.State) error { return nil }); err != nil {
		return nil, fmt.Errorf("recover: 候选库状态写探针失败：%w", err)
	}
	if err := db.AppendEvent("recovery_probe", "arbiter-recover", `{"probe":true}`, time.Now().Format("2006-01-02T15:04:05")); err != nil {
		return nil, fmt.Errorf("recover: 候选库审计写探针失败：%w", err)
	}
	audit2, err := db.VerifyAuditChain()
	if err != nil || !audit2.OK {
		return nil, fmt.Errorf("recover: 候选库写探针后审计链失败：%v %+v", err, audit2)
	}
	res.StateWriteOK = true
	res.AuditProbeOK = true
	// 关闭并重开候选库（独立验证重启后仍可用）。
	if err := db.Close(); err != nil {
		return nil, fmt.Errorf("recover: 关闭候选库失败：%w", err)
	}
	db2, err := store.Open(outAbs)
	if err != nil {
		return nil, fmt.Errorf("recover: 重开候选库失败：%w", err)
	}
	stored2, err := db2.StoredSchemaVersion()
	if err != nil || stored2 != store.SchemaVersion {
		_ = db2.Close()
		return nil, fmt.Errorf("recover: 重开后结构版本校验失败：stored=%d err=%v", stored2, err)
	}
	st2, err := db2.Load()
	if err != nil {
		_ = db2.Close()
		return nil, fmt.Errorf("recover: 重开后读取状态失败：%w", err)
	}
	audit3, err := db2.VerifyAuditChain()
	_ = db2.Close()
	if err != nil || !audit3.OK {
		return nil, fmt.Errorf("recover: 重开后审计链校验失败：%v %+v", err, audit3)
	}
	if len(st2.Tasks) < len(st.Tasks) {
		return nil, fmt.Errorf("recover: 重开后任务数减少（%d → %d）", len(st.Tasks), len(st2.Tasks))
	}
	res.ReopenOK = true
	res.AuditEvents = audit3.Total
	return res, nil
}
