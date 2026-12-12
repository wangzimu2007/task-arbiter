//go:build windows

// 桌面壳读取本机服务下发的 capability（T22 加固第二轮：桌面端接线）。
//
// 背景：服务启动时生成 32B capability 写进 desktop-cap.txt，敏感操作（设置写、
// /api/processes、强杀、guard 管理、P-1）要求请求头 X-Arbiter-Desktop-Cap 与它
// 一致。进程内直连（本地库模式）由 api.Server.HandleJSON 自动带上；**服务模式**
// 是桌面壳发真实 HTTP 请求，没有这个特权，必须自己从文件读出来再加头。
//
// 文件位置与落盘顺序一致（apibase.DesktopCapabilityPaths）：
//
//	%PROGRAMDATA%\arbiter\desktop-cap.txt   ← 服务以 LocalSystem/服务账号跑时在这
//	%LOCALAPPDATA%\arbiter\desktop-cap.txt  ← 普通用户自己跑 serve 时回落到这
//
// 服务每次重启都会轮换 capability：桌面壳缓存住旧值时会收到 403
// desktop_capability_required，此时由 remoteAPI 调用方重读文件并重试一次。
//
// 安全约定：capability 是秘密（等同「桌面端身份」），绝不写日志、不返回给前端、
// 不进错误信息正文（错误只说路径/原因）。
package main

import (
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/wangzimu2007/task-arbiter/internal/apibase"
)

// desktopCapFromEnv 读取 ARBITER_DESKTOP_CAP（T53）：服务端与桌面端都优先用环境变量，
// 演练/无人值守时不必把 capability 落盘。值必须是 64 个 hex 字符（与服务端生成格式一致）；
// 不合法时返回 false，落回文件读取（服务端对不合法环境变量也是同样处理，两边口径一致）。
func desktopCapFromEnv() (string, bool) {
	cap := strings.TrimSpace(os.Getenv(apibase.EnvDesktopCap))
	if len(cap) != 64 {
		return "", false
	}
	if _, err := hex.DecodeString(cap); err != nil {
		return "", false
	}
	return cap, true
}

// desktopCapabilityFileNames 是 capability 的候选文件路径（与后端落盘顺序一致）。
//
// 只按环境变量推导（%PROGRAMDATA% / %LOCALAPPDATA%），不写死任何本机盘符或用户名。
func desktopCapabilityPaths() []string {
	paths := make([]string, 0, 2)
	if dir := apibase.ProgramDataDir(); dir != "" {
		paths = append(paths, filepath.Join(dir, apibase.DesktopCapFileName))
	}
	if dir := apibase.AppDataDir(); dir != "" {
		paths = append(paths, filepath.Join(dir, apibase.DesktopCapFileName))
	}
	return paths
}

// readDesktopCapabilityFrom 按顺序读候选文件，返回第一个非空 capability。
//
// 读不到（文件不存在 / 全空）返回 error：调用方据此给出「服务没运行或需重启桌面端」
// 的可读提示，而不是静默发一个必被 403 的请求。
func readDesktopCapabilityFrom(paths []string) (string, error) {
	var firstErr error
	for _, path := range paths {
		raw, err := os.ReadFile(path) //nolint:gosec // 受控路径：readDesktopCapabilityFrom 生产调用方只传 desktopCapabilityPaths() 固定候选（PROGRAMDATA/LOCALAPPDATA + 常量文件名），非请求输入
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		// 后端写的是 capability+"\n"；去掉首尾空白（也容忍手改文件时多打的空格）。
		if cap := strings.TrimSpace(string(raw)); cap != "" {
			return cap, nil
		}
		if firstErr == nil {
			firstErr = fmt.Errorf("能力文件为空：%s", path)
		}
	}
	if firstErr == nil {
		firstErr = errors.New("找不到桌面 capability 文件（服务可能没运行）")
	}
	return "", firstErr
}

// desktopCapability 是桌面壳进程内的 capability 缓存（服务重启轮换后可重读）。
//
// 只在远程（HTTP 服务模式）用到；本地库模式由 HandleJSON 自动带。
type desktopCapability struct {
	mu sync.Mutex
	// path 是最近一次读成功的文件（重读时仍走完整候选列表，不依赖它）。
	path string
	cap  string
	// loaded 标记是否尝试过读取：读失败也置 true，避免每次请求都刷盘/刷日志。
	loaded bool
	err    error
}

// Get 返回缓存的 capability；首次调用读文件。
//
// 读不到返回空串（调用方对敏感操作给出可读错误，普通读照常发——服务端对普通读
// 不要求 capability）。
func (d *desktopCapability) Get() string {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.loadLocked()
	return d.cap
}

// Available 报告是否读到了 capability（不触发读取）。
func (d *desktopCapability) Available() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.cap != ""
}

// Reload 强制重读文件（服务重启轮换后收到 403 时调用）。
//
// 返回重读后的 capability；读不到返回空串并把错误留在 d.err（只用于排障提示）。
func (d *desktopCapability) Reload() string {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.loaded = false
	d.cap = ""
	d.path = ""
	d.loadLocked()
	return d.cap
}

// Err 返回最近一次读取失败的原因（没有失败返回 nil）。
func (d *desktopCapability) Err() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.err
}

// loadLocked 在持锁状态下完成一次读取（成功/失败都只尝试一次）。
func (d *desktopCapability) loadLocked() {
	if d.loaded {
		return
	}
	d.loaded = true
	// T53：环境变量优先（与服务端同一优先级），命中时完全不碰文件。
	if cap, ok := desktopCapFromEnv(); ok {
		d.cap = cap
		d.err = nil
		d.path = ""
		return
	}
	cap, err := readDesktopCapabilityFrom(desktopCapabilityPaths())
	if err != nil {
		d.err = err
		return
	}
	d.cap = cap
	d.err = nil
	// 记录实际读到的文件路径（只用于本进程排障，不写日志也不给前端）。
	for _, p := range desktopCapabilityPaths() {
		raw, rerr := os.ReadFile(p) //nolint:gosec // 受控路径：同 desktopCapabilityPaths() 固定候选，仅用于本进程排障记录，非请求输入
		if rerr == nil && strings.TrimSpace(string(raw)) == cap {
			d.path = p
			break
		}
	}
}

// CapabilityPath 返回最近一次读到的文件路径（没读到为空串，供测试/排障用）。
func (d *desktopCapability) CapabilityPath() string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.path
}
