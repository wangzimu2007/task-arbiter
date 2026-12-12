// Package logrotate 提供「按大小 × 份数」轮转的日志写入器（只用标准库）。
//
// 为什么需要它（T61）：service.log / desktop.log 长期追加写，没有任何上限；
// 一次异常刷屏或长期运行就能把磁盘写满，进而让 SQLite 写入失败、备份失败。
//
// 轮转命名采用最常见的约定（与 logrotate/nginx 一致）：
//
//	app.log      —— 当前写入的文件
//	app.log.1    —— 最近一次轮转出的旧文件
//	app.log.2    —— 更旧
//	…
//	app.log.N    —— 最旧；超过 N 份的下一次轮转直接删除
//
// 并发安全：同一个 Writer 内部的 Write/Close 由互斥锁串行化，多 goroutine 写不会
// 交叠出半行；同一个文件**只应由一个进程写**（服务日志、桌面日志天然各自唯一）。
//
// 失败策略（尽力不丢，而不是「绝不丢」）：轮转/重开失败都不会让 Writer 永久失效——
//   - 轮转时旧文件已关闭、rename 已做但新主文件打不开：本条日志写不进去（返回错误），
//     下一次 Write 会先重试重开当前文件，权限恢复后自动继续写；
//   - 显式 Close 之后才不再重开（返回 os.ErrClosed）；
//   - 重开持续失败期间，**当前这条**日志可能丢失；已经落盘的内容不受影响。
package logrotate

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
)

const (
	// DefaultMaxSize 是单文件默认上限：10 MiB。
	DefaultMaxSize int64 = 10 << 20
	// DefaultMaxFiles 是默认保留的旧文件份数（.1 … .5）。
	DefaultMaxFiles = 5

	// EnvMaxSizeMB / EnvMaxFiles 是运行时可配置项（服务、桌面、部署脚本共用一套）：
	//   ARBITER_LOG_MAX_MB  单文件上限（MiB，默认 10；0 = 关闭轮转）
	//   ARBITER_LOG_KEEP    保留份数（默认 5；0 = 关闭轮转）
	EnvMaxSizeMB = "ARBITER_LOG_MAX_MB"
	EnvMaxFiles  = "ARBITER_LOG_KEEP"
)

// Config 是一条日志的轮转策略。
//
// MaxSize <= 0 或 MaxFiles <= 0 表示**关闭轮转**（保留单文件无限追加）。
type Config struct {
	MaxSize  int64 // 单文件字节上限
	MaxFiles int   // 保留的旧文件份数
}

// DefaultConfig 返回默认策略：10 MiB × 5 份。
func DefaultConfig() Config {
	return Config{MaxSize: DefaultMaxSize, MaxFiles: DefaultMaxFiles}
}

// FromEnv 按环境变量生成策略；未设置/非法值回落到默认值。
//
// 显式的 0 是合法值（= 关闭轮转），非法值（负数、非数字、空串）回落到默认。
func FromEnv() Config {
	mb := envInt64(EnvMaxSizeMB, DefaultMaxSize>>20)
	files := envInt64(EnvMaxFiles, DefaultMaxFiles)
	return Config{MaxSize: mb << 20, MaxFiles: int(files)}
}

// String 返回便于写入启动日志的简短描述。
func (c Config) String() string {
	if c.MaxSize <= 0 || c.MaxFiles <= 0 {
		return "关闭"
	}
	return fmt.Sprintf("%dMiB×%d份", c.MaxSize>>20, c.MaxFiles)
}

// envInt64 读一个非负整数环境变量；缺省/非法/负数回落到 def。
func envInt64(name string, def int64) int64 {
	raw := strings.TrimSpace(os.Getenv(name))
	if raw == "" {
		return def
	}
	n, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || n < 0 {
		return def
	}
	return n
}

// Writer 是一个按大小轮转的文件写入器；零值不可用，必须用 New 创建。
type Writer struct {
	mu     sync.Mutex
	path   string
	cfg    Config
	f      *os.File
	size   int64
	closed bool

	// 可注入的文件操作（仅测试失败路径用；New 里填默认实现，生产路径不替换）。
	openFile   func(string) (*os.File, error)
	renameFile func(string, string) error
	removeFile func(string) error
	closeFile  func(*os.File) error
}

// openAppendFile 以追加模式打开（不存在则创建）日志文件。
func openAppendFile(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600) //nolint:gosec // 受控路径：New(path) 的生产调用方只传 logDir()/desktopLog 目录 + 常量 service.log/desktop.log（ARBITER_LOG_DIR 或固定 logs 目录），非请求输入
}

// New 打开（不存在则创建）+ 追加模式的日志文件，并按当前文件大小初始化计数。
//
// 目录不存在会自动创建（与旧实现 os.MkdirAll 语义一致）。返回的 Writer 可以被
// 多个 goroutine 同时使用；进程退出前可调用 Close（不调用也会由操作系统回收）。
func New(path string, cfg Config) (*Writer, error) {
	if strings.TrimSpace(path) == "" {
		return nil, errors.New("logrotate: 日志路径为空")
	}
	if dir := filepath.Dir(path); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o750); err != nil {
			return nil, fmt.Errorf("logrotate: 建日志目录失败：%w", err)
		}
	}
	w := &Writer{
		path:       path,
		cfg:        cfg,
		openFile:   openAppendFile,
		renameFile: os.Rename,
		removeFile: os.Remove,
		closeFile:  func(f *os.File) error { return f.Close() },
	}
	if err := w.reopenLocked(); err != nil {
		return nil, fmt.Errorf("logrotate: 打开日志文件失败：%w", err)
	}
	return w, nil
}

