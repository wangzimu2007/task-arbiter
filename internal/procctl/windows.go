//go:build windows

// Package procctl 是「进程枚举 + 强制终止」的平台实现。
//
// 只给抢占阶段 2 的强制终止用：枚举全量进程（带父 PID / 启动时间）供
// internal/preempt 做归属校验，然后按计划调用 TerminateProcess。
//
// 安全边界：
//   - 枚举是只读的，不做任何修改；
//   - 终止前会拒绝 PID<=4、拒绝本进程自身；保护名单与系统关键进程的判定在
//     internal/preempt（纯函数）里做，本包只执行已经过校验的单个 PID；
//   - 测试不导入本包的真实行为：API 层通过 preempt.Controller 注入假实现。
package procctl

import (
	"errors"
	"fmt"
	"math"
	"net"
	"os"
	"strconv"
	"strings"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/wangzimu2007/task-arbiter/internal/preempt"
)

// scanDeadline 是一次全量枚举的总耗时上限：强制终止路径上等太久没有意义；
// 超时/枚举错误时返回 error（不返回部分快照当完整），调用方不得强杀（R1-14）。
const scanDeadline = 500 * time.Millisecond

// terminateTimeout 是 TerminateProcess 之后等待进程退出的上限。
const terminateTimeout = 3000 * time.Millisecond

// waitTimeout 对应 Win32 的 WAIT_TIMEOUT（x/sys/windows 只导出了 WAIT_OBJECT_0）。
const waitTimeout = 0x00000102

// winController 是 Windows 的进程控制器。
type winController struct{}

// 编译期确认实现了 preempt.Controller。
var _ preempt.Controller = winController{}

// Default 返回平台默认控制器（Windows = 真实实现）。
func Default() preempt.Controller { return winController{} }

// Processes 枚举本机进程：PID / 父 PID / 进程名 / 启动时间。
//
// 读不到启动时间的进程（系统/受保护进程很常见）保留 PID 与名称、StartedAt 留零值：
// 归属校验会因为「读不到实测启动时间，无法排除 PID 复用」而拒绝强杀这类进程 ——
// 这是有意的 fail-closed。
func (winController) Processes() ([]preempt.ProcInfo, error) {
	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return nil, fmt.Errorf("创建进程快照失败：%w", err)
	}
	defer func() { _ = windows.CloseHandle(snap) }()

	var entry windows.ProcessEntry32
	entry.Size = uint32(unsafe.Sizeof(entry))
	out := make([]preempt.ProcInfo, 0, 256)
	deadline := time.Now().Add(scanDeadline)
	timedOut := false
	for err = windows.Process32First(snap, &entry); err == nil; err = windows.Process32Next(snap, &entry) {
		pid := int(entry.ProcessID)
		if pid > 4 {
			p := preempt.ProcInfo{
				PID:       pid,
				ParentPID: int(entry.ParentProcessID),
				Name:      windows.UTF16ToString(entry.ExeFile[:]),
			}
			if started, ok := processStartedAt(pid); ok {
				p.StartedAt = started
			}
			out = append(out, p)
		}
		if time.Now().After(deadline) {
			timedOut = true
			break
		}
	}
	// R1-14：超时/枚举错误时快照不完整，必须返回 error；不能把部分快照当全量交给
	// 强杀计划（否则漏掉的子进程会被误报为「整树已停止」）。
	if timedOut {
		return out, fmt.Errorf("进程枚举超时（%s），已扫描 %d 个进程，快照不完整", scanDeadline, len(out))
	}
	if err != nil && !errors.Is(err, windows.ERROR_NO_MORE_FILES) {
		return out, fmt.Errorf("进程枚举失败：%w", err)
	}
	return out, nil
}

