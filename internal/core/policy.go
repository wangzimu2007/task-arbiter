package core

import (
	"fmt"
	"sort"
	"strings"
)

// Probes 是平台探针的抽象。internal/adapters 提供 Windows 实现，测试里用假实现。
type Probes interface {
	Snapshot() ProbeResult
}

// ProbeResult 是一次采样结果。ok=false 表示探针不可用（必须 fail-closed）。
type ProbeResult struct {
	VramTotalGB float64
	VramUsedGB  float64
	VramUtilPct int
	VramOK      bool

	RamTotalGB float64
	RamFreeGB  float64
	RamLoadPct int
	RamOK      bool

	CPUUtilPct int
	CPUOK      bool

	// 检测到的游戏进程（前台被占用）。空表示空闲。
	Foreground   []string
	ForegroundOK bool
}

// AdmitConfig 是准入阈值，与 v1 的 POLICY 对齐。
type AdmitConfig struct {
	VramHeadroomGB float64 // 默认 2
	RamHeadroomGB  float64 // 默认 2

	GPUExclusiveLinePct int     // 默认 60
	GPUShareCeilingPct  int     // 默认 85
	SmallTaskMaxVramGB  float64 // 默认 6
	CPUGatePct          int     // 默认 95

	NeedDefaults map[string]Need // kind → 预算
}

// Need 是一类任务默认需要的资源。
type Need struct {
	VramGB float64 `json:"vramGB"`
	RamGB  float64 `json:"ramGB"`
}

// DefaultAdmitConfig 返回与 v1 一致的缺省阈值。
func DefaultAdmitConfig() AdmitConfig {
	return AdmitConfig{
		VramHeadroomGB:      2,
		RamHeadroomGB:       2,
		GPUExclusiveLinePct: 60,
		GPUShareCeilingPct:  85,
		SmallTaskMaxVramGB:  6,
		CPUGatePct:          95,
		NeedDefaults: map[string]Need{
			"game":    {8, 12},
			"game-bg": {10, 12},
			"model":   {22, 16},
			"image":   {20, 16},
			"video":   {22, 16},
			"audio":   {8, 8},
			"network": {0, 4},
			"content": {0, 4},
			"file":    {0, 2},
			"verify":  {0, 2},
			"signin":  {0, 4},
			"default": {0, 4},
		},
	}
}

func (c AdmitConfig) needFor(kind string, explicitVram, explicitRam *float64) Need {
	n := c.NeedDefaults[kind]
	if n == (Need{}) {
		n = c.NeedDefaults["default"]
	}
	if explicitVram != nil {
		n.VramGB = *explicitVram
	}
	if explicitRam != nil {
		n.RamGB = *explicitRam
	}
	return n
}

// reservedAmount 统计未还令牌占用的资源量（v1 的"借出未还"）。
func reservedAmount(st *State, kind string) float64 {
	var sum float64
	for _, d := range st.Debts {
		if d.Resource.Kind == kind && (d.State == DebtOpen || d.State == DebtRepaying) {
			sum += d.Resource.AmountGB
		}
	}
	return sum
}

// Admit 判定任务现在能不能启动。返回 (ok, reason)：
//
//	ok=false 时 reason 是给人看的中文原因（与 v1 对齐）。
func Admit(st *State, t *Task, p ProbeResult, cfg AdmitConfig) (bool, string) {
	if st == nil || t == nil {
		return false, "任务或状态为空"
	}

	// 1) 槽位
	if ok, why := Allocate(st.Leases, t.Resources, capacityOf(st)); !ok {
		return false, why
	}

	need := cfg.needFor(t.Kind, t.VramGB, t.RamGB)

	// 2) 前台探测：检测到游戏进程就不抢
	if _, wantsFG := t.Resources["foreground"]; wantsFG {
		if len(p.Foreground) > 0 {
			return false, "前台被占用（检测到 " + strings.Join(p.Foreground, "、") + "）"
		}
	}

	// 3) GPU 显存 + 算力
	if _, wantsGPU := t.Resources["gpu"]; wantsGPU {
		if !p.VramOK {
			return false, "GPU 探针不可用（degraded），拒绝准入"
		}
		real := p.VramTotalGB - p.VramUsedGB - reservedAmount(st, "vram")
		if need.VramGB > 0 && real < need.VramGB+cfg.VramHeadroomGB {
			return false, fmt.Sprintf("显存不足：真可用 %.1fGB < 需 %.1f+%.1fGB",
				real, need.VramGB, cfg.VramHeadroomGB)
		}
		if p.VramUtilPct >= cfg.GPUShareCeilingPct {
			return false, fmt.Sprintf("GPU 算力已占 %d%% ≥ %d%%", p.VramUtilPct, cfg.GPUShareCeilingPct)
		}
		if p.VramUtilPct > cfg.GPUExclusiveLinePct && need.VramGB > cfg.SmallTaskMaxVramGB {
			return false, fmt.Sprintf("GPU 算力 %d%%，只放小任务（需 ≤ %.0fGB）",
				p.VramUtilPct, cfg.SmallTaskMaxVramGB)
		}
	}

	// 4) 内存 + CPU
	if _, wantsCPU := t.Resources["cpu"]; wantsCPU {
		if !p.RamOK {
			return false, "内存探针不可用（degraded），拒绝准入"
		}
		realRam := p.RamFreeGB - reservedAmount(st, "ram")
		if realRam < need.RamGB+cfg.RamHeadroomGB {
			return false, fmt.Sprintf("内存不足：真可用 %.1fGB < 需 %.1f+%.1fGB",
				realRam, need.RamGB, cfg.RamHeadroomGB)
		}
		if p.CPUOK && p.CPUUtilPct >= cfg.CPUGatePct {
			return false, fmt.Sprintf("CPU 占用 %d%% ≥ %d%%，拒绝准入", p.CPUUtilPct, cfg.CPUGatePct)
		}
	}

	return true, ""
}

func capacityOf(st *State) map[string]int {
	cap := make(map[string]int, len(st.Resources))
	for k, v := range st.Resources {
		cap[k] = v.Capacity
	}
	return cap
}

// ---------- 优先级与让路 ----------

var priorityRank = map[string]int{"P0": 0, "P1": 1, "P2": 2, "P3": 3}

// PriorityRank 把 P0..P3 转成数字（越小越高）；未知按 P2。
func PriorityRank(p string) int {
	if r, ok := priorityRank[strings.ToUpper(strings.TrimSpace(p))]; ok {
		return r
	}
	return 2
}

// IsYieldable 判断这个任务是否可以让路：签到 / 前台游戏 / 手动任务都不让。
func IsYieldable(t *Task) bool {
	if t == nil {
		return true
	}
	if t.Manual {
		return false
	}
	k := strings.ToLower(t.Kind)
	if k == "signin" || k == "game" {
		return false
	}
	if strings.Contains(t.Title, "签到") {
		return false
	}
	return true
}

// CanPreempt 判断 requester 能否要求 holder 让路：
// 手动任务可抢任何可让路的；自动化只能插队更低优先级的（P0/P1 可插 P2/P3）。
func CanPreempt(requester, holder *Task) bool {
	if !IsYieldable(holder) {
		return false
	}
	if requester == nil {
		return false
	}
	if requester.Manual {
		return true
	}
	return PriorityRank(holder.Priority) > PriorityRank(requester.Priority)
}

// Blockers 返回与 need 冲突的租约（用于决定让路对象）。
func Blockers(leases []Lease, need map[string]int) []Lease {
	var out []Lease
	for _, l := range leases {
		for res := range need {
			if _, ok := l.Resources[res]; ok {
				out = append(out, l)
				break
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}
