// Package backup 负责数据库的定时快照、滚动保留、一键恢复与全量导出（T32）。
//
// 与 store 的分工：
//   - store 提供「一致性快照（VACUUM INTO）」与「ATTACH 事务恢复」两个 SQL 原语；
//   - 本包负责文件布局（<数据目录>\backups、<数据目录>\exports）、命名、滚动保留、
//     恢复前自动备份、导出 zip 打包，以及「到点才拍」（Auto/RunOnce）的自动快照动作；
//     定时循环与失败审计/通知在 internal/apibase（T59）。
//
// 落盘约定（数据目录 = 服务端的 -workdir / ARBITER_DATA_DIR，不写死）：
//
//	<数据目录>\backups\arbiter-YYYYMMDD-HHmmss.db        自动/手动快照
//	<数据目录>\backups\pre-restore-YYYYMMDD-HHmmss.db    每次恢复前自动生成
//	<数据目录>\exports\arbiter-export-YYYYMMDD-HHmmss.zip 全量导出
//
// 安全边界：滚动保留**只删** backups 目录下匹配 `arbiter-<时间戳>.db` 的文件，
// 绝不删用户放在同一个目录里的其它文件；恢复只接受本目录里、名字合法的备份。
package backup

import (
	"archive/zip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/core"
	"github.com/wangzimu2007/task-arbiter/internal/store"
)

const (
	// BackupDirName 是快照目录名（相对数据目录）。
	BackupDirName = "backups"
	// ExportDirName 是导出目录名（相对数据目录）。
	ExportDirName = "exports"

	// AutoPrefix 是自动/手动快照的文件名前缀；滚动保留只认它。
	AutoPrefix = "arbiter-"
	// PreRestorePrefix 是「恢复前自动备份」的前缀；不在滚动删除范围内。
	PreRestorePrefix = "pre-restore-"
	// ExportPrefix 是导出 zip 的文件名前缀。
	ExportPrefix = "arbiter-export-"

	// nameTimeLayout 是文件名里的时间戳格式（本地时间）。
	nameTimeLayout = "20060102-150405"
	// apiTimeLayout 是返回给 API/前端的创建时间格式，与 core.Time.Format 一致。
	apiTimeLayout = "2006-01-02T15:04:05"

	// maxExportEvents 是导出 events.json 时最多带多少条审计事件。
	maxExportEvents = 1000
)

// ErrNotFound 表示请求的备份文件不存在（API 层映射成 404）。
var ErrNotFound = errors.New("备份不存在")

// ErrInvalidName 表示备份名不合法（路径穿越 / 不是本功能生成的命名）。
var ErrInvalidName = errors.New("备份名不合法")

// ErrUnsupportedVersion 表示备份的 schema 版本高于当前程序支持；恢复应在替换主库前拒绝。
var ErrUnsupportedVersion = errors.New("备份版本高于当前程序支持")

// UnsupportedVersionError 携带备份/当前 schema 版本，供 API 明确返回（R2-08 / R3-V1 C2）。
type UnsupportedVersionError struct {
	Backup  int
	Current int
}

func (e *UnsupportedVersionError) Error() string {
	return fmt.Sprintf("备份 schema v%d 高于当前程序支持的 v%d：请先升级程序；本次未做任何修改（主库未变）", e.Backup, e.Current)
}

func (e *UnsupportedVersionError) Unwrap() error { return ErrUnsupportedVersion }

// backupNameRe 匹配本功能生成的所有快照文件名（arbiter-/pre-restore- + 时间戳，
// 同一秒多次备份会带 -2/-3 后缀）。
var backupNameRe = regexp.MustCompile(`^(?:arbiter|pre-restore)-\d{8}-\d{6}(?:-\d+)?\.db$`)

// autoNameRe 只匹配会被滚动保留管理的自动/手动快照。
var autoNameRe = regexp.MustCompile(`^arbiter-\d{8}-\d{6}(?:-\d+)?\.db$`)

// nameTimeRe 提取文件名里的时间戳（arbiter 与 pre-restore 共用）。
var nameTimeRe = regexp.MustCompile(`^(?:arbiter|pre-restore)-(\d{8}-\d{6})(?:-\d+)?\.db$`)

