package ruleengine

import (
	"testing"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// R3-V3 C15：规则入队与直接创建/取租同一签到口径——默认关闭兼容时标题含“签到”
// 不改变保留时段的批准结果；显式开启 signinTitleCompat 才按签到类 directly approved。
func TestQueueTaskSigninTitleCompat(t *testing.T) {
	now := time.Date(2026, 11, 30, 10, 0, 0, 0, time.Local)
	newState := func(compat bool) *core.State {
		st := &core.State{Timetable: core.Timetable{DefaultPolicy: core.PolicyBusy}}
		st.Settings.SigninTitleCompat = compat
		return st
	}
	rule := func(id string) *core.Rule {
		return &core.Rule{
			ID:   id,
			Name: "测试规则",
			Action: core.RuleAction{
				Kind:        core.RuleActionQueueTask,
				TaskTitle:   "每日签到-规则入队",
				TaskKind:    "file",
				Resources:   map[string]int{"cpu": 1},
				DurationMin: 10,
			},
		}
	}
	find := func(st *core.State, origin string) core.Task {
		for _, x := range st.Tasks {
			if x.Origin == origin {
				return x
			}
		}
		t.Fatalf("task with origin %s not found", origin)
		return core.Task{}
	}

	st := newState(false)
	out := queueTaskAction(st, now, rule("r-off"))
	p := find(st, RuleOriginPrefix+"r-off")
	if p.Status != core.TaskPending {
		t.Fatalf("默认关闭兼容：标题签到规则任务在保留时段应 pending，实际 %s（outcome=%v）", p.Status, out.Detail)
	}

	st2 := newState(true)
	_ = queueTaskAction(st2, now, rule("r-on"))
	p2 := find(st2, RuleOriginPrefix+"r-on")
	if p2.Status != core.TaskApproved {
		t.Fatalf("兼容开启：标题签到规则任务应 approved，实际 %s", p2.Status)
	}
}
