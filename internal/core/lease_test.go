package core

import (
	"encoding/json"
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
		t.Fatalf("gpu 槽位不足应拒绝并给原因，got ok=%v why=%q", ok, why)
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
		return Lease{ID: id, TaskID: "t-" + id, ExpiresAt: TimeOf(expires),
			Resources: map[string]int{"gpu": 1}}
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
	exp := TimeOf(now.Add(-10 * time.Minute))
	l3.Expired = true
	l3.ExpiredAt = &exp
	kept, changed = MarkExpired([]Lease{l3}, now, grace, alive)
	if len(kept) != 1 || changed {
		t.Fatalf("宽限内应保留：kept=%d changed=%v", len(kept), changed)
	}

	// 3b) 过期、持有进程已死、仍在宽限内：立即释放，不等 grace
	l3b := base("c2", now.Add(-10*time.Minute))
	exp3b := TimeOf(now.Add(-10 * time.Minute))
	l3b.Expired = true
	l3b.ExpiredAt = &exp3b
	l3b.HolderPID = 9999
	kept, changed = MarkExpired([]Lease{l3b}, now, grace, alive)
	if len(kept) != 0 || !changed {
		t.Fatalf("死进程在宽限内也应释放：kept=%d changed=%v", len(kept), changed)
	}

	// 3c) 过期、持有进程活着、仍在宽限内：保留
	l3c := l3b
	l3c.HolderPID = 1234
	kept, changed = MarkExpired([]Lease{l3c}, now, grace, alive)
	if len(kept) != 1 || changed {
		t.Fatalf("活进程在宽限内应保留：kept=%d changed=%v", len(kept), changed)
	}

	// 4) 超过宽限但持有进程活着：保留 + overrun
	l4 := base("d", now.Add(-2*time.Hour))
	exp4 := TimeOf(now.Add(-2 * time.Hour))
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
	l := &Lease{ID: "l", ExpiresAt: TimeOf(now.Add(10 * time.Minute))}
	if err := Renew(l, 30*time.Minute, now); err != nil {
		t.Fatalf("续租应成功：%v", err)
	}
	if l.Renews != 1 || !l.ExpiresAt.Std().Equal(now.Add(30*time.Minute)) {
		t.Fatalf("续租结果不对：renews=%d expires=%s", l.Renews, l.ExpiresAt.Format())
	}
	if err := Renew(l, 0, now); err == nil {
		t.Fatalf("ttl 为 0 应报错")
	}
	l2 := &Lease{ID: "l2", ExpiresAt: TimeOf(now.Add(-time.Minute)), Expired: true}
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

// TestLeaseTransitions 钉住 T58 的「刚过期 / 刚 overrun」识别：
// 只报状态从 false→true 的那一次，不重复报、不误报还没到期的租约。
func TestLeaseTransitions(t *testing.T) {
	now := d(2026, 11, 30, 12, 0)
	expiredAt := TimeOf(now.Add(-2 * time.Hour))
	alive := func(pid int) bool { return pid == 1234 }

	fresh := Lease{ID: "fresh", TaskID: "t0", ExpiresAt: TimeOf(now.Add(time.Hour))}
	due := Lease{ID: "due", TaskID: "t1", HolderPID: 1234, ExpiresAt: TimeOf(now.Add(-time.Minute))}
	if got := Transitions([]Lease{fresh, due}, []Lease{fresh, due}); len(got) != 0 {
		t.Fatalf("同一份租约不应产生迁移：%v", got)
	}

	// 第一轮：due 被标记过期。
	before := []Lease{fresh, due}
	after, changed := MarkExpired(before, now, time.Hour, alive)
	if !changed {
		t.Fatalf("过期应产生 changed")
	}
	got := Transitions(before, after)
	if len(got) != 1 || got[0].Kind != LeaseExpiredEvent || got[0].Lease.ID != "due" {
		t.Fatalf("应只报 due 过期：%v", got)
	}
	// 再跑一次同样状态不应重复报。
	if again := Transitions(after, after); len(again) != 0 {
		t.Fatalf("已过期的租约不应重复报迁移：%v", again)
	}

	// 第二轮：宽限期过后持有进程还活着 → overrun。
	over := after
	over[1].ExpiredAt = &expiredAt
	over2, _ := MarkExpired(over, now, 60*time.Minute, alive)
	got = Transitions(over, over2)
	if len(got) != 1 || got[0].Kind != LeaseOverrunEvent || got[0].Lease.ID != "due" {
		t.Fatalf("应只报 due overrun：%v", got)
	}
}

func TestTimeJSON(t *testing.T) {
	// v1 的无时区时间必须能解析
	var v struct {
		T Time `json:"t"`
	}
	if err := json.Unmarshal([]byte(`{"t":"2026-11-30T20:18:43"}`), &v); err != nil {
		t.Fatalf("解析 v1 时间失败：%v", err)
	}
	if v.T.Std().Hour() != 20 || v.T.Std().Minute() != 18 {
		t.Fatalf("时间解析不对：%s", v.T.Format())
	}
	// 输出也必须是无时区格式
	out, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("序列化失败：%v", err)
	}
	if string(out) != `{"t":"2026-11-30T20:18:43"}` {
		t.Fatalf("输出格式不对：%s", out)
	}
	// RFC3339 也要能收
	if err := json.Unmarshal([]byte(`{"t":"2026-11-30T20:18:43+08:00"}`), &v); err != nil {
		t.Fatalf("RFC3339 解析失败：%v", err)
	}
	// 空值
	if err := json.Unmarshal([]byte(`{"t":""}`), &v); err != nil {
		t.Fatalf("空时间应容忍：%v", err)
	}
}