// Manager 是备份功能的依赖容器：库 + 数据目录 + 可注入时钟（测试用）。
type Manager struct {
	DB      *store.DB
	DataDir string
	// Now 是时钟注入点；nil = time.Now。
	Now func() time.Time

	// mu 只保护 last（上一次自动备份检查的结果），与文件操作无关。
	mu   sync.Mutex
	last *Result

	// statsMu 只保护进程内备份计数（T71，见 Stats），与文件操作无关。
	statsMu sync.Mutex
	stats   Stats

	// keyMu 只保护机器备份密钥的「读/首次创建」（T50，见 keyfile.go）。
	keyMu sync.Mutex
}

// New 创建 Manager。dataDir 为空时跟随数据库所在目录（单测/嵌入式场景）。
func New(db *store.DB, dataDir string) *Manager {
	return &Manager{DB: db, DataDir: dataDir}
}

func (m *Manager) now() time.Time {
	if m.Now != nil {
		return m.Now()
	}
	return time.Now()
}

// dataDir 返回运行时文件落点：显式 DataDir 优先，否则用库文件所在目录。
func (m *Manager) dataDir() string {
	if d := strings.TrimSpace(m.DataDir); d != "" {
		return d
	}
	if m.DB != nil {
		if p := strings.TrimSpace(m.DB.Path()); p != "" {
			return filepath.Dir(p)
		}
	}
	return "."
}

// BackupDir 返回快照目录（可能尚不存在）。
func (m *Manager) BackupDir() string { return filepath.Join(m.dataDir(), BackupDirName) }

// ExportDir 返回导出目录（可能尚不存在）。
func (m *Manager) ExportDir() string { return filepath.Join(m.dataDir(), ExportDirName) }

// Info 是单份快照的完整信息（POST /api/backup 的返回体用它，含绝对路径）。
type Info struct {
	Name      string `json:"name"`
	Path      string `json:"path"`
	Size      int64  `json:"size"`
	CreatedAt string `json:"createdAt"`
	// Encrypted 表示这份快照是否加密（T50：ABK1 封装；明文旧备份为 false）。
	Encrypted bool `json:"encrypted"`
}

// Item 是列表项（GET /api/backups）：**不含绝对路径**，避免把主机目录结构发给局域网客户端。
type Item struct {
	Name      string `json:"name"`
	Size      int64  `json:"size"`
	CreatedAt string `json:"createdAt"`
	// Encrypted 表示该快照是否加密（列表按文件头 magic 探测，真值）。
	Encrypted bool `json:"encrypted"`
}

// ExportInfo 是导出结果的描述。
type ExportInfo struct {
	Name      string `json:"name"`
	Path      string `json:"path"`
	Size      int64  `json:"size"`
	CreatedAt string `json:"createdAt"`
	// Encrypted 表示导出 zip 是否加密（ABK1 封装；需先解密再解压）。
	Encrypted bool `json:"encrypted"`
}

// Result 是一次自动备份检查的结果（T59：/api/state.backupAuto 与调度循环共用）。
//
// OK/Created/Skipped 的关系：
//   - OK=true, Created=true：本次真的拍了一份快照；
//   - OK=true, Skipped=true：未到 interval / 定时备份关闭，本次没拍（正常）；
//   - OK=false, Created=false：检查或拍摄失败，Error 是脱敏摘要；
//   - **OK=false, Created=true**：快照已拍成，但拍完的滚动清理失败（Error 单列）——
//     不能把这种情况误报成「没拍成」。
type Result struct {
	// At 是本次检查时间（来自注入时钟，测试可断言）。
	At time.Time `json:"at"`
	// OK 表示本次检查没有出错（含滚动清理失败 → false）。
	OK bool `json:"ok"`
	// Created 表示本次真的生成了快照（即使随后滚动清理失败也为 true）。
	Created bool `json:"created"`
	// Skipped 表示因为未到间隔/定时关闭而跳过。
	Skipped bool `json:"skipped"`
	// Name / Size 是本次快照（Created=true 时有效）。
	Name string `json:"name,omitempty"`
	Size int64  `json:"size,omitempty"`
	// Retention 是本次生效的保留份数。
	Retention int `json:"retention,omitempty"`
	// Error 是脱敏后的失败摘要（空=成功）。
	Error string `json:"error,omitempty"`
	// Encrypted 表示本次快照是否加密（Created=true 时有效）。
	Encrypted bool `json:"encrypted"`
}

