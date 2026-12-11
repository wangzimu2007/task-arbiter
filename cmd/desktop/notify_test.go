//go:build windows

package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/api"
	"github.com/wangzimu2007/task-arbiter/internal/core"
	"github.com/wangzimu2007/task-arbiter/internal/store"
)

// notifyTestSettings 造一份「系统 toast 开、其余默认」的设置。
func notifyTestSettings() core.Settings {
	return core.Settings{NotifyToast: true}
}

// stubNotify 替换两个注入点，返回测试结束用的还原函数。
func stubNotify(t *testing.T) (toast *toastRecorder) {
	t.Helper()
	rec := &toastRecorder{}
	oldRun, oldNow := toastRun, notifyNow
	notifyNow = func() time.Time { return time.Date(2026, 12, 2, 10, 0, 0, 0, time.Local) }
	toastRun = func(script string) error {
		rec.calls++
		rec.scripts = append(rec.scripts, script)
		return rec.err
	}
	t.Cleanup(func() {
		toastRun, notifyNow = oldRun, oldNow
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
	script := buildToastScript("有新任务待批准", "「渲染夜景」在保留时段，需要你批准", true, `C:\Program Files\arbiter\arbiter.exe`)
	if !strings.Contains(script, "ms-winsoundevent:Notification.Default") {
		t.Fatalf("默认应带提示音：\n%s", script)
	}
	if silent := buildToastScript("标题", "正文", false, `C:\Program Files\arbiter\arbiter.exe`); !strings.Contains(silent, "$audio.SetAttribute('silent', 'true')") {
		t.Fatalf("关闭声音应带 silent：\n%s", silent)
	}
	for _, want := range []string{
		"ToastNotificationManager",
		"ToastText02",
		"Microsoft.Windows.PowerShell", // AUMID
		"NotifyIcon",                   // 失败退化路径
		"Open-Arbiter",                 // 点击打开仲裁器
		"add_Activated",                // toast 点击事件
		"add_BalloonTipClicked",        // 气泡点击事件
		"SetAttribute('launch'",        // 持久点击目标：不依赖子进程存活
		"ShowBalloonTip(5000",
		"'有新任务待批准'",
		"'「渲染夜景」在保留时段，需要你批准'",
	} {
		if !strings.Contains(script, want) {
			t.Fatalf("toast 脚本缺少 %q：\n%s", want, script)
		}
	}
	// 标题空 → 用默认应用名，不能让 toast 出现空白标题
	if got := buildToastScript("  ", "正文", true, `C:\Program Files\arbiter\arbiter.exe`); !strings.Contains(got, "'任务仲裁'") {
		t.Fatalf("空标题应回退应用名：\n%s", got)
	}
}

func TestBuildToastScriptQuotesAndClips(t *testing.T) {
	// 单引号必须翻倍（PowerShell 单引号字符串里唯一需要转义的字符），否则就是注入面
	script := buildToastScript("it's", "a'b", true, `C:\Program Files\arbiter\arbiter.exe`)
	if !strings.Contains(script, "'it''s'") || !strings.Contains(script, "'a''b'") {
		t.Fatalf("单引号没有转义：\n%s", script)
	}
	// 超长文本要截断，避免命令行撑爆（按 rune 截，不切坏中文）
	longTitle := strings.Repeat("标", 300)
	longBody := strings.Repeat("正", 900)
	script = buildToastScript(longTitle, longBody, true, `C:\Program Files\arbiter\arbiter.exe`)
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

// ---------- WechatPush（T36：真 api.Server 转发 + 真 HTTP POST 集成测试） ----------
//
// 为什么用真 api.Server 而不是 fakeAPI：review 指出旧测试用 fakeAPI 注入原始
// settings，把「桌面端自己读 URL」的坏契约测成了绿。现在契约是「桌面端只转发，
// 服务端读库里的 URL 发送」，所以必须走真 server + 真 HTTP 客户端才能测到全链路。

// newRealNotifyServer 建一个真 api.Server（临时库 + 固定时钟），settings 写进库里。
func newRealNotifyServer(t *testing.T, settings core.Settings) *api.Server {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "notify.db"))
	if err != nil {
		t.Fatalf("打开临时库失败：%v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	st := &core.State{
		SchemaVersion: store.SchemaVersion,
		Settings:      settings,
		Timetable:     core.Timetable{DefaultPolicy: core.PolicyFree},
		Resources:     map[string]core.Resource{},
	}
	if err := db.Save(st); err != nil {
		t.Fatalf("写入临时状态失败：%v", err)
	}
	srv := api.New(db, nil)
	srv.Now = func() time.Time { return time.Date(2026, 12, 2, 10, 0, 0, 0, time.Local) }
	return srv
}

// newFakeWechatServer 起一个假推送服务（TLS：生产 URL 必须是 https，http 会被拒）。
// 返回命中的 title/desp 与命中次数；调用方把它注入 api.Server.WechatHTTPClient。
func newFakeWechatServer(t *testing.T, status int) (*httptest.Server, *int32, *string, *string) {
	t.Helper()
	var (
		hits  int32
		title string
		desp  string
	)
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		if r.Method != http.MethodPost {
			t.Errorf("应用 POST，实际 %s", r.Method)
		}
		if ct := r.Header.Get("Content-Type"); !strings.Contains(ct, "application/json") {
			t.Errorf("Content-Type 应为 JSON：%q", ct)
		}
		var body struct {
			Title string `json:"title"`
			Desp  string `json:"desp"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("请求体不是 JSON：%v", err)
		}
		title, desp = body.Title, body.Desp
		w.WriteHeader(status)
		_, _ = w.Write([]byte(`{"code":0}`))
	}))
	t.Cleanup(srv.Close)
	return srv, &hits, &title, &desp
}

func TestWechatPushNotConfigured(t *testing.T) {
	srv := newRealNotifyServer(t, core.Settings{})
	app := &App{srv: srv}
	raw, err := app.WechatPush("t", "b")
	if err != nil {
		t.Fatalf("未配置不应报错（skipped 走 200）：%v", err)
	}
	var res map[string]any
	if json.Unmarshal([]byte(raw), &res) != nil || res["skipped"] != true {
		t.Fatalf("未配置应返回 skipped 状态：%s", raw)
	}
	if reason, _ := res["reason"].(string); !strings.Contains(reason, "未配置") {
		t.Fatalf("跳过原因应说明未配置：%s", raw)
	}
}

func TestWechatPushSuccessEndToEnd(t *testing.T) {
	pushSrv, hits, title, desp := newFakeWechatServer(t, http.StatusOK)
	srv := newRealNotifyServer(t, core.Settings{NotifyWechatURL: pushSrv.URL})
	srv.WechatHTTPClient = pushSrv.Client() // 信任 TLS 测试证书
	app := &App{srv: srv}

	raw, err := app.WechatPush("任务完成", "渲染夜景 已结束")
	if err != nil {
		t.Fatalf("推送应成功：%v", err)
	}
	if got := atomic.LoadInt32(hits); got != 1 {
		t.Fatalf("应真实请求一次假推送服务，实际 %d", *hits)
	}
	if *title != "任务完成" || *desp != "渲染夜景 已结束" {
		t.Fatalf("推送内容不对：title=%q desp=%q", *title, *desp)
	}
	var res map[string]any
	if json.Unmarshal([]byte(raw), &res) != nil || res["ok"] != true {
		t.Fatalf("成功应返回 ok:true：%s", raw)
	}
}

func TestWechatPushHTTPError(t *testing.T) {
	pushSrv, _, _, _ := newFakeWechatServer(t, http.StatusInternalServerError)
	srv := newRealNotifyServer(t, core.Settings{NotifyWechatURL: pushSrv.URL})
	srv.WechatHTTPClient = pushSrv.Client()
	app := &App{srv: srv}
	_, err := app.WechatPush("t-rate-7", "b")
	if err == nil || !strings.Contains(err.Error(), "HTTP 500") {
		t.Fatalf("非 2xx 应返回中文错误（含状态码），实际 %v", err)
	}
}

func TestWechatPushTimeout(t *testing.T) {
	slow := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(300 * time.Millisecond)
		_, _ = w.Write([]byte(`{"code":0}`))
	}))
	defer slow.Close()
	srv := newRealNotifyServer(t, core.Settings{NotifyWechatURL: slow.URL})
	// 用假服务自带的 TLS 信任链，但把超时压到 50ms（默认 8s，测试不能真等）
	srv.WechatHTTPClient = &http.Client{Timeout: 50 * time.Millisecond, Transport: slow.Client().Transport}
	app := &App{srv: srv}
	_, err := app.WechatPush("t", "b")
	if err == nil || !strings.Contains(err.Error(), "超时") {
		t.Fatalf("超时应返回中文超时错误，实际 %v", err)
	}
}

func TestWechatPushQuietSkips(t *testing.T) {
	pushSrv, hits, _, _ := newFakeWechatServer(t, http.StatusOK)
	// notifyNow = 10:00，免打扰 09:00–12:00
	srv := newRealNotifyServer(t, core.Settings{
		NotifyWechatURL: pushSrv.URL, QuietFrom: "09:00", QuietTo: "12:00",
	})
	srv.WechatHTTPClient = pushSrv.Client()
	app := &App{srv: srv}
	raw, err := app.WechatPush("t", "b")
	if err != nil {
		t.Fatalf("免打扰时段不应报错：%v", err)
	}
	if got := atomic.LoadInt32(hits); got != 0 {
		t.Fatalf("免打扰时段不该发外网请求，实际命中 %d 次", got)
	}
	var res map[string]any
	if json.Unmarshal([]byte(raw), &res) != nil || res["skipped"] != true {
		t.Fatalf("免打扰应返回 skipped 状态：%s", raw)
	}
}

func TestWechatPushBadURL(t *testing.T) {
	srv := newRealNotifyServer(t, core.Settings{NotifyWechatURL: "://bad url"})
	app := &App{srv: srv}
	if _, err := app.WechatPush("t", "b"); err == nil {
		t.Fatal("非法 URL 应返回错误")
	}
}

// TestWechatPushRateLimited：服务端每分钟最多 6 条（防止本机脚本刷用户微信）。
func TestWechatPushRateLimited(t *testing.T) {
	pushSrv, hits, _, _ := newFakeWechatServer(t, http.StatusOK)
	srv := newRealNotifyServer(t, core.Settings{NotifyWechatURL: pushSrv.URL})
	srv.WechatHTTPClient = pushSrv.Client()
	app := &App{srv: srv}
	for i := 0; i < 6; i++ {
		// 用不同内容，避免命中 P0 的 60s 同内容去重（这里验的是每分钟 6 条限流）。
		if _, err := app.WechatPush(fmt.Sprintf("t-%d", i), "b"); err != nil {
			t.Fatalf("第 %d 条应成功：%v", i+1, err)
		}
	}
	if got := atomic.LoadInt32(hits); got != 6 {
		t.Fatalf("前 6 条应真实发出，实际 %d", got)
	}
	_, err := app.WechatPush("t", "b")
	if err == nil || !strings.Contains(err.Error(), "频繁") {
		t.Fatalf("第 7 条应被限流（中文提示），实际 %v", err)
	}
	if got := atomic.LoadInt32(hits); got != 6 {
		t.Fatalf("被限流的请求不该发出，实际命中 %d", got)
	}
}

// TestWechatPushNotDesktopForbidden：非桌面身份（缺 X-Arbiter-Client）不能触发代发。
func TestWechatPushNotDesktopForbidden(t *testing.T) {
	srv := newRealNotifyServer(t, core.Settings{})
	// 直接调 handler：走中间件时只读档会先回 403 read_only（同样拒绝），
	// 这里专门验 handler 自己的桌面身份门禁。
	req := httptest.NewRequest(http.MethodPost, "/api/notify/wechat",
		strings.NewReader(`{"title":"t","desp":"b"}`))
	req.RemoteAddr = "127.0.0.1:1234"
	req.Host = "127.0.0.1:8787"
	rec := httptest.NewRecorder()
	srv.ServeNotifyWechat(rec, req)
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "desktop_required") {
		t.Fatalf("非桌面身份应 403 desktop_required：%d %s", rec.Code, rec.Body.String())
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
