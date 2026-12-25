package core

import (
	"fmt"
	"maps"
	"math"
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

	// CPUPerCorePct 是每个逻辑核的利用率（同一次采样窗口内相邻样本 delta 的平均）。
	// 非 Windows（或 NtQuerySystemInformation 取不到数据）时为 nil —— 客户端必须能容忍缺失。
	CPUPerCorePct []int
	// CPUMaxCorePct 是所有逻辑核里最高的利用率（0 = 没有单核数据）。
	//
	// 它**不参与** CPU 门限判定：门限看的是总体 CPUUtilPct。单核峰值只用于解释
	// 「为什么某台机器看起来有个核心很忙、但总体占用很低」，不构成拒绝准入的理由。
	CPUMaxCorePct int
	// CPUPerCoreAvg30s 是每个逻辑核**最近约 30 秒**的滚动平均利用率（T46）。
	//
	// 与 CPUPerCorePct 的区别：后者是单次采样窗口（约 200ms）的平均，
	// 前者由探针的滚动窗口维护（采样器每 5s 一次，窗口 30s），用于放置建议里
	// 「避开近 30s 高占用的核」。数据不足时退化为最近一次瞬时值；
	// 非 Windows / 探针不支持时为 nil（客户端必须能容忍缺失）。
	CPUPerCoreAvg30s []int

	// 检测到的游戏进程（进程存在，仅展示/辅助；P0 起不再单独作为前台拒绝依据）。
	Foreground   []string
	ForegroundOK bool
	// 以下来自用户会话 provider 的真实前台事实；ForegroundKnown=false 表示未知。
	ForegroundKnown     bool
	ForegroundPID       int
	ForegroundProcess   string
	ForegroundTitle     string
	ForegroundPath      string
	ForegroundSessionID uint32
	ForegroundIsGame    bool
	// ForegroundIdleSec / ForegroundLocked 来自用户会话 provider，用于“用户空闲”判定。
	ForegroundIdleSec int64
	ForegroundLocked  bool
	// ForegroundAway 表示当前命中用户声明的可用/离开块（currentAway）；由服务端派生。
	ForegroundAway bool
	// ForegroundBypass 是服务端已确认 takeover/manual 后的一次性放行标记（内存态）。
	ForegroundBypass bool

	// ---- T90 资源趋势扩展：只用于历史采样，不参与任何准入/调度判定 ----
	// GPUs 是每张 NVIDIA 卡的明细（多卡时逐个列出，最多 4 张）。
	GPUs []GPUStat
	// Volumes 是固定磁盘卷的容量（最多 4 个，按盘符升序）。
	Volumes []VolumeStat
	// Disk* 是系统总磁盘读写速度（KB/s；PDH English counter）。
	DiskReadKBps  float64
	DiskWriteKBps float64
	DiskOK        bool
	// Net* 是系统总网络收发速度（KB/s；所有非回环接口求和）。
	NetRxKBps float64
	NetTxKBps float64
	NetOK     bool
	// Commit* 是提交内存（MB）；PagefilePct 是页面文件使用率（%）。
	CommitUsedMB  float64
	CommitLimitMB float64
	CommitOK      bool
	PagefilePct   float64
	PagefileOK    bool
}

// GPUStat 是一张 GPU 的瞬时状态（T90 趋势采样用）。
type GPUStat struct {
	Name        string
	VRAMTotalGB float64
	VRAMUsedGB  float64
	UtilPct     int
	TempC       float64
	PowerW      float64
	ClockMHz    float64
}

// VolumeStat 是一个固定磁盘卷的容量（T90 趋势采样用）。
type VolumeStat struct {
	Name    string
	TotalGB float64
	FreeGB  float64
}