// Snapshot 立即生成一份一致性快照，返回文件名 / 路径 / 大小 / 创建时间。
//
// T50：是否加密由 settings.backupEncrypted 决定（默认开，机器密钥）；旧明文备份
// 仍可照常恢复。需要强制口令加密时用 SnapshotWith。
// T71：成功/失败都会累加进程内计数（GET /api/metrics 的 counters.backup），
// 失败原因仍由返回值/审计事件表达，计数器本身不含路径与错误文本。
func (m *Manager) Snapshot() (Info, error) {
	return m.SnapshotWith(EncryptOptions{})
}

// SnapshotWith 生成快照，opts.Passphrase 非空时强制口令加密（跨机恢复用，T50）。
//
// T71 计数口径：与 Snapshot 完全相同（每次快照尝试成功/失败各累加一次）；
// 恢复前的 pre-restore 快照不走这里，因此不计入（见 stats.go）。
func (m *Manager) SnapshotWith(opts EncryptOptions) (Info, error) {
	info, err := m.snapshotWithPrefix(AutoPrefix, opts)
	m.recordSnapshotResult(err)
	return info, err
}

// snapshotWithPrefix 生成指定前缀的快照（恢复前备份用 PreRestorePrefix）。
//
// 加密策略（T50，见 encryptionChoice）：默认按 settings.backupEncrypted 用机器密钥
// 加密（默认开）；显式口令 → 口令加密；设置关闭且无口令 → 明文（T32 旧行为）。
// 加密走「VACUUM INTO 到 <数据目录>\.backup-tmp 的明文临时文件 → 流式加密到最终
// 文件 → 删临时文件」：临时文件**不落 backups/exports**，所在目录按秘密 ACL 收紧
// （无 Users 读，见 tempdir.go），任何一步失败都删掉最终文件（不留半成品）；临时
// 文件名不以 arbiter-/pre-restore- 开头，列表与滚动保留都看不到它。
func (m *Manager) snapshotWithPrefix(prefix string, opts EncryptOptions) (Info, error) {
	dir := m.BackupDir()
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return Info{}, fmt.Errorf("创建备份目录失败：%w", err)
	}
	choice, err := m.encryptionChoice(opts)
	if err != nil {
		return Info{}, err
	}
	now := m.now()
	path, name, err := uniquePath(dir, prefix+now.Format(nameTimeLayout), ".db")
	if err != nil {
		return Info{}, err
	}
	if !choice.Encrypted {
		if err := m.DB.SnapshotTo(path); err != nil {
			return Info{}, err
		}
		info, err := infoFromFile(path, name)
		if err != nil {
			return Info{}, err
		}
		info.Encrypted = false
		return info, nil
	}
	tmpDir, err := m.tempDir()
	if err != nil {
		return Info{}, err
	}
	tmpPath, _, err := uniquePath(tmpDir, ".snapshot-"+now.Format(nameTimeLayout), ".db")
	if err != nil {
		return Info{}, err
	}
	if err := m.DB.SnapshotTo(tmpPath); err != nil {
		return Info{}, err
	}
	defer func() { _ = os.Remove(tmpPath) }()
	if _, err := EncryptFile(path, tmpPath, choice.Mode, choice.Material); err != nil {
		_ = os.Remove(path) // 半成品不留在备份目录
		return Info{}, err
	}
	info, err := infoFromFile(path, name)
	if err != nil {
		return Info{}, err
	}
	info.Encrypted = true
	return info, nil
}

// List 列出 backups 目录里本功能生成的全部快照（新的在前）。
//
// 目录不存在 = 没有备份（返回空列表，不是错误）；无法读取目录才返回错误。
func (m *Manager) List() ([]Info, error) {
	dir := m.BackupDir()
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return []Info{}, nil
		}
		return nil, fmt.Errorf("读取备份目录失败：%w", err)
	}
	out := make([]Info, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() || !backupNameRe.MatchString(e.Name()) {
			continue
		}
		info, err := infoFromFile(filepath.Join(dir, e.Name()), e.Name())
		if err != nil {
			// 单个文件 stat 失败（刚被删除/占用）不影响整张列表。
			continue
		}
		out = append(out, info)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].CreatedAt != out[j].CreatedAt {
			return out[i].CreatedAt > out[j].CreatedAt // ISO 时间字符串可直接比较
		}
		return out[i].Name > out[j].Name // 同一秒的后缀号大的更新
	})
	return out, nil
}

// Items 把完整信息裁剪成列表项（去掉绝对路径）。
func Items(list []Info) []Item {
	out := make([]Item, 0, len(list))
	for _, it := range list {
		out = append(out, Item{Name: it.Name, Size: it.Size, CreatedAt: it.CreatedAt, Encrypted: it.Encrypted})
	}
	return out
}

