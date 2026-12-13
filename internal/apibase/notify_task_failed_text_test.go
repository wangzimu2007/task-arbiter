package apibase

import (
	"strings"
	"testing"
)

func TestTaskReportedFailureText(t *testing.T) {
	exit := 1
	title, body := taskReportedFailureText("task-1", "每日审计", "failed", &exit, `C:\logs\run.json`)
	if title != "任务结果失败：每日审计" {
		t.Fatalf("标题不对：%q", title)
	}
	if !strings.Contains(body, "上报的结果为 failed") {
		t.Fatalf("正文应说明是任务结果，不是 arbiter 上报失败：%q", body)
	}
	if strings.Contains(body, "上报失败（result=") {
		t.Fatalf("旧措辞仍在：%q", body)
	}
	if !strings.Contains(body, "退出码：1") || !strings.Contains(body, "运行记录：run.json") {
		t.Fatalf("正文缺退出码/运行记录：%q", body)
	}
	if !strings.Contains(body, "task-1") || !strings.Contains(body, "每日审计") {
		t.Fatalf("正文缺任务信息：%q", body)
	}
}
