package backup

// R3-V6 / C27：最小离线恢复入口（`arbiter recover`）——隔离工作目录 + 文件身份分离 + 完整性。
//
// C1 R3-V5 复审 P1（重复操作/路径身份）：
//   - 每次运行**独占新建**工作目录（os.Mkdir；已存在即拒），不覆盖/不复用上次目录；
//   - 预置解密条件（恢复源副本、机器密钥）与本次新建写（候选库、pre-restore 快照、探针）
//     分区：input/（只读原件副本）、engine/（Manager DataDir：backups/ 与 backup-key.bin）、
//     candidate.db（默认在 work-dir 根，绝不在 input/ 或 engine/ 下）；
//   - 源、输入副本、engine 暂存、候选库全部以 O_EXCL 新建；不覆写已有文件；拒绝路径别名/
//     越界/已有文件/检查错误；原件只读并核对前后 SHA256；
//   - C1 R3-V5 复审 P2：候选交付前强制 `VerifyExpected(当前 schema)`（含 PRAGMA integrity_check）、
//     Load 业务状态可解码、审计链、期望任务 ID + 关键内容（标题）、状态写/审计写探针、关闭重开；
//     失败不返回可用候选、不宣布可切换。
//
// 不触碰原库/原哨兵/日志；失败保留独立 work-dir 现场；是否切换/解除冻结仍需用户/C1 另批。
// 口令只经内存/环境变量，不写日志/错误文本。

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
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
	From          string            // 要恢复的 pre-restore 文件路径（明文或加密；只读）
	WorkDir       string            // 必须不存在的新工作目录（本次运行独占；父目录须存在）
	Out           string            // 可选：候选库路径；必须在 WorkDir 内且不在 input/engine 下；默认 <work>/candidate.db
	KeyFile       string            // 可选：机器密钥文件（复制到 engine/backup-key.bin；原件只读）
	Passphrase    string            // 口令加密备份用
	ExpectTaskIDs []string          // 必须存在于候选库的任务 ID
	ExpectTitles  map[string]string // 任务 ID → 期望标题（关键内容；可选）
}

// RecoverResult 是成功后的核验摘要（可安全打印；不含口令/密钥）。
type RecoverResult struct {
	WorkDir       string   `json:"workDir"`
	Out           string   `json:"out"`
	From          string   `json:"from"`
	FromSHA256    string   `json:"fromSha256"`
	KeyFileSHA256 string   `json:"keyFileSha256,omitempty"`
	SchemaVersion int      `json:"schemaVersion"`
	Tasks         int      `json:"tasks"`
	Leases        int      `json:"leases"`
	AuditEvents   int      `json:"auditEvents"`
	IntegrityOK   bool     `json:"integrityOk"`
	AuditOK       bool     `json:"auditOk"`
	ExpectFound   []string `json:"expectFound,omitempty"`
	TitleChecks   int      `json:"titleChecks"`
	StateWriteOK  bool     `json:"stateWriteOk"`
	AuditProbeOK  bool     `json:"auditProbeOk"`
	ReopenOK      bool     `json:"reopenOk"`
	ProbeID       string   `json:"probeId"`
	BackupName    string   `json:"backupName"`
}

// checkPathIdentity 可注入（测试用）；生产为 pathIdentityIssue（reparse/symlink/fail-stop）。
var checkPathIdentity = pathIdentityIssue

func newProbeID() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("probe-%d", time.Now().UnixNano())
	}
	return "probe-" + hex.EncodeToString(b[:])
}

func fileSHA256(path string) (string, error) {
	raw, err := os.ReadFile(path) //nolint:gosec // 用户显式指定的恢复源/密钥路径
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}

// createExclusive 以 O_EXCL 新建文件（不覆盖已有文件/符号链接）。
func createExclusive(path string, raw []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if _, werr := f.Write(raw); werr != nil {
		_ = f.Close()
		return werr
	}
	if cerr := f.Close(); cerr != nil {
		return cerr
	}
	return nil
}

// sameOrWithinExisting 用 os.SameFile 沿 target 的祖先链比较真实目录身份：
// 能识别 8.3 短名、大小写/尾点别名、symlink/junction 导致的“同一目录”。
// target 可以尚不存在（新 work-dir）；从 target 向上找已存在的祖先。
func sameOrWithinExisting(dir, target string) bool {
	dfi, err := os.Stat(dir)
	if err != nil {
		return false
	}
	p := filepath.Clean(target)
	for {
		if fi, serr := os.Stat(p); serr == nil && os.SameFile(fi, dfi) {
			return true
		}
		parent := filepath.Dir(p)
		if parent == p {
			return false
		}
		p = parent
	}
}

