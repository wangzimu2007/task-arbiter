package tasks

import (
	"testing"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// preapproved 与 acquire 的判据必须一致：后台任务可直接 approved，
// 前台任务在保留时段必须 pending，不能在创建时显示 approved。
func TestCreateApprovalPreapprovedForegroundConsistency(t *testing.T) {
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.Local)
	st := &core.State{Timetable: core.Timetable{Blocks: []core.Block{{
		Days: []int{1, 2, 3, 4, 5, 6, 7}, Start: "00:00", End: "24:00", Policy: core.PolicyBusy,
	}}}}
	cases := []struct {
		name       string
		foreground bool
		manual     bool
		want       core.TaskStatus
	}{
		{"background preapproved", false, false, core.TaskApproved},
		{"foreground preapproved", true, false, core.TaskPending},
		{"foreground manual", true, true, core.TaskApproved},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			task := &core.Task{Preapproved: true, Manual: tc.manual, Resources: map[string]int{"cpu": 1}}
			if tc.foreground {
				task.Resources["foreground"] = 1
			}
			applyCreateApprovalRule(st, task, now)
			if task.Status != tc.want {
				t.Fatalf("status=%s want=%s reason=%s", task.Status, tc.want, task.Reason)
			}
		})
	}
}

func TestTaskImpactShadow(t *testing.T) {
	cases := []struct {
		name string
		task *core.Task
		want string
	}{
		{"foreground", &core.Task{Kind: "file", Resources: map[string]int{"foreground": 1}}, "foreground"},
		{"gpu", &core.Task{Kind: "file", Resources: map[string]int{"gpu": 1}}, "gpu"},
		{"image", &core.Task{Kind: "image", Resources: map[string]int{"cpu": 1}}, "gpu"},
		{"network", &core.Task{Kind: "file", Resources: map[string]int{"network": 1}}, "io"},
		{"file", &core.Task{Kind: "file", Resources: map[string]int{"cpu": 1}}, "light"},
	}
	for _, tc := range cases {
		if got := taskImpact(tc.task); got != tc.want {
			t.Errorf("%s: got %s want %s", tc.name, got, tc.want)
		}
	}
}

func TestApprovalScopeInvalidatesOnScheduleChange(t *testing.T) {
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.Local)
	st := &core.State{Timetable: core.Timetable{Blocks: []core.Block{{
		Days: []int{1, 2, 3, 4, 5, 6, 7}, Start: "00:00", End: "24:00", Policy: core.PolicyBusy,
	}}}}
	at := core.TimeOf(now.Add(-time.Minute))
	task := &core.Task{Kind: "image", Resources: map[string]int{"gpu": 1}, ApprovedAt: &at, ApprovalScope: "old-revision"}
	if d := decideApproval(st, task, now); d.Allow {
		t.Fatalf("旧 schedule revision 的批准应失效，got %+v", d)
	}
	task.ApprovalScope = scheduleRevision(st)
	if d := decideApproval(st, task, now); !d.Allow {
		t.Fatalf("当前 schedule revision 的批准应有效，got %+v", d)
	}
}

func TestResolveMatrix(t *testing.T) {
	cases := []struct {
		name       string
		presence   core.Policy
		automation core.Automation
		impact     string
		fresh      bool
		want       bool
	}{
		{"busy light auto", core.PolicyBusy, core.AutomationInherit, "light", false, true},
		{"busy gpu ask", core.PolicyBusy, core.AutomationInherit, "gpu", false, false},
		{"busy gpu fresh", core.PolicyBusy, core.AutomationInherit, "gpu", true, true},
		{"free foreground", core.PolicyFree, core.AutomationInherit, "foreground", false, true},
		{"closed light", core.PolicyBusy, core.AutomationClosed, "light", true, false},
		{"open foreground", core.PolicyBusy, core.AutomationOpen, "foreground", false, true},
		{"ask light", core.PolicyBusy, core.AutomationAsk, "light", false, false},
		{"light gpu", core.PolicyBusy, core.AutomationLight, "gpu", false, false},
		{"busy background gpu", core.PolicyBusy, core.AutomationBackground, "gpu", false, true},
		{"busy background io", core.PolicyBusy, core.AutomationBackground, "io", false, true},
		{"busy background foreground", core.PolicyBusy, core.AutomationBackground, "foreground", false, false},
		{"busy background foreground fresh", core.PolicyBusy, core.AutomationBackground, "foreground", true, true},
	}
	for _, tc := range cases {
		if got := resolveMatrix(tc.presence, tc.automation, tc.impact, tc.fresh); got.Allow != tc.want {
			t.Errorf("%s: got allow=%v code=%s want %v", tc.name, got.Allow, got.Code, tc.want)
		}
	}
}

func TestMatrixShadowModeKeepsLegacyDecision(t *testing.T) {
	t.Setenv("ARBITER_APPROVAL_MATRIX", "shadow")
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.Local)
	st := &core.State{Timetable: core.Timetable{Blocks: []core.Block{{
		Days: []int{1, 2, 3, 4, 5, 6, 7}, Start: "00:00", End: "24:00", Policy: core.PolicyBusy,
	}}}}
	task := &core.Task{Kind: "game-bg", Preapproved: true, Resources: map[string]int{"gpu": 1}}
	d := decideApproval(st, task, now)
	if !d.Allow {
		t.Fatalf("shadow 模式旧规则应仍 allow，got %+v", d)
	}
	if d.MatrixEffect != "defer" || d.MatrixCode == "" {
		t.Fatalf("shadow 应记录矩阵 would-be 结果，got %+v", d)
	}
}
