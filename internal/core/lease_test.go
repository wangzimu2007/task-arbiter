package core

import (
	"testing"
	"time"
)

func TestAllocate(t *testing.T) {
	cap := map[string]int{"gpu": 1, "cpu": 2}
	leases := []Lease{{ID: "l1", Resources: map[string]int{"gpu": 1}}}

	ok, why := Allocate(nil, map[string]int{"gpu": 1}, cap)
	if !ok {
		t.Fatalf("空租约应该能拿 gpu：%s", why)
	}
	ok, why = Allocate(leases, map[string]int{"gpu": 1}, cap)
	if ok || why == "" {
		t.Fatalf("gpu 已满应拒绝并给原因，got ok=%v why=%q", ok, why)
	}
	ok, _ = Allocate(leases, map[string]int{"cpu": 2}, cap)
	if !ok {
		t.Fatalf("cpu 还有 2 个槽，应该放行")
	}
	ok, _ = Allocate(leases, map[string]int{"cpu": 3}, cap)
	if ok {
		t.Fatalf("cpu 要 3 个超过容量 2，应拒绝")
	}
}

func TestUsage(t *testing.T) {
	u := Usage([]Lease{
		{Resources: map[string]int{"gpu": 1, "cpu": 1}},
		{Resources: map[string]int{"cpu": 1}},
	})
	if u["gpu"] != 1 || u["cpu"] != 2 {
		t.Fatalf("usage 统计错误：%v", u)
	}
}

func TestMarkExpired(t *testing.T) {
	now := d(2026, 11, 30, 12, 0)
	grace := 60 * time.Minute
	alive := func(pid int) bool { return pid == 1234 }

	base := func(id string, expires time.Time) Lease {
		return Lease{ID: id, TaskID: "t-" + id, ExpiresAt: expires, Resources: map[string]int{"gpu": 1}}
	}

	// 1) 未过期：保留、不改
	kept, changed := MarkExpired([]Lease{base("a", now.Add(time.Hour))}, now, grace, alive)
	if len(kept) != 1 || changed || kept[0].Expired {
		t.Fatalf("未过期不应变化：kept=%d changed=%v", len(kept), changed)
	}

	// 2) 刚过期：标 expired，仍占槽
	kept, changed = MarkExpired([]Lease{base("b", now.Add(-time.Minute))}, now, grace, alive)
	if len(kept) != 1 || !changed || !kept[0].Expired || kept[0].ExpiredAt == nil {
		t.Fatalf("刚过期应标 expired 并保留：%+v", kept)
	}

	// 3) 过期但在宽限内：保留
	l3 := base("c", now.Add(-10*time.Minute))
	exp := now.Add(-10 * time.Minute)
	l3.Expired = true
	l3.ExpiredAt = &exp
	kept, changed = MarkExpired([]Lease{l3}, now, grace, alive)
	if len(kept) != 1 || changed {
		t.Fatalf("宽限内应保留：kept=%d changed=%v", len(kept), changed)
	}

	// 4) 超过宽限但持有进程活着：保留 + overrun
	l4 := base("d", now.Add(-2*time.Hour))
	exp4 := now.Add(-2 * time.Hour)
	l4.Expired = true
	l4.ExpiredAt = &exp4
	l4.HolderPID = 1234
	kept, changed = MarkExpired([]Lease{l4}, now, grace, alive)
	if len(kept) != 1 || !kept[0].Overrun || !changed {
		t.Fatalf("进程活着应保留并标 overrun：%+v changed=%v", kept, changed)
	}

	// 5) 超过宽限且进程已死：释放
	l5 := l4
	l5.HolderPID = 9999
	kept, changed = MarkExpired([]Lease{l5}, now, grace, alive)
	if len(kept) != 0 || !changed {
		t.Fatalf("进程已死应释放：kept=%d changed=%v", len(kept), changed)
	}

	// 6) 没有 pid（nil 判定）：按已死处理，释放
	kept, _ = MarkExpired([]Lease{l5}, now, grace, nil)
	if len(kept) != 0 {
		t.Fatalf("alive 为 nil 时应保守释放，kept=%d", len(kept))
	}
}

func TestRenew(t *testing.T) {
	now := d(2026, 11, 30, 12, 0)
	l := &Lease{ID: "l", ExpiresAt: now.Add(10 * time.Minute)}
	if err := Renew(l, 30*time.Minute, now); err != nil {
		t.Fatalf("续租应成功：%v", err)
	}
	if l.Renews != 1 || !l.ExpiresAt.Equal(now.Add(30*time.Minute)) {
		t.Fatalf("续租结果不对：renews=%d expires=%s", l.Renews, l.ExpiresAt)
	}
	if err := Renew(l, 0, now); err == nil {
		t.Fatalf("ttl 为 0 应报错")
	}
	exp := now.Add(-time.Minute)
	l2 := &Lease{ID: "l2", ExpiresAt: exp, Expired: true}
	if err := Renew(l2, time.Minute, now); err == nil {
		t.Fatalf("已过期租约不应允许续租")
	}
	if err := Renew(nil, time.Minute, now); err == nil {
		t.Fatalf("nil 租约应报错")
	}
}

func TestHolderLease(t *testing.T) {
	ls := []Lease{{ID: "a", TaskID: "t1"}, {ID: "b", TaskID: "t2"}}
	if l := HolderLease(ls, "t2"); l == nil || l.ID != "b" {
		t.Fatalf("应找到 t2 的租约")
	}
	if l := HolderLease(ls, "nope"); l != nil {
		t.Fatalf("不存在的任务应返回 nil")
	}
}