// AdmitConfig 是准入阈值，与 v1 的 POLICY 对齐。
type AdmitConfig struct {
	VramHeadroomGB float64 // 默认 2
	// ExclusiveVramHeadroomGB 是独占 GPU 任务使用的安全余量；默认 0.5。
	// 只对 Task.ExclusiveGPU 生效，不降低普通任务的 2GB 全局余量。
	ExclusiveVramHeadroomGB float64
	RamHeadroomGB           float64 // 默认 2

	GPUExclusiveLinePct int     // 默认 60
	GPUShareCeilingPct  int     // 默认 85
	SmallTaskMaxVramGB  float64 // 默认 6
	CPUGatePct          int     // 默认 95

	// IGPUSharedBudgetGB 是核显可用的共享显存预算上限（T49 按卡分配）。
	//
	// 核显没有独立的「已用显存」可言，走的是系统内存（Windows 的共享显存池），
	// 所以按卡准入时用 min(IGPUSharedBudgetGB, RAM/4) 作为该卡的「可用显存」，
	// 并只放小任务（≤ SmallTaskMaxVramGB）。0 = 用默认值（8）。
	// 它只影响「按卡模式」下的核显判定，不改变旧聚合路径的任何阈值。
	IGPUSharedBudgetGB float64 // 默认 8

	NeedDefaults map[string]Need // kind → 预算
}

// Need 是一类任务默认需要的资源。
type Need struct {
	VramGB float64 `json:"vramGB"`
	RamGB  float64 `json:"ramGB"`
}

// MaxTaskResourceGB 是单个任务显式声明的 vramGB / ramGB 上限（GB）。
//
// API 入口按它做 400 校验（T77）；core 侧不依赖 handler，也做非负 clamp ——
// 见 clampNeedNonNegative。
const MaxTaskResourceGB = 128

// clampNeedNonNegative 把任务预算里的负值 / NaN 归零（T77 双层兜底）。
//
// 为什么需要：Admit 的显存判定是 `need.VramGB > 0` 才比较、内存判定是
// `realRam < need.RamGB+headroom`。负值会让两处比较都失去意义（例如 ramGB=-1 时
// 1GB 空闲也能通过内存闸门）。API 入口已经 400 拦掉负值，这里再兜一层，
// 保证其它写入口 / 历史数据不会重新引入这个洞。
func clampNeedNonNegative(n Need) Need {
	n.VramGB = clampNonNegative(n.VramGB)
	n.RamGB = clampNonNegative(n.RamGB)
	return n
}

// clampNonNegative 把单个预算值收成非负（NaN 视为 0）。
func clampNonNegative(v float64) float64 {
	if math.IsNaN(v) || v < 0 {
		return 0
	}
	return v
}

