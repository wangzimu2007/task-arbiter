package devices

import (
	"runtime"
	"time"
)

// 告警阈值与缓存/超时参数。前端 devices.js 的展示口径与 docs/DEVICES.md 引用同一组值；
// 阈值只影响 warnings 文案，**不参与任何准入判定**。
const (
	// DiskLowFreePct：任一磁盘剩余低于该百分比即告警（任务目标盘同样口径）。
	DiskLowFreePct = 5.0
	// BatteryLowPct：电池供电且电量低于该百分比即告警。
	BatteryLowPct = 30
	// GPUTempHighC：NVIDIA 温度达到该摄氏度即告警。
	GPUTempHighC = 85
	// GPUPowerHighPct：NVIDIA 功耗达到上限的该百分比即告警。
	GPUPowerHighPct = 90.0

	// DefaultTTL 是整体快照的缓存时间（UI 每几秒拉一次 /api/state，避免重复探测）。
	DefaultTTL = 8 * time.Second
	// NvidiaTimeout 是单次 nvidia-smi 的超时上限。
	NvidiaTimeout = 2 * time.Second
	// SectionTimeout 是单类探测的默认超时上限（防止个别 API 卡住整体快照）。
	SectionTimeout = 3 * time.Second
	// CollectTimeout 是整轮探测（所有类别并发）的总超时上限。
	CollectTimeout = 6 * time.Second
)

// Snapshot 是一次设备事实采样。所有分类各自带 Available/Error：
//   - Available=false 表示这一类没拿到（或非 Windows），数值字段保持零值；
//   - 数值字段能用指针的尽量用指针（nil = 未知，0 = 真的是 0）。
type Snapshot struct {
	// OK 表示「本轮至少拿到一类设备事实」；非 Windows / 全部失败时为 false。
	OK bool `json:"ok"`
	// Platform 是运行平台（windows / linux / darwin …）。
	Platform string `json:"platform"`
	// At 是采样完成时间（RFC3339，本地时区）。
	At string `json:"at"`
	// DurationMS 是本轮实际耗时（毫秒）；命中缓存时保留上一轮的值。
	DurationMS int64 `json:"durationMs"`

	GPUs          []GPU  `json:"gpus"`
	GPUsAvailable bool   `json:"gpusAvailable"`
	GPUsError     string `json:"gpusError,omitempty"`
	// GPUSource 说明 GPU 列表来源：dxgi / nvidia-smi / none。
	GPUSource string `json:"gpuSource,omitempty"`
	// GPUDuplicates 是 DXGI 枚举到的「同型号重复适配器」个数（Hyper-V/WSL 或
	// 显示复用会让同一张卡出现多条）。GPU 列表保留全部事实并给 Duplicate 标记，
	// 前端只把非重复项当物理卡展示；T49 按卡分配时以 LUID 去重。
	GPUDuplicates int `json:"gpuDuplicates,omitempty"`

	Disks          []Disk `json:"disks"`
	DisksAvailable bool   `json:"disksAvailable"`
	DisksError     string `json:"disksError,omitempty"`

	Power          Power          `json:"power"`
	Network        Network        `json:"network"`
	Session        Session        `json:"session"`
	Virtualization Virtualization `json:"virtualization"`
	Security       Security       `json:"security"`
	Audio          Audio          `json:"audio"`
	// ADB 可选：Android 模拟器内部当前前台应用（adb shell dumpsys window）。
	// Enabled=false 时仅表示未启用；不影响其它字段与准入。
	ADB *AdbForeground `json:"adb,omitempty"`

	// Warnings 是服务端算好的告警（中文文案 + code + i18nKey + params）。
	// 前端优先用 i18nKey 本地化，缺 key 时回退 Message。
	Warnings []Warning `json:"warnings"`
	// Errors 记录本轮失败的探测（按类别），便于排障；不含任何本机绝对路径。
	Errors []string `json:"errors,omitempty"`
}

