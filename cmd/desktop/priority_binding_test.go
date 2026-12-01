//go:build windows

package main

import (
	"strings"
	"testing"
)

// TestAppSetTaskPriority 桌面绑定 App.SetTaskPriority（T20）：
// 钉住 / 清除 / 非法档位 / 任务不存在 —— 前端只传 id + pinned，语义全在服务端一份。
func TestAppSetTaskPriority(t *testing.T) {
	app, srv := newTestApp(t)
	id := createPending(t, srv) // 建任务不伪造 priority → 默认走机器判断

	// 1) 钉住 P-1：响应带生效档位与来源（P-1 只能人工设置，这是它的唯一入口）
	res, err := app.SetTaskPriority(id, "P-1")
	if err != nil {
		t.Fatalf("钉住出错：%v", err)
	}
	if !strings.Contains(res, `"ok":true`) {
		t.Fatalf("钉住应返回 ok：%s", res)
	}
	if !strings.Contains(res, `"priorityTier":"P-1"`) || !strings.Contains(res, `"prioritySource":"explicit"`) {
		t.Fatalf("钉住响应应带 priorityTier=P-1 / prioritySource=explicit：%s", res)
	}
	if !strings.Contains(res, `"priorityReasons"`) {
		t.Fatalf("响应应带可解释明细：%s", res)
	}

	// 2) 清除钉住 → 回到机器判断
	res, err = app.SetTaskPriority(id, "")
	if err != nil {
		t.Fatalf("清除出错：%v", err)
	}
	if !strings.Contains(res, `"prioritySource":"auto"`) {
		t.Fatalf("清除后应回到机器判断：%s", res)
	}

	// 3) 非法档位 → 400 invalid_param（<500 不抛错，返回业务体让前端提示）
	res, _ = app.SetTaskPriority(id, "P9")
	if !strings.Contains(res, "invalid_param") {
		t.Fatalf("非法档位应 invalid_param：%s", res)
	}

	// 4) 任务不存在 → 404 task_not_found
	res, _ = app.SetTaskPriority("task-nope", "P0")
	if !strings.Contains(res, "task_not_found") {
		t.Fatalf("不存在的任务应 task_not_found：%s", res)
	}
}
