package api

import (
	"path/filepath"
	"testing"

	"github.com/wangzimu2007/task-arbiter/internal/core"
	"github.com/wangzimu2007/task-arbiter/internal/notifylog"
)

// TestTaskNotifyFeedback：发起方按 taskId 能查到任务失败事实 + 通知记录，且不含正文/密钥。
func TestTaskNotifyFeedback(t *testing.T) {
	st := freeState()
	st.Tasks = []core.Task{{
		ID: "task-fb", Title: "失败任务", Kind: "file", Status: core.TaskDone,
		ReportedFailure: "执行失败（result=failed）", LastResult: "failed",
		Origin: "rule:rule-x",
	}}
	s := newTestServer(t, st, goodProbe())
	s.NotifyLogPath = filepath.Join(t.TempDir(), "logs", "notify-deliveries.jsonl")
	for i, status := range []string{"sent", "failed"} {
		if err := s.NotifyLog().Append(notifylog.Record{
			Source: "rule", TaskID: "task-fb", RuleID: "rule-x", Title: "失败任务",
			Status: status, Channel: "webhook", CallerPID: 4321,
			At: "2026-12-03T12:0" + string(rune('0'+i)) + ":00+08:00",
		}); err != nil {
			t.Fatal(err)
		}
	}
	// 其它任务/无 taskId 的记录不应混入。
	_ = s.NotifyLog().Append(notifylog.Record{Source: "rule", TaskID: "task-other", Title: "x", Status: "sent"})

	code, out := getDesktop(t, s, "/api/tasks/task-fb/notify-feedback?limit=10")
	if code != 200 {
		t.Fatalf("feedback 应 200：%d %v", code, out)
	}
	task, _ := out["task"].(map[string]any)
	if task["id"] != "task-fb" || task["reportedFailure"] != "执行失败（result=failed）" || task["lastResult"] != "failed" || task["ruleId"] != "rule-x" {
		t.Fatalf("任务事实不对：%v", task)
	}
	notes, _ := out["notifications"].([]any)
	if len(notes) != 2 {
		t.Fatalf("应返回 2 条该任务通知，实际 %d：%v", len(notes), notes)
	}
	first, _ := notes[0].(map[string]any)
	if first["taskId"] != "task-fb" || first["status"] != "failed" {
		t.Fatalf("通知记录字段不对：%v", first)
	}
	summary, _ := out["summary"].(map[string]any)
	if summary["count"] != float64(2) {
		t.Fatalf("summary 计数不对：%v", summary)
	}
}

func TestTaskNotifyFeedbackErrors(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())
	if code, _ := getDesktop(t, s, "/api/tasks/nope/notify-feedback"); code != 404 {
		t.Fatalf("未知任务应 404，实际 %d", code)
	}
	s2 := newTestServer(t, freeState(), goodProbe())
	if code, _ := getDesktop(t, s2, "/api/tasks/x/notify-feedback?limit=0"); code != 400 {
		t.Fatalf("非法 limit 应 400，实际 %d", code)
	}
	if code, _ := postAsDesktop(t, s2, "/api/tasks/x/notify-feedback", nil); code != 405 {
		t.Fatalf("POST 应 405，实际 %d", code)
	}
}
