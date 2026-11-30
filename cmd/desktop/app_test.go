//go:build windows

package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/api"
	"github.com/wangzimu2007/task-arbiter/internal/core"
	"github.com/wangzimu2007/task-arbiter/internal/store"
)

type fakeProbes struct{ r core.ProbeResult }

func (f fakeProbes) Snapshot() core.ProbeResult { return f.r }

func goodProbe() core.ProbeResult {
	return core.ProbeResult{
		VramTotalGB: 24, VramUsedGB: 4, VramUtilPct: 5, VramOK: true,
		RamTotalGB: 64, RamFreeGB: 48, RamLoadPct: 20, RamOK: true,
		CPUUtilPct: 10, CPUOK: true, ForegroundOK: true,
	}
}

// newTestApp 建一个用临时库的 App（不启动窗口）。
func newTestApp(t *testing.T) (*App, *api.Server) {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatalf("打开库失败：%v", err)
	}
	t.Cleanup(func() { db.Close() })
	st := &core.State{
		SchemaVersion: store.SchemaVersion,
		Resources:     map[string]core.Resource{"gpu": {Capacity: 1}, "cpu": {Capacity: 2}, "foreground": {Capacity: 1}},
		Timetable: core.Timetable{
			DefaultPolicy: core.PolicyBusy, // 保留时段：新建任务会 pending
		},
	}
	if err := db.Save(st); err != nil {
		t.Fatalf("初始化失败：%v", err)
	}
	srv := api.New(db, fakeProbes{goodProbe()})
	srv.Now = func() time.Time { return time.Date(2026, 11, 30, 10, 0, 0, 0, time.Local) }
	return &App{srv: srv, db: db}, srv
}

// createPending 通过 HTTP 建一个待批准任务，拿回 id。
func createPending(t *testing.T, srv *api.Server) string {
	t.Helper()
	body := strings.NewReader(`{"title":"桌面测试","resources":{"cpu":1},"durationMin":5}`)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/tasks", body)
	req.Header.Set("Content-Type", "application/json")
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("建任务失败：%d %s", rec.Code, rec.Body.String())
	}
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("解析失败：%v", err)
	}
	task := out["task"].(map[string]any)
	if task["status"] != "pending" {
		t.Fatalf("保留时段应 pending：%v", task["status"])
	}
	return task["id"].(string)
}

func TestAppApproveTask(t *testing.T) {
	app, srv := newTestApp(t)
	id := createPending(t, srv)

	res, err := app.ApproveTask(id)
	if err != nil {
		t.Fatalf("批准出错：%v", err)
	}
	if !strings.Contains(res, `"ok":true`) {
		t.Fatalf("应返回 ok：%s", res)
	}
	// 再批一次：应返回 409 的业务体（不是 500）
	res, _ = app.ApproveTask(id)
	if !strings.Contains(res, "bad_state") {
		t.Fatalf("重复批准应 bad_state：%s", res)
	}
}

func TestAppDeleteTask(t *testing.T) {
	app, srv := newTestApp(t)
	id := createPending(t, srv)
	if _, err := app.DeleteTask(id); err != nil {
		t.Fatalf("删除出错：%v", err)
	}
	// 再删：404 业务体
	res, _ := app.DeleteTask(id)
	if !strings.Contains(res, "task_not_found") {
		t.Fatalf("重复删除应 task_not_found：%s", res)
	}
}

func TestAppReleaseTask(t *testing.T) {
	app, srv := newTestApp(t)
	id := createPending(t, srv)
	if _, err := app.ApproveTask(id); err != nil {
		t.Fatalf("批准出错：%v", err)
	}
	// 保留时段申请会被 reserved_now 挡住，这里直接造一条租约再释放
	st, _ := srv.Store.Load()
	st.Leases = []core.Lease{{ID: "lease-x", TaskID: id, Resources: map[string]int{"cpu": 1},
		ExpiresAt: core.TimeOf(time.Now().Add(time.Hour))}}
	if err := srv.Store.Save(st); err != nil {
		t.Fatal(err)
	}
	if res, err := app.ReleaseTask(id); err != nil || !strings.Contains(res, `"ok":true`) {
		t.Fatalf("释放失败：%v %s", err, res)
	}
	st, _ = srv.Store.Load()
	if len(st.Leases) != 0 {
		t.Fatalf("释放后不该有租约")
	}
}

func TestAppGetStateJSON(t *testing.T) {
	app, _ := newTestApp(t)
	raw, err := app.GetState()
	if err != nil {
		t.Fatalf("取状态失败：%v", err)
	}
	var st map[string]any
	if err := json.Unmarshal([]byte(raw), &st); err != nil {
		t.Fatalf("状态不是合法 JSON：%v", err)
	}
	for _, k := range []string{"mode", "ledger", "leases", "pending", "awayWindows"} {
		if _, ok := st[k]; !ok {
			t.Fatalf("状态缺字段 %s", k)
		}
	}
}
