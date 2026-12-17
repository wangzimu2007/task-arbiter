package api

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/apibase"
	"github.com/wangzimu2007/task-arbiter/internal/core"
	"github.com/wangzimu2007/task-arbiter/internal/store"
)

type fakeProbes struct{ r core.ProbeResult }

func (f fakeProbes) Snapshot() core.ProbeResult { return f.r }

func newTestServer(t *testing.T, st *core.State, p core.ProbeResult) *Server {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatalf("打开库失败：%v", err)
	}
	t.Cleanup(func() { db.Close() })
	if st != nil {
		if err := db.Save(st); err != nil {
			t.Fatalf("保存失败：%v", err)
		}
	}
	s := New(db, fakeProbes{p})
	s.Now = func() time.Time { return time.Date(2026, 11, 30, 10, 0, 0, 0, time.Local) }
	// T22：单测默认注入空进程快照的假控制器 —— 任何用例都不可能真的枚举/终止
	// 本机进程；需要特定进程树的用例自己覆盖 s.Proc。
	s.Proc = &fakeProcController{}
	// T22 加固：调用方 PID 反查也注入假实现（真实反查要真 TCP 连接；httptest 里没有）。
	// 4000 是测试里假进程树的「wrapper 进程」PID，root 进程的 ParentPID 都挂到它下面。
	s.HolderPIDLookup = func(string) int { return 4000 }
	// T22 身份层：httptest 没有真实 TCP 连接，进程身份反查必然失败。测试统一跳过
	// 「进程身份」这一层（cap 仍然必须正确）；身份层本身有注入式专项测试。
	s.AllowUnverifiedDesktop = true
	// 通知审计是异步写 DataDir/logs；测试里指到 NUL，避免 TempDir 清理竞态。
	s.NotifyLogPath = os.DevNull
	return s
}

// localReq 把请求标成"本机"。
//
// 为什么要它：Handler() 外层挂了访问控制中间件，非本机请求必须带局域网令牌。
// 这些测试验证的是业务逻辑，全都模拟本机调用（生产上服务也只绑 127.0.0.1）；
// httptest.NewRequest 默认 RemoteAddr 是 192.0.2.1:1234（TEST-NET），不标一下
// 就会被当成局域网请求而 403。
//
// Host 也要改：httptest.NewRequest 默认 Host=example.com，而访问控制第一层就是
// Host 白名单（防 DNS rebinding），不改会先被 421 bad_host 拦掉。
func localReq(r *http.Request) *http.Request {
	r.RemoteAddr = "127.0.0.1:1234"
	r.Host = "127.0.0.1:8787"
	return r
}

// get 是普通本机消费者（无桌面头）的行为基线助手；受信桌面用 getDesktop。
// 既有业务用例默认按受信桌面读完整 state；对外最小披露/第三方消费者用例用 get。
func get(t *testing.T, s *Server, path string) (int, map[string]any) {
	t.Helper()
	return getWithHeaders(t, s, path, nil)
}

func getDesktop(t *testing.T, s *Server, path string) (int, map[string]any) {
	t.Helper()
	// 受信桌面读取完整 state（R2-31/C3 后非桌面状态会最小披露）；普通消费者基线请用 get。
	return getWithHeaders(t, s, path, map[string]string{
		apibase.HeaderClient:     apibase.ClientDesktop,
		apibase.HeaderDesktopCap: s.DesktopCapability(),
	})
}

func TestHealth(t *testing.T) {
	s := newTestServer(t, nil, core.ProbeResult{})
	code, body := getDesktop(t, s, "/api/health")
	if code != 200 || body["ok"] != true {
		t.Fatalf("health 不对：%d %v", code, body)
	}
	if body["stateReadable"] != true {
		t.Fatalf("空库也应可读：%v", body)
	}
}

