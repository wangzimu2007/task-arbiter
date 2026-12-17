package core

import (
	"fmt"
	"time"
)

// countsSlot 只用于槽位统计和让路判断，不改变任务或租约的原始声明。
func (l *Lease) countsSlot(res string) bool {
	return res != "cpu" || !l.CPUSlotExempt
}

// Usage 统计当前租约占用的资源量。
func Usage(leases []Lease) map[string]int {
	u := map[string]int{}
	for _, l := range leases {
		for res, n := range l.Resources {
			if !l.countsSlot(res) {
				n = 0 // 全是短任务时仍返回 usage.cpu=0。
			}
			u[res] += n
		}
	}
	return u
}

// SlotInfo 是某类资源的槽位概况（capacity / used / free）。
//
// 它是 /api/state 的派生字段（顶层 cpuSlots 与 ledger.cpu.slotsFree），
// 与「利用率」是两件事：槽位是租约占用的名额，利用率是探针量到的 CPU 忙碌程度。
type SlotInfo struct {
	Capacity int `json:"capacity"`
	Used     int `json:"used"`
	Free     int `json:"free"`
}

// SlotsOf 计算某类资源的槽位概况：free = capacity − used，clamp ≥ 0。
//
// 借出/超租时 used 可能超过 capacity（历史数据/手工改库），界面不该显示负数。
func SlotsOf(leases []Lease, capacity map[string]int, res string) SlotInfo {
	used := Usage(leases)[res]
	cap := capacity[res]
	free := cap - used
	if free < 0 {
		free = 0
	}
	return SlotInfo{Capacity: cap, Used: used, Free: free}
}

// DefaultEmptyMachineResources 是空机/新库首次启动时的基础资源容量（R2-02/03 / R3-V1 A2/A3）。
//
// 设计取舍：无独显基本路径 → gpu 默认 0（GPU 任务需通过 POST/PUT /api/resources 显式配置）；
// CPU 2 份、前台 1、网络 1，保证新用户首个普通 CPU 任务可取得非豁免租约，同时保留
// “未配置（空库自动初始化）/ 显式零容量（用户把某资源设为 0，不再自动回填）/ 真实占满”
// 三者的区分：初始化由 meta.resources.initialized 标记；一旦 Save/配置过即不再自动播种。
func DefaultEmptyMachineResources() map[string]Resource {
	return map[string]Resource{
		"cpu":        {Capacity: 2},
		"gpu":        {Capacity: 0},
		"foreground": {Capacity: 1},
		"network":    {Capacity: 1},
	}
}

// EffectiveCapacity 返回某资源实际生效的容量上限（R3-V3 C12）。
//
// 单活动桌面：foreground 即使旧配置/导入值 >1，实际生效也硬上限为 1；新配置由
// /api/resources 直接拒绝 >1。其它资源原样返回（C13 的 network 显式零语义在准入侧处理）。
func EffectiveCapacity(res string, capacity int) int {
	if res == "foreground" && capacity > 1 {
		return 1
	}
	return capacity
}

// CapacityOf 把 State.Resources 转成 Allocate / SlotsOf 需要的容量表（foreground 已钳到 0/1）。
func CapacityOf(st *State) map[string]int {
	if st == nil {
		return map[string]int{}
	}
	cap := make(map[string]int, len(st.Resources))
	for k, v := range st.Resources {
		cap[k] = EffectiveCapacity(k, v.Capacity)
	}
	return cap
}

// resDisplay 是资源在给人看的文案里的显示名：CPU/GPU/VRAM/RAM 用大写缩写，其余原样。
//
// 这条只影响文案：以前把「使用中的槽位数」写成「CPU 1/1 满」，会让人误以为
// 一个核心被占满、不能调度前台任务（2026-12-02 实测误报），所以统一改成
// 「槽位不足：可用 free/cap」——槽位是名额，不是 CPU 占用率。
func resDisplay(res string) string {
	switch res {
	case "cpu":
		return "CPU"
	case "gpu":
		return "GPU"
	case "vram":
		return "VRAM"
	case "ram":
		return "RAM"
	}
	return res
}

// ResourceDisplay 导出资源显示名（无外部输入风险；供 API 文案复用）。
func ResourceDisplay(res string) string { return resDisplay(res) }

