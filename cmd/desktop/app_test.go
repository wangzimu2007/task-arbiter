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
	a.SaveReserved(`{"id":"resv-del","title":"删掉","days":[3],"start":"13:00","end":"14:00"}`)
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