// TestReclaimOverrun：超过硬上限才回收；未到上限/未过期保持不动。
func TestReclaimOverrun(t *testing.T) {
	now := time.Date(2026, 12, 3, 23, 0, 0, 0, time.Local)
	mk := func(id string, expires time.Time, expired bool) Lease {
		return Lease{ID: id, ExpiresAt: TimeOf(expires), Expired: expired}
	}
	leases := []Lease{
		mk("fresh", now.Add(time.Hour), false),
		mk("due", now.Add(-30*time.Minute), true),
		mk("overrun", now.Add(-4*time.Hour), true),
	}
	kept, reclaimed := ReclaimOverrun(leases, now, 180*time.Minute)
	if len(kept) != 2 || len(reclaimed) != 1 || reclaimed[0].ID != "overrun" {
		t.Fatalf("回收结果不对：kept=%v reclaimed=%v", kept, reclaimed)
	}
}
func TestLeaseGraceByTTL(t *testing.T) {
	now := d(2026, 12, 14, 12, 0)
	cases := []struct {
		ttl  time.Duration
		want time.Duration
	}{
		{5 * time.Minute, 10 * time.Minute},
		{15 * time.Minute, 30 * time.Minute},
		{45 * time.Minute, 60 * time.Minute},
		{2 * time.Minute, 5 * time.Minute},
	}
	for _, tc := range cases {
		l := Lease{StartedAt: TimeOf(now), ExpiresAt: TimeOf(now.Add(tc.ttl))}
		if got := LeaseGrace(l); got != tc.want {
			t.Fatalf("ttl=%v grace=%v want=%v", tc.ttl, got, tc.want)
		}
	}
}

func TestMarkExpiredWithGraceUsesPerLeaseGrace(t *testing.T) {
	now := d(2026, 12, 14, 12, 0)
	expiredAt := TimeOf(now.Add(-10 * time.Minute))
	l := Lease{ID: "l", TaskID: "t", HolderPID: 1234,
		StartedAt: TimeOf(now.Add(-15 * time.Minute)), ExpiresAt: TimeOf(now),
		Expired: true, ExpiredAt: &expiredAt}
	alive := func(pid int) bool { return pid == 1234 }
	graceFor := func(Lease) time.Duration { return 30 * time.Minute }
	if kept, changed := MarkExpiredWithGrace([]Lease{l}, now, graceFor, alive); changed || len(kept) != 1 {
		t.Fatalf("30min 宽限内应保留：%+v", kept)
	}
	if kept, changed := MarkExpiredWithGrace([]Lease{l}, now.Add(31*time.Minute), graceFor, alive); !changed || len(kept) != 1 || !kept[0].Overrun {
		t.Fatalf("超宽限且活进程应 overrun：%+v", kept)
	}
}
func TestReapDeadHoldersBeforeExpiry(t *testing.T) {
	now := d(2026, 12, 15, 2, 30)
	alive := func(pid int) bool { return pid == 1234 }
	lease := func(id string, holder int) Lease {
		return Lease{ID: id, TaskID: "t-" + id, HolderPID: holder,
			ExpiresAt: TimeOf(now.Add(2 * time.Hour))}
	}
	dead := lease("dead", 9999)
	aliveL := lease("alive", 1234)
	rootAlive := lease("rootalive", 9999)
	rootAlive.ProcessReport = &ProcessReport{Root: ProcessRef{PID: 1234}}
	noPID := lease("nopid", 0)
	kept, reaped := ReapDeadHolders([]Lease{dead, aliveL, rootAlive, noPID}, alive)
	if len(reaped) != 1 || reaped[0].ID != "dead" {
		t.Fatalf("只应回收 dead 租约：%+v", reaped)
	}
	if len(kept) != 3 {
		t.Fatalf("alive/rootAlive/noPID 应保留：%+v", kept)
	}
}

