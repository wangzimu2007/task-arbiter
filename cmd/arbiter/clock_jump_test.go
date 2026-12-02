package main

import (
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/clockguard"
	"github.com/wangzimu2007/task-arbiter/internal/core"
	"github.com/wangzimu2007/task-arbiter/internal/store"
)

// T74：60s tick 接线 —— 时钟跳变时先平移租约截止时间再判过期，
// 并把跳变写成 clock_jump 审计事件（docs/AUDIT-LOG.md）。

// openBoundaryDB 建一个临时库，写入给定 state（测试数据不碰生产库）。
func openBoundaryDB(t *testing.T, st *core.State) *store.DB {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "arbiter.db"))
	if err != nil {
		t.Fatalf("打开库失败：%v", err)
	}
	t.Cleanup(func() { db.Close() })
	if st != nil {
		if err := db.Save(st); err != nil {
			t.Fatalf("写状态失败：%v", err)
		}
	}
	return db
}

// findEvent 返回最近一条指定 kind 的审计事件（解码 detail）。
func findEvent(t *testing.T, db *store.DB, kind string) (map[string]any, bool) {
	t.Helper()
	events, err := db.RecentEvents(50)
	if err != nil {
		t.Fatalf("读审计失败：%v", err)
	}
	for _, ev := range events {
		if ev.Kind != kind {
			continue
		}
		var detail map[string]any
		if err := json.Unmarshal([]byte(ev.Detail), &detail); err != nil {
			t.Fatalf("时钟跳变事件 detail 不是合法 JSON：%v（%s）", err, ev.Detail)
		}
		return detail, true
	}
	return nil, false
}

// 向前跳 +2h：还有 30min 的租约不能被误判过期；截止时间按真实流逝时间前移；
// 审计写 clock_jump（forward + leaseDeadlinesRebased=true）。
func TestExpiryTickForwardJumpDoesNotFalselyExpireLease(t *testing.T) {
	now := time.Now()
	st := &core.State{
		Resources: map[string]core.Resource{"gpu": {Capacity: 1}},
		Leases: []core.Lease{{
			ID: "lease-1", TaskID: "task-1", Title: "边界任务",
			Resources: map[string]int{"gpu": 1},
			ExpiresAt: core.TimeOf(now.Add(30 * time.Minute)),
		}},
	}
	db := openBoundaryDB(t, st)

	jump := clockguard.Jump{At: now.Add(2 * time.Hour), Delta: 2 * time.Hour, Forward: true}
	expiryTickWithJump(db, nil, nil, jump, true)

	got, err := db.Load()
	if err != nil {
		t.Fatalf("读状态失败：%v", err)
	}
	if len(got.Leases) != 1 {
		t.Fatalf("租约不应被释放：%+v", got.Leases)
	}
	if got.Leases[0].Expired {
		t.Fatalf("+2h 跳变不应把还有 30min 的租约判过期：%+v", got.Leases[0])
	}
	// 平移后截止时间 ≈ now + 2h30min（允许毫秒级执行误差）。
	want := now.Add(2*time.Hour + 30*time.Minute)
	if d := got.Leases[0].ExpiresAt.Std().Sub(want); d > time.Minute || d < -time.Minute {
		t.Fatalf("截止时间应平移 +2h：got %v want≈%v", got.Leases[0].ExpiresAt.Std(), want)
	}

	detail, ok := findEvent(t, db, "clock_jump")
	if !ok {
		t.Fatal("应写一条 clock_jump 审计事件")
	}
	if detail["direction"] != "forward" {
		t.Fatalf("审计方向应为 forward：%v", detail)
	}
	if detail["leaseDeadlinesRebased"] != true {
		t.Fatalf("审计应记录租约已平移：%v", detail)
	}
	if delta, _ := detail["deltaSec"].(float64); delta < 7100 || delta > 7300 {
		t.Fatalf("审计 deltaSec 应≈7200：%v", detail)
	}
}

