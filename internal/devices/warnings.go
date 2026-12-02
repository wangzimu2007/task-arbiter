package devices

import (
	"fmt"
	"path/filepath"
	"strings"
)

// BuildWarnings 把一次设备快照翻译成「展示用警告」。
//
// 规则（与 docs/DEVICES.md「警告口径」一致，**不参与任何准入判定**）：
//   - 任一磁盘剩余 < DiskLowFreePct（任务目标盘单独用 disk_low_target 文案）；
//   - 电池供电且电量 < BatteryLowPct；节电模式单独一条；
//   - 计量网络在 Up 状态；VPN 接口在 Up 状态；
//   - 当前会话锁屏 / 远程桌面；
//   - NVIDIA 温度 ≥ GPUTempHighC、功耗 ≥ 上限的 GPUPowerHighPct；
//   - Defender 正在扫描 / Windows Update 正在装；
//   - 没有独显（仅核显或软件适配器）— 只提示，不改准入；
//   - GPU 探测整体不可用（提示数据缺失，而不是伪造 0）。
//
// targetPaths 是「任务目标盘」的路径列表（服务端传数据目录，任务日志/备份都写在那里）；
// 为空时只按盘符做通用低空间告警。
func BuildWarnings(s Snapshot, targetPaths []string) []Warning {
	out := make([]Warning, 0, 12)
	targets := targetDrives(targetPaths)

	// 1) 磁盘：目标盘优先（同一块盘只出一条）。
	lowTarget := map[string]bool{}
	for _, d := range s.Disks {
		if !d.Available || d.TotalBytes == 0 {
			continue
		}
		if !d.LowSpace && d.FreePct >= DiskLowFreePct {
			continue
		}
		params := map[string]any{
			"disk":    d.Letter,
			"freePct": round1(d.FreePct),
			"freeGB":  round1(float64(d.FreeBytes) / (1024 * 1024 * 1024)),
		}
		if targets[strings.ToUpper(d.Letter)] || targets[strings.ToUpper(strings.TrimSuffix(d.Letter, ":"))] {
			lowTarget[d.Letter] = true
			out = append(out, Warning{
				Code:    "disk_low_target",
				Level:   "critical",
				Message: fmt.Sprintf("任务目标盘 %s 剩余 %.1f%%（可用 %.1f GB），低于 %.0f%% 阈值", d.Letter, d.FreePct, params["freeGB"].(float64), DiskLowFreePct),
				I18nKey: "devices.warn.diskLowTarget",
				Params:  params,
			})
		}
	}
	for _, d := range s.Disks {
		if !d.Available || d.TotalBytes == 0 || lowTarget[d.Letter] {
			continue
		}
		if !d.LowSpace && d.FreePct >= DiskLowFreePct {
			continue
		}
		out = append(out, Warning{
			Code:    "disk_low",
			Level:   "critical",
			Message: fmt.Sprintf("磁盘 %s 剩余 %.1f%%，低于 %.0f%% 阈值", d.Letter, d.FreePct, DiskLowFreePct),
			I18nKey: "devices.warn.diskLow",
			Params: map[string]any{
				"disk":    d.Letter,
				"freePct": round1(d.FreePct),
				"freeGB":  round1(float64(d.FreeBytes) / (1024 * 1024 * 1024)),
			},
		})
	}

	// 2) 电源。
	if p := s.Power; p.Available {
		if !p.ACLine && p.ACKnown && p.BatteryPresent && p.BatteryPercent != nil && *p.BatteryPercent < BatteryLowPct {
			out = append(out, Warning{
				Code:    "battery_low",
				Level:   "warn",
				Message: fmt.Sprintf("电池供电，电量 %d%%，低于 %d%%", *p.BatteryPercent, BatteryLowPct),
				I18nKey: "devices.warn.batteryLow",
				Params:  map[string]any{"pct": *p.BatteryPercent},
			})
		}
		if p.BatterySaver {
			out = append(out, Warning{
				Code:    "power_saver",
				Level:   "info",
				Message: "当前处于节电模式，后台/GPU 性能可能受限制",
				I18nKey: "devices.warn.powerSaver",
			})
		}
	}

	// 3) 网络：计量 / VPN。
	if n := s.Network; n.Available {
		for _, a := range n.Adapters {
			if !a.Up {
				continue
			}
			if a.Metered && a.MeteredKnown {
				out = append(out, Warning{
					Code:    "metered_network",
					Level:   "warn",
					Message: fmt.Sprintf("计量网络「%s」正在使用，大流量任务可能产生流量费用", a.Name),
					I18nKey: "devices.warn.meteredNetwork",
					Params:  map[string]any{"name": a.Name},
				})
			}
			if a.VPN {
				out = append(out, Warning{
					Code:    "vpn_active",
					Level:   "info",
					Message: fmt.Sprintf("VPN 接口「%s」正在使用，网络延迟/吞吐可能受影响", a.Name),
					I18nKey: "devices.warn.vpnActive",
					Params:  map[string]any{"name": a.Name},
				})
			}
		}
	}

	// 4) 会话：锁屏（可安全跑前台）/ 远程桌面。
	if ss := s.Session; ss.Available {
		if ss.Locked && ss.LockedKnown {
			out = append(out, Warning{
				Code:    "session_locked",
				Level:   "info",
				Message: "当前已锁屏：可安全运行前台任务",
				I18nKey: "devices.warn.sessionLocked",
			})
		}
		if ss.Remote && ss.RemoteKnown {
			out = append(out, Warning{
				Code:    "session_remote",
				Level:   "warn",
				Message: "当前是远程桌面会话：前台自动化可能影响远程操作",
				I18nKey: "devices.warn.sessionRemote",
			})
		}
	}

	// 5) GPU：温度 / 功耗 / 无独显 / 不可用。
	if !s.GPUsAvailable {
		out = append(out, Warning{
			Code:    "gpu_unavailable",
			Level:   "info",
			Message: "GPU 信息不可用（DXGI 与 nvidia-smi 均未返回数据）",
			I18nKey: "devices.warn.gpuUnavailable",
		})
	} else {
		hasDiscrete := false
		for _, g := range s.GPUs {
			if !g.Available {
				continue
			}
			if g.Kind == "discrete" {
				hasDiscrete = true
			}
			nv := g.NVIDIA
			if nv == nil || !nv.Available {
				continue
			}
			if nv.TempC != nil && *nv.TempC >= GPUTempHighC {
				out = append(out, Warning{
					Code:    "gpu_hot",
					Level:   "warn",
					Message: fmt.Sprintf("GPU「%s」温度 %d°C（≥ %d°C）", g.Name, *nv.TempC, GPUTempHighC),
					I18nKey: "devices.warn.gpuHot",
					Params:  map[string]any{"name": g.Name, "tempC": *nv.TempC},
				})
			}
			if nv.PowerW != nil && nv.PowerLimitW != nil && *nv.PowerLimitW > 0 {
				pct := *nv.PowerW / *nv.PowerLimitW * 100
				if pct >= GPUPowerHighPct {
					out = append(out, Warning{
						Code:    "gpu_power_high",
						Level:   "warn",
						Message: fmt.Sprintf("GPU「%s」功耗 %.0fW，已达上限 %.0fW 的 %.0f%%", g.Name, *nv.PowerW, *nv.PowerLimitW, pct),
						I18nKey: "devices.warn.gpuPowerHigh",
						Params:  map[string]any{"name": g.Name, "powerW": round1(*nv.PowerW), "limitW": round1(*nv.PowerLimitW), "pct": round1(pct)},
					})
				}
			}
		}
		if !hasDiscrete {
			out = append(out, Warning{
				Code:    "no_discrete_gpu",
				Level:   "info",
				Message: "仅检测到核显/软件适配器：GPU 任务会走兼容或拒绝（只提示，不改准入）",
				I18nKey: "devices.warn.noDiscreteGPU",
			})
		}
	}

	// 6) 安全 / 维护。
	if sec := s.Security; sec.Available {
		if sec.DefenderScanning && sec.DefenderScanningKnown {
			params := map[string]any{}
			msg := "Windows Defender 正在扫描"
			if sec.DefenderProcessCPUPct != nil {
				msg += fmt.Sprintf("（MsMpEng 占用约 %.0f%%）", *sec.DefenderProcessCPUPct)
				params["pct"] = round1(*sec.DefenderProcessCPUPct)
			}
			out = append(out, Warning{Code: "defender_scanning", Level: "info", Message: msg,
				I18nKey: "devices.warn.defenderScanning", Params: params})
		}
		if sec.WindowsUpdateBusy && sec.WindowsUpdateBusyKnown {
			params := map[string]any{}
			msg := "Windows Update 正在安装更新"
			if sec.WindowsUpdateCPUPct != nil {
				msg += fmt.Sprintf("（TrustedInstaller 占用约 %.0f%%）", *sec.WindowsUpdateCPUPct)
				params["pct"] = round1(*sec.WindowsUpdateCPUPct)
			}
			out = append(out, Warning{Code: "windows_update_busy", Level: "info", Message: msg,
				I18nKey: "devices.warn.windowsUpdateBusy", Params: params})
		}
	}

	return out
}

// targetDrives 把任务目标路径归一到盘符集合（"D:" 与 "D" 都收，便于匹配）。
//
// 只做盘符级判断：跨盘挂载/UNC 路径没有稳定盘符时返回空，不会误报。
func targetDrives(paths []string) map[string]bool {
	out := map[string]bool{}
	for _, p := range paths {
		v := strings.TrimSpace(p)
		if v == "" {
			continue
		}
		vol := filepath.VolumeName(v)
		if len(vol) >= 2 && vol[1] == ':' {
			out[strings.ToUpper(vol[:2])] = true
			out[strings.ToUpper(vol[:1])] = true
		}
	}
	return out
}