func TestStateFields(t *testing.T) {
	st := &core.State{
		SchemaVersion: 1,
		Resources:     map[string]core.Resource{"gpu": {Capacity: 1}, "cpu": {Capacity: 2}},
		Settings:      core.Settings{TermStart: "2026-08-24"},
		Timetable: core.Timetable{
			TermStart:     "2026-08-24",
			DefaultPolicy: core.PolicyFree,
			Blocks: []core.Block{
				{ID: "c1", Days: []int{1}, Start: "08:00", End: "12:00", Policy: core.PolicyFree},
				{ID: "r1", Days: []int{1, 2, 3, 4, 5, 6, 7}, Start: "09:00", End: "24:00", Policy: core.PolicyBusy},
			},
		},
		Registry:  []core.RegistryEntry{{Name: "Daily-All", Enabled: true}},
		Protected: []core.Protected{{ID: "p1", Name: "ToDesk", Match: "todesk", Enabled: true}},
		Tasks:     []core.Task{{ID: "task-1", Title: "t", Status: core.TaskDone}},
		Leases: []core.Lease{{ID: "l1", TaskID: "task-1", Resources: map[string]int{"gpu": 1},
			ExpiresAt: core.TimeOf(time.Date(2026, 11, 30, 12, 0, 0, 0, time.Local))}},
		Debts: []core.Debt{{ID: "d1", Holder: "arbiter", State: core.DebtOpen,
			Resource: core.DebtResource{Kind: "vram", AmountGB: 5}}},
	}
	p := core.ProbeResult{
		VramTotalGB: 24, VramUsedGB: 4, VramUtilPct: 10, VramOK: true,
		RamTotalGB: 64, RamFreeGB: 48, RamLoadPct: 20, RamOK: true,
		CPUUtilPct: 15, CPUOK: true, Foreground: []string{"yuanshen.exe"}, ForegroundOK: true,
	}
	s := newTestServer(t, st, p)
	code, body := getDesktop(t, s, "/api/state")
	if code != 200 {
		t.Fatalf("state 失败：%d %v", code, body)
	}
	// 10:00 周一：课表 08-12 命中 → available
	if body["mode"] != "available" {
		t.Fatalf("mode 应为 available，got %v", body["mode"])
	}
	if body["currentWeek"] != float64(15) {
		t.Fatalf("第 15 周，got %v", body["currentWeek"])
	}
	led := body["ledger"].(map[string]any)
	vram := led["vram"].(map[string]any)
	// 24 - 4 - 5（借出未还）= 15
	if vram["freeRealGB"] != 15.0 {
		t.Fatalf("freeReal 应扣掉令牌：%v", vram["freeRealGB"])
	}
	fg := led["foreground"].(map[string]any)
	// P0：进程存在（detected）不等于真实前台；无 provider 时 busy=false/known=false。
	if fg["busy"] != false || fg["known"] != false {
		t.Fatalf("进程存在不应再被当成真实前台：%v", fg)
	}
	if detected, _ := fg["detected"].([]any); len(detected) != 1 || detected[0] != "yuanshen.exe" {
		t.Fatalf("detected 应保留游戏进程事实：%v", fg)
	}
	usage := body["usage"].(map[string]any)
	if usage["gpu"] != float64(1) {
		t.Fatalf("usage 不对：%v", usage)
	}
	if len(body["tasks"].([]any)) != 1 || len(body["debts"].([]any)) != 1 {
		t.Fatalf("实体没带出来")
	}
	// v1 兼容字段
	if _, ok := body["calendar"]; !ok {
		t.Fatalf("缺 calendar 兼容字段")
	}
	if _, ok := body["reserved"]; !ok {
		t.Fatalf("缺 reserved 兼容字段")
	}
}

func TestStateNotFound(t *testing.T) {
	s := newTestServer(t, nil, core.ProbeResult{})
	code, body := getDesktop(t, s, "/api/nope")
	if code != 404 || body["error"] != "not found" {
		t.Fatalf("未知路径应 404：%d %v", code, body)
	}
}

func TestMethodNotAllowed(t *testing.T) {
	s := newTestServer(t, nil, core.ProbeResult{})
	rec := httptest.NewRecorder()
	req := localReq(httptest.NewRequest(http.MethodPost, "/api/state", nil))
	// 默认 AI 访问模式是 readonly：先加桌面端豁免，才测得到"方法不对 → 405"这一层。
	req.Header.Set(apibase.HeaderClient, apibase.ClientDesktop)
	// T22 复审 A：凡带桌面标记的请求都要正确 capability（这里验的是 405，不是豁免）。
	req.Header.Set(apibase.HeaderDesktopCap, s.DesktopCapability())
	s.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST /api/state 应 405，got %d", rec.Code)
	}
}