// 向后跳 -2h：墙钟读数“看起来还没到期”的租约，按真实流逝时间应判过期。
func TestExpiryTickBackwardJumpExpiresLease(t *testing.T) {
	now := time.Now()
	st := &core.State{
		Resources: map[string]core.Resource{"gpu": {Capacity: 1}},
		Leases: []core.Lease{{
			ID: "lease-1", TaskID: "task-1", Title: "回拨任务",
			Resources: map[string]int{"gpu": 1},
			ExpiresAt: core.TimeOf(now.Add(90 * time.Minute)),
		}},
	}
	db := openBoundaryDB(t, st)

	// 墙钟回拨 2h：真实到期时刻早就过了（按平移后的截止时间 = now-30min）。
	jump := clockguard.Jump{At: now.Add(-2 * time.Hour), Delta: -2 * time.Hour, Forward: false}
	expiryTickWithJump(db, nil, nil, jump, true)

	got, err := db.Load()
	if err != nil {
		t.Fatalf("读状态失败：%v", err)
	}
	if len(got.Leases) != 1 || !got.Leases[0].Expired {
		t.Fatalf("回拨后按真实流逝时间应判过期（仍占槽等待宽限）：%+v", got.Leases)
	}
	detail, ok := findEvent(t, db, "clock_jump")
	if !ok || detail["direction"] != "backward" {
		t.Fatalf("应写 backward 的 clock_jump 审计：ok=%v detail=%v", ok, detail)
	}
}

// Reset（单调读数回退）：只记审计，不平移任何时间（没有可信 delta）。
func TestExpiryTickJumpResetDoesNotRebase(t *testing.T) {
	now := time.Now()
	expires := now.Add(30 * time.Minute)
	st := &core.State{
		Resources: map[string]core.Resource{"gpu": {Capacity: 1}},
		Leases: []core.Lease{{
			ID: "lease-1", TaskID: "task-1", Title: "回退",
			Resources: map[string]int{"gpu": 1},
			ExpiresAt: core.TimeOf(expires),
		}},
	}
	db := openBoundaryDB(t, st)

	expiryTickWithJump(db, nil, nil, clockguard.Jump{At: now, Reset: true}, true)

	got, err := db.Load()
	if err != nil {
		t.Fatalf("读状态失败：%v", err)
	}
	if diff := got.Leases[0].ExpiresAt.Std().Sub(expires); diff > time.Second || diff < -time.Second {
		t.Fatalf("Reset 不应平移截止时间：got %v want≈%v", got.Leases[0].ExpiresAt.Std(), expires)
	}
	detail, ok := findEvent(t, db, "clock_jump")
	if !ok || detail["direction"] != "unknown" || detail["reset"] != true {
		t.Fatalf("Reset 审计字段不对：ok=%v detail=%v", ok, detail)
	}
	if detail["leaseDeadlinesRebased"] == true {
		t.Fatalf("Reset 不应报告平移：%v", detail)
	}
}

// 无跳变时 tick 不写 clock_jump 事件（正常 tick 的审计保持安静）。
func TestExpiryTickNoJumpNoAuditEvent(t *testing.T) {
	now := time.Now()
	st := &core.State{
		Resources: map[string]core.Resource{"gpu": {Capacity: 1}},
		Leases: []core.Lease{{
			ID: "lease-1", TaskID: "task-1",
			Resources: map[string]int{"gpu": 1},
			ExpiresAt: core.TimeOf(now.Add(time.Hour)),
		}},
	}
	db := openBoundaryDB(t, st)
	expiryTick(db, nil, nil)
	if _, ok := findEvent(t, db, "clock_jump"); ok {
		t.Fatal("没有跳变时不应写 clock_jump 审计")
	}
}

// 跳变前一个 tick 已存在的租约才平移；跳变后新建（上一轮没见过的）租约保持原样，
// 否则向后跳变会把“新纪元”的截止时间再往回移、误标成过期。
func TestExpiryTickJumpOnlyRebasesKnownLeases(t *testing.T) {
	now := time.Now()
	oldLease := core.Lease{
		ID: "lease-old", TaskID: "task-old", Title: "跳变前",
		Resources: map[string]int{"gpu": 1},
		ExpiresAt: core.TimeOf(now.Add(30 * time.Minute)),
	}
	st := &core.State{
		Resources: map[string]core.Resource{"gpu": {Capacity: 1}},
		Leases:    []core.Lease{oldLease},
	}
	db := openBoundaryDB(t, st)
	tracker := newLeaseClockTracker()

	// 第一轮（无跳变）：记录 lease-old 为“已知”。
	expiryTickAdv(db, nil, nil, clockguard.Jump{}, false, tracker)
	if !tracker.known(oldLease) {
		t.Fatal("第一轮 tick 应记住已存在的租约")
	}

	// 模拟跳变之后、下一轮 tick 之前 acquire 新建的租约（新墙钟纪元）。
	newLease := core.Lease{
		ID: "lease-new", TaskID: "task-new", Title: "跳变后",
		Resources: map[string]int{"gpu": 1},
		ExpiresAt: core.TimeOf(now.Add(30 * time.Minute)),
		StartedAt: core.TimeOf(now),
	}
	if err := db.UpdateIf(func(s *core.State) bool {
		s.Leases = append(s.Leases, newLease)
		return true
	}); err != nil {
		t.Fatalf("写入新租约失败：%v", err)
	}
	if tracker.known(newLease) {
		t.Fatal("新租约在下一轮 tick 前不应被记为已知")
	}

	// 向后跳 -2h：只平移已知的 lease-old（被正确判过期）；lease-new 保持原截止时间。
	jump := clockguard.Jump{At: now.Add(-2 * time.Hour), Delta: -2 * time.Hour, Forward: false}
	expiryTickAdv(db, nil, nil, jump, true, tracker)

	got, err := db.Load()
	if err != nil {
		t.Fatalf("读状态失败：%v", err)
	}
	byID := map[string]core.Lease{}
	for _, l := range got.Leases {
		byID[l.ID] = l
	}
	oldGot, okOld := byID[oldLease.ID]
	newGot, okNew := byID[newLease.ID]
	if !okOld || !okNew {
		t.Fatalf("两条租约都应还在列表（过期后仍占槽等宽限）：%+v", got.Leases)
	}
	if !oldGot.Expired {
		t.Fatalf("跳变前已存在的租约应被正确判过期：%+v", oldGot)
	}
	if newGot.Expired {
		t.Fatalf("跳变后新建的租约不能被跳过时的平移误标过期：%+v", newGot)
	}
	if d := newGot.ExpiresAt.Std().Sub(newLease.ExpiresAt.Std()); d > time.Second || d < -time.Second {
		t.Fatalf("跳变后新建的租约截止时间不应被平移：got %v want %v",
			newGot.ExpiresAt.Std(), newLease.ExpiresAt.Std())
	}
}

