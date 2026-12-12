package apibase

// T22 加固（第五轮复审）：桌面端身份 = capability + 调用方进程镜像路径/哈希 pin。
//
// 威胁模型：`X-Arbiter-Client: desktop` 是约定头；capability 文件同用户可读。两者都拿到
// 后仍可冒充桌面端。本层要求「调用方进程的镜像路径 = 部署 pin 的安装路径」且
// 「磁盘上该路径文件的内容 SHA-256 = pin 的哈希」。
//
// **安全边界（第五轮复审结论）**：
//   - 文件属性（size/mtime/fileID/ChangeTime）**都可被同用户伪造**：Windows 的
//     `SetFileInformationByHandle(FileBasicInfo)` 可以写 ChangeTime，所以**不能**用任何
//     属性组合当缓存键。这里**不做内容哈希缓存**：每次身份校验都重新打开文件、在
//     **同一个句柄**上读完内容算 SHA-256（避免按路径二次 open 的 TOCTOU）。
//   - 真正的主边界是**部署时收紧安装目录 ACL**（SYSTEM/Admins F、Users RX，见
//     `scripts/harden-install-acl.ps1`）：同用户不能替换 exe/pin。身份校验是第二道防线，
//     把「部署漏收紧/被绕过」变成 fail-closed：
//   - **服务端自检**：加载 pin 后检查目标 exe 是否可被「非管理员身份」写（ACL 解析，
//     SYSTEM/Administrators 之外的 Allow+写权限 ACE 都算）；可写 → 拒绝所有桌面标记请求
//     （403 `desktop_image_untrusted`）并在启动日志醒目告警。
//
// pin 文件：`%PROGRAMDATA%\arbiter\desktop-exe.json`（回落 LOCALAPPDATA），
// 由部署脚本在「ACL 收紧 + 校验通过」之后写入；服务按 mtime 重载。
//
// 本地库模式（进程内 api.Server.HandleJSON，无网络）保持可信：进程内请求 RemoteAddr
// 源端口为 0（真实 TCP 不可能出现源端口 0），不做 PID 反查。
//
// 测试/A-B 对拍逃生开关：`ARBITER_ALLOW_UNVERIFIED_DESKTOP=1`，且**只在
// `arbiter serve -probe fake` 时生效**（service 模式永不生效）；只跳过进程身份，
// cap 仍必须正确。生产服务绝不设置。

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/procctl"
)

const (
	// DesktopExePinFileName 是桌面端可执行文件 pin 的文件名（相对 arbiter 目录）。
	DesktopExePinFileName = "desktop-exe.json"
	// DesktopIdentityMismatchError 是「声称桌面端但进程身份对不上」的错误码。
	DesktopIdentityMismatchError = "desktop_identity_mismatch"
	// DesktopImageUntrustedError 是「pin 目标 exe 可被非管理员写」的错误码（部署漏收紧）。
	DesktopImageUntrustedError = "desktop_image_untrusted"
	// DesktopAllowUnverifiedEnv 是仅供测试/A-B 对拍的逃生开关（生产禁用）。
	DesktopAllowUnverifiedEnv = "ARBITER_ALLOW_UNVERIFIED_DESKTOP"
)

// desktopExePin 是 desktop-exe.json 的结构。
type desktopExePin struct {
	Path      string `json:"path"`
	SHA256    string `json:"sha256"`
	UpdatedAt string `json:"updatedAt,omitempty"`
}

// DesktopIdentity 是身份校验的可注入依赖（测试/特殊部署）。
//
// nil 字段回退真实实现：CallerPID → procctl.CallerPIDForLoopback，ImagePath →
// procctl.ProcessImagePath，OpenFile → os.Open，FileWritable → 真实 ACL 检查，
// PinPaths → ProgramData/LOCALAPPDATA。
type DesktopIdentity struct {
	PinPaths  []string
	CallerPID func(serverPort int, remoteAddr string) int
	ImagePath func(pid int) (string, error)
	// OpenFile 只用于测试注入（计数/模拟失败）；真实实现永远 os.Open。
	OpenFile func(path string) (*os.File, error)
	// FileWritable 判断目标是否可被「非管理员身份」写；true = 不可信（部署漏收紧）。
	FileWritable func(path string) (bool, error)
}

