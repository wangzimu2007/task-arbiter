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

func (f *desktopFakeProc) Terminate(target preempt.ProcInfo) error {
	f.terminated = append(f.terminated, target.PID)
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
	// T22 身份层：测试用 httptest 没有真实 TCP 连接，跳过「进程身份」这一层（cap 仍校验）。
	srv.AllowUnverifiedDesktop = true
	clock := time.Date(2026, 12, 1, 10, 0, 0, 0, time.Local)
	srv.Now = func() time.Time { return clock }
	proc := &desktopFakeProc{}
	srv.Proc = proc
	// T22 加固：调用方 PID 反查注入假实现（真实反查要真 TCP 连接，httptest 里没有）。
	srv.HolderPIDLookup = func(string) int { return 4000 }
	return &App{srv: srv, db: db, dbPath: dbFile}, srv, &clock, proc
}

// TestAppForceKillTaskGated 钉住 T22 加固后的桌面绑定语义（第二轮已接线）：
// 强制终止功能**默认关闭**，密码/短时令牌走 guard 端点：
//   - 默认（开关关）→ 403 force_kill_disabled；
//   - 开关打开但没带令牌 → 401 bad_auth_token；
//   - 带有效令牌 → 通过四层闸门，进入业务校验（任务不存在 → task_not_found）。
//
// 完整的强杀成功/幂等链路由 internal/api 的 forcekill_test 覆盖（那里能注入假进程）。
func TestAppForceKillTaskGated(t *testing.T) {
	app, srv, _, _ := newForceKillApp(t)

	// 默认关闭：桌面端点「强制终止」得到明确的功能未启用提示。
	res, err := app.ForceKillTask("task-nope", "", "", "")
	if err != nil {
		t.Fatalf("功能关闭不应是服务端错误：%v", err)
	}
	if !strings.Contains(res, "force_kill_disabled") {
		t.Fatalf("默认应返回 force_kill_disabled：%s", res)
	}

	// 打开开关（等价于用户先用密码在桌面端点开）后，没带短时令牌 → 401 bad_auth_token。
	if err := srv.Store.Update(func(st *core.State) error {
		st.Settings.ForceKillEnabled = true
		return nil
	}); err != nil {
		t.Fatalf("打开强杀开关失败：%v", err)
	}
	res, err = app.ForceKillTask("task-nope", "", "", "")
	if err != nil {
		t.Fatalf("缺令牌应是 4xx 业务错误而不是服务端错误：%v", err)
	}
	if !strings.Contains(res, "bad_auth_token") {
		t.Fatalf("开关打开后缺令牌应返回 bad_auth_token：%s", res)
	}

	// 第二轮接线后：密码换令牌 → 绑定把 token 放进 body → 通过闸门进入业务校验。
	if _, err := app.EnableForceKillGuard("correct-horse-battery"); err != nil {
		t.Fatalf("设置密码并启用不应是服务端错误：%v", err)
	}
	authRes, err := app.PreemptAuth("correct-horse-battery")
	if err != nil {
		t.Fatalf("密码换令牌不应是服务端错误：%v", err)
	}
	var auth struct {
		OK    bool   `json:"ok"`
		Token string `json:"token"`
	}
	if err := json.Unmarshal([]byte(authRes), &auth); err != nil || !auth.OK || auth.Token == "" {
		t.Fatalf("PreemptAuth 应返回 token：%s（err=%v）", authRes, err)
	}
	res, err = app.ForceKillTask("task-nope", "", "", auth.Token)
	if err != nil {
		t.Fatalf("带令牌后应是 4xx 业务错误而不是服务端错误：%v", err)
	}
	if !strings.Contains(res, "task_not_found") {
		t.Fatalf("带有效令牌后应通过闸门、进入业务校验（task_not_found）：%s", res)
	}
}

// TestAppForceKillTaskRequiresDesktopCapability：进程内桌面绑定（HandleJSON）自动带
// capability，所以不会被 sensitive 闸门拦；不带桌面标记的外部请求才需要手动加头。
func TestAppForceKillTaskRequiresDesktopCapability(t *testing.T) {
	_, srv, _, _ := newForceKillApp(t)
	out, code := srv.HandleJSON("POST", "/api/preempt/force-kill",
		[]byte(`{"taskId":"task-nope","confirm":true}`))
	if code != 403 || out["error"] != "force_kill_disabled" {
		t.Fatalf("进程内桌面调用应通过 capability 闸门后停在第 2 层（功能开关）：%d %v", code, out)
	}
}

// TestDesktopProcessTreeReportRequiresToken：桌面端上报进程树同样必须带 per-lease
// reportToken（acquire 响应里下发），避免任何本机程序伪造别人的进程树。
func TestDesktopProcessTreeReportRequiresToken(t *testing.T) {
	_, srv, _, proc := newForceKillApp(t)
	out, code := desktopPostJSON(t, srv, "/api/tasks",
		`{"title":"上报令牌任务","resources":{"gpu":1},"priority":"P3"}`)
	if code != 200 {
		t.Fatalf("建任务失败：%d %v", code, out)
	}
	taskID := out["task"].(map[string]any)["id"].(string)
	// 测试库默认是保留时段（PolicyBusy）→ 建出来的任务 pending，先批准再申请租约。
	if out, code = desktopPostJSON(t, srv, "/api/approve", `{"id":"`+taskID+`"}`); code != 200 {
		t.Fatalf("批准失败：%d %v", code, out)
	}
	if out, code = desktopPostJSON(t, srv, "/api/acquire", `{"id":"`+taskID+`"}`); code != 200 {
		t.Fatalf("申请租约失败：%d %v", code, out)
	}
	token, _ := out["reportToken"].(string)
	if token == "" {
		t.Fatalf("acquire 应返回 reportToken：%v", out)
	}
	rootStart := time.Date(2026, 12, 1, 10, 0, 0, 0, time.Local)
	proc.procs = []preempt.ProcInfo{
		{PID: 7000, ParentPID: 4000, Name: "powershell.exe", StartedAt: rootStart},
	}
	body, _ := json.Marshal(map[string]any{
		"taskId": taskID, "rootPid": 7000, "rootName": "powershell.exe",
		"rootStartedAt": core.TimeOf(rootStart),
	})
	if out, code = desktopPostJSON(t, srv, "/api/processes", string(body)); code != 403 ||
		out["error"] != "bad_report_token" {
		t.Fatalf("不带 reportToken 的上报应 403 bad_report_token：%d %v", code, out)
	}
	body, _ = json.Marshal(map[string]any{
		"taskId": taskID, "rootPid": 7000, "rootName": "powershell.exe",
		"rootStartedAt": core.TimeOf(rootStart), "reportToken": token,
	})
	if out, code = desktopPostJSON(t, srv, "/api/processes", string(body)); code != 200 {
		t.Fatalf("带正确 reportToken 的上报应成功：%d %v", code, out)
	}
}
