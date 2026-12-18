package ruleengine

import (
	"testing"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// R3-V4 / C1 C15：规则自动挑选让路对象必须与 acquire 同一签到口径（含 signinTitleCompat）；
// 显式指定目标（Action.TaskID）是另一分支，保留原行为。
func TestPickLowestYieldableSigninCompat(t *testing.T) {
	now := time.Date(2026, 11, 30, 10, 0, 0, 0, time.Local)
	mk := func(compat bool, title, kind string) (*core.State, *core.Lease) {
		st := &core.State{
			Settings: core.Settings{SigninTitleCompat: compat},
			Timetable: core.Timetable{DefaultPolicy: core.PolicyFree},
			Tasks: []core.Task{{
				ID: "task-y", Title: title, Kind: kind, Priority: "P3",
				Status: core.TaskRunning, Resources: map[string]int{"gpu": 1}, CreatedAt: core.TimeOf(now),
			}},
			Leases: []core.Lease{{
				ID: "lease-y", TaskID: "task-y", Title: title,
				Resources: map[string]int{"gpu": 1}, StartedAt: core.TimeOf(now), ExpiresAt: core.TimeOf(now.Add(30 * time.Minute)),
			}},
		}
		return st, &st.Leases[0]
	}
	rule := func(taskID string) *core.Rule {
		return &core.Rule{ID: "r-yield", Name: "规则让路", Action: core.RuleAction{TaskID: taskID}}
	}

	// 默认关闭兼容：仅标题“签到”不获得免让路；自动选择可命中。
	st, lease := mk(false, "每日签到-普通任务", "file")
	if got := pickLowestYieldable(st, now); got != 0 {
		t.Fatalf("默认关闭兼容：标题签到持有者应可被自动选中，实际 idx=%d", got)
	}
	if out := yieldAction(st, core.ProbeResult{}, now, rule("")); !out.Applied || lease.YieldRequested == nil {
		t.Fatalf("默认关闭兼容：自动让路应生效：%+v lease=%+v", out, lease.YieldRequested)
	}

	// 兼容开启：仅标题“签到”按签到类 → 自动选择跳过；显式指定目标仍按显式分支执行。
	st2, lease2 := mk(true, "每日签到-普通任务", "file")
	if got := pickLowestYieldable(st2, now); got != -1 {
		t.Fatalf("兼容开启：仅标题签到持有者不应被自动选中，实际 idx=%d", got)
	}
	if out := yieldAction(st2, core.ProbeResult{}, now, rule("")); out.Applied || lease2.YieldRequested != nil {
		t.Fatalf("兼容开启：自动让路不应生效：%+v", out)
	}
	if out := yieldAction(st2, core.ProbeResult{}, now, rule("task-y")); !out.Applied || lease2.YieldRequested == nil {
		t.Fatalf("显式指定目标属另一分支，应仍发让路请求：%+v", out)
	}

	// 显式 kind=signin：默认关闭兼容也不可自动让路。
	st3, _ := mk(false, "普通标题", "signin")
	if got := pickLowestYieldable(st3, now); got != -1 {
		t.Fatalf("显式 kind=signin 不应被自动选中，实际 idx=%d", got)
	}

	// 兼容开启但普通标题：仍可自动让路。
	st4, _ := mk(true, "普通标题任务", "file")
	if got := pickLowestYieldable(st4, now); got != 0 {
		t.Fatalf("兼容开启但普通标题应可自动让路，实际 idx=%d", got)
	}
}