// Terminate 强制终止单个进程并等待它退出；失败返回可读的 error。
//
// R1-13：调用方传入计划里的 ProcInfo；这里在**同一进程句柄**上核对创建时间，
// 确认 PID 仍是计划里的那个进程后才 TerminateProcess（防计划生成后 PID 被复用/
// 旧父子关系误杀）。身份未知/不符/进程已不在都返回 error，由调用方记失败→needsManual。
//
// R1-14：只有在 WaitForSingleObject 明确返回 WAIT_OBJECT_0 时才视为已退出；
// 等待失败/超时/其它返回值都返回 error（退出未确认不能算已停止）。
func (winController) Terminate(target preempt.ProcInfo) error {
	pid := target.PID
	if pid <= 4 {
		return fmt.Errorf("拒绝终止系统进程 pid=%d", pid)
	}
	if pid > math.MaxUint32 {
		return fmt.Errorf("拒绝终止越界 PID：%d", pid) // G115 守卫：Windows PID 是 DWORD，越界值截断后会指向别的进程
	}
	if pid == os.Getpid() {
		return fmt.Errorf("拒绝终止 arbiter 自身进程 pid=%d", pid)
	}
	if target.StartedAt.IsZero() {
		return fmt.Errorf("目标启动时间未知，无法确认身份，拒绝终止 pid=%d", pid)
	}
	const access = windows.PROCESS_TERMINATE | windows.PROCESS_QUERY_LIMITED_INFORMATION | windows.SYNCHRONIZE
	h, err := windows.OpenProcess(access, false, uint32(pid))
	if err != nil {
		return fmt.Errorf("打开进程失败：%w", err)
	}
	defer func() { _ = windows.CloseHandle(h) }()
	actual, ok := startedAtFromHandle(h)
	if !ok {
		return fmt.Errorf("无法读取目标创建时间，无法确认身份，拒绝终止 pid=%d", pid)
	}
	// R1-13：计划里的 ProcInfo 来自同一份系统快照，与句柄实测创建时间必须精确相等；
	// 任何容差都会放过「计划后 PID 被快速复用」（新进程在 2 秒内顶替同一 PID）。
	if !actual.Equal(target.StartedAt) {
		return fmt.Errorf("目标身份不符（PID 可能已复用）：pid=%d 计划启动=%s 实测=%s，拒绝终止",
			pid, target.StartedAt.Format(time.RFC3339Nano), actual.Format(time.RFC3339Nano))
	}
	if err := windows.TerminateProcess(h, 1); err != nil {
		return fmt.Errorf("TerminateProcess 失败：%w", err)
	}
	event, err := windows.WaitForSingleObject(h, uint32(terminateTimeout/time.Millisecond))
	if err != nil {
		return fmt.Errorf("终止请求已发出，但等待退出失败（无法确认已退出）：%w", err)
	}
	if event == waitTimeout {
		return fmt.Errorf("终止请求已发出，但进程在 %s 内未退出", terminateTimeout)
	}
	if event != 0 {
		return fmt.Errorf("终止请求已发出，但等待退出返回 0x%x，无法确认已退出", uint32(event))
	}
	return nil
}

// startedAtFromHandle 从已打开的进程句柄读创建时间；读不到时 ok=false。
// R1-13：Terminate 用同一句柄核对身份与终止，避免「核对后再按 PID 重开」的竞态。
func startedAtFromHandle(h windows.Handle) (time.Time, bool) {
	var creation, exit, kernel, user windows.Filetime
	if err := windows.GetProcessTimes(h, &creation, &exit, &kernel, &user); err != nil {
		return time.Time{}, false
	}
	ns := creation.Nanoseconds()
	if ns <= 0 {
		return time.Time{}, false
	}
	return time.Unix(ns/1_000_000_000, ns%1_000_000_000), true
}

// processStartedAt 读进程创建时间；读不到时 ok=false。
func processStartedAt(pid int) (time.Time, bool) {
	if pid <= 0 || pid > math.MaxUint32 {
		return time.Time{}, false // G115 守卫：PID 是 DWORD，越界值截断后会查到别的进程
	}
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return time.Time{}, false
	}
	defer func() { _ = windows.CloseHandle(h) }()
	return startedAtFromHandle(h)
}

// ---------- T22 加固第一轮：从请求来源反查调用方 PID ----------
//
// 为什么需要：进程树上报与强杀都必须证明「这棵进程树属于该租约」。客户端的
// RemoteAddr 带着 **本连接** 的源端口，而 Windows 的 TCP 表（GetExtendedTcpTable）
// 能把这个源端口映射到拥有该 socket 的进程 PID —— 于是服务端可以记录「谁拿的租约」
// （Lease.holderPid），之后要求 root 进程必须是它的后代。客户端自报的 PID 一律不信。
//
// 实现约束：
//   - 只认本机回环连接。局域网客户端的 TCP 表在对方机器上，反查不到 → 返回 0，
//     后续上报/强杀按「holder 未知」fail-closed 拒绝（不猜）。
//   - 匹配规则：本地端口 == 请求源端口、远端地址是回环。回环连接在表里有两条
//     （客户端侧 + 服务端侧），这里匹配的是**客户端侧**那一行，其 OwningPid 就是
//     发起 HTTP 请求的进程；服务端侧那行的本地端口是服务端口，不会命中。
//   - iphlpapi.dll 自带、x/sys 未导出 GetExtendedTcpTable，所以用 LazyProc 直接调
//     Win32 API；不引入任何第三方依赖。

