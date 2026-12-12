//go:build windows

package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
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
	dbFile := filepath.Join(t.TempDir(), "t.db")
	db, err := store.Open(dbFile)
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
	// T22 身份层：测试用 httptest 没有真实 TCP 连接，跳过「进程身份」这一层（cap 仍校验）。
	srv.AllowUnverifiedDesktop = true
	srv.Now = func() time.Time { return time.Date(2026, 11, 30, 10, 0, 0, 0, time.Local) }
	// 通知审计是异步写 DataDir/logs；测试里指到 NUL，避免 TempDir 清理竞态。
	srv.NotifyLogPath = os.DevNull
	return &App{srv: srv, db: db, dbPath: dbFile}, srv
}

// createPending 通过 HTTP 建一个待批准任务，拿回 id。
func createPending(t *testing.T, srv *api.Server) string {
	t.Helper()
	body := strings.NewReader(`{"title":"桌面测试","resources":{"cpu":1},"durationMin":5}`)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/tasks", body)
	// 本机请求：访问控制中间件对非本机请求要求局域网令牌（生产上桌面端也走 127.0.0.1）；
	// Host 也必须是回环字面量，否则先被 Host 白名单 421 拦掉。
	req.RemoteAddr = "127.0.0.1:1234"
	req.Host = "127.0.0.1:8787"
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

// parseRuntimeInfo 解析 GetRuntimeInfo 的 JSON，并断言 7 个契约字段都在。
func parseRuntimeInfo(t *testing.T, a *App) map[string]any {
	t.Helper()
	raw, err := a.GetRuntimeInfo()
	if err != nil {
		t.Fatalf("GetRuntimeInfo 失败：%v", err)
	}
	var info map[string]any
	if err := json.Unmarshal([]byte(raw), &info); err != nil {
		t.Fatalf("GetRuntimeInfo 不是合法 JSON：%v（%s）", err, raw)
	}
	for _, k := range []string{"version", "dataSource", "baseUrl", "addrSource", "pureLocal", "dbPath", "serviceReachable"} {
		if _, ok := info[k]; !ok {
			t.Fatalf("运行信息缺字段 %s：%s", k, raw)
		}
	}
	return info
}

// TestAppGetRuntimeInfoLocal 本地库模式：pureLocal=true、dbPath 是本地库、baseUrl/addrSource 为空。
func TestAppGetRuntimeInfoLocal(t *testing.T) {
	a, _ := newTestApp(t)
	info := parseRuntimeInfo(t, a)

	if info["version"] != core.Version {
		t.Fatalf("version 应为 %s，实际 %v", core.Version, info["version"])
	}
	if info["dataSource"] != "local" {
		t.Fatalf("本地库模式 dataSource 应为 local，实际 %v", info["dataSource"])
	}
	if info["pureLocal"] != true {
		t.Fatalf("本地库模式 pureLocal 应为 true，实际 %v", info["pureLocal"])
	}
	if info["baseUrl"] != "" || info["addrSource"] != "" {
		t.Fatalf("本地库模式 baseUrl/addrSource 应为空：base=%v src=%v", info["baseUrl"], info["addrSource"])
	}
	if info["dbPath"] != a.dbPath || a.dbPath == "" {
		t.Fatalf("本地库模式 dbPath 应为本地库路径，实际 %v（App.dbPath=%q）", info["dbPath"], a.dbPath)
	}
	if info["serviceReachable"] != false {
		t.Fatalf("本地库模式 serviceReachable 应为 false，实际 %v", info["serviceReachable"])
	}
}

// TestAppGetRuntimeInfoService 服务模式：带 baseUrl/addrSource，不带 dbPath。
func TestAppGetRuntimeInfoService(t *testing.T) {
	a := &App{
		srv:        &fakeAPI{},
		src:        "本机服务",
		baseURL:    "http://127.0.0.1:8787/", // 末尾斜杠要规整掉
		addrSource: addrSourceProbe,
	}
	info := parseRuntimeInfo(t, a)

	if info["dataSource"] != "service" {
		t.Fatalf("服务模式 dataSource 应为 service，实际 %v", info["dataSource"])
	}
	if info["baseUrl"] != "http://127.0.0.1:8787" {
		t.Fatalf("baseUrl 应去掉末尾斜杠，实际 %v", info["baseUrl"])
	}
	if info["addrSource"] != "probe" {
		t.Fatalf("addrSource 应为 probe，实际 %v", info["addrSource"])
	}
	if info["pureLocal"] != false {
		t.Fatalf("服务模式 pureLocal 应为 false，实际 %v", info["pureLocal"])
	}
	if info["dbPath"] != "" {
		t.Fatalf("服务模式 dbPath 应为空，实际 %v", info["dbPath"])
	}
	if info["serviceReachable"] != true {
		t.Fatalf("服务模式 serviceReachable 应为 true，实际 %v", info["serviceReachable"])
	}
}

// ---------- 课表 / 保留段 / 设置（分支 B）----------

func stateOf(t *testing.T, a *App) map[string]any {
	t.Helper()
	raw, err := a.GetState()
	if err != nil {
		t.Fatalf("GetState 失败：%v", err)
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		t.Fatalf("解析 state 失败：%v", err)
	}
	return m
}

func TestAppSaveCalendarAppliesDefaultBuffers(t *testing.T) {
	a, _ := newTestApp(t)
	// 设置默认缓冲，验证桌面路径也走同一套默认值
	if res, err := a.SaveSettings(`{"defaultBufferBefore":10,"defaultBufferAfter":30}`); err != nil {
		t.Fatalf("SaveSettings 失败：%v", err)
	} else if !strings.Contains(res, `"ok":true`) {
		t.Fatalf("设置默认缓冲应成功：%s", res)
	}

	res, err := a.SaveCalendar(`{"title":"桌面课","days":[2],"start":"11:00","end":"12:00"}`)
	if err != nil || !strings.Contains(res, `"ok":true`) {
		t.Fatalf("SaveCalendar 失败：%v %s", err, res)
	}

	cal := stateOf(t, a)["calendar"].([]any)
	found := false
	for _, b := range cal {
		m := b.(map[string]any)
		if m["title"] == "桌面课" {
			found = true
			if m["bufferBefore"] != float64(10) || m["bufferAfter"] != float64(30) {
				t.Fatalf("桌面建课表也应套默认缓冲，实际 before=%v after=%v", m["bufferBefore"], m["bufferAfter"])
			}
		}
	}
	if !found {
		t.Fatal("state 里没找到刚建的课表")
	}
}

func TestAppDeleteCalendar(t *testing.T) {
	a, _ := newTestApp(t)
	if _, err := a.SaveCalendar(`{"id":"cal-desktop-1","title":"待删","days":[2],"start":"09:00","end":"10:00"}`); err != nil {
		t.Fatalf("建课表失败：%v", err)
	}
	if res, err := a.DeleteCalendar(`{"id":"cal-desktop-1"}`); err != nil || !strings.Contains(res, `"ok":true`) {
		t.Fatalf("删除失败：%v %s", err, res)
	}
	for _, b := range stateOf(t, a)["calendar"].([]any) {
		if b.(map[string]any)["id"] == "cal-desktop-1" {
			t.Fatal("课表应已删除")
		}
	}
}

func TestAppReservedDisableKeepsEntry(t *testing.T) {
	a, _ := newTestApp(t)
	if res, err := a.SaveReserved(`{"id":"resv-desktop-1","title":"晚上","days":[1,2,3,4,5],"start":"19:00","end":"24:00"}`); err != nil || !strings.Contains(res, `"ok":true`) {
		t.Fatalf("建保留段失败：%v %s", err, res)
	}
	// 停用：块消失、数组里保留 enabled=false
	if res, err := a.SaveReserved(`{"id":"resv-desktop-1","title":"晚上","days":[1,2,3,4,5],"start":"19:00","end":"24:00","enabled":false}`); err != nil || !strings.Contains(res, `"ok":true`) {
		t.Fatalf("停用失败：%v %s", err, res)
	}
	reserved := stateOf(t, a)["reserved"].([]any)
	if len(reserved) != 1 {
		t.Fatalf("停用项应保留在数组里，实际 %d 条", len(reserved))
	}
	if enabled := reserved[0].(map[string]any)["enabled"]; enabled != false {
		t.Fatalf("enabled 应为 false，实际 %v", enabled)
	}
}

func TestAppDeleteReserved(t *testing.T) {
	a, _ := newTestApp(t)
	_, _ = a.SaveReserved(`{"id":"resv-del","title":"删掉","days":[3],"start":"13:00","end":"14:00"}`)
	if res, err := a.DeleteReserved(`{"id":"resv-del"}`); err != nil || !strings.Contains(res, `"ok":true`) {
		t.Fatalf("删除保留段失败：%v %s", err, res)
	}
	if n := len(stateOf(t, a)["reserved"].([]any)); n != 0 {
		t.Fatalf("应清空，实际 %d 条", n)
	}
}

func TestAppSaveSettingsValidation(t *testing.T) {
	a, _ := newTestApp(t)
	// 越界要报错，不能静默成功
	if res, _ := a.SaveSettings(`{"defaultBufferBefore":999}`); strings.Contains(res, `"ok":true`) {
		t.Fatalf("999 分钟应被拒：%s", res)
	}
	if res, err := a.SaveSettings(`{"defaultBufferAfter":5}`); err != nil || !strings.Contains(res, `"ok":true`) {
		t.Fatalf("合法值应成功：%v %s", err, res)
	}
}

// ---------- 最小接口：App 只依赖 arbiterAPI（T5 模块化批次 1）----------

// fakeAPI 只实现 App 真正用到的 6 个方法。
// 接口一旦被悄悄扩大（比如 App 又去调 *api.Server 的其它方法），这里先编译失败，
// 提醒别把具体实现重新绑回桌面层。
type fakeAPI struct {
	state map[string]any
	calls []string
}

func (f *fakeAPI) StateSnapshot() (map[string]any, error) {
	f.calls = append(f.calls, "StateSnapshot")
	return f.state, nil
}

func (f *fakeAPI) ApproveTask(id string) (map[string]any, int) {
	f.calls = append(f.calls, "ApproveTask:"+id)
	return map[string]any{"ok": true}, 200
}

func (f *fakeAPI) DeleteTask(id string) (map[string]any, int) {
	f.calls = append(f.calls, "DeleteTask:"+id)
	return map[string]any{"ok": true}, 200
}

func (f *fakeAPI) ReleaseTask(id string) (map[string]any, int) {
	f.calls = append(f.calls, "ReleaseTask:"+id)
	return map[string]any{"ok": true}, 200
}

func (f *fakeAPI) HandleJSON(method, path string, body []byte) (map[string]any, int) {
	f.calls = append(f.calls, method+" "+path)
	return map[string]any{"ok": true}, 200
}

// TimetableTemplate 返回与真实实现同形状的 JSON（filename + contentBase64）。
func (f *fakeAPI) TimetableTemplate(format string) (string, int) {
	f.calls = append(f.calls, "TimetableTemplate:"+format)
	return `{"filename":"timetable-template.csv","contentBase64":"YWJj"}`, 200
}

var _ arbiterAPI = (*fakeAPI)(nil)

// TestAppDependsOnlyOnMinimalInterface 不碰真库/真服务：只给 App 一个实现最小接口的替身，
// 验证每个绑定方法都只经由接口的 5 个方法完成，且参数原样落到对应实现上。
func TestAppDependsOnlyOnMinimalInterface(t *testing.T) {
	f := &fakeAPI{state: map[string]any{"mode": "available"}}
	a := &App{srv: f} // db 不参与这些调用

	raw, err := a.GetState()
	if err != nil {
		t.Fatalf("GetState 失败：%v", err)
	}
	if !strings.Contains(raw, `"mode":"available"`) {
		t.Fatalf("GetState 应透传 StateSnapshot：%s", raw)
	}
	// 有序调用：断言的是接口调用序列，不能用 map（遍历顺序随机）
	for _, s := range []struct {
		name string
		call func(string) (string, error)
	}{
		{"ApproveTask", a.ApproveTask},
		{"DeleteTask", a.DeleteTask},
		{"ReleaseTask", a.ReleaseTask},
	} {
		if _, err := s.call("t-1"); err != nil {
			t.Fatalf("%s 失败：%v", s.name, err)
		}
	}
	for _, call := range []func(string) (string, error){
		a.SaveCalendar, a.DeleteCalendar, a.SaveReserved, a.DeleteReserved, a.SaveSettings,
	} {
		if _, err := call(`{}`); err != nil {
			t.Fatalf("绑定方法失败：%v", err)
		}
	}

	want := []string{
		"StateSnapshot",
		"ApproveTask:t-1", "DeleteTask:t-1", "ReleaseTask:t-1",
		"POST /api/calendar", "POST /api/calendar/delete",
		"POST /api/reserved", "POST /api/reserved/delete", "POST /api/settings",
	}
	if got := strings.Join(f.calls, ","); got != strings.Join(want, ",") {
		t.Fatalf("接口调用序列不符：\n得到 %s\n期望 %s", got, strings.Join(want, ","))
	}
}

// ---------- 课表多格式导入绑定（TIMETABLE-IMPORT）----------

// TestAppTimetableBindings 导入走 HandleJSON 的 POST，模板走 TimetableTemplate，
// 两个绑定都只经由最小接口完成、参数原样落到实现上。
func TestAppTimetableBindings(t *testing.T) {
	f := &fakeAPI{state: map[string]any{}}
	a := &App{srv: f}

	if res, err := a.ImportTimetable("课表.csv", "YWJj"); err != nil || !strings.Contains(res, `"ok":true`) {
		t.Fatalf("ImportTimetable 失败：%v %s", err, res)
	}
	res, err := a.GetTimetableTemplate("csv")
	if err != nil {
		t.Fatalf("GetTimetableTemplate 失败：%v", err)
	}
	// 模板统一是 {"filename":...,"contentBase64":...}：前端解 base64 存文件
	if !strings.Contains(res, "contentBase64") || !strings.Contains(res, `"filename":"timetable-template.csv"`) {
		t.Fatalf("模板 JSON 形状不对：%s", res)
	}

	want := []string{"POST /api/timetable/import", "TimetableTemplate:csv"}
	if got := strings.Join(f.calls, ","); got != strings.Join(want, ",") {
		t.Fatalf("接口调用序列不符：\n得到 %s\n期望 %s", got, strings.Join(want, ","))
	}
}

// ---------- T83：桌面入口补齐（签到 / 保护名单 / 令牌债务 / 新建任务）----------

// TestAppSigninBindings 签到：标记完成（不传窗口 id 由服务端判定）→ state 里出现
// signinDone、currentSignin 不再拦人；reset 清掉今天的记录后窗口重新生效。
//
// 这两个动作以前桌面端完全没有入口：用户在签到窗口里被拒（acquire 403/409）时，
// 界面既看不到「当前在签到窗口」也没有「标记完成 / 重置」的动作。
func TestAppSigninBindings(t *testing.T) {
	app, srv := newTestApp(t)
	// newTestApp 的 Now = 2026-11-30 10:00（周一）；造一个覆盖它的窗口 09:00–11:00。
	st, err := srv.Store.Load()
	if err != nil {
		t.Fatal(err)
	}
	st.SigninWindows = []core.Window{
		{ID: "signin-t83", Title: "早间签到", Days: []int{1}, Start: "09:00", End: "11:00", Enabled: true},
	}
	if err := srv.Store.Save(st); err != nil {
		t.Fatal(err)
	}
	// 窗口生效：state.currentSignin 非空。
	if state := stateOf(t, app); state["currentSignin"] == nil {
		t.Fatal("10:00 应处于签到窗口内（currentSignin 非空）")
	}

	// 不传 windowId：服务端自己判定当前窗口。
	res, err := app.SigninDone("")
	if err != nil {
		t.Fatalf("SigninDone 失败：%v", err)
	}
	if !strings.Contains(res, `"ok":true`) || !strings.Contains(res, `"windowId":"signin-t83"`) {
		t.Fatalf("标记完成响应不对（应含 ok + windowId）：%s", res)
	}
	state := stateOf(t, app)
	if done, ok := state["signinDone"].([]any); !ok || len(done) != 1 {
		t.Fatalf("state.signinDone 应有 1 条，实际 %v", state["signinDone"])
	}
	if state["currentSignin"] != nil {
		t.Fatal("当天已签完的窗口不应再出现在 currentSignin（否则会一直拦人）")
	}

	// reset 今天：removed=1，窗口重新生效。
	res, err = app.SigninReset(`{}`)
	if err != nil {
		t.Fatalf("SigninReset 失败：%v", err)
	}
	if !strings.Contains(res, `"removed":1`) {
		t.Fatalf("reset 应删掉 1 条，实际：%s", res)
	}
	state = stateOf(t, app)
	if len(state["signinDone"].([]any)) != 0 {
		t.Fatalf("reset 后 signinDone 应为空：%v", state["signinDone"])
	}
	if state["currentSignin"] == nil {
		t.Fatal("reset 后签到窗口应重新生效")
	}

	// 没有窗口时标记完成要给 409 no_window（前端据此显示原因，而不是静默成功）。
	st, _ = srv.Store.Load()
	st.SigninWindows = nil
	if err := srv.Store.Save(st); err != nil {
		t.Fatal(err)
	}
	res, err = app.SigninDone("")
	if err != nil {
		t.Fatalf("无窗口时 SigninDone 不该返回 Go error（业务错误走 JSON）：%v", err)
	}
	if !strings.Contains(res, "no_window") {
		t.Fatalf("无窗口时应回 no_window：%s", res)
	}
}

// TestAppProtectedBindings 保护名单：新增 → 出现在 state.protected；停用（同 id 覆盖
// enabled=false）→ 条目还在但 enabled=false；删除 → 消失；defaults 恢复内置三项。
func TestAppProtectedBindings(t *testing.T) {
	app, _ := newTestApp(t)

	res, err := app.SaveProtected(`{"id":"prot-t83","name":"测试守护","match":"testdaemon","kind":"process","reason":"测试用"}`)
	if err != nil || !strings.Contains(res, `"ok":true`) {
		t.Fatalf("新增保护名单失败：%v %s", err, res)
	}
	state := stateOf(t, app)
	list := state["protected"].([]any)
	if len(list) != 1 {
		t.Fatalf("保护名单应有 1 条，实际 %d", len(list))
	}
	entry := list[0].(map[string]any)
	if entry["match"] != "testdaemon" || entry["kind"] != "process" || entry["enabled"] != true {
		t.Fatalf("保护名单字段不对：%v", entry)
	}

	// 停用：服务端没有单独的 toggle 端点，按同 id 覆盖整条（前端也走这条路径）。
	res, err = app.SaveProtected(`{"id":"prot-t83","name":"测试守护","match":"testdaemon","kind":"process","reason":"测试用","enabled":false}`)
	if err != nil || !strings.Contains(res, `"ok":true`) {
		t.Fatalf("停用保护名单失败：%v %s", err, res)
	}
	state = stateOf(t, app)
	list = state["protected"].([]any)
	if len(list) != 1 {
		t.Fatalf("停用应保留条目，实际 %d 条", len(list))
	}
	if enabled := list[0].(map[string]any)["enabled"]; enabled != false {
		t.Fatalf("停用后 enabled 应为 false，实际 %v", enabled)
	}

	// 删除：再删要给 not_found（前端要能显示原因）。
	if res, err := app.DeleteProtected("prot-t83"); err != nil || !strings.Contains(res, `"ok":true`) {
		t.Fatalf("删除保护名单失败：%v %s", err, res)
	}
	if n := len(stateOf(t, app)["protected"].([]any)); n != 0 {
		t.Fatalf("删除后保护名单应为空，实际 %d 条", n)
	}
	if res, _ := app.DeleteProtected("prot-t83"); !strings.Contains(res, "not_found") {
		t.Fatalf("重复删除应回 not_found：%s", res)
	}

	// 恢复内置三项（RustDesk / ToDesk / Tailscale），且重复恢复不重复添加。
	if res, err := app.RestoreProtectedDefaults(); err != nil || !strings.Contains(res, `"ok":true`) {
		t.Fatalf("恢复默认保护名单失败：%v %s", err, res)
	}
	if res, err := app.RestoreProtectedDefaults(); err != nil || !strings.Contains(res, `"ok":true`) {
		t.Fatalf("二次恢复默认失败：%v %s", err, res)
	}
	list = stateOf(t, app)["protected"].([]any)
	if len(list) != 3 {
		t.Fatalf("默认保护名单应为 3 条（幂等），实际 %d", len(list))
	}
	for _, want := range []string{"rustdesk", "todesk", "tailscale"} {
		found := false
		for _, x := range list {
			if x.(map[string]any)["match"] == want {
				found = true
			}
		}
		if !found {
			t.Fatalf("默认保护名单里缺 %s：%v", want, list)
		}
	}
}

// TestAppDebtBindings 令牌（债务）：GET 返回 debts+check（对象不是数组），
// 可还的令牌 repay-start 成功建还原租约；还不回去的令牌要能返回 409 + detail 原因
// （这正是「界面无法解释原因」的修复点）；未知 id → 404。
func TestAppDebtBindings(t *testing.T) {
	app, srv := newTestApp(t)
	st, err := srv.Store.Load()
	if err != nil {
		t.Fatal(err)
	}
	// 一条服务类令牌（CanRepay 恒真，便于验证成功路径）+ 一条明显装不下的 vram 令牌。
	st.Debts = []core.Debt{
		{ID: "debt-svc", Holder: "task-a", Resource: core.DebtResource{Kind: "service", Label: "服务类"},
			State: core.DebtOpen},
		{ID: "debt-big", Holder: "task-b", Resource: core.DebtResource{Kind: "vram", AmountGB: 999, Label: "大显存"},
			State: core.DebtOpen},
	}
	if err := srv.Store.Save(st); err != nil {
		t.Fatal(err)
	}

	res, err := app.GetDebts()
	if err != nil {
		t.Fatalf("GetDebts 失败：%v", err)
	}
	var body map[string]any
	if err := json.Unmarshal([]byte(res), &body); err != nil {
		t.Fatalf("GetDebts 不是合法 JSON：%v（%s）", err, res)
	}
	if _, ok := body["debts"].([]any); !ok {
		t.Fatalf("debts 字段应是数组（v1 契约）：%s", res)
	}
	check, ok := body["check"].(map[string]any)
	if !ok || len(check) != 2 {
		t.Fatalf("check 应是按 debt id 的对象：%s", res)
	}
	svc := check["debt-svc"].(map[string]any)
	if svc["repayable"] != true {
		t.Fatalf("服务类令牌应可还：%v", svc)
	}
	big := check["debt-big"].(map[string]any)
	if big["repayable"] != false {
		t.Fatalf("999GB 的令牌不该可还：%v", big)
	}
	if hint := StringOf(big["hint"]); !strings.Contains(hint, "装不下") {
		t.Fatalf("不可还时应带原因（装不下）：%v", big)
	}

	// 可还 → repay-start 成功，并留下还原租约。
	res, err = app.DebtRepayStart("debt-svc")
	if err != nil || !strings.Contains(res, `"ok":true`) || !strings.Contains(res, `"lease"`) {
		t.Fatalf("repay-start 应成功并返回还原租约：%v %s", err, res)
	}
	state := stateOf(t, app)
	if len(state["leases"].([]any)) != 1 {
		t.Fatalf("repay-start 后应有 1 条还原租约，实际 %v", state["leases"])
	}

	// 还不回去 → 409 业务体 + detail 原因（不是 500，也不是静默失败）。
	res, err = app.DebtRepayStart("debt-big")
	if err != nil {
		t.Fatalf("不可还时不该返回 Go error（业务错误走 JSON）：%v", err)
	}
	if !strings.Contains(res, "not_repayable") || !strings.Contains(res, "装不下") {
		t.Fatalf("不可还应回 not_repayable + 原因：%s", res)
	}

	// request-repay：只打标记，不建租约；未知 id → 404。
	if res, err := app.DebtRequestRepay("debt-big"); err != nil || !strings.Contains(res, `"ok":true`) {
		t.Fatalf("request-repay 失败：%v %s", err, res)
	}
	if res, _ := app.DebtRequestRepay("debt-missing"); !strings.Contains(res, "debt not found") {
		t.Fatalf("未知令牌应 404：%s", res)
	}
}

// StringOf 把任意 JSON 解出的值转成字符串（nil → 空串），测试里只为读错误原因。
func StringOf(v any) string {
	if v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return s
	}
	b, _ := json.Marshal(v)
	return string(b)
}