// GPU 是一张图形适配器（DXGI 枚举；NVIDIA 细节按名称/序号匹配）。
type GPU struct {
	Index int    `json:"index"`
	Name  string `json:"name"`
	// Vendor：nvidia / amd / intel / microsoft / other。
	Vendor   string `json:"vendor"`
	VendorID uint32 `json:"vendorId"`
	DeviceID uint32 `json:"deviceId"`
	// Kind：discrete / integrated / software / unknown。
	Kind       string `json:"kind"`
	Integrated bool   `json:"integrated"`
	Software   bool   `json:"software"`
	// DedicatedVRAMGB / SharedVRAMGB 来自 DXGI_ADAPTER_DESC（GiB，保留 1 位）。
	DedicatedVRAMGB float64 `json:"dedicatedVramGB"`
	SharedVRAMGB    float64 `json:"sharedVramGB"`
	// LUID 是适配器 LUID（"0xHIGH:0xLOW"），多卡按卡分配（T49）时的稳定标识。
	LUID string `json:"luid,omitempty"`
	// Duplicate 表示这是同一张物理卡被 DXGI 重复枚举出来的适配器（Hyper-V/WSL
	// GPU 分区或显示复用常见）：事实保留，前端不作为独立显卡展示。
	Duplicate bool   `json:"duplicate,omitempty"`
	Available bool   `json:"available"`
	Error     string `json:"error,omitempty"`
	// NVIDIA 仅在 nvidia-smi 可用且匹配到本卡时出现。
	NVIDIA *NvidiaGPU `json:"nvidia,omitempty"`
}

// NvidiaGPU 是 nvidia-smi 提供的细节；[N/A] / [Not Supported] 字段保持 nil。
type NvidiaGPU struct {
	Available bool   `json:"available"`
	Error     string `json:"error,omitempty"`
	Index     int    `json:"index"`
	Name      string `json:"name,omitempty"`

	MemoryTotalMB *float64 `json:"memoryTotalMB,omitempty"`
	MemoryUsedMB  *float64 `json:"memoryUsedMB,omitempty"`
	UtilPct       *int     `json:"utilPct,omitempty"`
	TempC         *int     `json:"tempC,omitempty"`
	PowerW        *float64 `json:"powerW,omitempty"`
	PowerLimitW   *float64 `json:"powerLimitW,omitempty"`
	EncoderPct    *int     `json:"encoderPct,omitempty"`
	DecoderPct    *int     `json:"decoderPct,omitempty"`
}

// Disk 是一个本地/可移动/网络卷。
type Disk struct {
	Path string `json:"path"` // 卷根路径（如系统盘根目录，带结尾反斜杠）
	// Letter 是盘符（"C:"）；非盘符挂载点可能为空。
	Letter string `json:"letter"`
	Label  string `json:"label"`
	// Filesystem 例如 NTFS / exFAT / FAT32。
	Filesystem string `json:"filesystem"`
	// DriveType：fixed / removable / remote / cdrom / ramdisk / unknown。
	DriveType  string  `json:"driveType"`
	TotalBytes uint64  `json:"totalBytes"`
	FreeBytes  uint64  `json:"freeBytes"`
	FreePct    float64 `json:"freePct"`
	// LowSpace 是服务端按 DiskLowFreePct 算好的标记（前端只用来标红，不重复算阈值）。
	LowSpace  bool   `json:"lowSpace"`
	Available bool   `json:"available"`
	Error     string `json:"error,omitempty"`
}

// Power 是交流电/电池状态（GetSystemPowerStatus）。
type Power struct {
	Available bool   `json:"available"`
	Error     string `json:"error,omitempty"`
	ACLine    bool   `json:"ac"`
	// ACKnown 为 false 表示 ACLineStatus 返回了「未知」。
	ACKnown        bool `json:"acKnown"`
	BatteryPresent bool `json:"batteryPresent"`
	// BatteryPercent 为 nil 表示未知（可能是台式机没有电池）。
	BatteryPercent  *int `json:"batteryPercent,omitempty"`
	BatteryCharging bool `json:"batteryCharging"`
	BatterySaver    bool `json:"batterySaver"`
	// BatteryTimeLeftMin 为 nil 表示未知/不适用。
	BatteryTimeLeftMin *int `json:"batteryTimeLeftMin,omitempty"`
}

