//go:build windows

package devices

import (
	"fmt"
	"math"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

// 本文件是「系统事实」的原生采集：磁盘卷、电源、网络接口、当前会话。
// 全部只用 syscall / x/sys/windows（不引入第三方依赖、不启动 PowerShell、不抢前台）。

var (
	modKernel32                      = syscall.NewLazyDLL("kernel32.dll")
	modUser32                        = syscall.NewLazyDLL("user32.dll")
	modWtsapi32                      = syscall.NewLazyDLL("wtsapi32.dll")
	modIphlpapi                      = syscall.NewLazyDLL("iphlpapi.dll")
	procGetLogicalDrives             = modKernel32.NewProc("GetLogicalDrives")
	procGetDriveTypeW                = modKernel32.NewProc("GetDriveTypeW")
	procGetDiskFreeSpaceExW          = modKernel32.NewProc("GetDiskFreeSpaceExW")
	procGetVolumeInformationW        = modKernel32.NewProc("GetVolumeInformationW")
	procGetSystemPowerStatus         = modKernel32.NewProc("GetSystemPowerStatus")
	procGetTickCount64               = modKernel32.NewProc("GetTickCount64")
	procWTSGetActiveConsoleSessionID = modKernel32.NewProc("WTSGetActiveConsoleSessionId")
	procProcessIDToSessionID         = modKernel32.NewProc("ProcessIdToSessionId")
	procGetLastInputInfo             = modUser32.NewProc("GetLastInputInfo")
	procGetSystemMetrics             = modUser32.NewProc("GetSystemMetrics")
	procWTSQuerySessionInformationW  = modWtsapi32.NewProc("WTSQuerySessionInformationW")
	procWTSFreeMemory                = modWtsapi32.NewProc("WTSFreeMemory")
	procGetAdaptersAddresses         = modIphlpapi.NewProc("GetAdaptersAddresses")
)

// ---------- 磁盘卷 ----------

// enumDisks 用 GetLogicalDrives + GetDiskFreeSpaceEx + GetVolumeInformation 枚举卷。
//
// 跳过「无根目录」(driveType=1) 与没有介质的 CD-ROM；可移动/网络盘照常列出（带类型
// 标记）。单块盘取信息失败不会让整体失败：该条 available=false + error。
func enumDisks() ([]Disk, error) {
	mask, _, _ := procGetLogicalDrives.Call()
	if mask == 0 {
		return nil, fmt.Errorf("GetLogicalDrives 失败")
	}
	out := make([]Disk, 0, 6)
	for i := 0; i < 26; i++ {
		if mask&(1<<uint(i)) == 0 {
			continue
		}
		letter := string(rune('A' + i))
		root := letter + ":\\"
		rootPtr, err := syscall.UTF16PtrFromString(root)
		if err != nil {
			continue
		}
		driveTypeRaw, _, _ := procGetDriveTypeW.Call(uintptr(unsafe.Pointer(rootPtr))) //nolint:gosec // G103: GetDriveTypeW 固定签名接收 LPCWSTR；rootPtr 由 UTF16PtrFromString 分配，调用期间保活
		// G115：GetDriveTypeW 的返回值是 UINT（32 位），显式取低 32 位即文档定义的取值。
		driveType := uint32(driveTypeRaw & 0xffffffff)
		if driveType == 0 || driveType == 1 {
			continue // unknown / no root dir
		}
		d := Disk{Path: root, Letter: letter + ":", DriveType: diskTypeName(driveType)}

		var freeAvail, total, totalFree uint64
		ret, _, _ := procGetDiskFreeSpaceExW.Call(
			uintptr(unsafe.Pointer(rootPtr)),    //nolint:gosec // G103: GetDiskFreeSpaceExW 固定签名接收 LPCWSTR；rootPtr 调用期间保活
			uintptr(unsafe.Pointer(&freeAvail)), //nolint:gosec // G103: GetDiskFreeSpaceExW 栈上出参 &freeAvail，调用期间有效
			uintptr(unsafe.Pointer(&total)),     //nolint:gosec // G103: GetDiskFreeSpaceExW 栈上出参 &total，调用期间有效
			uintptr(unsafe.Pointer(&totalFree)), //nolint:gosec // G103: GetDiskFreeSpaceExW 栈上出参 &totalFree，调用期间有效
		)
		if ret == 0 {
			if driveType == 5 { // CD-ROM 无介质：跳过，不制造噪音
				continue
			}
			d.Error = "读取容量失败"
			out = append(out, d)
			continue
		}
		d.TotalBytes = total
		d.FreeBytes = totalFree
		d.FreePct = diskFreePct(total, totalFree)
		d.LowSpace = diskLow(total, totalFree)
		d.Available = true

		var labelBuf [261]uint16
		var fsBuf [64]uint16
		var serial, maxComponent, fsFlags uint32
		ok, _, _ := procGetVolumeInformationW.Call(
			uintptr(unsafe.Pointer(rootPtr)),      //nolint:gosec // G103: GetVolumeInformationW 固定签名接收 LPCWSTR；rootPtr 调用期间保活
			uintptr(unsafe.Pointer(&labelBuf[0])), //nolint:gosec // G103: GetVolumeInformationW 栈上定长缓冲 labelBuf 出参，调用期间有效
			uintptr(len(labelBuf)),
			uintptr(unsafe.Pointer(&serial)),       //nolint:gosec // G103: GetVolumeInformationW 栈上出参 &serial，调用期间有效
			uintptr(unsafe.Pointer(&maxComponent)), //nolint:gosec // G103: GetVolumeInformationW 栈上出参 &maxComponent，调用期间有效
			uintptr(unsafe.Pointer(&fsFlags)),      //nolint:gosec // G103: GetVolumeInformationW 栈上出参 &fsFlags，调用期间有效
			uintptr(unsafe.Pointer(&fsBuf[0])),     //nolint:gosec // G103: GetVolumeInformationW 栈上定长缓冲 fsBuf 出参，调用期间有效
			uintptr(len(fsBuf)),
		)
		if ok != 0 {
			d.Label = windows.UTF16ToString(labelBuf[:])
			d.Filesystem = windows.UTF16ToString(fsBuf[:])
		}
		out = append(out, d)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("没有可用的磁盘卷")
	}
	return out, nil
}

// ---------- 电源 ----------

// systemPowerStatus 与 SYSTEM_POWER_STATUS 布局一致。
type systemPowerStatus struct {
	ACLineStatus        uint8
	BatteryFlag         uint8
	BatteryLifePercent  uint8
	SystemStatusFlag    uint8
	BatteryLifeTime     uint32
	BatteryFullLifeTime uint32
}

const (
	batteryFlagNoBattery  = 0x80
	batteryFlagCharging   = 0x08
	batteryFlagUnknown    = 0xFF
	batteryPercentUnknown = 0xFF
)

// queryPower 读 GetSystemPowerStatus。拿不到/字段未知时用指针/known 标记，不伪造 0。
func queryPower() (Power, error) {
	var st systemPowerStatus
	ret, _, _ := procGetSystemPowerStatus.Call(uintptr(unsafe.Pointer(&st))) //nolint:gosec // G103: GetSystemPowerStatus 栈上出参 &st（SYSTEM_POWER_STATUS），调用期间有效
	if ret == 0 {
		return Power{}, fmt.Errorf("GetSystemPowerStatus 失败")
	}
	return parsePowerStatus(st), nil
}

// parsePowerStatus 把 SYSTEM_POWER_STATUS 映射成 Power（纯函数，便于测试）。
//
// ACLineStatus 语义（Windows SDK）：
//
//	0 = offline（电池供电），1 = online（交流电），255 = unknown。
//
// 旧实现把 1 当成电池供电、2 当交流电，导致插电笔记本/无电池台式机全部显示错；
// 2026-12-03 修正并加表驱动测试。
func parsePowerStatus(st systemPowerStatus) Power {
	p := Power{Available: true}
	switch st.ACLineStatus {
	case 0:
		p.ACLine, p.ACKnown = false, true
	case 1:
		p.ACLine, p.ACKnown = true, true
	case 255: // unknown：不猜，ACKnown=false
	default:
		p.ACKnown = false
	}
	p.BatteryPresent = st.BatteryFlag&batteryFlagNoBattery == 0 && st.BatteryFlag != batteryFlagUnknown
	if p.BatteryPresent {
		if st.BatteryLifePercent != batteryPercentUnknown {
			p.BatteryPercent = intPtr(int(st.BatteryLifePercent))
		}
		// 0xFF（未知）也带 0x08 位；只有确认有电池时才解析充电/剩余时间。
		p.BatteryCharging = st.BatteryFlag&batteryFlagCharging != 0
		if st.BatteryLifeTime != 0xFFFFFFFF && !p.BatteryCharging {
			p.BatteryTimeLeftMin = intPtr(int(st.BatteryLifeTime / 60))
		}
	}
	p.BatterySaver = st.SystemStatusFlag == 1
	return p
}

// ---------- 网络 ----------

// ipAdapterAddresses 与 IP_ADAPTER_ADDRESSES_LH（x64）布局一致的前半段。
// 只声明用到的字段；Length 字段保证不同版本下不会越界读（GetAdaptersAddresses 按它填）。
type ipAdapterAddresses struct {
	Length                uint32
	IfIndex               uint32
	Next                  *ipAdapterAddresses
	AdapterName           *byte
	FirstUnicastAddress   uintptr
	FirstAnycastAddress   uintptr
	FirstMulticastAddress uintptr
	FirstDnsServerAddress uintptr
	DnsSuffix             *uint16
	Description           *uint16
	FriendlyName          *uint16
	PhysicalAddress       [8]byte
	PhysicalAddressLength uint32
	Flags                 uint32
	Mtu                   uint32
	IfType                uint32
	OperStatus            uint32
	Ipv6IfIndex           uint32
	ZoneIndices           [16]uint32
	FirstPrefix           uintptr
	TransmitLinkSpeed     uint64
	ReceiveLinkSpeed      uint64
}

const (
	afUnspec = 0
	// GAA_FLAG_SKIP_ANYCAST | SKIP_MULTICAST | SKIP_DNS_SERVER
	gaaFlagsSkip        = 0x2 | 0x4 | 0x8
	errorBufferOverflow = 111
	ifOperStatusUp      = 1
)

// enumNetNetwork 枚举网络适配器并读计量媒体默认值（NetworkList 注册表兜底）。
func enumNetNetwork() (Network, error) {
	adapters, err := enumNetAdapters()
	if err != nil {
		return Network{}, err
	}
	costs, costsKnown := readDefaultMediaCost()
	n := Network{
		Available:    true,
		Adapters:     adapters,
		MeteredKnown: costsKnown,
	}
	if costsKnown {
		n.MeteredSource = "registry-default-media-cost"
	} else {
		n.MeteredSource = "unavailable"
	}
	for i := range n.Adapters {
		a := &n.Adapters[i]
		if costsKnown {
			a.Metered, a.MeteredKnown = mediaCostMetered(costs, a.Type)
		}
		if a.Up && !a.Virtual {
			n.Connected = true
		}
	}
	return n, nil
}

// enumNetAdapters 调 GetAdaptersAddresses（AF_UNSPEC）枚举适配器。
func enumNetAdapters() ([]NetAdapter, error) {
	var size uint32
	ret, _, _ := procGetAdaptersAddresses.Call(
		uintptr(afUnspec), uintptr(gaaFlagsSkip), 0, 0, uintptr(unsafe.Pointer(&size))) //nolint:gosec // G103: GetAdaptersAddresses 首查栈上出参 &size，调用期间有效
	// G115：GetAdaptersAddresses 返回 ULONG（32 位错误码），显式取低 32 位。
	code := uint32(ret & 0xffffffff)
	if code != errorBufferOverflow && ret != 0 {
		return nil, fmt.Errorf("GetAdaptersAddresses 取长度失败（%d）", code)
	}
	if size == 0 {
		return nil, fmt.Errorf("GetAdaptersAddresses 返回空长度")
	}
	var buf []byte
	for attempt := 0; attempt < 3; attempt++ {
		buf = make([]byte, size)
		ret, _, _ = procGetAdaptersAddresses.Call(
			uintptr(afUnspec), uintptr(gaaFlagsSkip), 0,
			uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&size))) //nolint:gosec // G103: 内核出参缓冲 buf 在函数内保活；&size 为其栈上 in/out 参数
		if uint32(ret&0xffffffff) == errorBufferOverflow {
			continue // 期间适配器变化，按新 size 重试
		}
		if ret != 0 {
			return nil, fmt.Errorf("GetAdaptersAddresses 失败（%d）", uint32(ret&0xffffffff))
		}
		break
	}
	if len(buf) == 0 {
		return nil, fmt.Errorf("GetAdaptersAddresses 没有返回数据")
	}

	out := make([]NetAdapter, 0, 8)
	for p := unsafe.Pointer(&buf[0]); p != nil; { //nolint:gosec // G103: 遍历 GetAdaptersAddresses 内核缓冲，buf 在函数内保活
		a := (*ipAdapterAddresses)(p)
		p = unsafe.Pointer(a.Next) //nolint:gosec // G103: Next 指向同一内核缓冲内的下一条，buf 保活期间有效
		if a.IfType == ifTypeLoopback {
			continue
		}
		name := ""
		if a.FriendlyName != nil {
			name = windows.UTF16ToString(unsafe.Slice(a.FriendlyName, 128)) //nolint:gosec // G103: FriendlyName 指向内核缓冲且 NUL 结尾；缓冲区在函数内保活
		}
		desc := ""
		if a.Description != nil {
			desc = windows.UTF16ToString(unsafe.Slice(a.Description, 256)) //nolint:gosec // G103: Description 指向内核缓冲且 NUL 结尾；缓冲区在函数内保活
		}
		typ, vpn, virtual := classifyNetAdapter(a.IfType, name, desc)
		speed := a.TransmitLinkSpeed
		if speed == 0 {
			speed = a.ReceiveLinkSpeed
		}
		// 断开/未就绪的适配器会返回 ULONG64 最大值（0xFFFF...）表示未知；
		// 不归一化会让前端显示 18446744073709 Mbps。
		if speed == ^uint64(0) || speed > 100_000_000_000 {
			speed = 0
		}
		macLen := int(a.PhysicalAddressLength)
		if macLen > len(a.PhysicalAddress) {
			macLen = len(a.PhysicalAddress)
		}
		out = append(out, NetAdapter{
			Name:          name,
			Description:   desc,
			Type:          typ,
			Up:            a.OperStatus == ifOperStatusUp,
			LinkSpeedMbps: speed / 1_000_000,
			MAC:           formatMAC(a.PhysicalAddress[:macLen]),
			VPN:           vpn,
			Virtual:       virtual,
		})
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("没有网络适配器")
	}
	return out, nil
}

