//go:build windows

package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// notifyTestSettings 造一份「系统 toast 开、其余默认」的设置。
func notifyTestSettings() core.Settings {
	return core.Settings{NotifyToast: true}
}

// stubNotify 替换两个注入点，返回测试结束用的还原函数。
func stubNotify(t *testing.T) (toast *toastRecorder) {
	t.Helper()
	rec := &toastRecorder{}
	oldRun, oldNow, oldClient := toastRun, notifyNow, wechatHTTPClient
	notifyNow = func() time.Time { return time.Date(2026, 12, 2, 10, 0, 0, 0, time.Local) }
	toastRun = func(script string) error {
		rec.calls++
		rec.scripts = append(rec.scripts, script)
		return rec.err
	}
	t.Cleanup(func() {
		toastRun, notifyNow, wechatHTTPClient = oldRun, oldNow, oldClient
	})
	return rec
}

type toastRecorder struct {
	calls   int
	scripts []string
	err     error
}

// ---------- toast 命令构造（纯函数） ----------

func TestBuildToastScript(t *testing.T) {
	script := buildToastScript("有新任务待批准", "「渲染夜景」在保留时段，需要你批准")
	for _, want := range []string{
		"ToastNotificationManager",
		"ToastText02",
		"Microsoft.Windows.PowerShell", // AUMID
		"NotifyIcon",                   // 失败退化路径
		"ShowBalloonTip(5000",
		"'有新任务待批准'",
		"'「渲染夜景」在保留时段，需要你批准'",
	} {
		if !strings.Contains(script, want) {
			t.Fatalf("toast 脚本缺少 %q：\n%s", want, script)
		}
	}
	// 标题空 → 用默认应用名，不能让 toast 出现空白标题
	if got := buildToastScript("  ", "正文"); !strings.Contains(got, "'任务仲裁'") {
		t.Fatalf("空标题应回退应用名：\n%s", got)
	}
}

func TestBuildToastScriptQuotesAndClips(t *testing.T) {
	// 单引号必须翻倍（PowerShell 单引号字符串里唯一需要转义的字符），否则就是注入面
	script := buildToastScript("it's", "a'b")
	if !strings.Contains(script, "'it''s'") || !strings.Contains(script, "'a''b'") {
		t.Fatalf("单引号没有转义：\n%s", script)
	}
	// 超长文本要截断，避免命令行撑爆（按 rune 截，不切坏中文）
	longTitle := strings.Repeat("标", 300)
	longBody := strings.Repeat("正", 900)
	script = buildToastScript(longTitle, longBody)
	if strings.Contains(script, strings.Repeat("标", 300)) {
		t.Fatal("超长标题没有截断")
	}
	if !strings.Contains(script, strings.Repeat("标", toastTitleMax)) {
		t.Fatalf("标题应截断到 %d 个字符", toastTitleMax)
	}
	if !strings.Contains(script, strings.Repeat("正", toastBodyMax)) {
		t.Fatalf("正文应截断到 %d 个字符", toastBodyMax)
	}
}

// ---------- Notify：开关 / 免打扰短路 / 失败静默 ----------

func TestNotifySendsToast(t *testing.T) {
	rec := stubNotify(t)
	app := &App{srv: &fakeAPI{state: map[string]any{"settings": notifyTestSettings()}}}
	if err := app.Notify("任务完成", "渲染夜景 已结束"); err != nil {
		t.Fatalf("开启系统通知时 Notify 应成功：%v", err)
	}
	if rec.calls != 1 {
		t.Fatalf("应调用一次 toast 子进程，实际 %d 次", rec.calls)
	}
	if !strings.Contains(rec.scripts[0], "'任务完成'") {
		t.Fatalf("toast 标题没进脚本：\n%s", rec.scripts[0])
	}
}

func TestNotifySkipsWhenToastDisabled(t *testing.T) {
	rec := stubNotify(t)
	// 默认 NotifyToast=false
	app := &App{srv: &fakeAPI{state: map[string]any{"settings": core.Settings{}}}}
	err := app.Notify("t", "b")
	if err == nil || !strings.Contains(err.Error(), "未开启") {
		t.Fatalf("系统通知关着时应返回「未开启」错误：%v", err)
	}
	if rec.calls != 0 {
		t.Fatalf("关着时不该起子进程，实际 %d 次", rec.calls)
	}
}