// Retain 按保留份数删除**过期的自动快照**，返回被删文件名。
//
// keep<=0 表示「不自动删除」，直接返回 nil（用户显式设置 0）。
// 只删匹配 `arbiter-<时间戳>.db` 的文件：pre-restore、用户自己放的文件、
// 导出 zip 都不会被碰（硬约束：不删非备份文件）。
//
// 与 RetainExcept 的关系：Retain 不保护任何文件；调用方刚创建了一份快照时应该用
// RetainExcept 把它的名字传进来（T74：墙钟回拨后新快照的时间戳可能比旧快照小，
// 若按时间排序清理，刚创建的那份会排在最后、被当场删掉）。
func (m *Manager) Retain(keep int) ([]string, error) {
	return m.RetainExcept(keep, "")
}

// RetainExcept 同 Retain，但**保证不删除 protect 指定的文件名**。
//
// T74 边界（系统墙钟回拨）：快照文件名用墙钟时间戳，回拨后新建的快照时间戳比
// 旧快照小；List 按时间戳倒序，新快照会排在末尾，按 keep 截断时正好落在要删的
// 区间里 —— 结果「刚拍完的备份立刻被自己删掉」。protect 让本轮刚创建的那份
// 无条件保留（本轮最多多留一份，下一轮时钟一致时再按 keep 清理）。
//
// protect 为空/不存在时行为与 Retain 完全一致。
func (m *Manager) RetainExcept(keep int, protect string) ([]string, error) {
	if keep <= 0 {
		return nil, nil
	}
	list, err := m.List()
	if err != nil {
		return nil, err
	}
	auto := make([]Info, 0, len(list))
	for _, it := range list {
		if autoNameRe.MatchString(it.Name) {
			auto = append(auto, it)
		}
	}
	if len(auto) <= keep {
		return nil, nil
	}
	dir := m.BackupDir()
	deleted := make([]string, 0, len(auto)-keep)
	var firstErr error
	for _, it := range auto[keep:] {
		// T74：本轮刚创建的快照不删（即使它因墙钟回拨排在了“旧”区间）。
		if protect != "" && it.Name == protect {
			continue
		}
		// 再校验一次名字 + 确认目标就在备份目录里（防符号链接/路径穿越）。
		if !autoNameRe.MatchString(it.Name) || filepath.Base(it.Name) != it.Name {
			continue
		}
		path := filepath.Join(dir, it.Name)
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			if firstErr == nil {
				firstErr = fmt.Errorf("删除旧备份 %s 失败：%w", it.Name, err)
			}
			continue
		}
		deleted = append(deleted, it.Name)
	}
	return deleted, firstErr
}

// Restore 用指定快照覆盖主库；**恢复前先自动快照当前库**（pre-restore-*.db）。
//
// T50：按文件头 magic 自动识别加密/明文备份；加密备份用机器密钥解密（口令模式
// 需用 RestoreWith）。返回 preRestore（恢复前自动备份的文件名）。即使恢复失败也会
// 返回它（失败时主库已回滚，pre-restore 文件仍然可用）。
// 可能返回 ErrNotFound / ErrInvalidName / ErrPassphraseRequired / ErrDecryptFailed /
// ErrMachineKeyMissing。
func (m *Manager) Restore(name string) (preRestore string, err error) {
	return m.RestoreWith(name, "")
}

