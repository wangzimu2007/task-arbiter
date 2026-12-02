package core

import (
	"fmt"
	"time"
)

// Usage 统计当前租约占用的资源量。
func Usage(leases []Lease) map[string]int {
	u := map[string]int{}
	for _, l := range leases {
		for res, n := range l.Resources {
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

// CapacityOf 把 State.Resources 转成 Allocate / SlotsOf 需要的容量表。
func CapacityOf(st *State) map[string]int {
	if st == nil {
		return map[string]int{}
	}
	cap := make(map[string]int, len(st.Resources))
	for k, v := range st.Resources {
		cap[k] = v.Capacity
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

// Allocate 检查槽位是否够用；不够时返回「槽位不足：可用 free/cap」。
//
// 注意措辞：这里说的是**槽位/名额**，不是 CPU 利用率或满载；CPU 利用率门限
// 由 Admit 的第 4 步单独判定（见 policy.go），两者不能混为一谈。
func Allocate(leases []Lease, need map[string]int, capacity map[string]int) (bool, string) {
	u := Usage(leases)
	for res, n := range need {
		cap := capacity[res]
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
//	超过 grace 且持有进程已死 → 释放（从返回结果中去掉）
//	超过 grace 但进程还活着   → 保留并标 Overrun（用户要求：不强制杀停）
//
// alive 为 nil 时视为"无法判断"，按已死处理（保守释放，避免永久卡槽）。
func MarkExpired(leases []Lease, now time.Time, grace time.Duration, alive func(pid int) bool) (kept []Lease, changed bool) {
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
		base := l.ExpiresAt.Std()
		if l.ExpiredAt != nil {
			base = l.ExpiredAt.Std()
		}
		if now.Sub(base) < grace {
			kept = append(kept, l)
			continue
		}
		if l.HolderPID > 0 && alive != nil && alive(l.HolderPID) {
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

// 租约状态迁移类型（T58：给审计/通知用，不改变 MarkExpired 的任何判定语义）。
const (
	// LeaseExpiredEvent 是租约刚被标记过期（仍占槽，等宽限期内的持有者到安全点）。
	LeaseExpiredEvent = "lease_expired"
	// LeaseOverrunEvent 是过期宽限已过、但持有进程仍活着（保留不杀，等它自己结束）。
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