// desktopIdentityState 是 pin 的进程内缓存（按 mtime 重载；哈希不缓存）。
type desktopIdentityState struct {
	mu      sync.Mutex
	pin     *desktopExePin
	pinPath string
	mtime   time.Time
	err     error
}

// desktopPinPaths 返回 pin 文件候选路径（ProgramData → LOCALAPPDATA）。
func (s *Server) desktopPinPaths() []string {
	if s.DesktopIdentity != nil && len(s.DesktopIdentity.PinPaths) > 0 {
		return append([]string(nil), s.DesktopIdentity.PinPaths...)
	}
	out := make([]string, 0, 2)
	if dir := ProgramDataDir(); dir != "" {
		out = append(out, filepath.Join(dir, DesktopExePinFileName))
	}
	if dir := AppDataDir(); dir != "" {
		out = append(out, filepath.Join(dir, DesktopExePinFileName))
	}
	return out
}

// DesktopPinPath 返回当前实际使用的 pin 文件路径（排障/日志用；没有则返回候选第一项）。
func (s *Server) DesktopPinPath() string {
	s.desktopID.mu.Lock()
	defer s.desktopID.mu.Unlock()
	if s.desktopID.pinPath != "" {
		return s.desktopID.pinPath
	}
	paths := s.desktopPinPaths()
	if len(paths) == 0 {
		return ""
	}
	return paths[0]
}

// loadDesktopPin 读取（并按 mtime 重载）pin 文件；哈希本身不缓存。
func (s *Server) loadDesktopPin() (*desktopExePin, error) {
	s.desktopID.mu.Lock()
	defer s.desktopID.mu.Unlock()
	return s.loadDesktopPinLocked()
}

// loadDesktopPinLocked 在持锁状态下完成查找 + 解析 + 缓存更新。
func (s *Server) loadDesktopPinLocked() (*desktopExePin, error) {
	var firstErr error
	for _, path := range s.desktopPinPaths() {
		st, err := os.Stat(path)
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		// 命中缓存：同一路径 + 同一 mtime → 直接用（pin 文件本身不是身份判定事实，
		// 身份事实是「每次重新读 exe 内容」；这里缓存只是为了少读一个小 JSON）。
		if s.desktopID.pin != nil && s.desktopID.pinPath == path && s.desktopID.mtime.Equal(st.ModTime()) {
			return s.desktopID.pin, s.desktopID.err
		}
		pin, err := readDesktopPinFile(path)
		s.desktopID.pinPath = path
		s.desktopID.mtime = st.ModTime()
		s.desktopID.pin = pin
		s.desktopID.err = err
		return pin, err
	}
	s.desktopID.pin = nil
	s.desktopID.pinPath = ""
	s.desktopID.err = fmt.Errorf("桌面端身份 pin 不存在（%w）", firstErr)
	return nil, s.desktopID.err
}

// readDesktopPinFile 读取并校验 pin 文件格式。
func readDesktopPinFile(path string) (*desktopExePin, error) {
	raw, err := os.ReadFile(path) //nolint:gosec // 受控路径：desktopPinPaths() = ProgramData/LOCALAPPDATA + 常量文件名（或运维配置覆盖），非请求输入
	if err != nil {
		return nil, err
	}
	var pin desktopExePin
	if err := json.Unmarshal(raw, &pin); err != nil {
		return nil, fmt.Errorf("pin 文件不是合法 JSON：%w", err)
	}
	pin.Path = strings.TrimSpace(pin.Path)
	pin.SHA256 = strings.ToLower(strings.TrimSpace(pin.SHA256))
	if pin.Path == "" || !filepath.IsAbs(pin.Path) {
		return nil, errors.New("pin.path 必须是绝对路径")
	}
	if len(pin.SHA256) != sha256.Size*2 {
		return nil, errors.New("pin.sha256 必须是 64 位十六进制")
	}
	if _, err := hex.DecodeString(pin.SHA256); err != nil {
		return nil, errors.New("pin.sha256 不是合法十六进制")
	}
	return &pin, nil
}