// RestoreWith 同 Restore，额外支持口令加密的备份（T50）。
//
// passphrase 只对「口令模式」的加密备份有意义；明文旧备份与机器密钥加密备份会
// 忽略它。解密失败不产生任何半成品：解密在 pre-restore 快照与 ATTACH 恢复之前完成，
// 失败时主库一个字节都不改。
func (m *Manager) RestoreWith(name, passphrase string) (preRestore string, err error) {
	name = strings.TrimSpace(name)
	if !ValidName(name) {
		return "", fmt.Errorf("%w：%s", ErrInvalidName, name)
	}
	path := filepath.Join(m.BackupDir(), name)
	// ValidName 已排除路径分隔符，这里再兜一层。
	if filepath.Base(path) != name {
		return "", fmt.Errorf("%w：%s", ErrInvalidName, name)
	}
	fi, statErr := os.Stat(path)
	if statErr != nil {
		if os.IsNotExist(statErr) {
			return "", fmt.Errorf("%w：%s", ErrNotFound, name)
		}
		return "", fmt.Errorf("读取备份失败：%w", statErr)
	}
	if fi.IsDir() {
		return "", fmt.Errorf("%w：%s", ErrNotFound, name)
	}

	// T50：明文旧备份照旧恢复；加密备份先解密到 <数据目录>\.backup-tmp 里的 0600
	// 临时文件（秘密 ACL 目录，不落 backups/exports；名字不匹配备份命名规则，
	// 列表/滚动保留都不会碰它），恢复结束即删。
	src := path
	header, herr := ReadHeader(path)
	switch {
	case herr == nil:
		var machineMaster, pass []byte
		switch header.KeyMode {
		case KeyModeMachine:
			key, kerr := m.machineKey(false) // 只读：密钥缺失必须明确报错，绝不重建
			if kerr != nil {
				return "", kerr
			}
			machineMaster = key
		case KeyModePassphrase:
			if strings.TrimSpace(passphrase) == "" {
				return "", fmt.Errorf("%w：%s", ErrPassphraseRequired, name)
			}
			pass = []byte(passphrase)
		}
		tmpDir, terr := m.tempDir()
		if terr != nil {
			return "", terr
		}
		tmp, terr := os.CreateTemp(tmpDir, ".restore-*.db")
		if terr != nil {
			return "", fmt.Errorf("创建解密临时文件失败：%w", terr)
		}
		tmpPath := tmp.Name()
		_ = tmp.Close()
		_ = os.Chmod(tmpPath, 0o600)
		defer func() { _ = os.Remove(tmpPath) }()
		if _, derr := DecryptFile(tmpPath, path, machineMaster, pass); derr != nil {
			if header.KeyMode == KeyModePassphrase && errors.Is(derr, ErrDecryptFailed) {
				return "", fmt.Errorf("%w：%s", ErrWrongPassphrase, name)
			}
			return "", derr
		}
		src = tmpPath
	case errors.Is(herr, ErrNotEncrypted):
		// 明文旧备份（SQLite 文件）：直接走原有恢复路径。
	default:
		return "", herr
	}

	// R2-08 / R3-V1 C2：替换主库前先核对备份 schema 版本；高于当前支持版本直接拒绝，
	// 不生成 pre-restore、不触碰主库（旧流程会先替换再迁移，失败后主库已变）。
	if ver, verr := store.SchemaVersionAt(src); verr != nil {
		return "", fmt.Errorf("读取备份 schema 版本失败（未做任何修改）：%w", verr)
	} else if ver > store.SchemaVersion {
		return "", &UnsupportedVersionError{Backup: ver, Current: store.SchemaVersion}
	}
	pre, err := m.snapshotWithPrefix(PreRestorePrefix, EncryptOptions{})
	if err != nil {
		return "", fmt.Errorf("恢复前自动备份失败（未做任何修改）：%w", err)
	}
	if err := m.DB.RestoreFrom(src); err != nil {
		return pre.Name, fmt.Errorf("恢复失败（已回滚，恢复前数据仍在 %s）：%w", pre.Name, err)
	}
	return pre.Name, nil
}

// Export 生成全量导出 zip：数据库快照 + settings.json + calendar.json + events.json。
//
// T50：是否加密由 settings.backupEncrypted 决定（默认开，机器密钥）；需要跨机/长期
// 离线保存时用 ExportWith 传口令。加密导出物是 ABK1 封装（扩展名仍是 .zip），
// 需先 `arbiter backup decrypt` 解密再解压。
// 导出是**只读**操作：快照用 VACUUM INTO 生成到 <数据目录>\.backup-tmp（秘密 ACL
// 目录，PW：T60 的 exports 目录 Users 可读，明文临时件绝不能放那里），打包完立刻
// 删除临时快照，不影响主库、也不会在 backups 里留下文件。
func (m *Manager) Export() (ExportInfo, error) {
	return m.ExportWith(EncryptOptions{})
}

