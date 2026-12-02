// Package backup 负责数据库的定时快照、滚动保留、一键恢复与全量导出（T32）。
//
// 与 store 的分工：
//   - store 提供「一致性快照（VACUUM INTO）」与「ATTACH 事务恢复」两个 SQL 原语；
//   - 本包负责文件布局（<数据目录>\backups、<数据目录>\exports）、命名、滚动保留、
//     恢复前自动备份、导出 zip 打包，以及「启动时 + 每小时检查」的自动快照循环。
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
	"context"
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
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/core"
	"github.com/wangzimu2007/task-arbiter/internal/safego"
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
}

// Item 是列表项（GET /api/backups）：**不含绝对路径**，避免把主机目录结构发给局域网客户端。
type Item struct {
	Name      string `json:"name"`
	Size      int64  `json:"size"`
	CreatedAt string `json:"createdAt"`
}

// ExportInfo 是导出结果的描述。
type ExportInfo struct {
	Name      string `json:"name"`
	Path      string `json:"path"`
	Size      int64  `json:"size"`
	CreatedAt string `json:"createdAt"`
}

// Snapshot 立即生成一份一致性快照，返回文件名 / 路径 / 大小 / 创建时间。
func (m *Manager) Snapshot() (Info, error) {
	return m.snapshotWithPrefix(AutoPrefix)
}

// snapshotWithPrefix 生成指定前缀的快照（恢复前备份用 PreRestorePrefix）。
func (m *Manager) snapshotWithPrefix(prefix string) (Info, error) {
	dir := m.BackupDir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return Info{}, fmt.Errorf("创建备份目录失败：%w", err)
	}
	path, name, err := uniquePath(dir, prefix+m.now().Format(nameTimeLayout), ".db")
	if err != nil {
		return Info{}, err
	}
	if err := m.DB.SnapshotTo(path); err != nil {
		return Info{}, err
	}
	return infoFromFile(path, name)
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
		out = append(out, Item{Name: it.Name, Size: it.Size, CreatedAt: it.CreatedAt})
	}
	return out
}

// Retain 按保留份数删除**过期的自动快照**，返回被删文件名。
//
// keep<=0 表示「不自动删除」，直接返回 nil（用户显式设置 0）。
// 只删匹配 `arbiter-<时间戳>.db` 的文件：pre-restore、用户自己放的文件、
// 导出 zip 都不会被碰（硬约束：不删非备份文件）。
func (m *Manager) Retain(keep int) ([]string, error) {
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
// 返回 preRestore（恢复前自动备份的文件名）。即使恢复失败也会返回它（失败时
// 主库已回滚，pre-restore 文件仍然可用）。可能返回 ErrNotFound / ErrInvalidName。
func (m *Manager) Restore(name string) (preRestore string, err error) {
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

	pre, err := m.snapshotWithPrefix(PreRestorePrefix)
	if err != nil {
		return "", fmt.Errorf("恢复前自动备份失败（未做任何修改）：%w", err)
	}
	if err := m.DB.RestoreFrom(path); err != nil {
		return pre.Name, fmt.Errorf("恢复失败（已回滚，恢复前数据仍在 %s）：%w", pre.Name, err)
	}
	return pre.Name, nil
}

// Export 生成全量导出 zip：数据库快照 + settings.json + calendar.json + events.json。
//
// 导出是**只读**操作：快照用 VACUUM INTO 生成到 exports 目录，打包完立刻删除临时
// 快照，不会影响主库、也不会在 backups 里留下文件。
func (m *Manager) Export() (ExportInfo, error) {
	dir := m.ExportDir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return ExportInfo{}, fmt.Errorf("创建导出目录失败：%w", err)
	}

	now := m.now()
	// 临时快照先落到 exports 目录（同一磁盘，删得快）；唯一名字由 uniquePath 保证。
	tmpPath, _, err := uniquePath(dir, ".snapshot-"+now.Format(nameTimeLayout), ".db")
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
	if err := writeExportZip(zipPath, tmpPath, st, events); err != nil {
		_ = os.Remove(zipPath) // 半成品不留在导出目录
		return ExportInfo{}, err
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
	}, nil
}

// writeExportZip 把快照与 JSON 打进一个 zip（固定 4 个条目）。
//
// T36：settings.json 与 events.json 写的是**脱敏版**（不含 notifyWechatURL 等
// 敏感字段原值，历史审计事件里的 from/to 也会被文本级清洗）；arbiter.db 本身仍含
// 密钥（不改库结构就无法脱敏），导出物必须按机密数据保护 —— 见 docs/BACKUP.md。
func writeExportZip(zipPath, snapshotPath string, st *core.State, events []store.Event) error {
	f, err := os.Create(zipPath)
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
	in, err := os.Open(src)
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
	if _, derr := m.Retain(keep); derr != nil {
		return info, true, derr
	}
	return info, true, nil
}

// AutoOnce 读一次当前设置并跑一次 Auto（给定时循环与单测用）。
func (m *Manager) AutoOnce() {
	settings, err := m.DB.Settings()
	if err != nil {
		log.Printf("自动备份：读取设置失败（跳过本次）：%v", err)
		return
	}
	interval := settings.EffectiveBackupIntervalHours()
	keep := settings.EffectiveBackupRetention()
	if interval <= 0 {
		return
	}
	info, created, err := m.Auto(interval, keep)
	if err != nil {
		log.Printf("自动备份失败：%v", err)
		return
	}
	if created {
		log.Printf("自动备份完成：%s（%d 字节，保留 %d 份）", info.Name, info.Size, keep)
	}
}

// StartAuto 启动「启动时立即检查一次 + 之后每小时检查」的后台循环。
//
// ctx 取消即退出（服务优雅停止时调用方 cancel）。检查是廉价的（读目录 + 比较时间），
// 真正拍快照只在「距上次自动快照满 interval 小时」时发生。
// T76：单轮 panic 只记日志、不终止循环（备份是旁路，不能让一次快照失败停掉自动备份）。
func StartAuto(ctx context.Context, m *Manager) {
	safego.Go("backup-auto", func() {
		safego.Do("backup-check", m.AutoOnce)
		ticker := time.NewTicker(time.Hour)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				safego.Do("backup-check", m.AutoOnce)
			}
		}
	})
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