// 向前跳 +2h 同样只平移已知租约：新租约的 TTL 不会被额外延长 2h。
func TestExpiryTickForwardJumpSkipsNewLeases(t *testing.T) {
	now := time.Now()
	oldExpires := now.Add(30 * time.Minute)
	newExpires := now.Add(time.Hour)
	st := &core.State{
		Resources: map[string]core.Resource{"gpu": {Capacity: 1}},
		Leases: []core.Lease{{
			ID: "lease-old", TaskID: "task-old",
			Resources: map[string]int{"gpu": 1}, ExpiresAt: core.TimeOf(oldExpires),
		}},
	}
	db := openBoundaryDB(t, st)
	tracker := newLeaseClockTracker()
	expiryTickAdv(db, nil, nil, clockguard.Jump{}, false, tracker)

	newLease := core.Lease{
		ID: "lease-new", TaskID: "task-new", Resources: map[string]int{"gpu": 1},
		ExpiresAt: core.TimeOf(newExpires), StartedAt: core.TimeOf(now),
	}
	if err := db.UpdateIf(func(s *core.State) bool {
		s.Leases = append(s.Leases, newLease)
		return true
	}); err != nil {
		t.Fatalf("写入新租约失败：%v", err)
	}
	jump := clockguard.Jump{At: now.Add(2 * time.Hour), Delta: 2 * time.Hour, Forward: true}
	expiryTickAdv(db, nil, nil, jump, true, tracker)

	got, err := db.Load()
	if err != nil {
		t.Fatalf("读状态失败：%v", err)
	}
	byID := map[string]core.Lease{}
	for _, l := range got.Leases {
		byID[l.ID] = l
	}
	if d := byID["lease-old"].ExpiresAt.Std().Sub(oldExpires); d < 119*time.Minute || d > 121*time.Minute {
		t.Fatalf("已知租约应平移 +2h：got %v", byID["lease-old"].ExpiresAt.Std())
	}
	if d := byID["lease-new"].ExpiresAt.Std().Sub(newExpires); d > time.Second || d < -time.Second {
		t.Fatalf("新租约不应被前跳平移（否则 TTL 被多延 2h）：got %v want %v",
			byID["lease-new"].ExpiresAt.Std(), newExpires)
	}
}

// 启动时区日志：时区名 + UTC 偏移（含 30/45 分钟时区），不依赖本机实际时区。
func TestLocalZoneText(t *testing.T) {
	base := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	cases := []struct {
		loc  *time.Location
		want string
	}{
		{time.UTC, "UTC（UTC+00:00）"},
		{time.FixedZone("CST", 8*3600), "CST（UTC+08:00）"},
		{time.FixedZone("NST", -3*3600-30*60), "NST（UTC-03:30）"},
		{time.FixedZone("NPT", 5*3600+45*60), "NPT（UTC+05:45）"},
	}
	for _, c := range cases {
		if got := localZoneText(base.In(c.loc)); got != c.want {
			t.Fatalf("localZoneText(%v)=%q want %q", c.loc, got, c.want)
		}
	}
}