const (
	tcpTableOwnerPIDAll     = 5 // TCP_TABLE_OWNER_PID_ALL
	afInet                  = 2
	afInet6                 = 23
	errorInsufficientBuffer = 122
)

var (
	modiphlpapi             = windows.NewLazySystemDLL("iphlpapi.dll")
	procGetExtendedTcpTable = modiphlpapi.NewProc("GetExtendedTcpTable")
)

// mibTCPRowOwnerPID 对应 winternl.h 的 MIB_TCPROW_OWNER_PID（IPv4 表的一行）。
//
// dwLocalAddr/dwRemoteAddr 是网络字节序的 IPv4；端口字段低 16 位是网络字节序，
// 取出后用 tcpPortOf 做字节序反转。
type mibTCPRowOwnerPID struct {
	State      uint32
	LocalAddr  uint32
	LocalPort  uint32
	RemoteAddr uint32
	RemotePort uint32
	OwningPID  uint32
}

// mibTCP6RowOwnerPID 对应 MIB_TCP6ROW_OWNER_PID。
type mibTCP6RowOwnerPID struct {
	LocalAddr     [16]byte
	LocalScopeID  uint32
	LocalPort     uint32
	RemoteAddr    [16]byte
	RemoteScopeID uint32
	RemotePort    uint32
	State         uint32
	OwningPID     uint32
}