// ExportWith 同 Export，opts.Passphrase 非空时强制口令加密（T50，跨机恢复用）。
func (m *Manager) ExportWith(opts EncryptOptions) (ExportInfo, error) {
	dir := m.ExportDir()
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return ExportInfo{}, fmt.Errorf("创建导出目录失败：%w", err)
	}
	tmpDir, err := m.tempDir()
	if err != nil {
		return ExportInfo{}, err
	}
	choice, err := m.encryptionChoice(opts)
	if err != nil {
		return ExportInfo{}, err
	}

	now := m.now()
	// 明文临时快照必须落在秘密临时目录（不放 exports：那里 Users 可读）。
	tmpPath, _, err := uniquePath(tmpDir, ".snapshot-"+now.Format(nameTimeLayout), ".db")
	if err != nil {
		return ExportInfo{}, err
	}
	if err := m.DB.SnapshotTo(tmpPath); err != nil {
		return ExportInfo{}, err
	}
	defer func() { _ = os.Remove(tmpPath) }()

	st, err := m.DB.Load()
	if err != nil {
		return ExportInfo{}, fmt.Errorf("读取设置/课表失败：%w", err)
	}
	events, err := m.DB.RecentEvents(maxExportEvents)
	if err != nil {
		return ExportInfo{}, fmt.Errorf("读取审计事件失败：%w", err)
	}

	zipPath, zipName, err := uniquePath(dir, ExportPrefix+now.Format(nameTimeLayout), ".zip")
	if err != nil {
		return ExportInfo{}, err
	}
	if !choice.Encrypted {
		if err := writeExportZip(zipPath, tmpPath, st, events); err != nil {
			_ = os.Remove(zipPath) // 半成品不留在导出目录
			return ExportInfo{}, err
		}
	} else {
		// 先把明文 zip 写到秘密临时目录 → 流式加密到最终文件 → 删临时文件。
		tmpZip, _, terr := uniquePath(tmpDir, ".export-"+now.Format(nameTimeLayout), ".zip")
		if terr != nil {
			return ExportInfo{}, terr
		}
		if err := writeExportZip(tmpZip, tmpPath, st, events); err != nil {
			_ = os.Remove(tmpZip)
			return ExportInfo{}, err
		}
		defer func() { _ = os.Remove(tmpZip) }()
		if _, err := EncryptFile(zipPath, tmpZip, choice.Mode, choice.Material); err != nil {
			_ = os.Remove(zipPath) // 半成品不留在导出目录
			return ExportInfo{}, err
		}
	}
	fi, err := os.Stat(zipPath)
	if err != nil {
		return ExportInfo{}, fmt.Errorf("读取导出文件失败：%w", err)
	}
	return ExportInfo{
		Name:      zipName,
		Path:      zipPath,
		Size:      fi.Size(),
		CreatedAt: now.Format(apiTimeLayout),
		Encrypted: choice.Encrypted,
	}, nil
}

// writeExportZip 把快照与 JSON 打进一个 zip（固定 4 个条目）。
//
// T36：settings.json 与 events.json 写的是**脱敏版**（不含 notifyWechatURL 等
// 敏感字段原值，历史审计事件里的 from/to 也会被文本级清洗）；arbiter.db 本身仍含
// 密钥（不改库结构就无法脱敏），导出物必须按机密数据保护 —— 见 docs/BACKUP.md。
func writeExportZip(zipPath, snapshotPath string, st *core.State, events []store.Event) error {
	f, err := os.Create(zipPath) //nolint:gosec // 审计：zipPath 由 uniquePath 在 ExportDir（数据目录/exports）下生成，非请求输入
	if err != nil {
		return fmt.Errorf("创建导出文件失败：%w", err)
	}
	zw := zip.NewWriter(f)
	writeErr := error(nil)

	if err := addFileToZip(zw, "arbiter.db", snapshotPath); err != nil {
		writeErr = err
	}
	if writeErr == nil {
		calendar := map[string]any{
			"blocks":        st.Timetable.Blocks,
			"defaultPolicy": string(st.Timetable.DefaultPolicy),
			"termStart":     st.Timetable.TermStart,
		}
		if err := addJSONToZip(zw, "settings.json", core.RedactSettings(st.Settings)); err != nil {
			writeErr = err
		} else if err := addJSONToZip(zw, "calendar.json", calendar); err != nil {
			writeErr = err
		} else if err := addJSONToZip(zw, "events.json", redactEvents(events, st.Settings.NotifyWechatURL)); err != nil {
			writeErr = err
		}
	}

	if err := zw.Close(); err != nil && writeErr == nil {
		writeErr = fmt.Errorf("关闭 zip 失败：%w", err)
	}
	if err := f.Close(); err != nil && writeErr == nil {
		writeErr = fmt.Errorf("写入导出文件失败：%w", err)
	}
	if writeErr != nil {
		return writeErr
	}
	return nil
}

