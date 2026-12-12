package store

// ---------- T75-A：库写锁（单写者保证） ----------
//
// 背景：Save 是「全表 DELETE + 全量 INSERT」，进程内的 DB.mu 只保护自己这一个
// *sql.DB。两个进程同时以写方式打开同一个库时，谁都读不到对方的改动、又都会把整库
// 覆盖回去 —— A 读旧快照 → B 全量写 → A 全量写回，B 的修改被静默丢掉（审计 T75 P1）。
//
// 本文件只解决「写者之间的排他」：长驻写者（arbiter serve / service run；桌面壳的
// 可写回退在 T75-B 接入）启动前先拿 <dbPath>.lock，拿不到就拒绝启动，**不允许降级成
// 无锁继续写**。
//
// 排他由操作系统保证（复审 REJECT 后重做的部分：绝不用「判死 PID → 删旧锁 → 重建」
// 这种多步操作，它在两步之间能被别的进程插入，导致两个进程同时拿到锁）：
//
//   - Windows：CreateFileW 以 GENERIC_READ|GENERIC_WRITE、dwShareMode=FILE_SHARE_READ
//     打开锁文件（OPEN_ALWAYS：不存在就创建）。共享模式不含 FILE_SHARE_WRITE，所以
//     同一个文件同一时刻只有一个进程能拿到写句柄；第二个进程会得到
//     ERROR_SHARING_VIOLATION。句柄对别的进程只开放「读」，因此报错时能读出持有者
//     元数据，但读的人拿不到写句柄，抢不走锁。
//   - Unix：open(O_CREATE|O_RDWR) + flock(LOCK_EX|LOCK_NB)。flock 的排他锁在同一
//     时刻只能被一个打开描述符持有。
//   - 排他保持到 Release 或进程退出：进程崩溃/被强杀时由操作系统自动关闭句柄、
//     释放 flock，**不需要判断持有者是否已死，也不存在删锁竞态**。
//
// 锁文件内容（pid/startedAt/version）只是诊断信息，用来在「谁占着锁」的报错里给出
// 可行动的线索；**不参与锁裁决**。文件内容损坏、过期、写了一半都不影响获取——
// 操作系统只看句柄/文件锁，不看内容。
//
// 文件保留策略：获取用 OPEN_ALWAYS / O_CREATE，Release 只关闭句柄，**不删除文件**。
// 删除需要「确认没人持有」的额外判定，那正是上一版竞态的根源；保留一个没有锁效应的
// 普通文件没有代价，下一个持有者会覆盖其中的元数据。
//
// 平台限制：Unix 的 flock 是协作锁（advisory），只能约束同样走本实现的进程；
// Windows 的共享模式是内核强制的（别的进程连写句柄都拿不到）。锁文件必须放在本地
// 文件系统（NTFS 本地盘）；网络盘/SMB 上的打开与锁语义各实现不一，不保证排他。
//
// 平台实现见 lockproc_windows.go / lockproc_unix.go / lockproc_other.go；
// 运维与排障说明见 docs/SINGLE-WRITER.md。

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/wangzimu2007/task-arbiter/internal/buildinfo"
)

const (
	// LockSuffix 是库写锁文件的后缀：<dbPath>.lock（默认库 data/arbiter.db →
	// data/arbiter.db.lock）。
	LockSuffix = ".lock"
)

// errLockHeld 是平台实现返回的「锁已被别的进程持有」哨兵错误（用 errors.Is 判断）。
var errLockHeld = errors.New("库写锁已被另一个进程持有")

// LockInfo 是锁文件里的诊断元数据。
//
// 它不是锁的依据（排他由句柄/文件锁保证），只用于「谁占着锁」的报错与排障：
//   - PID：持有者进程 ID；
//   - StartedAt：持有者进程启动时间（RFC3339Nano）。Windows 上能拿到；Unix 上
//     没有可移植的读取接口，留空；
//   - Version：写锁进程的版本号。
//
// 元数据可能过时或损坏（持有者崩溃后文件会留下上一次的内容），不要拿它做任何
// 安全/准入判断。
type LockInfo struct {
	PID       int    `json:"pid"`
	StartedAt string `json:"startedAt,omitempty"`
	Version   string `json:"version,omitempty"`
}

// Lock 是已经持有的库写锁；Release 关闭句柄、由操作系统释放排他。
//
// 不是并发安全的：一个进程对同一个库只应持有一把锁（serve / service run 都是一次）。
type Lock struct {
	path     string
	file     *os.File
	info     LockInfo
	released bool
}

// Path 返回锁文件路径。
func (l *Lock) Path() string {
	if l == nil {
		return ""
	}
	return l.path
}

// LockPath 返回 dbPath 对应的锁文件路径（由库路径推导，不写死目录）。
func LockPath(dbPath string) string {
	return dbPath + LockSuffix
}

// ReadLockInfo 只读地读取 dbPath 的锁文件诊断元数据（不抢锁、不建文件、不写文件）。
//
// 用途：GET /api/ready（T70）判断「本进程是否还持有写者锁」。**只用于诊断**：
// 锁的裁决永远由操作系统句柄/文件锁完成（见本文件头注释）；这里读到的内容可能是
// 上一个持有者留下的陈旧元数据，所以调用方必须自己用 PID 等事实交叉判断。
// ok=false 表示文件不存在/读不到/内容不是合法元数据。
func ReadLockInfo(dbPath string) (LockInfo, bool) {
	info, err := readLockInfo(LockPath(dbPath))
	if err != nil || info.PID <= 0 {
		return LockInfo{}, false
	}
	return info, true
}