func TestNotifySkipsInQuietHours(t *testing.T) {
	rec := stubNotify(t)
	s := notifyTestSettings()
	s.QuietFrom, s.QuietTo = "09:00", "12:00" // notifyNow = 10:00
	app := &App{srv: &fakeAPI{state: map[string]any{"settings": s}}}
	if err := app.Notify("t", "b"); err != nil {
		t.Fatalf("免打扰时段应静默跳过（nil）：%v", err)
	}
	if rec.calls != 0 {
		t.Fatalf("免打扰时段不该发 toast，实际 %d 次", rec.calls)
	}
}

func TestNotifyCrossMidnightQuietHours(t *testing.T) {
	rec := stubNotify(t)
	// notifyNow 固定 10:00；22:00–07:00 覆盖不到，09:00–11:00 覆盖得到。
	s := notifyTestSettings()
	s.QuietFrom, s.QuietTo = "09:00", "11:00"
	app := &App{srv: &fakeAPI{state: map[string]any{"settings": s}}}
	_ = app.Notify("t", "b")
	if rec.calls != 0 {
		t.Fatalf("09:00–11:00 内 10:00 应静音，实际发了 %d 次", rec.calls)
	}
	// 反例：23:00–07:00 不该挡住 10:00
	s.QuietFrom, s.QuietTo = "23:00", "07:00"
	app = &App{srv: &fakeAPI{state: map[string]any{"settings": s}}}
	_ = app.Notify("t", "b")
	if rec.calls != 1 {
		t.Fatalf("23:00–07:00 不该挡 10:00，实际发了 %d 次", rec.calls)
	}
}

func TestNotifyRunFailureIsSilent(t *testing.T) {
	rec := stubNotify(t)
	rec.err = errTestToastFailed
	app := &App{srv: &fakeAPI{state: map[string]any{"settings": notifyTestSettings()}}}
	if err := app.Notify("t", "b"); err != nil {
		t.Fatalf("系统 toast 失败不能报给 UI（只写日志）：%v", err)
	}
	if rec.calls != 1 {
		t.Fatalf("仍应尝试过一次，实际 %d 次", rec.calls)
	}
}

func TestNotifySettingsReadErrorIsSilent(t *testing.T) {
	rec := stubNotify(t)
	// 状态里没有 settings：读不到设置时也不能炸主流程
	app := &App{srv: &fakeAPI{state: map[string]any{}}}
	if err := app.Notify("t", "b"); err != nil {
		t.Fatalf("读设置失败不能报给 UI：%v", err)
	}
	if rec.calls != 0 {
		t.Fatal("读不到设置时不该发")
	}
}

// ---------- WechatPush ----------

func TestWechatPushNotConfigured(t *testing.T) {
	_ = stubNotify(t)
	app := &App{srv: &fakeAPI{state: map[string]any{"settings": core.Settings{}}}}
	raw, err := app.WechatPush("t", "b")
	if err != nil {
		t.Fatalf("未配置不应报错：%v", err)
	}
	var res map[string]any
	if json.Unmarshal([]byte(raw), &res) != nil || res["skipped"] != true {
		t.Fatalf("未配置应返回 skipped 状态：%s", raw)
	}
}

