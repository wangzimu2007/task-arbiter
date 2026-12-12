//go:build windows

package adapters

import (
	"strings"
	"sync"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// T90 资源趋势扩展采样：多 GPU（在 probes_windows.go 里）、磁盘读写、网络收发、
// 提交内存 / 页面文件使用率、各固定磁盘卷容量。
//
// 实现要点：
//   - 磁盘/网络/页面文件用 PDH 的 **English counter**（PdhAddEnglishCounterW），
//     中文 Windows 上 counter 路径也是英文，避免 localize 名称差异；
//   - 卷容量用 GetLogicalDrives + GetDriveTypeW + GetDiskFreeSpaceExW；
//   - 提交内存用 GlobalMemoryStatusEx（commit limit = ullTotalPageFile）；
//   - 所有采集失败都只是让对应字段缺失（nil/OK=false），绝不阻塞主流程。

var (
	pdhDLL = windows.NewLazySystemDLL("pdh.dll")

	procGetLogicalDrives    = kernel32.NewProc("GetLogicalDrives")
	procGetDriveTypeW       = kernel32.NewProc("GetDriveTypeW")
	procGetDiskFreeSpaceExW = kernel32.NewProc("GetDiskFreeSpaceExW")

	procPdhOpenQuery                 = pdhDLL.NewProc("PdhOpenQueryW")
	procPdhAddEnglishCounterW        = pdhDLL.NewProc("PdhAddEnglishCounterW")
	procPdhCollectQueryData          = pdhDLL.NewProc("PdhCollectQueryData")
	procPdhGetFormattedCounterValue  = pdhDLL.NewProc("PdhGetFormattedCounterValue")
	procPdhGetFormattedCounterArrayW = pdhDLL.NewProc("PdhGetFormattedCounterArrayW")
)

const (
	pdhFmtDouble = 0x00000200
	pdhMoreData  = 0x800007D2
	driveFixed   = 3 // GetDriveTypeW: DRIVE_FIXED
	maxVolumes   = 4 // 与 metrics 的固定卷槽位一致
)

// pdhFmtCounterValue 与 PDH_FMT_COUNTERVALUE 对齐（64 位）：DWORD CStatus + 4 字节
// 填充 + union（double 在偏移 8）。
type pdhFmtCounterValue struct {
	CStatus     uint32
	_           uint32
	DoubleValue float64
}

// pdhFmtItem 与 PDH_FMT_COUNTERVALUE_ITEM_W 对齐：LPWSTR szName + PDH_FMT_COUNTERVALUE。
type pdhFmtItem struct {
	SzName   *uint16
	FmtValue pdhFmtCounterValue
}

var (
	pdhOnce     sync.Once
	pdhMu       sync.Mutex
	pdhQuery    uintptr
	pdhInitOK   bool
	pdhDiskRead uintptr
	pdhDiskWrit uintptr
	pdhNetRx    uintptr
	pdhNetTx    uintptr
	pdhPagefile uintptr
)

func initPDH() {
	if unsafe.Sizeof(uintptr(0)) != 8 {
		return // 只支持 64 位（与发布目标一致）；32 位退化为无扩展指标
	}
	if err := procPdhOpenQuery.Find(); err != nil {
		return
	}
	var q uintptr
	if r, _, _ := procPdhOpenQuery.Call(0, 0, uintptr(unsafe.Pointer(&q))); r != 0 || q == 0 { //nolint:gosec // Windows PDH/WTS API 固定签名，调用经过封装
		return
	}
	add := func(path string) uintptr {
		p, err := windows.UTF16PtrFromString(path)
		if err != nil {
			return 0
		}
		var c uintptr
		if r, _, _ := procPdhAddEnglishCounterW.Call(q, uintptr(unsafe.Pointer(p)), 0, uintptr(unsafe.Pointer(&c))); r != 0 || c == 0 { //nolint:gosec // Windows PDH/WTS API 固定签名，调用经过封装
			return 0
		}
		return c
	}
	pdhDiskRead = add(`\PhysicalDisk(_Total)\Disk Read Bytes/sec`)
	pdhDiskWrit = add(`\PhysicalDisk(_Total)\Disk Write Bytes/sec`)
	pdhNetRx = add(`\Network Interface(*)\Bytes Received/sec`)
	pdhNetTx = add(`\Network Interface(*)\Bytes Sent/sec`)
	pdhPagefile = add(`\Paging File(_Total)\% Usage`)
	if pdhDiskRead == 0 && pdhNetRx == 0 && pdhPagefile == 0 {
		return
	}
	pdhQuery = q
	// 速率计数器需要两次 collect 才有值：先打一枪、稍后再来一次。
	_, _, _ = procPdhCollectQueryData.Call(q)
	time.Sleep(200 * time.Millisecond)
	_, _, _ = procPdhCollectQueryData.Call(q)
	pdhInitOK = true
}

func readPDHDouble(counter uintptr) (float64, bool) {
	if counter == 0 {
		return 0, false
	}
	var v pdhFmtCounterValue
	r, _, _ := procPdhGetFormattedCounterValue.Call(counter, pdhFmtDouble, 0, uintptr(unsafe.Pointer(&v))) //nolint:gosec // Windows PDH/WTS API 固定签名，调用经过封装
	if r != 0 || v.CStatus != 0 {
		return 0, false
	}
	return v.DoubleValue, true
}

func readPDHSum(counter uintptr) (float64, bool) {
	if counter == 0 {
		return 0, false
	}
	var size, count uint32
	r, _, _ := procPdhGetFormattedCounterArrayW.Call(counter, pdhFmtDouble,
		uintptr(unsafe.Pointer(&size)), uintptr(unsafe.Pointer(&count)), 0) //nolint:gosec // Windows PDH/WTS API 固定签名，调用经过封装
	if r != pdhMoreData || size == 0 || count == 0 {
		return 0, false
	}
	buf := make([]byte, size)
	r, _, _ = procPdhGetFormattedCounterArrayW.Call(counter, pdhFmtDouble,
		uintptr(unsafe.Pointer(&size)), uintptr(unsafe.Pointer(&count)), uintptr(unsafe.Pointer(&buf[0]))) //nolint:gosec // Windows PDH/WTS API 固定签名，调用经过封装
	if r != 0 {
		return 0, false
	}
	items := unsafe.Slice((*pdhFmtItem)(unsafe.Pointer(&buf[0])), int(count)) //nolint:gosec // pdhFmtItem 视图：buf 由 PDH API 填充并按返回 size 分配，count 为 API 返回元素数
	sum := 0.0
	ok := false
	for _, it := range items {
		name := ""
		if it.SzName != nil {
			name = windows.UTF16PtrToString(it.SzName)
		}
		ln := strings.ToLower(name)
		// 回环接口对系统总流量没有意义，且会引入大量空转字节。
		if strings.Contains(ln, "loopback") || strings.Contains(name, "回环") {
			continue
		}
		if it.FmtValue.CStatus == 0 {
			sum += it.FmtValue.DoubleValue
			ok = true
		}
	}
	return sum, ok
}

// extrasSample 是一次扩展采样的结果。
type extrasSample struct {
	volumes []core.VolumeStat

	diskReadKBps  float64
	diskWriteKBps float64
	diskOK        bool

	netRxKBps float64
	netTxKBps float64
	netOK     bool

	commitUsedMB  float64
	commitLimitMB float64
	commitOK      bool

	pagefilePct float64
	pagefileOK  bool
}

// queryExtras 采集磁盘/网络/提交内存/页面文件/卷容量。单次调用有 PDH collect，
// 调用方（Probes.Snapshot）按 2s 缓存，不会把 PDH 变成高频开销。
func queryExtras() extrasSample {
	var out extrasSample

	pdhOnce.Do(initPDH)
	if pdhInitOK {
		pdhMu.Lock()
		_, _, _ = procPdhCollectQueryData.Call(pdhQuery)
		if v, ok := readPDHDouble(pdhDiskRead); ok {
			out.diskReadKBps = v / 1024
			out.diskOK = true
		}
		if v, ok := readPDHDouble(pdhDiskWrit); ok {
			out.diskWriteKBps = v / 1024
			out.diskOK = true
		}
		if v, ok := readPDHSum(pdhNetRx); ok {
			out.netRxKBps = v / 1024
			out.netOK = true
		}
		if v, ok := readPDHSum(pdhNetTx); ok {
			out.netTxKBps = v / 1024
			out.netOK = true
		}
		if v, ok := readPDHDouble(pdhPagefile); ok {
			out.pagefilePct = v
			out.pagefileOK = true
		}
		pdhMu.Unlock()
	}

	out.volumes = queryVolumes()
	if used, limit, ok := queryCommit(); ok {
		out.commitUsedMB, out.commitLimitMB, out.commitOK = used, limit, true
	}
	return out
}

// queryVolumes 返回固定磁盘卷（最多 4 个，按盘符升序）。
func queryVolumes() []core.VolumeStat {
	if err := procGetLogicalDrives.Find(); err != nil {
		return nil
	}
	mask, _, _ := procGetLogicalDrives.Call()
	if mask == 0 {
		return nil
	}
	var out []core.VolumeStat
	for i := 0; i < 26 && len(out) < maxVolumes; i++ {
		if mask&(1<<uint(i)) == 0 {
			continue
		}
		name := string(rune('A'+i)) + ":"
		root, err := windows.UTF16PtrFromString(name + `\`)
		if err != nil {
			continue
		}
		if t, _, _ := procGetDriveTypeW.Call(uintptr(unsafe.Pointer(root))); t != driveFixed { //nolint:gosec // root 由 UTF16PtrFromString 分配的宽字符串，Go 指针调用期间保活
			continue
		}
		var freeAvail, total, totalFree uint64
		r, _, _ := procGetDiskFreeSpaceExW.Call(uintptr(unsafe.Pointer(root)), //nolint:gosec // GetDiskFreeSpaceEx 出参为栈上局部变量，调用期间存活
			uintptr(unsafe.Pointer(&freeAvail)), uintptr(unsafe.Pointer(&total)), uintptr(unsafe.Pointer(&totalFree))) //nolint:gosec // GetDiskFreeSpaceEx 出参为栈上局部变量，调用期间存活
		if r == 0 || total == 0 {
			continue
		}
		out = append(out, core.VolumeStat{
			Name:    name,
			TotalGB: float64(total) / (1024 * 1024 * 1024),
			FreeGB:  float64(totalFree) / (1024 * 1024 * 1024),
		})
	}
	return out
}

// queryCommit 返回提交内存已用/上限（MB）。
func queryCommit() (usedMB, limitMB float64, ok bool) {
	if err := procGlobalMemoryStatusEx.Find(); err != nil {
		return 0, 0, false
	}
	var ms memoryStatusEx
	ms.Length = uint32(unsafe.Sizeof(ms))
	r, _, _ := procGlobalMemoryStatusEx.Call(uintptr(unsafe.Pointer(&ms))) //nolint:gosec // 入参为栈上 MEMORYSTATUSEX，Length 已按结构大小设置，调用期间存活
	if r == 0 || ms.TotalPageFile == 0 || ms.AvailPageFile > ms.TotalPageFile {
		return 0, 0, false
	}
	const mb = 1024 * 1024
	return float64(ms.TotalPageFile-ms.AvailPageFile) / mb, float64(ms.TotalPageFile) / mb, true
}