// EnsureDesktopIdentity 在服务启动时加载一次 pin，并做「目标可写」自检。
//
// 只打日志、不 panic：pin 缺失 → 桌面端整体不可用（fail-closed），但调度脚本/普通读
// 不受影响。目标可被非管理员写 → 运行时所有桌面标记请求 403 `desktop_image_untrusted`，
// 启动日志醒目告警（不含哈希/路径细节以外的秘密：路径本身可打）。
func (s *Server) EnsureDesktopIdentity() {
	pin, err := s.loadDesktopPin()
	if err != nil {
		log.Printf("警告：桌面端身份 pin 不可用（%v）：带桌面标记的请求将 fail-closed 403；"+
			"运行 scripts\\write-desktop-pin.ps1（或 deploy-elevated.ps1）生成 %s",
			err, s.DesktopPinPath())
		return
	}
	deps := s.desktopIdentityDeps()
	writable, werr := deps.FileWritable(pin.Path)
	if werr != nil {
		log.Printf("警告：桌面端身份 pin 目标 ACL 检查失败（桌面标记请求将 fail-closed）：%v", werr)
		return
	}
	if writable {
		log.Printf("错误：桌面端身份 pin 路径（含所有祖先目录）可被非管理员身份改写：%s —— "+
			"所有带桌面标记的请求（含 GET /api/state）将 403 %s；"+
			"请把桌面端迁移到 Program Files（祖先链全部受保护）并用提权部署收紧 ACL / 重写 pin",
			pin.Path, DesktopImageUntrustedError)
		return
	}
	shortHash := pin.SHA256
	if len(shortHash) > 8 {
		shortHash = shortHash[:8]
	}
	log.Printf("桌面端身份 pin 已加载：%s（sha256 %s…；每次校验重新哈希，ACL 已确认不可被非管理员写）",
		pin.Path, shortHash)
}

// VerifyDesktopIdentity 判断「声称桌面端」的请求是否有可信的进程身份。
//
// 返回 trusted=false 时 reason 只用于服务端日志（不含路径/哈希/PID 的具体值，
// 也不回显给客户端）。cap 校验不在这里做（中间件先做，报 desktop_capability_required）。
func (s *Server) VerifyDesktopIdentity(r *http.Request) (bool, string) {
	if !IsDesktopRequest(r) {
		return false, "not_desktop"
	}
	// 测试/A-B 专用逃生开关：只跳过进程身份，cap 仍由中间件校验。
	if s.AllowUnverifiedDesktop {
		return true, "unverified_allowed"
	}
	// 进程内调用（本地库模式）：RemoteAddr 源端口恒为 0，真实 TCP 不可能出现。
	if desktopRemotePort(r.RemoteAddr) == 0 {
		return true, "in_process"
	}
	port := s.serviceListenPort()
	if port <= 0 {
		return false, "listen_port_unknown"
	}
	deps := s.desktopIdentityDeps()

	pid := deps.CallerPID(port, r.RemoteAddr)
	if pid <= 0 {
		return false, "caller_pid_unknown"
	}
	image, err := deps.ImagePath(pid)
	if err != nil || strings.TrimSpace(image) == "" {
		return false, "caller_image_unknown"
	}
	pin, err := s.loadDesktopPin()
	if err != nil {
		return false, "pin_unavailable"
	}
	if !sameExePath(image, pin.Path) {
		return false, "image_path_mismatch"
	}
	// 自检：目标可被非管理员写 → 部署漏收紧，直接 fail-closed（不看哈希）。
	writable, err := deps.FileWritable(pin.Path)
	if err != nil {
		return false, "image_acl_unavailable"
	}
	if writable {
		return false, "image_writable"
	}
	// 不做缓存：每次身份校验重新打开文件、同句柄读完内容算 SHA-256。
	gotHash, err := hashDesktopImage(deps.OpenFile, pin.Path)
	if err != nil {
		return false, "image_hash_unavailable"
	}
	if !strings.EqualFold(gotHash, pin.SHA256) {
		return false, "image_hash_mismatch"
	}
	return true, "ok"
}