// readDefaultMediaCost 读 NetworkList 的「按媒体类型的默认计量」注册表。
//
// 这是 T48 的**兜底**（规范允许 COM 或注册表）：只能反映媒体类型默认值，
// 逐网络的「设为按流量计费」开关需要 NetworkListManager COM，T48 不实现，
// 因此字段名与文档都明确 meteredKnown / meteredSource。
func readDefaultMediaCost() (map[string]uint32, bool) {
	k, err := registry.OpenKey(registry.LOCAL_MACHINE,
		`SOFTWARE\Microsoft\Windows NT\CurrentVersion\NetworkList\DefaultMediaCost`, registry.QUERY_VALUE)
	if err != nil {
		return nil, false
	}
	defer k.Close()
	out := map[string]uint32{}
	for _, name := range []string{"Default", "Ethernet", "WiFi", "3G", "4G"} {
		v, _, err := k.GetIntegerValue(name)
		if err == nil {
			if v > math.MaxUint32 {
				continue // G115 守卫：媒体成本只有 0/1/2，超出 uint32 说明注册表被改坏，跳过
			}
			out[name] = uint32(v)
		}
	}
	if len(out) == 0 {
		return nil, false
	}
	return out, true
}

// ---------- 会话 ----------

// WTSQuerySessionInformation 的信息类型。
const (
	wtsConnectState       = 8
	wtsClientProtocolType = 16
	wtsCurrentSessionID   = 0xFFFFFFFF
	smRemoteSession       = 0x1000
)

