package api

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// TestReleaseReportedFailureKeepsDoneButRecords：未配置重试的 result=failed 保持 v1 done，
// 但写 reportedFailure/lastResult，并产生带 taskId 的通知记录（B）。
func TestReleaseReportedFailureKeepsDoneButRecords(t *testing.T) {
	now := time.Now()
	st := freeState()
	st.Tasks = []core.Task{{
		ID: "task-fail", Title: "失败任务", Kind: "file", Status: core.TaskRunning,
		Resources: map[string]int{"cpu": 1}, LeaseID: "lease-fail",
		CreatedAt: core.TimeOf(now.Add(-time.Minute)),
	}}
	st.Leases = []core.Lease{{
		ID: "lease-fail", TaskID: "task-fail", Title: "失败任务",
		StartedAt: core.TimeOf(now.Add(-time.Minute)), ExpiresAt: core.TimeOf(now.Add(time.Hour)),
	}}
	s := newTestServer(t, st, goodProbe())
	s.NotifyEventsSync = true
	s.NotifyLogPath = filepath.Join(t.TempDir(), "logs", "notify-deliveries.jsonl")

	code, out := postAsDesktop(t, s, "/api/release", map[string]any{"id": "task-fail", "result": "failed"})
	if code != 200 {
		t.Fatalf("release 应 200：%d %v", code, out)
	}
	loaded, err := s.Store.Load()
	if err != nil {
		t.Fatal(err)
	}
	task := loaded.Tasks[0]
	if task.Status != core.TaskDone {
		t.Fatalf("v1 契约下普通失败任务仍应 done：%+v", task)
	}
	if task.ReportedFailure == "" || task.LastResult != "failed" {
		t.Fatalf("应记录 reportedFailure/lastResult：%+v", task)
	}
	recs := s.NotifyRecords(20)
	found := false
	for _, r := range recs {
		if r.TaskID == "task-fail" && r.Source == "rule" {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("通知记录应带 taskId=task-fail：%+v", recs)
	}
}

// TestTaskFinalFailureRecordHasTaskAndRuleIDs：最终失败事件带结构化 taskId/ruleId。
func TestTaskFinalFailureRecordHasTaskAndRuleIDs(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())
	s.NotifyEventsSync = true
	s.NotifyLogPath = filepath.Join(t.TempDir(), "logs", "notify-deliveries.jsonl")
	s.NotifyTaskFinalFailure("task-9", "任务九", 2, "执行失败", "rule-7")
	recs := s.NotifyRecords(10)
	if len(recs) == 0 || recs[0].TaskID != "task-9" || recs[0].RuleID != "rule-7" {
		t.Fatalf("最终失败记录应带 taskId/ruleId：%+v", recs)
	}
}

// TestRuleOriginTaskPendingCarriesRuleID：规则创建的任务待批准通知带 ruleId（从 Origin 解析）。
func TestRuleOriginTaskPendingCarriesRuleID(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())
	s.NotifyEventsSync = true
	s.NotifyLogPath = filepath.Join(t.TempDir(), "logs", "notify-deliveries.jsonl")
	task := &core.Task{ID: "task-r", Title: "规则任务", Origin: "rule:rule-abc", Status: core.TaskPending}
	s.NotifyTaskPending(task)
	recs := s.NotifyRecords(10)
	if len(recs) == 0 || recs[0].TaskID != "task-r" || recs[0].RuleID != "rule-abc" {
		t.Fatalf("规则来源任务通知应带 ruleId：%+v", recs)
	}
}