// Allocate 检查槽位是否够用；不够时返回「槽位不足：可用 free/cap」。
//
// 注意措辞：这里说的是**槽位/名额**，不是 CPU 利用率或满载；CPU 利用率门限
// 由 Admit 的第 4 步单独判定（见 policy.go），两者不能混为一谈。
func Allocate(leases []Lease, need map[string]int, capacity map[string]int) (bool, string) {
	u := Usage(leases)
	for res, n := range need {
		cap := EffectiveCapacity(res, capacity[res])
		if u[res]+n > cap {
			free := cap - u[res]
			if free < 0 {
				free = 0
			}
			return false, fmt.Sprintf("%s 槽位不足：可用 %d/%d", resDisplay(res), free, cap)
		}
	}
	return true, ""
}

// MarkExpired 处理过期与回收：
//
//	now > ExpiresAt          → 标 Expired（仍占槽）
//	过期且 holder 仍活着 → 标记 Expired；等 grace
//	holder 已死且 root 也死 → 标记过期的下一轮 tick 立即释放，不等 grace
//	holder 已死但 ProcessReport.root 仍活 → 按仍有工作负载保留（R1-08）
//	超过 grace 但 holder 或 root 还活着 → 保留并标 Overrun（用户要求：不强制杀停）
//
// alive 为 nil 时视为"无法判断"，按已死处理（保守释放，避免永久卡槽）。
func MarkExpired(leases []Lease, now time.Time, grace time.Duration, alive func(pid int) bool) (kept []Lease, changed bool) {
	return MarkExpiredWithGrace(leases, now, func(Lease) time.Duration { return grace }, alive)
}

// LeaseGrace 按租约时长给宽限期：短任务短等，长任务封顶 60min。
// dead holder 在 MarkExpired 里会先被释放，不走这里。
func LeaseGrace(l Lease) time.Duration {
	ttl := l.ExpiresAt.Std().Sub(l.StartedAt.Std())
	if ttl <= 0 {
		return 60 * time.Minute
	}
	grace := 2 * ttl
	if grace < 5*time.Minute {
		return 5 * time.Minute
	}
	if grace > 60*time.Minute {
		return 60 * time.Minute
	}
	return grace
}

// leaseWorkAlive 判断租约是否仍有工作负载存活：holder 活，或已上报的
// ProcessReport.root 仍活。R1-08：提前回收（ReapDeadHolders）与过期回收
// （MarkExpiredWithGrace）必须共用同一规则，否则会出现“提前保留、到期秒放”的
// 保护空档，误伤 wrapper 已退出但工作根仍在跑的任务。
// alive 为 nil 时保持旧语义（无法判断，按死处理）。
func leaseWorkAlive(l Lease, alive func(pid int) bool) bool {
	if alive == nil {
		return false
	}
	if l.HolderPID > 0 && alive(l.HolderPID) {
		return true
	}
	if l.ProcessReport != nil && l.ProcessReport.Root.PID > 0 && alive(l.ProcessReport.Root.PID) {
		return true
	}
	return false
}

// DeadHolderReapReason 是持有者进程已死、租约被提前回收时写入任务的原因。
const DeadHolderReapReason = "持有进程已不在，租约已提前回收（可重新提交任务）"

// ReapDeadHolders 扫描死持有者的租约（不等 ExpiresAt）。
//
// 只回收 HolderPID>0 且 holder 与 ProcessReport.root 都明确已死的租约；持有者活着、
// PID 未知的旧租约、以及 ProcessReport.root 仍活着的租约都保留，避免误伤仍在运行的任务。
// R1-07：生产注入的 adapters.PIDAlive 对查询失败返回 true（未知按存活），因此这里
// 只在“明确死亡”时回收。
func ReapDeadHolders(leases []Lease, alive func(pid int) bool) (kept, reaped []Lease) {
	if alive == nil {
		return leases, nil
	}
	kept = make([]Lease, 0, len(leases))
	for _, l := range leases {
		if l.HolderPID <= 0 || leaseWorkAlive(l, alive) {
			kept = append(kept, l)
			continue
		}
		reaped = append(reaped, l)
	}
	return kept, reaped
}