// redactEvents 返回审计事件的脱敏副本（不改原切片：导出是只读操作）。
//
// 新 events 本来就不含敏感原值；这里额外清洗历史 events（旧版 settingsDiff 把
// notifyWechatURL 的 from/to 原样写进去过）。secretValues 是当前已知的敏感原值，
// 用于文本级兜底替换。
func redactEvents(events []store.Event, secretValues ...string) []store.Event {
	if len(events) == 0 {
		return events
	}
	out := make([]store.Event, len(events))
	copy(out, events)
	for i := range out {
		out[i].Detail = core.RedactAuditDetail(out[i].Detail, secretValues...)
	}
	return out
}

// addFileToZip 把磁盘文件流式写进 zip。
func addFileToZip(zw *zip.Writer, name, src string) error {
	in, err := os.Open(src) //nolint:gosec // 审计：src 仅 writeExportZip 传入本进程 VACUUM INTO 的临时快照路径（tempDir 下生成），非请求输入
	if err != nil {
		return fmt.Errorf("打开 %s 失败：%w", filepath.Base(src), err)
	}
	defer in.Close()
	w, err := zw.Create(name)
	if err != nil {
		return fmt.Errorf("写入 %s 失败：%w", name, err)
	}
	if _, err := io.Copy(w, in); err != nil {
		return fmt.Errorf("写入 %s 失败：%w", name, err)
	}
	return nil
}

// addJSONToZip 把对象以缩进 JSON 写进 zip（导出物给人看，可读性优先）。
func addJSONToZip(zw *zip.Writer, name string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return fmt.Errorf("编码 %s 失败：%w", name, err)
	}
	b = append(b, '\n')
	w, err := zw.Create(name)
	if err != nil {
		return fmt.Errorf("写入 %s 失败：%w", name, err)
	}
	if _, err := w.Write(b); err != nil {
		return fmt.Errorf("写入 %s 失败：%w", name, err)
	}
	return nil
}

// Auto 执行一次「到点才拍」的自动快照：距上次自动快照不足 intervalHours 就跳过。
//
// 返回 (快照信息, 是否真的拍了, 错误)。intervalHours<=0 = 关闭定时快照。
// 拍完按 keep 滚动删除旧的自动快照（keep<=0 = 不删）。
//
// 注意出错时的组合语义：若快照已拍成、但拍完的滚动清理失败，返回 (info, true, err)
// —— created 为 true 表示新备份确实落盘，err 只说明清理旧备份失败。调用方不能把
// 这种组合当成「没拍成」（见 Manager.RunOnce 对 Result 的映射）。
func (m *Manager) Auto(intervalHours, keep int) (Info, bool, error) {
	if intervalHours <= 0 {
		return Info{}, false, nil
	}
	list, err := m.List()
	if err != nil {
		return Info{}, false, err
	}
	var last time.Time
	for _, it := range list {
		if !autoNameRe.MatchString(it.Name) {
			continue
		}
		at, err := time.ParseInLocation(apiTimeLayout, it.CreatedAt, time.Local)
		if err != nil {
			continue
		}
		if at.After(last) {
			last = at
		}
	}
	now := m.now()
	if !last.IsZero() && now.Sub(last) < time.Duration(intervalHours)*time.Hour {
		return Info{}, false, nil
	}
	info, err := m.Snapshot()
	if err != nil {
		return Info{}, false, err
	}
	// T74：保护本轮刚创建的快照（墙钟回拨时它的时间戳可能排到“最旧”而被误删）。
	if _, derr := m.RetainExcept(keep, info.Name); derr != nil {
		return info, true, derr
	}
	return info, true, nil
}