func TestReapDeadHoldersRootDead(t *testing.T) {
	now := d(2026, 12, 15, 2, 30)
	alive := func(pid int) bool { return pid == 1234 }
	l := Lease{ID: "rootdead", TaskID: "t-rootdead", HolderPID: 9999,
		ExpiresAt:     TimeOf(now.Add(2 * time.Hour)),
		ProcessReport: &ProcessReport{Root: ProcessRef{PID: 8888}}}
	kept, reaped := ReapDeadHolders([]Lease{l}, alive)
	if len(kept) != 0 || len(reaped) != 1 || reaped[0].ID != "rootdead" {
		t.Fatalf("holder 与 root 都明确死亡应回收：kept=%+v reaped=%+v", kept, reaped)
	}
}

// R1-08：holder 已死但 ProcessReport.root 仍活着时，过期回收应和提前回收一样保留，
// 宽限结束按 Overrun 处理；root 也死才释放。
func TestMarkExpiredRootAliveProtection(t *testing.T) {
	now := d(2026, 12, 15, 3, 0)
	alive := func(pid int) bool { return pid == 1234 }
	exp := TimeOf(now.Add(-10 * time.Minute))
	base := Lease{ID: "root", TaskID: "t-root", HolderPID: 9999,
		ExpiresAt: TimeOf(now.Add(-10 * time.Minute)), Expired: true, ExpiredAt: &exp,
		ProcessReport: &ProcessReport{Root: ProcessRef{PID: 1234}}}
	graceFor := func(Lease) time.Duration { return 30 * time.Minute }

	kept, changed := MarkExpiredWithGrace([]Lease{base}, now, graceFor, alive)
	if len(kept) != 1 || changed || kept[0].Overrun {
		t.Fatalf("root 仍活、宽限内应保留：kept=%+v changed=%v", kept, changed)
	}
	kept, changed = MarkExpiredWithGrace([]Lease{base}, now.Add(31*time.Minute), graceFor, alive)
	if len(kept) != 1 || !changed || !kept[0].Overrun {
		t.Fatalf("root 仍活、超宽限应保留并 overrun：kept=%+v changed=%v", kept, changed)
	}

	rootDead := base
	rootDead.ProcessReport = &ProcessReport{Root: ProcessRef{PID: 8888}}
	kept, changed = MarkExpiredWithGrace([]Lease{rootDead}, now, graceFor, alive)
	if len(kept) != 0 || !changed {
		t.Fatalf("holder 与 root 都死应释放：kept=%+v changed=%v", kept, changed)
	}
}

// alive==nil 保持旧语义：宽限内不提前释放，宽限结束后释放（不因 R1-08 改变旧行为）。
func TestMarkExpiredNilKeepsWithinGrace(t *testing.T) {
	now := d(2026, 12, 15, 3, 0)
	exp := TimeOf(now.Add(-10 * time.Minute))
	l := Lease{ID: "nil", TaskID: "t-nil", HolderPID: 9999,
		ExpiresAt: TimeOf(now.Add(-10 * time.Minute)), Expired: true, ExpiredAt: &exp}
	if kept, changed := MarkExpiredWithGrace([]Lease{l}, now, func(Lease) time.Duration { return 30 * time.Minute }, nil); len(kept) != 1 || changed {
		t.Fatalf("alive nil 宽限内应保留：kept=%+v changed=%v", kept, changed)
	}
	if kept, changed := MarkExpiredWithGrace([]Lease{l}, now.Add(31*time.Minute), func(Lease) time.Duration { return 30 * time.Minute }, nil); len(kept) != 0 || !changed {
		t.Fatalf("alive nil 超宽限应释放：kept=%+v changed=%v", kept, changed)
	}
}
