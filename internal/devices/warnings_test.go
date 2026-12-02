package devices

import (
	"testing"
)

// healthySnapshot 是"完全没有告警"的基线：独显在线、充足电源、有线网络、已解锁。
func healthySnapshot() Snapshot {
	return Snapshot{
		OK:            true,
		GPUsAvailable: true,
		GPUs: []GPU{
			{Index: 0, Name: "NVIDIA GeForce RTX 4090", Vendor: "nvidia", Kind: "discrete", Available: true,
				NVIDIA: &NvidiaGPU{Available: true, TempC: intPtr(55), PowerW: float64Ptr(100), PowerLimitW: float64Ptr(450)}},
		},
		DisksAvailable: true,
		Disks: []Disk{
			{Letter: "C:", Path: "C:\\", TotalBytes: 1000, FreeBytes: 500, FreePct: 50, Available: true},
		},
		Power:   Power{Available: true, ACLine: true, ACKnown: true},
		Network: Network{Available: true, Connected: true, Adapters: []NetAdapter{{Name: "以太网", Type: "ethernet", Up: true}}},
		Session: Session{Available: true, Locked: false, LockedKnown: true, Remote: false, RemoteKnown: true},
	}
}

func warningCodes(ws []Warning) []string {
	out := make([]string, len(ws))
	for i, w := range ws {
		out[i] = w.Code
	}
	return out
}

func TestBuildWarningsHealthy(t *testing.T) {
	if ws := BuildWarnings(healthySnapshot(), nil); len(ws) != 0 {
		t.Fatalf("健康快照不应有告警，得到 %v", warningCodes(ws))
	}
}

func TestBuildWarningsDiskLowAndTarget(t *testing.T) {
	s := healthySnapshot()
	s.Disks = []Disk{
		{Letter: "C:", TotalBytes: 1000, FreeBytes: 120, FreePct: 12, Available: true}, // 正常
		{Letter: "D:", TotalBytes: 1000, FreeBytes: 40, FreePct: 4, LowSpace: true, Available: true},
		{Letter: "E:", TotalBytes: 1000, FreeBytes: 20, FreePct: 2, LowSpace: true, Available: true},
	}
	// 目标盘 = D:\AI\...  → D 走 target 文案，E 走通用文案
	ws := BuildWarnings(s, []string{"D:\\AI\\overnight-dev"})
	if len(ws) != 2 {
		t.Fatalf("应只有 2 条低空间告警，得到 %v", warningCodes(ws))
	}
	if ws[0].Code != "disk_low_target" || ws[0].Params["disk"] != "D:" {
		t.Fatalf("目标盘告警不对：%+v", ws[0])
	}
	if ws[0].Level != "critical" {
		t.Fatalf("低空间应为 critical：%+v", ws[0])
	}
	if ws[1].Code != "disk_low" || ws[1].Params["disk"] != "E:" {
		t.Fatalf("通用盘告警不对：%+v", ws[1])
	}
	// 参数齐全（前端 i18n 占位符要用）
	for _, k := range []string{"disk", "freePct", "freeGB"} {
		if _, ok := ws[0].Params[k]; !ok {
			t.Fatalf("目标盘告警缺少参数 %s", k)
		}
	}
}

func TestBuildWarningsDiskExactlyThreshold(t *testing.T) {
	s := healthySnapshot()
	s.Disks = []Disk{{Letter: "C:", TotalBytes: 1000, FreeBytes: 50, FreePct: 5, LowSpace: false, Available: true}}
	if ws := BuildWarnings(s, nil); len(ws) != 0 {
		t.Fatalf("正好 5%% 不应告警（阈值是 < 5%%），得到 %v", warningCodes(ws))
	}
}

func TestBuildWarningsBatteryAndSaver(t *testing.T) {
	s := healthySnapshot()
	s.Power = Power{Available: true, ACLine: false, ACKnown: true, BatteryPresent: true,
		BatteryPercent: intPtr(20), BatterySaver: true}
	ws := BuildWarnings(s, nil)
	codes := warningCodes(ws)
	if len(codes) != 2 || codes[0] != "battery_low" || codes[1] != "power_saver" {
		t.Fatalf("电池告警顺序/内容不对：%v", codes)
	}
	if ws[0].Params["pct"] != 20 {
		t.Fatalf("电量参数不对：%+v", ws[0].Params)
	}
	// 接交流电时即使电量低也不报（节电模式标记是另一条告警，这里一并清掉）
	s.Power.ACLine = true
	s.Power.BatterySaver = false
	if ws := BuildWarnings(s, nil); len(ws) != 0 {
		t.Fatalf("接电时不应报电池低电量，得到 %v", warningCodes(ws))
	}
}

func TestBuildWarningsNetwork(t *testing.T) {
	s := healthySnapshot()
	s.Network.Adapters = []NetAdapter{
		{Name: "WLAN", Type: "wifi", Up: true, Metered: true, MeteredKnown: true},
		{Name: "Tailscale", Type: "vpn", Up: true, VPN: true, Virtual: true},
		{Name: "Hyper-V", Type: "virtual", Up: true, Virtual: true}, // 虚拟网卡不算告警
	}
	ws := BuildWarnings(s, nil)
	codes := warningCodes(ws)
	if len(codes) != 2 || codes[0] != "metered_network" || codes[1] != "vpn_active" {
		t.Fatalf("网络告警不对：%v", codes)
	}
	if ws[0].Params["name"] != "WLAN" || ws[1].Params["name"] != "Tailscale" {
		t.Fatalf("网络告警参数不对：%+v %+v", ws[0].Params, ws[1].Params)
	}
	// 未 Up 的接口不报
	s.Network.Adapters = []NetAdapter{{Name: "WLAN", Type: "wifi", Up: false, Metered: true, MeteredKnown: true}}
	if ws := BuildWarnings(s, nil); len(ws) != 0 {
		t.Fatalf("断开接口不应报告警，得到 %v", warningCodes(ws))
	}
}

