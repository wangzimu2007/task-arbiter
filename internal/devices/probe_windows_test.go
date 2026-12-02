//go:build windows

package devices

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// 真机冒烟：不假设具体硬件，只断言「结构稳定、字段自洽、拿不到的明确标记」。
// 这些断言在开发机/CI 机器上都应通过；具体硬件数值由 T48 真机验收脚本另行核对。
func TestRealSnapshotOnWindows(t *testing.T) {
	p := NewProber()
	start := time.Now()
	s := p.Snapshot()
	if elapsed := time.Since(start); elapsed > CollectTimeout+3*time.Second {
		t.Fatalf("单轮采集耗时 %v，超过总体超时上限", elapsed)
	}
	if s.Platform != "windows" {
		t.Fatalf("Platform=%q，期望 windows", s.Platform)
	}
	if s.At == "" {
		t.Fatalf("At 不应为空")
	}
	if s.GPUs == nil || s.Disks == nil || s.Warnings == nil {
		t.Fatalf("切片不应为 nil")
	}
	b, err := json.Marshal(s)
	if err != nil {
		t.Fatalf("序列化失败：%v", err)
	}
	js := string(b)
	// 真机验收摘要（不含本机绝对路径；GPU/磁盘/网络只打名称与容量级信息）。
	for _, g := range s.GPUs {
		t.Logf("GPU: name=%q vendor=%s kind=%s vram=%.1fGB luid=%s nvidia=%v",
			g.Name, g.Vendor, g.Kind, g.DedicatedVRAMGB, g.LUID, g.NVIDIA != nil)
	}
	for _, d := range s.Disks {
		t.Logf("Disk: %s label=%q fs=%s type=%s total=%dGB free=%.1f%%",
			d.Letter, d.Label, d.Filesystem, d.DriveType, d.TotalBytes/(1024*1024*1024), d.FreePct)
	}
	t.Logf("Power: available=%v ac=%v battery=%v%%", s.Power.Available, s.Power.ACLine, ptrInt(s.Power.BatteryPercent))
	t.Logf("Network: available=%v connected=%v adapters=%d meteredKnown=%v",
		s.Network.Available, s.Network.Connected, len(s.Network.Adapters), s.Network.MeteredKnown)
	t.Logf("Session: available=%v locked=%v remote=%v idle=%v", s.Session.Available,
		s.Session.Locked, s.Session.Remote, ptrInt64(s.Session.IdleSeconds))
	t.Logf("Virtualization: vt=%v hyperv=%v installed=%v whpx=%v wsl=%v",
		s.Virtualization.VTFirmwareEnabled, s.Virtualization.HyperVPresent,
		s.Virtualization.HyperVInstalled, s.Virtualization.WHPXAvailable, s.Virtualization.WSLRunning)
	t.Logf("Security: defenderScan=%v known=%v wuBusy=%v known=%v pendingReboot=%v",
		s.Security.DefenderScanning, s.Security.DefenderScanningKnown,
		s.Security.WindowsUpdateBusy, s.Security.WindowsUpdateBusyKnown, s.Security.PendingReboot)
	t.Logf("Warnings=%d errors=%v", len(s.Warnings), s.Errors)
	for _, key := range []string{`"gpus"`, `"disks"`, `"power"`, `"network"`, `"session"`,
		`"virtualization"`, `"security"`, `"audio"`, `"warnings"`} {
		if !strings.Contains(js, key) {
			t.Errorf("JSON 缺字段 %s", key)
		}
	}

	// 磁盘：如果拿到了，每块盘都必须有盘符/路径/容量语义
	if s.DisksAvailable {
		if len(s.Disks) == 0 {
			t.Fatalf("DisksAvailable=true 却没有磁盘")
		}
		for _, d := range s.Disks {
			if d.Path == "" {
				t.Errorf("磁盘缺 Path：%+v", d)
			}
			if d.TotalBytes > 0 && d.FreeBytes > d.TotalBytes {
				t.Errorf("磁盘空闲大于总量：%+v", d)
			}
		}
	}
	// GPU：如果拿到了，每张卡必须有名称/厂商/类型
	if s.GPUsAvailable {
		if len(s.GPUs) == 0 {
			t.Fatalf("GPUsAvailable=true 却没有 GPU")
		}
		for _, g := range s.GPUs {
			if !g.Available {
				continue
			}
			if g.Name == "" || g.Vendor == "" || g.Kind == "" {
				t.Errorf("GPU 字段不完整：%+v", g)
			}
		}
	}
	// 网络：如果拿到了，适配器类型必须在枚举内
	if s.Network.Available {
		allowed := map[string]bool{"ethernet": true, "wifi": true, "vpn": true, "virtual": true, "other": true}
		for _, a := range s.Network.Adapters {
			if !allowed[a.Type] {
				t.Errorf("未知网络类型 %q：%+v", a.Type, a)
			}
		}
	}
	// 会话：锁屏/远程结论必须与 known 标记一致
	if s.Session.Available {
		if s.Session.Locked && !s.Session.LockedKnown {
			t.Errorf("locked=true 但 lockedKnown=false")
		}
		if s.Session.IdleSeconds != nil && *s.Session.IdleSeconds < 0 {
			t.Errorf("空闲秒数为负：%d", *s.Session.IdleSeconds)
		}
	}
	// 安全：首次采样（没有上一轮 CPU 增量）应明确 known=false，而不是报「没在扫描」
	if s.Security.Available && !s.Security.DefenderScanningKnown && s.Security.DefenderProcessCPUPct != nil {
		t.Errorf("known=false 时不应把 CPU 读数当成已知事实")
	}

	// 缓存：同一个 Prober 立刻再取应返回同一份（不重新探测）。
	first := s.At
	s2 := p.Snapshot()
	if s2.At != first {
		t.Fatalf("TTL 内应命中缓存，At 变化：%q -> %q", first, s2.At)
	}
}

// ptrInt / ptrInt64 只用于测试日志（nil 显示 <nil>，不伪造成 0）。
func ptrInt(p *int) any {
	if p == nil {
		return nil
	}
	return *p
}

func ptrInt64(p *int64) any {
	if p == nil {
		return nil
	}
	return *p
}