// wtsQuery 调 WTSQuerySessionInformationW（缓冲区由 WTS 分配，需 WTSFreeMemory）。
func wtsQuery(sessionID uint32, class uint32) ([]byte, error) {
	var buf *uint16
	var n uint32
	ret, _, _ := procWTSQuerySessionInformationW.Call(
		0, uintptr(sessionID), uintptr(class),
		uintptr(unsafe.Pointer(&buf)), uintptr(unsafe.Pointer(&n))) //nolint:gosec // G103: WTSQuerySessionInformationW 栈上出参 &buf/&n，调用期间有效
	if ret == 0 || buf == nil || n == 0 {
		return nil, fmt.Errorf("WTSQuerySessionInformation(%d) 失败", class)
	}
	defer func() { _, _, _ = procWTSFreeMemory.Call(uintptr(unsafe.Pointer(buf))) }() //nolint:gosec // WTSFreeMemory 释放固定缓冲区，参数由系统 API 返回
	out := make([]byte, n)
	copy(out, unsafe.Slice((*byte)(unsafe.Pointer(buf)), n)) //nolint:gosec // G103: buf 由 WTS 分配、n 为返回字节数，WTSFreeMemory 前完成拷贝
	return out, nil
}

// currentProcessSessionID 返回本进程所在会话（服务模式通常是 0）。
func currentProcessSessionID() uint32 {
	var sid uint32
	ret, _, _ := procProcessIDToSessionID.Call(uintptr(windows.GetCurrentProcessId()), uintptr(unsafe.Pointer(&sid))) //nolint:gosec // G103: ProcessIdToSessionId 栈上出参 &sid，调用期间有效
	if ret == 0 {
		return 0xFFFFFFFF
	}
	return sid
}