func TestBuildWarningsSession(t *testing.T) {
	s := healthySnapshot()
	s.Session = Session{Available: true, Locked: true, LockedKnown: true, Remote: true, RemoteKnown: true}
	ws := BuildWarnings(s, nil)
	codes := warningCodes(ws)
	if len(codes) != 2 || codes[0] != "session_locked" || codes[1] != "session_remote" {
		t.Fatalf("会话告警不对：%v", codes)
	}
	if ws[0].Level != "info" {
		t.Fatalf("锁屏应是 info（可安全跑前台）")
	}
}

func TestBuildWarningsGPUHeatAndPower(t *testing.T) {
	s := healthySnapshot()
	s.GPUs[0].NVIDIA = &NvidiaGPU{Available: true, TempC: intPtr(88), PowerW: float64Ptr(440), PowerLimitW: float64Ptr(450)}
	ws := BuildWarnings(s, nil)
	codes := warningCodes(ws)
	if len(codes) != 2 || codes[0] != "gpu_hot" || codes[1] != "gpu_power_high" {
		t.Fatalf("GPU 告警不对：%v", codes)
	}
	if ws[0].Params["tempC"] != 88 {
		t.Fatalf("温度参数不对：%+v", ws[0].Params)
	}
	if ws[1].Params["pct"].(float64) < 90 {
		t.Fatalf("功耗百分比不对：%+v", ws[1].Params)
	}
}

func TestBuildWarningsNoDiscreteGPU(t *testing.T) {
	s := healthySnapshot()
	s.GPUs = []GPU{{Index: 0, Name: "Intel(R) UHD Graphics", Vendor: "intel", Kind: "integrated", Integrated: true, Available: true}}
	ws := BuildWarnings(s, nil)
	if len(ws) != 1 || ws[0].Code != "no_discrete_gpu" || ws[0].Level != "info" {
		t.Fatalf("仅核显应提示 no_discrete_gpu（只提示不改准入），得到 %v", warningCodes(ws))
	}
}

func TestBuildWarningsGPUUnavailable(t *testing.T) {
	s := healthySnapshot()
	s.GPUsAvailable = false
	s.GPUs = nil
	ws := BuildWarnings(s, nil)
	if len(ws) != 1 || ws[0].Code != "gpu_unavailable" {
		t.Fatalf("GPU 不可用应有提示，得到 %v", warningCodes(ws))
	}
}

func TestBuildWarningsSecurity(t *testing.T) {
	s := healthySnapshot()
	s.Security = Security{
		Available:              true,
		DefenderScanning:       true,
		DefenderScanningKnown:  true,
		DefenderProcessCPUPct:  float64Ptr(80),
		WindowsUpdateBusy:      true,
		WindowsUpdateBusyKnown: true,
		WindowsUpdateCPUPct:    float64Ptr(30),
	}
	ws := BuildWarnings(s, nil)
	codes := warningCodes(ws)
	if len(codes) != 2 || codes[0] != "defender_scanning" || codes[1] != "windows_update_busy" {
		t.Fatalf("安全告警不对：%v", codes)
	}
	for _, w := range ws {
		if w.I18nKey == "" || w.Message == "" {
			t.Fatalf("告警必须带 i18nKey 与中文兜底文案：%+v", w)
		}
	}
}

func TestBuildWarningsTargetDrives(t *testing.T) {
	d := targetDrives([]string{"D:\\AI\\x", "e:/y", "", "/mnt/z"})
	if !d["D:"] || !d["D"] || !d["E:"] || !d["E"] {
		t.Fatalf("盘符归一失败：%v", d)
	}
	if len(d) != 4 {
		t.Fatalf("不应包含非盘符路径，得到 %v", d)
	}
}

func TestBuildWarningsAllHaveI18nKeys(t *testing.T) {
	s := healthySnapshot()
	s.GPUsAvailable = false
	s.Disks = []Disk{{Letter: "C:", TotalBytes: 100, FreeBytes: 1, FreePct: 1, LowSpace: true, Available: true}}
	s.Power = Power{Available: true, ACLine: false, ACKnown: true, BatteryPresent: true, BatteryPercent: intPtr(5), BatterySaver: true}
	s.Network.Adapters = []NetAdapter{{Name: "WLAN", Up: true, Metered: true, MeteredKnown: true, VPN: true}}
	s.Session = Session{Available: true, Locked: true, LockedKnown: true, Remote: true, RemoteKnown: true}
	s.Security = Security{Available: true, DefenderScanning: true, DefenderScanningKnown: true,
		WindowsUpdateBusy: true, WindowsUpdateBusyKnown: true}
	ws := BuildWarnings(s, nil)
	if len(ws) < 8 {
		t.Fatalf("组合场景应产生多条告警，得到 %v", warningCodes(ws))
	}
	for _, w := range ws {
		if w.Code == "" || w.I18nKey == "" || w.Message == "" || w.Level == "" {
			t.Fatalf("告警字段不完整：%+v", w)
		}
	}
}
