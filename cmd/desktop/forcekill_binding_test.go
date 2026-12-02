//go:build windows

package main

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/api"
	"github.com/wangzimu2007/task-arbiter/internal/core"
	"github.com/wangzimu2007/task-arbiter/internal/preempt"
	"github.com/wangzimu2007/task-arbiter/internal/store"
)

// desktopFakeProc 是桌面绑定测试用的假进程控制器（绝不真的终止进程）。
type desktopFakeProc struct {
	procs      []preempt.ProcInfo
	terminated []int
}

func (f *desktopFakeProc) Processes() ([]preempt.ProcInfo, error) { return f.procs, nil }

func (f *desktopFakeProc) Terminate(pid int) error {
	f.terminated = append(f.terminated, pid)
	return nil
}

// newForceKillApp 建一个时钟可推进、进程控制器可注入的桌面 App（不启动窗口）。
func newForceKillApp(t *testing.T) (*App, *api.Server, *time.Time, *desktopFakeProc) {
	t.Helper()
	dbFile := filepath.Join(t.TempDir(), "t.db")
	db, err := store.Open(dbFile)
	if err != nil {
		t.Fatalf("打开库失败：%v", err)
	}
	t.Cleanup(func() { db.Close() })
	st := &core.State{
		SchemaVersion: store.SchemaVersion,
		Resources:     map[string]core.Resource{"gpu": {Capacity: 1}, "cpu": {Capacity: 2}},
		Timetable:     core.Timetable{DefaultPolicy: core.PolicyBusy},
	}
	if err := db.Save(st); err != nil {
		t.Fatalf("初始化失败：%v", err)
	}
	srv := api.New(db, fakeProbes{goodProbe()})
	clock := time.Date(2026, 12, 1, 10, 0, 0, 0, time.Local)
	srv.Now = func() time.Time { return clock }
	proc := &desktopFakeProc{}
	srv.Proc = proc
	return &App{srv: srv, db: db, dbPath: dbFile}, srv, &clock, proc
}

// TestAppForceKillTask 桌面绑定 App.ForceKillTask（T22）：P-1 显式确认后强杀持有者
// 进程树 → preempted（带中断快照）→ 重复调用幂等返回 alreadyKilled。
func TestAppForceKillTask(t *testing.T) {
	app, srv, clock, proc := newForceKillApp(t)

	// 1) 持有者（P3）建任务、批准、拿租约。
	out, code := desktopPostJSON(t, srv, "/api/tasks",
		`{"title":"被强杀持有者","resources":{"gpu":1},"durationMin":10,"priority":"P3"}`)
	if code != 200 {
		t.Fatalf("建持有者失败：%d %v", code, out)
	}
	holder := out["task"].(map[string]any)["id"].(string)
	if out, code = desktopPostJSON(t, srv, "/api/approve", `{"id":"`+holder+`"}`); code != 200 {
		t.Fatalf("批准失败：%d %v", code, out)
	}
	if out, code = desktopPostJSON(t, srv, "/api/acquire", `{"id":"`+holder+`"}`); code != 200 {
		t.Fatalf("持有者应拿到租约：%d %v", code, out)
	}

	// 2) P-1 请求者来抢 → yield_requested → 推进 181s → 宽限超时。
	out, code = desktopPostJSON(t, srv, "/api/tasks",
		`{"title":"P-1 抢占方","resources":{"gpu":1},"priority":"P-1"}`)
	if code != 200 {
		t.Fatalf("建请求者失败：%d %v", code, out)
	}
	requester := out["task"].(map[string]any)["id"].(string)
	if out, code = desktopPostJSON(t, srv, "/api/approve", `{"id":"`+requester+`"}`); code != 200 {
		t.Fatalf("批准请求者失败：%d %v", code, out)
	}
	if out, code = desktopPostJSON(t, srv, "/api/acquire", `{"id":"`+requester+`"}`); code != 409 ||
		out["error"] != "yield_requested" {
		t.Fatalf("应先请求让路：%d %v", code, out)
	}
	*clock = clock.Add(181 * time.Second)
	if out, code = desktopPostJSON(t, srv, "/api/acquire", `{"id":"`+requester+`"}`); code != 409 ||
		out["error"] != "blocked_by_non_yieldable" {
		t.Fatalf("宽限期过后应 blocked_by_non_yieldable：%d %v", code, out)
	}

	// 3) 持有者上报进程树（根 7000 + 子 7001）。
	rootStart := clock.Add(-5 * time.Minute)
	body, _ := json.Marshal(map[string]any{
		"taskId": holder, "rootPid": 7000, "rootName": "powershell.exe",
		"rootStartedAt": core.TimeOf(rootStart),
		"children": []map[string]any{
			{"pid": 7001, "name": "cmd.exe", "startedAt": core.TimeOf(rootStart.Add(time.Second))},
		},
	})
	if out, code = desktopPostJSON(t, srv, "/api/processes", string(body)); code != 200 {
		t.Fatalf("上报进程树失败：%d %v", code, out)
	}
	proc.procs = []preempt.ProcInfo{
		{PID: 7000, ParentPID: 1, Name: "powershell.exe", StartedAt: rootStart},
		{PID: 7001, ParentPID: 7000, Name: "cmd.exe", StartedAt: rootStart.Add(time.Second)},
	}

	// 4) 桌面绑定强杀（UI 二次确认后传 confirm=true）→ preempted + 中断快照。
	res, err := app.ForceKillTask(holder, "", requester)
	if err != nil {
		t.Fatalf("强杀绑定报错：%v", err)
	}
	for _, want := range []string{`"ok":true`, `"preempted":true`, `"forceKilled":true`, `"requeueAt"`} {
		if !strings.Contains(res, want) {
			t.Fatalf("强杀响应缺少 %s：%s", want, res)
		}
	}
	if len(proc.terminated) != 2 {
		t.Fatalf("应终止 2 个进程：%v", proc.terminated)
	}

	// 5) 幂等：再调一次返回 alreadyKilled，不重复终止。
	res, err = app.ForceKillTask(holder, "", requester)
	if err != nil {
		t.Fatalf("重复强杀不应抛错：%v", err)
	}
	if !strings.Contains(res, `"alreadyKilled":true`) {
		t.Fatalf("重复强杀应幂等：%s", res)
	}
	if len(proc.terminated) != 2 {
		t.Fatalf("重复调用不应再次终止进程：%v", proc.terminated)
	}
}

// TestAppForceKillTaskRejectsUnknown：绑定层的 4xx 业务错误原样返回给前端
// （前端据此显示「任务不存在 / 没有活跃租约」等提示，而不是服务端错误）。
func TestAppForceKillTaskRejectsUnknown(t *testing.T) {
	app, _, _, _ := newForceKillApp(t)
	res, err := app.ForceKillTask("task-nope", "", "")
	if err != nil {
		t.Fatalf("不存在的任务不应抛服务端错误：%v", err)
	}
	if !strings.Contains(res, "task_not_found") {
		t.Fatalf("应返回 task_not_found：%s", res)
	}
}