// querySession 读当前活动控制台会话的状态。
//
// 目的：服务跑在 Session 0 时也能报告用户桌面是否锁屏 / 是否远程桌面（T48 只展示，
// 用于「可安全跑前台任务 / 远程会话中」提示）。
func querySession() (Session, error) {
	sid, _, _ := procWTSGetActiveConsoleSessionID.Call()
	// G115：WTSGetActiveConsoleSessionId 返回 DWORD（32 位会话 ID），显式取低 32 位。
	sessionID := uint32(sid & 0xffffffff)
	if sessionID == wtsCurrentSessionID {
		return Session{}, fmt.Errorf("没有活动控制台会话")
	}
	s := Session{Available: true, DisplayOff: false, DisplayOffKnown: false}

	if data, err := wtsQuery(sessionID, wtsConnectState); err == nil {
		raw := make([]byte, 4)
		copy(raw, data)
		state := int(uint32(raw[0]) | uint32(raw[1])<<8 | uint32(raw[2])<<16 | uint32(raw[3])<<24)
		s.ConnectState = state
		switch state {
		case 0, 1: // Active / Connected
			s.Locked, s.LockedKnown = false, true
		case 4: // Disconnected：控制台会话断连 = 锁屏（或 RDP 断开）
			s.Locked, s.LockedKnown = true, true
		}
	} else {
		return s, err
	}

	if data, err := wtsQuery(sessionID, wtsClientProtocolType); err == nil {
		raw := make([]byte, 4)
		copy(raw, data)
		proto := uint32(raw[0]) | uint32(raw[1])<<8 | uint32(raw[2])<<16 | uint32(raw[3])<<24
		s.Remote, s.RemoteKnown = proto == 2, true // 2 = RDP；0 = 控制台，1 = ICA
	}
	if !s.RemoteKnown {
		// 兜底：当前进程所在会话是不是远程会话。
		v, _, _ := procGetSystemMetrics.Call(smRemoteSession)
		s.Remote, s.RemoteKnown = v != 0, true
	}

	// 空闲秒数只在「本进程就在该会话里」时有意义（服务在 Session 0 时取不到用户桌面输入）。
	if currentProcessSessionID() == sessionID {
		if idle, ok := idleSeconds(); ok {
			s.IdleSeconds = &idle
		}
	}
	return s, nil
}

// lastInputInfo 与 LASTINPUTINFO 布局一致。
type lastInputInfo struct {
	CbSize uint32
	DwTime uint32
}

// idleSeconds 返回距最近一次键鼠输入的秒数（GetLastInputInfo + GetTickCount64）。
func idleSeconds() (int64, bool) {
	var li lastInputInfo
	li.CbSize = uint32(unsafe.Sizeof(li))
	ret, _, _ := procGetLastInputInfo.Call(uintptr(unsafe.Pointer(&li))) //nolint:gosec // G103: GetLastInputInfo 栈上出参 &li（LASTINPUTINFO），调用期间有效
	if ret == 0 {
		return 0, false
	}
	now, _, _ := procGetTickCount64.Call()
	// dwTime 是 32 位 tick，按 2^32 取模求差（跨 49.7 天回绕也正确）。
	delta := uint32(now&0xffffffff) - li.DwTime
	return int64(delta / 1000), true
}