// Network 是网络接口与计量状态（GetAdaptersAddresses + NetworkList 注册表媒体默认）。
type Network struct {
	Available bool   `json:"available"`
	Error     string `json:"error,omitempty"`
	// Connected 表示至少一块非虚拟、非回环的适配器处于 Up。
	Connected bool         `json:"connected"`
	Adapters  []NetAdapter `json:"adapters"`
	// MeteredKnown 表示本机是否读到了「媒体默认计量」配置；false 时 Adapter.MeteredKnown 均为 false。
	MeteredKnown bool `json:"meteredKnown"`
	// MeteredSource 说明计量数据来源（registry-default-media-cost / unavailable）。
	MeteredSource string `json:"meteredSource,omitempty"`
}

// NetAdapter 是一块网络适配器。
type NetAdapter struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	// Type：ethernet / wifi / vpn / virtual / other。
	Type string `json:"type"`
	Up   bool   `json:"up"`
	// LinkSpeedMbps 是发送链路速率（Mbps，0 = 未知）。
	LinkSpeedMbps uint64 `json:"linkSpeedMbps"`
	MAC           string `json:"mac,omitempty"`
	VPN           bool   `json:"vpn"`
	Virtual       bool   `json:"virtual"`
	// Metered 只在 MeteredKnown=true 时有意义（按媒体类型的默认计量配置，不是逐网络设置）。
	Metered      bool `json:"metered"`
	MeteredKnown bool `json:"meteredKnown"`
}

// Session 是当前登录会话状态（WTS + GetLastInputInfo）。
type Session struct {
	Available bool   `json:"available"`
	Error     string `json:"error,omitempty"`
	// Locked：当前控制台会话处于锁屏（WTSDisconnected）。
	Locked      bool `json:"locked"`
	LockedKnown bool `json:"lockedKnown"`
	// Remote：当前进程跑在远程桌面会话里（GetSystemMetrics(SM_REMOTESESSION)）。
	Remote      bool `json:"remote"`
	RemoteKnown bool `json:"remoteKnown"`
	// IdleSeconds 是距最近一次键鼠输入的秒数（nil = 取不到）。
	IdleSeconds *int64 `json:"idleSeconds,omitempty"`
	// DisplayOff 需要窗口消息注册电源通知；服务进程无窗口，T48 恒为 false 且 DisplayOffKnown=false。
	DisplayOff      bool `json:"displayOff"`
	DisplayOffKnown bool `json:"displayOffKnown"`
	// ConnectState 是 WTSConnectState 的原始值（0=Active，4=Disconnected …）。
	ConnectState int `json:"connectState"`
}

// Virtualization 是虚拟化能力与运行态（原生 API + 注册表 + 进程扫描）。
type Virtualization struct {
	Available bool   `json:"available"`
	Error     string `json:"error,omitempty"`
	// VTFirmwareEnabled：固件里开启了虚拟化（IsProcessorFeaturePresent(PF_VIRT_FIRMWARE_ENABLED)）。
	VTFirmwareEnabled bool `json:"vtFirmwareEnabled"`
	VTFirmwareKnown   bool `json:"vtFirmwareKnown"`
	// HyperVPresent：Hyper-V 相关服务进程（vmcompute.exe / vmms.exe）在跑。
	HyperVPresent bool `json:"hyperVPresent"`
	HyperVKnown   bool `json:"hyperVKnown"`
	// HyperVInstalled：系统里存在 Hyper-V 服务/管理组件（不要求正在运行）。
	HyperVInstalled bool `json:"hyperVInstalled"`
	// WHPXAvailable：系统存在 WinHvPlatform.dll（Windows Hypervisor Platform 已安装）。
	WHPXAvailable bool `json:"whpxAvailable"`
	WHPXKnown     bool `json:"whpxKnown"`
	// WSLRunning：wslservice / vmmemWSL / wsl.exe 在跑。
	WSLRunning bool `json:"wslRunning"`
	WSLKnown   bool `json:"wslKnown"`
	// Processes 是命中的虚拟化相关进程名（排障用）。
	Processes []string `json:"processes,omitempty"`
}