// backupDataRoot 返回源目录祖先中最近的 `backups` 组件的父目录（数据根）；
// 源在 <data>\backups\ 或其任意更深子目录都返回 <data>。无 backups 组件返回 ""。
func backupDataRoot(fromDir string) string {
	p := filepath.Clean(fromDir)
	for {
		if strings.EqualFold(filepath.Base(p), BackupDirName) {
			return filepath.Dir(p)
		}
		parent := filepath.Dir(p)
		if parent == p {
			return ""
		}
		p = parent
	}
}

// within 判断 target 是否位于 base 之内（含等于）。
func within(base, target string) bool {
	rel, err := filepath.Rel(base, target)
	if err != nil {
		return false
	}
	if rel == "." {
		return true
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(os.PathSeparator)) && !filepath.IsAbs(rel)
}

// verifyCandidateState 对候选库做完整性/版本/业务状态/审计链/期望任务（ID+标题）核验。
func verifyCandidateState(db *store.DB, expectIDs []string, expectTitles map[string]string) (tasks, leases, audits int, titleChecks int, err error) {
	rep, verr := db.VerifyExpected(store.SchemaVersion)
	if verr != nil {
		return 0, 0, 0, 0, fmt.Errorf("完整性与结构核验失败：%w", verr)
	}
	if rep == nil || !rep.OK {
		if rep == nil {
			return 0, 0, 0, 0, fmt.Errorf("完整性与结构核验失败：无报告")
		}
		return 0, 0, 0, 0, fmt.Errorf("完整性与结构核验失败：%s", strings.Join(rep.Problems, "；"))
	}
	stored, serr := db.StoredSchemaVersion()
	if serr != nil {
		return 0, 0, 0, 0, fmt.Errorf("读取结构版本失败：%w", serr)
	}
	if stored != store.SchemaVersion {
		return 0, 0, 0, 0, fmt.Errorf("结构版本=%d，期望=%d", stored, store.SchemaVersion)
	}
	st, lerr := db.Load()
	if lerr != nil {
		return 0, 0, 0, 0, fmt.Errorf("业务状态解码失败：%w", lerr)
	}
	if ares, aerr := db.VerifyAuditChain(); aerr != nil {
		return 0, 0, 0, 0, fmt.Errorf("审计链核验失败：%w", aerr)
	} else if !ares.OK {
		return 0, 0, 0, 0, fmt.Errorf("审计链校验未通过：%s", ares.Reason)
	}
	byID := make(map[string]*core.Task, len(st.Tasks))
	for i := range st.Tasks {
		byID[st.Tasks[i].ID] = &st.Tasks[i]
	}
	seen := map[string]bool{}
	for _, id := range expectIDs {
		id = strings.TrimSpace(id)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		if _, ok := byID[id]; !ok {
			return 0, 0, 0, 0, fmt.Errorf("期望任务 %s 不在候选库中", id)
		}
	}
	for id, want := range expectTitles {
		id = strings.TrimSpace(id)
		want = strings.TrimSpace(want)
		if id == "" {
			continue
		}
		t := byID[id]
		if t == nil {
			return 0, 0, 0, 0, fmt.Errorf("期望任务 %s（关键内容）不在候选库中", id)
		}
		if strings.TrimSpace(t.Title) != want {
			return 0, 0, 0, 0, fmt.Errorf("任务 %s 关键内容（标题）不匹配", id)
		}
		titleChecks++
	}
	// R3-V7 C33：复用与在线 VerifyRestoredState 完全相同的业务关系检查（含合法归还租约）。
	if err := store.VerifyBusinessRelations(st); err != nil {
		return 0, 0, 0, 0, fmt.Errorf("业务关系核验失败：%w", err)
	}
	return len(st.Tasks), len(st.Leases), 0, titleChecks, nil
}