// RunOnce 读一次当前设置并跑一次自动备份检查，返回可观测的结果（T59）。
//
// 与 Auto 的分工：Auto 只做「到点才拍 + 滚动保留」的动作；RunOnce 额外读设置、
// 记录上一次结果（供 /api/state.backupAuto 暴露）。本包不依赖通知/审计层：
// 调用方（internal/apibase）根据 Result 决定写审计、发通知。
//
// 时钟来自 m.Now（服务端注入 s.CurTime），单测把时钟拨到未来即可验证「到点触发」。
func (m *Manager) RunOnce() Result {
	res := Result{At: m.now(), OK: true}
	settings, err := m.DB.Settings()
	if err != nil {
		res.OK = false
		res.Error = "读取设置失败：" + err.Error()
		m.setLast(res)
		return res
	}
	interval := settings.EffectiveBackupIntervalHours()
	keep := settings.EffectiveBackupRetention()
	res.Retention = keep
	if interval <= 0 {
		res.Skipped = true
		m.setLast(res)
		return res
	}
	info, created, err := m.Auto(interval, keep)
	if err != nil {
		// Auto 的语义：快照已拍成、但拍完的滚动清理失败时返回 (info, true, err)。
		// 这里必须保留 Created=true —— 否则 /api/state 会误报「没拍成」，而实际上
		// 新备份文件已经在磁盘上，只是旧备份没删掉。
		if created {
			res.Created = true
			res.Name = info.Name
			res.Size = info.Size
			res.Encrypted = info.Encrypted
		}
		res.OK = false
		res.Error = err.Error()
		m.setLast(res)
		return res
	}
	if !created {
		res.Skipped = true
		m.setLast(res)
		return res
	}
	res.Created = true
	res.Name = info.Name
	res.Size = info.Size
	res.Encrypted = info.Encrypted
	m.setLast(res)
	return res
}

// setLast 记录最近一次自动备份检查结果（只保护内存字段，不做文件 IO）。
func (m *Manager) setLast(res Result) {
	m.mu.Lock()
	defer m.mu.Unlock()
	cp := res
	m.last = &cp
}

// Last 返回最近一次自动备份检查结果；本进程还没跑过时 ok=false。
func (m *Manager) Last() (Result, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.last == nil {
		return Result{}, false
	}
	return *m.last, true
}

// AutoOnce 保留旧入口（内部改为 RunOnce + 日志），给排障脚本与既有单测用。
func (m *Manager) AutoOnce() {
	res := m.RunOnce()
	// Created 与 OK 可以同时为真/同时出现失败：快照拍成了但滚动清理失败时
	// 两行日志都要打（先「完成」再「失败」，避免看日志的人误以为没拍成）。
	if res.Created {
		log.Printf("自动备份完成：%s（%d 字节，保留 %d 份）", res.Name, res.Size, res.Retention)
	}
	if !res.OK {
		log.Printf("自动备份失败：%s", res.Error)
	}
}

// ValidName 判断备份名是否合法（本功能命名 + 不含路径分隔符）。
func ValidName(name string) bool {
	name = strings.TrimSpace(name)
	if name == "" || filepath.Base(name) != name {
		return false
	}
	return backupNameRe.MatchString(name)
}

// uniquePath 生成一个当前不存在的文件路径（同一秒内重复备份自动加 -2/-3 后缀）。
func uniquePath(dir, base, ext string) (path, name string, err error) {
	for i := 0; i < 1000; i++ {
		name = base + ext
		if i > 0 {
			name = fmt.Sprintf("%s-%d%s", base, i+1, ext)
		}
		path = filepath.Join(dir, name)
		_, statErr := os.Stat(path)
		if os.IsNotExist(statErr) {
			return path, name, nil
		}
		if statErr != nil && !os.IsNotExist(statErr) {
			return "", "", fmt.Errorf("检查目标文件失败：%w", statErr)
		}
	}
	return "", "", fmt.Errorf("同一时间点的文件过多，无法生成唯一文件名")
}

// infoFromFile 由磁盘文件与文件名构造 Info（创建时间取文件名里的时间戳）。
//
// Encrypted 按文件头 magic 探测（T50）：明文备份 false、ABK1 加密备份 true。
// 探测失败（文件刚被删/无权限）按 false 处理——列表展示尽力而为，真正恢复时
// ReadHeader 会给出严格错误。
func infoFromFile(path, name string) (Info, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return Info{}, fmt.Errorf("读取备份 %s 失败：%w", name, err)
	}
	created := fi.ModTime()
	if at, ok := timeFromName(name); ok {
		created = at
	}
	return Info{
		Name:      name,
		Path:      path,
		Size:      fi.Size(),
		CreatedAt: created.Format(apiTimeLayout),
		Encrypted: IsEncryptedFile(path),
	}, nil
}

// timeFromName 从文件名里解析快照时间；解析不出来时返回 false（用文件时间兜底）。
func timeFromName(name string) (time.Time, bool) {
	m := nameTimeRe.FindStringSubmatch(name)
	if m == nil {
		return time.Time{}, false
	}
	at, err := time.ParseInLocation(nameTimeLayout, m[1], time.Local)
	if err != nil {
		return time.Time{}, false
	}
	return at, true
}