func TestWechatPushSuccess(t *testing.T) {
	_ = stubNotify(t)
	var (
		hits  int32
		title string
		desp  string
		ct    string
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		if r.Method != http.MethodPost {
			t.Errorf("应用 POST，实际 %s", r.Method)
		}
		ct = r.Header.Get("Content-Type")
		var body struct {
			Title string `json:"title"`
			Desp  string `json:"desp"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("请求体不是 JSON：%v", err)
		}
		title, desp = body.Title, body.Desp
		_, _ = w.Write([]byte(`{"code":0,"message":""}`))
	}))
	defer srv.Close()

	s := core.Settings{NotifyWechatURL: srv.URL}
	app := &App{srv: &fakeAPI{state: map[string]any{"settings": s}}}
	raw, err := app.WechatPush("任务完成", "渲染夜景 已结束")
	if err != nil {
		t.Fatalf("推送应成功：%v", err)
	}
	if atomic.LoadInt32(&hits) != 1 {
		t.Fatalf("应请求一次，实际 %d", hits)
	}
	if title != "任务完成" || desp != "渲染夜景 已结束" {
		t.Fatalf("推送内容不对：title=%q desp=%q", title, desp)
	}
	if !strings.Contains(ct, "application/json") {
		t.Fatalf("Content-Type 应为 JSON：%q", ct)
	}
	var res map[string]any
	if json.Unmarshal([]byte(raw), &res) != nil || res["ok"] != true {
		t.Fatalf("成功应返回 ok:true：%s", raw)
	}
}

func TestWechatPushHTTPError(t *testing.T) {
	_ = stubNotify(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()
	s := core.Settings{NotifyWechatURL: srv.URL}
	app := &App{srv: &fakeAPI{state: map[string]any{"settings": s}}}
	if _, err := app.WechatPush("t", "b"); err == nil || !strings.Contains(err.Error(), "HTTP 500") {
		t.Fatalf("非 2xx 应返回中文错误（含状态码），实际 %v", err)
	}
}

func TestWechatPushTimeout(t *testing.T) {
	_ = stubNotify(t)
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(300 * time.Millisecond)
		_, _ = w.Write([]byte(`{"code":0}`))
	}))
	defer slow.Close()
	// 注入 50ms 超时的客户端（默认 8s，测试不能真等）
	wechatHTTPClient = &http.Client{Timeout: 50 * time.Millisecond}
	s := core.Settings{NotifyWechatURL: slow.URL}
	app := &App{srv: &fakeAPI{state: map[string]any{"settings": s}}}
	_, err := app.WechatPush("t", "b")
	if err == nil || !strings.Contains(err.Error(), "超时") {
		t.Fatalf("超时应返回中文超时错误，实际 %v", err)
	}
}

func TestWechatPushQuietSkips(t *testing.T) {
	_ = stubNotify(t)
	var hits int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
	}))
	defer srv.Close()
	s := core.Settings{NotifyWechatURL: srv.URL, QuietFrom: "09:00", QuietTo: "12:00"} // notifyNow=10:00
	app := &App{srv: &fakeAPI{state: map[string]any{"settings": s}}}
	raw, err := app.WechatPush("t", "b")
	if err != nil {
		t.Fatalf("免打扰时段不应报错：%v", err)
	}
	if atomic.LoadInt32(&hits) != 0 {
		t.Fatal("免打扰时段不该发外网请求（一律不发）")
	}
	var res map[string]any
	if json.Unmarshal([]byte(raw), &res) != nil || res["skipped"] != true {
		t.Fatalf("免打扰应返回 skipped 状态：%s", raw)
	}
}

func TestWechatPushBadURL(t *testing.T) {
	_ = stubNotify(t)
	s := core.Settings{NotifyWechatURL: "://bad url"}
	app := &App{srv: &fakeAPI{state: map[string]any{"settings": s}}}
	if _, err := app.WechatPush("t", "b"); err == nil {
		t.Fatal("非法 URL 应返回错误")
	}
}

// ---------- 设置读取兼容两种形状 ----------

func TestLoadNotifySettingsShapes(t *testing.T) {
	want := core.Settings{NotifyToast: true, QuietFrom: "23:00", QuietTo: "07:00", NotifyWechatURL: "https://example.com/x"}
	for name, state := range map[string]map[string]any{
		"结构体": {"settings": want},
		"map": {"settings": map[string]any{"notifyToast": true, "quietFrom": "23:00", "quietTo": "07:00", "notifyWechatURL": "https://example.com/x"}},
	} {
		app := &App{srv: &fakeAPI{state: state}}
		got, err := app.loadNotifySettings()
		if err != nil {
			t.Fatalf("%s：读设置失败：%v", name, err)
		}
		if got.NotifyToast != want.NotifyToast || got.QuietFrom != want.QuietFrom ||
			got.QuietTo != want.QuietTo || got.NotifyWechatURL != want.NotifyWechatURL {
			t.Fatalf("%s：设置解析不对：%+v", name, got)
		}
	}
}

// errTestToastFailed 是注入用的固定错误（toast 子进程失败的替身）。
var errTestToastFailed = &testError{"模拟 toast 失败"}

type testError struct{ s string }

func (e *testError) Error() string { return e.s }