// HolderPID 从 RemoteAddr（"IP:port"）反查发起该连接的进程 PID。
//
// 非回环来源、解析失败、TCP 表查询失败都返回 0（调用方按 holder 未知处理）。
func HolderPID(remoteAddr string) int {
	host, portStr, err := net.SplitHostPort(strings.TrimSpace(remoteAddr))
	if err != nil {
		return 0
	}
	ip := net.ParseIP(strings.Trim(host, "[]"))
	if ip == nil || !ip.IsLoopback() {
		return 0
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port <= 0 || port > 65535 {
		return 0
	}
	// 本机回环同时可能有 IPv4（127.0.0.1）与 IPv6（::1）两种连接，两张表都查。
	if pid := holderPIDFromTCP4(uint16(port)); pid > 0 {
		return pid
	}
	return holderPIDFromTCP6(uint16(port))
}

// holderPIDFromTCP4 在 IPv4 TCP 表里按「本地端口 == 源端口、远端是回环」找所有者 PID。
func holderPIDFromTCP4(clientPort uint16) int {
	rows, err := getTCP4Table()
	if err != nil {
		return 0
	}
	for i := range rows {
		row := &rows[i]
		if tcpPortOf(row.LocalPort) != clientPort {
			continue
		}
		if !isLoopbackIPv4(row.RemoteAddr) {
			continue
		}
		return int(row.OwningPID)
	}
	return 0
}

// holderPIDFromTCP6 在 IPv6 TCP 表里做同样的反查（::1 连接走这张表）。
func holderPIDFromTCP6(clientPort uint16) int {
	rows, err := getTCP6Table()
	if err != nil {
		return 0
	}
	for i := range rows {
		row := &rows[i]
		if tcpPortOf(row.LocalPort) != clientPort {
			continue
		}
		if !isLoopbackIPv6(row.RemoteAddr) {
			continue
		}
		return int(row.OwningPID)
	}
	return 0
}

// ---------- T22 加固第二轮（P1 身份层）：反查「连到本服务」的客户端 PID + 镜像路径 ----------

// CallerPIDForLoopback 反查连到本服务的**客户端进程** PID（身份校验用）。
//
// 与 HolderPID 的区别：HolderPID 只按客户端源端口匹配（回环连接里服务端侧那行的
// 本地端口是服务端口、不会撞上客户端临时端口，所以够用）；身份校验必须更严格，
// 同时要求**远端端口 == 本服务监听端口**，确保拿到的是「本连接」客户端侧那一行，
// 而不是同端口的其它连接。
//
// 非回环来源、参数非法、查表失败都返回 0 —— 调用方按「身份不可信」fail-closed 处理。
func CallerPIDForLoopback(serverPort int, remoteAddr string) int {
	if serverPort <= 0 || serverPort > 65535 {
		return 0
	}
	host, portStr, err := net.SplitHostPort(strings.TrimSpace(remoteAddr))
	if err != nil {
		return 0
	}
	ip := net.ParseIP(strings.Trim(host, "[]"))
	if ip == nil || !ip.IsLoopback() {
		return 0
	}
	clientPort, err := strconv.Atoi(portStr)
	if err != nil || clientPort <= 0 || clientPort > 65535 {
		return 0
	}
	if pid := callerPIDFromTCP4(uint16(clientPort), uint16(serverPort)); pid > 0 {
		return pid
	}
	return callerPIDFromTCP6(uint16(clientPort), uint16(serverPort))
}

// callerPIDFromTCP4 在 IPv4 表里找「客户端侧」那一行：
// 本地端口 = 客户端临时端口、远端端口 = 服务监听端口、两端都是回环。
func callerPIDFromTCP4(clientPort, serverPort uint16) int {
	rows, err := getTCP4Table()
	if err != nil {
		return 0
	}
	for i := range rows {
		row := &rows[i]
		if tcpPortOf(row.LocalPort) != clientPort || tcpPortOf(row.RemotePort) != serverPort {
			continue
		}
		if !isLoopbackIPv4(row.LocalAddr) || !isLoopbackIPv4(row.RemoteAddr) {
			continue
		}
		return int(row.OwningPID)
	}
	return 0
}

// callerPIDFromTCP6 在 IPv6 表里做同样的匹配（::1 连接）。
func callerPIDFromTCP6(clientPort, serverPort uint16) int {
	rows, err := getTCP6Table()
	if err != nil {
		return 0
	}
	for i := range rows {
		row := &rows[i]
		if tcpPortOf(row.LocalPort) != clientPort || tcpPortOf(row.RemotePort) != serverPort {
			continue
		}
		if !isLoopbackIPv6(row.LocalAddr) || !isLoopbackIPv6(row.RemoteAddr) {
			continue
		}
		return int(row.OwningPID)
	}
	return 0
}

// ProcessImagePath 取进程的镜像路径（QueryFullProcessImageNameW）。
//
// 身份层拿它与 pin 里的安装路径比对；打不开进程 / 查询失败一律返回 error，
// 调用方按身份不可信 fail-closed 处理（不回显 PID/路径细节给客户端）。
func ProcessImagePath(pid int) (string, error) {
	if pid <= 0 || pid > math.MaxUint32 {
		return "", fmt.Errorf("非法 PID：%d", pid)
	}
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return "", fmt.Errorf("打开进程 %d 失败：%w", pid, err)
	}
	defer func() { _ = windows.CloseHandle(h) }()
	buf := make([]uint16, windows.MAX_PATH)
	size := uint32(windows.MAX_PATH) // G115：长度即常量 MAX_PATH，不经过 len() 转换
	if err := windows.QueryFullProcessImageName(h, 0, &buf[0], &size); err != nil {
		// 路径可能超过 MAX_PATH：放宽到 32767 再试一次（QueryFullProcessImageNameW
		// 的 size 参数是「字符数」；缓冲区按 2 倍 MAX_PATH 起再放大）。
		buf = make([]uint16, 32767)
		size = 32767 // 同上：长度即上文的常量
		if err2 := windows.QueryFullProcessImageName(h, 0, &buf[0], &size); err2 != nil {
			return "", fmt.Errorf("查询进程 %d 镜像路径失败：%w", pid, err)
		}
	}
	if size == 0 {
		return "", fmt.Errorf("进程 %d 镜像路径为空", pid)
	}
	return windows.UTF16ToString(buf[:size]), nil
}

// getTCP4Table 拉取 TCP_TABLE_OWNER_PID_ALL（IPv4）。
func getTCP4Table() ([]mibTCPRowOwnerPID, error) {
	var buf []byte
	if err := getExtendedTCPTable(&buf, afInet); err != nil {
		return nil, err
	}
	if len(buf) < 4 {
		return nil, nil
	}
	n := *(*uint32)(unsafe.Pointer(&buf[0])) //nolint:gosec // G103: GetExtendedTcpTable 返回缓冲前 4 字节为行数，len(buf)>=4 已校验
	if n == 0 {
		return nil, nil
	}
	if uint64(4)+uint64(n)*uint64(unsafe.Sizeof(mibTCPRowOwnerPID{})) > uint64(len(buf)) {
		return nil, fmt.Errorf("TCP 表长度不合法：%d 行 / %d 字节", n, len(buf))
	}
	start := unsafe.Pointer(&buf[4])                              //nolint:gosec // G103: 行数组起点紧跟 4 字节计数，长度已按 n*行大小校验
	return unsafe.Slice((*mibTCPRowOwnerPID)(start), int(n)), nil //nolint:gosec // G103: 按 MIB_TCPROW_OWNER_PID 布局重解释同一缓冲，行数/长度已校验
}