// Write 实现 io.Writer：写之前按需轮转，整条写入完成后才累加大小。
//
// 状态机是「当前文件可重建」：
//   - w.f == nil 且未显式 Close：先重试重开当前文件（上次轮转后重开失败的恢复路径），
//     成功就继续写下这条日志；失败则返回错误，下次 Write 再试，Writer 不会永久失效；
//   - 轮转失败但主文件已重建：继续写本条（尽力不丢）；
//   - 轮转/重开后主文件仍不可用：本条写不进去，返回错误，下次再试。
func (w *Writer) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()

	if w.closed {
		// Close 之后不再重开：按关闭处理，不 panic。
		return 0, os.ErrClosed
	}
	if w.f == nil {
		if err := w.reopenLocked(); err != nil {
			return 0, err
		}
	}
	if w.shouldRotate() {
		rotErr := w.rotateLocked()
		if w.f == nil {
			// 主文件被移走后没能重建：本条日志丢失，返回错误；下一次 Write 会再重试重开。
			if rotErr != nil {
				return 0, rotErr
			}
			return 0, errors.New("logrotate: 轮转后日志文件不可用")
		}
		// 轮转有部分失败（如旧句柄关闭报错）但主文件已重建：继续写本条日志。
		_ = rotErr
	}
	n, err := w.f.Write(p)
	w.size += int64(n)
	return n, err
}

// Size 返回当前主文件已写入的字节数（并发安全，测试与诊断用）。
func (w *Writer) Size() int64 {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.size
}

// Path 返回主文件路径。
func (w *Writer) Path() string { return w.path }

// Close 关闭底层文件；可重复调用（第二次起是空操作）。
//
// 显式 Close 之后 Write 不再重开（返回 os.ErrClosed）。
func (w *Writer) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.closed = true
	if w.f == nil {
		return nil
	}
	err := w.closeFile(w.f)
	w.f = nil
	return err
}

// shouldRotate 判断本次写入是否触发轮转（调用方已持锁）。
//
// 阈值语义与 PowerShell 侧 scripts\log-rotate.ps1 统一：**当前文件大小 ≥ 上限**
// 才轮转（在写入之前判断，不把待写入行的长度算进去）。主文件为空时永不轮转，
// 避免每写一行就转出一个空旧文件。
func (w *Writer) shouldRotate() bool {
	if w.cfg.MaxSize <= 0 || w.cfg.MaxFiles <= 0 {
		return false
	}
	return w.size > 0 && w.size >= w.cfg.MaxSize
}

// reopenLocked 打开（或重开）主文件并同步当前大小（调用方已持锁）。
//
// 这是「当前文件可重建」状态的唯一入口：初始打开、轮转后重建、以及轮转失败后
// 每次 Write 的自动重试都走它。失败时 w.f 保持 nil，下次 Write 会再次尝试。
func (w *Writer) reopenLocked() error {
	f, err := w.openFile(w.path)
	if err != nil {
		return fmt.Errorf("logrotate: 打开/重开日志文件失败：%w", err)
	}
	st, err := f.Stat()
	if err != nil {
		_ = w.closeFile(f)
		return fmt.Errorf("logrotate: 读取日志文件状态失败：%w", err)
	}
	w.f = f
	w.size = st.Size()
	return nil
}

// rotateLocked 执行一次轮转（调用方已持锁）。
//
// 顺序：关主文件 → 删 .N → .N-1..1 依次后移 → 主文件改名 .1 → 重建空主文件。
// 任何一步失败都不会让 Writer 进入「不可恢复」状态：
//   - 关句柄失败：忽略错误、状态置空，后面照样重建当前文件（旧句柄最多泄漏到进程退出）；
//   - rename 失败：已移位的旧文件保持现状，仍尝试重建主文件（失败则下次 Write 重试）；
//   - 重建失败：返回错误，w.f 保持 nil，下一次 Write 先重试重开。
func (w *Writer) rotateLocked() error {
	var firstErr error
	if w.f != nil {
		if err := w.closeFile(w.f); err != nil && firstErr == nil {
			firstErr = fmt.Errorf("logrotate: 关闭旧日志失败：%w", err)
		}
		// 无论 Close 是否报错都置空：状态机只信 w.f，下一次写会重建当前文件。
		w.f = nil
	}
	if err := w.renameChainLocked(); err != nil && firstErr == nil {
		firstErr = err
	}
	if err := w.reopenLocked(); err != nil {
		// 重开错误比 rename 错误更关键（当前文件不可写），直接返回。
		return err
	}
	return firstErr
}

// renameChainLocked 完成 .N 删除与 .N-1..1 的依次后移、主文件 → .1（调用方已持锁）。
//
// 不存在的旧文件视为正常（第一次轮转时 .1..N 都不存在）。
func (w *Writer) renameChainLocked() error {
	oldest := w.path + "." + strconv.Itoa(w.cfg.MaxFiles)
	if err := w.removeFile(oldest); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	for i := w.cfg.MaxFiles - 1; i >= 1; i-- {
		src := w.path + "." + strconv.Itoa(i)
		dst := w.path + "." + strconv.Itoa(i+1)
		if err := w.renameFile(src, dst); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	if err := w.renameFile(w.path, w.path+".1"); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}
