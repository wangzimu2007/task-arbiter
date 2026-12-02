package core

import (
	"testing"
	"time"
)

// T74：墙钟跳变后按真实流逝时间平移租约截止时间（配合 internal/clockguard 使用）。

// 向前跳 +2h：未过期租约的截止时间一起前移，TTL 不被跳变吃掉。
func TestRebaseLeaseDeadlinesForward(t *testing.T) {
	now := d(2026, 12, 2, 10, 0)
	leases := []Lease{{ID: "l1", ExpiresAt: TimeOf(now.Add(30 * time.Minute))}}

	if !RebaseLeaseDeadlines(leases, 2*time.Hour) {
		t.Fatal("应报告修改")
	}
	want := now.Add(2*time.Hour + 30*time.Minute)
	if !leases[0].ExpiresAt.Std().Equal(want) {
		t.Fatalf("截止时间应平移 +2h：got %v want %v", leases[0].ExpiresAt.Std(), want)
	}
}

// 向后跳 -30min：截止时间一起后移；已经标记过期的租约，宽限基准（ExpiredAt）同步平移。
func TestRebaseLeaseDeadlinesBackwardKeepsGraceBase(t *testing.T) {
	now := d(2026, 12, 2, 10, 0)
	expiredAt := TimeOf(now.Add(-10 * time.Minute))
	l := Lease{ID: "l1", ExpiresAt: TimeOf(now.Add(-20 * time.Minute)), Expired: true, ExpiredAt: &expiredAt}
	leases := []Lease{l}

	if !RebaseLeaseDeadlines(leases, -30*time.Minute) {
		t.Fatal("应报告修改")
	}
	if got, want := leases[0].ExpiresAt.Std(), now.Add(-50*time.Minute); !got.Equal(want) {
		t.Fatalf("截止时间应平移 -30m：got %v want %v", got, want)
	}
	if leases[0].ExpiredAt == nil {
		t.Fatal("ExpiredAt 不应丢失")
	}
	if got, want := leases[0].ExpiredAt.Std(), now.Add(-40*time.Minute); !got.Equal(want) {
		t.Fatalf("过期宽限基准应同步平移：got %v want %v", got, want)
	}
}

// 平移后 MarkExpired 的判定与「跳变没发生过」等价：这是防误判的核心断言。
func TestRebaseThenMarkExpiredEquivalent(t *testing.T) {
	grace := 60 * time.Minute
	alive := func(pid int) bool { return pid == 1234 }

	// 场景：租约 10:30 到期，10:20 时发生 +2h 跳变（NTP 把墙钟拨到 12:20）。
	issuedAt := d(2026, 12, 2, 10, 0)
	expiresAt := issuedAt.Add(30 * time.Minute)
	afterJump := d(2026, 12, 2, 12, 20) // 真实只过了 20min
	leases := []Lease{{ID: "l1", HolderPID: 1234, ExpiresAt: TimeOf(expiresAt)}}

	// 不防护：now(12:20) > expiresAt(10:30) → 误判过期。
	kept, changed := MarkExpired(leases, afterJump, grace, alive)
	if !changed || !kept[0].Expired {
		t.Fatalf("对照组应复现误判（这是要防的问题）：changed=%v kept=%+v", changed, kept)
	}

	// 防护：先按 +2h 平移，再在同一 now 下判定 → 不应过期。
	leases = []Lease{{ID: "l1", HolderPID: 1234, ExpiresAt: TimeOf(expiresAt)}}
	RebaseLeaseDeadlines(leases, 2*time.Hour)
	kept, changed = MarkExpired(leases, afterJump, grace, alive)
	if changed || kept[0].Expired {
		t.Fatalf("平移后不应再误判过期：changed=%v kept=%+v", changed, kept)
	}

	// 向后跳：租约 10:30 到期，11:00 实际早该过期；墙钟回拨到 09:40。
	backJumpNow := d(2026, 12, 2, 9, 40)
	// 不防护：now(09:40) < expiresAt(10:30) → 永远不到期（实测到的另一个误判）。
	leases = []Lease{{ID: "l1", HolderPID: 1234, ExpiresAt: TimeOf(expiresAt)}}
	kept, changed = MarkExpired(leases, backJumpNow, grace, alive)
	if changed || kept[0].Expired {
		t.Fatalf("对照组应复现「回拨后永不过期」：changed=%v kept=%+v", changed, kept)
	}
	// 防护：按 -1h20m 平移（11:00 真实时刻 → 墙钟 09:40 的差）后判定 → 应过期。
	delta := backJumpNow.Sub(d(2026, 12, 2, 11, 0))
	leases = []Lease{{ID: "l1", HolderPID: 1234, ExpiresAt: TimeOf(expiresAt)}}
	RebaseLeaseDeadlines(leases, delta)
	kept, changed = MarkExpired(leases, backJumpNow, grace, alive)
	if !changed || !kept[0].Expired {
		t.Fatalf("平移后应正确判过期：changed=%v kept=%+v", changed, kept)
	}
}

// delta=0 / 空列表 / 零值截止时间：都不算修改（避免无意义写盘）。
func TestRebaseLeaseDeadlinesNoOps(t *testing.T) {
	if RebaseLeaseDeadlines(nil, time.Hour) {
		t.Fatal("空列表不应报告修改")
	}
	leases := []Lease{{ID: "l1", ExpiresAt: TimeOf(d(2026, 12, 2, 10, 0))}}
	if RebaseLeaseDeadlines(leases, 0) {
		t.Fatal("delta=0 不应报告修改")
	}
	zero := []Lease{{ID: "l-zero"}}
	if RebaseLeaseDeadlines(zero, time.Hour) {
		t.Fatal("零值截止时间不应被平移")
	}
	if !zero[0].ExpiresAt.Std().IsZero() {
		t.Fatalf("零值截止时间被改坏了：%v", zero[0].ExpiresAt.Std())
	}
}

// 平移不影响 StartedAt（历史事实不重写）。
func TestRebaseLeavesStartedAtAlone(t *testing.T) {
	started := d(2026, 12, 2, 9, 0)
	leases := []Lease{{ID: "l1", StartedAt: TimeOf(started), ExpiresAt: TimeOf(started.Add(time.Hour))}}
	RebaseLeaseDeadlines(leases, -30*time.Minute)
	if !leases[0].StartedAt.Std().Equal(started) {
		t.Fatalf("StartedAt 不应被平移：got %v want %v", leases[0].StartedAt.Std(), started)
	}
}