// getTCP6Table 拉取 TCP_TABLE_OWNER_PID_ALL（IPv6）。
func getTCP6Table() ([]mibTCP6RowOwnerPID, error) {
	var buf []byte
	if err := getExtendedTCPTable(&buf, afInet6); err != nil {
		return nil, err
	}
	if len(buf) < 4 {
		return nil, nil
	}
	n := *(*uint32)(unsafe.Pointer(&buf[0])) //nolint:gosec // G103: GetExtendedTcpTable 返回缓冲前 4 字节为行数，len(buf)>=4 已校验
	if n == 0 {
		return nil, nil
	}
	if uint64(4)+uint64(n)*uint64(unsafe.Sizeof(mibTCP6RowOwnerPID{})) > uint64(len(buf)) {
		return nil, fmt.Errorf("TCP 表长度不合法：%d 行 / %d 字节", n, len(buf))
	}
	start := unsafe.Pointer(&buf[4])                               //nolint:gosec // G103: 行数组起点紧跟 4 字节计数，长度已按 n*行大小校验
	return unsafe.Slice((*mibTCP6RowOwnerPID)(start), int(n)), nil //nolint:gosec // G103: 按 MIB_TCP6ROW_OWNER_PID 布局重解释同一缓冲，行数/长度已校验
}

// getExtendedTCPTable 调用 GetExtendedTcpTable 拿原始表（先查所需大小再分配）。
//
// GetExtendedTcpTable 的两种调用约定（传 NULL 取大小 → 再传缓冲区取值）与
// Windows 上常见的其它 iphlpapi 接口一致；错误码用 r0 直接返回（0 = NO_ERROR）。
func getExtendedTCPTable(buf *[]byte, af uint32) error {
	var size uint32
	r0, _, _ := procGetExtendedTcpTable.Call(
		0,
		uintptr(unsafe.Pointer(&size)), //nolint:gosec // G103: GetExtendedTcpTable 首查栈上出参 &size，调用期间有效
		0,
		uintptr(af),
		uintptr(tcpTableOwnerPIDAll),
		0,
	)
	if r0 != errorInsufficientBuffer {
		if r0 != 0 {
			return fmt.Errorf("GetExtendedTcpTable 取大小失败：错误码 %d", r0)
		}
		if size == 0 {
			*buf = nil
			return nil
		}
	}
	raw := make([]byte, size)
	r0, _, _ = procGetExtendedTcpTable.Call(
		uintptr(unsafe.Pointer(&raw[0])), //nolint:gosec // G103: 内核出参缓冲 raw，调用后仍以 raw[:size] 使用、保活有效
		uintptr(unsafe.Pointer(&size)),   //nolint:gosec // G103: GetExtendedTcpTable 栈上 in/out 出参 &size（实际长度），调用期间有效
		0,
		uintptr(af),
		uintptr(tcpTableOwnerPIDAll),
		0,
	)
	if r0 != 0 {
		return fmt.Errorf("GetExtendedTcpTable 失败：错误码 %d", r0)
	}
	*buf = raw[:size]
	return nil
}

// tcpPortOf 把 MIB_TCPROW 里的端口字段还原成主机字节序端口。
//
// 字段是 DWORD，低 16 位按网络字节序（大端）存放端口；x86 小端读进来后字节序相反，
// 所以低 16 位内做一次字节交换。高 16 位恒为 0，直接忽略。
func tcpPortOf(v uint32) uint16 {
	lo := uint16(v & 0xFFFF)
	return lo<<8 | lo>>8
}

// isLoopbackIPv4 判断网络字节序的 IPv4 地址是否 127.0.0.0/8。
func isLoopbackIPv4(addr uint32) bool {
	// 127.0.0.1 在网络字节序里是 0x0100007F（小端读内存）→ 高字节是第一个八位组。
	return byte(addr&0xFF) == 127
}

// isLoopbackIPv6 判断 IPv6 地址是否 ::1。
func isLoopbackIPv6(addr [16]byte) bool {
	for i := 0; i < 15; i++ {
		if addr[i] != 0 {
			return false
		}
	}
	return addr[15] == 1
}