// DefaultAdmitConfig 返回与 v1 一致的缺省阈值。
func DefaultAdmitConfig() AdmitConfig {
	return AdmitConfig{
		VramHeadroomGB:          2,
		ExclusiveVramHeadroomGB: 0.5,
		RamHeadroomGB:           2,
		GPUExclusiveLinePct:     60,
		GPUShareCeilingPct:      85,
		SmallTaskMaxVramGB:      6,
		CPUGatePct:              95,
		IGPUSharedBudgetGB:      8,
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

// NeedFor 是 needFor 的导出形式：按 kind + 显式 vramGB/ramGB 算任务预算。
//
// T49 的按卡准入要用同一个预算判断「这张卡放不放得下」，必须与 Admit 同源，
// 不能另写一份 kind→显存 的映射。
//
// T77：显式预算在这里 clamp 成非负 —— 按卡准入（gpucards.Resolve）也走这个入口，
// 不能让负值把「放得下/放不下」的判定带偏。
func (c AdmitConfig) NeedFor(kind string, explicitVram, explicitRam *float64) Need {
	return clampNeedNonNegative(c.needFor(kind, explicitVram, explicitRam))
}

// reservedAmount 统计未还令牌占用的资源量（v1 的"借出未还"）。
func reservedAmount(st *State, kind string) float64 {
	return ReservedAmount(st, kind)
}

// ReservedAmount 是「借出未还」的某类资源总量（kind = vram / ram / service）。
//
// v1 内部叫 reservedAmount；T49 按卡准入需要按卡扣减同一份数字，所以导出。
func ReservedAmount(st *State, kind string) float64 {
	if st == nil {
		return 0
	}
	var sum float64
	for _, d := range st.Debts {
		if d.Resource.Kind == kind && (d.State == DebtOpen || d.State == DebtRepaying) {
			sum += d.Resource.AmountGB
		}
	}
	return sum
}

// CPU 可调度判定的唯一口径（/api/state 的 ledger.cpu.verdict 与 schedulable 都从这来）。
//
//	slotsFree <= 0          → slots_exhausted（槽位名额用完了，与 CPU 忙不忙无关）
//	utilPct >= gatePct      → util_gate      （总体 CPU 利用率到门限）
//	否则                     → ok
//
// 注意顺序：槽位耗尽优先于利用率门限；两者都不能被「单核峰值」替代。
const (
	CPUOKVerdict      = "ok"
	CPUSlotsExhausted = "slots_exhausted"
	CPUUtilGate       = "util_gate"
)

// CPUVerdictOf 返回 CPU 判定。schedulable = (verdict == CPUOKVerdict)。
func CPUVerdictOf(slotsFree, utilPct, gatePct int) string {
	if slotsFree <= 0 {
		return CPUSlotsExhausted
	}
	if utilPct >= gatePct {
		return CPUUtilGate
	}
	return CPUOKVerdict
}

// Admit 判定任务现在能不能启动。返回 (ok, reason)：
//
//	ok=false 时 reason 是给人看的中文原因（与 v1 对齐）。
//
// ForegroundIdleBypassSec：用户连续无输入达到该秒数（或锁屏）时，前台视为空闲。
// 计划任务/自动链可在用户不在时合法获取前台；用户回来输入后立即恢复保护。
const ForegroundIdleBypassSec int64 = 300

// CPUSlotExempt 仅对不占前台的短任务免收 CPU 槽位。未知时长按普通任务处理。
func (t *Task) CPUSlotExempt() bool {
	_, foreground := t.Resources["foreground"]
	return t.Resources["cpu"] > 0 && t.DurationMin > 0 && t.DurationMin <= 15 && !foreground
}

func Admit(st *State, t *Task, p ProbeResult, cfg AdmitConfig) (bool, string) {
	if st == nil || t == nil {
		return false, "任务或状态为空"
	}
	cfg = AdmitConfigForTask(cfg, t)

	// 1) 只从槽位需求移除 CPU。后面的内存和 CPU 利用率检查仍读完整声明。
	slots := t.Resources
	if t.CPUSlotExempt() {
		slots = maps.Clone(slots)
		delete(slots, "cpu")
	}
	if ok, why := Allocate(st.Leases, slots, CapacityOf(st)); !ok {
		return false, why
	}

	// T77：预算在 Admit 里再 clamp 一次（与 NeedFor 同一口径，双层兜底）。
	need := clampNeedNonNegative(cfg.needFor(t.Kind, t.VramGB, t.RamGB))

	// 2) 前台探测：只认真实前台事实；进程存在不等于前台被占。
	//
	// P0：用户会话 provider 缺失时，若仍有已知游戏进程在跑，按 unknown 处理并
	// fail-closed（提示显式 takeover），不再把后台游戏当“前台被占用”。
	if _, wantsFG := t.Resources["foreground"]; wantsFG && !p.ForegroundBypass {
		userAway := p.ForegroundAway || p.ForegroundLocked || p.ForegroundIdleSec >= ForegroundIdleBypassSec
		if !userAway && p.ForegroundKnown {
			if p.ForegroundPID > 0 {
				name := p.ForegroundProcess
				if name == "" {
					name = "未知进程"
				}
				return false, "前台被用户占用（" + name + "）；需要桌面端批准 takeover"
			}
		} else if !userAway && !p.ForegroundKnown && len(p.Foreground) > 0 {
			return false, "前台被占用（探针不可用，检测到游戏进程 " + strings.Join(p.Foreground, "、") + "；需要桌面端上报真实前台或显式 takeover）"
		}
	}

	// 3) GPU 显存 + 算力
	if _, wantsGPU := t.Resources["gpu"]; wantsGPU {
		if !p.VramOK {
			return false, "GPU 探针不可用（degraded），拒绝准入"
		}
		real := p.VramTotalGB - p.VramUsedGB - reservedAmount(st, "vram")
		headroom := cfg.VramHeadroomGB
		if t.ExclusiveGPU && cfg.ExclusiveVramHeadroomGB > 0 {
			headroom = cfg.ExclusiveVramHeadroomGB
		}
		if need.VramGB > 0 && real < need.VramGB+headroom {
			return false, fmt.Sprintf("显存不足：真可用 %.1fGB < 需 %.1f+%.1fGB",
				real, need.VramGB, headroom)
		}
		if t.ExclusiveGPU {
			for _, l := range st.Leases {
				if l.Resources["gpu"] > 0 {
					return false, "GPU 已被其他租约占用，独占任务不能启动"
				}
			}
		} else {
			for _, l := range st.Leases {
				if l.Resources["gpu"] == 0 {
					continue
				}
				for i := range st.Tasks {
					if st.Tasks[i].ID == l.TaskID && st.Tasks[i].ExclusiveGPU {
						return false, "GPU 已被独占任务占用，普通 GPU 任务不能启动"
					}
				}
			}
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
		// CPU 门限只看总体利用率（CPUUtilPct）；单核峰值 CPUMaxCorePct 不参与判定，
		// 免得把「某个核心忙」误读成「CPU 占满、不能调度」。
		if p.CPUOK && p.CPUUtilPct >= cfg.CPUGatePct {
			return false, fmt.Sprintf("CPU 利用率 %d%% ≥ 门限 %d%%，拒绝准入", p.CPUUtilPct, cfg.CPUGatePct)
		}
	}

	return true, ""
}

// AdmitConfigForTask 返回针对该任务的准入配置。
//
// runtime-batch 是 C-core 受控媒体执行器提交的批任务：由 C-core 的 vram bridge
// 先卸载聊天后端、按 job 的实测峰值声明 vramGB，再立刻 acquire。它不套普通任务
// 的 2GB 全局余量（否则 21GB 的 qwen-edit 在 21.3GB 真可用时 21+2>21.3 被永久
// 拦死），但只认 `need≤freeReal`，仍不允许超卖；其他 kind 仍保留原余量，
// exclusiveGpu 仍走独占余量。此口径由 A-1 2026-12-26 定（A+C）。
func AdmitConfigForTask(cfg AdmitConfig, t *Task) AdmitConfig {
	if t != nil && !t.ExclusiveGPU && strings.EqualFold(strings.TrimSpace(t.Kind), "runtime-batch") {
		cfg.VramHeadroomGB = 0
	}
	return cfg
}

// ---------- 优先级与让路 ----------

// priorityRank 把档位转成数字（越小越高）。P-1 是 T20 引入的最高档，只能人工设置，
// 所以这里也必须有它：让路判定要能识别「P-1 永远不让」。
var priorityRank = map[string]int{"P-1": -1, "P0": 0, "P1": 1, "P2": 2, "P3": 3}

// PriorityRank 把生效档位 P-1/P0..P3 转成数字（越小越高）；未知按 P2。
func PriorityRank(p string) int {
	if r, ok := priorityRank[strings.ToUpper(strings.TrimSpace(p))]; ok {
		return r
	}
	return 2
}

// IsSigninTask 是签到分类的唯一实现（R3-V3 C15 / R2-14）：通用默认只认显式
// kind=signin；只有显式开启 settings.signinTitleCompat 时，标题含“签到”才按签到类
// 处理。ruleengine/priority/policy/forecast/preempt/acquire 全部复用本函数，避免
// “直接创建不认标题，但入队/计分/预测/让路仍按标题”的分叉。
func IsSigninTask(t *Task, titleCompat bool) bool {
	if t == nil {
		return false
	}
	if strings.EqualFold(strings.TrimSpace(t.Kind), "signin") {
		return true
	}
	return titleCompat && strings.Contains(t.Title, "签到")
}

// IsYieldable 判断这个任务是否可以让路给更高优先级的任务（兼容默认：标题不授权）。
func IsYieldable(t *Task) bool { return IsYieldableWith(t, false) }

// IsYieldableWith 是 IsYieldable 的完整口径：
//   - 签到（kind=signin；仅 titleCompat 开启时含标题“签到”）/ 前台游戏 / 手动任务不让；
//   - **P-1 永远不让**：人工钉住的最高档，机器不能挤走；
//   - 已标记「需人工处理」不再让路（宽限期已过、阶段 1 又不杀进程）。
//
// 注意：preempt.KillForbiddenReason 对“标题含签到”的保守终止保护独立保留，不因
// titleCompat 关闭而放宽（C15 明确不得削弱强杀保护）。
func IsYieldableWith(t *Task, titleCompat bool) bool {
	if t == nil {
		return true
	}
	if PriorityRank(t.Priority) < 0 {
		return false
	}
	if t.NeedsManual {
		return false
	}
	if t.Manual {
		return false
	}
	k := strings.ToLower(strings.TrimSpace(t.Kind))
	if k == "signin" || k == "game" {
		return false
	}
	if titleCompat && strings.Contains(t.Title, "签到") {
		return false
	}
	return true
}

// CanPreemptWith 是让路判定的**唯一机械规则**（T21）：调用方先算好双方的
// 「生效档位 + 机器分」（internal/priority.Effective / Score），这里只做比较。
//
//	holder 不可让路（签到/游戏/手动/P-1/需人工）→ false
//	requester 是手动任务 → true（v1 语义：人在等它，可以插队任何可让路的任务）
//	requester 档位更高 → true
//	同档：机器分更高 → true；同分 → 先到先得（requester 创建更早才要求对方让）
//
// 同档同分且同时创建时返回 false：持有者已经在跑，不做无意义的中断。
// titleCompat 为可选尾参（保持旧调用方/测试兼容；省略=false，即标题不授权）。
func CanPreemptWith(requester, holder *Task, requesterTier, holderTier string, requesterScore, holderScore int, titleCompat ...bool) bool {
	if requester == nil || holder == nil {
		return false
	}
	compat := len(titleCompat) > 0 && titleCompat[0]
	if !IsYieldableWith(holder, compat) {
		return false
	}
	if requester.Manual {
		return true
	}
	rr, hr := PriorityRank(requesterTier), PriorityRank(holderTier)
	if rr != hr {
		return rr < hr
	}
	if requesterScore != holderScore {
		return requesterScore > holderScore
	}
	return requester.CreatedAt.Std().Before(holder.CreatedAt.Std())
}

// CanPreempt 是 T20 之前的旧入口（只看显式 priority 字段、没有机器分与生效档位）。
//
// T21 起生产路径（acquire）改用 internal/priority.CanPreempt：它先把双方算成生效档位
// 与机器分，再调用同一个 CanPreemptWith。保留这个旧签名是为了不破坏已有调用方/测试。
func CanPreempt(requester, holder *Task) bool {
	if requester == nil {
		return false
	}
	return CanPreemptWith(requester, holder, requester.Priority, holder.Priority, 0, 0)
}

// Blockers 返回与 need 冲突的租约（用于决定让路对象）。
//
// 兼容旧语义：只看资源键是否相交；实际让路对象请用 ShortageBlockers（按真实短缺维度）。
func Blockers(leases []Lease, need map[string]int) []Lease {
	var out []Lease
	for _, l := range leases {
		for res := range need {
			if _, ok := l.Resources[res]; ok && l.countsSlot(res) {
				out = append(out, l)
				break
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// ShortageBlockers 返回真正造成槽位短缺的租约：只考察「需求 + 已用 > 容量」的资源维度。
//
// 为什么不能复用 Blockers：CPU 容量 2 已用 1、请求再要 1 时 CPU 并不短缺；若把 CPU 持有者
// 也算作 blocker，会让无关的手工/不可让路持有者阻断真正短缺资源（如 GPU）的让路，或让
// 无关持有者一起收到让路请求（R3-V1 A4 / R2-42）。
//
// 返回按租约 ID 排序；计数仍遵循 countsSlot（短 CPU 豁免任务不占 CPU 槽位）。
func ShortageBlockers(leases []Lease, need map[string]int, capacity map[string]int) []Lease {
	used := Usage(leases)
	shortage := make(map[string]bool, len(need))
	for res, n := range need {
		if n > 0 && used[res]+n > EffectiveCapacity(res, capacity[res]) {
			shortage[res] = true
		}
	}
	if len(shortage) == 0 {
		return nil
	}
	var out []Lease
	for _, l := range leases {
		for res := range shortage {
			if _, ok := l.Resources[res]; ok && l.countsSlot(res) {
				out = append(out, l)
				break
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// OverCapacity 返回单项需求本身就超过总容量的资源（如 CPU 需求 3 > 总容量 2）。
//
// 这类申请不可能靠让路满足，应立即解释拒绝，不向任何持有者发无效让路请求。
// 返回资源名 + 需求 + 总容量；空 map 表示没有单项超总量。
func OverCapacity(need map[string]int, capacity map[string]int) map[string][2]int {
	out := map[string][2]int{}
	for res, n := range need {
		if n > 0 && n > EffectiveCapacity(res, capacity[res]) {
			out[res] = [2]int{n, EffectiveCapacity(res, capacity[res])}
		}
	}
	return out
}