// MarkExpiredWithGrace 是 MarkExpired 的可变宽限版本；graceFor 按单条租约计算。
func MarkExpiredWithGrace(leases []Lease, now time.Time, graceFor func(Lease) time.Duration, alive func(pid int) bool) (kept []Lease, changed bool) {
	kept = make([]Lease, 0, len(leases))
	for _, l := range leases {
		if now.Before(l.ExpiresAt.Std()) {
			kept = append(kept, l)
			continue
		}
		if !l.Expired {
			t := TimeOf(now)
			l.Expired = true
			l.ExpiredAt = &t
			changed = true
			kept = append(kept, l)
			continue
		}
		// 死进程没有“到安全点”的概念：标记过期的下一轮 tick 直接释放。
		// 活进程/无法判断的持有者仍等完 grace，避免误伤正常收尾。
		// R1-08：holder 已死但 ProcessReport.root 仍活的，按仍有工作负载保留，
		// 与 ReapDeadHolders 保持一致；直到宽限结束按 Overrun 处理。
		// alive==nil 保持旧语义：不提前释放，宽限结束后释放。
		if l.HolderPID > 0 && alive != nil && !leaseWorkAlive(l, alive) {
			changed = true
			continue
		}
		base := l.ExpiresAt.Std()
		if l.ExpiredAt != nil {
			base = l.ExpiredAt.Std()
		}
		grace := 60 * time.Minute
		if graceFor != nil {
			grace = graceFor(l)
		}
		if now.Sub(base) < grace {
			kept = append(kept, l)
			continue
		}
		if leaseWorkAlive(l, alive) {
			if !l.Overrun {
				l.Overrun = true
				changed = true
			}
			kept = append(kept, l)
			continue
		}
		changed = true // 释放了一条
	}
	if len(kept) != len(leases) {
		changed = true
	}
	return kept, changed
}

// ReclaimOverrun 回收超过 maxOverrun 仍未释放的过期租约。
//
// MarkExpired 在宽限期后若持有进程或已上报工作根仍活着，会标记 Overrun 并保留（不强制杀进程）；
// 但长命持有者（例如 MCP 进程）忘记 release 时会永久占槽。本函数按「到期后总超期」
// 设硬上限，超过后即使 holder/root 还活着也回收，交给调用方把任务标 failed/需人工。
// 只处理已标记 Expired 的租约；maxOverrun<=0 表示禁用。
func ReclaimOverrun(leases []Lease, now time.Time, maxOverrun time.Duration) (kept, reclaimed []Lease) {
	if maxOverrun <= 0 {
		return leases, nil
	}
	kept = make([]Lease, 0, len(leases))
	for _, l := range leases {
		if l.Expired && !l.ExpiresAt.Std().IsZero() && now.Sub(l.ExpiresAt.Std()) >= maxOverrun {
			reclaimed = append(reclaimed, l)
			continue
		}
		kept = append(kept, l)
	}
	return kept, reclaimed
}

// 租约状态迁移类型（T58：给审计/通知用，不改变 MarkExpired 的任何判定语义）。
const (
	// LeaseExpiredEvent 是租约刚被标记过期（仍占槽，等宽限期内的持有者到安全点）。
	LeaseExpiredEvent = "lease_expired"
	// LeaseOverrunEvent 是过期宽限已过、但持有进程或已上报工作根仍活着（保留不杀，等它自己结束）。
	LeaseOverrunEvent = "lease_overrun"
)

// LeaseTransition 描述一条租约在 MarkExpired 前后发生的一次迁移。
type LeaseTransition struct {
	Kind  string
	Lease Lease
}

// Transitions 对比 MarkExpired 前后的租约列表，返回「刚过期 / 刚 overrun」的迁移。
//
// 只报告这两类需要人知道的变化：未过期、已过期继续等宽限期、以及被释放的租约
// 都不在这里重复报告（释放路径本身有自己的审计事件）。同一 tick 内先过期、
// 后续 tick 才 overrun，因此两类迁移都要求「旧状态尚未如此」。
func Transitions(before, after []Lease) []LeaseTransition {
	if len(after) == 0 {
		return nil
	}
	prev := make(map[string]Lease, len(before))
	for _, l := range before {
		prev[l.ID] = l
	}
	out := make([]LeaseTransition, 0)
	for _, l := range after {
		old, ok := prev[l.ID]
		if !ok {
			continue
		}
		if l.Expired && !old.Expired {
			out = append(out, LeaseTransition{Kind: LeaseExpiredEvent, Lease: l})
			continue
		}
		if l.Overrun && !old.Overrun {
			out = append(out, LeaseTransition{Kind: LeaseOverrunEvent, Lease: l})
		}
	}
	return out
}