// desktopIdentityDeps 返回填好默认实现的依赖（nil 字段回退真实实现）。
func (s *Server) desktopIdentityDeps() DesktopIdentity {
	var deps DesktopIdentity
	if s.DesktopIdentity != nil {
		deps = *s.DesktopIdentity
	}
	if deps.CallerPID == nil {
		deps.CallerPID = procctl.CallerPIDForLoopback
	}
	if deps.ImagePath == nil {
		deps.ImagePath = procctl.ProcessImagePath
	}
	if deps.OpenFile == nil {
		deps.OpenFile = os.Open
	}
	if deps.FileWritable == nil {
		deps.FileWritable = desktopFileWritable
	}
	return deps
}

// hashDesktopImage 在**同一个文件句柄**上读完内容并算 SHA-256。
//
// 第五轮复审：不缓存哈希；属性可被伪造，只有「此刻读到的内容」才是判据。
// 同句柄避免「按路径二次 open」的替换 TOCTOU；读前后在同句柄上各 Stat 一次，
// size/mtime 变化说明读取期间被原地改写 → 重试一次，仍不稳定则 fail-closed。
func hashDesktopImage(openFile func(string) (*os.File, error), path string) (string, error) {
	hash, err := hashDesktopImageOnce(openFile, path)
	if errors.Is(err, errDesktopImageUnstable) {
		hash, err = hashDesktopImageOnce(openFile, path)
	}
	return hash, err
}

// errDesktopImageUnstable 表示读取期间文件内容/属性在变（重试用尽）。
var errDesktopImageUnstable = errors.New("桌面端镜像文件在校验期间发生变化")

// hashDesktopImageOnce 单次「打开 → stat → 读 → stat → 校验」。
func hashDesktopImageOnce(openFile func(string) (*os.File, error), path string) (string, error) {
	f, err := openFile(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	before, err := f.Stat()
	if err != nil {
		return "", err
	}
	if before.IsDir() {
		return "", errors.New("pin 目标不是普通文件")
	}
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	after, err := f.Stat()
	if err != nil {
		return "", err
	}
	idBefore, idErr1 := desktopFileIdentity(f)
	if before.Size() != after.Size() || !before.ModTime().Equal(after.ModTime()) || idErr1 != nil {
		return "", errDesktopImageUnstable
	}
	// P3：同一句柄再取一次 fileID/ChangeTime（含硬链接数），读期间内容被原地改写/替换时
	// 即使 size/mtime 被伪造也能发现。
	idAfter, idErr2 := desktopFileIdentity(f)
	if idErr2 != nil || idBefore != idAfter {
		return "", errDesktopImageUnstable
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// serviceListenPort 从 ListenAddr 解析服务端口；未知返回 0（身份校验 fail-closed）。
func (s *Server) serviceListenPort() int {
	addr := strings.TrimSpace(s.ListenAddr)
	if addr == "" {
		return 0
	}
	_, portStr, err := net.SplitHostPort(addr)
	if err != nil {
		return 0
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port <= 0 || port > 65535 {
		return 0
	}
	return port
}

// desktopRemotePort 取 r.RemoteAddr 的源端口；解析失败返回 -1（不等于 0，走 fail-closed）。
func desktopRemotePort(remoteAddr string) int {
	_, portStr, err := net.SplitHostPort(strings.TrimSpace(remoteAddr))
	if err != nil {
		return -1
	}
	port, err := strconv.Atoi(portStr)
	if err != nil {
		return -1
	}
	return port
}

// sameExePath 比较两个 exe 路径：Clean + 大小写不敏感（Windows 语义）。
func sameExePath(a, b string) bool {
	return strings.EqualFold(normalizeExePath(a), normalizeExePath(b))
}

// normalizeExePath 归一化 exe 路径：去 \\?\ 前缀、统一分隔符、Clean、去尾分隔符。
func normalizeExePath(p string) string {
	p = strings.TrimSpace(p)
	p = strings.TrimPrefix(p, `\\?\`)
	p = strings.ReplaceAll(p, "/", `\`)
	p = filepath.Clean(p)
	p = strings.TrimRight(p, `\`)
	return p
}

// sha256File 计算文件 SHA-256（测试/工具用；身份校验走 hashDesktopImage 的同句柄实现）。
func sha256File(path string) (string, error) {
	f, err := os.Open(path) //nolint:gosec // 测试辅助：sha256File 仅 _test.go 调用，路径来自 t.TempDir()，不进生产路径
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
