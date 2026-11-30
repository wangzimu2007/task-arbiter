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

// Allocate 检查槽位是否够用；不够时返回原因（与 v1 的 "xxx 已满 a/b" 对齐）。
func Allocate(leases []Lease, need map[string]int, capacity map[string]int) (bool, string) {
	u := Usage(leases)
	for res, n := range need {
		cap := capacity[res]
		if u[res]+n > cap {
			return false, fmt.Sprintf("%s 已满 %d/%d", res, u[res], cap)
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