// RecoverIsolated 在独占工作目录中经受支持恢复路径还原 pre-restore 并做完整核验。
// 失败时保留 work-dir 现场供排障；原库/哨兵/既有副本不被修改。
func RecoverIsolated(opt RecoverOptions) (*RecoverResult, error) {
	from := strings.TrimSpace(opt.From)
	workRaw := strings.TrimSpace(opt.WorkDir)
	if from == "" || workRaw == "" {
		return nil, errors.New("recover: -from 与 -work-dir 必填（work-dir 必须是本次新建的独占目录）")
	}
	fromAbs, err := filepath.Abs(from)
	if err != nil {
		return nil, fmt.Errorf("recover: from 路径: %w", err)
	}
	fi, err := os.Lstat(fromAbs)
	if err != nil || !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("recover: 恢复源不存在或不是普通文件：%s", from)
	}
	fromDir := filepath.Dir(fromAbs)
	workAbs, err := filepath.Abs(workRaw)
	if err != nil {
		return nil, fmt.Errorf("recover: work-dir: %w", err)
	}
	if filepath.Clean(workAbs) == filepath.Clean(fromDir) || within(fromDir, workAbs) || sameOrWithinExisting(fromDir, workAbs) {
		return nil, errors.New("recover: -work-dir 不得等于/位于恢复源所在目录（须独立恢复目录，保护原现场；含路径别名）")
	}
	if within(workAbs, fromAbs) {
		return nil, errors.New("recover: 恢复源不得位于 -work-dir 内（work-dir 必须为本次新建）")
	}
	if _, lerr := os.Lstat(workAbs); lerr == nil {
		return nil, fmt.Errorf("recover: -work-dir 已存在，拒绝复用/覆盖：%s（请指定一个新目录）", workAbs)
	} else if !os.IsNotExist(lerr) {
		return nil, fmt.Errorf("recover: 检查 work-dir 失败：%w", lerr)
	}
	// R3-V7 C35：源位于数据根 backups 下（含 backups 的更深子目录）时，保护数据根（其父目录）
	// 不被 work-dir 写入；不能只排除源目录本身，也不能只看直接父目录名为 backups。
	if dataRoot := backupDataRoot(fromDir); dataRoot != "" {
		if within(dataRoot, workAbs) || sameOrWithinExisting(dataRoot, workAbs) {
			return nil, errors.New("recover: -work-dir 不得位于恢复源的数据根内（源在 backups 下，含更深子目录；须使用独立私有写区，保护数据根其他子目录）")
		}
	}
	// R3-V7 C35：work-dir 父链含 symlink/junction（reparse）或身份检查失败 → 身份不明即停，
	// 不凭字面父链判断；不要求调用方开启 symlink 权限。
	if bad, ierr := checkPathIdentity(filepath.Dir(workAbs)); ierr != nil || bad {
		if ierr != nil {
			return nil, fmt.Errorf("recover: -work-dir 父链身份无法确认（停止，不写入）：%w", ierr)
		}
		return nil, errors.New("recover: -work-dir 父链含符号链接/目录联接（身份不明；请使用独立私有写区，停止不写）")
	}
	if err := os.Mkdir(workAbs, 0o700); err != nil {
		return nil, fmt.Errorf("recover: 独占新建 work-dir 失败（父目录须存在且不能已存在）：%w", err)
	}
	inputDir := filepath.Join(workAbs, "input")
	engineDir := filepath.Join(workAbs, "engine")
	backupDir := filepath.Join(engineDir, BackupDirName)
	for _, d := range []string{inputDir, engineDir, backupDir} {
		if err := os.Mkdir(d, 0o700); err != nil {
			return nil, fmt.Errorf("recover: 新建隔离子目录失败（%s）：%w（work-dir 保留）", filepath.Base(d), err)
		}
	}
	// 候选库：默认 <work>/candidate.db；若指定，必须在 work-dir 内且不在 input/engine 下。
	outAbs := filepath.Join(workAbs, "candidate.db")
	if s := strings.TrimSpace(opt.Out); s != "" {
		o, aerr := filepath.Abs(s)
		if aerr != nil {
			return nil, fmt.Errorf("recover: out 路径: %w", aerr)
		}
		if !within(workAbs, o) || filepath.Clean(o) == filepath.Clean(workAbs) {
			return nil, fmt.Errorf("recover: -out 必须位于本次 work-dir 内（越界拒绝）：%s", o)
		}
		if within(inputDir, o) || within(engineDir, o) {
			return nil, errors.New("recover: -out 不得位于 input/ 或 engine/（预置源/暂存/密钥）下；请用 work-dir 根下的新文件名")
		}
		outAbs = o
	}
	if within(fromDir, outAbs) || filepath.Clean(outAbs) == filepath.Clean(fromAbs) {
		return nil, errors.New("recover: -out 不得位于恢复源所在目录/等于恢复源")
	}
	if _, lerr := os.Lstat(outAbs); lerr == nil {
		return nil, fmt.Errorf("recover: 候选库已存在，拒绝覆盖：%s", outAbs)
	} else if !os.IsNotExist(lerr) {
		return nil, fmt.Errorf("recover: 检查候选路径失败：%w", lerr)
	}
	// 原件只读摘要（前后核对）。
	fromBefore, err := fileSHA256(fromAbs)
	if err != nil {
		return nil, fmt.Errorf("recover: 读取恢复源失败：%w", err)
	}
	name := filepath.Base(fromAbs)
	if !ValidName(name) {
		return nil, fmt.Errorf("recover: 恢复源文件名不是受支持的 pre-restore/arbiter 名称：%s", name)
	}
	// 输入副本：O_EXCL；engine/backups 暂存：O_EXCL；均核对 SHA256。
	raw, err := os.ReadFile(fromAbs) //nolint:gosec // 用户显式指定的恢复源
	if err != nil {
		return nil, fmt.Errorf("recover: 读取恢复源失败：%w", err)
	}
	inputCopy := filepath.Join(inputDir, name)
	if err := createExclusive(inputCopy, raw); err != nil {
		return nil, fmt.Errorf("recover: 新建输入副本失败（不覆盖已有文件）：%w", err)
	}
	if sum, serr := fileSHA256(inputCopy); serr != nil || sum != fromBefore {
		return nil, fmt.Errorf("recover: 输入副本摘要不一致")
	}
	engineSource := filepath.Join(backupDir, name)
	if err := createExclusive(engineSource, raw); err != nil {
		return nil, fmt.Errorf("recover: 新建 engine 暂存失败（不覆盖已有文件）：%w", err)
	}
	if sum, serr := fileSHA256(engineSource); serr != nil || sum != fromBefore {
		return nil, fmt.Errorf("recover: engine 暂存摘要不一致")
	}
	// 机器密钥（可选）：O_EXCL 复制到 engine/backup-key.bin；原件只读并核对前后摘要。
	keyBefore := ""
	keyAbs := ""
	if kf := strings.TrimSpace(opt.KeyFile); kf != "" {
		ka, aerr := filepath.Abs(kf)
		if aerr != nil {
			return nil, fmt.Errorf("recover: key-file 路径: %w", aerr)
		}
		if within(workAbs, ka) || sameOrWithinExisting(workAbs, ka) {
			return nil, errors.New("recover: -key-file 不得位于 work-dir 内（密钥是预置输入，不是本次新建写）")
		}
		kfi, kerr := os.Lstat(ka)
		if kerr != nil || !kfi.Mode().IsRegular() {
			return nil, fmt.Errorf("recover: -key-file 不存在或不是普通文件：%s", kf)
		}
		kraw, rerr := os.ReadFile(ka) //nolint:gosec // 用户显式指定的机器密钥
		if rerr != nil {
			return nil, fmt.Errorf("recover: 读取 key-file 失败：%w", rerr)
		}
		keyBefore = sha256Hex(kraw)
		if err := createExclusive(filepath.Join(engineDir, "backup-key.bin"), kraw); err != nil {
			return nil, fmt.Errorf("recover: 复制机器密钥到隔离 engine 失败（不覆盖已有文件）：%w", err)
		}
		keyAbs = ka
	}
	// 候选库以 O_EXCL 占位（新空文件），再由 store.Open 初始化；不覆盖任何已有文件。
	if err := createExclusive(outAbs, nil); err != nil {
		return nil, fmt.Errorf("recover: 新建候选库文件失败（不覆盖已有文件）：%w", err)
	}
	db, err := store.Open(outAbs)
	if err != nil {
		return nil, fmt.Errorf("recover: 创建候选库失败（work-dir 保留）：%w", err)
	}
	defer func() { _ = db.Close() }()
	m := New(db, engineDir)
	preName, rerr := m.RestoreWith(name, opt.Passphrase)
	if rerr != nil {
		return nil, fmt.Errorf("recover: 经受支持恢复路径还原失败（候选库未完成；原现场未动；work-dir 保留）：%w", rerr)
	}
	if _, merr := db.MigrateTo(store.SchemaVersion); merr != nil {
		if _, rbErr := m.RestoreWith(preName, ""); rbErr != nil {
			return nil, fmt.Errorf("recover: 候选库迁移失败且回滚失败（原现场未动；work-dir 保留待查）：%v / rollback=%v", merr, rbErr)
		}
		return nil, fmt.Errorf("recover: 候选库迁移失败（已回滚候选；原现场未动；work-dir 保留）：%w", merr)
	}
	// P2-1：旧版（pre-T51）备份在候选库做幂等审计链补列/补链后再核验（与 Open 一致）。
	if aerr := db.MigrateAuditChainForRestore(); aerr != nil {
		return nil, fmt.Errorf("recover: 候选库审计链迁移失败（原现场未动；work-dir 保留）：%w", aerr)
	}
	res := &RecoverResult{
		WorkDir: workAbs, Out: outAbs, From: fromAbs, FromSHA256: fromBefore,
		KeyFileSHA256: keyBefore, BackupName: name,
		SchemaVersion: store.SchemaVersion,
	}
	// 交付前核验（完整性/版本/Load/审计链/期望 ID+标题）。
	tasks, leases, _, titleChecks, verr := verifyCandidateState(db, opt.ExpectTaskIDs, opt.ExpectTitles)
	if verr != nil {
		return nil, fmt.Errorf("recover: 候选库核验失败（原现场未动；work-dir 保留）：%w", verr)
	}
	res.Tasks, res.Leases, res.IntegrityOK, res.AuditOK, res.TitleChecks = tasks, leases, true, true, titleChecks
	// 写探针：状态写 + 审计写；随后审计链再核。
	if err := db.Update(func(*core.State) error { return nil }); err != nil {
		return nil, fmt.Errorf("recover: 候选库状态写探针失败：%w", err)
	}
	probeID := newProbeID()
	probeDetail := fmt.Sprintf(`{"probe":true,"probeId":%q}`, probeID)
	if err := db.AppendEvent("recovery_probe", "arbiter-recover", probeDetail, time.Now().Format("2006-01-02T15:04:05")); err != nil {
		return nil, fmt.Errorf("recover: 候选库审计写探针失败：%w", err)
	}
	res.ProbeID = probeID
	if ares, aerr := db.VerifyAuditChain(); aerr != nil || !ares.OK {
		return nil, fmt.Errorf("recover: 候选库写探针后审计链失败：%v %+v", aerr, ares)
	}
	res.StateWriteOK, res.AuditProbeOK = true, true
	// 关闭并重开候选库，验证探针持久与内容仍一致。
	if err := db.Close(); err != nil {
		return nil, fmt.Errorf("recover: 关闭候选库失败：%w", err)
	}
	db2, err := store.Open(outAbs)
	if err != nil {
		return nil, fmt.Errorf("recover: 重开候选库失败：%w", err)
	}
	tasks2, leases2, audits2, titleChecks2, verr2 := verifyCandidateState(db2, opt.ExpectTaskIDs, opt.ExpectTitles)
	if verr2 != nil {
		_ = db2.Close()
		return nil, fmt.Errorf("recover: 重开后候选库核验失败：%w", verr2)
	}
	ares2, aerr2 := db2.VerifyAuditChain()
	if aerr2 != nil || !ares2.OK {
		_ = db2.Close()
		return nil, fmt.Errorf("recover: 重开后审计链校验失败：%v %+v", aerr2, ares2)
	}
	audits2 = ares2.Total
	// 重开后的探针事件必须存在（持久性）。
	if evs, eerr := db2.RecentEvents(200); eerr != nil {
		_ = db2.Close()
		return nil, fmt.Errorf("recover: 重开后读取事件失败：%w", eerr)
	} else {
		foundProbe := false
		for _, e := range evs {
			if e.Kind == "recovery_probe" && strings.Contains(e.Detail, probeID) {
				foundProbe = true
				break
			}
		}
		if !foundProbe {
			_ = db2.Close()
			return nil, fmt.Errorf("recover: 重开后未找到本次恢复探针事件（probeId=%s；排除继承旧探针；持久性核验失败）", probeID)
		}
	}
	_ = db2.Close()
	if tasks2 < tasks || leases2 < leases {
		return nil, fmt.Errorf("recover: 重开后实体数减少（tasks %d→%d leases %d→%d）", tasks, tasks2, leases, leases2)
	}
	res.Tasks, res.Leases, res.AuditEvents, res.TitleChecks = tasks2, leases2, audits2, titleChecks2
	res.ReopenOK = true
	// 期望 ID 集合（供摘要）。
	for _, id := range opt.ExpectTaskIDs {
		if id = strings.TrimSpace(id); id != "" {
			res.ExpectFound = append(res.ExpectFound, id)
		}
	}
	// 原件/密钥前后摘要：任何变化都拒绝为可用候选（原现场必须不被修改）。
	if sum, serr := fileSHA256(fromAbs); serr != nil || sum != fromBefore {
		return nil, fmt.Errorf("recover: 恢复源在恢复期间发生变化（拒绝宣布可切换；work-dir 保留）")
	}
	if keyAbs != "" {
		if sum, serr := fileSHA256(keyAbs); serr != nil || sum != keyBefore {
			return nil, fmt.Errorf("recover: key-file 在恢复期间发生变化（拒绝宣布可切换；work-dir 保留）")
		}
	}
	return res, nil
}

func sha256Hex(raw []byte) string {
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}
