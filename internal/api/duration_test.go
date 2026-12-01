package api

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/api/tasks"
	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// 释放租约时要把"实测耗时"算出来、写进响应和 CSV —— 这是把 durationMin
// 从拍脑袋估算改成实测校准的数据来源。
func TestReleaseRecordsActualDuration(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())
	logPath := filepath.Join(t.TempDir(), "durations.csv")
	s.DurationLog = logPath

	base := time.Date(2026, 12, 1, 4, 10, 0, 0, time.Local)
	now := base
	s.Now = func() time.Time { return now }

	code, body := post(t, s, "/api/tasks", map[string]any{
		"title": "校准样本", "resources": map[string]int{"cpu": 1}, "durationMin": 80, "manual": true,
	})
	if code != 200 {
		t.Fatalf("建任务失败：%d %v", code, body)
	}
	id := body["task"].(map[string]any)["id"].(string)

	code, body = post(t, s, "/api/acquire", map[string]any{"id": id, "ttlMin": 120})
	if code != 200 {
		t.Fatalf("申请失败：%d %v", code, body)
	}
	leaseID := body["lease"].(map[string]any)["id"].(string)

	// 10 分钟后释放（远早于 durationMin=80，验证"提前完成也记录真实时长"）
	now = base.Add(10 * time.Minute)
	code, body = post(t, s, "/api/release", map[string]any{"leaseId": leaseID, "result": "ok"})
	if code != 200 {
		t.Fatalf("释放失败：%d %v", code, body)
	}
	got, ok := body["actualDurationMin"].(float64)
	if !ok {
		t.Fatalf("响应里没有 actualDurationMin：%v", body)
	}
	if got != 10 {
		t.Fatalf("实测耗时应为 10 分钟，实际 %v", got)
	}

	raw, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("没有写耗时日志：%v", err)
	}
	text := string(raw)
	if !strings.Contains(text, "actualMin") {
		t.Fatalf("CSV 缺表头：%s", text)
	}
	if !strings.Contains(text, "10.00") {
		t.Fatalf("CSV 没记录 10.00 分钟：%s", text)
	}
	if !strings.Contains(text, "校准样本") {
		t.Fatalf("CSV 没记录任务名：%s", text)
	}

	// 再释放一次（幂等）：没有匹配租约时不应写第二条记录
	now = base.Add(30 * time.Minute)
	code, body = post(t, s, "/api/release", map[string]any{"leaseId": leaseID})
	if code != 200 {
		t.Fatalf("重复释放应 200（v1 幂等）：%d %v", code, body)
	}
	raw2, _ := os.ReadFile(logPath)
	if strings.Count(string(raw2), "\n") != strings.Count(text, "\n") {
		t.Fatalf("重复释放不该新增记录：\n%s", raw2)
	}
}

// 提前释放不应改变任务终态语义（仍是 done），且实际耗时不受 durationMin 影响。
func TestEarlyReleaseKeepsTaskDone(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())
	s.DurationLog = filepath.Join(t.TempDir(), "d.csv")
	base := time.Date(2026, 12, 1, 5, 50, 0, 0, time.Local)
	now := base
	s.Now = func() time.Time { return now }

	code, body := post(t, s, "/api/tasks", map[string]any{
		"title": "短任务", "resources": map[string]int{"cpu": 1}, "durationMin": 20, "manual": true,
	})
	if code != 200 {
		t.Fatalf("建任务失败：%d %v", code, body)
	}
	id := body["task"].(map[string]any)["id"].(string)
	_, body = post(t, s, "/api/acquire", map[string]any{"id": id})
	leaseID := body["lease"].(map[string]any)["id"].(string)

	now = base.Add(5 * time.Second)
	_, body = post(t, s, "/api/release", map[string]any{"leaseId": leaseID, "result": "ok"})
	if v, _ := body["actualDurationMin"].(float64); v < 0 || v > 1 {
		t.Fatalf("5 秒应四舍五入成 0.1 分钟，实际 %v", v)
	}

	st, err := s.Store.Load()
	if err != nil {
		t.Fatal(err)
	}
	tk := tasks.FindTask(st, id)
	if tk == nil || tk.Status != core.TaskDone {
		t.Fatalf("任务应标记 done：%+v", tk)
	}
}