// RebaseLeaseDeadlines 在检测到系统墙钟跳变后，把所有租约的墙钟截止时间平移 delta
// （delta = 跳变后墙钟相对单调时钟多走的量，见 internal/clockguard.Jump.Delta）。
//
// 为什么需要：租约 expiresAt 落库时是墙钟（core.Time 丢掉单调读数），而 TTL 的语义
// 是「允许占用多久的真实时间」。一次 +2h 的 NTP 跳变会让还没到期的租约立刻被判过期
// （持有者失去续租/上报能力）；一次 -30min 的回拨会让已到期的租约继续占槽位。把
// 截止时间按跳变量平移后，`now` 与 `expiresAt` 重新落在同一个时间基准上，TTL 仍按
// 真实流逝时间计。
//
// 语义边界（刻意保持保守）：
//   - 只平移墙钟截止字段（ExpiresAt、ExpiredAt），**不改** StartedAt 等历史事实 ——
//     那些字段是「当时墙上显示的时刻」，改了反而在审计里造假；
//   - 已释放的租约不在列表里，不需要处理；零值 ExpiresAt（异常数据）不碰；
//   - 只应由跳变检测方在**同一事务**里调用一次（cmd/arbiter 的过期清理 tick），
//     重复平移会把 TTL 越推越远；
//   - delta 为 0 时是 no-op。
//
// 返回是否真的修改了至少一条租约（调用方据此决定要不要写盘）。
func RebaseLeaseDeadlines(leases []Lease, delta time.Duration) bool {
	return RebaseLeaseDeadlinesIf(leases, delta, nil)
}

// RebaseLeaseDeadlinesIf 是 RebaseLeaseDeadlines 的筛选版本：只有 eligible 返回 true
// 的租约才平移；eligible 为 nil = 全部平移。
//
// 为什么要筛选（T74 边界）：跳变被检测到之前的一个 tick 内**新建**的租约，其截止时间
// 已经写在新墙钟纪元里，不能再按旧纪元的跳变量平移——向后跳变时会被错误地移成“已过期”。
// cmd/arbiter 用「上一轮 tick 已经见过的租约」作为 eligible（见 leaseClockTracker）。
// 残余窗口：跳变前不到一个 tick 内新建、且上一轮还没见过的租约，无法从数据上判断
// 它属于哪个纪元，保守跳过（极端情况下它仍会受一次跳变影响，见 docs/BOUNDARIES.md）。
func RebaseLeaseDeadlinesIf(leases []Lease, delta time.Duration, eligible func(Lease) bool) bool {
	if delta == 0 || len(leases) == 0 {
		return false
	}
	changed := false
	for i := range leases {
		if leases[i].ExpiresAt.Std().IsZero() {
			continue
		}
		if eligible != nil && !eligible(leases[i]) {
			continue
		}
		leases[i].ExpiresAt = TimeOf(leases[i].ExpiresAt.Std().Add(delta))
		if leases[i].ExpiredAt != nil {
			// 过期宽限期的基准是 ExpiredAt（见 MarkExpired）：和截止时间一起平移，
			// 才不会因为跳变把宽限期拉长/缩短。
			shifted := TimeOf(leases[i].ExpiredAt.Std().Add(delta))
			leases[i].ExpiredAt = &shifted
		}
		changed = true
	}
	return changed
}

// Renew 续租。已过期的租约不允许续，必须重新申请。
func Renew(l *Lease, ttl time.Duration, now time.Time) error {
	if l == nil {
		return fmt.Errorf("lease not found")
	}
	if l.Expired || now.After(l.ExpiresAt.Std()) {
		return fmt.Errorf("lease_expired")
	}
	if ttl <= 0 {
		return fmt.Errorf("ttlMin 必须大于 0")
	}
	l.ExpiresAt = TimeOf(now.Add(ttl))
	l.Renews++
	return nil
}

// HolderLease 按任务 ID 找租约。
func HolderLease(leases []Lease, taskID string) *Lease {
	for i := range leases {
		if leases[i].TaskID == taskID {
			return &leases[i]
		}
	}
	return nil
}