// TestAppCreateTaskBindings 新建任务：保留时段 → pending（界面要告诉用户需批准）；
// manual=true → approved；空 title / 未知依赖 → 400 invalid_param（带 detail 原因）；
// P-1 走桌面 capability（进程内注入）应放行 —— 这是「桌面端才能建 P-1」的既有语义。
func TestAppCreateTaskBindings(t *testing.T) {
	app, _ := newTestApp(t)

	res, err := app.CreateTask(`{"title":"桌面新建","resources":{"cpu":1},"durationMin":5,"kind":"file"}`)
	if err != nil {
		t.Fatalf("CreateTask 失败：%v", err)
	}
	var body map[string]any
	if err := json.Unmarshal([]byte(res), &body); err != nil {
		t.Fatalf("CreateTask 响应不是 JSON：%v（%s）", err, res)
	}
	task, ok := body["task"].(map[string]any)
	if !ok {
		t.Fatalf("响应缺 task：%s", res)
	}
	if task["status"] != "pending" {
		t.Fatalf("保留时段建任务应为 pending，实际 %v", task["status"])
	}

	// manual=true → approved（人工任务不受保留时段拦截）。
	res, err = app.CreateTask(`{"title":"手动任务","resources":["cpu"],"durationMin":5,"manual":true}`)
	if err != nil || !strings.Contains(res, `"status":"approved"`) {
		t.Fatalf("manual 任务应 approved：%v %s", err, res)
	}

	// 空 title → 400 invalid_param + detail。
	res, err = app.CreateTask(`{"title":"   ","resources":{"cpu":1}}`)
	if err != nil {
		t.Fatalf("空 title 不该返回 Go error：%v", err)
	}
	if !strings.Contains(res, "invalid_param") || !strings.Contains(res, "title") {
		t.Fatalf("空 title 应回 invalid_param + detail：%s", res)
	}

	// 未知依赖 → 400 invalid_param（DAG 防环/存在性校验在写入口）。
	res, err = app.CreateTask(`{"title":"依赖不存在","resources":{"cpu":1},"dependsOn":["task-nope"]}`)
	if err != nil {
		t.Fatalf("未知依赖不该返回 Go error：%v", err)
	}
	if !strings.Contains(res, "invalid_param") {
		t.Fatalf("未知依赖应回 invalid_param：%s", res)
	}

	// P-1：进程内调用自动带桌面 capability，应允许（普通本机脚本会被 403）。
	res, err = app.CreateTask(`{"title":"P-1 任务","resources":{"cpu":1},"priority":"P-1"}`)
	if err != nil {
		t.Fatalf("P-1 创建失败：%v", err)
	}
	if !strings.Contains(res, `"ok":true`) {
		t.Fatalf("桌面端应能创建 P-1：%s", res)
	}
}

// ---------- 安全档位预设绑定（T19）----------

// TestAppSecurityPresetBindings 两个新绑定都只经由最小接口转发到 /api/security/*，
// 参数原样落到实现上（语义/校验/审计全在服务端，桌面壳不重复实现）。
func TestAppSecurityPresetBindings(t *testing.T) {
	f := &fakeAPI{state: map[string]any{}}
	a := &App{srv: f}

	if res, err := a.GetSecurityPresets(); err != nil || !strings.Contains(res, `"ok":true`) {
		t.Fatalf("GetSecurityPresets 失败：%v %s", err, res)
	}
	if _, err := a.ApplySecurityPreset(`{"name":"local-readonly","confirm":false}`); err != nil {
		t.Fatalf("ApplySecurityPreset 失败：%v", err)
	}

	want := []string{"GET /api/security/presets", "POST /api/security/preset"}
	if got := strings.Join(f.calls, ","); got != strings.Join(want, ",") {
		t.Fatalf("接口调用序列不符：\n得到 %s\n期望 %s", got, strings.Join(want, ","))
	}
}
