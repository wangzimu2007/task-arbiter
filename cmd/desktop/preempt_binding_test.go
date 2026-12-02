//go:build windows

package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/wangzimu2007/task-arbiter/internal/api"
)

// desktopPostJSON 以本机身份把 JSON 发给桌面壳内嵌的同一个 HTTP 处理器。
// 与 createPending 的写法一致（RemoteAddr/Host 必须是回环，否则先被访问控制拦掉）。
func desktopPostJSON(t *testing.T, srv *api.Server, path, body string) (map[string]any, int) {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	req.RemoteAddr = "127.0.0.1:1234"
	req.Host = "127.0.0.1:8787"
	req.Header.Set("Content-Type", "application/json")
	// 桌面端标记：只读档下 /api/approve 这类写操作只对桌面端放行（模拟用户在界面上点）。
	req.Header.Set("X-Arbiter-Client", "desktop")
	// T22 加固：敏感操作还要带 capability（进程内桌面绑定的真实实现由 api.Server.HandleJSON
	// 自动带上；测试直接走 Handler 时要自己补，等价于同进程的桌面壳）。
	req.Header.Set("X-Arbiter-Desktop-Cap", srv.DesktopCapability())
	srv.Handler().ServeHTTP(rec, req)
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("解析响应失败：%v（body=%s）", err, rec.Body.String())
	}
	return out, rec.Code
}

// TestAppResumeTask 桌面绑定 App.ResumeTask（T21）：把 preempted 任务人工恢复到排队。
//
// 流程：建 gpu 任务 → 批准/持有 → 手动任务抢（yield_requested）→ 持有者 yielded 让路
// （进 preempted）→ App.ResumeTask 恢复 → 非 preempted 再恢复应 400。
func TestAppResumeTask(t *testing.T) {
	app, srv := newTestApp(t)

	// 1) 建一个 gpu 任务并批准、拿租约（保留时段里批准后 60 分钟内可 acquire）。
	out, code := desktopPostJSON(t, srv, "/api/tasks",
		`{"title":"让路测试","resources":{"gpu":1},"durationMin":10}`)
	if code != 200 {
		t.Fatalf("建任务失败：%d %v", code, out)
	}
	holder := out["task"].(map[string]any)["id"].(string)
	if out, code = desktopPostJSON(t, srv, "/api/approve", `{"id":"`+holder+`"}`); code != 200 {
		t.Fatalf("批准失败：%d %v", code, out)
	}
	if out, code = desktopPostJSON(t, srv, "/api/acquire", `{"id":"`+holder+`"}`); code != 200 {
		t.Fatalf("持有者应拿到租约：%d %v", code, out)
	}

	// 2) 手动任务来抢（manual 可要求任何可让路的任务让路）→ 409 yield_requested。
	out, code = desktopPostJSON(t, srv, "/api/tasks",
		`{"title":"插队","resources":{"gpu":1},"manual":true}`)
	if code != 200 {
		t.Fatalf("建插队任务失败：%d %v", code, out)
	}
	requester := out["task"].(map[string]any)["id"].(string)
	out, code = desktopPostJSON(t, srv, "/api/acquire", `{"id":"`+requester+`"}`)
	if code != 409 || out["error"] != "yield_requested" {
		t.Fatalf("应请求让路：%d %v", code, out)
	}

	// 3) 持有者到安全点让路（v1 wrap-task 的 result=yielded）→ preempted。
	out, code = desktopPostJSON(t, srv, "/api/release", `{"id":"`+holder+`","result":"yielded"}`)
	if code != 200 || out["preempted"] != true {
		t.Fatalf("让路释放应进入 preempted：%d %v", code, out)
	}

	// 4) 桌面绑定恢复：应回到 approved，并带人工恢复标记。
	res, err := app.ResumeTask(holder)
	if err != nil {
		t.Fatalf("恢复出错：%v", err)
	}
	for _, want := range []string{`"ok":true`, `"status":"approved"`, `"requeueReason":"manual"`} {
		if !strings.Contains(res, want) {
			t.Fatalf("恢复响应缺少 %s：%s", want, res)
		}
	}

	// 5) 已经不是 preempted：再恢复应 400 invalid_param（前端可据此提示）。
	res, err = app.ResumeTask(holder)
	if err != nil {
		t.Fatalf("再次恢复不应抛服务端错误：%v", err)
	}
	if !strings.Contains(res, "invalid_param") {
		t.Fatalf("非 preempted 任务应 invalid_param：%s", res)
	}
	// 6) 不存在的任务 → 404 task_not_found。
	res, _ = app.ResumeTask("task-nope")
	if !strings.Contains(res, "task_not_found") {
		t.Fatalf("不存在的任务应 task_not_found：%s", res)
	}
}