// Security 是 Defender / Windows Update 的「是否正在干活」（保守实现：拿不到就 Unknown）。
type Security struct {
	Available bool   `json:"available"`
	Error     string `json:"error,omitempty"`
	// DefenderScanning：MsMpEng.exe 在采样窗口内的 CPU 占用超过阈值。
	DefenderScanning      bool `json:"defenderScanning"`
	DefenderScanningKnown bool `json:"defenderScanningKnown"`
	// DefenderProcessCPUPct 是 MsMpEng.exe 在最近一个采样窗口占整机 CPU 的百分比。
	DefenderProcessCPUPct *float64 `json:"defenderProcessCpuPct,omitempty"`
	// DefenderRealtime：实时保护开关（注册表读不到时 Unknown）。
	DefenderRealtime      bool `json:"defenderRealtime"`
	DefenderRealtimeKnown bool `json:"defenderRealtimeKnown"`
	// WindowsUpdateBusy：TrustedInstaller.exe 在采样窗口内 CPU 占用超过阈值。
	WindowsUpdateBusy      bool     `json:"windowsUpdateBusy"`
	WindowsUpdateBusyKnown bool     `json:"windowsUpdateBusyKnown"`
	WindowsUpdateCPUPct    *float64 `json:"windowsUpdateCpuPct,omitempty"`
	// PendingReboot：Windows Update 等组件标记了「需要重启」。
	PendingReboot      bool `json:"pendingReboot"`
	PendingRebootKnown bool `json:"pendingRebootKnown"`
}

// Audio 是默认输出设备占用情况（WASAPI 会话枚举）。
// T48 不做 COM 会话枚举：拿不到就 unavailable，前端显示「不可用」而不是 0。
type Audio struct {
	Available bool   `json:"available"`
	Error     string `json:"error,omitempty"`
	// OutputBusy：有应用正在用默认输出设备（会议/语音）。
	OutputBusy      bool `json:"outputBusy"`
	OutputBusyKnown bool `json:"outputBusyKnown"`
	// Sessions 是默认输出设备上的音频会话数（未知时为 0 且 OutputBusyKnown=false）。
	Sessions int    `json:"sessions"`
	Source   string `json:"source,omitempty"`
}

// Warning 是一条设备事实警告。只用于展示，不参与准入。
type Warning struct {
	// Code 是稳定标识：disk_low / battery_low / …（前端可按 code 做样式）。
	Code string `json:"code"`
	// Level：info / warn / critical。
	Level string `json:"level"`
	// Message 是服务端生成的中文文案（前端缺 i18nKey 时的回退）。
	Message string `json:"message"`
	// I18nKey 是前端字典 key（devices.warn.*）。
	I18nKey string `json:"i18nKey"`
	// Params 是 i18n 占位符参数（只在文案里出现原始值）。
	Params map[string]any `json:"params,omitempty"`
}

// platform 返回运行平台字符串（与 runtime.GOOS 一致）。
func platform() string { return runtime.GOOS }

// round1 保留 1 位小数（显存/磁盘 GB 展示用）。
func round1(v float64) float64 {
	return float64(int64(v*10+0.5)) / 10
}

// boolPtr / intPtr / float64Ptr 是构造指针的小工具（JSON 里区分「0」与「未知」）。
func boolPtr(v bool) *bool          { return &v }
func intPtr(v int) *int             { return &v }
func float64Ptr(v float64) *float64 { return &v }