// LockHeldError 表示库写锁已被另一个活着的进程持有（操作系统拒绝了写句柄）。
//
// 调用方（serve / service run，以及 T75-B 的桌面壳可写模式）必须把它当成
// 「拒绝启动/拒绝可写」：降级成无锁继续写就是审计里静默丢数据的路径。
type LockHeldError struct {
	Path   string
	Holder LockInfo // 读不到元数据时为零值（不影响「锁被持有」这个事实）
	Cause  error
}

func (e *LockHeldError) Error() string {
	if e.Holder.PID > 0 {
		started := e.Holder.StartedAt
		if started == "" {
			started = "未知"
		}
		version := e.Holder.Version
		if version == "" {
			version = "未知"
		}
		return fmt.Sprintf("库写锁已被另一个进程持有：%s（持有者 pid=%d，启动于 %s，版本 %s）。同一库只允许一个写者；等它退出（或停掉占用它的服务/进程）后再启动",
			e.Path, e.Holder.PID, started, version)
	}
	return fmt.Sprintf("库写锁已被另一个进程持有：%s（读不到持有者元数据，不影响锁定事实）。同一库只允许一个写者；等持有者退出（或停掉占用它的服务/进程）后再启动", e.Path)
}

// AcquireLock 为 dbPath 抢一把库写锁。
//
// 成功返回 *Lock（用完必须 Release）；锁被另一个进程持有返回 *LockHeldError。
// 排他由操作系统在**一次打开**里原子完成：没有「检查 → 删除 → 重建」的多步窗口。
// 上一次进程崩溃留下的锁文件不会阻塞获取（操作系统早已释放句柄，本次打开会成功并
// 覆盖其中的诊断元数据）。
func AcquireLock(dbPath string) (*Lock, error) {
	if strings.TrimSpace(dbPath) == "" {
		return nil, errors.New("库路径为空，无法加锁")
	}
	lockPath := LockPath(dbPath)
	if dir := filepath.Dir(lockPath); dir != "" {
		if err := os.MkdirAll(dir, 0o750); err != nil { //nolint:gosec // dir 由 LockPath(dbPath) 推导；dbPath 来自本机 CLI -db/defaultDB 或 dbPathSource() 固定候选，非 HTTP 入参
			return nil, fmt.Errorf("创建库锁目录失败（%s）：%w", dir, err)
		}
	}

	f, err := lockFileExclusive(lockPath)
	if err != nil {
		if errors.Is(err, errLockHeld) {
			// 元数据只用于报错；读不到（权限/内容损坏/正在写）就报「持有者未知」，
			// 但「锁被持有」这个结论不变。
			info, _ := readLockInfo(lockPath)
			return nil, &LockHeldError{Path: lockPath, Holder: info, Cause: err}
		}
		return nil, fmt.Errorf("打开库锁文件失败（%s）：%w", lockPath, err)
	}

	info := LockInfo{PID: os.Getpid(), StartedAt: currentProcessStart(), Version: buildinfo.Snapshot().Version}
	if werr := writeLockInfo(f, info); werr != nil {
		// 锁已到手但元数据没写上：关闭句柄放弃，交给调用方报错（通常是磁盘不可写）。
		_ = f.Close()
		return nil, fmt.Errorf("写库锁元数据失败（%s）：%w", lockPath, werr)
	}
	return &Lock{path: lockPath, file: f, info: info}, nil
}

// Release 关闭句柄/文件锁（幂等）；排他随句柄关闭由操作系统释放。
//
// **不删除锁文件**：删除需要「确认没人持有」的额外判定，正是上一版竞态的根源。
// 保留一个没有锁效应的普通文件无副作用，下一个持有者会覆盖元数据。
func (l *Lock) Release() error {
	if l == nil || l.released {
		return nil
	}
	l.released = true
	if l.file == nil {
		return nil
	}
	if err := l.file.Close(); err != nil {
		return fmt.Errorf("关闭库锁句柄失败（%s）：%w", l.path, err)
	}
	return nil
}

// readLockInfo 读锁文件里的诊断元数据（只用于报错，不参与锁裁决）。
func readLockInfo(path string) (LockInfo, error) {
	raw, err := os.ReadFile(path) //nolint:gosec // 受控路径：readLockInfo 的 path 来自 LockPath(dbPath)（库路径 + 固定 .lock 后缀）或已打开的锁路径，非请求输入
	if err != nil {
		return LockInfo{}, err
	}
	var info LockInfo
	if err := json.Unmarshal(raw, &info); err != nil {
		return LockInfo{}, fmt.Errorf("解析锁文件 %s 失败：%w", path, err)
	}
	if info.PID <= 0 {
		return LockInfo{}, fmt.Errorf("锁文件 %s 缺少有效 pid", path)
	}
	return info, nil
}

// writeLockInfo 把诊断元数据写进已独占的锁文件（截断旧内容后重写）。
func writeLockInfo(f *os.File, info LockInfo) error {
	data, err := json.Marshal(info)
	if err != nil {
		return err
	}
	if err := f.Truncate(0); err != nil {
		return err
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return err
	}
	_, err = f.Write(append(data, '\n'))
	return err
}
