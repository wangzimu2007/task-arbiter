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

// TestApprovalMatrixRetired 防退化：v3 矩阵已退役；旧 ARBITER_APPROVAL_MATRIX
// 环境变量不得再影响裁决或产生 matrix 字段；保留时段轻任务仍按正式规则待批。
func TestApprovalMatrixRetired(t *testing.T) {
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.Local)
	st := &core.State{Timetable: core.Timetable{Blocks: []core.Block{{
		Days: []int{1, 2, 3, 4, 5, 6, 7}, Start: "00:00", End: "24:00", Policy: core.PolicyBusy,
	}}}}
	for _, mode := range []string{"shadow", "on", "1", "off"} {
		t.Run(mode, func(t *testing.T) {
			t.Setenv("ARBITER_APPROVAL_MATRIX", mode)
			task := &core.Task{Kind: "file", Resources: map[string]int{"cpu": 1}}
			d := decideApproval(st, task, now)
			if d.Allow || d.Code != "pending_reserved" {
				t.Fatalf("matrix env must not change formal approval; got %+v", d)
			}
			if _, ok := decisionView(d)["matrix"]; ok {
				t.Fatalf("decisionView must not expose retired matrix field: %#v", decisionView(d))
			}
		})
	}
}
